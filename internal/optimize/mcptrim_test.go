package optimize

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// mcpCase is one fixture in testdata/mcptrim: the first line is the tool name, the rest is the text the MCP tool
// returned. The fixtures are made up (internal/optimize/testdata/mcptrim, generated once by a script that is not
// kept) but shaped like browser page snapshots and JSON accessibility trees.
type mcpCase struct{ name, tool, output string }

func mcpCases(t *testing.T) []mcpCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "mcptrim", "*.in"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	var out []mcpCase
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // test fixture
		if err != nil {
			t.Fatal(err)
		}
		tool, rest, _ := strings.Cut(string(b), "\n")
		out = append(out, mcpCase{name: strings.TrimSuffix(filepath.Base(p), ".in"), tool: tool, output: rest})
	}
	return out
}

func runMCPTrim(tool, text string, s Session) (string, Report) {
	res, rep := MCPTrim{}.TransformOutput(context.Background(), ToolCall{Name: tool, Input: json.RawMessage(`{}`)}, ToolOutput{Parts: []Part{{Text: text}}}, s)
	return res.Parts[0].Text, rep
}

// The golden files hold what the agent sees for each fixture; "(unchanged)" when the trim leaves it alone.
// Regenerate with UPDATE_GOLDEN=1 after reviewing the change.
func TestMCPTrimGolden(t *testing.T) {
	for _, c := range mcpCases(t) {
		t.Run(c.name, func(t *testing.T) {
			got, _ := runMCPTrim(c.tool, c.output, Session{})
			if got == c.output {
				got = "(unchanged)\n"
			} else {
				got += "\n"
			}
			if strings.HasSuffix(c.name, "_unchanged") != (got == "(unchanged)\n") {
				t.Errorf("fixture name and result disagree on whether it is trimmed")
			}
			path := filepath.Join("testdata", "mcptrim", c.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path) //nolint:gosec // test fixture
			if err != nil {
				t.Fatalf("%v (run with UPDATE_GOLDEN=1 to create it)", err)
			}
			if got != string(want) {
				t.Errorf("output changed; review it, then run with UPDATE_GOLDEN=1\n--- got\n%s", got)
			}
		})
	}
}

// For every fixture the trim changes: the note comes first and names the stored original, the original is handed over
// to be stored, the result is at least a quarter smaller, and a trimmed JSON document still parses.
func TestMCPTrimInvariants(t *testing.T) {
	for _, c := range mcpCases(t) {
		got, rep := runMCPTrim(c.tool, c.output, Session{})
		if got == c.output {
			continue
		}
		note, body, _ := strings.Cut(got, "\n")
		ids := MCPTrimIDs(note)
		if len(ids) != 1 || ids[0] != recoveryID(c.output) {
			t.Errorf("%s: note %q does not name the original", c.name, note)
		}
		if len(rep.Originals) != 1 || rep.Originals[0] != c.output {
			t.Errorf("%s: the original is not handed over to be stored", c.name)
		}
		if len(got)*100 > len(c.output)*(100-mcpTrimMinSavePercent) {
			t.Errorf("%s: %d of %d bytes", c.name, len(got), len(c.output))
		}
		if strings.HasPrefix(c.name, "json_") && !json.Valid([]byte(body)) {
			t.Errorf("%s: the trimmed document is not valid JSON", c.name)
		}
	}
}

// What the agent needs from a page must survive: a unique node between long runs, the page's own lines around the
// snapshot, and the first and last of every collapsed run.
func TestMCPTrimKeepsWhatMatters(t *testing.T) {
	var page, ax string
	for _, c := range mcpCases(t) {
		switch c.name {
		case "tree_search_results":
			page, _ = runMCPTrim(c.tool, c.output, Session{})
		case "json_ax_nodes":
			ax, _ = runMCPTrim(c.tool, c.output, Session{})
		}
	}
	for _, want := range []string{
		`button "Load more results"`, "- Page URL: https://shop.example.test/search?q=lamp", "```yaml",
		`link "Desk lamp model 1, brushed steel"`, `link "Desk lamp model 3, brushed steel"`, `link "Desk lamp model 40, brushed steel"`,
		`heading "Results for lamp"`, "[… 36 more similar listitem items", `link "Example Shop home"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page snapshot lost %q", want)
		}
	}
	for _, gone := range []string{"Cookie preferences", "spinner", `link "Desk lamp model 20,`} {
		if strings.Contains(page, gone) {
			t.Errorf("page snapshot kept %q", gone)
		}
	}
	if !strings.Contains(ax, `"Checkout"`) || !strings.Contains(ax, "Item <1> & more") {
		t.Errorf("JSON tree lost the unique node or changed a string's escaping")
	}
}

