package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/hookcaps"
	"github.com/usetrove/trove/internal/optimize"
	"github.com/usetrove/trove/internal/recovery"
)

// This file is the whole of the hooks adapter's contact with the engine: build
// a neutral ToolCall from the hook's JSON, hand the session's storage over, and
// turn the engine's decision into what the agent expects. No optimization
// decision is made here.

// engineMargin is what the engine's budget leaves of callDeadline for starting
// up, reading the journal and printing.
const engineMargin = 30 * time.Millisecond

// engine returns the engine hooks call, built once per hook process. Hooks
// resolve states themselves (pins, rollbacks, the kill switch), so the engine's
// own config only supplies the per-call time budget. That budget is the hook's
// deadline less a margin, not the gateway's 25 ms: these optimizers read files
// and the journal, which the hook deadline has always allowed time for, and a
// budget shorter than that would silently skip work on a slow disk.
func (h *handler) engine() *optimize.Engine {
	if h.eng == nil {
		cfg := config.Default()
		budget := h.budget
		if budget <= 0 {
			budget = callDeadline
		}
		cfg.Optimize.BudgetMS = int((budget - engineMargin) / time.Millisecond)
		opts := optimize.Options{Config: cfg, Getenv: h.getenv, Now: h.now, KillFile: optimize.KillFile(h.dir)}
		if h.recover {
			// Without a recovery store the engine keeps the trimmer in shadow, so
			// a store that cannot be opened is not an error: nothing is trimmed.
			if rec := h.openRecovery(); rec != nil {
				opts.Recovery = rec
			}
		}
		h.eng = optimize.New(opts)
	}
	return h.eng
}

// openRecovery opens the store that holds the full text of trimmed output. The
// size cap and lifetime come from the snapshot (config [recovery]).
func (h *handler) openRecovery() optimize.RecoveryStore {
	if st := h.recoveryStore(); st != nil {
		return st
	}
	return nil
}

// recoveryStore opens the recovery store once per process, or nil when it cannot be opened (logged).
func (h *handler) recoveryStore() *recovery.Store {
	if h.recTried {
		return h.rec
	}
	h.recTried = true
	d := config.Default().Recovery
	if h.snap.RecoveryMaxMB > 0 {
		d.MaxMB = h.snap.RecoveryMaxMB
	}
	if h.snap.RecoveryTTLDays > 0 {
		d.TTLDays = h.snap.RecoveryTTLDays
	}
	st, err := recovery.Open(filepath.Join(h.dir, "recovery"), recovery.Options{
		MaxBytes: int64(d.MaxMB) << 20, TTL: time.Duration(d.TTLDays) * 24 * time.Hour})
	if err != nil {
		logf(h.dir, "recovery", "the recovery store could not be opened, so output is not trimmed: %v", err)
		return nil
	}
	h.rec = st
	return st
}

// capabilities loads the probe result once per process.
func (h *handler) capabilities() Capabilities {
	if h.caps == nil {
		c := LoadCapabilities(h.dir)
		h.caps = &c
	}
	return *h.caps
}

// keepRecall gives hook_delta_reread the recovery store: each version of a file the agent read is kept there, never
// in the database (rule 7). Both are nil when the store cannot be opened, and the optimizer then does nothing.
func (h *handler) keepRecall() (func(string) (string, error), func(string) (string, bool)) {
	rec := h.recoveryStore()
	if rec == nil {
		return nil, nil
	}
	keep := func(text string) (string, error) { return rec.Put([]byte(text)) }
	recall := func(id string) (string, bool) {
		t, _, err := rec.Get(id, 0, 0)
		return t, err == nil
	}
	return keep, recall
}

