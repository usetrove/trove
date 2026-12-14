package hooks

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/notify"
)

func TestShrinkClaudeMDOnceWhenItIsLarge(t *testing.T) {
	r := newSuggestRig(t, true, false, "")
	r.withEnv(nil)
	tr := r.transcript("claude-sonnet-5-5", 20_000, 50_000, r.now.Add(-time.Minute))
	var b strings.Builder
	b.WriteString("# Project\n\n## Rules\n\n")
	for i := 0; i < 160; i++ {
		fmt.Fprintf(&b, "- Rule %d: keep functions short and test every change you make.\n", i)
	}
	small := b.String() + "\n## Empty\n\n## Notes\n\n- Always run the linter before you commit anything.\n"
	r.file("CLAUDE.md", "# Project\n\n- Always run the linter before you commit anything.\n- Always run the linter before you commit anything.\n")
	r.stopWith(tr)
	if _, ok := r.pending(notify.KindShrink); ok {
		t.Fatal("offered for a small file")
	}

	r2 := newSuggestRig(t, true, false, "")
	r2.withEnv(nil)
	r2.file("CLAUDE.md", small+strings.Repeat("- Rule 7: keep functions short and test every change you make.\n", 3))
	r2.stopWith(tr)
	s, ok := r2.pending(notify.KindShrink)
	if !ok || !strings.HasPrefix(s.Action.FixID, "tidy-") || s.Saving.Label != "estimated" || !strings.Contains(s.Body, "trove fix "+s.Action.FixID) {
		t.Fatalf("%+v %v", s, ok)
	}
	// Once per session: a dropped suggestion is not offered again on the next turn.
	_ = notify.Update(r2.dir, func(st *notify.State) error { st.Withdraw(notify.KindShrink, r2.key()); return nil })
	r2.stopWith(tr)
	if _, ok := r2.pending(notify.KindShrink); ok {
		t.Error("checked twice in one session")
	}
}
