package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/optimize"
)

// The replay seam. `trove stress --replay-dir` rebuilds tool calls and turns from the user's own session logs and
// asks what the hooks would have done with them. Everything here runs in memory: the engine gets an in-memory
// ledger instead of the session journal, no recovery store (so every recoverable optimizer stays in shadow, which
// stores nothing), no kill file and no environment, and a Read's file is described from the text the log recorded
// instead of the disk as it is now. Nothing is written, and nothing from a call is kept beyond the session's ledger,
// which holds hashes and sizes only. Every figure is an estimate.

// ReplayHooks are the hook optimizers a replay can run, in the order they are reported.
var ReplayHooks = []string{
	config.OptimizerHookRepeatRead,
	config.OptimizerHookReadLimit,
	config.OptimizerHookLargeOutput,
	config.OptimizerHookQuietCommands,
	config.OptimizerNoiseNormalizer,
	config.OptimizerOutputTrimmer,
	config.OptimizerHookOutputDedup,
	config.OptimizerHookReadOutline,
	config.OptimizerHookCommandFilter,
	config.OptimizerHookOutputPreview,
}

// ReplayGuardNames are the rebuild guards a replay can count triggers for.
var ReplayGuardNames = []string{config.OptimizerHookColdResume, config.OptimizerHookModelSwitch, config.OptimizerHookColdCompact}

// ErrNotReplayable is returned for a hook the replay cannot run.
var ErrNotReplayable = errors.New("not replayable")

// ReplayCall is one tool call rebuilt from a session log: the call, its output, and when the output came back.
type ReplayCall struct {
	Tool    string
	Input   json.RawMessage
	Output  string // for a Read, the file's text as the log recorded it
	IsError bool
	At      time.Time
	// Prompts is how many typed prompts the session had seen at the call.
	Prompts int
}

// ReplayResult is what one hook would have done with one call.
type ReplayResult struct {
	Acted bool
	// Bytes and Tokens are what it would have kept out of the context (estimated). Zero for a hook that acts
	// without an estimate of its own (a hint, a quieter command).
	Bytes  int64
	Tokens int64
}

// ReplayState is one replayed session's memory for every hook: an in-memory ledger per hook, so each hook is
// replayed on its own, as if it were the only one on.
type ReplayState struct {
	ledgers map[string]*memLedger
	engine  *optimize.Engine
}

// NewReplayState returns the memory for one replayed session.
func NewReplayState() *ReplayState {
	cfg := config.Default()
	cfg.Optimize.BudgetMS = 5000 // a replay is not on the agent's clock; a short budget would only skip work
	return &ReplayState{
		ledgers: map[string]*memLedger{},
		engine:  optimize.New(optimize.Options{Config: cfg, Getenv: func(string) string { return "" }}),
	}
}

// ReplayEstimate runs the shadow path of hook on one call: the PreToolUse step, then, for a call that succeeded,
// the PostToolUse step, as the hooks would. It returns ErrNotReplayable for a hook not in ReplayHooks.
func ReplayEstimate(hook string, st *ReplayState, c ReplayCall) (ReplayResult, error) {
	if !replayable(hook) {
		return ReplayResult{}, ErrNotReplayable
	}
	led := st.ledgers[hook]
	if led == nil {
		led = &memLedger{m: map[string]optimize.ReadEntry{}}
		st.ledgers[hook] = led
	}
	led.prompts = c.Prompts
	sess := optimize.Session{
		Key: "replay", Agent: AgentClaude, Now: c.At, TroveRun: true, Ledger: led,
		State: func(name string) string {
			if name == hook && inScope(name, c.Tool) {
				return config.StateShadow
			}
			return config.StateOff
		},
		// The file as the log recorded it, not as it is on disk today.
		Stat: func(_ string, limit int, hash bool) (optimize.FileStat, bool) {
			if c.IsError {
				return optimize.FileStat{}, false
			}
			return optimize.StatContent([]byte(c.Output), limit, hash)
		},
	}
	call := optimize.ToolCall{Name: c.Tool, Input: c.Input}
	var res ReplayResult
	if preToolHooked(c.Tool) {
		_, reps := st.engine.TransformToolInput(context.Background(), call, sess)
		for _, r := range reps {
			if r.Name != hook || r.Err != "" || r.Decision == nil {
				continue
			}
			switch r.Decision.Kind {
			case optimize.KindWouldBlock, optimize.KindWouldRewrite, optimize.KindWouldAdvise:
				res.Acted = true
				res.Bytes += r.Decision.Bytes
				res.Tokens += r.Decision.Tokens
			}
		}
	}
	// PostToolUse fires only for a call that succeeded.
	if !c.IsError && (c.Tool == "Read" || postOutputTool(c.Tool)) {
		_, reps := st.engine.TransformToolOutput(context.Background(), call, optimize.ToolOutput{Parts: []optimize.Part{{Text: c.Output}}}, sess)
		for _, r := range reps {
			if r.Name != hook || r.Err != "" || !r.Changed {
				continue
			}
			res.Acted = true
			res.Bytes += int64(r.BytesRemoved)
			res.Tokens += r.TokensRemoved
		}
	}
	return res, nil
}

