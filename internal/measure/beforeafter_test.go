package measure

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// baSessionAt stores a finished session of n requests on model "m" starting at start, one minute apart: input 10,
// output 100, a 1,000-token five-minute write and read cache reads each.
func baSessionAt(t *testing.T, ex func(string, ...any) error, key string, start time.Time, n int, read int64) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := ex(`INSERT INTO history_requests(request_key, source, session_key, ts, model, input_tokens, cache_read,
			cache_write_5m, output_tokens, sidechain) VALUES(?, 'claude_code', ?, ?, 'm', 10, ?, 1000, 100, 0)`,
			fmt.Sprintf("%s-%d", key, i), key, start.Add(time.Duration(i)*time.Minute).UnixMilli(), read); err != nil {
			t.Fatal(err)
		}
	}
}

// Sessions are split by when they started; per session the figures are hand-checkable. Before: 4 sessions of 4
// requests reading 50,000 on average, so 51,010 tokens sent per request and a cost of 4 x (10 x 2 + 100 x 10 + 50,000 x 0.2
// + 1,000 x 2.5) / 1e6 = 0.05408. After: 3 sessions of 4 requests reading 30,000 on average: 31,010 per request, 0.03808.
func TestHooksBeforeAfter(t *testing.T) {
	db := openDB(t)
	ex := execer(db)
	since := t0.Add(20 * 24 * time.Hour)
	now := since.Add(10 * 24 * time.Hour)
	// Reads spread symmetrically around 50,000 and 30,000, so the means are as above and the spread is not zero
	// (with none, the 95% check cannot be made and never calls a change clear).
	for i, d := range []int64{-2000, 0, 2000} {
		baSessionAt(t, ex, fmt.Sprintf("c-b%d", i), since.Add(-time.Duration(i+1)*24*time.Hour), 4, 50000+d)
		baSessionAt(t, ex, fmt.Sprintf("c-a%d", i), since.Add(time.Duration(i+1)*24*time.Hour), 4, 30000+d/2)
	}
	// Started before the hooks were armed and ended after: "before", it kept the states it started with.
	baSessionAt(t, ex, "c-span", since.Add(-2*time.Minute), 4, 50000)
	// Outside the before window (14 days, the minimum, since the after side is 10 days): left out.
	baSessionAt(t, ex, "c-old", since.Add(-20*24*time.Hour), 4, 50000)
	// Still running: left out.
	baSessionAt(t, ex, "c-live", now.Add(-5*time.Minute), 4, 30000)

	v := UseValuer{Prices: testTable(t), Gateway: true}
	ba, err := HooksBeforeAfter(context.Background(), db, v, since, now, 3)
	if err != nil {
		t.Fatal(err)
	}
	if ba.SessionsBefore != 4 || ba.SessionsAfter != 3 || !ba.BeforeFrom.Equal(since.AddDate(0, 0, -14)) || ba.CostMetric != MetricAPIUSD {
		t.Fatalf("%+v", ba)
	}
	got := map[string]SettingsMetric{}
	for _, m := range ba.Metrics {
		got[m.Metric] = m
		if m.Label != Estimated {
			t.Errorf("%s is labeled %s; history figures are estimated", m.Metric, m.Label)
		}
	}
	near(t, "cost before", got[BACostPerSession].Before, 0.05408)
	near(t, "cost after", got[BACostPerSession].After, 0.03808)
	near(t, "tokens before", got[BATokensPerRequest].Before, 51010)
	near(t, "tokens after", got[BATokensPerRequest].After, 31010)
	near(t, "requests", got[BARequestsPerSession].After, 4)
	if !got[BATokensPerRequest].Clear || got[BATokensPerRequest].Percent >= 0 {
		t.Errorf("a drop with no spread should be clear: %+v", got[BATokensPerRequest])
	}
	if !strings.Contains(ba.Note, "not a controlled test") {
		t.Errorf("note %q", ba.Note)
	}
	line := BeforeAfterText(got[BACostPerSession], ba.CostMetric)
	for _, want := range []string{"Cost per session", "$0.0541 before", "$0.0381 after", "4 and 3 sessions", "estimated"} {
		if !strings.Contains(line, want) {
			t.Errorf("line lacks %q: %s", want, line)
		}
	}
}

// Below the minimum on either side there are counts but no comparison; with nothing armed there is nothing at all.
func TestHooksBeforeAfterWaitsForEnoughSessions(t *testing.T) {
	db := openDB(t)
	since := t0.Add(20 * 24 * time.Hour)
	now := since.Add(5 * 24 * time.Hour)
	baSessionAt(t, execer(db), "c-b", since.Add(-24*time.Hour), 4, 50000)
	baSessionAt(t, execer(db), "c-a", since.Add(24*time.Hour), 4, 30000)
	v := UseValuer{Prices: testTable(t)}
	ba, err := HooksBeforeAfter(context.Background(), db, v, since, now, 2)
	if err != nil {
		t.Fatal(err)
	}
	if ba.SessionsBefore != 1 || ba.SessionsAfter != 1 || len(ba.Metrics) != 0 {
		t.Fatalf("%+v", ba)
	}
	if ba, err := HooksBeforeAfter(context.Background(), db, v, time.Time{}, now, 2); ba != nil || err != nil {
		t.Fatalf("not armed: %+v %v", ba, err)
	}
}
