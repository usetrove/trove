package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

type compactCase struct{ name, in string }

func compactCases(t *testing.T) []compactCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "resultcompact", "*.in"))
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
func TestResultCompactorGolden(t *testing.T) {
	for _, c := range compactCases(t) {
		t.Run(c.name, func(t *testing.T) {
			got := CompactResult(c.in)
			if got == c.in {
				got = "(unchanged)\n"
			} else {
				got += "\n"
			}
			if strings.HasSuffix(c.name, "_unchanged") != (got == "(unchanged)\n") {
				t.Errorf("the fixture's name and the result disagree about a change:\n%s", got)
			}
			path := filepath.Join("testdata", "resultcompact", c.name+".golden")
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

// Nothing is lost: minified JSON decodes to the same value, every number of a stripped run can be rebuilt from the
// note, and expanding a repeat note gives back the original lines.
func TestResultCompactorIsLossless(t *testing.T) {
	for _, c := range compactCases(t) {
		got := CompactResult(c.in)
		if got == c.in {
			continue
		}
		if len(got) >= len(c.in) {
			t.Errorf("%s: %d bytes from %d is not smaller", c.name, len(got), len(c.in))
		}
		var a, b any
		if json.Unmarshal([]byte(c.in), &a) == nil {
			if err := json.Unmarshal([]byte(got), &b); err != nil || fmt.Sprint(a) != fmt.Sprint(b) {
				t.Errorf("%s: the JSON value changed", c.name)
			}
			continue
		}
		if norm(expand(t, got)) != norm(c.in) {
			t.Errorf("%s: expanding the notes does not give back the original\n--- got\n%q\n--- want\n%q", c.name, expand(t, got), c.in)
		}
	}
}

// norm writes every numbered line as "<number>|<text>": the separator and the padding are layout, not information.
func norm(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if n, rest, ok := numbered(l); ok {
			lines[i] = fmt.Sprintf("%d|%s", n, rest)
		}
	}
	return strings.Join(lines, "\n")
}

// expand undoes the notes, for the lossless test.
func expand(t *testing.T, s string) string {
	t.Helper()
	lines := strings.Split(s, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		var k, first, last, n int
		if _, err := fmt.Sscanf(lines[i], lineNumbersNote, &k, &first, &last); err == nil {
			for j := 0; j < k; j++ {
				out = append(out, fmt.Sprintf("%6d\t%s", first+j, lines[i+1+j]))
			}
			i += k
			continue
		}
		if _, err := fmt.Sscanf(lines[i], repeatGroupNote, &k, &n); err == nil {
			group := out[len(out)-k:]
			for j := 0; j < n; j++ {
				out = append(out, group...)
			}
			continue
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

// compactSession builds the history an agent resends on request n: JSON, numbered and repeating results.
func compactSession(n int) []msg {
	msgs := []msg{user(text("look into the slow endpoint"))}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("toolu_%03d", i)
		var out string
		switch i % 3 {
		case 0:
			out = "{\n" + strings.Repeat(fmt.Sprintf("  \"field_%d\": \"value\",\n", i), 30) + "  \"end\": true\n}"
		case 1:
			var b strings.Builder
			for l := 1; l <= 40; l++ {
				fmt.Fprintf(&b, "%6d\tline %d of file %d\n", l, l, i)
			}
			out = b.String()
		default:
			out = "begin\n" + strings.Repeat(fmt.Sprintf("poll %d: not ready\nsleeping 1s\n", i), 10) + "ready\n"
		}
		msgs = append(msgs, assistant(text("step"), toolUse(id, "bash")), user(toolResult(id, out)))
	}
	return msgs
}

func compactEngine() *Engine {
	cfg := config.Default()
	cfg.Optimizers[config.OptimizerResultCompactor] = config.StateOn
	cfg.Optimize.BudgetMS = 1000
	return New(Options{Config: cfg, Getenv: func(string) string { return "" }})
}

// Over 10 requests, each request's transformed prefix is byte for byte the previous request's: a tool result is
// rewritten the first time it appears and the same way on every later request, so the cache stays valid (rule 5).
// The same history sent twice, or to a restarted gateway, gives identical bytes.
func TestResultCompactorCacheSafe(t *testing.T) {
	e := compactEngine()
	var prev []byte
	for n := 1; n <= 10; n++ {
		body := req{system: "stable system prompt", tools: []string{"bash"}, msgs: compactSession(n)}.body()
		res := e.Run(context.Background(), input(body))
		if len(res.Failures) != 0 || !res.Changed {
			t.Fatalf("request %d: changed %v, failures %+v", n, res.Changed, res.Failures)
		}
		if again := e.Run(context.Background(), input(body)); !bytes.Equal(again.Body, res.Body) {
			t.Fatalf("request %d: the same history gave different bytes", n)
		}
		if fresh := compactEngine().Run(context.Background(), input(body)); !bytes.Equal(fresh.Body, res.Body) {
			t.Fatalf("request %d: a restarted gateway gave different bytes", n)
		}
		if prev != nil && !bytes.HasPrefix(res.Body, prefixOf(t, prev)) {
			i := 0
			for i < len(prev) && i < len(res.Body) && prev[i] == res.Body[i] {
				i++
			}
			t.Fatalf("request %d: transformed prefix differs from request %d at byte %d", n, n-1, i)
		}
		prev = res.Body
	}
}

// In shadow it reports what it would remove and forwards the original bytes.
func TestResultCompactorShadow(t *testing.T) {
	cfg := config.Default()
	cfg.Optimizers[config.OptimizerResultCompactor] = config.StateShadow
	cfg.Optimize.BudgetMS = 1000
	e := New(Options{Config: cfg, Getenv: func(string) string { return "" }})
	body := req{system: "s", tools: []string{"bash"}, msgs: compactSession(3)}.body()
	res := e.Run(context.Background(), input(body))
	if !bytes.Equal(res.Body, body) {
		t.Fatal("shadow changed the request")
	}
	var rep *Report
	for i := range res.Applied {
		if res.Applied[i].Name == config.OptimizerResultCompactor {
			rep = &res.Applied[i]
		}
	}
	if rep == nil || rep.State != config.StateShadow || rep.BytesRemoved <= 0 {
		t.Fatalf("report %+v", rep)
	}
}

// Error results, images and other non-text content are left as they are: only text spans are rewritten.
func TestResultCompactorLeavesNonTextAlone(t *testing.T) {
	pretty := "{\n" + strings.Repeat("  \"k\": 1,\n", 40) + "  \"z\": 2\n}"
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"go"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"x","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` +
		strings.Repeat("A", 400) + `"}}]}]},` +
		`{"role":"assistant","content":[{"type":"text","text":` + mustJSON(pretty) + `}]}]}`)
	res := compactEngine().Run(context.Background(), input(body))
	if res.Changed {
		t.Fatalf("changed a request with no tool-result text:\n%s", res.Body)
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
