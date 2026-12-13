package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/hookcaps"
	"github.com/usetrove/trove/internal/hooks"
)

// shippedVersion is a Claude Code version Trove ships results for, and the tools they cover.
func shippedVersion(t *testing.T) (string, []string) {
	t.Helper()
	k := hookcaps.LoadKnown()
	if len(k.Known) == 0 {
		t.Fatal("no shipped results")
	}
	v := k.Known[0].AgentVersion
	var tools []string
	for _, e := range hookcaps.Shipped("claude", v) {
		tools = append(tools, e.Tool)
	}
	return v, tools
}

// withClaude is a harness whose `claude --version` prints version.
func withClaude(t *testing.T, version string) (*harness, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake claude is a shell script")
	}
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+version+" (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, nil)
	h.app.LookPath = func(name string) (string, error) {
		if name == "claude" {
			return bin, nil
		}
		return "", os.ErrNotExist
	}
	return h, h.app.Getenv("TROVE_DATA_DIR")
}

func TestApplyShippedByVersion(t *testing.T) {
	v, tools := shippedVersion(t)
	cases := []struct {
		name    string
		version string
		covered int
	}{
		{"a listed version is covered", v, len(tools)},
		{"an unlisted version gets nothing and stays in shadow", v + ".9", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			_, covered, err := applyShippedFor(dir, c.version)
			if err != nil || len(covered) != c.covered {
				t.Fatalf("covered %v, err %v", covered, err)
			}
			caps := hooks.LoadCapabilities(dir)
			for _, tool := range tools {
				if got := caps.Supports("claude", tool, hookcaps.RewriteInput); got != (c.covered > 0) {
					t.Errorf("%s input supported = %v", tool, got)
				}
			}
		})
	}
}

// On a listed version `trove hooks verify` tests only what the shipped results leave out; with nothing left it says
// no test is needed and prepares nothing.
func TestHooksVerifySkipsShippedTools(t *testing.T) {
	v, tools := shippedVersion(t)
	h, dir := withClaude(t, v)
	if code := h.run("hooks", "verify", "--tools", strings.Join(tools, ","), "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	var rep verifyReport
	if err := json.Unmarshal(h.out.Bytes(), &rep); err != nil || rep.Armed == nil {
		t.Fatalf("--tools asks for exactly those tools, shipped or not: %v %s", err, h.out)
	}

	h, dir = withClaude(t, v)
	// Only the shipped tools are in the default list here, so nothing is left to test.
	if code := h.run("hooks", "verify", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	rep = verifyReport{}
	if err := json.Unmarshal(h.out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	all := map[string]bool{}
	for _, tool := range tools {
		all[tool] = true
	}
	defaultsCovered := true
	if rep.Armed != nil {
		defaultsCovered = false
		for _, tool := range rep.Armed.Tools {
			if all[tool] {
				t.Errorf("%s is covered by the shipped results and must not be tested again", tool)
			}
		}
	}
	if defaultsCovered && (len(rep.Notes) == 0 || !strings.Contains(rep.Notes[0], "need no test")) {
		t.Fatalf("notes = %v", rep.Notes)
	}
	if !hooks.LoadCapabilities(dir).Supports("claude", tools[0], hookcaps.RewriteInput) {
		t.Fatal("the shipped results must be stored")
	}

	h, _ = withClaude(t, v+".9")
	if code := h.run("hooks", "verify", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	rep = verifyReport{}
	if err := json.Unmarshal(h.out.Bytes(), &rep); err != nil || rep.Armed == nil || len(rep.Armed.Tools) == 0 {
		t.Fatalf("an unlisted version must be tested as before: %v %s", err, h.out)
	}
}

func TestSetupReportsTheShippedHookTest(t *testing.T) {
	v, tools := shippedVersion(t)
	for _, c := range []struct {
		version string
		listed  bool
	}{{v, true}, {v + ".9", false}} {
		h, dir := withClaude(t, c.version)
		home, _ := h.app.HomeDir()
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		if code := h.run("setup", "--json"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.err)
		}
		var rep setupReport
		if err := json.Unmarshal(h.out.Bytes(), &rep); err != nil {
			t.Fatalf("%v: %s", err, h.out)
		}
		if rep.HookTest == nil || rep.HookTest.ClaudeVersion != c.version || rep.HookTest.Listed != c.listed {
			t.Fatalf("%s: hook_test = %+v", c.version, rep.HookTest)
		}
		if got := hooks.LoadCapabilities(dir).Supports("claude", tools[0], hookcaps.RewriteInput); got != c.listed {
			t.Fatalf("%s: stored as tested = %v", c.version, got)
		}
	}
}

// When Claude Code is updated, the plugin resets the record to documentation only, then applies what Trove ships
// for the new version: a listed version stays tested, an unlisted one goes back to shadow.
func TestPluginUpdateAppliesShippedResults(t *testing.T) {
	v, tools := shippedVersion(t)
	for _, c := range []struct {
		version string
		listed  bool
		say     string
	}{{v, true, "ships hook test results"}, {v + ".9", false, "back in shadow mode"}} {
		h, dir := withClaude(t, c.version)
		old := hooks.Capabilities{V: hookcaps.Version, Entries: []hooks.Capability{{Agent: "claude", AgentVersion: "1.0.0", Tool: tools[0],
			InputRewrite: hookcaps.Yes, OutputRewrite: hookcaps.Yes, Method: "live", Evidence: "e", ProbedAt: "2026-01-01T00:00:00Z"}}}
		if err := hooks.SaveCapabilities(dir, old); err != nil {
			t.Fatal(err)
		}
		st := pluginState{ClaudeVersion: "1.0.0"}
		msg := pluginCapabilityCheck(h.app, dir, &st)
		if !strings.Contains(msg, c.say) || st.ClaudeVersion != c.version {
			t.Fatalf("%s: message %q, state %q", c.version, msg, st.ClaudeVersion)
		}
		if got := hooks.LoadCapabilities(dir).Supports("claude", tools[0], hookcaps.RewriteInput); got != c.listed {
			t.Fatalf("%s: %s input supported = %v", c.version, tools[0], got)
		}
	}
}
