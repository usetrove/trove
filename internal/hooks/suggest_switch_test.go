package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/notify"
)

func TestModelOrEffortAfterSimplePrompts(t *testing.T) {
	cases := []struct {
		name   string
		vars   map[string]string
		model  string
		labels []string
		want   string // the command, "" for no offer
		body   string
	}{
		{"API key on Opus: a cheaper model", map[string]string{"ANTHROPIC_API_KEY": testConsoleKey}, "claude-opus-5-5",
			[]string{"fix medium", "confirm short", "run_tests short", "question short"}, "/model sonnet", "Switching models rebuilds the cache: about 100k tokens written, about $"},
		{"subscription on Opus: effort, the cache is kept", nil, "claude-opus-5-5",
			[]string{"confirm short", "confirm short", "question short"}, "/effort low", "keeps the cache when the effort changes"},
		{"an older model rebuilds on an effort change", nil, "claude-opus-4-1",
			[]string{"confirm short", "confirm short", "question short"}, "/effort low", "Changing effort on this model rebuilds the cache"},
		{"one real task among them", nil, "claude-opus-5-5", []string{"confirm short", "fix medium", "question short"}, "", ""},
		{"too few prompts", nil, "claude-opus-5-5", []string{"confirm short", "question short"}, "", ""},
		{"the environment sets the effort", map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "high"}, "claude-opus-5-5",
			[]string{"confirm short", "confirm short", "question short"}, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newSuggestRig(t, true, false, "")
			r.withEnv(c.vars)
			r.labels(nil, c.labels...)
			r.stopWith(r.transcript(c.model, 20_000, 100_000, r.now.Add(-time.Minute)))
			s, ok := r.pending(notify.KindSwitch)
			if c.want == "" {
				if ok {
					t.Fatalf("offered: %+v", s)
				}
				return
			}
			if !ok || s.Action.Command != c.want || !strings.Contains(s.Body, c.body) || s.Saving.Text != "" {
				t.Fatalf("%+v %v", s, ok)
			}
		})
	}
	// effortLevel low in the user's settings: nothing to lower.
	r := newSuggestRig(t, true, false, "")
	cfg := r.withEnv(nil)
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(`{"effortLevel":"low"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.labels(nil, "confirm short", "confirm short", "confirm short")
	r.stopWith(r.transcript("claude-opus-5-5", 20_000, 100_000, r.now.Add(-time.Minute)))
	if _, ok := r.pending(notify.KindSwitch); ok {
		t.Error("offered with effort already low")
	}
}
