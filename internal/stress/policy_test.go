package stress

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/technique"
)

func TestPolicyRulesCoverEveryItem(t *testing.T) {
	tbl, err := parsePolicyRules(policyRulesTOML)
	if err != nil {
		t.Fatalf("the embedded rules table does not load: %v", err)
	}
	if tbl.Window != 3 || tbl.Thresholds.LargeResultBytes != 6000 || tbl.Thresholds.BigReadBytes != 40000 {
		t.Fatalf("window or thresholds changed: %+v", tbl)
	}
	base := "window = 3\n[thresholds]\nlarge_result_bytes = 6000\nbig_read_bytes = 40000\n"
	all := `items = ["hook_output_preview", "hook_output_dedup", "hook_command_filter", "output_trimmer", "noise_normalizer", "hook_large_output",
	"hook_read_outline", "hook_read_limit", "hook_repeat_read", "hook_quiet_commands",
	"hook_cold_resume", "hook_model_switch", "hook_cold_compact"]`
	for _, tc := range []struct{ name, toml, want string }{
		{"ok", base + "[[rule]]\nname = \"x\"\nsignal = \"always\"\n" + all, ""},
		{"missing item", base + "[[rule]]\nname = \"x\"\nsignal = \"always\"\nitems = [\"hook_output_preview\"]\n", "no rule decides"},
		{"unknown item", base + "[[rule]]\nname = \"x\"\nsignal = \"always\"\nitems = [\"hook_nope\"]\n", "unknown item"},
		{"twice", base + "[[rule]]\nname = \"x\"\nsignal = \"always\"\n" + all + "\n[[rule]]\nname = \"y\"\nsignal = \"always\"\nitems = [\"hook_repeat_read\"]\n", "is in rules"},
		{"bad signal", base + "[[rule]]\nname = \"x\"\nsignal = \"vibes\"\n" + all, "unknown signal"},
		{"bad over", base + "[[rule]]\nname = \"x\"\nsignal = \"big_reads\"\nover = \"max\"\n" + all, "over must be"},
		{"no window", "[thresholds]\nlarge_result_bytes = 1\nbig_read_bytes = 1\n", "window"},
		{"unknown key", base + "colour = 1\n", "missing in the target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parsePolicyRules([]byte(tc.toml))
			if tc.want == "" && err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// reads is a table of cache-read tokens on one model, which keeps the hand arithmetic to plain sums.
func reads(n int64) tokTable {
	var v [limitfit.NTypes]int64
	v[limitfit.TCacheRead] = n
	return tokTable{"claude-sonnet-5-5": v}
}

// handSession builds one replayed session: its repo, start, signals, tasks (closed or not), and the preview's and
// the cold-resume guard's saved and overhead tokens per task. Every other item did nothing.
func handSession(index int, repo string, start int, sig sessionSignals, closed []bool, preview [][2]int64, guard []int64) replaySession {
	s := replaySession{index: index, repo: repo, start: time.Date(2026, 12, 1, start, 0, 0, 0, time.UTC), signals: sig, items: map[string][]itemTask{}}
	for _, c := range closed {
		s.tasks = append(s.tasks, taskSpan{closed: c})
	}
	for _, it := range policyItems() {
		s.items[it] = make([]itemTask, len(closed))
	}
	for k, p := range preview {
		s.items[config.OptimizerHookOutputPreview][k] = itemTask{saved: reads(p[0]), overhead: reads(p[1])}
	}
	for k, g := range guard {
		s.items[config.OptimizerHookColdResume][k] = itemTask{saved: tokTable{}, overhead: reads(g)}
	}
	return s
}

// handFixture is two repos: "heavy" (four large results per 20 calls) and "light" (none). Sessions are given out of
// order to check that the policies read them in start order.
func handFixture() []replaySession {
	heavy := sessionSignals{calls: 20, largeResults: 4}
	light := sessionSignals{calls: 20}
	return []replaySession{
		handSession(4, "light", 5, light, []bool{true}, [][2]int64{{0, 2000}}, nil),                       // L3
		handSession(0, "heavy", 1, heavy, []bool{true, false}, [][2]int64{{1000, 300}, {0, 100}}, nil),    // H1
		handSession(1, "light", 2, light, []bool{true}, [][2]int64{{0, 2000}}, nil),                       // L1
		handSession(2, "heavy", 3, sessionSignals{calls: 10}, []bool{true}, [][2]int64{{2000, 300}}, nil), // H2
		handSession(3, "light", 4, light, []bool{true}, [][2]int64{{50, 2000}}, []int64{20}),              // L2
	}
}

// The numbers below are worked out by hand from handFixture.
//
// Switching: H1 and L1 are their repos' first sessions, so everything is on. H2 reads H1 (4 large results per 20
// calls): output_heavy on, the other rules off (their signals are zero). L2 reads L1 and L3 reads L1 and L2 (no
// large results): all four signal rules off. Guards are always on.
//
//	always_on  saved 1000+0+0+2000+50+0 = 3050, overhead 300+100+2000+300+2000+20+2000 = 6720, net -3670
//	           closed tasks net (700)+(-2000)+(1700)+(50-2000-20)+(-2000) = -3570; open task -100
//	switching  L2's and L3's preview off: saved 3000, overhead 300+100+2000+300+20 = 2720, net 280
//	           closed 700-2000+1700-20 = 380; open -100
//	hindsight  preview on where its session net > 0 (H1 600, H2 1700), guards on: saved 3000,
//	           overhead 300+100+300+20 = 720, net 2280; closed 700+1700-20 = 2380; open -100
//
// Items off of 5 sessions x 12 items = 60: switching H2 4 + L2 9 + L3 9 = 22 (36.67%); hindsight H1 8 + L1 9 +
// H2 8 + L2 9 + L3 9 = 43 (71.67%). Switching keeps 3000/3050 = 98.36% of the saving and avoids 4000/6720 = 59.52%
// of the overhead; always-on's net is negative, so the richer-policy test does not apply: keep rules simple.
func TestComparePoliciesByHand(t *testing.T) {
	r := comparePolicies(handFixture(), policyRules, nil, time.Now())
	if r.Sessions != 5 || r.Repos != 2 || r.ClosedTasks != 5 || r.OpenTasks != 1 || r.SessionsWithoutRepo != 0 {
		t.Fatalf("counts: %+v", r)
	}
	want := []struct {
		name                 string
		saved, overhead, net int64
		closedNet, openNet   int64
		closedPerTask        float64
		off                  int
		offPct               float64
	}{
		{PolicyAlwaysOn, 3050, 6720, -3670, -3570, -100, -714, 0, 0},
		{PolicySwitching, 3000, 2720, 280, 380, -100, 76, 24, 36.92},
		{PolicyHindsight, 3000, 720, 2280, 2380, -100, 476, 48, 73.85},
	}
	for i, w := range want {
		p := r.Policies[i]
		if p.Name != w.name || p.SavedTokens != w.saved || p.OverheadTokens != w.overhead || p.NetTokens != w.net ||
			p.ClosedTasks.NetTokens != w.closedNet || p.OpenTasks.NetTokens != w.openNet || p.ClosedTasks.NetTokensPerTask != w.closedPerTask ||
			p.ClosedTasks.Tasks != 5 || p.OpenTasks.Tasks != 1 || p.ItemSessions != 65 || p.ItemSessionsOff != w.off || p.OffPct != w.offPct {
			t.Errorf("%s = %+v, want %+v", w.name, p, w)
		}
		if p.PlanShare != nil {
			t.Errorf("%s has a plan share without a fit", w.name)
		}
	}
	if !strings.Contains(r.Policies[2].Label, "upper bound") {
		t.Errorf("hindsight is not labeled an upper bound: %q", r.Policies[2].Label)
	}
	if got := *r.SwitchingKeepsSavingPct; got != 98.36 {
		t.Errorf("keeps saving %v, want 98.36", got)
	}
	if got := *r.SwitchingAvoidsOverheadPct; got != 59.52 {
		t.Errorf("avoids overhead %v, want 59.52", got)
	}
	if r.SwitchingKeepsNetPct != nil {
		t.Error("a share of a negative net is shown")
	}
	if r.Verdict != DecisionSimple || !strings.HasPrefix(r.Decision, "Policy decision (estimated): keep rules simple") {
		t.Errorf("decision %q (%s)", r.Decision, r.Verdict)
	}
	rules := map[string]PolicyRuleCount{}
	for _, c := range r.Rules {
		rules[c.Rule] = c
	}
	for name, w := range map[string][3]int{"output_heavy": {3, 2, 2}, "big_reads": {2, 2, 3}, "repeat_reads": {2, 2, 3}, "noisy_commands": {2, 2, 3}, "guards": {5, 2, 0}} {
		c := rules[name]
		if c.On != w[0] || c.FirstSession != w[1] || c.Off != w[2] {
			t.Errorf("rule %s: on %d (first %d), off %d; want %v", name, c.On, c.FirstSession, c.Off, w)
		}
	}
}

// A repo's first session has every item on, whatever its own signals: it has no earlier session to read. A
// session with no working directory is treated the same way.
func TestFirstSessionOfARepoIsOn(t *testing.T) {
	quiet := sessionSignals{calls: 50}
	ss := []replaySession{
		handSession(0, "a", 1, quiet, []bool{false}, [][2]int64{{0, 500}}, nil),
		handSession(1, "", 2, quiet, []bool{false}, [][2]int64{{0, 500}}, nil),
		handSession(2, "a", 3, quiet, []bool{false}, [][2]int64{{0, 500}}, nil),
	}
	r := comparePolicies(ss, policyRules, nil, time.Now())
	sw := r.Policies[1]
	// Only the third session (a's second) is decided from history: ten hook items off, the guards on.
	if sw.ItemSessionsOff != 10 || sw.OverheadTokens != 1000 {
		t.Fatalf("switching: off %d, overhead %d; want 10 and 1000", sw.ItemSessionsOff, sw.OverheadTokens)
	}
	if r.SessionsWithoutRepo != 1 || r.Repos != 1 {
		t.Fatalf("repos %d, without %d", r.Repos, r.SessionsWithoutRepo)
	}
	for _, c := range r.Rules {
		if c.FirstSession != 2 {
			t.Errorf("rule %s: %d first-session decisions, want 2", c.Rule, c.FirstSession)
		}
	}
}

func TestPolicyDecision(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	pol := func(saved, overhead, net int64) PolicyResult {
		return PolicyResult{SavedTokens: saved, OverheadTokens: overhead, NetTokens: net}
	}
	for _, tc := range []struct {
		name    string
		a, b, c PolicyResult
		keep    *float64
		avoid   *float64
		want    string
	}{
		{"nothing acted", pol(0, 500, -500), pol(0, 100, -100), pol(0, 0, 0), nil, f(80), DecisionNone},
		{"always-on wins", pol(1000, 100, 900), pol(800, 50, 750), pol(1000, 50, 950), f(80), f(50), DecisionAlwaysOn},
		{"tie goes to always-on", pol(1000, 100, 900), pol(950, 50, 900), pol(1000, 50, 950), f(95), f(50), DecisionAlwaysOn},
		{"richer", pol(1000, 900, 100), pol(950, 800, 150), pol(1000, 600, 400), f(95), f(11.1), DecisionRicher},
		{"simple", pol(1000, 600, 400), pol(950, 200, 750), pol(1000, 150, 850), f(95), f(66.7), DecisionSimple},
		{"keeps too little", pol(1000, 600, 400), pol(800, 100, 700), pol(1000, 100, 900), f(80), f(83.3), DecisionNone},
		{"avoids too little", pol(1000, 600, 400), pol(950, 500, 450), pol(1000, 450, 550), f(95), f(16.7), DecisionNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := PolicyReport{Sessions: 1, Policies: []PolicyResult{tc.a, tc.b, tc.c}, SwitchingKeepsSavingPct: tc.keep, SwitchingAvoidsOverheadPct: tc.avoid}
			got, line := policyDecision(r)
			if got != tc.want || !strings.HasPrefix(line, "Policy decision (estimated): "+tc.want) {
				t.Fatalf("got %q (%s), want %q", got, line, tc.want)
			}
		})
	}
}

// With a usable fit the net is a share of the 5-hour limit. The fit here weighs only cache reads, at 10 percentage
// points per million (reps at 5 and 15, so the 90% interval of a figure x is 0.55x to 1.45x). Switching saved 3000
// and paid 2720 tokens: 0.03 - 0.0272 = 0.0028 points, interval 0.55*0.03 - 1.45*0.0272 = -0.02294 to
// 1.45*0.03 - 0.55*0.0272 = 0.02854. Its closed tasks netted 380 tokens (3000 - 2620) over 5 tasks.
func TestPlanShareFromTheLimitFit(t *testing.T) {
	w := func(x float64) []limitfit.Weight {
		ws := make([]limitfit.Weight, limitfit.NTypes)
		ws[limitfit.TCacheRead].Range = limitfit.Range{Point: x}
		return ws
	}
	fit := &limitfit.Result{FiveHour: limitfit.MeterFit{Meter: limitfit.FiveHour, Tier: limitfit.TierFit, Weights: w(10),
		Reps: [][]float64{{0, 0, 5, 0, 0}, {0, 0, 15, 0, 0}}}, Week: limitfit.MeterFit{Tier: limitfit.TierNone}}
	r := comparePolicies(handFixture(), policyRules, fit, time.Now())
	sw := r.Policies[1].PlanShare
	if sw == nil || sw.FiveHour == nil || sw.Week != nil {
		t.Fatalf("plan share %+v", sw)
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-6 }
	n := sw.FiveHour.Net
	if !near(n.Point, 0.0028) || !near(n.Lo, -0.02294) || !near(n.Hi, 0.02854) {
		t.Fatalf("net share %+v", n)
	}
	// Closed tasks: saved 3000 (0.03), paid 2620 (0.0262): 0.0038 over 5 tasks.
	if c := sw.FiveHour.PerClosedTask; c == nil || !near(c.Point, 0.0038/5) {
		t.Fatalf("per closed task %+v", c)
	}
	if sw.FiveHour.Basis != limitfit.BasisText[limitfit.BasisFit] || !strings.Contains(r.PlanShare, "estimated from your limit fit") {
		t.Fatalf("basis %q, note %q", sw.FiveHour.Basis, r.PlanShare)
	}
}

// policyLog writes one session log in repo cwd: a prompt, calls Bash calls with outputs of outBytes each, and a git
// commit after the first half, so the session has a closed task and an open one.
func policyLog(t *testing.T, dir, name, cwd string, start time.Time, calls, outBytes int) {
	t.Helper()
	var b bytes.Buffer
	at := start
	enc := func(v map[string]any) {
		at = at.Add(10 * time.Second)
		v["timestamp"] = at.Format(time.RFC3339Nano)
		v["cwd"] = cwd
		v["sessionId"] = name
		line, _ := json.Marshal(v)
		b.Write(line)
		b.WriteByte('\n')
	}
	usage := map[string]any{"input_tokens": 100, "output_tokens": 50, "cache_read_input_tokens": 40000, "cache_creation_input_tokens": 500}
	call := func(i int, cmd, out string) {
		id := fmt.Sprintf("toolu_%s_%d", name, i)
		enc(map[string]any{"type": "assistant", "requestId": fmt.Sprintf("req_%s_%d", name, i), "message": map[string]any{"role": "assistant",
			"model": "claude-sonnet-5-5", "usage": usage, "content": []any{map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": cmd}}}}})
		enc(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "content": out}}}})
	}
	enc(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "work on it " + canary}})
	for i := 0; i < calls; i++ {
		var out strings.Builder
		for l := 0; out.Len() < outBytes; l++ {
			fmt.Fprintf(&out, "ok  \texample.com/work/pkg%03d\t0.%02ds %s\n", l, l%100, canary)
		}
		call(i, fmt.Sprintf("go test ./pkg%d/...", i), out.String())
		if i == calls/2 {
			call(1000+i, "git commit -m 'step "+canary+"'", "[main abc123] step\n 1 file changed\n")
		}
	}
	enc(map[string]any{"type": "assistant", "requestId": "req_" + name + "_end", "message": map[string]any{"role": "assistant",
		"model": "claude-sonnet-5-5", "usage": usage, "content": []any{map[string]any{"type": "text", "text": "done " + canary}}}})
	if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writePolicyLogs writes two repos of three sessions each: one with large outputs on every call, one with small.
func writePolicyLogs(t *testing.T, dir string) (heavyCwd, lightCwd string) {
	heavyCwd, lightCwd = "/work/"+canary+"/heavy", "/work/"+canary+"/light"
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		policyLog(t, dir, fmt.Sprintf("heavy-%d", i), heavyCwd, t0.Add(time.Duration(2*i)*time.Hour), 6, 9000)
		policyLog(t, dir, fmt.Sprintf("light-%d", i), lightCwd, t0.Add(time.Duration(2*i+1)*time.Hour), 6, 200)
	}
	return heavyCwd, lightCwd
}

