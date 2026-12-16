package hooks

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/hookcaps"
	"github.com/usetrove/trove/internal/recovery"
)

const rwSearch = config.OptimizerHookSearchGroup

var searchNoteRe = regexp.MustCompile(`^\[Trove: search results grouped by (?:file|directory), .*; full results: trove_fetch_full output_id=([0-9a-f]{16})\]$`)

// tsxPaths is a Glob result of n paths over five directories, newest first.
func tsxPaths(n int) []string {
	dirs := []string{"web/src/components/forms", "web/src/components/layout", "web/src/pages/settings", "web/src/hooks", "web/src/lib/api"}
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("/home/u/proj/%s/Component%03d.tsx", dirs[i%len(dirs)], i)
	}
	return out
}

// postList runs post_tool_output on a file-list result of tool (Glob, or Grep in its default mode).
func (r *rig) postList(tool string, paths []string) (string, int) {
	r.t.Helper()
	b, _ := json.Marshal(paths)
	return r.run(EventPostOutput, r.input("claude_post_glob_list.json", "{{TOOL}}", tool, "{{FILES}}", string(b), "{{N}}", strconv.Itoa(len(paths))))
}

func searchRig(t *testing.T, states map[string]string, caps ...Capability) *rig {
	t.Helper()
	noClock(t)
	r := newRig(t, nil)
	r.snapshot(Snapshot{TroveRun: true, States: states})
	r.allow(caps...)
	r.start()
	return r
}

