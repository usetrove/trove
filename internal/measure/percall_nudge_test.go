package measure

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/store"
)

// nudgeCase is one session holding a single prompt of a per-prompt nudge, at t0 + 30s, before five requests a
// minute apart whose output is out tokens each.
type nudgeCase struct {
	key, hook, kind, label string
	tokens                 int // the text added (steered), 0 for held_out
	out                    int
}

func insertNudge(t *testing.T, db *store.DB, c nudgeCase) {
	t.Helper()
	ex := execer(db)
	for i := 1; i <= 5; i++ {
		if err := ex(`INSERT INTO history_requests(request_key, source, session_key, ts, model, input_tokens, cache_read,
			cache_write_5m, output_tokens, sidechain, compacted) VALUES(?, 'claude_code', ?, ?, 'm', 10, 50000, 1000, ?, 0, 0)`,
			fmt.Sprintf("%s-%d", c.key, i), c.key, t0.Add(time.Duration(i)*time.Minute).UnixMilli(), c.out); err != nil {
			t.Fatal(err)
		}
	}
	if err := ex(`INSERT INTO hook_events(ts, session_key, hook, kind, bytes, tokens, label) VALUES(?,?,?,?,0,?,?)`,
		t0.Add(30*time.Second).UnixMilli(), c.key, c.hook, c.kind, c.tokens, c.label); err != nil {
		t.Fatal(err)
	}
}

func nudges(prefix string, n int, base nudgeCase, vary func(i int, c *nudgeCase)) []nudgeCase {
	out := make([]nudgeCase, n)
	for i := range out {
		c := base
		c.key = fmt.Sprintf("c-%s%02d", prefix, i)
		if vary != nil {
			vary(i, &c)
		}
		out[i] = c
	}
	return out
}

// A nudge keeps nothing out, so a nudged prompt is weighed on the output of the turn after it, plus what its text
// costs over the rest of the session, against held-out prompts' output alone. Prices per million: write 2.5, read
// 0.2, output 10.
func TestPerCallValuesANudgeOnTheTurnsOutput(t *testing.T) {
	cases := []struct {
		name              string
		actedOut, heldOut int
		verdict           string
		diff              float64
	}{
		// Five requests of 40 output tokens against five of 400: 18,000 output tokens per million saved, minus the
		// 60-token text written once (2.5) and read four times (0.2).
		{"shorter replies", 40, 400, PerCallHelps, (5*360*10 - 60*2.5 - 4*60*0.2) / 1e6},
		// The same output on both sides: the text is all that is left, so the nudge costs more than it saves.
		{"no change", 400, 400, PerCallHurts, -(60*2.5 + 4*60*0.2) / 1e6},
	}
	for _, hook := range []string{config.OptimizerHookTerseReply, config.OptimizerHookRoutineSteer} {
		for _, c := range cases {
			db := openDB(t)
			cs := nudges("a", 22, nudgeCase{hook: hook, kind: "steered", tokens: 60, out: c.actedOut, label: "question"}, nil)
			cs = append(cs, nudges("h", 22, nudgeCase{hook: hook, kind: "held_out", out: c.heldOut, label: "question"}, nil)...)
			for _, x := range cs {
				insertNudge(t, db, x)
			}
			r, err := PerCallOf(context.Background(), db, hook, callWindow, perCallOpts(t))
			if err != nil {
				t.Fatal(err)
			}
			if r.Acted != 22 || r.HeldOut != 22 || r.HeldOutTokens != 0 {
				t.Fatalf("%s, %s: counts %+v", hook, c.name, r)
			}
			if r.Verdict != c.verdict || r.Net == nil || r.Net.Label != Estimated {
				t.Fatalf("%s, %s: verdict %s: %s; net %+v", hook, c.name, r.Verdict, r.Reason, r.Net)
			}
			near(t, hook+" "+c.name, r.Net.Difference, c.diff)
		}
	}
}

// A nudge that costs more than it saves in question prompts is switched off for that label only.
func TestPerLabelRollbackOfANudge(t *testing.T) {
	db := openDB(t)
	hook := config.OptimizerHookTerseReply
	for _, x := range append(nudges("a", 22, nudgeCase{hook: hook, kind: "steered", tokens: 60, out: 400, label: "question"}, nil),
		nudges("h", 22, nudgeCase{hook: hook, kind: "held_out", out: 400, label: "question"}, nil)...) {
		insertNudge(t, db, x)
	}
	opts := guardOpts()
	opts.Valuer = &UseValuer{Prices: testTable(t), Gateway: true}
	evs, err := EvaluatePerCallGuard(context.Background(), db, opts, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Optimizer != hook || evs[0].Label != "question" || evs[0].Rule != RulePerCallHurts {
		t.Fatalf("events %+v", evs)
	}
	if !strings.Contains(evs[0].Reason, "net value") {
		t.Errorf("reason: %s", evs[0].Reason)
	}
}