func TestReplayPoliciesOnLogs(t *testing.T) {
	dir := t.TempDir()
	heavyCwd, lightCwd := writePolicyLogs(t, dir)
	before := snapshotDir(t, dir)

	r, err := ReplayPolicies(dir, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.Sessions != 6 || r.Repos != 2 || r.SessionsWithoutRepo != 0 {
		t.Fatalf("sessions %d, repos %d, without %d", r.Sessions, r.Repos, r.SessionsWithoutRepo)
	}
	// Each session's commit ends a task; the rest of the session is open.
	if r.ClosedTasks != 6 || r.OpenTasks != 6 {
		t.Fatalf("closed %d, open %d", r.ClosedTasks, r.OpenTasks)
	}
	var heavy PolicyRuleCount
	for _, c := range r.Rules {
		if c.Rule == "output_heavy" {
			heavy = c
		}
		if c.FirstSession != 2 {
			t.Errorf("rule %s: %d first-session decisions, want one per repo", c.Rule, c.FirstSession)
		}
	}
	// The heavy repo's later sessions keep the output items on; the light repo's turn them off.
	if heavy.On != 4 || heavy.Off != 2 {
		t.Fatalf("output_heavy on %d, off %d; want 4 and 2", heavy.On, heavy.Off)
	}
	a, b, c := r.Policies[0], r.Policies[1], r.Policies[2]
	if a.SavedTokens == 0 || b.SavedTokens > a.SavedTokens || b.OverheadTokens >= a.OverheadTokens || c.NetTokens < b.NetTokens || c.NetTokens < a.NetTokens {
		t.Fatalf("policies out of order: A %+v, B %+v, C %+v", a, b, c)
	}
	if a.ClosedTasks.NetTokens+a.OpenTasks.NetTokens != a.NetTokens {
		t.Fatalf("closed and open tasks do not add up to the total: %+v", a)
	}
	if !strings.HasPrefix(r.Decision, "Policy decision (estimated): ") || r.Verdict == "" {
		t.Fatalf("decision %q", r.Decision)
	}
	// No fit: tokens only, and the report says why.
	for _, p := range r.Policies {
		if p.PlanShare != nil {
			t.Fatalf("%s has a plan share without a fit", p.Name)
		}
	}
	if !strings.HasPrefix(r.PlanShare, "No plan share: ") {
		t.Fatalf("plan share note %q", r.PlanShare)
	}
	text := PolicyText(r)
	if !strings.Contains(text, "No plan share: ") || strings.Contains(text, "limit: net") {
		t.Fatalf("the no-fit text shows a plan share:\n%s", text)
	}

	// Canary: nothing from the logs in the whole output, JSON or text: no text, no path, no working directory,
	// no session id, no repo hash.
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{string(js), text} {
		for _, bad := range []string{canary, heavyCwd, lightCwd, dir, "heavy-0", "light-1", "req_", "toolu_", "step "} {
			if strings.Contains(out, bad) {
				t.Fatalf("output holds %q", bad)
			}
		}
	}
	if !strings.Contains(string(js), `"label":"estimated"`) {
		t.Fatal("the report is not labeled estimated")
	}
	// The shared tool definitions are charged once per session here, so the hook replay's per-hook line is left out.
	if !strings.Contains(text, "charged once per session") || strings.Contains(text, limitToolDefsPerHook) {
		t.Fatalf("the limits do not say how the shared tool definitions are charged:\n%s", text)
	}
	if after := snapshotDir(t, dir); after != before {
		t.Fatal("the replay changed the logs")
	}
}

// The repo key is the working directory hashed under a salt made for the run: it never appears in the output, and
// two runs do not share it.
func TestRepoKeyIsSaltedPerRun(t *testing.T) {
	if a, b := runSalt(), runSalt(); a == b {
		t.Fatal("two runs share a salt")
	}
	dir := t.TempDir()
	writePolicyLogs(t, dir)
	sum, err := replayLogs(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(sum)
	for _, s := range sum.sessions {
		if s.repo == "" || strings.Contains(string(js), s.repo) {
			t.Fatalf("repo key %q missing or in the output", s.repo)
		}
	}
}

// snapshotDir is every file's name, size and content hash under dir.
func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %d %s\n", e.Name(), len(data), shortHash(string(data)))
	}
	return b.String()
}

