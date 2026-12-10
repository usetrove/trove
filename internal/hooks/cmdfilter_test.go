package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/optimize"
	"github.com/usetrove/trove/internal/recovery"
)

const rwFilter = config.OptimizerHookCommandFilter

var filterNoteRe = regexp.MustCompile(`^\[Trove: command filter go_test kept \d+ of \d+ lines \(left out: passing tests\); full output: trove_fetch_full output_id=([0-9a-f]{16})\]`)

// verboseGoTest is `go test -v` output of a passing run, with a t.Log line in the middle that must survive.
func verboseGoTest() string {
	var b strings.Builder
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&b, "=== RUN   TestParserCase%03d\n", i)
		if i == 70 {
			b.WriteString("    parser_test.go:212: fallback to the slow path\n")
		}
		fmt.Fprintf(&b, "--- PASS: TestParserCase%03d (0.00s)\n", i)
	}
	b.WriteString("PASS\nok  \texample.com/proj/parser\t0.214s\n")
	return b.String()
}

func filterRig(t *testing.T) *rig {
	t.Helper()
	noClock(t)
	r := newRig(t, nil)
	r.snapshot(Snapshot{TroveRun: true, States: map[string]string{rwFilter: "on"}})
	r.allow(Capability{Tool: "Bash", OutputRewrite: CapYes})
	r.start()
	return r
}

func filteredStdout(t *testing.T, out string, code int) string {
	t.Helper()
	if code != 0 || out == "" {
		return ""
	}
	var resp map[string]any
	if err := json.Unmarshal(parseOut(t, out).H.Output, &resp); err != nil {
		t.Fatal(err)
	}
	if resp["interrupted"] != false || resp["isImage"] != false {
		t.Fatalf("the Bash shape must be kept: %v", resp)
	}
	return resp["stdout"].(string)
}

func TestACommandOutputIsFilteredAndItsFetchIsCharged(t *testing.T) {
	r := filterRig(t)
	full := verboseGoTest()
	out, code := r.post("claude_post_bash.json", full, false)
	stdout := filteredStdout(t, out, code)
	m := filterNoteRe.FindStringSubmatch(stdout)
	if m == nil {
		t.Fatalf("no filter note in %q; log: %s", stdout, r.hookLog())
	}
	if !strings.Contains(stdout, "    parser_test.go:212: fallback to the slow path") || !strings.Contains(stdout, "ok  \texample.com/proj/parser") {
		t.Fatalf("a line the agent needs was left out:\n%s", stdout)
	}
	if strings.Contains(stdout, "--- PASS: TestParserCase070") {
		t.Fatal("passing tests outside the last 20 lines should be left out")
	}
	rec, err := recovery.Open(filepath.Join(r.dir, "recovery"), recovery.Options{MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := rec.Get(m[1], 1, 1<<20); err != nil || strings.TrimRight(got, "\n") != strings.TrimRight(full, "\n") {
		t.Fatalf("the full output must be fetchable before the filtered one is sent: %v", err)
	}
	rewritten := false
	for _, e := range r.events() {
		rewritten = rewritten || e.Hook == rwFilter && e.Kind == KindRewritten && e.Tokens > 0
	}
	if !rewritten {
		t.Fatalf("events = %v", r.kinds())
	}

	// A fetch-back is charged to the filter, once: the fetch-back guardrail rolls it back on these.
	r.fetch(m[1])
	r.fetch(m[1])
	var fetched []event
	for _, e := range r.events() {
		if e.Kind == KindFetchedBack {
			fetched = append(fetched, e)
		}
	}
	if len(fetched) != 1 || fetched[0].Hook != rwFilter {
		t.Fatalf("fetched_back events = %+v", fetched)
	}
}

// The user's rule file switches a built-in filter off; a broken one is logged and the built-in filters keep
// applying.
func TestTheUsersCommandFiltersApply(t *testing.T) {
	r := filterRig(t)
	off := "version = 1\n[[filter]]\nname = \"go_test\"\ndisabled = true\n"
	if err := os.WriteFile(filepath.Join(r.dir, optimize.FilterRulesFile), []byte(off), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := r.post("claude_post_bash.json", verboseGoTest(), false)
	if s := filteredStdout(t, out, code); s != "" {
		t.Fatalf("go_test is switched off, yet the output changed:\n%s", s)
	}

	r = filterRig(t)
	if err := os.WriteFile(filepath.Join(r.dir, optimize.FilterRulesFile), []byte("version = 1\n[[filter]]\nname = \"Bad Name\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = r.post("claude_post_bash.json", verboseGoTest(), false)
	if s := filteredStdout(t, out, code); !filterNoteRe.MatchString(s) {
		t.Fatalf("a broken user file must leave the built-in filters on; got %q", s)
	}
	if !strings.Contains(r.hookLog(), "built-in command filters apply") {
		t.Errorf("the problem must be logged in plain words; log: %s", r.hookLog())
	}
}

// In shadow the output reaches the agent unchanged and only the estimate is recorded.
func TestCommandFilterShadowChangesNothing(t *testing.T) {
	noClock(t)
	r := newRig(t, nil)
	r.snapshot(Snapshot{TroveRun: true, States: map[string]string{rwFilter: "shadow"}})
	r.allow(Capability{Tool: "Bash", OutputRewrite: CapYes})
	r.start()
	out, code := r.post("claude_post_bash.json", verboseGoTest(), false)
	if s := filteredStdout(t, out, code); s != "" {
		t.Fatalf("shadow changed the output:\n%s", s)
	}
	would := false
	for _, e := range r.events() {
		would = would || e.Hook == rwFilter && e.Kind == KindWouldRewrite
	}
	if !would {
		t.Fatalf("events = %v", r.kinds())
	}
}
