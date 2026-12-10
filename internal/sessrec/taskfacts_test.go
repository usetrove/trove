package sessrec_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/sessrec"
	"github.com/usetrove/trove/internal/store"
)

// eventSource is a logs.Source that hands the ingester fixed events, so a test goes through the real write path.
type eventSource struct{ events []logs.Event }

func (eventSource) Name() string { return logs.SourceClaudeCode }
func (eventSource) Discover(context.Context, []string) ([]logs.File, error) {
	return []logs.File{{Source: logs.SourceClaudeCode, Path: "mem", Key: "f1", Size: 1, MTime: 1}}, nil
}
func (s eventSource) Parse(_ context.Context, _ logs.File, cp logs.Checkpoint, emit func(logs.Event)) (logs.Checkpoint, logs.Stats, error) {
	for _, e := range s.events {
		emit(e)
	}
	cp.Offset = 1
	return cp, logs.Stats{}, nil
}

// The task split of a session read back from the database matches the split of the same session read from its log:
// the edit keys and commit flags ingest stores stand in for the text it never stores.
func TestTasksSurviveTheDatabase(t *testing.T) {
	evs := session(logs.SourceClaudeCode,
		tools(edit("/w/a.go")),
		tools(bash("git commit -m x")), // task 1 ends
		tools(edit("/w/other.go")),
		tools(edit("/w/a.go")),           // redo of task 1
		tools(bash("echo 'git commit'")), // not a commit
		tools(bash("git -C /w commit -am y")),
		tools(bash("ls")),
	)
	live := sessrec.SplitTasks(oneSession(t, sessrec.FromEvents(evs, sessrec.ClaudeCode)), sessrec.NewEventView(evs, nil))

	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	in := &logs.Ingester{DB: db, Sources: []logs.Source{eventSource{evs}},
		Versions: logs.ParserVersions{logs.SourceClaudeCode: 1}, Plan: func(string) logs.Plan { return logs.PlanAPIKey }}
	if _, err := in.Scan(context.Background(), logs.Options{}); err != nil {
		t.Fatal(err)
	}
	ss, view, err := sessrec.LoadWithView(context.Background(), db, sessrec.Window{From: time.UnixMilli(0), To: time.UnixMilli(1 << 50)})
	if err != nil {
		t.Fatal(err)
	}
	stored := sessrec.SplitTasks(oneSession(t, ss), view)
	if !reflect.DeepEqual(spans(stored), spans(live)) || len(stored) != 3 || stored[0].Redo != 1 {
		t.Fatalf("from the database: %+v\nfrom the log: %+v", stored, live)
	}
	for i := range live {
		if stored[i].Redo != live[i].Redo {
			t.Errorf("task %d: redo %d from the database, %d from the log", i+1, stored[i].Redo, live[i].Redo)
		}
	}

	var plain int
	if err := db.QueryRow(`SELECT COUNT(*) FROM history_tool_calls WHERE edit_key LIKE '%a.go%' OR edit_key LIKE '%/w/%'`).Scan(&plain); err != nil || plain != 0 {
		t.Errorf("a stored edit key holds the path (%d rows, %v)", plain, err)
	}
	if ss, _ := sessrec.Load(context.Background(), db, sessrec.Window{From: time.UnixMilli(0), To: time.UnixMilli(1 << 50)}); len(ss) != 1 {
		t.Errorf("Load: %d sessions", len(ss))
	}
}

// The same path edited in two sessions gets two different keys, so stored keys cannot be matched across sessions.
func TestEditKeyIsSaltedBySession(t *testing.T) {
	a, b := logs.EditKey("c-1", "/w/a.go"), logs.EditKey("c-2", "/w/a.go")
	if a == "" || a == b || logs.EditKey("c-1", "/w/a.go") != a || logs.EditKey("c-1", "") != "" {
		t.Errorf("keys %q %q", a, b)
	}
}