// The replay keeps the shared tool definitions apart: the four hooks that rely on them carry none of their cost in
// their own per-task entries, and each session holds the cost once, equal to the hook replay's standalone charge.
func TestReplayKeepsTheSharedToolDefinitionsApart(t *testing.T) {
	dir := t.TempDir()
	writePolicyLogs(t, dir)
	sum, err := replayLogs(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	sharers := []string{config.OptimizerOutputTrimmer, config.OptimizerHookOutputDedup, config.OptimizerHookReadOutline, config.OptimizerHookOutputPreview}
	for _, s := range sum.sessions {
		cost := -itemNet(s.shared[technique.SharedMCPToolDefs])
		if cost <= 0 || len(s.shared) != 1 {
			t.Fatalf("session %d: shared costs %v", s.index, s.shared)
		}
		for _, it := range sharers {
			for _, x := range s.items[it] {
				if tokTotal(x.overhead) != 0 {
					t.Fatalf("session %d: %s carries %d overhead tokens of its own; its only overhead is the shared definitions", s.index, it, tokTotal(x.overhead))
				}
			}
		}
	}
}

// sharedSession is handSession with the preview's saving given per task and the shared tool definitions costing
// cost tokens in each task.
func sharedSession(index, start int, saved, cost []int64) replaySession {
	light := sessionSignals{calls: 20}
	closed := make([]bool, len(saved))
	for k := range closed {
		closed[k] = true
	}
	s := handSession(index, "r", start, light, closed, nil, nil)
	s.shared = map[string][]itemTask{}
	for k := range saved {
		s.items[config.OptimizerHookOutputPreview][k] = itemTask{saved: reads(saved[k]), overhead: tokTable{}}
		s.shared[technique.SharedMCPToolDefs] = append(s.shared[technique.SharedMCPToolDefs], itemTask{saved: tokTable{}, overhead: reads(cost[k])})
	}
	return s
}

// Worked by hand. S1 is the repo's first session, so switching has everything on; S2 reads S1 (no large results),
// so switching turns the output items and the outline off, and with them every hook that needs the definitions.
//
//	always_on  S1 saved 1000, the definitions once: 300 (not four times 300); S2 saved 100, overhead 300.
//	           saved 1100, overhead 600, net 500.
//	switching  S1 as always-on; S2 nothing on that needs the definitions, so nothing paid. saved 1000, overhead
//	           300, net 700.
//	hindsight  S1: the preview saves 1000 > 300, so it stays on. S2: the preview's 100 does not cover 300, so the
//	           group is off. saved 1000, overhead 300, net 700.
func TestSharedOverheadIsPaidOncePerSession(t *testing.T) {
	ss := []replaySession{sharedSession(0, 1, []int64{1000}, []int64{300}), sharedSession(1, 2, []int64{100}, []int64{300})}
	r := comparePolicies(ss, policyRules, nil, time.Now())
	want := [][3]int64{{1100, 600, 500}, {1000, 300, 700}, {1000, 300, 700}}
	for i, p := range r.Policies {
		if got := [3]int64{p.SavedTokens, p.OverheadTokens, p.NetTokens}; got != want[i] {
			t.Errorf("%s: saved, overhead, net = %v, want %v", p.Name, got, want[i])
		}
	}
	// Hindsight's S2: the preview's own net is positive, but the group is off because together it cannot pay.
	var off int
	for _, o := range r.Policies[2].Off {
		if o.Item == config.OptimizerHookOutputPreview {
			off = o.SessionsOff
		}
	}
	if off != 1 {
		t.Errorf("hindsight has the preview off in %d sessions, want 1", off)
	}
}
