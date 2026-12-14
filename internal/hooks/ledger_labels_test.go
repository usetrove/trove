package hooks

import (
	"os"
	"reflect"
	"testing"
)

// The label counts, the recent labels and the last label survive a journal compaction.
func TestLabelsSurviveCompaction(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(sessionDir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	st := newSessionState()
	for _, l := range []string{"fix long", "fix short", "question tiny", "confirm tiny", "fix medium", "run_tests short", "question short"} {
		st.do(op{T: "label", L: l})
	}
	if err := st.compact(dir, "k"); err != nil {
		t.Fatal(err)
	}
	got := loadSession(dir, "k")
	want := map[string]int{"fix": 3, "question": 2, "confirm": 1, "run_tests": 1}
	if !reflect.DeepEqual(got.Labels, want) {
		t.Fatalf("labels %v, want %v", got.Labels, want)
	}
	if !reflect.DeepEqual(got.Recent, st.Recent) || got.LastLabel != "question short" {
		t.Fatalf("recent %v (want %v), last %q", got.Recent, st.Recent, got.LastLabel)
	}
}
