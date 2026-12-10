package optimize

import (
	"context"
	_ "embed" // the built-in rule file
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"

	"github.com/usetrove/trove/internal/config"
)

// CommandFilter is the hook_command_filter optimizer (technique C15). When a Bash command matches a filter in the
// rule file (cmdfilters.toml, or the user's ~/.trove/command-filters.toml) it leaves out the lines that filter names
// (passing tests, progress bars, download lines) or reshapes the output (one line per commit for git log, hits
// grouped by file for grep and rg), puts a one-line note first that says what was left out and how to fetch the
// rest, and stores the whole output in the recovery store first, so trove_fetch_full returns it byte for byte.
//
// It acts on a tool's output, after the command ran (PostToolUse updatedToolOutput), and never rewrites the command:
// piping a command through a filter changes the status the shell reports (the last command's, unless pipefail is
// set), and a test run's exit status is how the agent and Claude Code tell a failure. Claude Code runs PostToolUse
// only for a call that succeeded; a Bash command that exits non-zero goes to PostToolUseFailure, whose output cannot
// be replaced (code.claude.com/docs/en/hooks, read 2026-12-10). So a failed run always reaches the agent whole.
//
// Hard rules, whatever the rule file says:
//   - the first line that reports a failure is always kept, and in a drop filter every such line is;
//   - the last filterKeepTail lines are always kept as they are;
//   - a command whose exit status is being handled (a pipe, ;, &&, ||, a redirect to a file, $?, a subshell or
//     a backgrounded job) is never filtered: its output is not the matched tool's alone, and a "|| true" may be
//     hiding a failure;
//   - an error result, output under filterMinBytes, output past the agent's own inline limit and a filter that
//     would not remove at least filterMinSavePercent of the output leave it unchanged.
//
// It is a pure function of the command, the output and the rule set: the same input gives the same bytes.
type CommandFilter struct{}

// Command filter parameters. They are fixed, not tuned: there is no benchmark to tune them from yet.
const (
	// filterKeepTail is how many last lines are always kept: runners and package managers print their summary there.
	filterKeepTail = 20
	// filterMinBytes is the smallest output worth filtering. Below it the note would cost a large share of what
	// it saves.
	filterMinBytes = 2000
	// filterMinSavePercent: a filtered output is used only if it is at most (100 - this) percent of the original.
	filterMinSavePercent = 25
	// filterMaxPerFile bounds max_per_file.
	filterMaxPerFile = 100
	// filterDefaultPerFile is max_per_file when a group_hits filter sets none.
	filterDefaultPerFile = 5
)

// tailNote separates a reshaped body from the last lines, which a transform leaves as they were printed.
const tailNote = "[Trove: the last lines as printed]"

// Transforms a filter may name.
const (
	TransformNone       = ""
	TransformOnelineLog = "oneline_log"
	TransformGroupHits  = "group_hits"
)

// FilterRulesFile is the name of the user's rule file in Trove's data directory.
const FilterRulesFile = "command-filters.toml"

// filterRulesVersion is the schema version of the rule file.
const filterRulesVersion = 1

//go:embed cmdfilters.toml
var builtinFilterTOML []byte

// FilterRule is one [[filter]] of the rule file.
type FilterRule struct {
	Name       string   `toml:"name"`
	What       string   `toml:"what"`
	Commands   []string `toml:"commands"`
	Drop       []string `toml:"drop"`
	Transform  string   `toml:"transform"`
	MaxPerFile int      `toml:"max_per_file"`
	Disabled   bool     `toml:"disabled"`
}

type filterFile struct {
	Version int          `toml:"version"`
	Filter  []FilterRule `toml:"filter"`
}

// compiledFilter is a FilterRule ready to match.
type compiledFilter struct {
	FilterRule
	commands []*regexp.Regexp
	drop     []*regexp.Regexp
}

// FilterSet is a checked, compiled rule set.
type FilterSet struct {
	filters []compiledFilter
}

