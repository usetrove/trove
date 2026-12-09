package sessrec

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/store"
)

// Window selects the sessions with at least one history request in [From, To). Every request of
// those sessions is read, including ones outside the window, so gaps and cache ages are measured
// against the real previous turn.
type Window struct{ From, To time.Time }

// stored is what the history tables keep of what an agent observes. history_tool_calls has no result
// hash (it is used during a scan and not written), so records loaded from the database never carry one.
func stored(o Observes) Observes {
	o.ToolResultHash = false
	return o
}

// Load reads the sessions in w from history_requests and history_tool_calls, and adds the hook data
// (subagent_runs, subagent_spawns, test_runs) and plan-meter readings (limit_samples). Hook rows are
// joined on the session key with any "~N" idle suffix removed. Numbers, hashes and codes only.
func Load(ctx context.Context, db *store.DB, w Window) ([]Session, error) {
	out, _, err := LoadWithView(ctx, db, w)
	return out, err
}

// LoadWithView is Load, plus a view of the task facts history_tool_calls keeps (edit keys and commit flags, never
// text), so SplitTasks can split the loaded sessions into tasks. Test runs come from the hook (test_runs) only: the
// view recognizes no test command, because the database keeps none.
func LoadWithView(ctx context.Context, db *store.DB, w Window) ([]Session, *EventView, error) {
	events, err := loadEvents(ctx, db, w)
	if err != nil {
		return nil, nil, err
	}
	out, err := sessionsOf(ctx, db, events)
	if err != nil {
		return nil, nil, err
	}
	return out, NewEventView(events, nil), nil
}