func TestMCPTrimScope(t *testing.T) {
	var big string
	for _, c := range mcpCases(t) {
		if c.name == "tree_search_results" {
			big = c.output
		}
	}
	cases := []struct {
		name, tool string
		s          Session
		isErr      bool
		want       bool
	}{
		{"a default browser tool", "mcp__playwright__browser_snapshot", Session{}, false, true},
		{"a plugin-bundled browser server", "mcp__plugin_playwright_playwright__browser_snapshot", Session{}, false, true},
		{"an MCP tool outside the patterns", "mcp__github__get_file", Session{}, false, false},
		{"a pattern the user added", "mcp__github__get_file", Session{MCPTrimTools: []string{"mcp__github__*"}}, false, true},
		{"an empty list trims nothing", "mcp__playwright__browser_snapshot", Session{MCPTrimTools: []string{}}, false, false},
		{"Trove's own tool", "mcp__trove__trove_fetch_full", Session{MCPTrimTools: []string{"mcp__*"}}, false, false},
		{"a built-in tool", "WebFetch", Session{MCPTrimTools: []string{"*"}}, false, false},
		{"an error result", "mcp__playwright__browser_snapshot", Session{}, true, false},
	}
	for _, c := range cases {
		res, _ := MCPTrim{}.TransformOutput(context.Background(), ToolCall{Name: c.tool, Input: json.RawMessage(`{}`)},
			ToolOutput{Parts: []Part{{Text: big}}, IsError: c.isErr}, c.s)
		if got := res.Parts[0].Text != big; got != c.want {
			t.Errorf("%s: trimmed %v, want %v", c.name, got, c.want)
		}
	}
}

// A lower depth cuts more and says so; the same input always gives the same bytes (rule 5).
func TestMCPTrimDepthAndDeterminism(t *testing.T) {
	var deep mcpCase
	for _, c := range mcpCases(t) {
		if c.name == "tree_deep" {
			deep = c
		}
	}
	a, _ := runMCPTrim(deep.tool, deep.output, Session{MCPTrimMaxDepth: 4})
	b, _ := runMCPTrim(deep.tool, deep.output, Session{MCPTrimMaxDepth: 4})
	if a != b {
		t.Fatal("not deterministic")
	}
	d12, _ := runMCPTrim(deep.tool, deep.output, Session{})
	if len(a) >= len(d12) || !strings.Contains(strings.SplitN(a, "\n", 2)[0], "below depth 4") {
		t.Errorf("depth 4 (%d bytes) should cut more than depth 12 (%d bytes) and name its depth", len(a), len(d12))
	}
	for _, l := range strings.Split(a, "\n")[1:] {
		if strings.HasPrefix(l, strings.Repeat(" ", 2*4)) && !strings.Contains(l, "[… ") {
			t.Fatalf("a node below depth 4 survived: %q", l)
		}
	}
}

// The output preview leaves a trimmed output alone: the trim owns page snapshots it shortened.
func TestOutputPreviewLeavesATrimmedOutputAlone(t *testing.T) {
	var page mcpCase
	for _, c := range mcpCases(t) {
		if c.name == "tree_deep" {
			page = c
		}
	}
	trimmed, _ := runMCPTrim(page.tool, page.output, Session{})
	if len(trimmed) < previewMinBytes {
		t.Fatalf("the trimmed fixture is %d bytes, under the preview's floor; pick a larger one", len(trimmed))
	}
	res, _ := OutputPreview{}.TransformOutput(context.Background(), ToolCall{Name: page.tool, Input: json.RawMessage(`{}`)},
		ToolOutput{Parts: []Part{{Text: trimmed}}}, Session{Mode: config.StateOn})
	if res.Parts[0].Text != trimmed {
		t.Error("the preview shortened a trimmed output")
	}
}

func TestMCPTrimSettingsValidate(t *testing.T) {
	for _, c := range []struct {
		tools []string
		depth int
		ok    bool
	}{
		{config.DefaultMCPTrimTools(), 12, true},
		{[]string{}, 3, true},
		{[]string{"Bash"}, 12, false},
		{[]string{"mcp__a b"}, 12, false},
		{nil, 2, false},
		{nil, 65, false},
	} {
		cfg := config.Default()
		cfg.Optimize.MCPTrimTools, cfg.Optimize.MCPTrimMaxDepth = c.tools, c.depth
		if err := cfg.Validate(); (err == nil) != c.ok {
			t.Errorf("%v depth %d: err=%v", c.tools, c.depth, err)
		}
	}
}
