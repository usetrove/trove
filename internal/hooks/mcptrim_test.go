package hooks

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/recovery"
)

const rwMCPTrim = config.OptimizerHookMCPTrim

var mcpTrimNoteRe = regexp.MustCompile(`^\[Trove: trimmed a large MCP output \(accessibility tree, .*; full output: trove_fetch_full output_id=([0-9a-f]{16})\]$`)

// pageSnapshot is a made-up browser page snapshot: a list of 60 similar results, a hidden dialog and one button.
func pageSnapshot() string {
	var b strings.Builder
	b.WriteString("- main [ref=e1]:\n  - generic [ref=e2] [hidden]:\n    - dialog \"Newsletter\" [ref=e3]\n  - list \"Results\" [ref=e4]:\n")
	for i := 0; i < 60; i++ {
		b.WriteString("    - listitem [ref=e5]:\n      - link \"A result title that takes up some room\" [ref=e6] [cursor=pointer]:\n        - /url: /r\n")
	}
	b.WriteString("  - button \"Next page\" [ref=e7]\n")
	return b.String()
}

// mcpText is an MCP result as a list of text blocks under "content", the shape the hooks replace.
func mcpText(s string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": s}}}
}

// On, with the MCP probe passed: the page is trimmed in the result's own shape, the whole page is stored first, and a
// fetch-back is charged to the hook.
func TestAPageSnapshotIsTrimmedAndItsFetchIsCharged(t *testing.T) {
	r := searchRig(t, map[string]string{rwMCPTrim: "on"}, Capability{Tool: "mcp", OutputRewrite: CapYes})
	page := pageSnapshot()
	out, code := r.mcp("mcp__playwright__browser_snapshot", mcpText(page))
	if code != 0 || out == "" {
		t.Fatalf("no rewrite: code %d; log: %s", code, r.hookLog())
	}
	var resp struct {
		Content []struct{ Type, Text string } `json:"content"`
	}
	if err := json.Unmarshal(parseOut(t, out).H.Output, &resp); err != nil || len(resp.Content) != 1 || resp.Content[0].Type != "text" {
		t.Fatalf("not the result's own shape: %s (%v)", parseOut(t, out).H.Output, err)
	}
	text := resp.Content[0].Text
	note, _, _ := strings.Cut(text, "\n")
	m := mcpTrimNoteRe.FindStringSubmatch(note)
	if m == nil || strings.Contains(text, "Newsletter") || !strings.Contains(text, `button "Next page"`) || !strings.Contains(text, "[… 56 more similar listitem items") {
		t.Fatalf("not trimmed as expected:\n%s", text)
	}
	rec, err := recovery.Open(filepath.Join(r.dir, "recovery"), recovery.Options{MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := rec.Get(m[1], 1, 1<<20); err != nil || strings.TrimRight(got, "\n") != strings.TrimRight(page, "\n") {
		t.Fatalf("the whole page must be fetchable before the trimmed one is sent: %v", err)
	}
	r.fetch(m[1])
	got := strings.Join(kinds(r.events()), ",")
	if !strings.Contains(got, KindRewritten) || !strings.Contains(got, KindFetchedBack) {
		t.Fatalf("events = %s", got)
	}
}

// Without a probe result for MCP tools, "on" only estimates: nothing reaches the agent changed.
func TestAPageSnapshotStaysInShadowUntilTheProbe(t *testing.T) {
	r := searchRig(t, map[string]string{rwMCPTrim: "on"})
	if out, _ := r.mcp("mcp__playwright__browser_snapshot", mcpText(pageSnapshot())); out != "" {
		t.Fatalf("must not rewrite before the probe: %q", out)
	}
	if got := strings.Join(kinds(r.events()), ","); !strings.Contains(got, KindWouldRewrite) {
		t.Fatalf("events = %s", got)
	}
}

// A tool outside optimize.mcp_trim_tools is left to the other optimizers.
func TestAnMCPToolOutsideThePatternsIsNotTrimmed(t *testing.T) {
	r := searchRig(t, map[string]string{rwMCPTrim: "on"}, Capability{Tool: "mcp", OutputRewrite: CapYes})
	if out, _ := r.mcp("mcp__notes__read_page", mcpText(pageSnapshot())); out != "" {
		t.Fatalf("trimmed a tool outside the patterns: %q", out)
	}
}
