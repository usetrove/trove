package optimize

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// filterCase is one fixture in testdata/cmdfilter: the first line is "$ <command>", the rest is the command's output
// as a terminal would show it. The fixtures are made up but shaped like the real tools' output.
type filterCase struct {
	name, command, output string
}

func filterCases(t *testing.T) []filterCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "cmdfilter", "*.in"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	var out []filterCase
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // test fixture
		if err != nil {
			t.Fatal(err)
		}
		first, rest, _ := strings.Cut(string(b), "\n")
		out = append(out, filterCase{name: strings.TrimSuffix(filepath.Base(p), ".in"), command: strings.TrimPrefix(first, "$ "), output: rest})
	}
	return out
}

func bashCall(command string) ToolCall {
	in, _ := json.Marshal(map[string]string{"command": command})
	return ToolCall{Name: "Bash", Input: in}
}

func runFilter(c filterCase) (string, Report) {
	res, rep := CommandFilter{}.TransformOutput(context.Background(), bashCall(c.command), ToolOutput{Parts: []Part{{Text: c.output}}}, Session{})
	return res.Parts[0].Text, rep
}

// The golden files hold what the agent sees for each fixture; "(unchanged)" when the filter leaves it alone.
// Regenerate with UPDATE_GOLDEN=1 after reviewing the change.
func TestCommandFilterGolden(t *testing.T) {
	for _, c := range filterCases(t) {
		t.Run(c.name, func(t *testing.T) {
			got, _ := runFilter(c)
			if got == c.output {
				got = "(unchanged)\n"
			} else {
				got += "\n"
			}
			path := filepath.Join("testdata", "cmdfilter", c.name+".golden")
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

// The hard rules hold for every fixture the filter changes: the note comes first and names the stored original, the
// last 20 lines are kept as they were, every line that reports a failure survives, the original is handed over to be
// stored, and the result is smaller.
func TestCommandFilterHardRules(t *testing.T) {
	changed := 0
	for _, c := range filterCases(t) {
		got, rep := runFilter(c)
		wantChange := !strings.HasSuffix(c.name, "_unchanged")
		if (got != c.output) != wantChange {
			t.Errorf("%s: changed = %v, want %v", c.name, got != c.output, wantChange)
			continue
		}
		if !wantChange {
			if len(rep.Originals) != 0 {
				t.Errorf("%s: nothing changed, so nothing may be stored", c.name)
			}
			continue
		}
		changed++
		lines := strings.Split(got, "\n")
		if !filterMarker.MatchString(lines[0]) {
			t.Errorf("%s: the first line is not the note: %q", c.name, lines[0])
		}
		if ids := FilterIDs(got); len(ids) != 1 || ids[0] != recoveryID(c.output) {
			t.Errorf("%s: FilterIDs = %v, want the original's id", c.name, ids)
		}
		in := strings.Split(strings.TrimRight(c.output, "\n"), "\n")
		tail := strings.Join(in[len(in)-filterKeepTail:], "\n")
		if !strings.HasSuffix(got, tail) {
			t.Errorf("%s: the last %d lines were not kept as they were", c.name, filterKeepTail)
		}
		for _, l := range in {
			if IsFailureLine(l) && !containsLine(lines, l) {
				t.Errorf("%s: the failure line %q was left out", c.name, l)
				break // a transform keeps only the first; checked again below
			}
		}
		if len(rep.Originals) != 1 || rep.Originals[0] != c.output {
			t.Errorf("%s: the whole output must be handed over to be stored", c.name)
		}
		if len(got) > len(c.output)*(100-filterMinSavePercent)/100 {
			t.Errorf("%s: %d bytes from %d saves too little", c.name, len(got), len(c.output))
		}
		again, _ := runFilter(c)
		if again != got {
			t.Errorf("%s: the same output must give the same bytes", c.name)
		}
	}
	if changed < 8 {
		t.Fatalf("only %d fixtures were filtered", changed)
	}
}

func containsLine(lines []string, l string) bool {
	for _, x := range lines {
		if x == l {
			return true
		}
	}
	return false
}

// The adversarial fixtures: the line the agent needs sits in the middle of what the filter leaves out, and must
// survive.
func TestCommandFilterKeepsTheLineInTheMiddle(t *testing.T) {
	cases := map[string][]string{
		"go_test_failure_in_middle":   {"    pricing_test.go:150: got total 1999, want 2000", "--- FAIL: TestPricingCase30 (0.01s)"},
		"go_test_pass":                {"    pricing_test.go:123: fallback path used: cache disabled"},
		"pip_install_error_in_middle": {"ERROR: pip's dependency resolver does not currently take into account all the packages that are installed. This behaviour is the source of the following dependency conflicts.", "package7 1.7.0 requires package22<1.20, but you have package22 1.22.0 which is incompatible."},
		"rg_hits_failure_capped":      {"internal/pricing/round.go:40:\t// FAILED rounding left a NullPointerException here once"},
		"pytest_pass":                 {"  /work/app/models.py:41: DeprecationWarning: datetime.utcnow() is deprecated"},
		"npm_install":                 {"npm WARN deprecated inflight@1.0.6: This module is not supported, and leaks memory."},
	}
	all := map[string]filterCase{}
	for _, c := range filterCases(t) {
		all[c.name] = c
	}
	for name, want := range cases {
		c, ok := all[name]
		if !ok {
			t.Fatalf("no fixture %s", name)
		}
		got, _ := runFilter(c)
		if got == c.output {
			t.Errorf("%s: not filtered, so the case tests nothing", name)
			continue
		}
		for _, w := range want {
			if !containsLine(strings.Split(got, "\n"), w) {
				t.Errorf("%s: %q did not survive:\n%s", name, w, got)
			}
		}
	}
}

func TestCommandFilterLeavesErrorsAndOtherToolsAlone(t *testing.T) {
	c := filterCases(t)[0]
	out := ToolOutput{Parts: []Part{{Text: c.output}}, IsError: true}
	res, rep := CommandFilter{}.TransformOutput(context.Background(), bashCall(c.command), out, Session{})
	if res.Parts[0].Text != c.output || rep.Name != "" {
		t.Error("an error result must reach the agent whole")
	}
	res, _ = CommandFilter{}.TransformOutput(context.Background(), ToolCall{Name: "PowerShell", Input: bashCall(c.command).Input}, ToolOutput{Parts: []Part{{Text: c.output}}}, Session{})
	if res.Parts[0].Text != c.output {
		t.Error("only Bash is filtered")
	}
}

func TestSimpleCommand(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"go test ./...", "go test ./...", true},
		{"cd /repo && go test ./...", "go test ./...", true},
		{"cd a && cd b && GOFLAGS=-mod=mod CGO_ENABLED=0 go test ./...", "go test ./...", true},
		{"go test ./... 2>&1", "go test ./... 2>&1", true},
		{"go test -run 'TestA|TestB' ./...", "go test -run 'TestA|TestB' ./...", true},
		{`go test -run "TestA|TestB" ./...`, `go test -run "TestA|TestB" ./...`, true},
		{"go test ./... | tail", "", false},
		{"go test ./... || true", "", false},
		{"go vet ./... && go test ./...", "", false},
		{"go test ./...; echo $?", "", false},
		{"go test ./... > out.txt", "", false},
		{"go test ./... &", "", false},
		{"go test $(go list ./...)", "", false},
		{"go test `go list ./...`", "", false},
		{"go test 'unclosed", "", false},
		{`go test \| x`, "", false},
		{"go test ./a\ngo test ./b", "", false},
		{"cd /repo", "", false},
		{"", "", false},
	} {
		got, ok := simpleCommand(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("simpleCommand(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBuiltinFiltersAreValid(t *testing.T) {
	set, err := BuiltinFilters()
	if err != nil {
		t.Fatal(err)
	}
	want := "go_test,pytest,jest,cargo_test,git_log,search_hits,package_install"
	if got := strings.Join(set.Names(), ","); got != want {
		t.Errorf("built-in filters %s, want %s", got, want)
	}
	for _, tc := range []struct{ command, filter string }{
		{"go test -v ./...", "go_test"},
		{"python3 -m pytest -q tests", "pytest"},
		{"uv run pytest", "pytest"},
		{"npx vitest run", "jest"},
		{"npm test", "jest"},
		{"pnpm run test", "jest"},
		{"cargo test --workspace", "cargo_test"},
		{"cargo nextest run", "cargo_test"},
		{"git --no-pager log -n 5", "git_log"},
		{"rg -n foo src", "search_hits"},
		{"grep -rn foo .", "search_hits"},
		{"npm ci", "package_install"},
		{"pip install -r requirements.txt", "package_install"},
		{"go mod download", "package_install"},
		{"docker build -t x .", "package_install"},
		{"./gradlew build", "package_install"},
	} {
		f, ok := set.match(tc.command)
		if !ok || f.Name != tc.filter {
			t.Errorf("%q matched %q (%v), want %q", tc.command, f.Name, ok, tc.filter)
		}
	}
	for _, c := range []string{"go vet ./...", "git status", "ls -la", "npm run build", "cat go.test"} {
		if f, ok := set.match(c); ok {
			t.Errorf("%q matched %s; it should match none", c, f.Name)
		}
	}
}

func TestParseFilterRulesRejectsBadFiles(t *testing.T) {
	for _, tc := range []struct{ name, toml, want string }{
		{"version", "version = 2\n", "version 2"},
		{"unknown field", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ncommands = ['^x']\ndrop = ['a']\ncolour = 1\n", "could not read"},
		{"bad name", "version = 1\n[[filter]]\nname = \"Go Test\"\n", "not valid"},
		{"no what", "version = 1\n[[filter]]\nname = \"x\"\ncommands = ['^x']\ndrop = ['a']\n", "needs `what`"},
		{"no commands", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ndrop = ['a']\n", "lists no commands"},
		{"nothing to do", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ncommands = ['^x']\n", "neither drops"},
		{"transform", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ncommands = ['^x']\ntransform = \"summarize\"\n", "transform \"summarize\""},
		{"per file", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ncommands = ['^x']\ntransform = \"group_hits\"\nmax_per_file = 500\n", "max_per_file 500"},
		{"bad command regex", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ncommands = ['(']\ndrop = ['a']\n", "command pattern"},
		{"bad drop regex", "version = 1\n[[filter]]\nname = \"x\"\nwhat = \"y\"\ncommands = ['^x']\ndrop = ['[']\n", "drop pattern"},
		{"twice", "version = 1\n[[filter]]\nname = \"x\"\ndisabled = true\n[[filter]]\nname = \"x\"\ndisabled = true\n", "listed twice"},
	} {
		_, err := ParseFilterRules([]byte(tc.toml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one containing %q", tc.name, err, tc.want)
		}
	}
}

func TestUserFiltersOverrideTheBuiltIns(t *testing.T) {
	dir := t.TempDir()
	user := `version = 1
[[filter]]
name = "go_test"
disabled = true

[[filter]]
name = "make_quiet"
what = "entering and leaving directories"
commands = ['^make\b']
drop = ['^make\[\d+\]: (?:Entering|Leaving) directory']
`
	if err := os.WriteFile(filepath.Join(dir, FilterRulesFile), []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := LoadFilters(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "make_quiet,pytest,jest,cargo_test,git_log,search_hits,package_install" {
		t.Errorf("filters %s", got)
	}
	if _, ok := set.match("go test ./..."); ok {
		t.Error("the user switched go_test off")
	}

	// A broken user file is reported, and the built-in filters still apply: a typo never switches the hard rules
	// or the shipped filters off.
	if err := os.WriteFile(filepath.Join(dir, FilterRulesFile), []byte("version = 1\n[[filter]]\nname = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err = LoadFilters(dir)
	if err == nil || !strings.Contains(err.Error(), "built-in command filters apply") {
		t.Errorf("error %v", err)
	}
	if set == nil || len(set.Names()) != 7 {
		t.Error("the built-in filters must still apply")
	}

	set, err = LoadFilters(t.TempDir())
	if err != nil || len(set.Names()) != 7 {
		t.Errorf("no user file: %v, %v", set, err)
	}
}

// The user's set is what TransformOutput uses when the session carries one.
func TestCommandFilterUsesTheSessionsRules(t *testing.T) {
	var c filterCase
	for _, x := range filterCases(t) {
		if x.name == "go_test_pass" {
			c = x
		}
	}
	base, _ := BuiltinFilters()
	off, err := ParseFilterRules([]byte("version = 1\n[[filter]]\nname = \"go_test\"\ndisabled = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := Session{CommandFilters: base.WithOverrides(off)}
	res, _ := CommandFilter{}.TransformOutput(context.Background(), bashCall(c.command), ToolOutput{Parts: []Part{{Text: c.output}}}, s)
	if res.Parts[0].Text != c.output {
		t.Error("a filter the user switched off still acted")
	}
}

func filterOn() config.Config {
	cfg := config.Default()
	cfg.Optimize.BudgetMS = 1000
	cfg.Optimizers[config.OptimizerHookCommandFilter] = config.StateOn
	return cfg
}

// Through the engine: on stores the original before the filtered text leaves, and the note names it; without a
// recovery store "on" runs as shadow and changes nothing.
func TestCommandFilterThroughTheEngine(t *testing.T) {
	var c filterCase
	for _, x := range filterCases(t) {
		if x.name == "go_test_failure_in_middle" {
			c = x
		}
	}
	only := func(n string) string {
		if n == config.OptimizerHookCommandFilter {
			return config.StateOn
		}
		return config.StateOff
	}
	store := &memRecovery{}
	e := New(Options{Config: filterOn(), Getenv: func(string) string { return "" }, Recovery: store})
	out, reps := e.TransformToolOutput(context.Background(), bashCall(c.command), ToolOutput{Parts: []Part{{Text: c.output}}}, Session{State: only})
	if len(reps) != 1 || !reps[0].Changed || reps[0].BytesRemoved <= 0 || reps[0].State != config.StateOn {
		t.Fatalf("reports %+v", reps)
	}
	id := recoveryID(c.output)
	if store.got[id] != c.output || !strings.Contains(out.Parts[0].Text, "output_id="+id) {
		t.Fatal("the original must be stored, byte for byte, under the id the note names")
	}

	e = New(Options{Config: filterOn(), Getenv: func(string) string { return "" }})
	out, reps = e.TransformToolOutput(context.Background(), bashCall(c.command), ToolOutput{Parts: []Part{{Text: c.output}}}, Session{State: only})
	if out.Parts[0].Text != c.output || len(reps) != 1 || reps[0].State != config.StateShadow || !reps[0].Changed {
		t.Fatalf("without a recovery store it must only estimate: %+v", reps)
	}
}

// The note's own pattern must accept every built-in filter's words, or a fetch-back would not be attributed.
func TestFilterNoteMatchesEveryBuiltIn(t *testing.T) {
	set, _ := BuiltinFilters()
	for _, f := range set.filters {
		note := "[Trove: command filter " + f.Name + " kept 3 of 90 lines (left out: " + f.What + "); full output: trove_fetch_full output_id=0123456789abcdef]"
		if !filterMarker.MatchString(note) || !regexp.MustCompile(`^[A-Za-z0-9 ,.'-]+$`).MatchString(f.What) {
			t.Errorf("%s: the note %q is not recognised", f.Name, note)
		}
	}
}
