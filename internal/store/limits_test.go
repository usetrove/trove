package store

import (
	"context"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }
func bptr(v bool) *bool      { return &v }

func fullSample(key string) LimitSample {
	return LimitSample{
		TS: time.UnixMilli(1_700_000_000_000), SessionKey: key,
		FiveHourPct: f64(23.5), FiveHourResetsAt: i64(1_738_425_600_000),
		SevenDayPct: f64(41.2), SevenDayResetsAt: i64(1_738_857_600_000),
		CacheWarm: bptr(true), CacheTTLSeconds: i64(3600), Model: "claude-opus-5-5", CCVersion: "2.1.290",
	}
}

func limitRows(t *testing.T, db *DB, key string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM limit_samples WHERE session_key = ?`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A sample is written only when one of its values differs from the session's latest row.
func TestInsertLimitSampleIfChanged(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		change func(*LimitSample)
		want   bool
	}{
		{"identical values add nothing", func(*LimitSample) {}, false},
		{"five-hour percentage", func(s *LimitSample) { s.FiveHourPct = f64(24) }, true},
		{"five-hour reset", func(s *LimitSample) { s.FiveHourResetsAt = i64(1_738_443_600_000) }, true},
		{"seven-day percentage", func(s *LimitSample) { s.SevenDayPct = f64(41.3) }, true},
		{"seven-day reset", func(s *LimitSample) { s.SevenDayResetsAt = i64(1_739_000_000_000) }, true},
		{"cache went cold", func(s *LimitSample) { s.CacheWarm = bptr(false) }, true},
		{"cache ttl", func(s *LimitSample) { s.CacheTTLSeconds = i64(300) }, true},
		{"model", func(s *LimitSample) { s.Model = "claude-sonnet-5-5" }, true},
		{"version", func(s *LimitSample) { s.CCVersion = "2.1.291" }, true},
		{"a window disappears", func(s *LimitSample) { s.FiveHourPct, s.FiveHourResetsAt = nil, nil }, true},
		{"cache info disappears", func(s *LimitSample) { s.CacheWarm, s.CacheTTLSeconds = nil, nil }, true},
		{"only the time moves", func(s *LimitSample) { s.TS = s.TS.Add(time.Minute) }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := openTemp(t)
			first := fullSample("c-abc")
			if ok, err := db.InsertLimitSampleIfChanged(ctx, first); err != nil || !ok {
				t.Fatalf("first sample: wrote %v, %v", ok, err)
			}
			next := fullSample("c-abc")
			next.TS = first.TS.Add(time.Second)
			tc.change(&next)
			ok, err := db.InsertLimitSampleIfChanged(ctx, next)
			if err != nil || ok != tc.want {
				t.Fatalf("wrote %v (%v), want %v", ok, err, tc.want)
			}
			want := 1
			if tc.want {
				want = 2
			}
			if got := limitRows(t, db, "c-abc"); got != want {
				t.Errorf("%d rows, want %d", got, want)
			}
			last, found, err := db.LastLimitSample(ctx, "c-abc")
			if err != nil || !found || !last.SameValues(next) {
				t.Errorf("latest sample %+v (%v %v) does not match %+v", last, found, err, next)
			}
		})
	}
}

// Going back to an earlier value is a change too: only the latest row is compared.
func TestLimitSampleComparesWithTheLatestRowOnly(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	a, b := fullSample("c-abc"), fullSample("c-abc")
	b.TS, b.FiveHourPct = a.TS.Add(time.Second), f64(30)
	c := a
	c.TS = a.TS.Add(2 * time.Second)
	for i, s := range []LimitSample{a, b, c} {
		if ok, err := db.InsertLimitSampleIfChanged(ctx, s); err != nil || !ok {
			t.Fatalf("sample %d: wrote %v, %v", i, ok, err)
		}
	}
	if got := limitRows(t, db, "c-abc"); got != 3 {
		t.Errorf("%d rows, want 3", got)
	}
}

func TestLimitSamplesKeepSessionsApart(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	for _, key := range []string{"c-one", "c-two", "c-one", "c-two"} {
		if _, err := db.InsertLimitSampleIfChanged(ctx, fullSample(key)); err != nil {
			t.Fatal(err)
		}
	}
	if limitRows(t, db, "c-one") != 1 || limitRows(t, db, "c-two") != 1 {
		t.Errorf("each session should hold exactly one row")
	}
	if _, found, _ := db.LastLimitSample(ctx, "c-none"); found {
		t.Errorf("a session with no rows has no latest sample")
	}
	if _, err := db.InsertLimitSampleIfChanged(ctx, LimitSample{}); err == nil {
		t.Errorf("a sample without a session key must be refused")
	}
}

// An empty sample (every value absent) round-trips as NULLs, not zeros.
func TestLimitSampleAbsentValuesAreNull(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	s := LimitSample{TS: time.UnixMilli(1), SessionKey: "c-abc"}
	if _, err := db.InsertLimitSampleIfChanged(ctx, s); err != nil {
		t.Fatal(err)
	}
	var nonNull int
	if err := db.QueryRow(`SELECT COUNT(*) FROM limit_samples WHERE five_hour_pct IS NOT NULL OR five_hour_resets_at IS NOT NULL
		OR seven_day_pct IS NOT NULL OR seven_day_resets_at IS NOT NULL OR cache_warm IS NOT NULL OR cache_ttl IS NOT NULL
		OR model IS NOT NULL OR cc_version IS NOT NULL`).Scan(&nonNull); err != nil || nonNull != 0 {
		t.Errorf("absent values must be stored as NULL: %d rows (%v)", nonNull, err)
	}
	last, _, _ := db.LastLimitSample(ctx, "c-abc")
	if !last.SameValues(s) {
		t.Errorf("round trip: %+v", last)
	}
}

// LastLimitSamples gives each session's newest sample in the window, and leaves older sessions out.
func TestLastLimitSamples(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	base := time.UnixMilli(1_700_000_000_000)
	put := func(key string, at time.Time, five float64) {
		s := LimitSample{TS: at, SessionKey: key, FiveHourPct: f64(five)}
		if _, err := db.InsertLimitSampleIfChanged(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	put("a", base, 10)
	put("a", base.Add(time.Hour), 85)
	put("b", base.Add(-48*time.Hour), 99) // before the window
	put("c", base.Add(2*time.Hour), 40)
	got, err := db.LastLimitSamples(ctx, base.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || *got["a"].FiveHourPct != 85 || *got["c"].FiveHourPct != 40 || got["a"].SevenDayPct != nil {
		t.Fatalf("got %+v", got)
	}
}
