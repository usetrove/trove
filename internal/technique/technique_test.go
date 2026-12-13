package technique

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestRegistryInvariants(t *testing.T) {
	ids, names := map[string]bool{}, map[string]string{}
	validLayer := map[Layer]bool{LayerConfig: true, LayerInstructions: true, LayerToolBoundary: true, LayerRequest: true, LayerProvider: true}
	validRoute := map[Route]bool{RouteNative: true, RouteConfig: true, RouteWrap: true, RouteVendor: true, RouteIdeas: true, RouteNone: true}
	validStatus := map[Status]bool{StatusBuilt: true, StatusPartial: true, StatusCandidate: true, StatusWrapped: true, StatusReference: true, StatusExcluded: true}
	for _, x := range registry {
		id := x.ID
		if id == "" || ids[id] {
			t.Errorf("%q: empty or duplicate ID", id)
		}
		ids[id] = true
		if x.Title == "" || x.Licence == "" {
			t.Errorf("%s: needs a title and a licence", id)
		}
		if len(x.Layers) == 0 {
			t.Errorf("%s: no layer", id)
		}
		for _, l := range x.Layers {
			if !validLayer[l] {
				t.Errorf("%s: unknown layer %q", id, l)
			}
		}
		if !validRoute[x.Route] || !validStatus[x.Status] {
			t.Errorf("%s: unknown route %q or status %q", id, x.Route, x.Status)
		}
		for _, n := range x.Names {
			if other, dup := names[n]; dup {
				t.Errorf("%s: name %q is already used by %s", id, n, other)
			}
			names[n] = id
		}
		// A technique that needs the gateway cannot work with no gateway, so it is not a subscription technique.
		if x.Gateway && x.Subscription {
			t.Errorf("%s: needs the gateway and also claims to work for a subscription login", id)
		}
		// Rule 15: anything that puts text or tool definitions into prompts says what it costs, or where that is measured.
		if x.AddsText && x.Overhead == nil && x.OverheadNote == "" {
			t.Errorf("%s: adds text to prompts but declares no overhead and no place it is measured (rule 15)", id)
		}
		// The overhead of a technique that is on must be known or have a source.
		if x.Status.Selectable() && x.Overhead == nil && x.OverheadNote == "" {
			t.Errorf("%s: can be turned on but has no declared overhead (rule 15)", id)
		}
		// Autopilot may only promote what is built, lossless, leaves the cached prompt alone, and charges any text it adds.
		if x.Auto {
			if p := autoProblem(x); p != "" {
				t.Errorf("%s: marked for Autopilot but %s", id, p)
			}
		}
		// A technique that can change the cached prompt is never automatic.
		if x.Prefix && x.Auto {
			t.Errorf("%s: touches the cached prompt and is automatic", id)
		}
		// Licence rules (docs/techniques.md): only MIT or Apache-2.0 code may be vendored, and a source-available
		// licence must be named so a reader can see why the build is pinned.
		if x.Route == RouteVendor && !strings.HasPrefix(x.Licence, "MIT") && !strings.HasPrefix(x.Licence, "Apache-2.0") {
			t.Errorf("%s: vendored code must be MIT or Apache-2.0, got %q", id, x.Licence)
		}
		if x.Status == StatusExcluded && x.Note == "" {
			t.Errorf("%s: excluded without a reason", id)
		}
		if x.Status == StatusExcluded && x.Route != RouteNone {
			t.Errorf("%s: excluded but its route is %q", id, x.Route)
		}
		if (x.Status == StatusReference) != (x.Route == RouteIdeas) {
			t.Errorf("%s: reference status and ideas route go together", id)
		}
		if x.Route == RouteWrap && x.Source == "" && x.Licence != "Trove project" {
			t.Errorf("%s: a wrapped tool needs its source", id)
		}
		if strings.Contains(x.Licence, "BUSL") && x.Route == RouteVendor {
			t.Errorf("%s: BUSL code cannot be vendored", id)
		}
	}
	for _, x := range registry {
		for _, c := range x.Conflicts {
			if !ids[c] || c == x.ID {
				t.Errorf("%s: conflicts with %q, which is not another entry", x.ID, c)
			}
		}
		for _, c := range x.Claims {
			if _, ok := resourceReason[c.Resource]; !ok || c.Owner == "" {
				t.Errorf("%s: claim %+v has no reason text or no owner", x.ID, c)
			}
		}
		for _, r := range x.Requires {
			if capabilityText(r) == r {
				t.Errorf("%s: requires %q, which has no plain-English text", x.ID, r)
			}
		}
	}
}

func hasConflict(r Result, a, b string) bool {
	for _, c := range r.Conflicts {
		if (c.A == a && c.B == b) || (c.A == b && c.B == a) {
			return true
		}
	}
	return false
}

