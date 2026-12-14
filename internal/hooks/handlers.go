package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/external"
	"github.com/usetrove/trove/internal/features"
	"github.com/usetrove/trove/internal/mcp/install"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/optimize"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/store"
	"github.com/usetrove/trove/internal/tasks"
	"github.com/usetrove/trove/internal/technique"
	"github.com/usetrove/trove/internal/tuning"
)

// session loads the session's state and counts the prompt.
func (h *handler) session(key string, in Input) *sessionState {
	st := loadSession(h.dir, key)
	st.seePrompt(in.Prompt())
	h.label = promptLabelOf(st)
	return st
}

// preRead is pre_tool_repeat_read. The decision is the engine's; this renders it
// and counts it.
func (h *handler) preRead(in Input, key string) ([]byte, error) {
	if in.ToolName != "Read" {
		return nil, nil
	}
	return h.preTool(in, key)
}

// preTool runs the engine's tool-input optimizers on a call and renders the
// result: a deny, a note, or a rewritten input.
func (h *handler) preTool(in Input, key string) ([]byte, error) {
	st := h.session(key, in)
	cur, reps := h.engine().TransformToolInput(context.Background(), toolCall(in), h.sess(key, st, in.ToolName))
	return h.render(key, cur, reps)
}

// postRead is post_tool_read_record. PostToolUse only fires for a Read that
// succeeded, so a denied or failed read is never taken for one that happened.
// When hook_read_outline is on and shortened the file, it replaces what the
// model sees with updatedToolOutput, changing only tool_response.file.content.
// Every other optimizer's result on a Read is recorded, never sent.
func (h *handler) postRead(in Input, key string) ([]byte, error) {
	if in.ToolName != "Read" {
		return nil, nil
	}
	h.featRead(in, key)
	h.ckCall(in, key, ckRead)
	st := h.session(key, in)
	ol := st.Pins[config.OptimizerHookReadOutline]
	dl := st.Pins[config.OptimizerHookDeltaReread]
	h.recover = h.snap.TroveRun && ((ol != "" && ol != stateOff) || (dl != "" && dl != stateOff))
	readOut := ToolOutputOf(in)
	h.outBytes = 0
	for _, p := range readOut.Parts {
		h.outBytes += int64(len(p.Text))
	}
	sess := h.sess(key, st, in.ToolName)
	res, reps := h.engine().TransformToolOutput(context.Background(), toolCall(in), readOut, sess)
	if err := failure(reps); err != nil {
		return nil, err
	}
	applied := false
	for _, r := range reps {
		if r.Name != config.OptimizerHookReadOutline && r.Name != config.OptimizerHookDeltaReread {
			continue
		}
		if r.Decision != nil {
			if err := h.emit(key, r.Name, r.Decision.Kind, r.Decision.Bytes, r.Decision.Tokens); err != nil {
				return nil, err
			}
			continue
		}
		if !r.Changed {
			continue
		}
		kind := optimize.KindWouldRewrite
		if r.State == stateOn {
			kind, applied = optimize.KindRewritten, true
		}
		if err := h.emit(key, r.Name, kind, int64(r.BytesRemoved), r.TokensRemoved); err != nil {
			return nil, err
		}
	}
	if !applied || len(res.Parts) != 1 {
		return nil, nil
	}
	updated, ok := withReadContent(in.ToolResponse, res.Parts[0].Text)
	if !ok {
		return nil, nil
	}
	if ids := optimize.DeltaIDs(res.Parts[0].Text); len(ids) == 1 {
		// A diff was sent: a later fetch of the whole current file is charged to hook_delta_reread.
		sess.Ledger.Put(optimize.DeltaKey(ids[0]), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
	} else if ids := optimize.OutlineIDs(res.Parts[0].Text); len(ids) == 1 {
		// Remember the outline only once it is sent, so a later full read or fetch is
		// counted against an outline the agent actually saw.
		optimize.MarkOutlined(sess.Ledger, in.ToolInput.FilePath, ids[0], sess.Ledger.Prompts(), h.now().Unix())
	} else {
		return nil, nil
	}
	if err := sess.Ledger.Save(); err != nil {
		return nil, err
	}
	return updatedOutputJSON(updated), nil
}

// reset is session_reset, registered for SessionStart and PreCompact. A session's
// optimizer states are pinned when it starts, so changes to config.toml apply
// from the next session on. After a compaction or a resume the earlier reads are
// no longer in the agent's context, so the ledger is cleared: a block then would
// leave the agent without the file.
//
// In the "on" arm of a rule-set trial it returns the rule set's text as SessionStart additionalContext, at
// startup and again after a resume, /clear or compaction, so the rules stay in the session's context.
func (h *handler) reset(in Input, key string) ([]byte, error) {
	if in.Event == "PreCompact" || in.Event == "PostCompact" {
		h.feat(key, "X")
	}
	st := loadSession(h.dir, key)
	if len(st.Pins) == 0 {
		for _, n := range OptimizerNames {
			st.do(op{T: "pin", N: n, V: h.snap.Pin(n)})
		}
		if v := h.snap.pinRatio(in.Model); v != "" {
			st.do(op{T: "pin", N: ratioPin, V: v})
		}
		if h.agent == AgentClaude && len(h.snap.SubagentRules) > 0 {
			// The login is pinned only when a T3 hook may act, for reporting (plan limit or API cost); it never changes mid-session.
			st.do(op{T: "pin", N: loginPin, V: sessionLogin(h.getenv, h.snap.HistoryPlan)})
		}
		// An optimizer on trial is on for about half of sessions. The arm is a hash of the session key, so
		// it needs no database at the start of a session, and it is recorded in the spool so the comparison
		// counts the session even if it never ends.
		for _, n := range h.snap.Trial {
			arm := measure.Arm(key, n)
			if arm == config.StateOn {
				st.do(op{T: "pin", N: n, V: h.snap.lowered(n, stateOn)})
				_ = h.emit(key, n, KindArmOn, 0, 0)
			} else {
				st.do(op{T: "pin", N: armOffPinPrefix + n, V: stateOff}) // keeps it out of a mid-session switch
				_ = h.emit(key, n, KindArmOff, 0, 0)
			}
		}
		// A rule-set trial the user started is split the same way, for Claude Code only: the other agents'
		// SessionStart replies are not translated to carry context.
		if h.ruleTrialAgent() {
			for _, n := range h.snap.RuleTrial {
				arm := stateOff
				if measure.Arm(key, n) == config.StateOn {
					arm = stateOn
				}
				st.do(op{T: "pin", N: n, V: arm})
				if n == config.OptimizerHookRoutineSteer {
					// The steer's pin is also its state, so its arm is kept apart: "off" there still counts routine
					// prompts, for the comparison.
					st.do(op{T: "pin", N: pinSteerArm, V: arm})
				}
				if arm == stateOn {
					_ = h.emit(key, n, KindArmOn, 0, 0)
				} else {
					_ = h.emit(key, n, KindArmOff, 0, 0)
				}
			}
		}
		// An installed scout or cascade is split the same way, so it is judged by a session-level A/B, and so is
		// every third-party hook tool Trove hands calls to.
		for _, n := range append(append([]string{}, h.snap.TaskTrial...), h.snap.HandoffTrial...) {
			if measure.Arm(key, n) == config.StateOn {
				st.do(op{T: "pin", N: n, V: stateOn})
				_ = h.emit(key, n, KindArmOn, 0, 0)
			} else {
				st.do(op{T: "pin", N: n, V: stateOff})
				_ = h.emit(key, n, KindArmOff, 0, 0)
			}
		}
		if v := st.Pins[config.OptimizerHookSessionCheckpoint]; v != "" && v != stateOff && h.agent == AgentClaude {
			startCkJournal(h.dir, key) // the per-call hooks record for the session checkpoint only while it exists
		}
		// Tuned values are pinned with the states, so they cannot change mid-session
		// (rule 5). The repo is the hash of the working directory; none is pinned
		// when the directory is unknown or the repo has no applied tuning.
		if in.Cwd != "" && h.snap.RepoSalt != "" {
			for k, v := range h.snap.Tuning[features.RepoKey(in.Cwd, h.snap.RepoSalt)] {
				st.do(op{T: "pin", N: tunePinPrefix + k, V: strconv.Itoa(v)})
			}
		}
	}
	h.armColdResume(in, st)
	if in.Event == "SessionStart" {
		pinSteerModelFor(st, in.Model) // after the new-session check above, which looks for no pins at all
	}
	if in.Event == "PreCompact" || in.Event == "PostCompact" || (in.Event == "SessionStart" && in.Source != "" && in.Source != "startup") {
		st.do(op{T: "clear"})
	}
	if in.Event == "SessionStart" && (in.Source == "compact" || in.Source == "clear") && st.Pins[pinCkFill] != "" && st.Pins[pinCkFill] != "0" {
		st.do(op{T: "pin", N: pinCkFill, V: "0"}) // the context is small again; milestones count from here
	}
	if err := st.save(h.dir, key); err != nil {
		return nil, err
	}
	if in.Event == "PreCompact" {
		// Last, so the reset itself is saved first. Best effort: a note that is not saved costs only the restore.
		if err := h.checkpoint(in, key, "precompact"); err != nil {
			logf(h.dir, EventReset, "session checkpoint: %v", err)
		}
	}
	if in.Event != "SessionStart" || !h.ruleTrialAgent() {
		return nil, nil
	}
	var texts []string
	if t := ruleTrialText(st.Pins); t != "" {
		texts = append(texts, t)
	}
	if t := h.ckRestore(in, key, st); t != "" {
		texts = append(texts, t)
	}
	if len(texts) == 0 {
		return nil, nil
	}
	return sessionContextJSON(strings.Join(texts, "\n\n")), nil
}

func (h *handler) ruleTrialAgent() bool { return h.agent == "" || h.agent == AgentClaude }

// ruleTrialText is the rules of every rule-set trial this session is in the "on" arm of, added at SessionStart, or
// "". The pin decides, so a session keeps its arm when the trial ends mid-way (rule 5). A tool Trove does not ship,
// or any error, adds nothing (rule 4).
func ruleTrialText(pins map[string]string) string {
	var names []string
	for n, v := range pins {
		if config.IsRuleTrial(n) && v == stateOn {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var texts []string
	for _, n := range names {
		if m, ok := external.BuiltinRules(strings.TrimPrefix(n, external.Prefix)); ok {
			texts = append(texts, m)
		}
	}
	return strings.Join(texts, "\n\n")
}

// subagent is pre_tool_subagent. In the "off" arm of a scout trial it declines a call to the scout subagent, so
// the session is a true control. Everything else, an unpinned session, a rolled-back scout and any error go
// through (rule 4). Cascade is started by the user from a slash command, so its off arm is only recorded.
func (h *handler) subagent(in Input, key string) ([]byte, error) {
	if in.ToolName != "Agent" && in.ToolName != "Task" {
		return nil, nil
	}
	h.recordSpawn(in, key)
	if out := h.subagentModelControl(in, key); out != nil {
		return out, nil
	}
	feat, ok := trialFeatureOf(in.ToolInput.SubagentType)
	if !ok {
		return h.perSpawnModel(in, key)
	}
	if loadSession(h.dir, key).Pins[feat] != stateOff {
		return h.perSpawnModel(in, key)
	}
	for _, n := range h.snap.RolledBack {
		if n == feat {
			return h.perSpawnModel(in, key)
		}
	}
	if feat == tasks.FeatureExplore {
		// The control for the Explore override is the built-in Explore, which a project file cannot be switched
		// off for. The off arm gets the main conversation's model back for the call; the low effort, read-only
		// tools and prompt of Trove's file stay, so this arm measures the model change only (docs/tasks.md).
		if in.Cwd == "" || !troveExploreIn(in.Cwd) {
			return nil, nil
		}
		return restoreMainModel(in), nil
	}
	return denyJSON("Trove is comparing sessions with and without this helper, and this session is one of the ones without it. Please do this work directly instead."), nil
}

// trialFeatureOf maps a subagent type to the tasks feature whose trial controls it.
func trialFeatureOf(subagentType string) (string, bool) {
	switch subagentType {
	case tasks.ScoutName:
		return tasks.FeatureScout, true
	case tasks.TestRunnerName, tasks.LintFixerName:
		return tasks.FeatureRoutine, true
	case tasks.ExploreAgent:
		return tasks.FeatureExplore, true
	}
	return "", false
}

// largeOutput is pre_tool_large_output: for a known-noisy shell command the
// engine adds a hint to use trove_run. It never denies anything.
func (h *handler) largeOutput(in Input, key string) ([]byte, error) {
	if in.ToolName != "Bash" {
		return nil, nil
	}
	return h.preTool(in, key)
}

// codeWrite is pre_tool_code_write: the engine's hook_write_to_edit and hook_edit_batch decide; this renders a
// deny or a note and counts it.
func (h *handler) codeWrite(in Input, key string) ([]byte, error) {
	switch in.ToolName {
	case "Write", "Edit", "MultiEdit":
		return h.preTool(in, key)
	}
	return nil, nil
}

// postOutput is post_tool_output. For Bash, PowerShell, Grep, Glob and MCP tools
// it runs the engine's tool-output optimizers and, if one in "on" state shortened
// the text, replaces what the model sees with updatedToolOutput in the tool's own
// response shape. It counts what each optimizer did (estimated, from sizes).
// Anything it does not understand, or any failure, lets the original output through.
func (h *handler) postOutput(in Input, key string) ([]byte, error) {
	if !postOutputTool(in.ToolName) {
		return nil, nil
	}
	if in.ToolName != "Bash" {
		h.ckCall(in, key, ckOther) // Bash is counted once, by post_tool_test_result, which also sees failures
	}
	keys, texts, ok := responseTexts(in.ToolResponse)
	h.fileList = false
	if !ok && (in.ToolName == "Grep" || in.ToolName == "Glob") {
		// A file list (Glob, and Grep's default files_with_matches mode) has no text field. Its paths are joined
		// into lines for hook_search_group alone (stateFor switches every other optimizer off for it).
		if list, isList := fileListText(in.ToolResponse); isList {
			keys, texts, ok, h.fileList = []string{fileListKey}, []string{list}, true, true
		}
	}
	if !ok || interrupted(in.ToolResponse) {
		return nil, nil
	}
	// Session features keep counting Bash, Grep and Glob only, as docs/features.md defines them: the MCP and
	// PowerShell calls this hook now also sees for hook_output_preview would change what the features mean. A file
	// list was never counted (it has no text), and still is not.
	if !h.fileList && (in.ToolName == "Bash" || in.ToolName == "Grep" || in.ToolName == "Glob") {
		h.featResults(in, key, texts)
	}
	h.outBytes = 0
	for _, t := range texts {
		h.outBytes += int64(len(t))
	}
	st := h.session(key, in)
	// The trimmer needs the recovery store, and the store is only useful when the
	// agent can fetch the text back, so ask for it only then.
	pinned := st.Pins[config.OptimizerOutputTrimmer]
	dedup := st.Pins[config.OptimizerHookOutputDedup]
	preview := st.Pins[config.OptimizerHookOutputPreview]
	filter := st.Pins[config.OptimizerHookCommandFilter]
	search := st.Pins[config.OptimizerHookSearchGroup]
	mcpTrim := st.Pins[config.OptimizerHookMCPTrim]
	h.recover = h.snap.TroveRun && ((in.ToolName == "Bash" && ((pinned != "" && pinned != stateOff) || (filter != "" && filter != stateOff))) || (dedup != "" && dedup != stateOff) ||
		(preview != "" && preview != stateOff && optimize.PreviewTool(in.ToolName)) ||
		(search != "" && search != stateOff && (in.ToolName == "Grep" || in.ToolName == "Glob")) ||
		(mcpTrim != "" && mcpTrim != stateOff && strings.HasPrefix(in.ToolName, "mcp__")))
	res, reps := h.engine().TransformToolOutput(context.Background(), toolCall(in), outputForEngine(texts), h.sess(key, st, in.ToolName))
	if err := failure(reps); err != nil {
		return nil, err
	}
	applied := false
	for _, r := range reps {
		if !r.Changed {
			continue
		}
		kind := optimize.KindWouldRewrite
		if r.State == stateOn {
			kind, applied = optimize.KindRewritten, true
		}
		if err := h.emit(key, r.Name, kind, int64(r.BytesRemoved), r.TokensRemoved); err != nil {
			return nil, err
		}
	}
	if !applied || len(res.Parts) != len(texts) {
		return nil, nil
	}
	out := make([]string, len(res.Parts))
	for i, p := range res.Parts {
		out[i] = p.Text
	}
	var updated json.RawMessage
	if h.fileList {
		updated, ok = withFileList(in.ToolResponse, out[0])
	} else {
		updated, ok = withResponseTexts(in.ToolResponse, keys, out)
	}
	if !ok {
		return nil, nil
	}
	// Remember which outputs were trimmed or collapsed, so a later fetch-back is
	// attributed to the optimizer that shortened them and not to trove_run, whose
	// output is fetched the same way.
	sess := h.sess(key, st, in.ToolName)
	for _, t := range out {
		for _, id := range optimize.TrimmedIDs(t) {
			sess.Ledger.Put(optimize.TrimmedKey(id), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
		}
		for _, id := range optimize.DedupIDs(t) {
			sess.Ledger.Put(optimize.DedupKey(id), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
		}
		for _, id := range optimize.PreviewIDs(t) {
			sess.Ledger.Put(optimize.PreviewKey(id), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
		}
		for _, id := range optimize.FilterIDs(t) {
			sess.Ledger.Put(optimize.FilterKey(id), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
		}
		for _, id := range optimize.SearchIDs(t) {
			sess.Ledger.Put(optimize.SearchKey(id), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
		}
		for _, id := range optimize.MCPTrimIDs(t) {
			sess.Ledger.Put(optimize.MCPTrimKey(id), optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix()})
		}
	}
	if err := sess.Ledger.Save(); err != nil {
		return nil, err
	}
	return updatedOutputJSON(updated), nil
}

// postOutputTool reports whether post_tool_output handles a tool's output: Bash, PowerShell, Grep, Glob and MCP
// tools other than Trove's own fetch and run.
func postOutputTool(name string) bool {
	switch {
	case name == "Bash", name == "PowerShell", name == "Grep", name == "Glob":
		return true
	case strings.HasPrefix(name, "mcp__") && name != fetchTool && name != runTool:
		return true
	}
	return false
}

// fetchTool is trove_fetch_full as the agent names it (server "trove").
const fetchTool = "mcp__trove__trove_fetch_full"

// postFetch is post_tool_fetch. When the agent fetches back an output a hook
// trimmed, it counts one fetched_back for the trimmer. The guardrail uses the
// share of trimmed outputs that come back: if the agent keeps needing them, the
// trimming is too aggressive and the trimmer goes back to shadow.
//
// The event also carries the size of what the fetch put into the context
// (estimated tokens, from the reply's size), so reports show the saving net of
// expansions: what the shortening kept out minus what fetching it back put in.
func (h *handler) postFetch(in Input, key string) error {
	if in.ToolName != fetchTool {
		return nil
	}
	var a struct {
		ID string `json:"output_id"`
	}
	if json.Unmarshal(in.ToolInput.Raw, &a) != nil || a.ID == "" {
		return nil
	}
	st := h.session(key, in)
	sess := h.sess(key, st, in.ToolName)
	// The same output can be both trimmed once and collapsed later; each optimizer
	// that shortened it is charged one fetch-back.
	owners := []struct{ key, optimizer string }{
		{optimize.TrimmedKey(a.ID), config.OptimizerOutputTrimmer},
		{optimize.DedupKey(a.ID), config.OptimizerHookOutputDedup},
		{optimize.PreviewKey(a.ID), config.OptimizerHookOutputPreview},
		{optimize.FilterKey(a.ID), config.OptimizerHookCommandFilter},
		{optimize.DeltaKey(a.ID), config.OptimizerHookDeltaReread},
		{optimize.SearchKey(a.ID), config.OptimizerHookSearchGroup},
		{optimize.MCPTrimKey(a.ID), config.OptimizerHookMCPTrim},
	}
	var charged []string
	for _, o := range owners {
		ent, ok := sess.Ledger.Get(o.key)
		if !ok || ent.BlockedSum != "" {
			continue // not this optimizer's, or already counted
		}
		ent.BlockedSum = "counted"
		sess.Ledger.Put(o.key, ent)
		charged = append(charged, o.optimizer)
	}
	// Fetching an outlined file whole is an extra read for hook_read_outline,
	// counted once with any full re-read of the same file.
	outlineFetched := optimize.CountOutlineFetch(sess.Ledger, a.ID)
	if len(charged) == 0 && !outlineFetched {
		return nil
	}
	if err := sess.Ledger.Save(); err != nil {
		return err
	}
	// Each charged optimizer is charged the whole fetch: each one, on its own, would have needed it.
	fetched := int64(fetchedBytes(in.ToolResponse))
	tokens := optimize.EstTokensAt(fetched, h.bpt)
	for _, name := range charged {
		if err := h.emit(key, name, KindFetchedBack, fetched, tokens); err != nil {
			return err
		}
	}
	if outlineFetched {
		// The fetch put the whole file back: the extra read is the size of what came back.
		return h.emit(key, config.OptimizerHookReadOutline, KindExtraRead, fetched, tokens)
	}
	return nil
}

// fetchedBytes is the size of the text a trove_fetch_full reply put into the context, from the hook's own copy
// of the reply. For a shape the adapter does not know it is the size of the whole reply, JSON and all, so an
// unknown shape can only make the net saving look smaller, never larger (PRINCIPLES.md rule 9). It does not
// include the extra turn the fetch took; the A/B comparison, not this figure, decides whether shortening paid.
func fetchedBytes(resp json.RawMessage) int {
	_, texts, ok := responseTexts(resp)
	if !ok {
		return len(resp)
	}
	n := 0
	for _, t := range texts {
		n += len(t)
	}
	return n
}

// runTool is trove_run as the agent names it (server "trove").
const runTool = "mcp__trove__trove_run"

// adoptedKey is the session ledger key that remembers trove_run was already counted for this session.
const adoptedKey = "a:trove_run"

// postRun is post_tool_run. The first time in a session the agent uses trove_run it counts one adopted event
// for hook_large_output. The guardrail compares the sessions where the hook gave its hint with the ones where
// the agent then used trove_run: a hint nobody follows costs its text and saves nothing.
func (h *handler) postRun(in Input, key string) error {
	if in.ToolName != runTool {
		return nil
	}
	st := h.session(key, in)
	sess := h.sess(key, st, in.ToolName)
	if _, seen := sess.Ledger.Get(adoptedKey); seen {
		return nil
	}
	sess.Ledger.Put(adoptedKey, optimize.ReadEntry{Prompt: sess.Ledger.Prompts(), At: h.now().Unix(), BlockedSum: "counted"})
	if err := sess.Ledger.Save(); err != nil {
		return err
	}
	return h.emit(key, config.OptimizerHookLargeOutput, KindAdopted, 0, 0)
}

// sessionEnd is session_end_receipt: it moves the hook counters into the
// database, runs the hook guardrail, writes this session's receipt, refreshes
// the snapshot the other hooks read, and forgets the session's ledger.
func (h *handler) sessionEnd(in Input, key string) error {
	labels := loadSession(h.dir, key).Labels // read before the deferred removal below
	defer func() { _ = os.Remove(sessionPath(h.dir, key)) }()
	defer func() { _ = os.Remove(featPath(h.dir, key)) }()
	defer func() { _ = os.Remove(ckJournalPath(h.dir, key)) }()
	// First, while the transcript is complete and before the database work uses the time budget. Best effort.
	if err := h.checkpoint(in, key, "session_end"); err != nil {
		logf(h.dir, EventSessionEnd, "session checkpoint: %v", err)
	}
	sweepBoundaries(h.dir, h.now())
	h.coldSessionEnd(in, key) // before Maintain, so its count is ingested now
	h.sweepOldSessions()
	ctx, cancel := context.WithTimeout(context.Background(), endDeadline-250*time.Millisecond)
	defer cancel()
	cfg, err := config.Load(h.dir, h.getenv)
	if err != nil {
		cfg = config.Default() // a bad config.toml must not stop the receipt
	}
	db, err := store.Open(h.dir)
	if err != nil {
		return fmt.Errorf("cannot open the database: %v. Run `trove doctor` for details", err)
	}
	defer func() { _ = db.Close() }()
	if err := Maintain(ctx, db, h.dir, cfg, h.getenv, h.now()); err != nil {
		return err
	}
	recs, err := measure.EndSession(ctx, db, cfg.Measure, key, h.now())
	if err != nil {
		return fmt.Errorf("cannot write the receipt: %v", err)
	}
	if cfg.Notifications.Desktop && h.notify != nil && len(recs) > 0 {
		h.notify(recs[len(recs)-1])
	}
	// Autopilot's settings policy: judged here, at a session end, and only written while no other session is
	// open (rule 5). Best effort, after the receipt, and before the notices so a change is announced at once.
	settingsStep(ctx, db, h.dir, cfg, in, labels, h.getenv, h.now())
	// The regression watch for the status line, at most every half hour. Best effort and advice only.
	regressStep(ctx, db, h.dir, cfg, h.getenv, h.now())
	// Autopilot turn-on and rollback notices, once each. Best effort.
	_ = autopilot.Announce(h.dir, cfg.Notifications.Desktop, h.notifyText)
	// Last, and best effort: the receipt is already written.
	if err := h.flushFeatures(ctx, db, in, key); err != nil {
		return fmt.Errorf("cannot write the session features: %v", err)
	}
	return nil
}

// UseValuer is what the hook guardrail's net-value rule prices uses with: API prices for gateway traffic, the
// user's limit fit for a subscriber, and the MCP tool definitions as a per-session cost when the server is
// registered (the registry's figure, which a test keeps equal to `trove mcp schema-size`; measuring it here would
// cost the session end its time budget). Nil, and the rule does not run, when the prices cannot be read.
func UseValuer(ctx context.Context, db *store.DB, dir string, now time.Time) *measure.UseValuer {
	tbl, err := pricing.Default()
	if err != nil {
		return nil
	}
	v := &measure.UseValuer{Prices: tbl, Fit: limitfit.ReadCache(dir)}
	if tr, err := measure.TrafficSeen(ctx, db, measure.Window{From: now.Add(-30 * 24 * time.Hour), To: now}); err == nil {
		v.Gateway = tr.Gateway
	}
	if install.Registered(dir) {
		if o, ok := technique.OverheadOf(config.OptimizerOutputTrimmer); ok {
			v.MCPOverheadTokens = o.PerSession
		}
	}
	return v
}

// Maintain brings the hook bookkeeping up to date: it ingests the spool, applies
// the hook guardrail and rewrites the snapshot the hooks read. It is safe to run
// at any time and as often as wanted.
func Maintain(ctx context.Context, db *store.DB, dir string, cfg config.Config, getenv func(string) string, now time.Time) error {
	if _, err := IngestSpool(ctx, db, dir); err != nil {
		return fmt.Errorf("cannot ingest hook counts: %v", err)
	}
	// The status line's plan-usage samples. Best effort: a spool left behind is picked up next time.
	_, _ = db.IngestLimitSpool(ctx, dir)
	// Refit the plan-usage meters when a newer reading arrived, for the status line and Autopilot.
	// Best effort and cached: a stale or missing fit only means no percentages are shown.
	_ = limitfit.Refresh(ctx, db, dir, now)
	// Retention must not depend on the gateway running: subscription users never start it. Once a day
	// across all processes, best effort (an old row surviving a day is never worth failing a hook for).
	_, _ = db.PurgeIfDue(ctx, cfg.RetentionDays, now)
	// History first: the trial comparison and the net-value rule below are both built from it.
	scanTrialHistory(ctx, db, dir, cfg, getenv, now)
	opts := measure.HookGuardOptions{AdoptionObservable: AdoptionObservable(dir), Valuer: UseValuer(ctx, db, dir, now)}
	if _, err := measure.EvaluateHooksWith(ctx, db, cfg.Measure, now, opts); err != nil {
		return fmt.Errorf("cannot check the hook guardrail: %v", err)
	}
	// The per-call comparison, per prompt label: a hook that hurts under one label is switched off for that label,
	// and everywhere once it trips under measure.LabelSpread labels.
	if _, err := measure.EvaluatePerCallGuard(ctx, db, measure.PerCallGuardOptions{Measure: cfg.Measure, Experiment: cfg.Experiment,
		Valuer: opts.Valuer}, now); err != nil {
		return fmt.Errorf("cannot check the per-call guardrail: %v", err)
	}
	if _, err := external.GuardAll(ctx, db, dir, cfg.Measure, now); err != nil {
		return fmt.Errorf("cannot check third-party tools: %v", err)
	}
	rolled, err := measure.Overrides(ctx, db)
	if err != nil {
		return fmt.Errorf("cannot read guardrail rollbacks: %v", err)
	}
	// Autopilot: promote or roll back at this session boundary. Best effort, and a failure
	// leaves the saved states as they were, so it never turns anything on by accident.
	if res, aerr := autopilot.Advance(ctx, db, dir, cfg, autopilot.CurrentPolicy(dir), now); aerr == nil {
		cfg = cfg.WithAutopilot(res.File)
	}
	// Revert tuning that did not help before the snapshot is written, so the next
	// session already starts with the defaults. Best effort: tuning must never stop
	// the rest of the bookkeeping.
	_, _ = tuning.Review(ctx, db, cfg.Measure, now)
	snap := BuildSnapshot(cfg, rolled, install.Registered(dir), now)
	if off, err := measure.LabelRollbacks(ctx, db); err == nil && len(off) > 0 {
		snap.OffLabels = off
	}
	// Learn bytes per token from the agent's own history. Best effort: without it estimates keep the default.
	if ratios, err := measure.LearnBytesPerToken(ctx, db, now); err == nil && len(ratios) > 0 {
		snap.BytesPerToken = ratios
	}
	if cfg.Experiment.Enabled {
		if feats, _, err := installedTasks(ctx, db); err == nil {
			snap.TaskTrial = feats
		}
		snap.HandoffTrial = HandoffTools(external.ActiveStates(ctx, db.ExternalTools()))
		// A damaged autopilot.json starts no trial (rule 4).
		if f, err := config.LoadAutopilot(dir); err == nil {
			snap.RuleTrial = f.RuleTrials()
		}
	}
	if applied, err := tuning.Applied(ctx, db); err == nil && len(applied) > 0 {
		if salt, err := db.Features().Salt(ctx); err == nil {
			snap.RepoSalt, snap.Tuning = salt, applied
		}
	}
	return WriteSnapshot(dir, snap)
}

// sweepOldSessions removes session files nobody has touched for a week (a
// session that never reached SessionEnd) and stray temp files.
func (h *handler) sweepOldSessions() {
	entries, err := os.ReadDir(sessionDir(h.dir))
	if err != nil {
		return
	}
	cutoff := h.now().Add(-7 * 24 * time.Hour)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(sessionDir(h.dir), e.Name()))
		} else if strings.HasPrefix(e.Name(), ".tmp-") && err == nil && h.now().Sub(fi.ModTime()) > time.Minute {
			_ = os.Remove(filepath.Join(sessionDir(h.dir), e.Name()))
		}
	}
}
