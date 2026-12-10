// Package technique is the single list of every token-saving technique Trove has,
// could build, or could wrap, and the one place that decides whether a set of
// them can run together.
//
// Each entry records the facts that decide how a technique combines with the
// others: where it acts, how Trove gets it, whether it can change the cached
// prompt, which logins it works for, what it costs to carry (PRINCIPLES.md rule 15),
// and which scarce thing it claims, such as the agent's API endpoint. The list is
// the code form of docs/techniques.md, and a test keeps the two in step.
//
// Nothing here changes a setting or a request. Callers ask Check or CanAdd, and
// the answer is plain English they can show. Autopilot asks before it promotes
// an optimizer; `trove external` asks before it enables a wrapped tool.
package technique

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Layer is where a technique acts, in the order the layers act.
type Layer string

// The layers, earliest first.
const (
	LayerConfig       Layer = "config"        // settings and variables the agent reads at start
	LayerInstructions Layer = "instructions"  // rules text, skills, subagent definitions
	LayerToolBoundary Layer = "tool_boundary" // hooks and MCP tools, around a tool call
	LayerRequest      Layer = "request"       // the API request body, through the gateway
	LayerProvider     Layer = "provider"      // caching and billing, which Trove only observes
)

// Route is where the technique comes from.
type Route string

// The routes.
const (
	RouteNative Route = "native" // implemented in Go inside Trove
	RouteConfig Route = "config" // a documented setting of the agent, written with a diff and an undo
	RouteWrap   Route = "wrap"   // another project's tool, run through `trove external`
	RouteVendor Route = "vendor" // a small permissively licensed Go file copied in, with a notice
	RouteIdeas  Route = "ideas"  // read for ideas only; no code is taken
	RouteNone   Route = "none"   // not used
)

// Status says how far along a technique is.
type Status string

// The statuses.
const (
	StatusBuilt     Status = "built"     // works today
	StatusPartial   Status = "partial"   // part of it works; Note says which part
	StatusCandidate Status = "candidate" // planned or possible, not built
	StatusWrapped   Status = "wrapped"   // available through `trove external`
	StatusReference Status = "reference" // someone else's tool, studied for ideas only
	StatusExcluded  Status = "excluded"  // must not be used; Note says why
)

// Selectable reports whether a technique in this status can be turned on today.
func (s Status) Selectable() bool {
	return s == StatusBuilt || s == StatusPartial || s == StatusWrapped
}

// Login is how the user signs in to the agent. It decides whether the gateway
// can be used at all (PRINCIPLES.md rules 3 and 10).
type Login string

// The login types.
const (
	LoginAPIKey       Login = "api_key"
	LoginSubscription Login = "subscription"
	LoginUnknown      Login = "unknown"
)

// SwitchPoint is when a technique may be switched on or off, which PRINCIPLES.md rule 5 limits: anything that can
// change the cached prompt switches only at session boundaries; a hook that changes only the current tool call or its
// output, or context added after the cached prompt for the current prompt, may switch at any time.
type SwitchPoint string

// The switch points.
const (
	SwitchPerCall           SwitchPoint = "per_call"            // decided on each tool call, at the tool boundary
	SwitchPerPrompt         SwitchPoint = "per_prompt"          // decided on each prompt, with context added after the cached prompt
	SwitchUserAction        SwitchPoint = "user_action"         // acts only when the user does something: a model switch, a /compact, applying a notice
	SwitchSessionStart      SwitchPoint = "session_start"       // fixed when a session starts: settings, files, tool lists, anything in the cached prompt
	SwitchPerRequestGateway SwitchPoint = "per_request_gateway" // acts on each API request in the gateway (API key only), switched at session boundaries
)

// switchesMidSession reports whether the switch point lets a technique change state inside a running session.
func (s SwitchPoint) switchesMidSession() bool { return s == SwitchPerCall || s == SwitchPerPrompt }

// Read is something a technique reads in memory to decide or act. Sizes, counts and hashes are not listed: every
// technique may read those (PRINCIPLES.md rule 7).
type Read string

