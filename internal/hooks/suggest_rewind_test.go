package hooks

import (
	"os"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/notify"
)

func TestRewindNoticeAfterTheLoopSignal(t *testing.T) {
	for _, state := range []string{"on", "shadow"} {
		noCallClock(t)
		r := newSuggestRig(t, true, false, "")
		r.snapshot(Snapshot{States: map[string]string{config.OptimizerHookRepeatFailure: state}})
		r.start()
		for i := 0; i < 2; i++ {
			r.loopCall("npm test", loopErr)
		}
		if _, ok := r.pending(notify.KindRewind); ok {
			t.Fatalf("%s: offered before the third failure", state)
		}
		r.loopCall("npm test", loopErr)
		s, ok := r.pending(notify.KindRewind)
		if !ok || s.Action.Type != notify.ActionNotice || s.UntilMS == 0 || s.Saving.Text != "" {
			t.Fatalf("%s: %+v %v", state, s, ok)
		}
	}
	off := newSuggestRig(t, false, false, "")
	off.snapshot(Snapshot{States: map[string]string{config.OptimizerHookRepeatFailure: "on"}})
	off.start()
	for i := 0; i < 3; i++ {
		off.loopCall("npm test", loopErr)
	}
	if _, err := os.Stat(notify.Dir(off.dir)); err == nil {
		t.Error("suggestions off, but the queue was written")
	}
}
