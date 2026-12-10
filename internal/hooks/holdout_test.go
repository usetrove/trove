package hooks

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/store"
)

// The split is a pure function of its inputs, close to the configured share over many calls, and drawn separately
// for each technique.
func TestHeldOutSplitIsStableAndNearTheShare(t *testing.T) {
	const n = 10000
	for _, pct := range []int{10, 25} {
		held, both := 0, 0
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("toolu_%05d", i)
			a := HeldOut("c-session", id, rwDedup, pct)
			if a != HeldOut("c-session", id, rwDedup, pct) {
				t.Fatalf("%s: two answers for one call", id)
			}
			if a {
				held++
				if HeldOut("c-session", id, config.OptimizerHookRepeatRead, pct) {
					both++
				}
			}
		}
		// Binomial(10000, p): three standard deviations is under 1.3 points for p up to 25%.
		got := 100 * float64(held) / n
		if got < float64(pct)-1.3 || got > float64(pct)+1.3 {
			t.Errorf("%d%%: %.2f%% held out", pct, got)
		}
		// Independent per technique: of the calls held out for one, about pct% are held out for the other too.
		if share := 100 * float64(both) / float64(held); share < float64(pct)-4 || share > float64(pct)+4 {
			t.Errorf("%d%%: %.1f%% of one technique's held-out calls are held out for another", pct, share)
		}
	}
	for _, c := range []struct {
		id  string
		pct int
	}{{"toolu_1", 0}, {"", 50}} {
		if HeldOut("c-session", c.id, rwDedup, c.pct) {
			t.Errorf("id %q at %d%% was held out", c.id, c.pct)
		}
	}
}

// A held-out call runs the hook in shadow: the output passes unchanged, and the call is recorded as held_out with
// what the hook would have removed, never as a use. The ledger is kept as in on, so once the call is no longer held
// out, the same repeat is collapsed.
func TestAHeldOutCallChangesNothingAndIsRecorded(t *testing.T) {
	r := dedupRig(t, "on", true)
	full := listing()
	_, _ = r.post("claude_post_bash.json", full, false)
	r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, TroveRun: true, CallHoldout: 100})
	if out, _ := r.post("claude_post_bash.json", full, false); out != "" {
		t.Fatalf("a held-out call was rewritten: %q", out)
	}
	evs := r.events()
	if len(evs) != 1 || evs[0].Kind != KindHeldOut || evs[0].Hook != rwDedup || evs[0].Tokens <= 0 {
		t.Fatalf("events = %+v", evs)
	}
	r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, TroveRun: true})
	if out, _ := r.post("claude_post_bash.json", full, false); out == "" {
		t.Fatalf("not collapsed once the holdout is off; events %v", r.kinds())
	}
	if k := strings.Join(r.kinds(), ","); k != rwDedup+":held_out,"+rwDedup+":rewritten" {
		t.Fatalf("events = %s", k)
	}
}

// Only a hook that changes the current call alone is held out per call. The trimmer, which also runs in the gateway
// and keeps its session pin, acts on every call it matches.
func TestOnlyMidSessionHooksAreHeldOut(t *testing.T) {
	r := trimRig(t, true)
	r.snapshot(Snapshot{States: map[string]string{rwTrim: "on"}, TroveRun: true, CallHoldout: 100})
	out, _ := r.post("claude_post_bash.json", strings.Repeat("ok  \tpkg/x\t0.1s\n", 400), false)
	if out == "" {
		t.Fatalf("the trimmer was held out; events %v; log %s", r.kinds(), r.hookLog())
	}
	if k := strings.Join(r.kinds(), ","); strings.Contains(k, KindHeldOut) {
		t.Fatalf("events = %s", k)
	}
}

// A hook in shadow is not "on", so nothing is held out: its decisions stay would_*.
func TestShadowIsNotHeldOut(t *testing.T) {
	r := dedupRig(t, "shadow", true)
	r.snapshot(Snapshot{States: map[string]string{rwDedup: "shadow"}, TroveRun: true, CallHoldout: 100})
	full := listing()
	_, _ = r.post("claude_post_bash.json", full, false)
	_, _ = r.post("claude_post_bash.json", full, false)
	if k := strings.Join(r.kinds(), ","); k != rwDedup+":would_rewrite" {
		t.Fatalf("events = %s", k)
	}
}

// The snapshot carries the configured percent, and none when experiments are off.
func TestSnapshotCarriesTheCallHoldout(t *testing.T) {
	cfg := config.Default()
	if got := BuildSnapshot(cfg, nil, false, time.Unix(0, 0)).CallHoldout; got != 10 {
		t.Errorf("default: %d", got)
	}
	cfg.Experiment.Enabled = false
	if got := BuildSnapshot(cfg, nil, false, time.Unix(0, 0)).CallHoldout; got != 0 {
		t.Errorf("experiments off: %d", got)
	}
}

// A hook rolled back for one prompt label runs in shadow under prompts with that label, at once, and stays on under
// the others. Its events carry the label.
func TestALabelRollbackLowersOnlyThatLabel(t *testing.T) {
	for _, c := range []struct {
		prompt    string
		collapsed bool
	}{
		{"refactor the cache layer into two files", false},
		{"find where the cache key is built", true},
	} {
		r := dedupRig(t, "on", true)
		r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, TroveRun: true,
			OffLabels: map[string][]string{rwDedup: {"refactor"}}})
		if _, code := r.run(EventPromptSubmit, promptInput(t, r, "p1", c.prompt)); code != 0 {
			t.Fatal("prompt submit failed")
		}
		full := listing()
		_, _ = r.post("claude_post_bash.json", full, false)
		out, _ := r.post("claude_post_bash.json", full, false)
		if got := out != ""; got != c.collapsed {
			t.Fatalf("%q: collapsed = %v; events %v", c.prompt, got, r.kinds())
		}
		evs := r.events()
		if len(evs) != 1 || evs[0].Label == "" {
			t.Fatalf("%q: events %+v", c.prompt, evs)
		}
		if want := map[bool]string{false: KindWouldRewrite, true: KindRewritten}[c.collapsed]; evs[0].Kind != want {
			t.Errorf("%q: kind %s, want %s", c.prompt, evs[0].Kind, want)
		}
	}
}

// Only a known label reaches hook_events; any other word is stored as none.
func TestOnlyKnownLabelsAreIngested(t *testing.T) {
	r := newRig(t, nil)
	for i, l := range []string{"fix", "not-a-label", ""} {
		if err := record(r.dir, event{T: int64(i + 1), Key: "c-k", Hook: rwDedup, Kind: KindRewritten, Label: l}); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := IngestSpool(context.Background(), db, r.dir); err != nil {
		t.Fatal(err)
	}
	var got []string
	rows, err := db.Query(`SELECT COALESCE(label, '-') FROM hook_events ORDER BY ts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		got = append(got, l)
	}
	if strings.Join(got, ",") != "fix,-,-" {
		t.Fatalf("labels %v", got)
	}
}