// The reads.
const (
	ReadToolOutput Read = "tool_output" // what a tool call returned
	ReadToolInput  Read = "tool_input"  // a tool call's arguments: a command, a path, the content of a Write
	ReadPrompt     Read = "prompt"      // the text the user typed
	ReadReply      Read = "reply"       // the text of the model's replies, as the transcript holds it
	ReadRepoFiles  Read = "repo_files"  // files on disk: the project, its context files, the agent's settings
	ReadRequest    Read = "request"     // the API request body, in the gateway
)

// TextKept is what a technique that reads the conversation (the prompt or the model's replies) keeps of that text.
// Nothing else is allowed (PRINCIPLES.md rule 7).
type TextKept string

// The allowed values.
const (
	TextKeptLabel    TextKept = "label"          // a label derived from the text, or nothing at all
	TextKeptRecovery TextKept = "recovery_store" // text only in the opt-in local recovery store (0600, capped, expiring)
)

// Resources a technique can claim. Two techniques that claim the same resource for
// different owners cannot both be on.
const (
	ResourceBaseURL         = "base_url"         // the agent's API endpoint (ANTHROPIC_BASE_URL)
	ResourceShellCompressor = "shell_compressor" // who shortens shell output and rewrites the command
	ResourceCodeNav         = "code_nav"         // who provides read and search tools
	ResourceBehaviorRules   = "behavior_rules"   // who asks the model for shorter replies
)

var resourceReason = map[string]string{
	ResourceBaseURL:         "both need to be the agent's API endpoint (ANTHROPIC_BASE_URL), so they cannot be chained",
	ResourceShellCompressor: "both shorten the same shell output and can rewrite the same command",
	ResourceCodeNav:         "both offer read and search tools with different output shapes",
	ResourceBehaviorRules:   "both add rules that ask for shorter replies, which stacks their cost and can make the rules contradict each other",
}

// Claim says a technique uses a resource, and who owns that use.
type Claim struct {
	Resource string `json:"resource"`
	Owner    string `json:"owner"`
}

// Capability is something a technique may need to exist before it can run.
const (
	CapMCPServer     = "mcp_server"     // Trove's MCP server is registered with the agent
	CapRecoveryStore = "recovery_store" // trimmed output can be stored and fetched back
	CapCustomAgent   = "custom_agent"   // an agent whose prompt layout Trove may change (CLAUDE.md of its own)
)

// Class says what kind of change a technique makes. The class decides its Tier.
type Class string

// The classes.
const (
	ClassLossless        Class = "transform_lossless"
	ClassRecoverable     Class = "transform_recoverable"
	ClassConfig          Class = "config_overhead"
	ClassCacheControl    Class = "cache_control"
	ClassGuard           Class = "guard"
	ClassBehavior        Class = "behavior_instructions"
	ClassModelRouting    Class = "model_routing"
	ClassEffort          Class = "effort"
	ClassSubagentRouting Class = "subagent_routing"
	ClassLocalOffload    Class = "local_offload"
)

// Tier is how much proof a technique needs before it is promoted (docs/plan/INDEX.md).
type Tier string

// The tiers.
const (
	T1 Tier = "T1" // safe: lossless or recoverable, mechanically checked
	T2 Tier = "T2" // behavioural: changes what the model is asked to do
	T3 Tier = "T3" // routing: changes which model, effort or agent does the work
)

// TierOfClass returns the tier a class belongs to, or "" for an unknown class.
func TierOfClass(c Class) Tier {
	switch c {
	case ClassLossless, ClassRecoverable, ClassConfig, ClassCacheControl, ClassGuard:
		return T1
	case ClassBehavior:
		return T2
	case ClassModelRouting, ClassEffort, ClassSubagentRouting, ClassLocalOffload:
		return T3
	}
	return ""
}

// nameClass overrides an entry's class for a name that belongs to a different class than the
// rest of its entry (B10 carries model_default, which is routing, not a config overhead fix).
var nameClass = map[string]Class{
	"model_default": ClassModelRouting,
}

// ClassOf returns the class and tier of the technique called name (an ID, optimizer name, fix kind or
// tool name). ok is false when the name is unknown.
func ClassOf(name string) (Class, Tier, bool) {
	if c, ok := nameClass[name]; ok {
		return c, TierOfClass(c), true
	}
	t, ok := Get(name)
	if !ok {
		return "", "", false
	}
	return t.Class, t.Tier, true
}