// filters is the command-filter rule set for a Bash call, loaded once per process: the built-in set with the user's
// ~/.trove/command-filters.toml over it. A user file with a problem is logged and the built-in set applies.
func (h *handler) filters(tool string) *optimize.FilterSet {
	if tool != "Bash" {
		return nil
	}
	if h.cmdFilters == nil {
		set, err := optimize.LoadFilters(h.dir)
		if err != nil {
			logf(h.dir, "command_filter", "%v", err)
		}
		h.cmdFilters = set
	}
	return h.cmdFilters
}

// rewriteKind says which kind of rewrite an optimizer does, or "" if it does not
// rewrite anything the agent could ignore.
func rewriteKind(name string) string {
	switch name {
	case config.OptimizerHookReadLimit, config.OptimizerHookQuietCommands:
		return RewriteInput
	case config.OptimizerNoiseNormalizer, config.OptimizerOutputTrimmer, config.OptimizerHookOutputDedup, config.OptimizerHookReadOutline,
		config.OptimizerHookOutputPreview, config.OptimizerHookCommandFilter, config.OptimizerHookDeltaReread, config.OptimizerHookSearchGroup, config.OptimizerHookMCPTrim:
		return RewriteOutput
	}
	return ""
}

// stateFor is the state an optimizer acts in for one tool call: the pinned state,
// lowered to shadow when the agent version has not been seen to honour that kind
// of rewrite for this tool (PRINCIPLES.md rule 4: doing less is always safe), and
// switched off where the optimizer does not belong or its trigger does not match
// the call, and run in shadow when the call falls in the per-call holdout or the optimizer is rolled back for the
// prompt's label. All are adapter-level facts; whether and how to optimize is still the
// engine's call. A mid-session hook that comes on here is recorded once.
func (h *handler) stateFor(key string, sst *sessionState, name, tool string) string {
	h.label = promptLabelOf(sst)
	pinned := sst.Pins[name]
	st := h.snap.State(name, pinned, h.dir, h.getenv)
	if st == stateOn && pinned == stateShadow && sst.Pins[armOffPinPrefix+name] != "" {
		st = stateShadow // the off arm of a trial stays as it started
	}
	if !inScope(name, tool) || (h.fileList && name != config.OptimizerHookSearchGroup) {
		return stateOff // a file list is hook_search_group's alone: no other optimizer was made for its shape
	}
	if t, ok := h.snap.Triggers[name]; ok && !triggerMatches(t, tool, h.outBytes, promptLabelOf(sst)) {
		return stateOff
	}
	if st != stateOn {
		return st
	}
	if h.label != "" && has(h.snap.OffLabels[name], h.label) {
		return stateShadow // rolled back for this prompt label only (measure.EvaluatePerCallGuard)
	}
	if promptNudge[name] && !h.capabilities().Supports(h.agent, hookcaps.ToolPrompt, hookcaps.PromptContext) {
		return stateShadow // the text would not be known to land after the cached prefix (rule 5)
	}
	if kind := rewriteKind(name); kind != "" && (!expressible(h.agent, tool, kind) || !h.capabilities().Supports(h.agent, h.capabilityToolFor(tool, kind), kind)) {
		return stateShadow
	}
	if pinned == stateShadow {
		h.noteSwitchedOn(key, sst, name) // on although the session started in shadow: it came on mid-session
	}
	return h.holdOut(key, name, st)
}

// inScope reports whether an optimizer belongs on a tool at all. The trimmer is made for command output, not
// search results or file text.
func inScope(name, tool string) bool {
	return name != config.OptimizerOutputTrimmer || tool == "Bash"
}

// CapabilityTool is the tool name a probe result is recorded under: every MCP tool shares one entry, "mcp",
// because whether Claude Code honours a replacement is a property of MCP results in general, not of one server.
func CapabilityTool(tool string) string {
	if strings.HasPrefix(tool, "mcp__") {
		return "mcp"
	}
	return tool
}