func TestTrovesOwnTechniquesWorkTogether(t *testing.T) {
	ctx := Context{Login: LoginAPIKey, GatewayOn: true, Have: []string{CapMCPServer, CapRecoveryStore, CapCustomAgent},
		HookCaps: []string{"Bash:output", "Bash:input", "Read:input"}}
	// Everything built that is meant to run in the same pipeline, by name and by ID.
	r := Check([]string{"noise_normalizer", "output_trimmer", "duplicate_result_collapser", "hook_large_output", "hook_repeat_read",
		"hook_read_limit", "hook_quiet_commands", "trove_mcp", "volatile_prefix_mover", "cache_breakpoints", "B12", "B14"}, ctx)
	if !r.OK() {
		t.Fatalf("Trove's own built techniques are meant to be combined: %v", r.Reasons())
	}
}

func TestWrappedShellCompressorConflictsWithTheBuiltInOutputOptimizers(t *testing.T) {
	ctx := Context{Login: LoginAPIKey, GatewayOn: true, Have: []string{CapMCPServer, CapRecoveryStore}}
	r := Check([]string{"rtk", "noise_normalizer", "output_trimmer", "hook_large_output", "hook_quiet_commands", "hook_repeat_read"}, ctx)
	// B15 rewrites the same Bash call, so it is refused too: one owner per Bash call (plan 9.1, a decision).
	for _, b := range []string{"B1", "B3", "B8", "B15"} {
		if !hasConflict(r, "W1", b) {
			t.Errorf("RTK should conflict with %s: %v", b, r.Reasons())
		}
	}
	if hasConflict(r, "W1", "B6") {
		t.Errorf("RTK must not be refused alongside hook_repeat_read: %v", r.Reasons())
	}
	if got, want := OverlappingBuiltins("rtk"), []string{"hook_command_filter", "hook_large_output", "hook_quiet_commands", "noise_normalizer", "output_trimmer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("OverlappingBuiltins(rtk) = %v, want %v", got, want)
	}
}

func TestSingletonResources(t *testing.T) {
	sub := Context{Login: LoginSubscription, Have: []string{CapMCPServer}}
	api := Context{Login: LoginAPIKey, GatewayOn: true, Have: []string{CapMCPServer}}
	cases := []struct {
		name     string
		ctx      Context
		sel      []string
		a, b     string
		conflict bool
	}{
		{"two code-navigation tool sets", sub, []string{"trove_mcp", "token-savior"}, "B9", "W2", true},
		{"two brevity rule sets", sub, []string{"terse-rules", "terse_replies"}, "C13", "W3", true},
		{"two external brevity rule sets", sub, []string{"terse-rules", "caveman"}, "W3", "W4", true},
		{"a proxy and the gateway both want the endpoint", api, []string{"headroom", "duplicate_result_collapser"}, "B2", "W5", true},
		{"gateway techniques share the gateway", api, []string{"duplicate_result_collapser", "cache_breakpoints"}, "B2", "B5", false},
		{"one owner's techniques on one resource", sub, []string{"noise_normalizer", "output_trimmer"}, "B1", "B3", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := hasConflict(Check(c.sel, c.ctx), c.a, c.b); got != c.conflict {
				t.Errorf("conflict(%s, %s) = %v, want %v", c.a, c.b, got, c.conflict)
			}
		})
	}
}

func TestUnmetRequirementsAreExplained(t *testing.T) {
	cases := []struct {
		name string
		ctx  Context
		sel  string
		want string
	}{
		{"gateway technique on a subscription", Context{Login: LoginSubscription}, "duplicate_result_collapser", "never touches a subscription login"},
		{"gateway technique with an unknown login", Context{Login: LoginUnknown}, "duplicate_result_collapser", "cannot tell which login"},
		{"gateway technique before the gateway is set up", Context{Login: LoginAPIKey}, "duplicate_result_collapser", "trove setup --gateway"},
		{"the trimmer without the MCP server", Context{Login: LoginSubscription}, "output_trimmer", "trove mcp install"},
		{"a candidate that is not built", Context{Login: LoginAPIKey, GatewayOn: true}, "fan_out", "not built yet"},
		{"an excluded tool", Context{Login: LoginSubscription}, "supercompress", "PRINCIPLES.md rule 1"},
		{"a tool studied for ideas", Context{Login: LoginSubscription}, "headroom", "ideas only"},
		{"a custom-agent technique", Context{Login: LoginAPIKey, GatewayOn: true}, "cache_breakpoints", "custom agent"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Check([]string{c.sel}, c.ctx)
			if r.OK() || !strings.Contains(strings.Join(r.Reasons(), " "), c.want) {
				t.Errorf("reasons %v; want one mentioning %q", r.Reasons(), c.want)
			}
		})
	}
}

