package measure

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/store"
)

// req is one main-thread request for the valuation tests: minutes after t0, cache read, output, flags.
type req struct {
	min       int
	read      int64
	compacted bool
}

// insertReqs stores a session's requests on model "m" (testPrices): 100 output tokens each, a 1,000-token
// 5-minute write each, and read as given (0 means the request rebuilt the cache).
func insertReqs(t *testing.T, db *store.DB, key string, rs []req) {
	t.Helper()
	for i, r := range rs {
		c := 0
		if r.compacted {
			c = 1
		}
		if _, err := db.ExecContext(context.Background(), `INSERT INTO history_requests(request_key, source, session_key, ts, model,
			input_tokens, cache_read, cache_write_5m, output_tokens, sidechain, compacted) VALUES(?, 'claude_code', ?, ?, 'm', 10, ?, 1000, 100, 0, ?)`,
			fmt.Sprintf("%s-%d", key, i), key, t0.Add(time.Duration(r.min)*time.Minute).UnixMilli(), r.read, c); err != nil {
			t.Fatal(err)
		}
	}
}

func warm(mins ...int) []req {
	out := make([]req, len(mins))
	for i, m := range mins {
		out[i] = req{min: m, read: 50000}
	}
	return out
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %.10f, want %.10f", what, got, want)
	}
}

func execer(db *store.DB) func(string, ...any) error {
	return func(q string, a ...any) error { _, err := db.ExecContext(context.Background(), q, a...); return err }
}

