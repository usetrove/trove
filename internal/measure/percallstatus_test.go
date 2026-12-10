package measure

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
)

// golden compares got with testdata/name, or rewrites it with UPDATE_GOLDEN=1.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p) //nolint:gosec // test data
	if err != nil {
		t.Fatalf("%v; run with UPDATE_GOLDEN=1", err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s changed; review it, then run with UPDATE_GOLDEN=1\ngot:\n%s", name, got)
	}
}

// The status section: one hook judged and switched off for one label, one still collecting.
func TestPerCallStatusGolden(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	hurtsIn(t, db, "refactor")
	labelled(t, db, "explore", calls("ea", 22, callCase{kind: "rewritten", tokens: 3000, undo: 200}, func(i int, c *callCase) {
		if i%4 != 0 {
			c.undo = 0
		}
	}))
	labelled(t, db, "explore", calls("eh", 22, callCase{kind: "held_out", tokens: 3000}, nil))
	for _, c := range calls("d", 6, callCase{kind: "held_out", tokens: 800}, nil) {
		c2 := c
		insertCall(t, db, c2)
		if err := execer(db)(`UPDATE hook_events SET hook = ? WHERE session_key = ?`, config.OptimizerHookOutputDedup, c.key); err != nil {
			t.Fatal(err)
		}
	}
	now := t0.Add(2 * time.Hour)
	opts := guardOpts()
	opts.Valuer = &UseValuer{Prices: testTable(t), Gateway: true}
	if _, err := EvaluatePerCallGuard(ctx, db, opts, now); err != nil {
		t.Fatal(err)
	}
	x := config.Default().Experiment
	lines, err := PerCallStatus(ctx, db, Window{From: now.Add(-HookWindow), To: now},
		PerCallOptions{WindowTurns: x.CallWindowTurns, MinHeldOut: x.MinHeldOutCalls, Valuer: opts.Valuer, Seed: x.Seed})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "percall_status.txt", []byte(PerCallText(lines, 14)+"\n"))
	j, err := json.MarshalIndent(lines, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "percall_status.json", append(j, '\n'))
	if PerCallText(nil, 14) != "" {
		t.Error("an empty section must print nothing")
	}
}