func TestUnknownNamesAreReportedNotIgnored(t *testing.T) {
	r := Check([]string{"noise_normalizer", "nope", "also-nope"}, Context{Login: LoginSubscription})
	if !reflect.DeepEqual(r.Unknown, []string{"also-nope", "nope"}) || r.OK() {
		t.Errorf("unknown = %v", r.Unknown)
	}
	if got := CanAdd(nil, "nope", Context{}); !reflect.DeepEqual(got.Unknown, []string{"nope"}) {
		t.Errorf("CanAdd(nope) = %+v", got)
	}
}

func TestCanAddReportsOnlyTheProblemsOfTheAddedTechnique(t *testing.T) {
	ctx := Context{Login: LoginSubscription, Have: []string{CapMCPServer, CapRecoveryStore}}
	// terse-rules and caveman already conflict with each other; adding rtk must not be blamed for that.
	cur := []string{"terse-rules", "caveman"}
	if r := CanAdd(cur, "rtk", ctx); !r.OK() {
		t.Errorf("rtk was blamed for a problem that is not its own: %v", r.Reasons())
	}
	r := CanAdd([]string{"noise_normalizer"}, "rtk", ctx)
	if len(r.Conflicts) != 1 || !hasConflict(r, "B1", "W1") {
		t.Errorf("adding rtk beside noise_normalizer: %v", r.Reasons())
	}
}

func TestCheckIsDeterministicAndIgnoresOrderAndDuplicates(t *testing.T) {
	ctx := Context{Login: LoginSubscription, Have: []string{CapMCPServer, CapRecoveryStore}}
	a := Check([]string{"rtk", "output_trimmer", "noise_normalizer", "B1", "noise_normalizer"}, ctx)
	b := Check([]string{"noise_normalizer", "output_trimmer", "rtk"}, ctx)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("order or duplicates changed the answer:\n%+v\n%+v", a, b)
	}
}

func TestGetFindsByIDAndByName(t *testing.T) {
	for _, n := range []string{"B1", "b1", "noise_normalizer"} {
		if x, ok := Get(n); !ok || x.ID != "B1" {
			t.Errorf("Get(%q) = %v, %v", n, x.ID, ok)
		}
	}
	all := All()
	all[0].Title = "changed"
	if registry[0].Title == "changed" {
		t.Error("All returns the registry itself, not a copy")
	}
}

func TestAllIsInNumericOrder(t *testing.T) {
	var ids []string
	for _, x := range All() {
		ids = append(ids, x.ID)
	}
	idx := func(id string) int {
		for i, v := range ids {
			if v == id {
				return i
			}
		}
		return -1
	}
	if idx("B9") >= idx("B10") || idx("B14") >= idx("B15") || idx("B15") >= idx("C1") || idx("C13") >= idx("W1") {
		t.Errorf("order %v", ids)
	}
}

func TestHookNeedsAreWellFormed(t *testing.T) {
	for _, x := range registry {
		for _, n := range x.HookNeeds {
			if !ValidHookNeed(n) {
				t.Errorf("%s: hook need %q is not Tool:input or Tool:output", x.ID, n)
			}
		}
		// A technique that runs only in the hooks (no request layer) and rewrites something needs a probe;
		// one with a request layer is covered by the gateway when it is in use.
		if len(x.HookNeeds) > 0 && !x.Subscription {
			t.Errorf("%s: needs hook capabilities but is not marked as working without the gateway", x.ID)
		}
	}
	for n, want := range map[string]bool{"Bash:output": true, "Read:input": true, "bash:output": true, "Bash": false, "Bash:both": false, ":input": false, "": false} {
		if got := ValidHookNeed(n); got != want {
			t.Errorf("ValidHookNeed(%q) = %v, want %v", n, got, want)
		}
	}
}

func TestHookCapabilitiesAreRequiredOnlyWhereTheHooksAreTheWayIn(t *testing.T) {
	noProbe := Context{Login: LoginSubscription}
	probed := Context{Login: LoginSubscription, HookCaps: []string{"Bash:output", "Bash:input", "Read:input"}}
	gateway := Context{Login: LoginAPIKey, GatewayOn: true}
	cases := []struct {
		name string
		ctx  Context
		want string // "" means no problem
	}{
		// noise_normalizer has a request layer, so the gateway satisfies it; without the gateway the hooks need a probe.
		{"noise_normalizer", noProbe, "Bash output rewriting"},
		{"noise_normalizer", probed, ""},
		{"noise_normalizer", gateway, ""},
		// hook_read_limit and hook_quiet_commands exist only in the hooks, so the gateway never helps.
		{"hook_read_limit", gateway, "Read input rewriting"},
		{"hook_read_limit", probed, ""},
		{"hook_quiet_commands", noProbe, "Bash input rewriting"},
		{"hook_quiet_commands", probed, ""},
		// Denying a repeat read is not a rewrite and needs no probe.
		{"hook_repeat_read", noProbe, ""},
		// A probe for the wrong tool or kind does not count.
		{"noise_normalizer", Context{Login: LoginSubscription, HookCaps: []string{"Read:input", "Bash:input"}}, "Bash output rewriting"},
	}
	for _, c := range cases {
		r := Check([]string{c.name}, c.ctx)
		var got []string
		for _, u := range r.Unmet {
			got = append(got, u.Problem)
		}
		joined := strings.Join(got, "; ")
		if (c.want == "") != (joined == "") || !strings.Contains(joined, c.want) {
			t.Errorf("%s in %+v: problems %q, want one mentioning %q", c.name, c.ctx, joined, c.want)
		}
		if c.want != "" && !strings.Contains(joined, "trove hooks verify") {
			t.Errorf("%s: the problem must say what to do: %q", c.name, joined)
		}
	}
}

