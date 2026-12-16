package technique_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/experiment"
	"github.com/usetrove/trove/internal/external"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/mcp"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/notify"
	"github.com/usetrove/trove/internal/optimize"
	"github.com/usetrove/trove/internal/optimize/suggest"
	"github.com/usetrove/trove/internal/settings"
	"github.com/usetrove/trove/internal/technique"
)

// implemented lists every name that exists in the code today, from the code itself.
func implemented(t *testing.T) map[string]string {
	t.Helper()
	known := map[string]string{}
	add := func(src string, names ...string) {
		for _, n := range names {
			known[n] = src
		}
	}
	add("internal/optimize", optimize.PipelineNames...)
	add("internal/optimize (gateway)", optimize.GatewayNames...)
	add("internal/hooks", hooks.OptimizerNames...)
	add("internal/fixer", fixer.MCPPrune, fixer.ContextSlim, fixer.ContextSlimGeneric, fixer.CacheBreaker, fixer.ModelDefault, fixer.CacheTTLMain, fixer.CacheTTLSubagents, fixer.SettingsCheck, fixer.TaskScout, fixer.TaskCascade, fixer.TaskRoutine, fixer.TaskExplore, fixer.RetypedCommand, fixer.MCPSnippet)
	add("internal/optimize/suggest", suggest.KindCacheTTL)
	add("internal/mcp", mcp.RunSummaryName)
	add("internal/notify", notify.Kinds...)
	add("internal/fixer (suggestion)", fixer.ContextTidy)
	add("internal/autopilot (repo settings)", autopilot.RepoItemNames()...)
	ms, err := external.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		add("internal/external", m.Name)
	}
	cat, err := settings.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range cat.Files {
		for _, s := range f.Settings {
			add("internal/settings catalog", s.Key)
		}
	}
	// Names for things that are commands or controllers, not optimizers: checked by the tests in their packages.
	add("command", "autopilot", "trove_mcp", "settings")
	return known
}

// A technique that is built, partly built or wrapped must be real; one that is
// still a candidate, a reference or excluded must not already exist under that
// name, because then its status is out of date.
func TestEveryNameMatchesTheCode(t *testing.T) {
	known := implemented(t)
	for _, x := range technique.All() {
		for _, n := range x.Names {
			_, found := known[n]
			switch x.Status {
			case technique.StatusBuilt, technique.StatusPartial, technique.StatusWrapped:
				if !found {
					t.Errorf("%s (%s) is %s but nothing in the code is called %q", x.ID, x.Title, x.Status, n)
				}
			case technique.StatusCandidate:
				if found {
					t.Errorf("%s is a candidate but %q already exists in %s: update its status", x.ID, n, known[n])
				}
			}
		}
	}
}

// Every optimizer the pipeline and the hooks know is in the registry, so none can
// be turned on without its conflicts and overhead being on record.
func TestEveryOptimizerIsRegistered(t *testing.T) {
	for _, n := range append(append(append([]string{}, optimize.PipelineNames...), optimize.GatewayNames...), hooks.OptimizerNames...) {
		if _, ok := technique.Get(n); !ok {
			t.Errorf("optimizer %q is not in the technique registry", n)
		}
	}
	for _, k := range []string{fixer.MCPPrune, fixer.ContextSlim, fixer.ContextSlimGeneric, fixer.CacheBreaker, fixer.ModelDefault, fixer.SettingsCheck, fixer.RetypedCommand, fixer.MCPSnippet} {
		if _, ok := technique.Get(k); !ok {
			t.Errorf("fix kind %q is not in the technique registry", k)
		}
	}
	ms, err := external.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if _, ok := technique.Get(m.Name); !ok {
			t.Errorf("wrapped tool %q is not in the technique registry", m.Name)
		}
	}
}

