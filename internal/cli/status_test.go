package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/store"
)

// The words the user agrees to name every item the optimize policy names.
func TestOptimizeConsentNamesEveryItem(t *testing.T) {
	for _, p := range []autopilot.Policy{autopilot.PolicyOptimize(), autopilot.PolicyOptimizeV2()} {
		t.Run(p.Name, func(t *testing.T) { checkOptimizeConsent(t, p) })
	}
}

// The v2 consent says the armed hooks change what the model sees, how the text comes back, how each is judged and
// what they need; the v1 text has no such section.
func TestOptimizeConsentExplainsTheArmedHooks(t *testing.T) {
	v2 := optimizeConsent(autopilot.PolicyOptimizeV2())
	for _, want := range []string{"acts only when its trigger appears", "change what the model", "get it back", "costs more than it saves",
		"MCP server", "trove hooks verify"} {
		if !strings.Contains(v2, want) {
			t.Errorf("the v2 consent lacks %q:\n%s", want, v2)
		}
	}
	if v1 := optimizeConsent(autopilot.PolicyOptimize()); strings.Contains(v1, "acts only when its trigger appears") {
		t.Errorf("the v1 consent mentions armed hooks:\n%s", v1)
	}
}

func checkOptimizeConsent(t *testing.T, p autopilot.Policy) {
	t.Helper()
	for _, n := range p.Names() {
		if optimizeItems[n] == "" {
			t.Errorf("%s has no line in the consent text", n)
		}
	}
	txt := optimizeConsent(p)
	for _, n := range p.Names() {
		if !strings.Contains(txt, optimizeItems[n]) {
			t.Errorf("the consent text leaves out %s", n)
		}
	}
	for _, want := range []string{"On from your next session", "never change what is sent", "Watched in shadow first", "benchmark verdict",
		"Shadow only", "subagentPromptCacheTtl", "rolled back on its own", "plan limit", "API prices", "config.toml", "trove autopilot off"} {
		if !strings.Contains(txt, want) {
			t.Errorf("the consent text lacks %q:\n%s", want, txt)
		}
	}
}

func TestStatusShowsThePolicy(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("status"); code != 0 || !strings.Contains(h.out.String(), "optimize policy is off") {
		t.Fatalf("before agreeing: exit %d: %s%s", code, h.out, h.err)
	}
	h.run("autopilot", "on", "--yes")
	h.out.Reset()
	if code := h.run("status"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	for _, want := range []string{"Optimize policy", "hook_cold_resume", "on from the optimize policy", "Shadow only", "hook_write_to_edit", "Nothing rolled back"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, h.out)
		}
	}
	h.out.Reset()
	if code := h.run("status", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	var st troveStatusJSON
	if err := json.Unmarshal(h.out.Bytes(), &st); err != nil || st.View == nil || st.Policy != config.AutopilotPolicyOptimizeV2 {
		t.Fatalf("%v %s", err, h.out)
	}
	on := 0
	for _, it := range st.View.Items {
		if it.Group == autopilot.GroupDirect && it.State == config.AutopilotOn {
			on++
		}
	}
	if on != 3 {
		t.Errorf("%d guards on, want 3: %s", on, h.out)
	}
	// The report carries the same view.
	h.out.Reset()
	if code := h.run("report", "--no-history"); code != 0 || !strings.Contains(h.out.String(), "Optimize policy") {
		t.Errorf("report lacks the policy view: exit %d\n%s", code, h.out)
	}
}

// Setup asks the one question in plain words, and --autopilot agrees to the optimize policy.
func TestSetupOffersTheOptimizePolicy(t *testing.T) {
	h, _ := setupHarness(t, "")
	if code := h.run("setup"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if !strings.Contains(h.out.String(), "Turn on the optimize policy?") || !strings.Contains(h.out.String(), "Optimize policy not turned on") {
		t.Errorf("setup did not ask:\n%s", h.out)
	}
	h, _ = setupHarness(t, "")
	if code := h.run("setup", "--yes", "--autopilot"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	f, _ := config.LoadAutopilot(apDir(h))
	if !f.Active() || !f.IsOptimize() || f.Entries[config.OptimizerHookColdResume].State != config.AutopilotOn {
		t.Errorf("after --autopilot: %+v", f)
	}
}

// Under the optimize policy, trials are still their own yes, keep the policy, and a second `trials on` is a no-op.
func TestTrialsUnderTheOptimizePolicy(t *testing.T) {
	h := newHarness(t, nil)
	h.run("autopilot", "on", "--yes")
	if code := h.run("autopilot", "trials", "on", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	f, _ := config.LoadAutopilot(apDir(h))
	if !f.IsOptimize() || !f.HasTrials() {
		t.Fatalf("policy %s, trials %v", f.Policy, f.HasTrials())
	}
	h.out.Reset()
	if code := h.run("autopilot", "trials", "on"); code != 0 || !strings.Contains(h.out.String(), "Trials are already on") {
		t.Errorf("second trials on: exit %d: %s", code, h.out)
	}
	h.run("autopilot", "trials", "off")
	f, _ = config.LoadAutopilot(apDir(h))
	if !f.IsOptimize() || f.HasTrials() {
		t.Errorf("after trials off: policy %s, trials %v", f.Policy, f.HasTrials())
	}
}

// Once a hook has held out calls, `trove status` lists its per-call numbers, in text and in --json, whatever the
// policy.
func TestStatusShowsPerCallNumbers(t *testing.T) {
	h := newHarness(t, nil)
	dir := h.app.Getenv("TROVE_DATA_DIR")
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := db.Exec(`INSERT INTO hook_events(ts, session_key, hook, kind, bytes, tokens, label) VALUES(?, ?, 'hook_output_preview', 'held_out', 4000, 1000, 'fix')`,
			now.Add(-time.Duration(i+2)*time.Hour).UnixMilli(), fmt.Sprintf("c-s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	if code := h.run("status"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	for _, want := range []string{"Per-call results, last 14 days", "hook_output_preview: acted 0 times, held out 0", "3 more wait for their session to end", "Need more data"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, h.out)
		}
	}
	h.out.Reset()
	if code := h.run("status", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	var st troveStatusJSON
	if err := json.Unmarshal(h.out.Bytes(), &st); err != nil || len(st.PerCall) != 1 || st.PerCall[0].Pending != 3 ||
		st.PerCall[0].FetchedBack.Label != measure.Measured {
		t.Fatalf("%v %s", err, h.out)
	}
}