func TestAutoProblemAllowsAddedTextOnlyWhenItIsCharged(t *testing.T) {
	base := Technique{Status: StatusBuilt, Effect: tierLossless, Tier: T1}
	withText := func(session, use *int) Technique {
		x := base
		x.AddsText, x.Overhead, x.UseOverhead = true, session, use
		return x
	}
	cases := []struct {
		name string
		x    Technique
		ok   bool
	}{
		{"plain lossless", base, true},
		{"text, both declared", withText(none(), use(68)), true},
		{"text, no per-use figure", withText(none(), nil), false},
		{"text, no per-session figure", withText(nil, use(68)), false},
		{"text, nothing declared", withText(nil, nil), false},
		{"prefix", func() Technique { x := base; x.Prefix = true; return x }(), false},
		{"not lossless", func() Technique { x := base; x.Effect = tierRecover; return x }(), false},
		{"not built", func() Technique { x := base; x.Status = StatusExcluded; return x }(), false},
	}
	for _, c := range cases {
		if got := autoProblem(c.x) == ""; got != c.ok {
			t.Errorf("%s: eligible = %v, want %v (%q)", c.name, got, c.ok, autoProblem(c.x))
		}
	}
}

func TestOverheadOfReadsTheRegistry(t *testing.T) {
	if o, ok := OverheadOf("hook_repeat_read"); !ok || o.PerUse != 68 || o.Netted || o.PerSession != 0 {
		t.Errorf("hook_repeat_read: %+v %v", o, ok)
	}
	if o, ok := OverheadOf("hook_read_limit"); !ok || o.PerUse != 42 || !o.Netted {
		t.Errorf("hook_read_limit: %+v %v", o, ok)
	}
	if o, ok := OverheadOf("noise_normalizer"); !ok || o != (Overhead{}) {
		t.Errorf("noise_normalizer adds no text: %+v %v", o, ok)
	}
	// The trimmer's marker is netted inside its estimate; its MCP tool definitions are charged per session.
	if o, ok := OverheadOf("output_trimmer"); !ok || o.PerSession != trimmerToolDefTokens || o.PerUse != 0 || !o.Netted {
		t.Errorf("output_trimmer: %+v %v", o, ok)
	}
	if o, _ := OverheadOf("hook_repeat_read"); o.Shared != "" {
		t.Errorf("hook_repeat_read's denial is its own, not shared: %+v", o)
	}
	// A technique that adds text without declaring numbers must still be refused by the Auto check.
	if autoProblem(Technique{AddsText: true, Auto: true, Status: StatusBuilt, Effect: tierLossless, Tier: T1}) == "" {
		t.Error("an undeclared text adder must not pass the Auto check")
	}
	if _, ok := OverheadOf("nope"); ok {
		t.Error("an unknown name has no overhead")
	}
}

func TestEveryTechniqueHasAClassAndATier(t *testing.T) {
	for _, x := range registry {
		if x.Class == "" || TierOfClass(x.Class) == "" {
			t.Errorf("%s: class %q is missing or unknown", x.ID, x.Class)
		}
		if x.Tier == "" || x.Tier != TierOfClass(x.Class) {
			t.Errorf("%s: tier %q does not match class %q", x.ID, x.Tier, x.Class)
		}
	}
}

func TestAutopilotBeyondT1NeedsABenchmarkVerdict(t *testing.T) {
	for _, tier := range []Tier{T2, T3} {
		x := Technique{Status: StatusBuilt, Effect: tierLossless, Tier: tier, Auto: true}
		if autoProblem(x) == "" {
			t.Errorf("%s technique with no benchmark verdict passed the Autopilot check", tier)
		}
		x.BenchVerdict = "bench/verdicts/example"
		if p := autoProblem(x); p != "" {
			t.Errorf("%s technique with a verdict was refused: %s", tier, p)
		}
	}
	if autoProblem(Technique{Status: StatusBuilt, Effect: tierLossless, Auto: true}) == "" {
		t.Error("a technique with no tier passed the Autopilot check")
	}
	for _, x := range registry {
		if x.Auto && x.Tier != T1 && x.BenchVerdict == "" {
			t.Errorf("%s: %s technique marked for Autopilot with no benchmark verdict", x.ID, x.Tier)
		}
	}
}

