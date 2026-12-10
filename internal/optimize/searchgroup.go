package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/usetrove/trove/internal/config"
)

// SearchGroup is the hook_search_group optimizer (technique C18, from the public description of alexgreensh's Token
// Optimizer, survey row 34). It reshapes a long Grep or Glob result so the agent sees where the hits are without
// every one of them, and stores the whole result in the recovery store first, so trove_fetch_full returns it byte
// for byte:
//   - Grep in output_mode "content" ("matching lines with file and line number", code.claude.com/docs/en/
//     tools-reference#grep-tool-behavior, read 2026-12-10): the hits are grouped by file, each file named once with
//     its hit count, at most Session.SearchMaxPerFile hits shown per file and Session.SearchMaxTotal in all, and a
//     count of the rest;
//   - a file list (Grep in its default files_with_matches mode, and Glob): the paths are grouped by directory, each
//     directory named once, at most Session.SearchMaxTotal paths in all, and a count of the rest. Glob lists are
//     sorted by modification time and capped at 100 files (same page, read 2026-12-10), so the paths kept are the
//     most recently changed.
//
// It leaves the result alone when it cannot be sure of its shape: Grep's count mode, a search with context lines
// (-A, -B, -C, context) or multiline matching, any line that is not a path:line:text hit, a file list from an agent
// other than Claude Code (whose response field "filenames" is what the hooks adapter joins into lines), an error
// result, a result under searchMinBytes, and a result the grouping would not shorten by at least
// searchMinSavePercent.
//
// It is a pure function of the call's input, the result and the two limits: the same input gives the same bytes.
type SearchGroup struct{}

// Search grouping parameters. The two limits are settings (optimize.search_max_per_file, optimize.search_max_total);
// these are fixed, not tuned: there is no benchmark to tune them from yet.
const (
	// searchMinBytes is the smallest result worth grouping, the command filter's floor.
	searchMinBytes = 2000
	// searchMinSavePercent: a grouped result is used only if it is at most (100 - this) percent of the original.
	searchMinSavePercent = 25
	// searchAgent is the agent whose file-list shape (tool_response.filenames) the hooks adapter turns into lines.
	searchAgent = "claude"
)

var (
	// searchHit is one line of Grep's content mode: path:line:text. A Windows drive letter may start the path;
	// otherwise the path holds no ':' and does not start with a space.
	searchHit = regexp.MustCompile(`^((?:[A-Za-z]:[\\/])?[^\s:][^:]*?):(\d+):(.*)$`)
	// searchMarker matches the note; group 1 is the recovery id.
	searchMarker = regexp.MustCompile(`^\[Trove: search results grouped by (?:file|directory), kept \d+ of \d+ (?:hits|paths)[^\]]*; full results: trove_fetch_full output_id=([0-9a-f]{16})\]$`)
)

// Name implements Base.
func (SearchGroup) Name() string { return config.OptimizerHookSearchGroup }

// Tier implements Base: the whole result stays fetchable.
func (SearchGroup) Tier() Tier { return TierRecoverable }

// Points implements Capable.
func (SearchGroup) Points() []Point { return []Point{PointToolOutput} }

// OverheadTokens implements Capable: the note is part of the grouped text, so it is netted out of BytesRemoved. The
// MCP tool definitions it relies on are charged per session in the technique registry.
func (SearchGroup) OverheadTokens() int { return 0 }

// Support implements SupportOverrider.
func (SearchGroup) Support(a Adapter) (Support, bool) {
	if a == AdapterGateway {
		return Support{LevelImpossible, "changing a tool result in history would break the cached prefix; this acts when the tool returns"}, true
	}
	return Support{}, false
}

// SearchKey is the ledger key under which a grouped result is remembered, so a later fetch-back is attributed to
// this optimizer.
func SearchKey(id string) string { return "sg:" + id }

