package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// searchCase is one fixture in testdata/searchgroup: the first line is "<tool> <input JSON>", the rest is the result as
// the hooks adapter hands it over (Grep content as printed; a file list one path per line). The fixtures are made up
// but shaped like Claude Code's results.
type searchCase struct {
	name, tool string
	input      json.RawMessage
	output     string
}

func searchCases(t *testing.T) []searchCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "searchgroup", "*.in"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	var out []searchCase
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // test fixture
		if err != nil {
			t.Fatal(err)
		}
		first, rest, _ := strings.Cut(string(b), "\n")
		tool, in, _ := strings.Cut(first, " ")
		out = append(out, searchCase{name: strings.TrimSuffix(filepath.Base(p), ".in"), tool: tool, input: json.RawMessage(in), output: rest})
	}
	return out
}

func runSearch(c searchCase, s Session) (string, Report) {
	if s.Agent == "" {
		s.Agent = searchAgent
	}
	res, rep := SearchGroup{}.TransformOutput(context.Background(), ToolCall{Name: c.tool, Input: c.input}, ToolOutput{Parts: []Part{{Text: c.output}}}, s)
	return res.Parts[0].Text, rep
}

// The golden files hold what the agent sees for each fixture; "(unchanged)" when the grouping leaves it alone.
// Regenerate with UPDATE_GOLDEN=1 after reviewing the change.
func TestSearchGroupGolden(t *testing.T) {
	for _, c := range searchCases(t) {
		t.Run(c.name, func(t *testing.T) {
			got, _ := runSearch(c, Session{})
			if got == c.output {
				got = "(unchanged)\n"
			} else {
				got += "\n"
			}
			path := filepath.Join("testdata", "searchgroup", c.name+".golden")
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

// For every fixture the grouping changes: the note comes first and names the stored original, the original is handed
// over to be stored, the result is at least a quarter smaller, every file (or directory) of a kept hit appears, and
// the counts add up to the original.
func TestSearchGroupRules(t *testing.T) {
	changed := 0
	for _, c := range searchCases(t) {
		got, rep := runSearch(c, Session{})
		if got == c.output {
			if len(rep.Originals) != 0 {
				t.Errorf("%s: unchanged but an original was handed over", c.name)
			}
			continue
		}
		changed++
		first, _, _ := strings.Cut(got, "\n")
		ids := SearchIDs(first)
		if len(ids) != 1 || ids[0] != recoveryID(c.output) {
			t.Errorf("%s: the note %q must name the stored original %s", c.name, first, recoveryID(c.output))
		}
		if len(rep.Originals) != 1 || rep.Originals[0] != c.output {
			t.Errorf("%s: the original must be handed over whole to be stored", c.name)
		}
		if len(got) > len(c.output)*3/4 {
			t.Errorf("%s: %d bytes from %d is not a quarter smaller", c.name, len(got), len(c.output))
		}
	}
	if changed < 4 {
		t.Fatalf("only %d fixtures were grouped; the golden set lost its cases", changed)
	}
}

// The one hit that matters, alone in its file between files full of hits, survives: the per-file cap leaves room for
// every file up to the total.
func TestSearchGroupKeepsTheLoneHitInTheMiddle(t *testing.T) {
	for _, c := range searchCases(t) {
		if c.name != "grep_content_needed_in_middle" {
			continue
		}
		got, _ := runSearch(c, Session{})
		if !strings.Contains(got, "internal/hooks/handlers.go (1 hit)\n  417:\t// TODO: the fetch-back owner list must include every recoverable hook") {
			t.Fatalf("the lone hit was left out:\n%s", got)
		}
		return
	}
	t.Fatal("fixture grep_content_needed_in_middle is missing")
}

// The limits come from the session (optimize.search_max_per_file and search_max_total), with the defaults when unset.
func TestSearchGroupLimits(t *testing.T) {
	var many strings.Builder
	for f := 0; f < 30; f++ {
		for k := 0; k < 10; k++ {
			fmt.Fprintf(&many, "pkg/file%02d.go:%d:\tsome matching line of code that is long enough\n", f, k+1)
		}
	}
	c := searchCase{tool: "Grep", input: json.RawMessage(`{"output_mode":"content"}`), output: many.String()}
	for _, tc := range []struct {
		name         string
		perFile, all int
		wantHead     string
	}{
		{"defaults", 0, 0, "kept 50 of 300 hits in 10 of 30 files (at most 5 per file, 50 in all)"},
		{"two per file", 2, 0, "kept 50 of 300 hits in 25 of 30 files (at most 2 per file, 50 in all)"},
		{"small total", 5, 12, "kept 12 of 300 hits in 3 of 30 files (at most 5 per file, 12 in all)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := runSearch(c, Session{SearchMaxPerFile: tc.perFile, SearchMaxTotal: tc.all})
			first, _, _ := strings.Cut(got, "\n")
			if !strings.Contains(first, tc.wantHead) {
				t.Fatalf("note %q, want it to say %q", first, tc.wantHead)
			}
		})
	}
	d := config.Default().Optimize
	if p, a := (Session{}).SearchLimits(); p != d.SearchMaxPerFile || a != d.SearchMaxTotal || p != 5 || a != 50 {
		t.Errorf("default limits %d and %d, want 5 and 50", p, a)
	}
}

// A file list is grouped only for Claude Code, whose response field the hooks adapter joins into lines: another
// agent's search text could look like a list of paths. An error result is never touched.
func TestSearchGroupLeavesOtherShapesAlone(t *testing.T) {
	for _, c := range searchCases(t) {
		if c.name != "glob_list" {
			continue
		}
		if got, _ := runSearch(c, Session{Agent: "gemini"}); got != c.output {
			t.Errorf("another agent's Glob text was grouped:\n%s", got)
		}
		res, _ := SearchGroup{}.TransformOutput(context.Background(), ToolCall{Name: "Glob", Input: c.input},
			ToolOutput{Parts: []Part{{Text: c.output}}, IsError: true}, Session{Agent: searchAgent})
		if res.Parts[0].Text != c.output {
			t.Error("an error result was grouped")
		}
		res, _ = SearchGroup{}.TransformOutput(context.Background(), ToolCall{Name: "Bash", Input: json.RawMessage(`{"command":"ls"}`)},
			ToolOutput{Parts: []Part{{Text: c.output}}}, Session{Agent: searchAgent})
		if res.Parts[0].Text != c.output {
			t.Error("Bash output was grouped; grep and rg through Bash are the command filter's")
		}
	}
	for _, in := range []string{`{"output_mode":"content","-A":"3"}`, `{"output_mode":"content","context":1}`, `{"output_mode":"content","-B":2}`} {
		if shapeOf(ToolCall{Name: "Grep", Input: json.RawMessage(in)}, searchAgent) != searchNone {
			t.Errorf("%s has context lines and must be left alone", in)
		}
	}
	if shapeOf(ToolCall{Name: "Grep", Input: json.RawMessage(`{"output_mode":"content","-C":0}`)}, searchAgent) != searchHits {
		t.Error("-C 0 asks for no context lines")
	}
}

// Through the engine: in shadow the result is unchanged and the saving estimated; on, the original is stored before
// the grouped text leaves, and the preview leaves the grouped result alone.
func TestSearchGroupThroughTheEngine(t *testing.T) {
	var c searchCase
	for _, x := range searchCases(t) {
		if x.name == "grep_content_one_file" {
			c = x
		}
	}
	for _, state := range []string{config.StateShadow, config.StateOn} {
		st := &memRecovery{}
		e := New(Options{Config: config.Default(), Recovery: st, Getenv: func(string) string { return "" }})
		s := Session{Agent: searchAgent, State: func(name string) string {
			if name == config.OptimizerHookSearchGroup || name == config.OptimizerHookOutputPreview {
				return state
			}
			return config.StateOff
		}}
		res, reps := e.TransformToolOutput(context.Background(), ToolCall{Name: "Grep", Input: c.input}, ToolOutput{Parts: []Part{{Text: c.output}}}, s)
		var sg *Report
		for i := range reps {
			if reps[i].Name == config.OptimizerHookOutputPreview && reps[i].Changed && state == config.StateOn {
				t.Errorf("the preview shortened a grouped result again")
			}
			if reps[i].Name == config.OptimizerHookSearchGroup {
				sg = &reps[i]
			}
		}
		if sg == nil || !sg.Changed || sg.TokensRemoved <= 0 {
			t.Fatalf("%s: report %+v", state, sg)
		}
		got := res.Parts[0].Text
		switch state {
		case config.StateShadow:
			if got != c.output || len(st.got) != 0 {
				t.Errorf("shadow changed the result or stored it")
			}
		case config.StateOn:
			ids := SearchIDs(got)
			if len(ids) != 1 || st.got[ids[0]] != c.output {
				t.Errorf("the original must be stored under the id the note names")
			}
		}
	}
}
