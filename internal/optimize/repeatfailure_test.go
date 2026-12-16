package optimize

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/technique"
)

// step is one Bash call as the hooks hand it to hook_repeat_failure.
type step struct {
	cmd, err string // err "" is a success
	ctx      string // the context window ("" main, else a hashed subagent id)
}

// runSteps feeds the steps to a fresh ledger and returns the decision kind of each ("" for none) and its message.
func runSteps(t *testing.T, mode string, steps []step) (kinds, msgs []string) {
	t.Helper()
	l := newMemLedger()
	for _, s := range steps {
		sess := Session{Ledger: l, Mode: mode, Now: time.Unix(1_800_000_000, 0), Context: s.ctx, Outcome: OutcomeSucceeded}
		var out ToolOutput
		if s.err != "" {
			sess.Outcome = OutcomeFailed
			out = ToolOutput{IsError: true, Parts: []Part{{Text: s.err}}}
		}
		res, rep := RepeatFailure{}.TransformOutput(context.Background(), bashCall(s.cmd), out, sess)
		if rep.Err != "" {
			t.Fatalf("report error %q", rep.Err)
		}
		if len(res.Parts) != len(out.Parts) || (len(out.Parts) > 0 && res.Parts[0].Text != out.Parts[0].Text) {
			t.Fatal("the output was changed; this hook only adds a note")
		}
		k, m := "", ""
		if rep.Decision != nil {
			k, m = rep.Decision.Kind, rep.Decision.Message
		}
		kinds, msgs = append(kinds, k), append(msgs, m)
	}
	return kinds, msgs
}

const goFail = "Exit code 1\n--- FAIL: TestParse (0.01s)\n    parse_test.go:42: got 3, want 4\nFAIL\nFAIL\texample.com/p\t0.213s"

func TestRepeatFailureNotesTheThirdSameFailureInARow(t *testing.T) {
	missing := "Exit code 1\nError: Cannot find module 'express'"
	cases := []struct {
		name  string
		mode  string
		steps []step
		want  []string
	}{
		{"three same failures", config.StateOn,
			[]step{{cmd: "go test ./p", err: goFail}, {cmd: "go test ./p", err: goFail}, {cmd: "go test ./p", err: goFail}},
			[]string{"", "", KindAdvised}},
		{"shadow counts and adds nothing", config.StateShadow,
			[]step{{cmd: "go test ./p", err: goFail}, {cmd: "go test ./p", err: goFail}, {cmd: "go test ./p", err: goFail}},
			[]string{"", "", KindWouldAdvise}},
		{"timings, line numbers and temp ids differ but it is the same failure", config.StateOn,
			[]step{
				{cmd: "go test ./p", err: goFail + "\n/tmp/go-build3518832/b001 at 0xc000123abc run deadbeefcafe1234"},
				{cmd: "go  test   ./p", err: strings.NewReplacer("0.01s", "0.03s", ":42:", ":44:", "0.213s", "0.198s").Replace(goFail) +
					"\n/tmp/go-build77/b001 at 0xc0000fe010 run 0123456789abcdef"},
				{cmd: "go test ./p", err: goFail + "\n/tmp/go-build9/b001 at 0x1f run a1b2c3d4e5f60718"},
			},
			[]string{"", "", KindAdvised}},
		{"different errors do not trigger", config.StateOn,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: "Exit code 1\nTypeError: x is not a function"}, {cmd: "npm test", err: missing}},
			[]string{"", "", ""}},
		{"a different exit status is a different failure", config.StateOn,
			[]step{{cmd: "make", err: "Exit code 2\nmake: *** [all] Error"}, {cmd: "make", err: "Exit code 2\nmake: *** [all] Error"}, {cmd: "make", err: "Killed\nmake: *** [all] Error"}},
			[]string{"", "", ""}},
		{"a different command between ends the streak", config.StateOn,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "npm run build", err: missing}, {cmd: "npm test", err: missing}},
			[]string{"", "", "", ""}},
		{"a success between ends the streak", config.StateOn,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "ls"}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}},
			[]string{"", "", "", "", ""}},
		{"once per streak, and a fourth failure is counted", config.StateOn,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}},
			[]string{"", "", KindAdvised, KindFailedAgain, ""}},
		{"a fourth failure is counted in shadow too", config.StateShadow,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}},
			[]string{"", "", KindWouldAdvise, KindFailedAgain}},
		{"each subagent has its own streak", config.StateOn,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: missing, ctx: "a1"}, {cmd: "npm test", err: missing}, {cmd: "npm test", err: missing, ctx: "a1"}, {cmd: "npm test", err: missing}},
			[]string{"", "", "", "", KindAdvised}},
		{"a success in a subagent does not end the main streak", config.StateOn,
			[]step{{cmd: "npm test", err: missing}, {cmd: "npm test", err: missing}, {cmd: "ls", ctx: "a1"}, {cmd: "npm test", err: missing}},
			[]string{"", "", "", KindAdvised}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, msgs := runSteps(t, c.mode, c.steps)
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Fatalf("kinds %q, want %q", got, c.want)
			}
			for i, k := range got {
				if want := map[bool]string{true: repeatFailureNote}[k == KindAdvised]; msgs[i] != want {
					t.Fatalf("call %d (%s): message %q, want %q", i+1, k, msgs[i], want)
				}
			}
		})
	}
}

