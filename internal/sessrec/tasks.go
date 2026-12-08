package sessrec

import (
	"math"
	"path"
	"strings"

	"github.com/usetrove/trove/internal/features"
	"github.com/usetrove/trove/internal/logs"
)

// RedoWindow is how many turns after a task end or a claimed fix are watched for a redo: the same
// file edited again or the same test command run again. Five turns covers the agent's next reply or
// two (a reply is often a read, an edit and a check) without reaching into unrelated later work. It
// is a first guess, not a measured value; change it here only, and the redo counts change with it.
const RedoWindow = 5

// How a task ended.
const (
	EndTestsPassed = "tests_passed" // an allowlisted test run passed
	EndCommit      = "commit"       // a git commit ran without error
	EndOpen        = "open"         // the session ended, or no command text was available to tell
)

// Task is a run of turns in one session that ends at the first passing allowlisted test run or
// successful git commit, whichever comes first. Turns after the last such event, or every turn of a
// session whose commands cannot be read, form an "open" task. Numbers, hashes and codes only.
type Task struct {
	Session   string `json:"session"`    // the session's hashed key
	Index     int    `json:"index"`      // 1-based position in the session
	FirstTurn int    `json:"first_turn"` // Turn.N of its first turn
	LastTurn  int    `json:"last_turn"`  // Turn.N of its last turn
	EndedBy   string `json:"ended_by"`   // EndTestsPassed, EndCommit or EndOpen
	Turns     int    `json:"turns"`

	Usage        Usage `json:"usage"`
	ToolOutBytes int64 `json:"tool_output_bytes"`
	ToolErrors   int   `json:"tool_errors"`
	// TestRuns counts allowlisted test runs in the task; TestsPassedAtEnd says the last one passed
	// (false when there was none).
	TestRuns         int  `json:"test_runs"`
	TestsPassedAtEnd bool `json:"tests_passed_at_end"`
	// Redo counts this task's end and its claimed fixes that were followed, within RedoWindow turns,
	// by an edit to a file the task had edited or a run of a test command it had run. At most one
	// per end or claim.
	Redo int `json:"redo"`
}

// Usage is a sum of the turns' disjoint usage buckets.
type Usage struct {
	Input        int64 `json:"input"`
	CacheWrite5m int64 `json:"cache_write_5m"`
	CacheWrite1h int64 `json:"cache_write_1h"`
	CacheWriteNA int64 `json:"cache_write_na"`
	CacheRead    int64 `json:"cache_read"`
	Output       int64 `json:"output"`
}

func (u *Usage) add(t Turn) {
	u.Input += t.Input
	u.CacheWrite5m += t.CacheWrite5m
	u.CacheWrite1h += t.CacheWrite1h
	u.CacheWriteNA += t.CacheWriteNA
	u.CacheRead += t.CacheRead
	u.Output += t.Output
}

// CommandView gives in-memory access to the text behind a session's tool calls, which a record never
// holds. SplitTasks reads it while it runs and keeps nothing from it but hashes it compares in memory
// and the ended_by code. A view must never be stored or marshalled.
type CommandView interface {
	// Command is the command text of call tool (0-based) of turn n (Turn.N) of the session with this
	// agent and key; "" when it is not a Bash call or the text is unknown.
	Command(agent, session string, n, tool int) string
	// Path is the file path that call edits; "" when it is not an edit or the path is unknown.
	Path(agent, session string, n, tool int) string
	// TestCommand says whether a command is an allowlisted test command, with its id: the hash
	// test_runs.cmd_hash keeps for it.
	TestCommand(command string) (id string, ok bool)
}

// EventView is a CommandView over parsed history events (logs.ToolCall.Command and Path, which only
// the Claude Code parser fills).
type EventView struct {
	calls map[[2]string][][]callText // (agent, session key) -> turn index -> tool index
	match func(string) (string, bool)
}

type callText struct{ cmd, path string }

// NewEventView indexes the command text and edit paths of events, in the turn order FromEvents gives
// the same events. match recognizes allowlisted test commands (hooks.TestMatcher); nil matches none.
func NewEventView(events []logs.Event, match func(string) (string, bool)) *EventView {
	groups := map[[2]string][]logs.Event{}
	for _, e := range events {
		k := [2]string{e.Source, e.SessionKey}
		groups[k] = append(groups[k], e)
	}
	v := &EventView{calls: make(map[[2]string][][]callText, len(groups)), match: match}
	for k, evs := range groups {
		sortEvents(evs)
		turns := make([][]callText, len(evs))
		for i, e := range evs {
			turns[i] = make([]callText, len(e.Tools))
			for j, c := range e.Tools {
				turns[i][j] = callText{cmd: c.Command, path: c.Path}
			}
		}
		v.calls[k] = turns
	}
	return v
}