// A Glob list is grouped by directory in the response's own shape: filenames holds the note and the grouped lines,
// every other field is kept, the whole list is stored first, and a fetch-back is charged to the hook once.
func TestAGlobListIsGroupedAndItsFetchIsCharged(t *testing.T) {
	r := searchRig(t, map[string]string{rwSearch: "on"}, Capability{Tool: "Glob", OutputRewrite: CapYes})
	paths := tsxPaths(100)
	out, code := r.postList("Glob", paths)
	if code != 0 || out == "" {
		t.Fatalf("no rewrite: code %d; log: %s", code, r.hookLog())
	}
	var resp struct {
		Filenames []string `json:"filenames"`
		NumFiles  int      `json:"numFiles"`
		Truncated bool     `json:"truncated"`
		Duration  int      `json:"durationMs"`
	}
	if err := json.Unmarshal(parseOut(t, out).H.Output, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NumFiles != 100 || !resp.Truncated || resp.Duration != 182 {
		t.Fatalf("the Glob fields must be kept: %+v", resp)
	}
	m := searchNoteRe.FindStringSubmatch(resp.Filenames[0])
	if m == nil {
		t.Fatalf("no note first in %q", resp.Filenames)
	}
	if !strings.Contains(strings.Join(resp.Filenames, "\n"), "/home/u/proj/web/src/components/forms/ (10 paths)\n  Component000.tsx") {
		t.Fatalf("not grouped by directory:\n%s", strings.Join(resp.Filenames, "\n"))
	}
	rec, err := recovery.Open(filepath.Join(r.dir, "recovery"), recovery.Options{MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := rec.Get(m[1], 1, 1<<20); err != nil || strings.TrimRight(got, "\n") != strings.Join(paths, "\n") {
		t.Fatalf("the whole list must be fetchable before the grouped one is sent: %v", err)
	}
	r.fetch(m[1])
	r.fetch(m[1])
	var fetched []event
	rewritten := false
	for _, e := range r.events() {
		rewritten = rewritten || e.Hook == rwSearch && e.Kind == KindRewritten && e.Tokens > 0
		if e.Kind == KindFetchedBack {
			fetched = append(fetched, e)
		}
	}
	if !rewritten || len(fetched) != 1 || fetched[0].Hook != rwSearch {
		t.Fatalf("events = %v, fetched_back = %+v", r.kinds(), fetched)
	}
}

// Which probe entry gates a rewrite: a Grep file list the plain "Grep" entry (its probe replaced an entry of that
// list); Grep content the GrepContent entry. Without the right one the hook runs in shadow: the result is unchanged
// and the estimate is recorded.
func TestSearchGroupIsGatedOnTheProbeForItsShape(t *testing.T) {
	var content strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&content, "internal/optimize/request.go:%d:\tif err := json.Unmarshal(raw, &v); err != nil {\n", i*3+1)
	}
	for _, tc := range []struct {
		name  string
		caps  []Capability
		post  func(r *rig) (string, int)
		acted bool
	}{
		{"grep list with the Grep entry", []Capability{{Tool: "Grep", OutputRewrite: CapYes}},
			func(r *rig) (string, int) { return r.postList("Grep", tsxPaths(100)) }, true},
		{"grep list with only GrepContent", []Capability{{Tool: hookcaps.ToolGrepContent, OutputRewrite: CapYes}},
			func(r *rig) (string, int) { return r.postList("Grep", tsxPaths(100)) }, false},
		{"grep content with only the Grep entry", []Capability{{Tool: "Grep", OutputRewrite: CapYes}},
			func(r *rig) (string, int) { return r.post("claude_post_grep_content.json", content.String(), false) }, false},
		{"grep content with GrepContent", []Capability{{Tool: hookcaps.ToolGrepContent, OutputRewrite: CapYes}},
			func(r *rig) (string, int) { return r.post("claude_post_grep_content.json", content.String(), false) }, true},
		{"glob without a probe", nil,
			func(r *rig) (string, int) { return r.postList("Glob", tsxPaths(100)) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := searchRig(t, map[string]string{rwSearch: "on"}, tc.caps...)
			out, code := tc.post(r)
			if code != 0 {
				t.Fatalf("code %d", code)
			}
			if tc.acted != (out != "") {
				t.Fatalf("acted = %v, want %v; out %q; log: %s", out != "", tc.acted, out, r.hookLog())
			}
			want := KindWouldRewrite
			if tc.acted {
				want = KindRewritten
			}
			seen := false
			for _, e := range r.events() {
				seen = seen || e.Hook == rwSearch && e.Kind == want
			}
			if !seen {
				t.Fatalf("no %s event: %v", want, r.kinds())
			}
		})
	}
}

// A file list is hook_search_group's alone: the repeat-output collapse, which was not made for its shape, does not
// see it, and nothing changes when the grouping is off.
func TestAFileListIsLeftToTheSearchGrouping(t *testing.T) {
	r := searchRig(t, map[string]string{config.OptimizerHookOutputDedup: "on", config.OptimizerHookOutputPreview: "on"},
		Capability{Tool: "Glob", OutputRewrite: CapYes}, Capability{Tool: "Grep", OutputRewrite: CapYes})
	for i := 0; i < 2; i++ {
		for _, tool := range []string{"Glob", "Grep"} {
			if out, code := r.postList(tool, tsxPaths(100)); out != "" || code != 0 {
				t.Fatalf("%s list changed with the grouping off: %q", tool, out)
			}
		}
	}
	for _, e := range r.events() {
		if e.Hook == config.OptimizerHookOutputDedup || e.Hook == config.OptimizerHookOutputPreview {
			t.Fatalf("%s acted on a file list: %v", e.Hook, r.kinds())
		}
	}
}

// In shadow the list reaches the agent unchanged, the estimate is recorded, and nothing is stored.
func TestSearchGroupShadowChangesNothing(t *testing.T) {
	r := searchRig(t, map[string]string{rwSearch: "shadow"}, Capability{Tool: "Glob", OutputRewrite: CapYes})
	if out, code := r.postList("Glob", tsxPaths(100)); out != "" || code != 0 {
		t.Fatalf("shadow changed the output: %q", out)
	}
	would := false
	for _, e := range r.events() {
		would = would || e.Hook == rwSearch && e.Kind == KindWouldRewrite
	}
	if !would {
		t.Fatalf("events = %v", r.kinds())
	}
}

// The file-list helpers keep the paths exactly, and refuse what they could not split back.
func TestFileListText(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
		ok   bool
	}{
		{`{"filenames":["a/b.go","c.go"],"numFiles":2}`, "a/b.go\nc.go", true},
		{`{"filenames":[],"numFiles":0}`, "", false},
		{`{"filenames":["a\nb.go"]}`, "", false},
		{`{"content":"x"}`, "", false},
		{`"text"`, "", false},
	} {
		got, ok := fileListText(json.RawMessage(tc.raw))
		if got != tc.want || ok != tc.ok {
			t.Errorf("fileListText(%s) = %q, %v; want %q, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	out, ok := withFileList(json.RawMessage(`{"filenames":["x"],"numFiles":1,"truncated":false}`), "[note]\na/\n  b.go")
	if !ok || string(out) != `{"filenames":["[note]","a/","  b.go"],"numFiles":1,"truncated":false}` {
		t.Errorf("withFileList = %s, %v", out, ok)
	}
}
