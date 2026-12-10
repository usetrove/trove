package measure

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/usetrove/trove/internal/store"
)

// PerCallLine is one hook's per-call numbers for `trove status`.
type PerCallLine struct {
	Hook string `json:"hook"`
	// Acted and HeldOut count the calls compared (measured); Pending those in sessions still running.
	Acted   int `json:"acted"`
	HeldOut int `json:"held_out"`
	Pending int `json:"pending,omitempty"`
	// Net is the summed net value of the acted calls, in Metric (estimated); nil when it could not be priced.
	Net    *Figure `json:"net,omitempty"`
	Metric string  `json:"metric,omitempty"`
	// FetchedBack counts acted calls the agent undid within the window (measured).
	FetchedBack Figure `json:"fetched_back"`
	// OffLabels are the prompt labels the hook is switched off for; RolledBack is true when it is off everywhere.
	OffLabels  []string `json:"off_labels,omitempty"`
	RolledBack bool     `json:"rolled_back,omitempty"`
	Verdict    string   `json:"verdict"`
	Reason     string   `json:"reason"`
}

// PerCallStatus is every hook's per-call numbers in w, with the labels it is switched off for.
func PerCallStatus(ctx context.Context, db *store.DB, w Window, opts PerCallOptions) ([]PerCallLine, error) {
	rs, err := EvaluatePerCall(ctx, db, w, opts)
	if err != nil {
		return nil, err
	}
	off, err := LabelRollbacks(ctx, db)
	if err != nil {
		return nil, err
	}
	rolled, err := Overrides(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make([]PerCallLine, 0, len(rs))
	for _, r := range rs {
		l := PerCallLine{Hook: r.Hook, Acted: r.Acted, HeldOut: r.HeldOut, Pending: r.Pending, Metric: r.Metric,
			FetchedBack: Figure{Label: Measured, N: r.Acted}, OffLabels: off[r.Hook], Verdict: r.Verdict, Reason: r.Reason}
		_, l.RolledBack = rolled[r.Hook]
		if m := r.FetchBack; m != nil {
			l.FetchedBack.Value = math.Round(m.Acted * float64(m.NActed))
		}
		if m := r.Net; m != nil {
			l.Net = &Figure{Value: m.Acted * float64(m.NActed), Label: Estimated, N: m.NActed, Unpriced: len(r.Unpriced)}
		}
		out = append(out, l)
	}
	return out, nil
}

// PerCallText is the per-call section of `trove status`, or "" when no hook held out a call.
func PerCallText(lines []PerCallLine, days int) string {
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Per-call results, last %d days (each hook's calls compared with the ones it held out at random):", days)
	for _, l := range lines {
		net := "net not known yet"
		if l.Acted > 0 {
			net = "net not priced"
		}
		if l.Net != nil {
			net = "net " + MetricText(l.Metric, l.Net.Value) + " (estimated)"
		}
		fmt.Fprintf(&b, "\n  %s: acted %d times, held out %d, %s, fetched back %d (measured).", l.Hook, l.Acted, l.HeldOut, net,
			int(l.FetchedBack.Value))
		if l.Pending > 0 {
			fmt.Fprintf(&b, " %d more wait for their session to end.", l.Pending)
		}
		b.WriteString("\n    " + l.Reason)
		switch {
		case l.RolledBack:
			b.WriteString("\n    Off everywhere: rolled back to shadow.")
		case len(l.OffLabels) > 0:
			b.WriteString("\n    Off for " + strings.Join(l.OffLabels, ", ") + " prompts.")
		}
	}
	return b.String()
}