func replayable(hook string) bool {
	for _, h := range ReplayHooks {
		if h == hook {
			return true
		}
	}
	return false
}

// preToolHooked reports whether a PreToolUse hook that runs the engine sees the tool: pre_tool_repeat_read (Read),
// pre_tool_large_output (Bash) and pre_tool_code_write (Write, Edit, MultiEdit).
func preToolHooked(tool string) bool {
	switch tool {
	case "Read", "Bash", "Write", "Edit", "MultiEdit":
		return true
	}
	return false
}

// memLedger is the session journal in memory. It holds what the engine puts in it: hashes, sizes and times.
type memLedger struct {
	m       map[string]optimize.ReadEntry
	prompts int
}

func (l *memLedger) Get(k string) (optimize.ReadEntry, bool) { e, ok := l.m[k]; return e, ok }
func (l *memLedger) Put(k string, e optimize.ReadEntry)      { l.m[k] = e }
func (l *memLedger) Delete(k string)                         { delete(l.m, k) }
func (l *memLedger) Prompts() int                            { return l.prompts }
func (l *memLedger) Save() error                             { return nil }

// ReplayRequest is one main-thread request of a replayed session, with the usage its log recorded.
type ReplayRequest struct {
	At                              time.Time
	Model                           string
	Input, CacheRead, CacheCreation int64
	CacheWrite5m, CacheWrite1h      int64 // the cache_creation split, when the log has one
}

// ReplayTrigger is one time a guard would have acted. Guards change no request, so there is no saving: only the
// rebuild the guard would have flagged.
type ReplayTrigger struct {
	Guard         string
	At            time.Time // when it would have acted; for a model switch, the last request before the switch
	Kind          string    // the kind the guard records in shadow: would_advise or would_block
	RebuildTokens int64     // estimated
}

