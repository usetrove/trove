package cli

import (
	"encoding/json"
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

// `trove bench replay-policies` on the fixture logs ends with the policy decision line, and --json gives the
// report with no text or path from the logs.
func TestReplayPoliciesCommand(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "stress", "testdata", "replay"))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, nil)
	if code := h.run("bench", "replay-policies", "--replay-dir", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "Policy decision (estimated): ") {
		t.Fatalf("last line is not the decision: %q", last)
	}
	if !strings.Contains(h.out.String(), "No plan share: ") {
		t.Fatal("with no limit fit the text does not say why there is no plan share")
	}
	j := newHarness(t, nil)
	if code := j.run("--json", "bench", "replay-policies", "--replay-dir", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, j.err)
	}
	var rep struct {
		Label    string `json:"label"`
		Decision string `json:"decision"`
		Policies []struct {
			Name string `json:"name"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(j.out.Bytes(), &rep); err != nil {
		t.Fatalf("--json is not JSON: %v", err)
	}
	if rep.Label != "estimated" || len(rep.Policies) != 3 || rep.Decision == "" {
		t.Fatalf("report %+v", rep)
	}
	for _, out := range []string{h.out.String(), j.out.String()} {
		if strings.Contains(out, "TROVE_CANARY") || strings.Contains(out, dir) {
			t.Fatal("the command printed text or a path from the logs")
		}
	}
	e := newHarness(t, nil)
	if code := e.run("bench", "replay-policies"); code == 0 || !strings.Contains(e.err.String(), "--replay-dir is required") {
		t.Fatalf("no --replay-dir: exit %d, %q", code, e.err.String())
	}
}