// Technique is one entry.
type Technique struct {
	// ID is stable and matches docs/techniques.md (B for built, C for candidate,
	// W for wrapped or studied tools).
	ID    string `json:"id"`
	Title string `json:"title"`
	// Names are the identifiers other code uses for it: optimizer names, fix
	// kinds, or `trove external` tool names. Empty for techniques with none yet.
	Names  []string `json:"names,omitempty"`
	Layers []Layer  `json:"layers"`
	Route  Route    `json:"route"`
	Status Status   `json:"status"`
	// Effect is lossless, recoverable or behavior (changes what the model sees or does).
	Effect string `json:"effect,omitempty"`
	// Class is the kind of change it makes, and Tier the proof it needs, derived from Class
	// when the package loads so the two cannot disagree.
	Class Class `json:"class"`
	Tier  Tier  `json:"tier"`
	// BenchVerdict names the committed benchmark verdict that clears a T2 or T3 technique for
	// Autopilot. Empty means none exists.
	BenchVerdict string `json:"bench_verdict,omitempty"`
	// Prefix is true when the technique can change bytes already in the cached prompt.
	Prefix bool `json:"touches_cached_prompt"`
	// Subscription is true when it works for a Claude.ai login with no gateway.
	Subscription bool `json:"works_for_subscription"`
	// Gateway is true when it needs the gateway, which is for API keys only.
	Gateway bool `json:"needs_gateway"`
	// Auto is true when Autopilot may promote it (lossless, prefix-safe, built).
	Auto bool `json:"autopilot_eligible"`
	// AddsText is true when it puts text or tool definitions into prompts, which
	// rule 15 says must be declared and charged. Overhead is the declared tokens
	// per session when known; OverheadNote says where a measured figure comes from.
	AddsText     bool   `json:"adds_text"`
	Overhead     *int   `json:"overhead_tokens,omitempty"`
	OverheadNote string `json:"overhead_note,omitempty"`
	// UseOverhead is the tokens the technique adds to the context each time it acts (a denial
	// message, a hint, a marker), as opposed to Overhead, which every session that runs it pays.
	// Nil means not declared; 0 means it adds no text when it acts.
	UseOverhead *int `json:"overhead_per_use_tokens,omitempty"`
	// UseNetted is true when the technique's own saving estimate already subtracts UseOverhead, so
	// a reader of that estimate must not subtract it again. It is false when the estimate is the
	// tokens removed before the added text is counted.
	// NoSavingEstimate is true when the technique's shadow mode counts what it would have done but
	// cannot say how many tokens that would have saved (how much a flag or a hint removes depends on
	// the command). Such a technique has no evidence a saving threshold can be judged against.
	NoSavingEstimate bool `json:"no_saving_estimate,omitempty"`
	UseNetted        bool `json:"overhead_netted_in_estimate,omitempty"`
	// OverheadShared names what Overhead pays for when other techniques rely on the same thing (the Trove MCP
	// server's tool definitions). Each technique still declares the cost in full, as if it were the only one on;
	// a session that runs several of them pays it once.
	OverheadShared string   `json:"overhead_shared_as,omitempty"`
	Requires       []string `json:"requires,omitempty"`
	// HookNeeds lists the hook capabilities the technique relies on when it runs in the plugin's
	// hooks, as "Tool:kind" with kind input or output (for example "Bash:output"). They are required
	// only when it does not run through the gateway: a technique with a request layer is satisfied
	// by the gateway being in use, because the gateway needs no hook probe.
	HookNeeds []string `json:"hook_needs,omitempty"`
	Claims    []Claim  `json:"claims,omitempty"`
	// Conflicts lists IDs that cannot be on together with this one, beyond what
	// claims already cover.
	Conflicts []string `json:"conflicts,omitempty"`
	Licence   string   `json:"licence"`
	Source    string   `json:"source,omitempty"`
	Note      string   `json:"note,omitempty"`
	// Agents says, per agent, what is known about the technique there: tested where
	// docs/supported-agents.md records a real run with it on, documented where it was built from the agent's
	// documentation and not yet run, none where the agent's adapter cannot express it. Empty for a technique
	// nothing runs yet (a candidate, a tool studied for ideas, an excluded one).
	Agents []AgentSupport `json:"agents,omitempty"`
	// Apply is how the technique reaches the agent.
	Apply []ApplyMethod `json:"apply"`
	// Checkpoints are the moments in a session at which it acts. A hook technique's follow from the agent events
	// its handlers run on (internal/hooks.HandlersOf and the plugin's hooks.json); a test checks them.
	Checkpoints []Checkpoint `json:"checkpoints"`
	// Guardrails names the rules in guardrail_events (internal/measure) that can roll it back.
	Guardrails []string `json:"guardrails,omitempty"`
	// SwitchPoint is when it may be switched on or off. Empty only for an entry that acts on nothing (no Apply).
	SwitchPoint SwitchPoint `json:"switch_point,omitempty"`
	// Reads lists what it reads in memory beyond sizes, counts and hashes. Empty means metadata only.
	Reads []Read `json:"reads,omitempty"`
	// TextKept is what it keeps of the conversation text; required when Reads has ReadPrompt or ReadReply.
	TextKept TextKept `json:"text_kept,omitempty"`
	// Origin is where the idea came from: "trove" for Trove's own, or the source tool's name and the public page it
	// was read from. Ideas from other tools are taken from their public description only, never their code.
	Origin string `json:"origin"`
}

