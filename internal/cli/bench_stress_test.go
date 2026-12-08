package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// `trove bench stress --replay-dir` on the fixture logs runs and ends with the replay's decision line.
func TestStressReplayPrintsDecisionLine(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the realism layer")
	}
	dir, err := filepath.Abs(filepath.Join("..", "stress", "testdata", "replay"))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, nil)
	if code := h.run("bench", "stress", "--layers", "realism", "--replay-dir", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "Replay decision (estimated, upper bound): ") {
		t.Fatalf("last line is not the decision: %q", last)
	}
	if strings.Contains(h.out.String(), "TROVE_CANARY") || strings.Contains(h.out.String(), dir) {
		t.Fatal("the command printed text or a path from the logs")
	}
}
