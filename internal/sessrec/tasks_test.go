package sessrec_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/sessrec"
)

// testID is what the stub matcher gives `go test ./...`, standing in for hooks.TestMatcher.
const testID = "ab01"

func matchGoTest(cmd string) (string, bool) {
	if strings.Join(strings.Fields(cmd), " ") == "go test ./..." {
		return testID, true
	}
	return "", false
}

// step is one turn of a synthetic session.
type step struct {
	tools  []logs.ToolCall
	prompt bool // the turn follows a user prompt
}

func bash(cmd string) logs.ToolCall {
	return logs.ToolCall{Name: "Bash", Command: cmd, ResultBytes: 10}
}
func bashErr(cmd string) logs.ToolCall {
	return logs.ToolCall{Name: "Bash", Command: cmd, ResultBytes: 10, Error: true}
}
func edit(p string) logs.ToolCall   { return logs.ToolCall{Name: "Edit", Path: p, ResultBytes: 5} }
func tools(c ...logs.ToolCall) step { return step{tools: c} }

func session(source string, steps ...step) []logs.Event {
	evs := make([]logs.Event, len(steps))
	for i, st := range steps {
		e := logs.Event{
			Source: source, SessionKey: "c-0001", RequestKey: fmt.Sprintf("r%02d", i), Turn: i + 1,
			TS: int64(1_000_000 + i*1000), Model: "claude-opus-5-5", Input: 10, CacheRead: 100, Output: 20,
			Phase: logs.PhaseToolResult, Tools: st.tools,
		}
		if st.prompt || i == 0 {
			e.Phase = logs.PhasePrompt
		}
		evs[i] = e
	}
	return evs
}

func split(t *testing.T, evs []logs.Event) []sessrec.Task {
	t.Helper()
	s := oneSession(t, sessrec.FromEvents(evs, sessrec.ObservesFor(evs[0].Source)))
	return sessrec.SplitTasks(s, sessrec.NewEventView(evs, matchGoTest))
}

type span struct {
	first, last int
	end         string
}

func spans(ts []sessrec.Task) []span {
	out := make([]span, len(ts))
	for i, t := range ts {
		out[i] = span{t.FirstTurn, t.LastTurn, t.EndedBy}
	}
	return out
}

func TestTwoCommitsMakeThreeTasks(t *testing.T) {
	ts := split(t, session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(bash(`git add a.go && git commit -m "first"`)),
		tools(edit("/w/b.go")),
		tools(bash(`git commit -am second`)),
		tools(edit("/w/c.go"), bashErr("false")),
	))
	want := []span{{1, 2, sessrec.EndCommit}, {3, 4, sessrec.EndCommit}, {5, 5, sessrec.EndOpen}}
	if got := spans(ts); !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %+v, want %+v", got, want)
	}
	for i, task := range ts {
		if task.Index != i+1 || task.Session != "c-0001" {
			t.Errorf("task %d: index %d session %q", i, task.Index, task.Session)
		}
	}
	if u := ts[0].Usage; u != (sessrec.Usage{Input: 20, CacheRead: 200, Output: 40}) || ts[0].Turns != 2 || ts[0].ToolOutBytes != 15 {
		t.Errorf("first task totals: %+v turns %d bytes %d", u, ts[0].Turns, ts[0].ToolOutBytes)
	}
	if ts[2].ToolErrors != 1 || ts[0].ToolErrors != 0 {
		t.Errorf("tool errors = %d, %d; want 0, 1", ts[0].ToolErrors, ts[2].ToolErrors)
	}
}

func TestTaskEndsAtThePassNotTheFailure(t *testing.T) {
	ts := split(t, session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(bashErr("go test ./...")),
		tools(edit("/w/b.go")),
		tools(bash("go  test ./...")),
		tools(bash("ls")),
	))
	want := []span{{1, 4, sessrec.EndTestsPassed}, {5, 5, sessrec.EndOpen}}
	if got := spans(ts); !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %+v, want %+v", got, want)
	}
	if ts[0].TestRuns != 2 || !ts[0].TestsPassedAtEnd || ts[1].TestRuns != 0 || ts[1].TestsPassedAtEnd {
		t.Errorf("test runs: %+v", ts)
	}
}

func TestCommitDetection(t *testing.T) {
	cases := []struct {
		cmd    string
		failed bool
		want   bool
	}{
		{"git commit -m x", false, true},
		{"git commit --amend --no-edit", false, true},
		{"git -C repo commit -m x", false, true},
		{"/usr/bin/git -c user.name=x --no-pager commit", false, true},
		{"GIT_AUTHOR_DATE=now git commit -m x", false, true},
		{"cd repo; git add -A && git commit -m 'a; b'", false, true},
		{"git commit -m \"$(cat <<'EOF'\nfix: thing\n\nbody\nEOF\n)\"", false, true},
		{`echo "git commit"`, false, false},
		{`echo git commit`, false, false},
		{"git log --grep commit", false, false},
		{"git -C commit status", false, false},
		{"# git commit\nls", false, false},
		{"git commit -m x", true, false}, // the commit failed
		{`git commit -m "unclosed`, false, false},
	}
	for _, c := range cases {
		call := bash(c.cmd)
		call.Error = c.failed
		ts := split(t, session(logs.SourceClaudeCode, tools(call), tools(bash("ls"))))
		if got := ts[0].EndedBy == sessrec.EndCommit; got != c.want {
			t.Errorf("%q (error %v): commit = %v, want %v", c.cmd, c.failed, got, c.want)
		}
	}
}