// OriginTrove is the Origin of a technique that is Trove's own idea.
const OriginTrove = "trove"

// switchProblems says why the technique's switch point or reads are not allowed, whatever the setup.
func (t Technique) switchProblems() []string {
	var out []string
	if t.SwitchPoint.switchesMidSession() {
		when := "on each tool call"
		if t.SwitchPoint == SwitchPerPrompt {
			when = "on each prompt"
		}
		if t.Prefix {
			out = append(out, "it would switch "+when+" but can change the cached prompt, which may switch only at session boundaries (rule 5)")
		}
		for _, l := range t.Layers {
			if l != LayerToolBoundary && l != LayerInstructions {
				out = append(out, "it would switch "+when+" but acts at the "+string(l)+" layer; only hooks on the current call and context added after the cached prompt may switch mid-session (rule 5)")
			}
		}
		if t.hasCheckpoint(CheckpointSessionStart) {
			out = append(out, "it would switch "+when+" but acts at session start, which is part of the cached prompt (rule 5)")
		}
	}
	if t.readsConversation() {
		switch t.TextKept {
		case TextKeptLabel, TextKeptRecovery:
		default:
			out = append(out, "it reads the conversation text but does not declare what it keeps; only a label, or text in the local recovery store, may be kept (rule 7)")
		}
	}
	return out
}

// readsConversation reports whether the technique reads the prompt or the model's replies.
func (t Technique) readsConversation() bool {
	for _, x := range t.Reads {
		if x == ReadPrompt || x == ReadReply {
			return true
		}
	}
	return false
}

// SwitchPointText is the Switch column of docs/techniques.md.
func (t Technique) SwitchPointText() string {
	if t.SwitchPoint == "" {
		return "—"
	}
	return "`" + string(t.SwitchPoint) + "`"
}

// ReadsText is the Reads column of docs/techniques.md: what it reads, and what it keeps of the conversation.
func (t Technique) ReadsText() string {
	s := joinOrDash(t.Reads)
	if t.TextKept != "" {
		s += " (keeps `" + string(t.TextKept) + "`)"
	}
	return s
}

// The agents a technique can declare support for: the ones `trove hook --agent` serves, and OpenCode's plugin.
const (
	AgentClaudeCode = "claude_code"
	AgentCodex      = "codex"
	AgentCursor     = "cursor"
	AgentGemini     = "gemini"
	AgentOpenCode   = "opencode"
)

// SupportStatus is what is known about a technique on one agent.
type SupportStatus string

// The support statuses.
const (
	SupportTested     SupportStatus = "tested"     // docs/supported-agents.md records a real run with it on
	SupportDocumented SupportStatus = "documented" // built from the agent's documentation; not run on it yet
	SupportNone       SupportStatus = "none"       // the agent's adapter cannot express it
)