// capabilityToolFor is the entry a rewrite of one kind is gated on. A Grep output rewrite of a text result
// (output_mode "content") needs the probe to have seen a replaced text reach the model, not a replaced file list.
// A file list (hook_search_group on Grep's default mode) is gated on the plain "Grep" entry, whose probe replaced
// exactly that: an entry of tool_response.filenames.
func (h *handler) capabilityToolFor(tool, kind string) string {
	if tool == "Grep" && kind == RewriteOutput && !h.fileList {
		return hookcaps.ToolGrepContent
	}
	return CapabilityTool(tool)
}

// sess describes the hook's session to the engine.
func (h *handler) sess(key string, st *sessionState, tool string) optimize.Session {
	// The ratio the session pinned at its start turns this hook's byte counts into token estimates. It is
	// kept on the handler so the events recorded for this call carry it.
	h.bpt, h.bptN = pinnedRatio(st.Pins)
	s := optimize.Session{
		Key: key, Agent: h.agent, Now: h.now(), TroveRun: h.snap.TroveRun,
		Ledger:        &ledgerView{st: st, dir: h.dir, key: key},
		Context:       h.context,
		State:         func(name string) string { return h.stateFor(key, st, name, tool) },
		Tuning:        pinnedTuning(st.Pins),
		BytesPerToken: h.bpt, BytesPerTokenN: h.bptN,
		Passthrough:      h.snap.PreviewPassthrough,
		CommandFilters:   h.filters(tool),
		SearchMaxPerFile: h.snap.SearchMaxPerFile, SearchMaxTotal: h.snap.SearchMaxTotal,
		MCPTrimTools: h.snap.MCPTrimTools, MCPTrimMaxDepth: h.snap.MCPTrimMaxDepth,
	}
	if tool == "Read" && st.Pins[config.OptimizerHookDeltaReread] != "" && st.Pins[config.OptimizerHookDeltaReread] != stateOff {
		s.Keep, s.Recall = h.keepRecall()
	}
	return s
}

// tunePinPrefix marks a session pin that holds a tuned value rather than an
// optimizer state: "t:output_trimmer.keep_tail" -> "15".
const tunePinPrefix = "t:"

// pinnedTuning returns the tuning the session pinned when it started, nil if none.
func pinnedTuning(pins map[string]string) optimize.Tuning {
	var t optimize.Tuning
	for k, v := range pins {
		if !strings.HasPrefix(k, tunePinPrefix) {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			continue
		}
		if t == nil {
			t = optimize.Tuning{}
		}
		t[strings.TrimPrefix(k, tunePinPrefix)] = n
	}
	return t
}

// toolCall is the hook's tool call in the engine's neutral form.
func toolCall(in Input) optimize.ToolCall {
	if len(in.ToolInput.Raw) > 0 {
		return optimize.ToolCall{Name: in.ToolName, Input: in.ToolInput.Raw}
	}
	b, _ := json.Marshal(map[string]any{
		"file_path": in.ToolInput.FilePath, "offset": in.ToolInput.Offset, "limit": in.ToolInput.Limit,
		"pages": in.ToolInput.Pages, "command": in.ToolInput.Command,
	})
	return optimize.ToolCall{Name: in.ToolName, Input: b}
}

// ToolCallOf is the hook's tool call in the engine's neutral form. The parity
// test uses it to drive this adapter's input side.
func ToolCallOf(in Input) optimize.ToolCall { return toolCall(in) }

// ToolOutputOf reads the tool output out of a PostToolUse hook input as text
// parts. The shape of tool_response differs by tool; this takes the string
// fields that carry output (stdout, stderr, content, or a bare string) and
// ignores the rest. Best effort: an unknown shape yields no parts.
func ToolOutputOf(in Input) optimize.ToolOutput {
	var out optimize.ToolOutput
	if len(in.ToolResponse) == 0 {
		return out
	}
	var s string
	if json.Unmarshal(in.ToolResponse, &s) == nil {
		out.Parts = append(out.Parts, optimize.Part{Text: s})
		return out
	}
	var m struct {
		Stdout  string `json:"stdout"`
		Stderr  string `json:"stderr"`
		Content string `json:"content"`
		File    struct {
			Content string `json:"content"`
		} `json:"file"`
	}
	if json.Unmarshal(in.ToolResponse, &m) != nil {
		return out
	}
	for _, t := range []string{m.Stdout, m.Stderr, m.Content, m.File.Content} {
		if t != "" {
			out.Parts = append(out.Parts, optimize.Part{Text: t})
		}
	}
	return out
}

