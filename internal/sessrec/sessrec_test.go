package sessrec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/logs/cchistory"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/sessrec"
	"github.com/usetrove/trove/internal/store"
)

var update = flag.Bool("update", false, "rewrite golden files")

// canary is planted in every text spot of the fixtures: prompts, thinking, response text, a Bash
// command, a Grep pattern, tool results and a compaction line. It must never reach a record.
const canary = "TROVE_CANARY_SESSREC_4b9e1d"

// future keeps the parser from holding back requests of a file it thinks is still being written.
var future = func() time.Time { return time.Now().Add(24 * time.Hour) }

// parse reads fixture files through the real Claude Code parser.
func parse(t *testing.T, paths ...string) []logs.Event {
	t.Helper()
	src := &cchistory.Source{Now: future}
	var evs []logs.Event
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		f := logs.File{Source: logs.SourceClaudeCode, Path: p, Key: logs.Hash("file", p), Size: info.Size(), MTime: info.ModTime().UnixMilli()}
		if _, _, err := src.Parse(context.Background(), f, logs.Checkpoint{}, func(e logs.Event) { evs = append(evs, e) }); err != nil {
			t.Fatal(err)
		}
	}
	return evs
}

func fixture(t *testing.T) []logs.Event {
	return parse(t, "testdata/main.jsonl", "testdata/subagent.jsonl")
}

func oneSession(t *testing.T, ss []sessrec.Session) sessrec.Session {
	t.Helper()
	if len(ss) != 1 {
		t.Fatalf("sessions = %d, want 1", len(ss))
	}
	return ss[0]
}

// The fixture, sorted: main req_1 10:00:01, subagent 10:00:03, main req_2 10:00:05, req_3 10:06:05
// (6 minutes later), req_4 11:07:05 (61 minutes later, after a compaction).
func TestTurns(t *testing.T) {
	s := oneSession(t, sessrec.FromEvents(fixture(t), sessrec.ClaudeCode))
	if len(s.Turns) != 5 {
		t.Fatalf("turns = %d, want 5", len(s.Turns))
	}
	sub := s.Turns[1].AgentKey
	tests := []struct {
		name               string
		i                  int
		idle, cacheAge     int64
		compacted, sidechn bool
		agentKey           string
		phase              string
		context            int64
		thinking           *int64
	}{
		{"first turn", 0, -1, -1, false, false, "", logs.PhasePrompt, 2010, ptr(30)},
		{"subagent turn", 1, 2000, -1, false, true, sub, logs.PhasePrompt, 503, ptr(2)},
		{"tool loop, unknown thinking", 2, 2000, 4000, false, false, "", logs.PhaseToolResult, 2305, nil},
		{"6-minute gap", 3, 360_000, 360_000, false, false, "", logs.PhasePrompt, 2305, ptr(0)},
		{"61-minute gap after compaction", 4, 3_660_000, 3_660_000, true, false, "", logs.PhaseCompact, 908, ptr(5)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Turns[tc.i]
			if got.N != tc.i+1 || got.IdleGapMS != tc.idle || got.CacheAgeMS != tc.cacheAge {
				t.Errorf("n=%d idle=%d cache age=%d, want %d, %d, %d", got.N, got.IdleGapMS, got.CacheAgeMS, tc.i+1, tc.idle, tc.cacheAge)
			}
			if got.Compacted != tc.compacted || got.Sidechain != tc.sidechn || got.AgentKey != tc.agentKey || got.Phase != tc.phase {
				t.Errorf("compacted=%v sidechain=%v agent=%q phase=%q", got.Compacted, got.Sidechain, got.AgentKey, got.Phase)
			}
			if got.ContextTokens != tc.context {
				t.Errorf("context tokens = %d, want %d", got.ContextTokens, tc.context)
			}
			if (got.Thinking == nil) != (tc.thinking == nil) || got.Thinking != nil && *got.Thinking != *tc.thinking {
				t.Errorf("thinking = %v, want %v", deref(got.Thinking), deref(tc.thinking))
			}
		})
	}
	if sub == "" {
		t.Error("subagent turn has no agent key")
	}
	if s.Compactions != 1 || s.Subagents != 1 || s.LargeResults != 1 {
		t.Errorf("compactions=%d subagents=%d large=%d, want 1, 1, 1", s.Compactions, s.Subagents, s.LargeResults)
	}
	if s.SpawnsHooked != nil || s.Tests != nil || len(s.Meter) != 0 {
		t.Error("FromEvents filled a field only Load can know")
	}
}