// AgentSupport is a technique's status on one agent, for the versions from MinVersion to MaxVersion (both
// inclusive; empty means unbounded on that side).
type AgentSupport struct {
	Agent      string        `json:"agent"`
	MinVersion string        `json:"min_version,omitempty"`
	MaxVersion string        `json:"max_version,omitempty"`
	Status     SupportStatus `json:"status"`
}

// ApplyMethod is how a technique reaches the agent.
type ApplyMethod string

// The apply methods.
const (
	ApplyHook         ApplyMethod = "hook"          // a hook handler around a tool call or a session event
	ApplySetting      ApplyMethod = "setting"       // a setting, variable or registration in the agent's own config
	ApplySubagentFile ApplyMethod = "subagent_file" // a subagent or skill definition file
	ApplyContextText  ApplyMethod = "context_text"  // text in the agent's context: CLAUDE.md, rules, a skill
	ApplyWrappedTool  ApplyMethod = "wrapped_tool"  // another project's tool, through `trove external`
	ApplyGateway      ApplyMethod = "gateway"       // the API request, through a proxy at the agent's endpoint
)

// Checkpoint is a moment in a session at which a technique acts.
type Checkpoint string

// The checkpoints. CheckpointModelSwitch is one more than the five the plan names: hook_model_switch acts on
// Claude Code's PreModelSwitch, which is none of the others.
const (
	CheckpointSessionStart  Checkpoint = "session_start"
	CheckpointPromptSubmit  Checkpoint = "prompt_submit"
	CheckpointPreCompaction Checkpoint = "pre_compaction"
	CheckpointSubagentSpawn Checkpoint = "subagent_spawn"
	CheckpointToolCall      Checkpoint = "tool_call"
	CheckpointModelSwitch   Checkpoint = "model_switch"
)

// CheckpointOfHookEvent returns the checkpoint a Claude Code hook event is, or false for an event at which nothing
// can be changed (SessionEnd, PostModelSwitch, SubagentStop).
func CheckpointOfHookEvent(event string) (Checkpoint, bool) {
	switch event {
	case "SessionStart":
		return CheckpointSessionStart, true
	case "UserPromptSubmit":
		return CheckpointPromptSubmit, true
	case "PreCompact":
		return CheckpointPreCompaction, true
	case "SubagentStart":
		return CheckpointSubagentSpawn, true
	case "PreToolUse", "PostToolUse", "PostToolUseFailure":
		return CheckpointToolCall, true
	case "PreModelSwitch":
		return CheckpointModelSwitch, true
	}
	return "", false
}

// hookNeedCheckpoint is the checkpoint every hook capability need implies: rewriting a tool's input or output
// happens at PreToolUse or PostToolUse.
const hookNeedCheckpoint = CheckpointToolCall

// BenchPrior is a technique's benchmark-lab prior as priors.toml records it. It has internal/experiment.Prior's
// fields, which experiment converts to this type, so the two cannot drift apart without a compile error.
type BenchPrior struct {
	CostChange   float64
	CostCILow    float64
	CostCIHigh   float64
	SuccessDiff  float64
	SuccessCILow float64
	Pairs        int
	Source       string
	Agent        string
	AgentVersion string
	Auth         string
}

// priorLookup finds a prior by optimizer name. internal/experiment owns priors.toml and sets it when it loads; this
// package cannot import that one, which depends on it through optimize and measure.
var priorLookup func(name string) (BenchPrior, bool)

// SetPriorLookup is how internal/experiment hands its shipped priors to PriorOf. Call it only from an init.
func SetPriorLookup(f func(name string) (BenchPrior, bool)) { priorLookup = f }

// PriorOf returns the benchmark prior of the technique called name (an ID or any of its names), looked up in the
// shipped priors under each of its names, or false when it has none or the priors are not loaded. The registry
// declares a prior this way, by name, and keeps no copy of it.
func PriorOf(name string) (BenchPrior, bool) {
	if priorLookup == nil {
		return BenchPrior{}, false
	}
	t, ok := Get(name)
	if !ok {
		return priorLookup(name)
	}
	for _, n := range t.Names {
		if p, ok := priorLookup(n); ok {
			return p, true
		}
	}
	return BenchPrior{}, false
}

