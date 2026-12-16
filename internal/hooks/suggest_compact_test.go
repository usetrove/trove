package hooks

import (
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/notify"
)

func TestCompactNowIsOfferedOnlyWithAWarmFullContext(t *testing.T) {
	r := newSuggestRig(t, true, false, "")
	r.withEnv(nil)
	r.labels(map[string]string{pinTestsFailing: "1"}, "fix medium")
	// 700k of a 1M window is 70%; the first request (system prompt and tools) was 20k.
	r.stopWith(r.transcript("claude-sonnet-5-5", 20_000, 700_000, r.now.Add(-time.Minute)))
	s, ok := r.pending(notify.KindCompact)
	if !ok {
		t.Fatal("not offered")
	}
	if want := "/compact keep the fix in progress and the decisions made, and the names of the failing tests"; s.Action.Command != want {
		t.Errorf("command %q", s.Action.Command)
	}
	if s.Saving.Text != "about 670k fewer tokens in each later request" || s.Saving.Label != "estimated" ||
		!strings.Contains(s.Body, "70% full (700k tokens, measured)") {
		t.Errorf("%+v", s)
	}
	if s.UntilMS != r.now.Add(4*time.Minute).UnixMilli() {
		t.Errorf("ends at %d: the cache written a minute ago lives 5 minutes", s.UntilMS)
	}

	// A cold cache, or a context under 60%, takes it back.
	for _, c := range []struct {
		name   string
		prompt int64
		ago    time.Duration
	}{{"cold", 700_000, 10 * time.Minute}, {"half full", 500_000, time.Minute}} {
		r.stopWith(r.transcript("claude-sonnet-5-5", 20_000, 700_000, r.now.Add(-time.Minute)))
		if _, ok := r.pending(notify.KindCompact); !ok {
			t.Fatalf("%s: not queued first", c.name)
		}
		r.stopWith(r.transcript("claude-sonnet-5-5", 20_000, c.prompt, r.now.Add(-c.ago)))
		if _, ok := r.pending(notify.KindCompact); ok {
			t.Errorf("%s: still queued", c.name)
		}
	}
}

func TestCompactFocusIsBuiltFromLabelsOnly(t *testing.T) {
	for _, c := range []struct {
		label   string
		failing bool
		want    string
	}{
		{"refactor", false, "/compact keep the refactor in progress and the decisions made"},
		{"", false, "/compact keep the current task and the decisions made"},
		{"explore", true, "/compact keep what was found about the code and the decisions made, and the names of the failing tests"},
	} {
		got := compactFocus(c.label, c.failing)
		s := notify.Suggestion{Kind: notify.KindCompact, Title: "t", Action: notify.Action{Type: notify.ActionCopyCommand, Command: got}}
		if got != c.want || s.Validate() != nil {
			t.Errorf("%q: %q %v", c.label, got, s.Validate())
		}
	}
}