func TestRedoAfterCommit(t *testing.T) {
	ts := split(t, session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(bash("git commit -m x")), // turn 2: window covers turns 3-7
		tools(edit("/w/other.go")),
		tools(edit("/w/a.go")), // redo
		tools(edit("/w/a.go")), // same window: not counted again
	))
	if len(ts) != 2 || ts[0].Redo != 1 || ts[1].Redo != 0 {
		t.Fatalf("redo = %+v, want 1 on the committed task", ts)
	}

	late := []step{tools(edit("/w/a.go")), tools(bash("git commit -m x"))}
	for range sessrec.RedoWindow {
		late = append(late, tools(bash("ls")))
	}
	late = append(late, tools(edit("/w/a.go")))
	if ts := split(t, session(logs.SourceClaudeCode, late...)); ts[0].Redo != 0 {
		t.Errorf("edit %d turns after the commit counted as a redo", sessrec.RedoWindow+1)
	}
}

func TestRedoByTestRerunAndClaimedFix(t *testing.T) {
	ts := split(t, session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(bash("go test ./...")), // passes: task 1 ends
		tools(bash("go test ./...")), // the same test again: redo of task 1
	))
	if len(ts) != 2 || ts[0].Redo != 1 {
		t.Errorf("test re-run: %+v", ts)
	}

	ts = split(t, session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(), // the agent hands back: a claimed fix
		step{tools: []logs.ToolCall{edit("/w/a.go")}, prompt: true},
	))
	if len(ts) != 1 || ts[0].EndedBy != sessrec.EndOpen || ts[0].Redo != 1 {
		t.Errorf("claimed fix: %+v", ts)
	}
}

func TestHookTestRunsEndTasks(t *testing.T) {
	evs := session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(bash("make check")), // not on the stub allowlist; the hook saw it pass
		tools(bash("ls")),
	)
	s := oneSession(t, sessrec.FromEvents(evs, sessrec.ClaudeCode))
	s.Tests = &sessrec.Tests{Runs: 1, Passed: 1, List: []sessrec.TestRun{{TS: evs[1].TS + 500, Cmd: "cd02", Passed: true}}}
	ts := sessrec.SplitTasks(s, sessrec.NewEventView(evs, nil))
	want := []span{{1, 2, sessrec.EndTestsPassed}, {3, 3, sessrec.EndOpen}}
	if got := spans(ts); !reflect.DeepEqual(got, want) || ts[0].TestRuns != 1 || !ts[0].TestsPassedAtEnd {
		t.Errorf("tasks = %+v, want %+v", ts, want)
	}
}

func TestNoCommandTextIsOneOpenTask(t *testing.T) {
	steps := []step{tools(edit("/w/a.go")), tools(bash("git commit -m x")), tools(bash("go test ./..."))}
	evs := session(logs.SourceClaudeCode, steps...)
	s := oneSession(t, sessrec.FromEvents(evs, sessrec.ClaudeCode))
	s.Tests = &sessrec.Tests{Runs: 1, Passed: 1, List: []sessrec.TestRun{{TS: evs[2].TS + 1, Passed: true}}}
	for name, view := range map[string]sessrec.CommandView{
		"nil view":     nil,
		"text dropped": sessrec.NewEventView(session(logs.SourceClaudeCode, tools(), tools(), tools()), matchGoTest),
	} {
		ts := sessrec.SplitTasks(s, view)
		if len(ts) != 1 || ts[0].EndedBy != sessrec.EndOpen || ts[0].Turns != 3 || ts[0].TestRuns != 1 {
			t.Errorf("%s: %+v, want one open task of 3 turns", name, ts)
		}
	}
	// Codex: its parser keeps no command text.
	cx := session(logs.SourceCodex, tools(logs.ToolCall{Name: "shell"}), tools(logs.ToolCall{Name: "shell"}))
	if ts := split(t, cx); len(ts) != 1 || ts[0].EndedBy != sessrec.EndOpen {
		t.Errorf("codex: %+v", ts)
	}
}

// No command text or path reaches a Task or its JSON, and a Task has no string field but the hashed
// session key and the ended_by code.
func TestNoCommandTextInTasks(t *testing.T) {
	evs := session(logs.SourceClaudeCode,
		tools(edit("/w/"+canary+".go")),
		tools(bash(`git commit -m "`+canary+`"`)),
		tools(bash("go test ./... # "+canary), edit("/w/"+canary+".go")),
		tools(bash("echo "+canary)),
	)
	ts := split(t, evs)
	b, err := json.Marshal(ts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), canary) || strings.Contains(fmt.Sprintf("%+v", ts), canary) {
		t.Fatalf("command text reached a task: %s", b)
	}
	v := sessrec.NewEventView(evs, matchGoTest)
	//nolint:staticcheck // SA9005 is the point: a view has no exported fields, so it must marshal without its text.
	if vb, _ := json.Marshal(v); strings.Contains(string(vb), canary) {
		t.Errorf("view marshals its text: %s", vb)
	}
	strs := map[string]bool{}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, prefix string) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			switch f.Type.Kind() {
			case reflect.String:
				strs[prefix+f.Name] = true
			case reflect.Struct:
				walk(f.Type, prefix+f.Name+".")
			case reflect.Int, reflect.Int64, reflect.Bool:
			default:
				t.Errorf("field %s%s has kind %s", prefix, f.Name, f.Type.Kind())
			}
		}
	}
	walk(reflect.TypeOf(sessrec.Task{}), "")
	if !reflect.DeepEqual(strs, map[string]bool{"Session": true, "EndedBy": true}) {
		t.Errorf("string fields = %v", strs)
	}
	for _, task := range ts {
		switch task.EndedBy {
		case sessrec.EndCommit, sessrec.EndTestsPassed, sessrec.EndOpen:
		default:
			t.Errorf("ended_by = %q", task.EndedBy)
		}
	}
}