func TestClassOfKnowsRoutingNamesInsideAConfigEntry(t *testing.T) {
	c, tier, ok := ClassOf("model_default")
	if !ok || c != ClassModelRouting || tier != T3 {
		t.Errorf("model_default: %v %v %v", c, tier, ok)
	}
	if c, tier, _ := ClassOf("mcp_prune"); c != ClassConfig || tier != T1 {
		t.Errorf("mcp_prune: %v %v", c, tier)
	}
	if _, _, ok := ClassOf("nope"); ok {
		t.Error("unknown name reported as known")
	}
}

// The techniques that share the MCP server's tool definitions each declare the same per-session cost, so a session
// that runs any of them pays one known figure; a key used by a single technique shares nothing.
func TestSharedOverheadIsDeclaredAlikeByEverySharer(t *testing.T) {
	by := map[string][]Technique{}
	for _, x := range All() {
		if x.OverheadShared != "" {
			by[x.OverheadShared] = append(by[x.OverheadShared], x)
		}
	}
	for key, xs := range by {
		if len(xs) < 2 {
			t.Errorf("%s: only %s uses it; a cost nobody else pays is not shared", key, xs[0].ID)
		}
		for _, x := range xs {
			if x.Overhead == nil || *x.Overhead != *xs[0].Overhead || *x.Overhead == 0 {
				t.Errorf("%s: %s declares %v, %s declares %v", key, x.ID, x.Overhead, xs[0].ID, xs[0].Overhead)
			}
		}
	}
	var names []string
	for _, x := range by[SharedMCPToolDefs] {
		names = append(names, x.Names...)
	}
	sort.Strings(names)
	want := []string{"hook_command_filter", "hook_delta_reread", "hook_mcp_trim", "hook_output_dedup", "hook_output_preview", "hook_read_outline", "hook_search_group", "output_trimmer"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("%s is shared by %v, want %v", SharedMCPToolDefs, names, want)
	}
}

// W8 (ccusage) reads usage logs after a session ends; nothing of it reaches the agent, so it has no apply method and
// no checkpoint. Every other entry says how and when it acts.
var actsOnNothing = map[string]string{
	"W8":  "reads logs after the session; applies nothing",
	"W11": "excluded (rule 7)", "W12": "excluded (rule 7)",
	"W13": "an API feature outside a coding-agent session", "W14": "an API feature outside a coding-agent session",
	"W15": "an API feature outside a coding-agent session", "W16": "a one-shot prompt tool",
	"W17": "a retrieval pipeline step", "W18": "another agent framework", "W19": "another gateway",
	"W20": "self-hosted inference only", "W21": "a beta for one older model", "W23": "excluded",
	"W24": "measurement only; applies nothing",
}

func TestEveryEntryDeclaresHowAndWhenItActs(t *testing.T) {
	validApply := map[ApplyMethod]bool{ApplyHook: true, ApplySetting: true, ApplySubagentFile: true, ApplyContextText: true, ApplyWrappedTool: true, ApplyGateway: true}
	validCP := map[Checkpoint]bool{CheckpointSessionStart: true, CheckpointPromptSubmit: true, CheckpointPreCompaction: true,
		CheckpointSubagentSpawn: true, CheckpointToolCall: true, CheckpointModelSwitch: true}
	for _, x := range registry {
		if _, exempt := actsOnNothing[x.ID]; exempt {
			if len(x.Apply) > 0 || len(x.Checkpoints) > 0 {
				t.Errorf("%s is listed as acting on nothing but declares %v at %v", x.ID, x.Apply, x.Checkpoints)
			}
			continue
		}
		if len(x.Apply) == 0 {
			t.Errorf("%s: no apply method", x.ID)
		}
		if len(x.Checkpoints) == 0 {
			t.Errorf("%s: no checkpoint", x.ID)
		}
		seenA, seenC := map[ApplyMethod]bool{}, map[Checkpoint]bool{}
		for _, a := range x.Apply {
			if !validApply[a] || seenA[a] {
				t.Errorf("%s: apply method %q is unknown or repeated", x.ID, a)
			}
			seenA[a] = true
		}
		for _, c := range x.Checkpoints {
			if !validCP[c] || seenC[c] {
				t.Errorf("%s: checkpoint %q is unknown or repeated", x.ID, c)
			}
			seenC[c] = true
		}
		// The apply methods agree with the facts the entry already records.
		if x.Gateway && !seenA[ApplyGateway] {
			t.Errorf("%s: needs the gateway but does not apply through it", x.ID)
		}
		if len(x.HookNeeds) > 0 && !seenA[ApplyHook] {
			t.Errorf("%s: needs hook capabilities but does not apply through a hook", x.ID)
		}
		if x.Route == RouteWrap && !seenA[ApplyWrappedTool] {
			t.Errorf("%s: a wrapped tool that does not apply as one", x.ID)
		}
		// A tool rewrite happens at a tool call; init derives it from HookNeeds.
		if len(x.HookNeeds) > 0 && !seenC[CheckpointToolCall] {
			t.Errorf("%s: needs %v but has no tool_call checkpoint", x.ID, x.HookNeeds)
		}
		seenG := map[string]bool{}
		for _, g := range x.Guardrails {
			if g == "" || seenG[g] {
				t.Errorf("%s: guardrail %q is empty or repeated", x.ID, g)
			}
			seenG[g] = true
		}
	}
}

var versionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func TestAgentSupportIsWellFormed(t *testing.T) {
	validAgent := map[string]bool{AgentClaudeCode: true, AgentCodex: true, AgentCursor: true, AgentGemini: true, AgentOpenCode: true}
	validStatus := map[SupportStatus]bool{SupportTested: true, SupportDocumented: true, SupportNone: true}
	for _, x := range registry {
		if !x.Status.Selectable() && len(x.Agents) > 0 {
			t.Errorf("%s is %s, so nothing runs it on any agent, but it lists %v", x.ID, x.Status, x.Agents)
		}
		if x.Status.Selectable() && len(x.Agents) == 0 {
			t.Errorf("%s can be turned on but names no agent", x.ID)
		}
		for _, a := range x.Agents {
			if !validAgent[a.Agent] || !validStatus[a.Status] {
				t.Errorf("%s: agent %q or status %q is unknown", x.ID, a.Agent, a.Status)
			}
			for _, v := range []string{a.MinVersion, a.MaxVersion} {
				if v != "" && !versionRE.MatchString(v) {
					t.Errorf("%s: %s version %q is not x.y.z", x.ID, a.Agent, v)
				}
			}
			// A test names the version it ran.
			if a.Status == SupportTested && (a.MinVersion == "" || a.MaxVersion == "") {
				t.Errorf("%s: tested on %s without the version that was run", x.ID, a.Agent)
			}
		}
	}
}

// Only Claude Code 2.1.319 has a recorded run (launch-3), and only the techniques launch-3 had on are tested.
func TestOnlyWhatLaunch3RanIsTested(t *testing.T) {
	want := map[string]bool{"B1": true, "B2": true, "B3": true, "B6": true, "B7": true, "B8": true, "B15": true,
		"B17": true, "B18": true, "B20": true, "C8": true}
	for _, x := range registry {
		got := false
		for _, a := range x.Agents {
			if a.Status != SupportTested {
				continue
			}
			got = true
			if a.Agent != AgentClaudeCode || a.MinVersion != "2.1.319" || a.MaxVersion != "2.1.319" {
				t.Errorf("%s: tested on %+v; the only recorded run is Claude Code 2.1.319", x.ID, a)
			}
		}
		if got != want[x.ID] {
			t.Errorf("%s: tested = %v, want %v", x.ID, got, want[x.ID])
		}
	}
}

// RTK, ZTK and hook_quiet_commands all rewrite the Bash command to shorten its output, so only one may own a Bash
// call: no two of them can be on together (plan 9.1).
func TestOnlyOneTechniqueOwnsTheBashOutputSlot(t *testing.T) {
	ctx := Context{Login: LoginSubscription, HookCaps: []string{"Bash:input"}}
	r := Check([]string{"rtk", "ztk", "hook_quiet_commands"}, ctx)
	for _, p := range [][2]string{{"W1", "W10"}, {"W1", "B15"}, {"B15", "W10"}} {
		if !hasConflict(r, p[0], p[1]) {
			t.Errorf("%s and %s must not be on together: %v", p[0], p[1], r.Reasons())
		}
	}
	for _, n := range []string{"rtk", "ztk"} {
		if got := CanAdd([]string{"hook_quiet_commands"}, n, ctx); got.OK() {
			t.Errorf("adding %s beside hook_quiet_commands was allowed", n)
		}
	}
}

func TestAgentsTextShowsVersionsAndStatus(t *testing.T) {
	x := Technique{Agents: []AgentSupport{claudeTested, openCodeRequest, {Agent: AgentCursor, MaxVersion: "1.2.3", Status: SupportNone},
		{Agent: AgentGemini, MinVersion: "1.0.0", MaxVersion: "2.0.0", Status: SupportDocumented}}}
	want := "claude_code 2.1.319: tested; opencode 2.0.0+: documented; cursor ≤1.2.3: none; gemini 1.0.0–2.0.0: documented"
	if got := x.AgentsText(); got != want {
		t.Errorf("AgentsText = %q, want %q", got, want)
	}
	if got := (Technique{}).AgentsText(); got != "—" {
		t.Errorf("no agents: %q", got)
	}
	if got := (Technique{Apply: []ApplyMethod{ApplyHook, ApplyGateway}}).ApplyText(); got != "`hook`, `gateway`" {
		t.Errorf("ApplyText = %q", got)
	}
}