// A field the adapter cannot see stays empty, even when the event has a value.
func TestObservesFalseLeavesFieldEmpty(t *testing.T) {
	evs := fixture(t)
	tests := []struct {
		name  string
		off   func(*sessrec.Observes)
		empty func(sessrec.Session) bool
	}{
		{"thinking", func(o *sessrec.Observes) { o.Thinking = false }, func(s sessrec.Session) bool {
			for _, t := range s.Turns {
				if t.Thinking != nil {
					return false
				}
			}
			return true
		}},
		{"effort", func(o *sessrec.Observes) { o.Effort, o.TurnEffort = false, false }, func(s sessrec.Session) bool {
			return s.Turns[0].Effort == "" && s.Turns[0].TurnEffort == ""
		}},
		{"agent key", func(o *sessrec.Observes) { o.AgentKey = false }, func(s sessrec.Session) bool {
			return s.Turns[1].AgentKey == "" && s.Subagents == 0
		}},
		{"compacted", func(o *sessrec.Observes) { o.Compacted = false }, func(s sessrec.Session) bool {
			return !s.Turns[4].Compacted && s.Compactions == 0
		}},
		{"cache", func(o *sessrec.Observes) { o.CacheRead, o.CacheWriteSplit, o.CacheWriteNA = false, false, false }, func(s sessrec.Session) bool {
			for _, t := range s.Turns {
				if t.CacheRead != 0 || t.CacheWrite1h != 0 || t.CacheWrite5m != 0 || t.CacheAgeMS != -1 {
					return false
				}
			}
			return s.CacheHitRate == nil
		}},
		{"tool results", func(o *sessrec.Observes) { o.ToolResultBytes, o.ToolResultHash, o.ToolError = false, false, false }, func(s sessrec.Session) bool {
			tc := s.Turns[0].Tools[0]
			return tc.ResultBytes == 0 && tc.ResultHash == "" && !tc.Error && s.ToolOutBytes == 0 && s.LargeResults == 0
		}},
		{"nothing (unknown agent)", func(o *sessrec.Observes) { *o = sessrec.ObservesFor("other") }, func(s sessrec.Session) bool {
			t := s.Turns[0]
			return t.Model == "" && t.Input == 0 && t.Output == 0 && t.ContextTokens == 0 && t.Tools[0].Name == "" && t.Phase == ""
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obs := sessrec.ClaudeCode
			tc.off(&obs)
			if s := oneSession(t, sessrec.FromEvents(evs, obs)); !tc.empty(s) {
				t.Errorf("field filled although Observes is false: %+v", s.Turns)
			}
		})
	}
	if sessrec.ClaudeCode.Thinking != true {
		t.Error("the test above must not change the package value")
	}
}

// Input order does not matter, and the existing cchistory fixture (a session without cache age
// history) builds too.
func TestDeterministic(t *testing.T) {
	evs := fixture(t)
	want, _ := json.Marshal(sessrec.FromEvents(evs, sessrec.ClaudeCode))
	rev := make([]logs.Event, len(evs))
	for i, e := range evs {
		rev[len(evs)-1-i] = e
	}
	got, _ := json.Marshal(sessrec.FromEvents(rev, sessrec.ClaudeCode))
	if !bytes.Equal(got, want) {
		t.Error("record depends on event order")
	}

	s := oneSession(t, sessrec.FromEvents(parse(t, "../logs/cchistory/testdata/v2_basic.jsonl"), sessrec.ClaudeCode))
	if len(s.Turns) != 2 || s.Turns[1].Thinking != nil || s.Turns[1].IdleGapMS != 3000 || s.Turns[1].CacheAgeMS != 3000 {
		t.Errorf("v2_basic: %+v", s.Turns)
	}
}