func (v *EventView) call(agent, session string, n, tool int) callText {
	turns := v.calls[[2]string{agent, session}]
	if n < 1 || n > len(turns) || tool < 0 || tool >= len(turns[n-1]) {
		return callText{}
	}
	return turns[n-1][tool]
}

// Command implements CommandView.
func (v *EventView) Command(agent, session string, n, tool int) string {
	return v.call(agent, session, n, tool).cmd
}

// Path implements CommandView.
func (v *EventView) Path(agent, session string, n, tool int) string {
	return v.call(agent, session, n, tool).path
}

// TestCommand implements CommandView.
func (v *EventView) TestCommand(command string) (string, bool) {
	if v.match == nil {
		return "", false
	}
	return v.match(command)
}

// testHit is one test run placed at a turn.
type testHit struct {
	id     string
	passed bool
	at     int // tool index; math.MaxInt for a hook-recorded run, which comes after the turn's calls
}

// turnFacts is what SplitTasks reads from one turn's calls. Hashes only.
type turnFacts struct {
	commitAt int // tool index of the first successful git commit; -1 for none
	tests    []testHit
	edits    []uint64 // features.HashPath of the paths edited without error
}

// SplitTasks splits a session into tasks (see Task). The view is read in memory only. When it has no
// command text or edit path for any of the session's calls (a nil view, a session loaded from the
// database, or an agent whose parser keeps none), the whole session is one open task.
//
// Test runs come from the hook (s.Tests.List) when it recorded any for the session; otherwise from
// the history, as Bash calls the view's TestCommand recognizes, passing when the call had no error.
// A hook run is placed at the last turn that started before it. In one turn a commit and a passing
// run end the task together; ended_by names the one whose call came first, and a hook run counts as
// after every call of its turn.
//
// A claimed fix is the turn just before the user's next prompt, when the task has edited a file since
// the previous claim or task start: the agent handed back saying it was done. It is read from turn
// phases alone, so agents that do not report phases have no claims.
func SplitTasks(s Session, cmds CommandView) []Task {
	if len(s.Turns) == 0 {
		return nil
	}
	facts, hasText := readFacts(s, cmds)

	var tasks []Task
	cur := Task{Session: s.Key, Index: 1, FirstTurn: s.Turns[0].N, EndedBy: EndOpen}
	curEdits, curTests := map[uint64]bool{}, map[string]bool{}
	editedSinceClaim := false

	type window struct {
		owner int // index of the task the redo is counted against
		until int // last turn index watched
		edits map[uint64]bool
		tests map[string]bool
	}
	var windows []window
	redo := map[int]int{}
	open := func(at int) {
		w := window{owner: len(tasks), until: at + RedoWindow, edits: map[uint64]bool{}, tests: map[string]bool{}}
		for k := range curEdits {
			w.edits[k] = true
		}
		for k := range curTests {
			w.tests[k] = true
		}
		windows = append(windows, w)
	}

	for i, t := range s.Turns {
		f := facts[i]
		// A redo is checked against windows opened at earlier turns, before this turn's own events.
		kept := windows[:0]
		for _, w := range windows {
			if i > w.until {
				continue
			}
			if redid(f, w.edits, w.tests) {
				redo[w.owner]++
				continue // one per window
			}
			kept = append(kept, w)
		}
		windows = kept

		cur.Turns++
		cur.LastTurn = t.N
		cur.Usage.add(t)
		for _, tc := range t.Tools {
			cur.ToolOutBytes += tc.ResultBytes
			if tc.Error {
				cur.ToolErrors++
			}
		}
		passAt := math.MaxInt
		passed := false
		for _, h := range f.tests {
			cur.TestRuns++
			cur.TestsPassedAtEnd = h.passed
			if h.id != "" {
				curTests[h.id] = true
			}
			if h.passed && !passed {
				passed, passAt = true, h.at
			}
		}
		for _, e := range f.edits {
			curEdits[e] = true
			editedSinceClaim = true
		}

		end := ""
		switch {
		case !hasText: // the hook's test runs are still counted, but the session is not split
		case f.commitAt >= 0 && (!passed || f.commitAt < passAt):
			end = EndCommit
		case passed:
			end = EndTestsPassed
		}
		if end != "" {
			open(i)
			cur.EndedBy = end
			tasks = append(tasks, cur)
			if i+1 < len(s.Turns) {
				cur = Task{Session: s.Key, Index: len(tasks) + 1, FirstTurn: s.Turns[i+1].N, EndedBy: EndOpen}
			} else {
				cur = Task{}
			}
			curEdits, curTests = map[uint64]bool{}, map[string]bool{}
			editedSinceClaim = false
			continue
		}
		if hasText && editedSinceClaim && i+1 < len(s.Turns) && s.Turns[i+1].Phase == logs.PhasePrompt {
			open(i)
			editedSinceClaim = false
		}
	}
	if cur.Turns > 0 {
		tasks = append(tasks, cur)
	}
	for owner, n := range redo {
		tasks[owner].Redo += n
	}
	return tasks
}