var (
	filterNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	// filterWhatRe keeps the note's words plain, so the note's own pattern (filterMarker) always matches it.
	filterWhatRe = regexp.MustCompile(`^[A-Za-z0-9 ,.'-]{1,80}$`)
	// filterMarker matches the note; group 1 is the recovery id.
	filterMarker = regexp.MustCompile(`^\[Trove: command filter [a-z][a-z0-9_]* kept \d+ of \d+ lines \(left out: [A-Za-z0-9 ,.'-]+\); full output: trove_fetch_full output_id=([0-9a-f]{16})\]$`)
)

// ParseFilterRules reads a rule file. Errors are plain English and name the filter at fault.
func ParseFilterRules(data []byte) (*FilterSet, error) {
	var f filterFile
	dec := toml.NewDecoder(strings.NewReader(string(data))).DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("could not read the command filters: %w", err)
	}
	if f.Version != filterRulesVersion {
		return nil, fmt.Errorf("the command filters are version %d; this Trove reads version %d", f.Version, filterRulesVersion)
	}
	set := &FilterSet{}
	seen := map[string]bool{}
	for _, r := range f.Filter {
		c, err := compileFilter(r)
		if err != nil {
			return nil, err
		}
		if seen[r.Name] {
			return nil, fmt.Errorf("the command filter %q is listed twice; keep one", r.Name)
		}
		seen[r.Name] = true
		set.filters = append(set.filters, c)
	}
	return set, nil
}

func compileFilter(r FilterRule) (compiledFilter, error) {
	c := compiledFilter{FilterRule: r}
	if !filterNameRe.MatchString(r.Name) {
		return c, fmt.Errorf("the command filter name %q is not valid; use lowercase letters, digits and _", r.Name)
	}
	if r.Disabled {
		return c, nil // a switch-off needs only its name
	}
	if !filterWhatRe.MatchString(r.What) {
		return c, fmt.Errorf("the command filter %s needs `what`: a few plain words (letters, digits, spaces, , . ' -) saying what it leaves out", r.Name)
	}
	if len(r.Commands) == 0 {
		return c, fmt.Errorf("the command filter %s lists no commands", r.Name)
	}
	switch r.Transform {
	case TransformNone:
		if len(r.Drop) == 0 {
			return c, fmt.Errorf("the command filter %s neither drops lines nor names a transform", r.Name)
		}
	case TransformOnelineLog, TransformGroupHits:
	default:
		return c, fmt.Errorf("the command filter %s names the transform %q; use %q, %q or none", r.Name, r.Transform, TransformOnelineLog, TransformGroupHits)
	}
	if r.MaxPerFile < 0 || r.MaxPerFile > filterMaxPerFile {
		return c, fmt.Errorf("the command filter %s has max_per_file %d; use 1 to %d", r.Name, r.MaxPerFile, filterMaxPerFile)
	}
	for _, p := range r.Commands {
		re, err := regexp.Compile(p)
		if err != nil {
			return c, fmt.Errorf("the command filter %s has a command pattern that is not a valid regular expression (%q): %w", r.Name, p, err)
		}
		c.commands = append(c.commands, re)
	}
	for _, p := range r.Drop {
		re, err := regexp.Compile(p)
		if err != nil {
			return c, fmt.Errorf("the command filter %s has a drop pattern that is not a valid regular expression (%q): %w", r.Name, p, err)
		}
		c.drop = append(c.drop, re)
	}
	return c, nil
}

var (
	builtinOnce sync.Once
	builtinSet  *FilterSet
	builtinErr  error
)

// BuiltinFilters is the embedded rule set. A test keeps it valid.
func BuiltinFilters() (*FilterSet, error) {
	builtinOnce.Do(func() { builtinSet, builtinErr = ParseFilterRules(builtinFilterTOML) })
	return builtinSet, builtinErr
}

// WithOverrides is the built-in set with the user's file laid over it: a user filter of the same name replaces the
// built-in one (or switches it off), and new names come first.
func (s *FilterSet) WithOverrides(user *FilterSet) *FilterSet {
	if user == nil {
		return s
	}
	named := map[string]bool{}
	out := &FilterSet{}
	for _, f := range user.filters {
		named[f.Name] = true
		if !f.Disabled {
			out.filters = append(out.filters, f)
		}
	}
	for _, f := range s.filters {
		if !named[f.Name] && !f.Disabled {
			out.filters = append(out.filters, f)
		}
	}
	return out
}

