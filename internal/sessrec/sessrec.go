// Package sessrec builds one record per session, and per turn within it, in the same shape for every
// agent. It is derived from data Trove already has: parsed history events (internal/logs) and, through
// Load, the history, hook, test and plan-meter tables. It adds no storage.
//
// No text reaches a record: every field is a number, a bool, a hash or a short checked code. Bash
// command text that internal/logs keeps in memory (logs.ToolCall.Command) is not copied.
//
// What an agent's history cannot show stays at its zero value (nil for pointers, -1 where noted). It
// is never filled in or estimated. Observes says, field by field, what each agent can see.
package sessrec

import (
	"sort"
	"strings"

	"github.com/usetrove/trove/internal/logs"
)

// LargeResultBytes is the size above which a tool result counts as large. Same threshold as
// internal/features (SessionFeatures.LargeResults).
const LargeResultBytes = 6000

// Turn is one provider request.
type Turn struct {
	N            int    `json:"n"`     // 1-based position in the session after sorting
	TS           int64  `json:"ts"`    // unix ms
	Agent        string `json:"agent"` // logs.Source* name
	AgentVersion string `json:"agent_version,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	TurnEffort   string `json:"turn_effort,omitempty"`
	Entrypoint   string `json:"entrypoint,omitempty"`
	Phase        string `json:"phase,omitempty"`
	Compacted    bool   `json:"compacted"`
	Sidechain    bool   `json:"sidechain"`
	AgentKey     string `json:"agent_key,omitempty"` // hashed subagent id; "" for the main conversation

	Input        int64  `json:"input"`
	CacheWrite5m int64  `json:"cache_write_5m"`
	CacheWrite1h int64  `json:"cache_write_1h"`
	CacheWriteNA int64  `json:"cache_write_na"` // writes with no TTL split
	CacheRead    int64  `json:"cache_read"`
	Output       int64  `json:"output"`
	Thinking     *int64 `json:"thinking"` // part of Output; nil = unknown, not 0

	// IdleGapMS is the time since the session's previous turn (any agent key); -1 for the first.
	IdleGapMS int64 `json:"idle_gap_ms"`
	// CacheAgeMS is the time since the last earlier turn with the same agent key that wrote or read
	// cache; -1 when there is none or the agent does not report cache use.
	CacheAgeMS int64 `json:"cache_age_ms"`
	// ContextTokens is this request's prompt size: input + cache read + every cache write bucket.
	ContextTokens int64 `json:"context_tokens"`

	Tools []ToolCall `json:"tools"`
}

// ToolCall is one tool use. Sizes and a hash only; it has no field that could hold text.
type ToolCall struct {
	Name        string `json:"name"`
	InputBytes  int64  `json:"input_bytes"`
	ResultBytes int64  `json:"result_bytes"` // 0 when no result was seen
	ResultHash  string `json:"result_hash,omitempty"`
	Error       bool   `json:"error"`
}

// Session is one agent session with its turns and totals derived from them.
type Session struct {
	Key     string `json:"key"` // hashed session key, as internal/logs writes it
	Agent   string `json:"agent"`
	FirstTS int64  `json:"first_ts"`
	LastTS  int64  `json:"last_ts"`
	Turns   []Turn `json:"turns"`

	Compactions int `json:"compactions"`
	// Subagents counts distinct non-empty agent keys, from history turns and, in Load, subagent_runs.
	Subagents int `json:"subagents"`
	// SpawnsHooked counts Agent calls the PreToolUse hook saw (subagent_spawns); nil when it saw none.
	SpawnsHooked *int  `json:"spawns_hooked"`
	ToolOutBytes int64 `json:"tool_output_bytes"`
	LargeResults int   `json:"large_results"` // results over LargeResultBytes
	// Tests is the test-pass signal (test_runs); nil when no run was recorded.
	Tests *Tests `json:"tests"`
	// CacheHitRate is cache read / (cache read + cache write + input); nil when the agent does not
	// report cache use or the session has no input tokens.
	CacheHitRate *float64 `json:"cache_hit_rate"`
	// Meter holds the plan-usage meter readings taken between FirstTS and LastTS (limit_samples,
	// any session: the meter is per account). Empty when there are none.
	Meter []MeterReading `json:"meter"`
}

// Tests counts allowlisted test runs and their outcome.
type Tests struct {
	Runs   int       `json:"runs"`
	Passed int       `json:"passed"` // exit code 0
	Failed int       `json:"failed"`
	List   []TestRun `json:"list"` // each run, in time order
}

// TestRun is one allowlisted test run the hook recorded.
type TestRun struct {
	TS     int64  `json:"ts"`     // unix ms, when the hook saw the result
	Cmd    string `json:"cmd"`    // hash of the allowlisted argument list (test_runs.cmd_hash)
	Passed bool   `json:"passed"` // exit code 0
}

// MeterReading is one plan-usage meter reading. A nil field was not sent.
type MeterReading struct {
	TS               int64    `json:"ts"`
	SameSession      bool     `json:"same_session"` // the status line of this session sent it
	FiveHourPct      *float64 `json:"five_hour_pct"`
	FiveHourResetsAt *int64   `json:"five_hour_resets_at"`
	SevenDayPct      *float64 `json:"seven_day_pct"`
	SevenDayResetsAt *int64   `json:"seven_day_resets_at"`
}

// Observes says what an agent's data shows, one flag per record field. A false field is left at its
// zero value (nil, "", 0, false) in every record, even when an event carries a value.
type Observes struct {
	AgentVersion, Model, Effort, TurnEffort, Entrypoint bool
	Phase, Compacted, Sidechain, AgentKey               bool
	Input, CacheWriteSplit, CacheWriteNA, CacheRead     bool
	Output, Thinking                                    bool
	ToolName, ToolInputBytes, ToolResultBytes           bool
	ToolResultHash, ToolError                           bool
	// Session-level, read by Load only.
	SubagentRuns, SubagentSpawns, TestRuns, PlanMeter bool
}

// ClaudeCode is what Claude Code's data shows. Sources: internal/logs/cchistory (transcript fields,
// documented or observed per docs/logs.md) and Trove's own hooks and status line.
var ClaudeCode = Observes{
	AgentVersion:    true, // line "version"; not documented for transcripts, present on every line
	Model:           true, // message.model
	Effort:          true, // line "effort"; observed, not documented
	TurnEffort:      true, // line "perTurnEffort"; observed, not documented
	Entrypoint:      true, // line "entrypoint"; observed, not documented
	Phase:           true, // the last user line before the request (tool_result, prompt, isCompactSummary)
	Compacted:       true, // system line with subtype compact_boundary; observed
	Sidechain:       true, // line "isSidechain"
	AgentKey:        true, // hash of line "agentId"; observed, subagent files only
	Input:           true, // message.usage.input_tokens
	CacheWriteSplit: true, // message.usage.cache_creation.ephemeral_5m/1h_input_tokens; documented
	CacheWriteNA:    true, // cache_creation_input_tokens minus the split, when the split is missing
	CacheRead:       true, // message.usage.cache_read_input_tokens
	Output:          true, // message.usage.output_tokens
	Thinking:        true, // message.usage.output_tokens_details.thinking_tokens; documented, nullable
	ToolName:        true, // tool_use block name
	ToolInputBytes:  true, // byte length of the tool_use block's input as logged
	ToolResultBytes: true, // tool_result content on a later user line, matched by tool_use_id
	ToolResultHash:  true, // hash of that content, taken in memory by the parser
	ToolError:       true, // tool_result is_error
	SubagentRuns:    true, // SubagentStart / SubagentStop hooks (subagent_runs)
	SubagentSpawns:  true, // PreToolUse hook on Agent calls (subagent_spawns)
	TestRuns:        true, // post_tool_test_result hook (test_runs)
	PlanMeter:       true, // status line rate_limits (limit_samples)
}

// Codex is what Codex CLI's data shows (internal/logs/cxhistory; unverified on a real install, see
// docs/logs.md). Token counts come from token_count events, which give cached input but no TTL split,
// and no reasoning breakdown is mapped. Tool calls carry a name and an output, no input size or error flag.
var Codex = Observes{
	Model: true, Input: true, CacheWriteNA: true, CacheRead: true, Output: true,
	ToolName: true, ToolResultBytes: true, ToolResultHash: true,
}

// GeminiCLI is what Gemini CLI's data shows (internal/logs/gmhistory; unverified on a real install).
// Thoughts are folded into Output by the parser, so Thinking is not separable; cache writes are not
// reported. Subagent sessions are marked by the file's kind.
var GeminiCLI = Observes{
	Model: true, Sidechain: true, Input: true, CacheRead: true, Output: true,
	ToolName: true, ToolResultBytes: true, ToolResultHash: true, ToolError: true,
}

// ObservesFor returns the Observes of a source name; an unknown source observes nothing.
func ObservesFor(source string) Observes {
	switch source {
	case logs.SourceClaudeCode:
		return ClaudeCode
	case logs.SourceCodex:
		return Codex
	case logs.SourceGeminiCLI:
		return GeminiCLI
	}
	return Observes{}
}

func (o Observes) seesCache() bool { return o.CacheRead || o.CacheWriteSplit || o.CacheWriteNA }

// FromEvents groups events into sessions by source and session key. It is pure and deterministic:
// turns are sorted by TS, then Turn (then agent and request key, so ties never depend on input order),
// and sessions by first TS, then key. Session-level fields that need the database (SpawnsHooked, Tests,
// Meter) are left empty; Load fills them.
func FromEvents(events []logs.Event, obs Observes) []Session {
	type group struct {
		source, key string
		evs         []logs.Event
	}
	groups := map[[2]string]*group{}
	for _, e := range events {
		k := [2]string{e.Source, e.SessionKey}
		g := groups[k]
		if g == nil {
			g = &group{source: e.Source, key: e.SessionKey}
			groups[k] = g
		}
		g.evs = append(g.evs, e)
	}
	out := make([]Session, 0, len(groups))
	for _, g := range groups {
		evs := g.evs
		sortEvents(evs)
		out = append(out, build(g.source, g.key, evs, obs))
	}
	sortSessions(out)
	return out
}

// sortEvents puts one session's events in turn order: TS, then Turn, then agent and request key, so
// ties never depend on input order. Turn N of a record is position i+1 in this order.
func sortEvents(evs []logs.Event) {
	sort.SliceStable(evs, func(i, j int) bool {
		a, b := evs[i], evs[j]
		if a.TS != b.TS {
			return a.TS < b.TS
		}
		if a.Turn != b.Turn {
			return a.Turn < b.Turn
		}
		if a.AgentKey != b.AgentKey {
			return a.AgentKey < b.AgentKey
		}
		return a.RequestKey < b.RequestKey
	})
}

func sortSessions(ss []Session) {
	sort.Slice(ss, func(i, j int) bool {
		if ss[i].FirstTS != ss[j].FirstTS {
			return ss[i].FirstTS < ss[j].FirstTS
		}
		if ss[i].Key != ss[j].Key {
			return ss[i].Key < ss[j].Key
		}
		return ss[i].Agent < ss[j].Agent
	})
}

// build makes one session from its sorted events.
func build(source, key string, evs []logs.Event, obs Observes) Session {
	s := Session{Key: key, Agent: source, Turns: make([]Turn, 0, len(evs)), Meter: []MeterReading{}}
	lastCache := map[string]int64{} // agent key -> TS of its last turn that wrote or read cache
	agents := map[string]struct{}{}
	var input, read, write int64
	for i, e := range evs {
		t := turnOf(e, obs)
		t.N = i + 1
		t.IdleGapMS = -1
		if i > 0 {
			t.IdleGapMS = e.TS - evs[i-1].TS
		}
		t.CacheAgeMS = -1
		if obs.seesCache() {
			if last, ok := lastCache[t.AgentKey]; ok {
				t.CacheAgeMS = e.TS - last
			}
			if t.CacheRead+t.CacheWrite5m+t.CacheWrite1h+t.CacheWriteNA > 0 {
				lastCache[t.AgentKey] = e.TS
			}
		}
		if t.Compacted {
			s.Compactions++
		}
		if t.AgentKey != "" {
			agents[t.AgentKey] = struct{}{}
		}
		for _, tc := range t.Tools {
			s.ToolOutBytes += tc.ResultBytes
			if tc.ResultBytes > LargeResultBytes {
				s.LargeResults++
			}
		}
		input += t.Input
		read += t.CacheRead
		write += t.CacheWrite5m + t.CacheWrite1h + t.CacheWriteNA
		s.Turns = append(s.Turns, t)
	}
	if len(evs) > 0 {
		s.FirstTS, s.LastTS = evs[0].TS, evs[len(evs)-1].TS
	}
	s.Subagents = len(agents)
	if obs.seesCache() && obs.Input && read+write+input > 0 {
		r := float64(read) / float64(read+write+input)
		s.CacheHitRate = &r
	}
	return s
}

// turnOf copies the fields obs allows from e. Strings go through the same cleaners the history store
// uses, so nothing but a checked code can pass.
func turnOf(e logs.Event, obs Observes) Turn {
	t := Turn{TS: e.TS, Agent: e.Source}
	if obs.AgentVersion {
		t.AgentVersion = logs.CleanVersion(e.AgentVersion)
	}
	if obs.Model {
		t.Model = cleanModel(e.Model)
	}
	if obs.Effort {
		t.Effort = logs.CleanEffort(e.Effort)
	}
	if obs.TurnEffort {
		t.TurnEffort = logs.CleanEffort(e.TurnEffort)
	}
	if obs.Entrypoint {
		t.Entrypoint = logs.CleanEntrypoint(e.Entrypoint)
	}
	if obs.Phase {
		t.Phase = logs.CleanPhase(e.Phase)
	}
	if obs.Compacted {
		t.Compacted = e.Compacted
	}
	if obs.Sidechain {
		t.Sidechain = e.Sidechain
	}
	if obs.AgentKey {
		t.AgentKey = cleanHash(e.AgentKey)
	}
	if obs.Input {
		t.Input = e.Input
	}
	if obs.CacheWriteSplit {
		t.CacheWrite5m, t.CacheWrite1h = e.CacheWrite5m, e.CacheWrite1h
	}
	if obs.CacheWriteNA {
		t.CacheWriteNA = e.CacheWriteNA
	}
	if obs.CacheRead {
		t.CacheRead = e.CacheRead
	}
	if obs.Output {
		t.Output = e.Output
	}
	if obs.Thinking && e.Thinking != nil {
		v := *e.Thinking
		t.Thinking = &v
	}
	t.ContextTokens = t.Input + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h + t.CacheWriteNA
	t.Tools = make([]ToolCall, 0, len(e.Tools))
	for _, c := range e.Tools {
		var tc ToolCall
		if obs.ToolName {
			tc.Name = cleanToolName(c.Name)
		}
		if obs.ToolInputBytes {
			tc.InputBytes = c.InputBytes
		}
		if obs.ToolResultBytes {
			tc.ResultBytes = c.ResultBytes
		}
		if obs.ToolResultHash {
			tc.ResultHash = cleanHash(c.ResultHash)
		}
		if obs.ToolError {
			tc.Error = c.Error
		}
		t.Tools = append(t.Tools, tc)
	}
	return t
}

// cleanHash keeps a lowercase hex hash and drops anything else.
func cleanHash(s string) string {
	if len(s) == 0 || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return s
}

// cleanModel keeps a model id (letters, digits and . _ : / @ + [ ] -, at most 96 bytes), else "".
func cleanModel(s string) string {
	if len(s) == 0 || len(s) > 96 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:/@+[]-", r)) {
			return ""
		}
	}
	return s
}

// cleanToolName keeps a tool name (letters, digits, _ - . :, at most 128 bytes; MCP tools are
// mcp__server__tool), else "".
func cleanToolName(s string) string {
	if len(s) == 0 || len(s) > 128 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.:", r)) {
			return ""
		}
	}
	return s
}