func sessionsOf(ctx context.Context, db *store.DB, events []logs.Event) ([]Session, error) {
	var err error
	bySource := map[string][]logs.Event{}
	for _, e := range events {
		bySource[e.Source] = append(bySource[e.Source], e)
	}
	var out []Session
	for src, evs := range bySource {
		out = append(out, FromEvents(evs, stored(ObservesFor(src)))...)
	}
	sortSessions(out)
	if len(out) == 0 {
		return out, nil
	}
	idx := map[string][]int{} // base session key -> sessions
	for i, s := range out {
		idx[baseKey(s.Key)] = append(idx[baseKey(s.Key)], i)
	}
	each := func(key string, f func(*Session, Observes)) {
		for _, i := range idx[baseKey(key)] {
			f(&out[i], ObservesFor(out[i].Agent))
		}
	}

	// Subagents the SubagentStart/Stop hooks saw: their agent keys are the history's agent_key hash.
	extra := map[int]map[string]struct{}{}
	err = query(ctx, db, `SELECT session_key, agent_key FROM subagent_runs WHERE agent_key <> ''`, nil, func(r *sql.Rows) error {
		var key, agent string
		if err := r.Scan(&key, &agent); err != nil {
			return err
		}
		for _, i := range idx[baseKey(key)] {
			if !ObservesFor(out[i].Agent).SubagentRuns {
				continue
			}
			if extra[i] == nil {
				extra[i] = map[string]struct{}{}
			}
			extra[i][agent] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, agents := range extra {
		for _, t := range out[i].Turns {
			if t.AgentKey != "" {
				agents[t.AgentKey] = struct{}{}
			}
		}
		out[i].Subagents = len(agents)
	}

	err = query(ctx, db, `SELECT session_key, COUNT(*) FROM subagent_spawns GROUP BY session_key`, nil, func(r *sql.Rows) error {
		var key string
		var n int
		if err := r.Scan(&key, &n); err != nil {
			return err
		}
		each(key, func(s *Session, o Observes) {
			if !o.SubagentSpawns {
				return
			}
			if s.SpawnsHooked == nil {
				s.SpawnsHooked = new(int)
			}
			*s.SpawnsHooked += n
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	err = query(ctx, db, `SELECT ts, session_key, cmd_hash, exit_code FROM test_runs ORDER BY ts, id`, nil, func(r *sql.Rows) error {
		var ts int64
		var key, cmd string
		var code int
		if err := r.Scan(&ts, &key, &cmd, &code); err != nil {
			return err
		}
		each(key, func(s *Session, o Observes) {
			if !o.TestRuns {
				return
			}
			if s.Tests == nil {
				s.Tests = &Tests{}
			}
			s.Tests.Runs++
			s.Tests.List = append(s.Tests.List, TestRun{TS: ts, Cmd: cleanHash(cmd), Passed: code == 0})
			if code == 0 {
				s.Tests.Passed++
			} else {
				s.Tests.Failed++
			}
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	from, to := out[0].FirstTS, out[0].LastTS
	for _, s := range out {
		from, to = min(from, s.FirstTS), max(to, s.LastTS)
	}
	err = query(ctx, db, `SELECT ts, session_key, five_hour_pct, five_hour_resets_at, seven_day_pct, seven_day_resets_at
		FROM limit_samples WHERE ts >= ? AND ts <= ? ORDER BY ts, id`, []any{from, to}, func(r *sql.Rows) error {
		var m MeterReading
		var key string
		var f, w sql.NullFloat64
		var fr, wr sql.NullInt64
		if err := r.Scan(&m.TS, &key, &f, &fr, &w, &wr); err != nil {
			return err
		}
		if f.Valid {
			m.FiveHourPct = &f.Float64
		}
		if fr.Valid {
			m.FiveHourResetsAt = &fr.Int64
		}
		if w.Valid {
			m.SevenDayPct = &w.Float64
		}
		if wr.Valid {
			m.SevenDayResetsAt = &wr.Int64
		}
		for i := range out {
			s := &out[i]
			if !ObservesFor(s.Agent).PlanMeter || m.TS < s.FirstTS || m.TS > s.LastTS {
				continue
			}
			c := m
			c.SameSession = baseKey(key) == baseKey(s.Key)
			s.Meter = append(s.Meter, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// loadEvents rebuilds history events from history_requests and history_tool_calls. The tables keep
// no turn number, so Turn is the request's position in its session by (ts, request_key).
func loadEvents(ctx context.Context, db *store.DB, w Window) ([]logs.Event, error) {
	var events []logs.Event
	at := map[string]int{} // request key -> index in events
	err := query(ctx, db, `SELECT r.request_key, r.source, r.session_key, r.ts, r.model, r.sidechain,
		r.input_tokens, r.cache_write_5m, r.cache_write_1h, r.cache_write_other, r.cache_read, r.output_tokens,
		r.thinking_tokens, COALESCE(r.agent_version, ''), COALESCE(r.entrypoint, ''), COALESCE(r.effort, ''),
		COALESCE(r.turn_effort, ''), COALESCE(r.agent_key, ''), COALESCE(r.phase, ''), COALESCE(r.compacted, 0)
		FROM history_requests r
		WHERE r.session_key IN (SELECT DISTINCT session_key FROM history_requests WHERE ts >= ? AND ts < ?)
		ORDER BY r.session_key, r.ts, r.request_key`, []any{w.From.UnixMilli(), w.To.UnixMilli()}, func(r *sql.Rows) error {
		var e logs.Event
		var side, compacted int
		var thinking sql.NullInt64
		if err := r.Scan(&e.RequestKey, &e.Source, &e.SessionKey, &e.TS, &e.Model, &side,
			&e.Input, &e.CacheWrite5m, &e.CacheWrite1h, &e.CacheWriteNA, &e.CacheRead, &e.Output,
			&thinking, &e.AgentVersion, &e.Entrypoint, &e.Effort, &e.TurnEffort, &e.AgentKey, &e.Phase, &compacted); err != nil {
			return err
		}
		e.Sidechain, e.Compacted = side != 0, compacted != 0
		if thinking.Valid {
			v := thinking.Int64
			e.Thinking = &v
		}
		if n := len(events); n > 0 && events[n-1].SessionKey == e.SessionKey && events[n-1].Source == e.Source {
			e.Turn = events[n-1].Turn + 1
		} else {
			e.Turn = 1
		}
		at[e.RequestKey] = len(events)
		events = append(events, e)
		return nil
	})
	if err != nil || len(events) == 0 {
		return events, err
	}
	err = query(ctx, db, `SELECT t.request_key, t.tool_name, t.input_bytes, COALESCE(t.result_bytes, 0), t.error,
		COALESCE(t.edit_key, ''), t.git_commit
		FROM history_tool_calls t
		WHERE t.request_key IN (SELECT r.request_key FROM history_requests r
			WHERE r.session_key IN (SELECT DISTINCT session_key FROM history_requests WHERE ts >= ? AND ts < ?))
		ORDER BY t.request_key, t.idx`, []any{w.From.UnixMilli(), w.To.UnixMilli()}, func(r *sql.Rows) error {
		var key string
		var tc logs.ToolCall
		var errFlag int
		var commit sql.NullInt64
		if err := r.Scan(&key, &tc.Name, &tc.InputBytes, &tc.ResultBytes, &errFlag, &tc.EditKey, &commit); err != nil {
			return err
		}
		tc.Error = errFlag != 0
		if commit.Valid {
			c := commit.Int64 != 0
			tc.Commit = &c
		}
		if i, ok := at[key]; ok {
			events[i].Tools = append(events[i].Tools, tc)
		}
		return nil
	})
	return events, err
}

func query(ctx context.Context, db *store.DB, q string, args []any, row func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := row(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// baseKey drops the "~N" suffix the gateway adds after an idle gap.
func baseKey(k string) string {
	if i := strings.IndexByte(k, '~'); i >= 0 {
		return k[:i]
	}
	return k
}
