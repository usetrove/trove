package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// toolSession is a history of n tool calls, each returning size bytes, ending with the last tool result.
func toolSession(n, size int) []byte {
	msgs := []msg{user(text("audit the logs"))}
	for i := 1; i <= n; i++ {
		id := "toolu_" + strings.Repeat("0", 3-len(itoa(i))) + itoa(i)
		msgs = append(msgs, assistant(text("step"), toolUse(id, "bash")), user(toolResult(id, strings.Repeat("log line of output\n", size/19))))
	}
	return req{model: "claude-opus-5-5", system: "stable system prompt", tools: []string{"bash"}, msgs: msgs}.body()
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func parseReq(t *testing.T, body []byte) *Request {
	t.Helper()
	r, err := ParseRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestClearedPrefix(t *testing.T) {
	ten := []int64{10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000}
	cases := []struct {
		name  string
		sizes []int64
		input int64
		n     int
		sum   int64
	}{
		{"under the trigger", ten, ToolClearTrigger - 1, 0, 0},
		{"just over: clear_at_least decides", ten, ToolClearTrigger, 5, 50_000},
		{"far over: enough to get under the trigger", ten, ToolClearTrigger + 69_999, 7, 70_000},
		{"cannot reach the amount needed", ten[:4], ToolClearTrigger + 10, 0, 0},
		{"one big result is enough", []int64{80_000, 1_000}, ToolClearTrigger + 5, 1, 80_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, sum := clearedPrefix(c.sizes, c.input)
			if n != c.n || sum != c.sum {
				t.Fatalf("got %d results, %d tokens; want %d, %d", n, sum, c.n, c.sum)
			}
		})
	}
}

// The estimate on a long session: the last ToolClearKeep results are never cleared; the request that first crosses
// the trigger rewrites the cache from the first cleared result to the end of the previous request; a request whose
// cleared set did not grow rewrites nothing.
func TestToolClearEstimate(t *testing.T) {
	const size = 35_000 // about 10,000 tokens a result
	var prevCleared int
	sawCross := false
	for n := 10; n <= 40; n++ {
		r := parseReq(t, toolSession(n, size))
		est := toolClearEstimate(r, DefaultBytesPerToken)
		input := int64(float64(len(r.Raw))/DefaultBytesPerToken + 0.5)
		if input < ToolClearTrigger {
			if est.ClearedToolUses != 0 {
				t.Fatalf("%d calls, %d tokens: cleared under the trigger", n, input)
			}
			continue
		}
		if est.ClearedToolUses == 0 || est.ClearedToolUses > n-ToolClearKeep {
			t.Fatalf("%d calls: cleared %d, keeping %d", n, est.ClearedToolUses, ToolClearKeep)
		}
		if est.Saved < ToolClearAtLeast {
			t.Fatalf("%d calls: saved %d, under clear_at_least", n, est.Saved)
		}
		switch {
		case prevCleared == 0:
			sawCross = true
			// The first clear rewrites everything after the first tool result that was cached before.
			first := r.Messages[2].Blocks[0].Span.S
			want := int64(float64(r.Messages[len(r.Messages)-2].Span.S-first)/DefaultBytesPerToken + 0.5)
			if est.Lost != want {
				t.Fatalf("%d calls: lost %d, want %d", n, est.Lost, want)
			}
		case est.ClearedToolUses == prevCleared:
			if est.Lost != 0 {
				t.Fatalf("%d calls: the cleared set did not grow but %d tokens were rewritten", n, est.Lost)
			}
		default:
			if est.Lost <= 0 {
				t.Fatalf("%d calls: the cleared set grew but nothing was rewritten", n)
			}
		}
		prevCleared = est.ClearedToolUses
	}
	if !sawCross {
		t.Fatal("the session never crossed the trigger; the test is not exercising the estimate")
	}
}

// The rewrite: the field appended at the end of the request, with the beta, and the estimate. Regenerate with
// UPDATE_GOLDEN=1 after reviewing the change.
func TestToolClearRewriteGolden(t *testing.T) {
	body := toolSession(24, 35_000)
	r := parseReq(t, body)
	out, rep := ToolClear{}.Transform(context.Background(), r)
	if rep.Err != "" || rep.Clear == nil || out == r {
		t.Fatalf("no rewrite: %+v", rep)
	}
	if !bytes.HasPrefix(out.Raw, body[:len(body)-1]) {
		t.Fatal("the rewrite changed bytes before the end of the request")
	}
	est, _ := json.MarshalIndent(rep.Clear, "", "  ")
	got := "tail: " + string(out.Raw[len(body)-1:]) + "\nbetas: " + strings.Join(rep.Betas, ",") + "\nestimate: " + string(est) + "\n"
	path := filepath.Join("testdata", "toolclear", "rewrite.golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // test fixture
	if err != nil {
		t.Fatalf("%v (run with UPDATE_GOLDEN=1 to create it)", err)
	}
	if got != string(want) {
		t.Errorf("rewrite changed; review it, then run with UPDATE_GOLDEN=1\n--- got\n%s", got)
	}
	var v map[string]any
	if err := json.Unmarshal(out.Raw, &v); err != nil {
		t.Fatalf("the rewritten request is not JSON: %v", err)
	}
	again, _ := ToolClear{}.Transform(context.Background(), parseReq(t, body))
	if !bytes.Equal(again.Raw, out.Raw) {
		t.Fatal("the same history gave different bytes")
	}
}

// Left alone: a short session, and a request that already has a context_management field.
func TestToolClearLeavesAlone(t *testing.T) {
	short := parseReq(t, toolSession(3, 2_000))
	if (ToolClear{}).Applies(short, Session{}) {
		t.Error("applies to a short session")
	}
	long := toolSession(30, 35_000)
	withField := append(append([]byte{}, long[:len(long)-1]...), []byte(`,"context_management":{"edits":[]}}`)...)
	if (ToolClear{}).Applies(parseReq(t, withField), Session{}) {
		t.Error("applies over an existing context_management field")
	}
}

// Shadow only: "on" in config.toml runs as shadow, so the request is forwarded unchanged with the estimate recorded.
func TestToolClearIsShadowOnly(t *testing.T) {
	if got := EffectiveStateFor(OptimizerToolClear, config.StateOn, true); got != config.StateShadow {
		t.Fatalf("on runs as %q", got)
	}
	cfg := config.Default()
	cfg.Optimizers[OptimizerToolClear] = config.StateOn
	cfg.Optimize.BudgetMS = 2000
	e := New(Options{Config: cfg, Getenv: func(string) string { return "" }})
	body := toolSession(30, 35_000)
	res := e.Run(context.Background(), input(body))
	if !bytes.Equal(res.Body, body) || res.Betas != nil {
		t.Fatal("the request was changed")
	}
	for _, a := range res.Applied {
		if a.Name == OptimizerToolClear && a.State == config.StateShadow && a.Clear != nil && a.Clear.ClearedToolUses > 0 {
			return
		}
	}
	t.Fatalf("no shadow estimate: %+v", res.Applied)
}