// Autopilot may only promote what the registry marks as automatic.
func TestAutopilotEligibilityComesFromTheRegistry(t *testing.T) {
	for _, n := range autopilot.DefaultPolicy().Eligible {
		x, ok := technique.Get(n)
		if !ok || !x.Auto {
			t.Errorf("Autopilot may promote %q but the registry does not mark it automatic (found: %v)", n, ok)
		}
	}
	// And the other way: nothing is marked automatic that Autopilot would not promote, so the two lists agree.
	elig := map[string]bool{}
	for _, n := range autopilot.DefaultPolicy().Eligible {
		elig[n] = true
	}
	for _, x := range technique.All() {
		if !x.Auto {
			continue
		}
		for _, n := range x.Names {
			if !elig[n] {
				t.Errorf("%s (%s) is marked automatic but is not in Autopilot's eligible list", x.ID, n)
			}
		}
	}
}

// The tables in docs/techniques.md and the registry list the same IDs.
func TestRegistryMatchesTheDocument(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "techniques.md"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\| ([BCW][0-9]+) \|`)
	inDoc := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		inDoc[m[1]] = true
	}
	inCode := map[string]bool{}
	for _, x := range technique.All() {
		inCode[x.ID] = true
	}
	var missing, extra []string
	for id := range inCode {
		if !inDoc[id] {
			missing = append(missing, id)
		}
	}
	for id := range inDoc {
		if !inCode[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("in the registry but not in docs/techniques.md: %v", missing)
	}
	if len(extra) > 0 {
		t.Errorf("in docs/techniques.md but not in the registry: %v", extra)
	}
}

// The registry's hook capability needs must agree with what the hooks really do: an optimizer that
// rewrites a tool's input needs an input capability, one that rewrites output needs an output
// capability, and one that rewrites nothing (denies a read, or only advises) needs none.
func TestHookNeedsMatchWhatTheHooksRewrite(t *testing.T) {
	for _, n := range hooks.OptimizerNames {
		x, ok := technique.Get(n)
		if !ok {
			t.Errorf("%s is not in the registry", n)
			continue
		}
		kind := hooks.RewriteKindOf(n)
		var kinds []string
		for _, need := range x.HookNeeds {
			_, k, _ := strings.Cut(need, ":")
			kinds = append(kinds, k)
		}
		switch {
		case kind == "" && len(kinds) > 0:
			t.Errorf("%s rewrites nothing but the registry says it needs %v", n, x.HookNeeds)
		case kind != "" && len(kinds) == 0:
			t.Errorf("%s does a %s rewrite but the registry lists no hook capability for it", n, kind)
		}
		for _, k := range kinds {
			if k != kind {
				t.Errorf("%s: the hooks do a %q rewrite but the registry needs a %q capability", n, kind, k)
			}
		}
	}
}

// hookEventsByHandler reads the plugin's hooks.json: for each `trove hook` handler, the agent events that run it.
func hookEventsByHandler(t *testing.T) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "plugin", "trove", "hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for event, groups := range f.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				_, handler, ok := strings.Cut(h.Command, " hook ")
				if !ok {
					continue
				}
				handler = strings.Fields(handler)[0]
				out[handler] = append(out[handler], event)
			}
		}
	}
	return out
}

func checkpointSet(cps []technique.Checkpoint) string {
	var s []string
	for _, c := range cps {
		s = append(s, string(c))
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}

// A hook optimizer's checkpoints are the agent events that run the handlers it acts through: the registry says
// where each one acts, internal/hooks says through which handler, and the plugin's hooks.json says on which event.
func TestCheckpointsMatchTheHookEventsEachOptimizerIsWiredTo(t *testing.T) {
	wired := hookEventsByHandler(t)
	for _, n := range hooks.OptimizerNames {
		x, ok := technique.Get(n)
		if !ok {
			t.Errorf("%s is not in the registry", n)
			continue
		}
		var derived []technique.Checkpoint
		seen := map[technique.Checkpoint]bool{}
		for _, h := range hooks.HandlersOf(n) {
			events := wired[h]
			if len(events) == 0 {
				t.Errorf("%s acts through %s, which the plugin's hooks.json does not register", n, h)
			}
			for _, e := range events {
				cp, ok := technique.CheckpointOfHookEvent(e)
				if !ok {
					t.Errorf("%s: handler %s runs on %s, which is not a checkpoint", n, h, e)
					continue
				}
				if !seen[cp] {
					seen[cp] = true
					derived = append(derived, cp)
				}
			}
		}
		if got, want := checkpointSet(x.Checkpoints), checkpointSet(derived); got != want {
			t.Errorf("%s (%s): the registry says it acts at %s, but its handlers are wired to %s", x.ID, n, got, want)
		}
	}
}

// Each technique's guardrails are exactly the rules that can roll it back: the session rules for what the gateway pins
// (the pipeline's optimizers and third-party tools), net_cost for a third-party tool, and the rules internal/measure
// keeps for a hook optimizer.
func TestGuardrailsMatchTheRollbackRules(t *testing.T) {
	known := map[string]bool{}
	for _, r := range measure.RuleNames() {
		known[r] = true
	}
	pipeline := map[string]bool{}
	for _, n := range optimize.PipelineNames {
		pipeline[n] = true
	}
	for _, x := range technique.All() {
		want := map[string]bool{}
		for _, n := range x.Names {
			if pipeline[n] {
				for _, r := range measure.SessionRules {
					want[r] = true
				}
			}
			for _, r := range measure.OptimizerRules(n) {
				want[r] = true
			}
		}
		if x.Status == technique.StatusWrapped {
			for _, r := range append([]string{measure.RuleNetCost}, measure.SessionRules...) {
				want[r] = true
			}
		}
		got := map[string]bool{}
		for _, g := range x.Guardrails {
			got[g] = true
			if !known[g] {
				t.Errorf("%s: guardrail %q is not a rule internal/measure records", x.ID, g)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: guardrails %v, want %v", x.ID, keys(got), keys(want))
		}
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PriorOf returns what the shipped priors hold for each of a technique's names, and every shipped prior belongs to a
// technique.
func TestPriorOfReadsTheShippedPriors(t *testing.T) {
	ps := experiment.DefaultPriors()
	for name, p := range ps.Optimizers {
		x, ok := technique.Get(name)
		if !ok {
			t.Errorf("priors.toml has a prior for %q, which is not in the registry", name)
			continue
		}
		got, ok := technique.PriorOf(x.ID)
		if !ok || got != technique.BenchPrior(p) {
			t.Errorf("PriorOf(%s) = %+v, %v; priors.toml has %+v under %q", x.ID, got, ok, p, name)
		}
	}
	for _, x := range technique.All() {
		_, has := technique.PriorOf(x.ID)
		inFile := false
		for _, n := range x.Names {
			_, f := ps.Optimizers[n]
			inFile = inFile || f
		}
		if has != inFile {
			t.Errorf("%s: PriorOf found a prior = %v, priors.toml has one = %v", x.ID, has, inFile)
		}
	}
}

// docRowRE matches a table row of docs/techniques.md and captures its ID.
var docRowRE = regexp.MustCompile(`^\| ([BCW][0-9]+) \|`)

// Every row of the tables in docs/techniques.md ends with the registry's agents, apply methods, checkpoints,
// guardrails, switch point, reads and origin, in that order, so the document cannot drift from the code.
func TestDocumentShowsTheRegistryColumns(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "techniques.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		m := docRowRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		x, ok := technique.Get(m[1])
		if !ok {
			continue // TestRegistryMatchesTheDocument reports it
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimSpace(line), "|"), "|")
		if len(cells) < 8 {
			t.Errorf("%s: row has too few cells", x.ID)
			continue
		}
		last := cells[len(cells)-7:]
		want := []string{x.AgentsText(), x.ApplyText(), x.CheckpointsText(), x.GuardrailsText(), x.SwitchPointText(), x.ReadsText(), x.Origin}
		for i, col := range []string{"Agents", "Apply", "Checkpoint", "Guardrails", "Switch", "Reads", "Origin"} {
			if got := strings.TrimSpace(last[i]); got != want[i] {
				t.Errorf("%s: %s column is %q, the registry says %q", x.ID, col, got, want[i])
			}
		}
	}
}
