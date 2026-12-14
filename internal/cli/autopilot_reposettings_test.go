package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// The repo settings policy is its own yes: it needs Autopilot on and a prompt (or --yes), and agreeing writes
// nothing outside ~/.trove.
func TestRepoSettingsPolicyNeedsItsOwnYes(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("autopilot", "repo-settings", "on", "--yes"); code != 1 || !strings.Contains(h.err.String(), "trove autopilot on") {
		t.Fatalf("repo-settings while Autopilot is off: exit %d, stderr %q", code, h.err)
	}
	onLossless(t, h)
	h.out.Reset()
	if code := h.run("autopilot", "repo-settings", "on"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	for _, want := range []string{".claude/settings.local.json", "promptCacheTtl", "API key only", "never changes a value you or your organization set",
		"only where git already ignores it", "no other agent session is open", "trove status", "trove autopilot repo-settings off", "Nothing was changed"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("the consent or the refusal lacks %q:\n%s", want, h.out)
		}
	}
	if f, _ := config.LoadAutopilot(apDir(h)); f.RepoSettingsPolicy != "" {
		t.Fatal("agreed with nobody saying yes")
	}
	h.err.Reset()
	if code := h.run("autopilot", "repo-settings", "on", "--json"); code != 1 || !strings.Contains(h.err.String(), "--yes") {
		t.Fatalf("--json without --yes: exit %d, stderr %q", code, h.err)
	}
	h.out.Reset()
	if code := h.run("autopilot", "repo-settings", "on", "--yes"); code != 0 || !strings.Contains(h.out.String(), "repo settings policy is on") {
		t.Fatalf("exit %d: %s", code, h.out)
	}
	if f, _ := config.LoadAutopilot(apDir(h)); !f.RepoSettingsActive() || f.SettingsPolicy != "" {
		t.Fatalf("policies %q %q", f.RepoSettingsPolicy, f.SettingsPolicy)
	}
	h.out.Reset()
	if code := h.run("status", "--json"); code != 0 {
		t.Fatalf("status: exit %d: %s", code, h.err)
	}
	var st troveStatusJSON
	if err := json.Unmarshal(h.out.Bytes(), &st); err != nil {
		t.Fatalf("%v: %s", err, h.out)
	}
	if st.RepoSettings == nil || st.RepoSettings.Policy != config.AutopilotRepoSettingsPolicy {
		t.Fatalf("status %+v", st.RepoSettings)
	}
	h.out.Reset()
	if code := h.run("autopilot", "repo-settings", "off"); code != 0 || !strings.Contains(h.out.String(), "repo settings policy is off") {
		t.Fatalf("exit %d: %s", code, h.out)
	}
	if f, _ := config.LoadAutopilot(apDir(h)); f.RepoSettingsActive() {
		t.Fatal("still on after off")
	}
}

// trove status shows what was set in this repo and why, and the ids that undo every change.
func TestStatusShowsRepoSettings(t *testing.T) {
	h := newHarness(t, nil)
	onLossless(t, h)
	dir := apDir(h)
	f, _ := config.LoadAutopilot(dir)
	f.RepoSettingsPolicy = config.AutopilotRepoSettingsPolicy
	f.Repos = map[string]config.AutopilotRepo{"elsewhere": {Items: map[string]config.AutopilotSetting{
		"repo_cache_ttl": {AutopilotEntry: config.AutopilotEntry{State: config.AutopilotOn, Reason: "set promptCacheTtl=1h"}, FixID: "rttl-abc", Keys: []string{"promptCacheTtl"}},
	}}}
	if err := config.SaveAutopilot(dir, f); err != nil {
		t.Fatal(err)
	}
	h.out.Reset()
	if code := h.run("status"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	for _, want := range []string{"Repo settings policy: on (repo-settings-v1)", "This repo: nothing judged yet", "1 other repo(s)", "trove undo rttl-abc"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, h.out)
		}
	}
}