// AgentsText is the Agents column of docs/techniques.md.
func (t Technique) AgentsText() string {
	if len(t.Agents) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(t.Agents))
	for _, a := range t.Agents {
		s := a.Agent
		switch {
		case a.MinVersion != "" && a.MinVersion == a.MaxVersion:
			s += " " + a.MinVersion
		case a.MinVersion != "" && a.MaxVersion != "":
			s += " " + a.MinVersion + "–" + a.MaxVersion
		case a.MinVersion != "":
			s += " " + a.MinVersion + "+"
		case a.MaxVersion != "":
			s += " ≤" + a.MaxVersion
		}
		parts = append(parts, s+": "+string(a.Status))
	}
	return strings.Join(parts, "; ")
}

// ApplyText is the Apply column of docs/techniques.md.
func (t Technique) ApplyText() string { return joinOrDash(t.Apply) }

// CheckpointsText is the Checkpoint column of docs/techniques.md.
func (t Technique) CheckpointsText() string { return joinOrDash(t.Checkpoints) }

// GuardrailsText is the Guardrails column of docs/techniques.md.
func (t Technique) GuardrailsText() string { return joinOrDash(t.Guardrails) }

func joinOrDash[S ~string](xs []S) string {
	if len(xs) == 0 {
		return "—"
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = "`" + string(x) + "`"
	}
	return strings.Join(parts, ", ")
}

// hasCheckpoint reports whether the technique declares c.
func (t Technique) hasCheckpoint(c Checkpoint) bool {
	for _, x := range t.Checkpoints {
		if x == c {
			return true
		}
	}
	return false
}

// Has reports whether the technique goes by name (an ID or one of its Names).
func (t Technique) Has(name string) bool {
	if strings.EqualFold(t.ID, name) {
		return true
	}
	for _, n := range t.Names {
		if n == name {
			return true
		}
	}
	return false
}

// All returns a copy of the registry: built techniques first, then candidates, then
// other people's tools, each group in numeric order of its ID.
func All() []Technique {
	out := make([]Technique, len(registry))
	copy(out, registry)
	sort.SliceStable(out, func(i, j int) bool { return idLess(out[i].ID, out[j].ID) })
	return out
}

// idLess orders IDs by letter (B, C, W) and then by number, so B15 follows B14.
func idLess(a, b string) bool {
	if a[0] != b[0] {
		return a[0] < b[0]
	}
	na, _ := strconv.Atoi(a[1:])
	nb, _ := strconv.Atoi(b[1:])
	return na < nb
}

// Get finds a technique by ID or name.
func Get(name string) (Technique, bool) {
	for _, t := range registry {
		if t.Has(name) {
			return t, true
		}
	}
	return Technique{}, false
}

// Context is what Check needs to know about the user's setup.
type Context struct {
	Login Login
	// GatewayOn is true when the gateway is set up for this user.
	GatewayOn bool
	// Have lists the capabilities that exist (CapMCPServer, ...).
	Have []string
	// HookCaps lists the hook rewrites a probe has seen work for a probed agent, as "Tool:kind",
	// in the same form as Technique.HookNeeds.
	HookCaps []string
}

func (c Context) has(capability string) bool {
	for _, h := range c.Have {
		if h == capability {
			return true
		}
	}
	return false
}

// Conflict is two selected techniques that cannot run together.
type Conflict struct {
	A      string `json:"a"`
	B      string `json:"b"`
	Reason string `json:"reason"`
}

// Unmet is a selected technique that cannot run in this setup.
type Unmet struct {
	ID      string `json:"id"`
	Problem string `json:"problem"`
}

// Result is the outcome of a check.
type Result struct {
	Conflicts []Conflict `json:"conflicts,omitempty"`
	Unmet     []Unmet    `json:"unmet,omitempty"`
	// Unknown lists names that are not in the registry.
	Unknown []string `json:"unknown,omitempty"`
}

// OK is true when nothing is wrong.
func (r Result) OK() bool { return len(r.Conflicts) == 0 && len(r.Unmet) == 0 && len(r.Unknown) == 0 }

// Reasons returns every problem as one plain-English line, in a stable order.
func (r Result) Reasons() []string {
	var out []string
	for _, u := range r.Unknown {
		out = append(out, fmt.Sprintf("%q is not a technique Trove knows about.", u))
	}
	for _, u := range r.Unmet {
		out = append(out, fmt.Sprintf("%s: %s", u.ID, u.Problem))
	}
	for _, c := range r.Conflicts {
		out = append(out, c.Reason)
	}
	return out
}

