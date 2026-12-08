package stress

import (
	"context"
	"sort"
	"time"

	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/logs/cchistory"
	"github.com/usetrove/trove/internal/sessrec"
)

// The tasks of a replayed session, from the session record's task split (sessrec.SplitTasks): a task ends at the
// first passing allowlisted test run or successful git commit; what follows the last one is "open". The command
// text the split reads stays in memory inside sessrec; the replay keeps only when each task started and whether it
// was closed.

// taskSpan is one task of a replayed session, in memory only.
type taskSpan struct {
	start  time.Time
	closed bool
}

// replayTasks splits the session in one log into tasks. A log the history parser cannot read, or one without
// turns, is one open task. The allowlisted test commands are those of the session's working directory, read as
// the hooks read them (hooks.TestMatcher); a directory that is gone matches no test command, so only commits end
// its tasks.
func replayTasks(path, cwd string) []taskSpan {
	src := &cchistory.Source{}
	var events []logs.Event
	// MTime 0: a replayed log is never treated as still being written, so no request is held back.
	f := logs.File{Source: logs.SourceClaudeCode, Path: path, Key: shortHash(path)}
	if _, _, err := src.Parse(context.Background(), f, logs.Checkpoint{}, func(e logs.Event) { events = append(events, e) }); err != nil || len(events) == 0 {
		return []taskSpan{{}}
	}
	var match func(string) (string, bool)
	if cwd != "" {
		match = hooks.TestMatcher(cwd)
	}
	view := sessrec.NewEventView(events, match)
	var out []taskSpan
	for _, s := range sessrec.FromEvents(events, sessrec.ClaudeCode) {
		ts := map[int]int64{}
		for _, t := range s.Turns {
			ts[t.N] = t.TS
		}
		for _, t := range sessrec.SplitTasks(s, view) {
			out = append(out, taskSpan{start: time.UnixMilli(ts[t.FirstTurn]), closed: t.EndedBy != sessrec.EndOpen})
		}
	}
	if len(out) == 0 {
		return []taskSpan{{}}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	out[0].start = time.Time{} // anything before the first task's first turn (the opening prompt) belongs to it
	return out
}

// taskAt is the index of the task running at t: the last one that started at or before it.
func taskAt(tasks []taskSpan, t time.Time) int {
	i := sort.Search(len(tasks), func(i int) bool { return tasks[i].start.After(t) })
	return max(0, i-1)
}