// A token kept out is worth a cache write on the next request and a cache read on each one after it. A fetch-back
// is charged the same way for what it put back, plus its round trip: the asking request's output and one more read
// of the cached prefix. Prices per million: write 2.5, read 0.2, output 10.
func TestUseValueFollowsTheSessionsLaterRequests(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	insertReqs(t, db, "c-a", warm(1, 2, 3, 4, 5))
	hookEvent(t, execer(db), t0.Add(30*time.Second), "c-a", config.OptimizerHookOutputPreview, "rewritten", 35000, 10000)
	hookEvent(t, execer(db), t0.Add(150*time.Second), "c-a", config.OptimizerHookOutputPreview, "fetched_back", 7000, 2000)

	v := UseValuer{Prices: testTable(t), Gateway: true}
	hv, err := HookUseValueOf(ctx, db, v, config.OptimizerHookOutputPreview, Window{From: t0, To: t0.Add(2 * time.Hour)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Saved: 10,000 written once and read four times: 10,000 x (2.5 + 4 x 0.2) / 1e6.
	near(t, "saved", hv.Saved, 0.033)
	// Cost: 2,000 written at the third request and read twice (2,000 x 2.9 / 1e6 = 0.0058), the second request's
	// 100 output tokens (0.001), and the third request's 50,000-token prefix read once more (0.01).
	near(t, "cost", hv.Cost, 0.0168)
	near(t, "net", hv.Net, 0.0162)
	if hv.Uses != 1 || hv.Undos != 1 || hv.Sessions != 1 || hv.Pending != 0 || hv.Metric != MetricAPIUSD || hv.Label != Estimated {
		t.Fatalf("%+v", hv)
	}
	if hv.KeptTokens != 10000 || hv.PutBackTokens != 2000 {
		t.Fatalf("%+v", hv)
	}
}

// A compaction summarises the kept tokens away, so nothing is counted from the first request after it. A request
// that read nothing from the cache rebuilt it, so the kept tokens would have been written again there.
func TestUseValueStopsAtCompactionAndRewritesOnACold(t *testing.T) {
	for _, c := range []struct {
		name string
		reqs []req
		want float64
	}{
		{"compaction", []req{{1, 50000, false}, {2, 50000, false}, {3, 50000, false}, {4, 50000, true}, {5, 50000, false}}, 10000 * (2.5 + 2*0.2) / 1e6},
		{"cold", []req{{1, 50000, false}, {2, 50000, false}, {3, 0, false}}, 10000 * (2.5 + 0.2 + 2.5) / 1e6},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			insertReqs(t, db, "c-a", c.reqs)
			hookEvent(t, execer(db), t0.Add(30*time.Second), "c-a", config.OptimizerHookRepeatRead, "blocked", 0, 10000)
			hv, err := HookUseValueOf(context.Background(), db, UseValuer{Prices: testTable(t)}, config.OptimizerHookRepeatRead, Window{From: t0, To: t0.Add(2 * time.Hour)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			near(t, "saved", hv.Saved, c.want)
			if hv.Metric != MetricAPIEquivUSD {
				t.Fatalf("metric %s: no gateway and no limit fit should value at API-equivalent prices", hv.Metric)
			}
		})
	}
}

// A session that is still running, or whose history is not read yet, is not valued: its later requests would
// change every figure in it.
func TestUseValueWaitsForTheSessionToFinish(t *testing.T) {
	db := openDB(t)
	insertReqs(t, db, "c-a", warm(1, 2, 3))
	hookEvent(t, execer(db), t0.Add(30*time.Second), "c-a", config.OptimizerHookOutputPreview, "rewritten", 0, 10000)
	hookEvent(t, execer(db), t0.Add(30*time.Second), "c-unread", config.OptimizerHookOutputPreview, "rewritten", 0, 10000)
	hv, err := HookUseValueOf(context.Background(), db, UseValuer{Prices: testTable(t)}, config.OptimizerHookOutputPreview, Window{From: t0, To: t0.Add(20 * time.Minute)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hv.Uses != 0 || hv.Pending != 2 || hv.Saved != 0 {
		t.Fatalf("%+v", hv)
	}
}

// The MCP tool definitions are on every request of every session, whether or not a hook acted in it, and
// compaction keeps them. The group figure sets them against what the hooks that need the server saved.
func TestMCPOverheadIsChargedToEverySession(t *testing.T) {
	db := openDB(t)
	insertReqs(t, db, "c-a", warm(1, 2, 3, 4, 5))
	insertReqs(t, db, "c-quiet", []req{{1, 50000, false}, {2, 50000, true}})
	hookEvent(t, execer(db), t0.Add(30*time.Second), "c-a", config.OptimizerHookOutputPreview, "rewritten", 0, 10000)
	v := UseValuer{Prices: testTable(t), Gateway: true, MCPOverheadTokens: 351}
	uv, err := HookUseValues(context.Background(), db, v, Window{From: t0, To: t0.Add(2 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if uv == nil || uv.MCP == nil || len(uv.Hooks) != 1 {
		t.Fatalf("%+v", uv)
	}
	// Five requests (write + 4 reads) and two (write + 1 read, the compaction does not drop tool definitions).
	near(t, "overhead", uv.MCP.Cost, 351*(2.5+4*0.2)/1e6+351*(2.5+0.2)/1e6)
	near(t, "group net", uv.MCP.Net, 0.033-uv.MCP.Cost)
	if uv.MCP.Sessions != 2 {
		t.Fatalf("%+v", uv.MCP)
	}
}

// The net-value rule rolls a hook back once 20 uses in at least 2 finished sessions cost more than they saved.
// It catches what the fetch-back rate cannot: here the agent fetches back only 2 of 20 previews (10%, under the
// rate rule's limit), but each fetch puts back 30,000 tokens. Per session (four warm requests): a use saves
// 1,000 x (2.5 + 3 x 0.2) / 1e6 = 0.0031; a fetch before the second request costs 30,000 x (2.5 + 2 x 0.2) / 1e6
// = 0.087 plus its round trip. Below the sample, with one session, or with no big fetch, it waits. Hooks whose
// undos carry no size are never judged on it.
func TestNetValueRule(t *testing.T) {
	type cs struct {
		name     string
		hook     string
		uses     int
		sessions int
		fetches  int
		rollback bool
	}
	for _, c := range []cs{
		{"costs more", config.OptimizerHookOutputPreview, 20, 2, 2, true},
		{"pays", config.OptimizerHookOutputPreview, 20, 2, 0, false},
		{"too few uses", config.OptimizerHookOutputPreview, 19, 2, 2, false},
		{"one session", config.OptimizerHookOutputPreview, 20, 1, 2, false},
		{"upper bound only", config.OptimizerHookQuietCommands, 20, 2, 2, false},
		{"read limit is judged", config.OptimizerHookReadLimit, 20, 2, 2, true},
		{"read outline is judged", config.OptimizerHookReadOutline, 20, 2, 2, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			ctx := context.Background()
			undo := "fetched_back"
			switch c.hook {
			case config.OptimizerHookReadLimit, config.OptimizerHookReadOutline:
				undo = "extra_read"
			case config.OptimizerHookQuietCommands:
				undo = "reissued"
			}
			for i := 0; i < c.uses; i++ {
				key := fmt.Sprintf("c-%d", i%c.sessions)
				if i < c.sessions {
					insertReqs(t, db, key, warm(1, 2, 3, 4))
				}
				hookEvent(t, execer(db), t0.Add(30*time.Second), key, c.hook, "rewritten", 0, 1000)
				if i < c.fetches {
					hookEvent(t, execer(db), t0.Add(90*time.Second), key, c.hook, undo, 0, 30000)
				}
			}
			now := t0.Add(2 * time.Hour)
			v := UseValuer{Prices: testTable(t), Gateway: true}
			ev, err := EvaluateHooksWith(ctx, db, config.Default().Measure, now, HookGuardOptions{Valuer: &v})
			if err != nil {
				t.Fatal(err)
			}
			var got *Event
			for i := range ev {
				if ev[i].Rule == RuleHookNetValue {
					got = &ev[i]
				} else {
					t.Fatalf("another rule fired, so this case does not test the net-value rule: %+v", ev[i])
				}
			}
			if c.rollback != (got != nil) {
				t.Fatalf("rollback = %v, want %v: %+v", got != nil, c.rollback, ev)
			}
			if got != nil {
				if got.Optimizer != c.hook || got.Observed >= 0 || got.SampleOn != c.uses || !strings.Contains(got.Reason, "cost more than they saved") {
					t.Fatalf("%+v", got)
				}
				rolled, err := Overrides(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := rolled[c.hook]; !ok {
					t.Fatalf("%s not rolled back: %v", c.hook, rolled)
				}
			}
		})
	}
}

// Without a valuer the rule does not run, so callers that cannot price keep today's behaviour.
func TestNetValueRuleNeedsAValuer(t *testing.T) {
	db := openDB(t)
	for s := 0; s < 2; s++ {
		key := fmt.Sprintf("c-%d", s)
		insertReqs(t, db, key, warm(1, 2, 3, 4))
		for i := 0; i < 10; i++ {
			hookEvent(t, execer(db), t0.Add(30*time.Second), key, config.OptimizerHookOutputPreview, "rewritten", 0, 1000)
		}
		hookEvent(t, execer(db), t0.Add(90*time.Second), key, config.OptimizerHookOutputPreview, "fetched_back", 0, 30000)
	}
	ev, err := EvaluateHooksWith(context.Background(), db, config.Default().Measure, t0.Add(2*time.Hour), HookGuardOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ev {
		if e.Rule == RuleHookNetValue {
			t.Fatalf("rule ran without a valuer: %+v", e)
		}
	}
}
