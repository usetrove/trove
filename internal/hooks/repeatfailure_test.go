package hooks

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// The failure payload is the PostToolUseFailure example on code.claude.com/docs/en/hooks (read 2026-12-13): the
// first line of "error" is "Exit code N", then the command's output.

const loopErr = "Exit code 1\nError: Cannot find module 'express' (took 4187 ms)"

// loopCall runs post_tool_test_result for one Bash call, a failure when errText is not "", and returns its reply.
func (r *rig) loopCall(cmd, errText string) string {
	r.t.Helper()
	var stdin string
	if errText == "" {
		in := map[string]any{"session_id": sessionID, "cwd": r.files, "hook_event_name": "PostToolUse", "tool_name": "Bash",
			"tool_input":    map[string]any{"command": cmd, "description": "Run it"},
			"tool_response": map[string]any{"stdout": "ok", "stderr": "", "interrupted": false, "isImage": false}, "tool_use_id": "t1"}
		b, _ := json.Marshal(in)
		stdin = string(b)
	} else {
		stdin = r.input("claude_post_bash_failure.json", "{{CWD}}", esc(r.files), "{{CMD}}", esc(cmd), "{{ERROR}}", esc(errText), "{{INTERRUPT}}", "false")
	}
	out, code := r.run(EventTestResult, stdin)
	if code != 0 {
		r.t.Fatalf("exit %d", code)
	}
	return out
}

type failureReply struct {
	H struct {
		Event   string `json:"hookEventName"`
		Context string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

func TestRepeatFailureAddsTheNoteBesideTheThirdFailure(t *testing.T) {
	noCallClock(t)
	r := newRig(t, nil)
	r.snapshot(Snapshot{States: map[string]string{config.OptimizerHookRepeatFailure: "on"}})
	r.start()
	var outs []string
	for i := 0; i < 4; i++ {
		// The duration in the error changes every run; it is still the same failure.
		outs = append(outs, r.loopCall("npm test", strings.Replace(loopErr, "4187", strings.Repeat("9", i+1), 1)))
	}
	if outs[0] != "" || outs[1] != "" || outs[3] != "" {
		t.Fatalf("only the third failure gets the note: %q", outs)
	}
	var v failureReply
	if err := json.Unmarshal([]byte(outs[2]), &v); err != nil || v.H.Event != "PostToolUseFailure" ||
		!strings.Contains(v.H.Context, "same failure 3 times in a row") {
		t.Fatalf("third failure: %q err=%v", outs[2], err)
	}
	if got := strings.Join(kinds(r.events()), ","); got != "advised,failed_again" {
		t.Fatalf("events = %s", got)
	}
}

func TestRepeatFailureDifferentErrorsOrASuccessDoNotTrigger(t *testing.T) {
	noCallClock(t)
	r := newRig(t, nil)
	r.snapshot(Snapshot{States: map[string]string{config.OptimizerHookRepeatFailure: "on"}})
	r.start()
	for _, c := range []struct{ cmd, err string }{
		{"npm test", loopErr},
		{"npm test", "Exit code 1\nTypeError: app.listen is not a function"},
		{"npm test", loopErr},
		{"npm test", loopErr},
		{"npm test", ""}, // a success ends the streak
		{"npm test", loopErr},
		{"npm test", loopErr},
	} {
		if out := r.loopCall(c.cmd, c.err); out != "" {
			t.Fatalf("%q -> %q", c.err, out)
		}
	}
	if ev := r.events(); len(ev) != 0 {
		t.Fatalf("events = %v", kinds(ev))
	}
}

func TestRepeatFailureShadowAddsNothing(t *testing.T) {
	noCallClock(t)
	r := newRig(t, map[string]string{config.OptimizerHookRepeatFailure: "shadow"})
	r.start()
	for i := 0; i < 3; i++ {
		if out := r.loopCall("npm test", loopErr); out != "" {
			t.Fatalf("shadow must not answer: %q", out)
		}
	}
	if got := strings.Join(kinds(r.events()), ","); got != "would_advise" {
		t.Fatalf("events = %s", got)
	}
}

func TestRepeatFailureOffOrUnpinnedDoesNothing(t *testing.T) {
	noCallClock(t)
	r := newRig(t, nil)
	r.start() // pinned off
	r.snapshot(Snapshot{States: map[string]string{config.OptimizerHookRepeatFailure: "on"}})
	for i := 0; i < 3; i++ {
		if out := r.loopCall("npm test", loopErr); out != "" {
			t.Fatalf("a session that started with it off must not answer: %q", out)
		}
	}
	if ev := r.events(); len(ev) != 0 {
		t.Fatalf("events = %v", kinds(ev))
	}
}

// Neither the command nor its error reaches any file Trove writes (rule 7).
func TestRepeatFailureStoresNoCommandOrError(t *testing.T) {
	noCallClock(t)
	r := newRig(t, map[string]string{config.OptimizerHookRepeatFailure: "on"})
	r.start()
	const cmd, secret = "deploy --token=tk_live_7f3a", "Exit code 1\nrejected token tk_live_7f3a for host build-runner"
	for i := 0; i < 4; i++ {
		r.loopCall(cmd, secret)
	}
	err := filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, s := range []string{"tk_live", "deploy", "rejected", "build-runner"} {
			if strings.Contains(string(b), s) {
				t.Errorf("%s holds %q", p, s)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
