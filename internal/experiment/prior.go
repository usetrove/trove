package experiment

import (
	_ "embed"
	"fmt"
	"math"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/usetrove/trove/internal/technique"
)

//go:embed priors.toml
var embeddedPriors []byte

// Ship rule from the benchmark lab (config.yaml in usetrove/trove-data, whose
// trovebench/defaults_gen.py mirrors these constants and tests that they match).
// An optimizer is only suggested when the lab's evidence clears it.
const (
	ShipMinCostReduction = 0.05 // min_cost_reduction_pct
	ShipSuccessMargin    = 0.05 // success_margin_pts, as a fraction
	ShipMinPairs         = 30   // min_pairs
)

// heterogeneity is the spread (as a relative cost change) between users that a
// benchmark average cannot capture. It widens the prior so one user's data can
// move it.
const heterogeneity = 0.05

// planShareWidening multiplies heterogeneity when a prior measured on API-key
// traffic (a relative change in dollars) seeds a subscriber's belief, whose
// headline is a share of the plan limit. The two units are not the same: the
// plan meter weighs tokens in ways list prices do not, so a dollar saving need
// not be the same share-of-limit saving. PLACEHOLDER: 3 is a judgement, not a
// measurement. Replace it once subscription-arm results (recorded by hand, see
// docs/decisions/subscription-bench-runs.md) can be compared with API-key
// results on the same tasks.
const planShareWidening = 3.0

// Auth values: how the benchmark's agent was signed in.
const (
	AuthAPIKey       = "api_key"
	AuthSubscription = "subscription"
)

// Prior is one optimizer's benchmark-lab result, from a study that changed
// that optimizer alone (never from a bundle of several).
type Prior struct {
	CostChange   float64 `toml:"cost_change"`
	CostCILow    float64 `toml:"cost_ci_low"`
	CostCIHigh   float64 `toml:"cost_ci_high"`
	SuccessDiff  float64 `toml:"success_diff"`
	SuccessCILow float64 `toml:"success_ci_low"`
	Pairs        int     `toml:"pairs"`
	Source       string  `toml:"source"`
	// Agent and AgentVersion are the agent the study ran (claude_code) and its pinned version.
	Agent        string `toml:"agent"`
	AgentVersion string `toml:"agent_version"`
	// Auth is how that agent was signed in: AuthAPIKey or AuthSubscription.
	Auth string `toml:"auth"`
}

// Priors maps optimizer name to its benchmark prior.
type Priors struct {
	Version    int              `toml:"version"`
	Optimizers map[string]Prior `toml:"optimizers"`
}

// LoadPriors parses a priors file. A nil or empty input means no priors.
func LoadPriors(b []byte) (Priors, error) {
	var p Priors
	if len(b) > 0 {
		if err := toml.Unmarshal(b, &p); err != nil {
			return Priors{}, fmt.Errorf("the benchmark priors file is not valid: %w", err)
		}
	}
	for n, v := range p.Optimizers {
		if err := v.validate(n); err != nil {
			return Priors{}, err
		}
	}
	return p, nil
}

// BenchSourcePrefix starts the source of a prior or threshold that came from a
// pre-registered study in the benchmark lab: "trove-data:<study>@<lock hash>".
const BenchSourcePrefix = "trove-data:"

// legacyBenchSourcePrefix is the same kind of source written before the lab moved
// from bench/ to usetrove/trove-data (2026-12-09). It is accepted for one release
// so an older priors or thresholds file still loads. Remove it after 0.7.0.
const legacyBenchSourcePrefix = "bench:"

// IsBenchmarkSource reports whether src names a benchmark study, in the current
// or the legacy form, with something after the prefix.
func IsBenchmarkSource(src string) bool {
	src = strings.TrimSpace(src)
	for _, pre := range []string{BenchSourcePrefix, legacyBenchSourcePrefix} {
		if strings.HasPrefix(src, pre) && len(src) > len(pre) {
			return true
		}
	}
	return false
}

// otherSourcePrefixes are the evidence kinds a prior may come from besides a
// benchmark study, in the order the plan uses them: opt-in contributed data,
// then team pools.
var otherSourcePrefixes = []string{"contribute:", "team:"}

