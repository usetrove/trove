package optimize

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/usetrove/trove/internal/config"
)

// DefaultBytesPerToken is the ratio used to turn removed bytes into an
// estimated token count (it matches analyze's default calibration).
const DefaultBytesPerToken = 3.5

// Pin is the optimizer configuration frozen for one session. Config edits made
// after a session starts only affect later sessions (PRINCIPLES.md rule 5), and a
// gateway restart reloads the pin so output does not change mid-session.
type Pin struct {
	SessionKey   string            `json:"session_key"`
	States       map[string]string `json:"states"`
	CustomAgents []string          `json:"custom_agents"`
	// CacheTTL is the per-marker cache lifetime for cache_breakpoints. A pin
	// saved before it existed loads as all 5 minutes, which is what it ran with.
	CacheTTL config.CacheTTL `json:"cache_ttl,omitzero"`
	// Verbosity is the level verbosity_steer uses. A pin saved before it existed
	// loads empty, which means concise, the only level there was.
	Verbosity string `json:"verbosity,omitempty"`
	// RouteTo is the model model_router may step down to. A pin saved before it
	// existed loads empty, which leaves model_router idle.
	RouteTo string `json:"route_to,omitempty"`
	// RouteAt is model_router's mode (config.RouteAtToolTurns or RouteAtTaskBreaks). A pin saved before it existed
	// loads empty, which is tool turns, the only mode there was.
	RouteAt       string    `json:"route_at,omitempty"`
	BytesPerToken float64   `json:"bytes_per_token"`
	PinnedAt      time.Time `json:"pinned_at"`
	// Confounders are the tag names (never text) of things present at session
	// start that can change cost by themselves. See DetectConfounders.
	Confounders []string `json:"confounders,omitempty"`
}

// PinStore persists pins across gateway restarts. Implementations must be safe
// for concurrent use.
type PinStore interface {
	Load(ctx context.Context, sessionKey string) (Pin, bool, error)
	Save(ctx context.Context, p Pin) error
}

const maxPins = 4096

// pinBook is an in-memory pin cache in front of an optional PinStore.
type pinBook struct {
	mu    sync.Mutex
	pins  map[string]Pin
	store PinStore
	// recoverable is true when trimmed output can be stored and fetched back, so
	// the output trimmer may be "on". It is fixed when the engine is built.
	recoverable bool
	// extras supplies the states of third-party tools (internal/external) when a
	// session starts. Nil means there are none. Their names are pinned with the
	// session like built-ins, so measurement can tell on sessions from off ones.
	extras func() map[string]string
}

func newPinBook(store PinStore) *pinBook {
	return &pinBook{pins: map[string]Pin{}, store: store}
}

// get returns the session's pin, creating it from cfg on the session's first
// request. A store failure never blocks a request: the in-memory pin is used.
func (b *pinBook) get(ctx context.Context, key string, cfg config.Config, bpt float64, now time.Time, gate StateGate) (Pin, error) {
	return b.getFor(ctx, key, cfg, bpt, now, gate, nil)
}

// getFor is get with the session's first request body, which is searched once,
// when the pin is created, for confounder tags (see DetectConfounders).
func (b *pinBook) getFor(ctx context.Context, key string, cfg config.Config, bpt float64, now time.Time, gate StateGate, body []byte) (Pin, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p, ok := b.pins[key]; ok {
		return p, nil
	}
	var storeErr error
	if b.store != nil {
		p, ok, err := b.store.Load(ctx, key)
		if err != nil {
			storeErr = err
		} else if ok {
			b.put(p)
			return p, nil
		}
	}
	var extraNames []string
	var extraStates map[string]string
	if b.extras != nil {
		if ex := b.extras(); len(ex) > 0 {
			extraStates = ex
			merged := make(map[string]string, len(cfg.Optimizers)+len(ex))
			for k, v := range cfg.Optimizers {
				merged[k] = v
			}
			for k, v := range ex {
				merged[k] = v
				extraNames = append(extraNames, k)
			}
			sort.Strings(extraNames)
			cfg.Optimizers = merged
		}
	}
	p := newPinFor(key, cfg, bpt, now, gate, b.recoverable, extraNames...)
	p.Confounders = DetectConfounders(body, extraStates)
	b.put(p)
	if b.store != nil && storeErr == nil {
		storeErr = b.store.Save(ctx, p)
	}
	return p, storeErr
}

func (b *pinBook) put(p Pin) {
	if len(b.pins) >= maxPins {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(b.pins))
		for k, v := range b.pins {
			all = append(all, kv{k, v.PinnedAt})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, e := range all[:len(all)/4] {
			delete(b.pins, e.k)
		}
	}
	b.pins[p.SessionKey] = p
}

// StateGate may lower an optimizer's state when a session starts (baseline
// period, guardrail rollback, interleaving). It is called once per optimizer
// per new session and its answer is pinned with the session. It must be quick
// and must not block; the engine only ever lowers states with the result
// (on -> shadow/off, shadow -> off), never raises them.
type StateGate func(sessionKey, optimizer, configured string, now time.Time) string