func redid(f turnFacts, edits map[uint64]bool, tests map[string]bool) bool {
	for _, e := range f.edits {
		if edits[e] {
			return true
		}
	}
	for _, h := range f.tests {
		if h.id != "" && tests[h.id] {
			return true
		}
	}
	return false
}

// readFacts reads each turn's commits, test runs and edits through the view. The text it reads is
// dropped as soon as each call is looked at. hasText is false when no call had command text or an
// edit path.
func readFacts(s Session, cmds CommandView) ([]turnFacts, bool) {
	facts := make([]turnFacts, len(s.Turns))
	hasText := false
	for i, t := range s.Turns {
		f := turnFacts{commitAt: -1}
		for j, tc := range t.Tools {
			if cmds == nil {
				break
			}
			if cmd := cmds.Command(s.Agent, s.Key, t.N, j); strings.TrimSpace(cmd) != "" {
				hasText = true
				if !tc.Error && f.commitAt < 0 && isGitCommit(cmd) {
					f.commitAt = j
				}
				if id, ok := cmds.TestCommand(cmd); ok {
					f.tests = append(f.tests, testHit{id: cleanHash(id), passed: !tc.Error, at: j})
				}
			}
			if p := cmds.Path(s.Agent, s.Key, t.N, j); p != "" {
				hasText = true
				if !tc.Error {
					f.edits = append(f.edits, features.HashPath(p))
				}
			}
		}
		facts[i] = f
	}
	if s.Tests != nil && len(s.Tests.List) > 0 {
		// The hook saw the exit codes: use its runs instead of the history's, so none counts twice.
		for i := range facts {
			facts[i].tests = nil
		}
		for _, r := range s.Tests.List {
			at := 0
			for i, t := range s.Turns {
				if t.TS <= r.TS {
					at = i
				}
			}
			facts[at].tests = append(facts[at].tests, testHit{id: r.Cmd, passed: r.Passed, at: math.MaxInt})
		}
	}
	return facts, hasText
}

// isGitCommit says whether a shell command line runs `git commit` as one of its simple commands. It
// splits the line into words the way a shell does for plain cases (quotes, backslashes, and ; & | ( )
// and newlines between commands) and never matches text inside a quoted argument, so
// `echo "git commit"` is not a commit. Leading VAR=value assignments and git's global options
// (-C <dir>, -c <key=value>, --no-pager, ...) are skipped.
func isGitCommit(cmd string) bool {
	for _, words := range shellCommands(cmd) {
		i := 0
		for i < len(words) && isAssignment(words[i]) {
			i++
		}
		if i >= len(words) || path.Base(words[i]) != "git" {
			continue
		}
		for i++; i < len(words); i++ {
			w := words[i]
			if gitOptWithArg[w] {
				i++
				continue
			}
			if strings.HasPrefix(w, "-") {
				continue
			}
			if w == "commit" {
				return true
			}
			break
		}
	}
	return false
}

// gitOptWithArg are git's global options that take the next word as their value.
var gitOptWithArg = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--config-env": true, "--super-prefix": true,
}

func isAssignment(w string) bool {
	name, _, ok := strings.Cut(w, "=")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// shellCommands splits a command line into simple commands, each a list of words. A line with an
// unclosed quote gives nothing: it would not have run as written.
func shellCommands(line string) [][]string {
	var out [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(words) > 0 {
			out = append(out, words)
			words = nil
		}
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil
			}
			cur.WriteString(string(rs[i+1 : j]))
			inWord, i = true, j
		case r == '"':
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil
			}
			inWord, i = true, j
		case r == '\\':
			if i+1 < len(rs) {
				i++
				if rs[i] != '\n' {
					cur.WriteRune(rs[i])
					inWord = true
				}
			}
		case r == '#' && !inWord:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			endCmd()
		case r == ' ' || r == '\t':
			endWord()
		case strings.ContainsRune(";&|()\n\r", r):
			endCmd()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	endCmd()
	return out
}