// validate rejects a prior that does not name where it came from or whose
// numbers contradict each other. A prior nobody can trace, or one whose
// estimate sits outside its own range, is dropped with an error rather than
// trusted.
func (p Prior) validate(name string) error {
	if p.Pairs < 1 || p.CostCIHigh < p.CostCILow {
		return fmt.Errorf("benchmark prior for %q needs pairs of at least 1 and cost_ci_high not below cost_ci_low", name)
	}
	src := strings.TrimSpace(p.Source)
	named := IsBenchmarkSource(src)
	for _, pre := range otherSourcePrefixes {
		if strings.HasPrefix(src, pre) && len(src) > len(pre) {
			named = true
		}
	}
	if !named {
		return fmt.Errorf("benchmark prior for %q must name its source (a source starting with %s, contribute: or team:); regenerate the file with `python -m trovebench defaults`", name, BenchSourcePrefix)
	}
	if p.CostChange < p.CostCILow || p.CostChange > p.CostCIHigh {
		return fmt.Errorf("benchmark prior for %q has a cost_change that is not inside its own cost range", name)
	}
	if p.SuccessDiff < p.SuccessCILow {
		return fmt.Errorf("benchmark prior for %q has a success_diff below its own success_ci_low, so its success range is wrong", name)
	}
	if strings.TrimSpace(p.Agent) == "" {
		return fmt.Errorf("benchmark prior for %q must name the agent it was measured with", name)
	}
	if IsBenchmarkSource(src) && strings.TrimSpace(p.AgentVersion) == "" {
		return fmt.Errorf("benchmark prior for %q comes from a study, so it must name the agent version the study pinned", name)
	}
	if p.Auth != AuthAPIKey && p.Auth != AuthSubscription {
		return fmt.Errorf("benchmark prior for %q must say how the agent was signed in: auth = %q or %q", name, AuthAPIKey, AuthSubscription)
	}
	return nil
}

// DefaultPriors returns the priors shipped in the binary.
func DefaultPriors() Priors {
	p, err := LoadPriors(embeddedPriors)
	if err != nil {
		return Priors{} // an unreadable embedded file means no prior, never a wrong one
	}
	return p
}

// init hands the shipped priors to technique.PriorOf, so the technique registry declares a prior by name without a
// copy. The conversion to technique.BenchPrior compiles only while the two structs have the same fields.
func init() {
	p := DefaultPriors()
	technique.SetPriorLookup(func(name string) (technique.BenchPrior, bool) {
		x, ok := p.Optimizers[name]
		if !ok {
			return technique.BenchPrior{}, false
		}
		return technique.BenchPrior(x), true
	})
}

// sd is the prior's standard deviation for the effect on one user: the
// benchmark's own uncertainty plus the spread between users. For a subscriber
// (planShare: the user's headline is a share of the plan limit) a prior
// measured with an API key is in a different unit, so the spread between users
// is widened by planShareWidening.
func (p Prior) sd(planShare bool) float64 {
	se := (p.CostCIHigh - p.CostCILow) / (2 * 1.96)
	h := heterogeneity
	if planShare && p.Auth == AuthAPIKey {
		h *= planShareWidening
	}
	return math.Sqrt(se*se + h*h)
}

// Supports reports whether the benchmark evidence alone clears the ship rule:
// enough pairs, the whole cost interval at least ShipMinCostReduction below
// zero, and success not worse than the margin.
func (p Prior) Supports() (bool, string) {
	switch {
	case p.Pairs < ShipMinPairs:
		return false, fmt.Sprintf("the benchmark has %d paired runs; it needs at least %d", p.Pairs, ShipMinPairs)
	case p.CostCIHigh > -ShipMinCostReduction:
		return false, fmt.Sprintf("the benchmark's cost range does not clearly reach a %.0f%% reduction", ShipMinCostReduction*100)
	case p.SuccessCILow < -ShipSuccessMargin:
		return false, fmt.Sprintf("the benchmark could not rule out a success drop of more than %.0f points", ShipSuccessMargin*100)
	}
	return true, "the benchmark lab's paired runs clear the ship rule"
}

// Combined is the user's own estimate shrunk toward the prior.
type Combined struct {
	Value float64 `json:"value"`
	Low   float64 `json:"low"`
	High  float64 `json:"high"`
}

// combine is a normal-normal update. The data's standard error comes from its
// bootstrap interval. The prior pulls a noisy estimate toward the lab result;
// a precise estimate from many sessions barely moves.
//
// A prior never hides a loss: if the user's own range is wholly above zero (their
// sessions measurably cost more), it is shown unchanged, however good the
// benchmark looked.
//
// planShare is true when the user's headline is a share of the plan limit (a
// subscriber); see Prior.sd.
func combine(est, lo, hi float64, p Prior, planShare bool) Combined {
	if lo > 0 {
		return Combined{Value: est, Low: lo, High: hi}
	}
	se := (hi - lo) / (2 * 1.96)
	if se < 1e-6 {
		se = 1e-6
	}
	ps := p.sd(planShare)
	wd, wp := 1/(se*se), 1/(ps*ps)
	mean := (est*wd + p.CostChange*wp) / (wd + wp)
	half := 1.96 / math.Sqrt(wd+wp)
	return Combined{Value: mean, Low: mean - half, High: mean + half}
}

// confidence names how much the range can be trusted: how narrow it is and how
// many sessions stand behind it. It is a plain label, not a probability.
func confidence(low, high float64, perArm, minPerArm int) string {
	half := (high - low) / 2
	switch {
	case half <= 0.03 && perArm >= 2*minPerArm:
		return "high"
	case half <= 0.10 && perArm >= minPerArm:
		return "medium"
	}
	return "low"
}