func TestPriorOfLooksUpEveryNameOfTheTechnique(t *testing.T) {
	saved := priorLookup
	defer func() { priorLookup = saved }()
	priorLookup = nil
	if _, ok := PriorOf("noise_normalizer"); ok {
		t.Error("a prior was found with no priors loaded")
	}
	priorLookup = func(name string) (BenchPrior, bool) {
		if name == "model_default" {
			return BenchPrior{CostChange: -0.1, Pairs: 30, Source: "trove-data:x"}, true
		}
		return BenchPrior{}, false
	}
	for _, n := range []string{"B10", "b10", "mcp_prune", "model_default"} {
		if p, ok := PriorOf(n); !ok || p.Pairs != 30 {
			t.Errorf("PriorOf(%q) = %+v, %v; want B10's prior, found under model_default", n, p, ok)
		}
	}
	if _, ok := PriorOf("noise_normalizer"); ok {
		t.Error("noise_normalizer has no prior")
	}
}

// withEntries adds test-only entries to the registry for the length of one test.
func withEntries(t *testing.T, xs ...Technique) {
	t.Helper()
	saved := registry
	registry = append(append([]Technique{}, registry...), xs...)
	t.Cleanup(func() { registry = saved })
}

// A technique that switches mid-session must leave the cached prompt alone (rule 5), a gateway switch point needs
// the gateway and an API key (rule 3), and a technique that reads the conversation must say what it keeps (rule 7).
// Check and CanAdd refuse each case in plain English.
func TestSwitchPointAndReadsAreRefusedWhereTheRulesSayNo(t *testing.T) {
	hook := Technique{Layers: []Layer{LayerToolBoundary}, Status: StatusBuilt, Subscription: true, Origin: OriginTrove,
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointToolCall}, SwitchPoint: SwitchPerCall}
	mk := func(id string, f func(*Technique)) Technique {
		x := hook
		x.ID, x.Names = id, []string{"t_" + strings.ToLower(id)}
		f(&x)
		return x
	}
	sub := Context{Login: LoginSubscription}
	key := Context{Login: LoginAPIKey, GatewayOn: true}
	cases := []struct {
		name string
		x    Technique
		ctx  Context
		want string // "" means no refusal
	}{
		{"a per-call hook on the tool boundary", mk("C901", func(*Technique) {}), sub, ""},
		{"a per-call technique that touches the cached prompt", mk("C902", func(x *Technique) { x.Prefix = true }), sub,
			"can change the cached prompt, which may switch only at session boundaries (rule 5)"},
		{"a per-call technique at the request layer", mk("C903", func(x *Technique) { x.Layers = []Layer{LayerToolBoundary, LayerRequest} }), sub,
			"acts at the request layer"},
		{"a per-prompt technique at the config layer", mk("C904", func(x *Technique) {
			x.SwitchPoint, x.Layers, x.Checkpoints = SwitchPerPrompt, []Layer{LayerConfig}, []Checkpoint{CheckpointPromptSubmit}
		}), sub, "would switch on each prompt but acts at the config layer"},
		{"a per-prompt instruction added after the cached prompt", mk("C905", func(x *Technique) {
			x.SwitchPoint, x.Layers, x.Checkpoints = SwitchPerPrompt, []Layer{LayerInstructions}, []Checkpoint{CheckpointPromptSubmit}
		}), sub, ""},
		{"a per-prompt instruction added at session start", mk("C906", func(x *Technique) {
			x.SwitchPoint, x.Layers, x.Checkpoints = SwitchPerPrompt, []Layer{LayerInstructions}, []Checkpoint{CheckpointSessionStart, CheckpointPromptSubmit}
		}), sub, "acts at session start, which is part of the cached prompt"},
		{"a session-start technique may touch the cached prompt", mk("C907", func(x *Technique) {
			x.SwitchPoint, x.Prefix, x.Layers = SwitchSessionStart, true, []Layer{LayerRequest}
		}), key, ""},
		{"a gateway switch point on a subscription", mk("C908", func(x *Technique) {
			x.SwitchPoint, x.Layers = SwitchPerRequestGateway, []Layer{LayerRequest}
		}), sub, "never touches a subscription login"},
		{"a gateway switch point with an API key and the gateway", mk("C909", func(x *Technique) {
			x.SwitchPoint, x.Layers = SwitchPerRequestGateway, []Layer{LayerRequest}
		}), key, ""},
		{"reads the prompt and keeps a label", mk("C910", func(x *Technique) { x.Reads, x.TextKept = []Read{ReadPrompt}, TextKeptLabel }), sub, ""},
		{"reads the prompt and keeps text in the recovery store", mk("C911", func(x *Technique) { x.Reads, x.TextKept = []Read{ReadPrompt}, TextKeptRecovery }), sub, ""},
		{"reads the prompt and declares nothing", mk("C912", func(x *Technique) { x.Reads = []Read{ReadPrompt} }), sub,
			"reads the conversation text but does not declare what it keeps"},
		{"reads replies and declares something else", mk("C913", func(x *Technique) { x.Reads, x.TextKept = []Read{ReadReply}, "database" }), sub,
			"reads the conversation text but does not declare what it keeps"},
		{"reads tool output only", mk("C914", func(x *Technique) { x.Reads = []Read{ReadToolOutput} }), sub, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withEntries(t, c.x)
			for _, r := range []Result{Check([]string{c.x.ID}, c.ctx), CanAdd(nil, c.x.ID, c.ctx)} {
				got := strings.Join(r.Reasons(), " ")
				if c.want == "" && !r.OK() {
					t.Errorf("refused: %v", r.Reasons())
				}
				if c.want != "" && (r.OK() || !strings.Contains(got, c.want)) {
					t.Errorf("reasons %v; want one mentioning %q", r.Reasons(), c.want)
				}
			}
		})
	}
}