// LoadFilters returns the rule set for a Trove data directory: the built-in one with the user's file over it. A
// user file that is missing is no error; one that cannot be read or is invalid is reported, and the built-in set is
// still returned, so a typo never switches the hard rules off.
func LoadFilters(dir string) (*FilterSet, error) {
	base, err := BuiltinFilters()
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return base, nil
	}
	b, err := os.ReadFile(dir + string(os.PathSeparator) + FilterRulesFile) //nolint:gosec // under Trove's data dir
	if errors.Is(err, os.ErrNotExist) {
		return base, nil
	}
	if err != nil {
		return base, fmt.Errorf("could not read %s, so the built-in command filters apply: %w", FilterRulesFile, err)
	}
	user, err := ParseFilterRules(b)
	if err != nil {
		return base, fmt.Errorf("%s has a problem, so the built-in command filters apply: %w", FilterRulesFile, err)
	}
	return base.WithOverrides(user), nil
}

// Names lists the filters in the order they are tried.
func (s *FilterSet) Names() []string {
	out := make([]string, 0, len(s.filters))
	for _, f := range s.filters {
		out = append(out, f.Name)
	}
	return out
}

// match returns the filter for a command, or false when none applies or the command's exit status is handled.
func (s *FilterSet) match(command string) (compiledFilter, bool) {
	c, ok := simpleCommand(command)
	if !ok || s == nil {
		return compiledFilter{}, false
	}
	for _, f := range s.filters {
		for _, re := range f.commands {
			if re.MatchString(c) {
				return f, true
			}
		}
	}
	return compiledFilter{}, false
}