// ReplayGuards counts when the rebuild guards would have acted on one session, from its requests (time order),
// the times of its typed prompts and of its manual compactions. It uses the guards' own settings (cfg's, as the
// snapshot pins them), cache-lifetime reading and decision, in shadow. Each guard acts at most once a session, as
// its marker makes it. Without the plan-limit fit only the token threshold applies.
func ReplayGuards(cfg config.Config, reqs []ReplayRequest, prompts, manualCompacts []time.Time) []ReplayTrigger {
	s := BuildSnapshot(cfg, nil, false, time.Time{}).ColdResume.settings()
	reqs = append([]ReplayRequest(nil), reqs...)
	sort.SliceStable(reqs, func(i, j int) bool { return reqs[i].At.Before(reqs[j].At) })
	main := make([]mainRequest, 0, len(reqs))
	for _, r := range reqs {
		if !strings.HasPrefix(r.Model, "claude-") {
			continue // a line Claude Code wrote itself
		}
		u := transcriptUsage{Input: r.Input, CacheRead: r.CacheRead, CacheCreation: r.CacheCreation}
		if r.CacheWrite5m > 0 || r.CacheWrite1h > 0 {
			u.Split = &struct {
				Eph5m int64 `json:"ephemeral_5m_input_tokens"`
				Eph1h int64 `json:"ephemeral_1h_input_tokens"`
			}{r.CacheWrite5m, r.CacheWrite1h}
		}
		m := mainRequest{at: r.At, model: r.Model, prompt: u.prompt(), ttl: u.ttl()}
		if m.ttl == 0 && len(main) > 0 {
			m.ttl = main[len(main)-1].ttl // the newest cache write seen, as lastMainRequest reads it
		}
		main = append(main, m)
	}
	// last is the newest main request before t, with the cache lifetime in effect then.
	last := func(t time.Time) (mainRequest, time.Duration, bool) {
		i := sort.Search(len(main), func(i int) bool { return !main[i].at.Before(t) })
		if i == 0 {
			return mainRequest{}, 0, false
		}
		m := main[i-1]
		ttl := m.ttl
		if ttl <= 0 {
			ttl = coldDefaultTTL
		}
		return m, ttl, true
	}
	var out []ReplayTrigger
	// hook_cold_resume, idle case: a prompt after a gap longer than the cache lifetime. The resume case needs
	// Claude Code's SessionStart figures, which the log does not have.
	for _, p := range sortedTimes(prompts) {
		t, ttl, ok := last(p)
		if !ok || p.Sub(t.at) <= ttl {
			continue
		}
		r := rebuild{tokens: t.prompt, model: t.model, ttl: ttl}
		if d := decideCold(stateShadow, s, caseIdle, r, false); d.kind != "" {
			out = append(out, ReplayTrigger{Guard: config.OptimizerHookColdResume, At: p, Kind: d.kind, RebuildTokens: r.tokens})
			break
		}
	}
	// hook_model_switch: a main request on another model than the one before it, while that one's cache was warm.
	for i := 1; i < len(main); i++ {
		prev, cur := main[i-1], main[i]
		ttl := prev.ttl
		if ttl <= 0 {
			ttl = coldDefaultTTL
		}
		if cur.model == prev.model || cur.at.Sub(prev.at) > ttl || prev.prompt <= 0 {
			continue
		}
		r := rebuild{tokens: prev.prompt, model: cur.model, ttl: ttl}
		d := decideCold(stateShadow, coldSettings{action: config.ColdResumeWarn, minTokens: s.minTokens, minWeekPct: s.minWeekPct}, caseIdle, r, false)
		if d.kind != "" {
			// The log does not say when the user switched, only that it was after prev; the warning precedes cur.
			out = append(out, ReplayTrigger{Guard: config.OptimizerHookModelSwitch, At: prev.at, Kind: d.kind, RebuildTokens: r.tokens})
			break
		}
	}
	// hook_cold_compact: a manual /compact after the cache expired.
	for _, c := range sortedTimes(manualCompacts) {
		t, ttl, ok := last(c)
		if !ok || c.Sub(t.at) <= ttl {
			continue
		}
		r := rebuild{tokens: t.prompt, model: t.model, ttl: ttl, uncached: true}
		d := decideCold(stateShadow, coldSettings{action: config.ColdResumeAsk, minTokens: s.minTokens, minWeekPct: s.minWeekPct}, caseResume, r, true)
		if d.kind != "" {
			out = append(out, ReplayTrigger{Guard: config.OptimizerHookColdCompact, At: c, Kind: d.kind, RebuildTokens: r.tokens})
			break
		}
	}
	return out
}

func sortedTimes(ts []time.Time) []time.Time {
	out := append([]time.Time(nil), ts...)
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// TypedPromptLine reports whether a log line is a prompt the user typed, read as the cold-resume guard reads one:
// not a tool result, a compaction summary, a line Claude Code wrote itself or a slash-command wrapper.
func TypedPromptLine(line []byte) bool {
	var l transcriptLine
	if json.Unmarshal(line, &l) != nil || l.Type != "user" || l.IsSidechain || l.Message == nil {
		return false
	}
	return typedPrompt(l) != ""
}