// Every entry declares a switch point, what it reads and where its idea came from, and none of them breaks the
// rules Check enforces on those fields.
func TestEveryEntryDeclaresSwitchPointReadsAndOrigin(t *testing.T) {
	validSP := map[SwitchPoint]bool{SwitchPerCall: true, SwitchPerPrompt: true, SwitchUserAction: true, SwitchSessionStart: true, SwitchPerRequestGateway: true}
	validRead := map[Read]bool{ReadToolOutput: true, ReadToolInput: true, ReadPrompt: true, ReadReply: true, ReadRepoFiles: true, ReadRequest: true}
	for _, x := range All() {
		switch {
		case x.SwitchPoint == "" && len(x.Apply) > 0:
			t.Errorf("%s acts through %v but has no switch point", x.ID, x.Apply)
		case x.SwitchPoint != "" && !validSP[x.SwitchPoint]:
			t.Errorf("%s: unknown switch point %q", x.ID, x.SwitchPoint)
		case x.SwitchPoint == SwitchPerCall && !x.hasCheckpoint(CheckpointToolCall):
			t.Errorf("%s switches per call but does not act at tool_call", x.ID)
		case x.SwitchPoint == SwitchPerPrompt && !x.hasCheckpoint(CheckpointPromptSubmit):
			t.Errorf("%s switches per prompt but does not act at prompt_submit", x.ID)
		case x.SwitchPoint == SwitchPerRequestGateway && !x.hasLayer(LayerRequest):
			t.Errorf("%s switches per gateway request but has no request layer", x.ID)
		}
		seen := map[Read]bool{}
		for _, r := range x.Reads {
			if !validRead[r] || seen[r] {
				t.Errorf("%s: read %q is unknown or listed twice", x.ID, r)
			}
			seen[r] = true
		}
		if x.TextKept != "" && !x.readsConversation() {
			t.Errorf("%s declares what it keeps of the conversation but does not read it", x.ID)
		}
		if p := x.switchProblems(); len(p) > 0 {
			t.Errorf("%s: %v", x.ID, p)
		}
		// An origin is Trove's own idea, a public page, or rows of the owner's tool survey, or Trove's own idea that
		// the survey also lists.
		o := x.Origin
		if o != OriginTrove && !strings.HasPrefix(o, OriginTrove+"; "+surveyPrefix) && !strings.HasPrefix(o, surveyPrefix) && !strings.Contains(o, "https://") {
			t.Errorf("%s: origin %q is not trove, a public page or a survey row", x.ID, o)
		}
		if x.Source != "" && !strings.Contains(x.Origin, x.Source) {
			t.Errorf("%s: origin %q does not name its source %s", x.ID, x.Origin, x.Source)
		}
	}
}

func TestSwitchPointAndReadsText(t *testing.T) {
	x := Technique{SwitchPoint: SwitchPerPrompt, Reads: []Read{ReadPrompt, ReadReply}, TextKept: TextKeptLabel}
	if got := x.SwitchPointText(); got != "`per_prompt`" {
		t.Errorf("SwitchPointText = %q", got)
	}
	if got, want := x.ReadsText(), "`prompt`, `reply` (keeps `label`)"; got != want {
		t.Errorf("ReadsText = %q, want %q", got, want)
	}
	if got := (Technique{}).SwitchPointText() + (Technique{}).ReadsText(); got != "——" {
		t.Errorf("empty texts = %q", got)
	}
}