func TestRepeatFailureActsOnlyWhenTheOutcomeIsKnown(t *testing.T) {
	l := newMemLedger()
	out := ToolOutput{IsError: true, Parts: []Part{{Text: goFail}}}
	for _, c := range []struct {
		name string
		call ToolCall
		s    Session
	}{
		{"no outcome (post_tool_output, the plugin)", bashCall("go test ./p"), Session{Ledger: l, Mode: config.StateOn}},
		{"not Bash", ToolCall{Name: "Grep", Input: json.RawMessage(`{"pattern":"x"}`)}, Session{Ledger: l, Mode: config.StateOn, Outcome: OutcomeFailed}},
		{"no ledger", bashCall("go test ./p"), Session{Mode: config.StateOn, Outcome: OutcomeFailed}},
		{"empty command", bashCall("  "), Session{Ledger: l, Mode: config.StateOn, Outcome: OutcomeFailed}},
	} {
		for range RepeatFailureAt + 1 {
			if _, rep := (RepeatFailure{}).TransformOutput(context.Background(), c.call, out, c.s); rep.Decision != nil || rep.Err != "" {
				t.Fatalf("%s: %+v", c.name, rep)
			}
		}
	}
	if len(l.m) != 0 {
		t.Fatalf("the ledger was written: %v", l.m)
	}
}

// The ledger holds a hash and a count, never the command or the error (rule 7).
func TestRepeatFailureKeepsOnlyAHash(t *testing.T) {
	l := newMemLedger()
	s := Session{Ledger: l, Mode: config.StateOn, Outcome: OutcomeFailed, Now: time.Unix(1_800_000_000, 0)}
	RepeatFailure{}.TransformOutput(context.Background(), bashCall("deploy --token=s3cret"), ToolOutput{IsError: true, Parts: []Part{{Text: "Exit code 1\nbad token s3cret"}}}, s)
	b, _ := json.Marshal(l.m)
	if strings.Contains(string(b), "s3cret") || strings.Contains(string(b), "deploy") || len(l.m) != 1 {
		t.Fatalf("ledger %s", b)
	}
}

func TestRepeatFailureLedgerSaveErrorIsReported(t *testing.T) {
	l := newMemLedger()
	l.saveErr = context.DeadlineExceeded
	s := Session{Ledger: l, Mode: config.StateOn, Outcome: OutcomeFailed}
	if _, rep := (RepeatFailure{}).TransformOutput(context.Background(), bashCall("make"), ToolOutput{IsError: true, Parts: []Part{{Text: "Exit code 2"}}}, s); rep.Err != "ledger" {
		t.Fatalf("%+v", rep)
	}
}

// The registry declares what the note costs per use (rule 15); the note must stay within it, and the technique is T2.
func TestRepeatFailureNoteFitsItsDeclaredOverhead(t *testing.T) {
	const wrapper = 68 // Claude Code's system-reminder wrapper, as for hook_edit_batch
	tq, ok := technique.Get(config.OptimizerHookRepeatFailure)
	if !ok || tq.UseOverhead == nil {
		t.Fatal("hook_repeat_failure has no per-use overhead in the registry")
	}
	if got := EstTokens(int64(len(repeatFailureNote) + wrapper)); got > int64(*tq.UseOverhead) {
		t.Errorf("%d tokens, declared %d", got, *tq.UseOverhead)
	}
	if tq.Tier != technique.T2 {
		t.Errorf("tier %v, want T2", tq.Tier)
	}
	if !strings.Contains(repeatFailureNote, "3 times") || RepeatFailureAt != 3 {
		t.Error("the note names the count it fires at")
	}
	if len(repeatFailureNote) != 85 {
		t.Errorf("the note is %d bytes; registry.go's comment on repeatFailureTokens says 85", len(repeatFailureNote))
	}
}
