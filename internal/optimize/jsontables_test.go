package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

func tableCases(t *testing.T) []compactCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "jsontables", "*.in"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	var out []compactCase
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // test fixture
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, compactCase{strings.TrimSuffix(filepath.Base(p), ".in"), string(b)})
	}
	return out
}

// The golden files hold what the model sees for each fixture; "(unchanged)" when nothing applies.
// Regenerate with UPDATE_GOLDEN=1 after reviewing the change.
func TestJSONTablesGolden(t *testing.T) {
	for _, c := range tableCases(t) {
		t.Run(c.name, func(t *testing.T) {
			out, ok := EncodeTables(c.in)
			got := "(unchanged)\n"
			if ok {
				got = out + "\n"
			}
			if strings.HasSuffix(c.name, "_unchanged") == ok {
				t.Errorf("the fixture's name and the result disagree about a change:\n%s", got)
			}
			path := filepath.Join("testdata", "jsontables", c.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path) //nolint:gosec // test fixture
			if err != nil {
				t.Fatalf("%v (run with UPDATE_GOLDEN=1 to create it)", err)
			}
			if got != string(want) {
				t.Errorf("output changed; review it, then run with UPDATE_GOLDEN=1\n--- got\n%s", got)
			}
		})
	}
}

// decodeExact decodes JSON keeping numbers as written, so a round trip is compared value for value.
func decodeExact(t *testing.T, s string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

// Data meaning survives: decoding the tables gives back the same JSON value (object key order aside, which JSON does
// not give a meaning), with every number as written. And the output is smaller than the minified JSON.
func TestJSONTablesRoundTrip(t *testing.T) {
	changed := 0
	for _, c := range tableCases(t) {
		out, ok := EncodeTables(c.in)
		if !ok {
			continue
		}
		changed++
		back, err := DecodeTables(out)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(decodeExact(t, back), decodeExact(t, c.in)) {
			t.Errorf("%s: the decoded value differs from the original", c.name)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(strings.TrimSpace(c.in))); err != nil {
			t.Fatal(err)
		}
		if len(out) >= compact.Len() {
			t.Errorf("%s: %d bytes is not smaller than the minified JSON (%d)", c.name, len(out), compact.Len())
		}
		if strings.Contains(out, "\\u003c") || strings.Contains(out, "\\u0026") {
			t.Errorf("%s: HTML characters were escaped", c.name)
		}
	}
	if changed < 4 {
		t.Fatalf("only %d fixtures were encoded; the golden set lost its cases", changed)
	}
}

// tableSession builds the history an agent resends on request n: API results with uniform arrays.
func tableSession(n int) []msg {
	msgs := []msg{user(text("list the failing services"))}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("toolu_%03d", i)
		var b strings.Builder
		b.WriteString("[\n")
		for r := 0; r < 20; r++ {
			if r > 0 {
				b.WriteString(",\n")
			}
			fmt.Fprintf(&b, `  {"id": %d, "name": "svc-%d-%d", "ok": %v, "owner": null}`, r, i, r, r%2 == 0)
		}
		b.WriteString("\n]")
		msgs = append(msgs, assistant(text("step"), toolUse(id, "mcp__api__list")), user(toolResult(id, b.String())))
	}
	return msgs
}

func tablesEngine(state string) *Engine {
	cfg := config.Default()
	cfg.Optimizers[config.OptimizerJSONTables] = state
	cfg.Optimize.BudgetMS = 1000
	return New(Options{Config: cfg, Getenv: func(string) string { return "" }})
}

// Over 10 requests each transformed prefix is byte for byte the previous request's, and the same history sent again
// or to a restarted gateway gives the same bytes (rule 5).
func TestJSONTablesCacheSafe(t *testing.T) {
	e := tablesEngine(config.StateOn)
	var prev []byte
	for n := 1; n <= 10; n++ {
		body := req{system: "stable system prompt", tools: []string{"bash"}, msgs: tableSession(n)}.body()
		res := e.Run(context.Background(), input(body))
		if len(res.Failures) != 0 || !res.Changed {
			t.Fatalf("request %d: changed %v, failures %+v", n, res.Changed, res.Failures)
		}
		if again := e.Run(context.Background(), input(body)); !bytes.Equal(again.Body, res.Body) {
			t.Fatalf("request %d: the same history gave different bytes", n)
		}
		if fresh := tablesEngine(config.StateOn).Run(context.Background(), input(body)); !bytes.Equal(fresh.Body, res.Body) {
			t.Fatalf("request %d: a restarted gateway gave different bytes", n)
		}
		if prev != nil && !bytes.HasPrefix(res.Body, prefixOf(t, prev)) {
			t.Fatalf("request %d: transformed prefix differs from request %d", n, n-1)
		}
		prev = res.Body
	}
}

// In shadow it reports what it would remove and forwards the original bytes.
func TestJSONTablesShadow(t *testing.T) {
	body := req{system: "s", tools: []string{"bash"}, msgs: tableSession(2)}.body()
	res := tablesEngine(config.StateShadow).Run(context.Background(), input(body))
	if !bytes.Equal(res.Body, body) {
		t.Fatal("shadow changed the request")
	}
	for _, r := range res.Applied {
		if r.Name == config.OptimizerJSONTables && r.State == config.StateShadow && r.BytesRemoved > 0 {
			return
		}
	}
	t.Fatalf("no shadow report: %+v", res.Applied)
}