// No prompt, response, thinking, command, pattern or tool output text reaches a record, whether
// built from events or loaded from the database.
func TestNoTextReachesTheRecord(t *testing.T) {
	evs := fixture(t)
	var sawCommand bool
	for _, e := range evs {
		for _, c := range e.Tools {
			sawCommand = sawCommand || strings.Contains(c.Command, canary)
		}
	}
	if !sawCommand {
		t.Fatal("fixture check: the parser should hold the Bash command in memory, or this test proves nothing")
	}
	b, err := json.Marshal(sessrec.FromEvents(evs, sessrec.ClaudeCode))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), canary) || strings.Contains(string(b), "go test") {
		t.Fatal("record contains message, command or tool text")
	}

	db := loadFixtureDB(t)
	loaded, err := sessrec.Load(context.Background(), db, wholeFixture)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(loaded); strings.Contains(string(b), canary) {
		t.Fatal("loaded record contains message or tool text")
	}
}

var wholeFixture = sessrec.Window{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}

// loadFixtureDB scans the fixtures into a fresh database through the real ingester, then adds hook
// and status line rows for the same session.
func loadFixtureDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tbl, err := pricing.Default()
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(t.TempDir(), "projects", "p")
	if err := os.MkdirAll(filepath.Join(proj, "sess-rec-1", "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for src, dst := range map[string]string{"main.jsonl": "sess-rec-1.jsonl", "subagent.jsonl": "sess-rec-1/subagents/agent-x.jsonl"} {
		b, err := os.ReadFile(filepath.Join("testdata", src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proj, dst), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	in := &logs.Ingester{DB: db, Sources: []logs.Source{&cchistory.Source{Now: future}},
		Versions: logs.ParserVersions{logs.SourceClaudeCode: cchistory.ParserVersion}, Pricing: tbl,
		Plan: func(string) logs.Plan { return logs.PlanAPIKey }}
	if sum, err := in.Scan(context.Background(), logs.Options{Roots: []string{filepath.Dir(proj)}}); err != nil || sum.Events != 5 {
		t.Fatalf("scan: %+v, %v", sum, err)
	}
	key := sessrecKey(t, db)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixMilli()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO subagent_runs (session_key, agent_key, agent_type, started_at) VALUES (?, ?, 'Explore', ?), (?, ?, 'user', ?)`,
		key, logs.Hash("cc-agent", "agent-x"), base, key, logs.Hash("cc-agent", "agent-gone"), base)
	exec(`INSERT INTO subagent_spawns (session_key, tool_key, ts, agent_type, type_key) VALUES (?, 'a', ?, 'Explore', ''), (?, 'b', ?, 'user', '')`, key, base, key, base)
	exec(`INSERT INTO test_runs (ts, session_key, cmd_hash, exit_code) VALUES (?, ?, 'ab12', 1), (?, ?, 'zz', 0)`, base+2000, key, base+400_000, key+"~1")
	week := base + 5*86_400_000
	exec(`INSERT INTO limit_samples (ts, session_key, five_hour_pct, five_hour_resets_at, seven_day_pct, seven_day_resets_at)
		VALUES (?, ?, 12.5, ?, 40, ?), (?, 'c-other', 13, ?, 40.5, ?), (?, ?, 99, ?, 99, ?)`,
		base+1000, key, base+3_600_000, week, base+5000, base+3_600_000, week, base-86_400_000, key, base, base)
	return db
}

func sessrecKey(t *testing.T, db *store.DB) string {
	t.Helper()
	var k string
	if err := db.QueryRow(`SELECT DISTINCT session_key FROM history_requests`).Scan(&k); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestLoad(t *testing.T) {
	db := loadFixtureDB(t)
	s := oneSession(t, mustLoad(t, db, wholeFixture))
	fromEvents := oneSession(t, sessrec.FromEvents(fixture(t), sessrec.ClaudeCode))

	if len(s.Turns) != 5 || s.Turns[3].IdleGapMS != 360_000 || s.Turns[4].CacheAgeMS != 3_660_000 || !s.Turns[4].Compacted {
		t.Errorf("turns: %+v", s.Turns)
	}
	if s.Turns[2].Thinking != nil || s.Turns[1].AgentKey == "" || !s.Turns[1].Sidechain {
		t.Errorf("unknown thinking or subagent lost on the way through the database: %+v", s.Turns)
	}
	if tc := s.Turns[0].Tools[0]; tc.ResultHash != "" || tc.ResultBytes != fromEvents.Turns[0].Tools[0].ResultBytes || !tc.Error {
		t.Errorf("tool call: %+v (the database keeps no result hash)", tc)
	}
	if s.Subagents != 2 { // agent-x from history and subagent_runs, agent-gone from subagent_runs only
		t.Errorf("subagents = %d, want 2", s.Subagents)
	}
	if s.SpawnsHooked == nil || *s.SpawnsHooked != 2 {
		t.Errorf("spawns hooked = %v, want 2", deref32(s.SpawnsHooked))
	}
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixMilli() // as in loadFixtureDB
	wantTests := sessrec.Tests{Runs: 2, Passed: 1, Failed: 1, List: []sessrec.TestRun{
		{TS: base + 2000, Cmd: "ab12"}, {TS: base + 400_000, Cmd: "", Passed: true}, // "zz" is not a hash
	}}
	if s.Tests == nil || !reflect.DeepEqual(*s.Tests, wantTests) {
		t.Errorf("tests = %+v, want %+v (the ~1 key joins)", s.Tests, wantTests)
	}
	if len(s.Meter) != 2 || !s.Meter[0].SameSession || s.Meter[1].SameSession || s.Meter[1].SevenDayPct == nil || *s.Meter[1].SevenDayPct != 40.5 {
		t.Errorf("meter = %+v, want the two readings inside the session, the first its own", s.Meter)
	}
	if s.CacheHitRate == nil || *s.CacheHitRate != *fromEvents.CacheHitRate {
		t.Errorf("cache hit rate %v, from events %v", s.CacheHitRate, fromEvents.CacheHitRate)
	}

	if out := mustLoad(t, db, sessrec.Window{From: wholeFixture.To, To: wholeFixture.To.Add(time.Hour)}); len(out) != 0 {
		t.Errorf("a window with no requests loaded %d sessions", len(out))
	}
}

func mustLoad(t *testing.T, db *store.DB, w sessrec.Window) []sessrec.Session {
	t.Helper()
	out, err := sessrec.Load(context.Background(), db, w)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestGolden pins the record FromEvents builds from history alone; the hook, test and meter fields
// stay empty there because only Load can read them.
func TestGolden(t *testing.T) {
	checkGolden(t, "testdata/session.golden.json", sessrec.FromEvents(fixture(t), sessrec.ClaudeCode))
}

// TestLoadGolden pins the full record Load builds from a scanned database plus hook, test and
// status line rows, so every session field is populated. result_hash is empty: the database keeps none.
func TestLoadGolden(t *testing.T) {
	ss := mustLoad(t, loadFixtureDB(t), wholeFixture)
	s := oneSession(t, ss)
	if s.SpawnsHooked == nil || s.Tests == nil || len(s.Meter) == 0 {
		t.Fatal("fixture check: the loaded record should have every session field populated")
	}
	got := checkGolden(t, "testdata/session_load.golden.json", ss)
	if strings.Contains(string(got), canary) {
		t.Fatal("loaded golden record contains message or tool text")
	}
}

func checkGolden(t *testing.T, golden string, v any) []byte {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s mismatch (run with -update to refresh)\n got: %s", golden, got)
	}
	return got
}

func ptr(v int64) *int64 { return &v }

func deref(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func deref32(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