var (
	// stderrMerge is "2>&1", the one redirect that keeps every byte in the output the hook sees.
	stderrMerge = regexp.MustCompile(`\s2>&1(?:\s|$)`)
	// envAssign is a leading VAR=value word.
	envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\S*\s+`)
)

// simpleCommand is the command with leading `cd dir &&` steps and VAR=value assignments removed, or false when
// what remains is more than one command or handles its exit status: a pipe, ;, &&, ||, a redirect other than 2>&1,
// $?, a subshell, backticks, a background job or a newline.
func simpleCommand(command string) (string, bool) {
	c, ok := afterCd(command)
	if !ok {
		return "", false
	}
	for envAssign.MatchString(c) {
		c = c[len(envAssign.FindString(c)):]
	}
	rest, ok := unquoted(stderrMerge.ReplaceAllString(c, " "))
	if !ok || strings.ContainsAny(rest, "|;&<>`\n") || strings.Contains(c, "$?") || strings.Contains(c, "$(") || strings.Contains(c, "`") {
		return "", false
	}
	c = strings.TrimSpace(c)
	return c, c != ""
}

// unquoted is s with the inside of its single- and double-quoted strings removed, so a | or ; in an argument
// ("-run 'TestA|TestB'") is not taken for a pipe. ok is false for an unclosed quote or a backslash outside
// quotes, which this does not try to read.
func unquoted(s string) (string, bool) {
	var b strings.Builder
	var q byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case q != 0:
			if ch == q {
				q = 0
				b.WriteByte(ch)
			}
		case ch == '\\':
			return "", false
		case ch == '\'' || ch == '"':
			q = ch
			b.WriteByte(ch)
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), q == 0
}

// afterCd is command without its leading `cd dir &&` (or Set-Location) steps; false when a cd step has no &&.
func afterCd(command string) (string, bool) {
	c := strings.TrimSpace(command)
	for strings.HasPrefix(c, "cd ") || strings.HasPrefix(c, "Set-Location ") {
		i := strings.Index(c, "&&")
		if i < 0 {
			return "", false
		}
		c = strings.TrimSpace(c[i+2:])
	}
	return c, true
}

// Name implements Base.
func (CommandFilter) Name() string { return config.OptimizerHookCommandFilter }

// Tier implements Base: the full output stays fetchable.
func (CommandFilter) Tier() Tier { return TierRecoverable }

// Points implements Capable.
func (CommandFilter) Points() []Point { return []Point{PointToolOutput} }

// OverheadTokens implements Capable: the note is part of the filtered text, so it is netted out of BytesRemoved. The
// MCP tool definitions it relies on are charged per session in the technique registry.
func (CommandFilter) OverheadTokens() int { return 0 }

// Support implements SupportOverrider.
func (CommandFilter) Support(a Adapter) (Support, bool) {
	if a == AdapterGateway {
		return Support{LevelImpossible, "needs the command that produced the output, which the gateway sees only as history; output_trimmer already shortens test and build output there"}, true
	}
	return Support{}, false
}

// FilterKey is the ledger key under which a filtered output is remembered, so a later fetch-back is attributed to
// this optimizer.
func FilterKey(id string) string { return "f:" + id }

// FilterIDs returns the recovery ids named by command-filter notes in text.
func FilterIDs(text string) []string {
	var ids []string
	for _, l := range strings.Split(text, "\n") {
		if m := filterMarker.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// TransformOutput implements ToolOutputOptimizer.
func (CommandFilter) TransformOutput(ctx context.Context, call ToolCall, out ToolOutput, s Session) (ToolOutput, Report) {
	if call.Name != "Bash" || out.IsError {
		return out, Report{}
	}
	set := s.CommandFilters
	if set == nil {
		var err error
		if set, err = BuiltinFilters(); err != nil {
			return out, Report{Name: config.OptimizerHookCommandFilter, Err: "the built-in command filters are invalid"}
		}
	}
	f, ok := set.match(shellCommand(call))
	if !ok {
		return out, Report{}
	}
	ceiling, hasCeiling := outputCapBytes(call.Name, s.bytesPerToken())
	res := ToolOutput{Parts: make([]Part, len(out.Parts)), IsError: out.IsError}
	var originals []string
	for i, p := range out.Parts {
		res.Parts[i] = p
		if len(p.Text) < filterMinBytes || len(FilterIDs(p.Text)) > 0 || len(TrimmedIDs(p.Text)) > 0 || len(PreviewIDs(p.Text)) > 0 {
			continue
		}
		if ctx.Err() != nil {
			return out, Report{Err: "time budget exceeded"}
		}
		src := sourceText(s.Raw, i, p.Text)
		if hasCeiling && int64(len(src)) > ceiling {
			continue // the agent saves this one to a file and shows its own preview
		}
		ft, ok := filterText(f, p.Text, recoveryID(src))
		if !ok {
			continue
		}
		res.Parts[i] = Part{Text: ft}
		originals = append(originals, src)
	}
	return res, Report{Name: config.OptimizerHookCommandFilter, Originals: originals}
}

// filterText applies one filter to text, naming the stored output by id. ok is false when the filter does not fit
// the output or would not save enough.
func filterText(f compiledFilter, text, id string) (string, bool) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	n := len(lines)
	tailFrom := max(0, n-filterKeepTail)
	first := -1
	for i, l := range lines {
		if IsFailureLine(l) {
			first = i
			break
		}
	}
	var body []string
	var ok bool
	switch f.Transform {
	case TransformOnelineLog:
		body, ok = onelineLog(lines[:tailFrom])
	case TransformGroupHits:
		per := f.MaxPerFile
		if per == 0 {
			per = filterDefaultPerFile
		}
		body, ok = groupHits(lines[:tailFrom], per)
	default:
		body, ok = dropLines(f.drop, lines[:tailFrom])
	}
	if !ok {
		return text, false
	}
	// The first failure line survives every transform as it was. A drop filter never drops it; a transform may
	// have reshaped it, so it goes first, right after the note.
	if first >= 0 && first < tailFrom && f.Transform != TransformNone {
		body = append([]string{lines[first]}, body...)
	}
	kept := len(body) + (n - tailFrom)
	header := fmt.Sprintf("[Trove: command filter %s kept %d of %d lines (left out: %s); full output: trove_fetch_full output_id=%s]",
		f.Name, kept, n, f.What, id)
	var b strings.Builder
	b.WriteString(header)
	for _, l := range body {
		b.WriteByte('\n')
		b.WriteString(l)
	}
	if f.Transform != TransformNone && tailFrom < n {
		b.WriteString("\n" + tailNote) // the tail is as printed, not reshaped
	}
	for _, l := range lines[tailFrom:] {
		b.WriteByte('\n')
		b.WriteString(l)
	}
	if b.Len() > len(text)*(100-filterMinSavePercent)/100 {
		return text, false
	}
	return b.String(), true
}

// dropLines leaves out every line a drop pattern matches, except a line that reports a failure.
func dropLines(drop []*regexp.Regexp, lines []string) ([]string, bool) {
	out := make([]string, 0, len(lines))
	dropped := 0
	for _, l := range lines {
		if !IsFailureLine(l) && matchesAny(drop, l) {
			dropped++
			continue
		}
		out = append(out, l)
	}
	return out, dropped > 0
}

func matchesAny(res []*regexp.Regexp, l string) bool {
	for _, re := range res {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

var (
	commitLine = regexp.MustCompile(`^commit ([0-9a-f]{7,64})\b(.*)$`)
	// commitField is a header line of git log's medium format.
	commitField = regexp.MustCompile(`^(?:Author|AuthorDate|Commit|CommitDate|Date|Merge):\s`)
)

// onelineLog turns git log's default (medium) format into one line per commit: the short hash, its decorations and
// the subject. Any line it does not know (a diff from -p, a --stat line, another format) leaves the output alone.
func onelineLog(lines []string) ([]string, bool) {
	var out []string
	commits := 0
	subject := false // the next indented line is the subject
	for _, l := range lines {
		switch {
		case commitLine.MatchString(l):
			m := commitLine.FindStringSubmatch(l)
			out = append(out, m[1][:min(len(m[1]), 12)]+m[2])
			commits++
			subject = true
		case commits == 0:
			return nil, false
		case commitField.MatchString(l), strings.TrimSpace(l) == "":
		case strings.HasPrefix(l, "    "):
			if subject {
				out[len(out)-1] += " " + strings.TrimSpace(l)
				subject = false
			}
		default:
			return nil, false
		}
	}
	return out, commits >= 2
}

var (
	// hitLine is a grep -n or rg -n hit: path:line:text. The path holds no ':' and starts with no space.
	hitLine = regexp.MustCompile(`^([^\s:][^:]*?):(\d+):(.*)$`)
	// contextLine is a context line of grep -C or rg -C: path-line-text. It is tried only when hitLine fails.
	contextLine = regexp.MustCompile(`^([^\s:][^:]*?)-(\d+)-(.*)$`)
)

// groupHits groups grep -n and rg -n output by file: the path once with its hit count, then up to per hits. A line
// of any other shape (output without line numbers, a heading) leaves the output alone.
func groupHits(lines []string, per int) ([]string, bool) {
	type group struct {
		path  string
		hits  []string
		total int
	}
	var groups []*group
	at := map[string]*group{}
	for _, l := range lines {
		if l == "--" || strings.TrimSpace(l) == "" {
			continue
		}
		m := hitLine.FindStringSubmatch(l)
		if m == nil {
			if contextLine.MatchString(l) {
				continue // a context line goes with the hits it surrounds
			}
			return nil, false
		}
		g := at[m[1]]
		if g == nil {
			g = &group{path: m[1]}
			at[m[1]] = g
			groups = append(groups, g)
		}
		g.total++
		if len(g.hits) < per {
			g.hits = append(g.hits, "  "+m[2]+": "+m[3])
		}
	}
	if len(groups) == 0 {
		return nil, false
	}
	var out []string
	for _, g := range groups {
		out = append(out, g.path+" ("+strconv.Itoa(g.total)+" hits)")
		out = append(out, g.hits...)
		if more := g.total - len(g.hits); more > 0 {
			out = append(out, fmt.Sprintf("  [… %d more hits in this file]", more))
		}
	}
	return out, true
}
