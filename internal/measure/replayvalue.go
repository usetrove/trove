package measure

import (
	"time"

	"github.com/usetrove/trove/internal/measure/limitfit"
)

// ReplayRequest is one main-thread request of a session that `trove stress --replay-dir` rebuilt from its log, with
// the usage the log recorded. Compacted marks the first request after a compaction boundary.
type ReplayRequest struct {
	At                                             time.Time
	Model                                          string
	Input, CacheRead, Write5m, Write1h, WriteOther int64
	Output                                         int64
	Compacted                                      bool
	// CompactedAt is when the compaction boundary before a Compacted request was written, when the log says.
	CompactedAt time.Time
}

// ReplayLedger values what a replay estimates, exactly as HookUseValueOf values a recorded use: tokens kept out at
// time t are worth a cache write on the first request after t and a cache read (or a write, when that request's
// cache was cold) on every later one, until a compaction. Fixed per-request text (tool definitions) is charged on
// every request. It holds token counts by model only. Everything it returns is estimated.
type ReplayLedger struct {
	reqs  []useReq
	bound []time.Time // per request, its compaction boundary's time; zero when none or unknown
	led   tokenLedger
}

// NewReplayLedger returns an empty ledger over one session's requests, which must be in time order.
func NewReplayLedger(reqs []ReplayRequest) *ReplayLedger {
	l := &ReplayLedger{led: tokenLedger{}}
	for _, r := range reqs {
		l.reqs = append(l.reqs, useReq{ts: r.At.UnixMilli(), model: r.Model, input: r.Input, read: r.CacheRead,
			w5m: r.Write5m, w1h: r.Write1h, wOt: r.WriteOther, output: r.Output, compacted: r.Compacted})
		l.bound = append(l.bound, r.CompactedAt)
	}
	return l
}

// Use adds n tokens entering (or kept out of) the context at t. Text that enters after a compaction boundary, such
// as a warning on the prompt typed after a /compact, is in the first request after it, which carry would otherwise
// treat as summarised away: a replay knows the boundary's time, so it carries such text from that request on.
func (l *ReplayLedger) Use(at time.Time, n int64) {
	i := after(l.reqs, at.UnixMilli())
	if i < len(l.reqs) && l.reqs[i].compacted && !l.bound[i].IsZero() && at.After(l.bound[i]) {
		rest := append([]useReq(nil), l.reqs[i:]...)
		rest[0].compacted = false
		carry(rest, 0, n, l.led)
		return
	}
	carry(l.reqs, i, n, l.led)
}

// Fixed adds n tokens carried by every request of the session.
func (l *ReplayLedger) Fixed(n int64) { carryFixed(l.reqs, n, l.led) }

// FixedRange adds the part of Fixed(n) that falls on requests [from, to): what a span of the session (a task)
// pays for fixed text. The spans of a session add up to Fixed exactly.
func (l *ReplayLedger) FixedRange(from, to int, n int64) {
	from, to = max(0, from), min(len(l.reqs), to)
	for j := from; j < to; j++ {
		r := l.reqs[j]
		typ := limitfit.TCacheRead
		if j == 0 || r.cold() {
			typ = r.writeType()
		}
		l.led.add(r.model, typ, n)
	}
}

// ByModel is what the ledger holds, by model and token type (a copy).
func (l *ReplayLedger) ByModel() map[string][limitfit.NTypes]int64 {
	out := make(map[string][limitfit.NTypes]int64, len(l.led))
	for m, t := range l.led {
		out[m] = *t
	}
	return out
}

// Tokens is what the ledger holds, as cache writes and cache reads.
func (l *ReplayLedger) Tokens() (writes, reads int64) {
	for _, t := range l.led {
		writes += t[limitfit.TWrite5m] + t[limitfit.TWrite1h]
		reads += t[limitfit.TCacheRead]
	}
	return writes, reads
}

// Value is the ledger in v's metric; unpriced names models left out because they could not be priced.
func (l *ReplayLedger) Value(v UseValuer, at time.Time) (float64, []string) {
	return l.led.total(v, at)
}