// SearchIDs returns the recovery ids named by search-grouping notes in text.
func SearchIDs(text string) []string {
	var ids []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(l, "[Trove: search results grouped") {
			continue
		}
		if m := searchMarker.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// SearchLimits returns the hits shown per file and in all: the session's settings, or the defaults where unset.
func (s Session) SearchLimits() (perFile, total int) {
	d := config.Default().Optimize
	perFile, total = s.SearchMaxPerFile, s.SearchMaxTotal
	if perFile <= 0 {
		perFile = d.SearchMaxPerFile
	}
	if total <= 0 {
		total = d.SearchMaxTotal
	}
	return perFile, total
}

// searchShape is what a search result holds.
type searchShape int

const (
	searchNone  searchShape = iota // leave it alone
	searchHits                     // Grep content: path:line:text
	searchPaths                    // a file list
)

// shapeOf says what a Grep or Glob call returned, from its input alone.
func shapeOf(call ToolCall, agent string) searchShape {
	var in struct {
		OutputMode string          `json:"output_mode"`
		Multiline  bool            `json:"multiline"`
		A          json.RawMessage `json:"-A"`
		B          json.RawMessage `json:"-B"`
		C          json.RawMessage `json:"-C"`
		Context    json.RawMessage `json:"context"`
	}
	if len(call.Input) > 0 && json.Unmarshal(call.Input, &in) != nil {
		return searchNone
	}
	switch call.Name {
	case "Glob":
		if agent == searchAgent {
			return searchPaths
		}
	case "Grep":
		if in.Multiline || setNumber(in.A) || setNumber(in.B) || setNumber(in.C) || setNumber(in.Context) {
			return searchNone
		}
		switch in.OutputMode {
		case "content":
			return searchHits
		case "", "files_with_matches":
			if agent == searchAgent {
				return searchPaths
			}
		}
	}
	return searchNone
}

// setNumber reports whether a context option was given a number above zero (models send numbers or strings).
func setNumber(raw json.RawMessage) bool {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	n, err := strconv.Atoi(s)
	return err == nil && n > 0
}

// TransformOutput implements ToolOutputOptimizer.
func (SearchGroup) TransformOutput(ctx context.Context, call ToolCall, out ToolOutput, s Session) (ToolOutput, Report) {
	if out.IsError || len(out.Parts) != 1 {
		return out, Report{}
	}
	shape := shapeOf(call, s.Agent)
	if shape == searchNone {
		return out, Report{}
	}
	p := out.Parts[0]
	if len(p.Text) < searchMinBytes || len(SearchIDs(p.Text)) > 0 || len(DedupIDs(p.Text)) > 0 || len(PreviewIDs(p.Text)) > 0 {
		return out, Report{}
	}
	if ctx.Err() != nil {
		return out, Report{Err: "time budget exceeded"}
	}
	src := sourceText(s.Raw, 0, p.Text)
	perFile, total := s.SearchLimits()
	var text string
	var ok bool
	if shape == searchHits {
		text, ok = groupSearchHits(p.Text, recoveryID(src), perFile, total)
	} else {
		text, ok = groupPaths(p.Text, recoveryID(src), total)
	}
	if !ok || len(text) > len(p.Text)*(100-searchMinSavePercent)/100 {
		return out, Report{Name: config.OptimizerHookSearchGroup}
	}
	return ToolOutput{Parts: []Part{{Text: text}}}, Report{Name: config.OptimizerHookSearchGroup, Originals: []string{src}}
}

// searchLines splits a result into its non-empty lines.
func searchLines(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// groupSearchHits groups Grep content lines by file in the order files first appear: the path once with its hit
// count, then up to perFile hits, at most total hits in all. Files past the total are counted in one line. Any line
// that is not a path:line:text hit leaves the result alone.
func groupSearchHits(text, id string, perFile, total int) (string, bool) {
	type group struct {
		path string
		hits []string
		n    int
	}
	var groups []*group
	at := map[string]*group{}
	all := 0
	for _, l := range searchLines(text) {
		m := searchHit.FindStringSubmatch(l)
		if m == nil {
			return "", false
		}
		g := at[m[1]]
		if g == nil {
			g = &group{path: m[1]}
			at[m[1]] = g
			groups = append(groups, g)
		}
		g.n++
		all++
		g.hits = append(g.hits, "  "+m[2]+":"+m[3])
	}
	if all == 0 {
		return "", false
	}
	var b strings.Builder
	kept, files, restFiles, restHits := 0, 0, 0, 0
	for _, g := range groups {
		if kept >= total {
			restFiles++
			restHits += g.n
			continue
		}
		show := min(perFile, g.n, total-kept)
		kept += show
		files++
		b.WriteString("\n" + g.path + " (" + plural(g.n, "hit") + ")")
		for _, h := range g.hits[:show] {
			b.WriteString("\n" + h)
		}
		if more := g.n - show; more > 0 {
			fmt.Fprintf(&b, "\n  [… %s in this file]", plural(more, "more hit"))
		}
	}
	if restFiles > 0 {
		fmt.Fprintf(&b, "\n[… %s in %s]", plural(restHits, "more hit"), plural(restFiles, "more file"))
	}
	if kept == all {
		return "", false // nothing left out: a regrouping alone saves too little to be worth a note
	}
	head := fmt.Sprintf("[Trove: search results grouped by file, kept %d of %d hits in %d of %d files (at most %d per file, %d in all); full results: trove_fetch_full output_id=%s]",
		kept, all, files, len(groups), perFile, total, id)
	return head + b.String(), true
}

// groupPaths groups a file list by directory: the first total paths are kept, in their order (Glob's newest first),
// and listed under their directory in the order directories first appear. A directory with one kept path is written
// as the whole path on one line. The paths left out are counted in one line.
func groupPaths(text, id string, total int) (string, bool) {
	paths := searchLines(text)
	if len(paths) == 0 {
		return "", false
	}
	for _, p := range paths {
		if searchHit.MatchString(p) {
			return "", false // content lines where a file list was expected: the shape is not what the input says
		}
	}
	keep := paths[:min(total, len(paths))]
	type dir struct {
		name  string
		names []string
	}
	var dirs []*dir
	at := map[string]*dir{}
	for _, p := range keep {
		i := strings.LastIndexAny(p, `/\`)
		d, name := "", p
		if i >= 0 {
			d, name = p[:i+1], p[i+1:]
		}
		g := at[d]
		if g == nil {
			g = &dir{name: d}
			at[d] = g
			dirs = append(dirs, g)
		}
		g.names = append(g.names, name)
	}
	var b strings.Builder
	for _, d := range dirs {
		if len(d.names) == 1 || d.name == "" {
			for _, n := range d.names {
				b.WriteString("\n" + d.name + n)
			}
			continue
		}
		b.WriteString("\n" + d.name + " (" + plural(len(d.names), "path") + ")")
		for _, n := range d.names {
			b.WriteString("\n  " + n)
		}
	}
	if rest := len(paths) - len(keep); rest > 0 {
		fmt.Fprintf(&b, "\n[… %s]", plural(rest, "more path"))
	}
	head := fmt.Sprintf("[Trove: search results grouped by directory, kept %d of %d paths (at most %d in all); full results: trove_fetch_full output_id=%s]",
		len(keep), len(paths), total, id)
	return head + b.String(), true
}

// plural is "1 hit" or "3 hits" ("1 more hit", "3 more hits").
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}