func newPin(key string, cfg config.Config, bpt float64, now time.Time, gate StateGate) Pin {
	return newPinFor(key, cfg, bpt, now, gate, false)
}

func newPinFor(key string, cfg config.Config, bpt float64, now time.Time, gate StateGate, recoverable bool, extra ...string) Pin {
	states := make(map[string]string, len(PipelineNames)+len(extra))
	isExtra := map[string]bool{}
	for _, n := range extra {
		isExtra[n] = true
	}
	for _, n := range append(append([]string{}, PipelineNames...), extra...) {
		s := ClampForMode(cfg, n, effectiveStateFor(n, cfg.OptimizerState(n), recoverable))
		// A third-party tool acts inside the agent's own config, where the gate
		// cannot reach it, so its pin records what is really there. Pinning a
		// lowered state would label sessions that ran the tool as "off".
		if gate != nil && !isExtra[n] {
			s = lowerOf(s, effectiveStateFor(n, gate(key, n, s, now), recoverable))
		}
		states[n] = s
	}
	// One output-style rule set at a time: a third-party brevity rule set that is really on
	// in the agent's config wins, because Trove cannot switch it off for one session.
	for _, n := range extra {
		if states[n] == config.StateOn && claimsBehaviorRules(strings.TrimPrefix(n, "ext_")) {
			states[OptimizerVerbositySteer] = config.StateOff
		}
	}
	return Pin{
		SessionKey:    key,
		States:        states,
		CustomAgents:  append([]string{}, cfg.Optimize.CustomAgents...),
		CacheTTL:      cfg.Optimize.CacheTTL,
		Verbosity:     cfg.Optimize.Verbosity,
		RouteTo:       cfg.Optimize.RouteTo,
		RouteAt:       cfg.Optimize.RouteAt,
		BytesPerToken: bpt,
		PinnedAt:      now.UTC(),
	}
}

func rank(s string) int {
	switch s {
	case config.StateOn:
		return 2
	case config.StateShadow:
		return 1
	}
	return 0
}

// lowerOf returns the lower of two states, so a gate can never turn anything on.
func lowerOf(a, b string) string {
	if rank(b) < rank(a) {
		return b
	}
	return a
}

// EffectiveState is the state an optimizer really runs in for a configured
// state when trimmed output cannot be recovered: the same clamp the engine
// applies when it pins a session.
func EffectiveState(name, state string) string { return effectiveState(name, state) }

// EffectiveStateFor is EffectiveState when recoverable says whether trimmed
// output can be fetched back (the MCP server is registered and the recovery
// store works).
func EffectiveStateFor(name, state string, recoverable bool) string {
	return effectiveStateFor(name, state, recoverable)
}

func effectiveState(name, state string) string { return effectiveStateFor(name, state, false) }

// effectiveStateFor clamps a configured state to what is allowed. The output
// trimmer removes text from tool results, so it may be on only when the agent
// can fetch the full output back (trove_fetch_full); otherwise it stays in
// shadow, which only estimates.
func effectiveStateFor(name, state string, recoverable bool) string {
	if config.IsGatewayBehavior(name) && !config.GatewayActive(name) && state == config.StateOn {
		return config.StateShadow // this gateway behavior has no active mode yet; on would only estimate
	}
	if (name == config.OptimizerOutputTrimmer || name == config.OptimizerHookOutputDedup || name == config.OptimizerHookReadOutline || name == config.OptimizerHookOutputPreview || name == config.OptimizerHookCommandFilter || name == config.OptimizerHookDeltaReread || name == config.OptimizerHookSearchGroup || name == config.OptimizerHookMCPTrim) && state == config.StateOn && !recoverable {
		return config.StateShadow
	}
	if ShadowOnly(name) && state == config.StateOn {
		return config.StateShadow
	}
	switch state {
	case config.StateShadow, config.StateOn:
		return state
	}
	return config.StateOff
}

// customFor reports whether the agent label was marked custom in the pin.
// Claude Code and Codex are never custom, whatever the config says.
func (p Pin) customFor(agent string) bool {
	if agent == "claude_code" || agent == "codex" {
		return false
	}
	for _, a := range p.CustomAgents {
		if a == agent {
			return true
		}
	}
	return false
}

// ShadowOnly reports whether the optimizer may only run in shadow, whatever its configured state: tool_clear, until
// its clearing is checked against the response's applied edits (toolclear.go).
func ShadowOnly(name string) bool { return name == OptimizerToolClear }

// ClampForMode lowers a state that a configured mode has no evidence for yet: model_router with optimize.route_at =
// "task_breaks" runs in shadow until a benchmark verdict covers that mode (the launch-3 verdict covers tool turns).
func ClampForMode(cfg config.Config, name, state string) string {
	if name == OptimizerModelRouter && cfg.Optimize.RouteAt == config.RouteAtTaskBreaks && state == config.StateOn {
		return config.StateShadow
	}
	return state
}
