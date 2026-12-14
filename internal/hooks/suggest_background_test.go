package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/notify"
	"github.com/usetrove/trove/internal/store"
)

func TestBackgroundOffNearTheLimit(t *testing.T) {
	r := newSuggestRig(t, true, false, "")
	cfg := r.withEnv(nil)
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"), []byte("{\n  \"theme\": \"dark\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := r.transcript("claude-sonnet-5-5", 20_000, 50_000, r.now.Add(-time.Minute))
	pct := func(v float64) *float64 { return &v }
	if err := store.AppendLimitSpool(r.dir, store.LimitSample{TS: r.now, SessionKey: r.key(), FiveHourPct: pct(40)}); err != nil {
		t.Fatal(err)
	}
	r.stopWith(tr)
	if _, ok := r.pending(notify.KindBackground); ok {
		t.Fatal("offered far from the limit")
	}
	if err := store.AppendLimitSpool(r.dir, store.LimitSample{TS: r.now.Add(time.Second), SessionKey: r.key(), FiveHourPct: pct(85)}); err != nil {
		t.Fatal(err)
	}
	r.stopWith(tr)
	s, ok := r.pending(notify.KindBackground)
	if !ok || s.Action.Type != notify.ActionApplySettings || !strings.HasPrefix(s.Action.FixID, "bg-") ||
		!strings.Contains(s.Body, "85% of your 5-hour limit (measured") {
		t.Fatalf("%+v %v", s, ok)
	}
}