// TransformOutput runs the engine's tool-output optimizers on a PostToolUse
// hook input and returns the result and the reports. It is how the parity test
// drives this adapter. state names the optimizers to run (others stay off).
func TransformOutput(ctx context.Context, eng *optimize.Engine, in Input, state func(name string) string) (optimize.ToolOutput, []optimize.Report) {
	return eng.TransformToolOutput(ctx, toolCall(in), ToolOutputOf(in), optimize.Session{Key: "hook", Agent: "claude_code", State: state})
}

// failure reports the first optimizer that did not complete, as an error for
// the hook's log. The call itself always goes through.
func failure(reps []optimize.Report) error {
	for _, r := range reps {
		if r.Err != "" {
			return fmt.Errorf("%s did not complete (%s); the call was let through", r.Name, r.Err)
		}
	}
	return nil
}

// render counts the engine's decisions and turns the one that needs the agent's
// attention into hook output. Counting comes first: a decision that cannot be
// counted is not acted on.
func (h *handler) render(key string, cur optimize.ToolCall, reps []optimize.Report) ([]byte, error) {
	if err := failure(reps); err != nil {
		return nil, err
	}
	denied := false
	for _, r := range reps {
		denied = denied || (r.Decision != nil && r.Decision.IsDeny())
	}
	var out []byte
	var notes []string
	rewritten := false
	for _, r := range reps {
		d := r.Decision
		if d == nil {
			continue
		}
		if denied && (d.Kind == optimize.KindRewritten || d.Kind == optimize.KindWouldRewrite) {
			continue // the call is not running, so nothing was rewritten
		}
		if d.Kind == optimize.KindAdvised && !canAdvise(h.agent) {
			continue // the agent has no field that shows the note, so it is neither sent nor counted
		}
		if err := h.emit(key, r.Name, d.Kind, d.Bytes, d.Tokens); err != nil {
			return nil, err
		}
		switch d.Kind {
		case optimize.KindBlocked:
			out = denyJSON(d.Message)
		case optimize.KindAdvised:
			notes = append(notes, d.Message)
		case optimize.KindRewritten:
			rewritten = true
			if d.Message != "" {
				notes = append(notes, d.Message)
			}
		}
	}
	switch {
	case denied:
		return out, nil
	case rewritten:
		return updatedInputJSON(cur.Input, joinNotes(notes)), nil
	case len(notes) > 0:
		return contextJSON(joinNotes(notes)), nil
	}
	return nil, nil
}

// ledgerView gives the engine the session journal as a ReadLedger.
type ledgerView struct {
	st       *sessionState
	dir, key string
}

func (l *ledgerView) Get(k string) (optimize.ReadEntry, bool) {
	e := l.st.Reads[k]
	if e == nil {
		return optimize.ReadEntry{}, false
	}
	return *e, true
}

func (l *ledgerView) Put(k string, e optimize.ReadEntry) {
	l.st.do(op{T: "read", K: k, E: &e})
}

func (l *ledgerView) Delete(k string) { l.st.do(op{T: "del", K: k}) }

func (l *ledgerView) Prompts() int { return l.st.PromptN }

func (l *ledgerView) Save() error { return l.st.save(l.dir, l.key) }

// RewriteKindOf says which kind of rewrite the named optimizer does in the hooks (RewriteInput or
// RewriteOutput), or "" when it rewrites nothing the agent could ignore (it denies a read, or only
// advises). The technique registry's hook capability needs are checked against it.
func RewriteKindOf(name string) string { return rewriteKind(name) }