// Check says whether the named techniques can all be on in this setup. It is a
// pure function of its inputs, and its output is stable, so it can be tested and
// shown to the user as it is.
func Check(names []string, ctx Context) Result {
	var res Result
	var sel []Technique
	seen := map[string]bool{}
	for _, n := range names {
		t, ok := Get(n)
		if !ok {
			res.Unknown = append(res.Unknown, n)
			continue
		}
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		sel = append(sel, t)
	}
	sort.SliceStable(sel, func(i, j int) bool { return sel[i].ID < sel[j].ID })

	for _, t := range sel {
		for _, p := range t.unmet(ctx) {
			res.Unmet = append(res.Unmet, Unmet{t.ID, p})
		}
	}
	for i := 0; i < len(sel); i++ {
		for j := i + 1; j < len(sel); j++ {
			if c, ok := conflict(sel[i], sel[j]); ok {
				res.Conflicts = append(res.Conflicts, c)
			}
		}
	}
	sort.Strings(res.Unknown)
	return res
}

// CanAdd checks the current set plus one more, and keeps only the problems that
// involve the one being added, so a caller can refuse just that step.
func CanAdd(current []string, add string, ctx Context) Result {
	all := Check(append(append([]string{}, current...), add), ctx)
	t, ok := Get(add)
	if !ok {
		return Result{Unknown: []string{add}}
	}
	var out Result
	for _, u := range all.Unmet {
		if u.ID == t.ID {
			out.Unmet = append(out.Unmet, u)
		}
	}
	for _, c := range all.Conflicts {
		if c.A == t.ID || c.B == t.ID {
			out.Conflicts = append(out.Conflicts, c)
		}
	}
	return out
}

// unmet lists why the technique cannot run in this setup.
func (t Technique) unmet(ctx Context) []string {
	var out []string
	switch t.Status {
	case StatusCandidate:
		out = append(out, "it is not built yet")
	case StatusReference:
		out = append(out, "it is studied for ideas only and is not available to turn on")
	case StatusExcluded:
		out = append(out, "it is not allowed: "+t.Note)
	}
	out = append(out, t.switchProblems()...)
	// A gateway switch point needs the gateway whatever the entry's Gateway flag says: the gateway never touches a
	// subscription login (rule 3).
	if t.Gateway || t.SwitchPoint == SwitchPerRequestGateway {
		switch {
		case ctx.Login == LoginSubscription:
			out = append(out, "it needs the gateway, which works only with an API key or API credits; Trove never touches a subscription login")
		case ctx.Login == LoginUnknown:
			out = append(out, "it needs the gateway, which works only with an API key or API credits, and Trove cannot tell which login you use")
		case !ctx.GatewayOn:
			out = append(out, "it needs the gateway; set it up with `trove setup --gateway`")
		}
	} else if !t.Subscription && ctx.Login == LoginSubscription {
		out = append(out, "it does not work with a subscription login")
	}
	for _, r := range t.Requires {
		if !ctx.has(r) {
			out = append(out, "it needs "+capabilityText(r))
		}
	}
	if len(t.HookNeeds) > 0 && (!t.hasLayer(LayerRequest) || !ctx.GatewayOn) {
		for _, n := range t.HookNeeds {
			if !ctx.hasHookCap(n) {
				out = append(out, "it needs a hook probe that showed "+hookNeedText(n)+" works for your agent (run /trove:setup, or `trove hooks verify`)")
			}
		}
	}
	return out
}

func capabilityText(c string) string {
	switch c {
	case CapMCPServer:
		return "Trove's MCP server registered with your agent (`trove mcp install`)"
	case CapRecoveryStore:
		return "the local recovery store, so trimmed output can be fetched back"
	case CapCustomAgent:
		return "a custom agent whose prompt Trove may lay out; Claude Code and Codex manage their own"
	}
	return c
}

// conflict says whether two techniques cannot be on together, and why.
func conflict(a, b Technique) (Conflict, bool) {
	mk := func(reason string) (Conflict, bool) { return Conflict{A: a.ID, B: b.ID, Reason: reason}, true }
	if contains(a.Conflicts, b.ID) || contains(b.Conflicts, a.ID) {
		return mk(fmt.Sprintf("%s (%s) cannot run together with %s (%s).", a.ID, a.label(), b.ID, b.label()))
	}
	for _, ca := range a.Claims {
		for _, cb := range b.Claims {
			if ca.Resource == cb.Resource && ca.Owner != cb.Owner {
				return mk(fmt.Sprintf("%s (%s) and %s (%s): %s.", a.ID, a.label(), b.ID, b.label(), resourceReason[ca.Resource]))
			}
		}
	}
	return Conflict{}, false
}

func (t Technique) label() string {
	if len(t.Names) > 0 {
		return t.Names[0]
	}
	return t.Title
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// OverlappingBuiltins returns the names of built-in optimizers that conflict with
// the technique called name, so a caller that thinks in optimizer names can ask
// the registry instead of keeping its own list.
func OverlappingBuiltins(name string) []string {
	t, ok := Get(name)
	if !ok {
		return nil
	}
	var out []string
	for _, o := range registry {
		if o.ID == t.ID || o.Status != StatusBuilt && o.Status != StatusPartial {
			continue
		}
		if _, bad := conflict(t, o); bad {
			out = append(out, o.Names...)
		}
	}
	sort.Strings(out)
	return out
}

func (t Technique) hasLayer(l Layer) bool {
	for _, x := range t.Layers {
		if x == l {
			return true
		}
	}
	return false
}

func (c Context) hasHookCap(n string) bool {
	for _, h := range c.HookCaps {
		if h == n {
			return true
		}
	}
	return false
}

// hookNeedText turns "Bash:output" into "Bash output rewriting".
func hookNeedText(n string) string {
	tool, kind, _ := strings.Cut(n, ":")
	return tool + " " + kind + " rewriting"
}

// ValidHookNeed reports whether n is a well-formed "Tool:kind" hook capability.
func ValidHookNeed(n string) bool {
	tool, kind, ok := strings.Cut(n, ":")
	return ok && tool != "" && (kind == "input" || kind == "output")
}

// autoProblem says why a technique may not be marked for Autopilot, or "" when it may. Autopilot promotes
// only what is built, lossless and leaves the cached prompt alone. Text it adds is allowed only when the
// cost is declared as numbers (per session and per use), so the promotion decision can charge for it.
func autoProblem(x Technique) string {
	if x.Tier == "" {
		return "it has no tier"
	}
	if x.Tier != T1 && x.BenchVerdict == "" {
		return "it is " + string(x.Tier) + " and has no benchmark verdict, which Autopilot needs for anything beyond T1"
	}
	if x.Status != StatusBuilt || x.Effect != tierLossless || x.Prefix {
		return "it is not a built, lossless, prefix-safe technique"
	}
	if x.AddsText && (x.Overhead == nil || x.UseOverhead == nil) {
		return "it adds text but does not declare both its per-session and per-use overhead as numbers"
	}
	return ""
}

// Overhead is what a technique costs the context, for netting against a saving estimate.
type Overhead struct {
	PerSession int64 // tokens every session that runs it pays
	PerUse     int64 // tokens each time it acts
	Netted     bool  // its own estimate already subtracts PerUse
	// Shared names what PerSession pays for when other techniques rely on it too ("" when it is the technique's
	// own). A session that runs several techniques with the same Shared pays PerSession once.
	Shared string
}

// OverheadOf returns the declared overhead of the named technique. ok is false when the name is unknown
// or the technique adds text without declaring numbers, in which case the caller must not promote it.
func OverheadOf(name string) (o Overhead, ok bool) {
	t, found := Get(name)
	if !found {
		return Overhead{}, false
	}
	if t.AddsText && (t.Overhead == nil || t.UseOverhead == nil) {
		return Overhead{}, false
	}
	if t.Overhead != nil {
		o.PerSession = int64(*t.Overhead)
	}
	if t.UseOverhead != nil {
		o.PerUse = int64(*t.UseOverhead)
	}
	o.Netted = t.UseNetted
	o.Shared = t.OverheadShared
	return o, true
}
