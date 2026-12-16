package autopilot

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/setup"
	"github.com/usetrove/trove/internal/store"
)

// seedMain stores n main-conversation sessions whose requests follow each other after gaps (minutes). After a gap
// past the lifetime the 40,000-token prompt is written again in full; otherwise it is read.
func seedMain(t *testing.T, db *store.DB, prefix string, n int, start time.Time, gaps []int, oneHour bool, plan string) map[string]bool {
	t.Helper()
	const prompt = 40_000
	ttl := 5
	if oneHour {
		ttl = 60
	}
	keys := map[string]bool{}
	k := 0
	put := func(session string, at time.Time, write, read int64) {
		k++
		w5, w1 := write, int64(0)
		if oneHour {
			w5, w1 = 0, write
		}
		if _, err := db.Exec(`INSERT INTO history_requests (request_key, source, session_key, sidechain, ts, model, plan,
			cache_write_5m, cache_write_1h, cache_read) VALUES (?, 'claude_code', ?, 0, ?, 'claude-sonnet-5-5', ?, ?, ?, ?)`,
			fmt.Sprintf("%s-%d", prefix, k), session, at.UnixMilli(), plan, w5, w1, read); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < n; i++ {
		session := fmt.Sprintf("%s%d", prefix, i)
		keys[session] = true
		at := start.Add(time.Duration(i) * 3 * time.Hour)
		put(session, at, prompt, 0)
		for _, g := range gaps {
			at = at.Add(time.Duration(g) * time.Minute)
			if g > ttl {
				put(session, at, prompt, 0)
			} else {
				put(session, at, 200, prompt)
			}
		}
	}
	return keys
}

// pausing is a history where the one-hour cache clearly pays: eight pauses of 20 minutes a session, each of which
// costs a five-minute cache a full rewrite, against one first write that both lifetimes pay.
var pausing = []int{20, 2, 20, 2, 20, 2, 20, 2, 20, 2, 20, 2, 20, 2, 20, 2}

type repoFx struct {
	db      *store.DB
	dir     string
	home    string
	project string
	local   string
	deps    RepoDeps
}

const repoKey = "r1"

func newRepoFx(t *testing.T) *repoFx {
	t.Helper()
	db, dir := open(t)
	home := t.TempDir()
	claude := filepath.Join(home, ".claude")
	project := filepath.Join(t.TempDir(), "proj") // not in a git repository
	for _, d := range []string{claude, project} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tbl, err := pricing.Default()
	if err != nil {
		t.Fatal(err)
	}
	fe := &fixer.Env{Home: home, ProjectDir: project, ClaudeDir: claude, DataDir: dir, DB: db.DB,
		Getenv: func(string) string { return "" }, Cfg: config.Default().Fixer, ManagedFiles: []string{filepath.Join(home, "managed-settings.json")}}
	f := config.AutopilotFile{Enabled: true, Policy: config.AutopilotPolicy, ConsentedAt: t0.UnixMilli(),
		RepoSettingsPolicy: config.AutopilotRepoSettingsPolicy, RepoSettingsConsentedAt: t0.UnixMilli(), Entries: map[string]config.AutopilotEntry{}}
	if err := config.SaveAutopilot(dir, f); err != nil {
		t.Fatal(err)
	}
	return &repoFx{db: db, dir: dir, home: home, project: project, local: filepath.Join(project, ".claude", "settings.local.json"),
		deps: RepoDeps{DB: db, Fixer: fe, Pricing: tbl, SessionID: "ending", RepoKey: repoKey, APIKey: true, Sessions: map[string]bool{}}}
}

func (x *repoFx) seed(t *testing.T, prefix string, start time.Time, gaps []int, oneHour bool, plan string) {
	t.Helper()
	for k := range seedMain(t, x.db, prefix, 24, start, gaps, oneHour, plan) {
		x.deps.Sessions[k] = true
	}
}

func (x *repoFx) advance(t *testing.T, at time.Time, name string) config.AutopilotSetting {
	t.Helper()
	x.deps.Fixer.Now = at
	if _, err := AdvanceRepoSettings(context.Background(), x.dir, x.deps, at); err != nil {
		t.Fatal(err)
	}
	f, err := config.LoadAutopilot(x.dir)
	if err != nil {
		t.Fatal(err)
	}
	return f.Repos[repoKey].Items[name]
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestRepoCacheTTLSetsOneHour(t *testing.T) {
	x := newRepoFx(t)
	write(t, x.local, "{\n  \"permissions\": {\n    \"allow\": []\n  }\n}\n")
	x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
	st := x.advance(t, t0, fixer.RepoCacheTTL)
	if st.State != config.AutopilotOn || st.FixID == "" || !strings.Contains(st.Reason, "(estimated)") {
		t.Fatalf("state %q fix %q reason %q", st.State, st.FixID, st.Reason)
	}
	if len(st.Keys) != 1 || st.Keys[0] != "promptCacheTtl" {
		t.Fatalf("owned keys %v", st.Keys)
	}
	got := read(t, x.local)
	if !strings.Contains(got, `"promptCacheTtl": "1h"`) || !strings.Contains(got, `"permissions"`) {
		t.Fatalf("local settings:\n%s", got)
	}
	if st.Estimate == nil || st.Estimate.Label != "estimated" || st.Estimate.NetUSD <= 0 {
		t.Fatalf("estimate %+v", st.Estimate)
	}
	// No path is stored in autopilot.json (rule 7).
	if raw, _ := os.ReadFile(filepath.Join(x.dir, "autopilot.json")); strings.Contains(string(raw), x.project) {
		t.Fatal("autopilot.json holds the repo's path")
	}
	// The change is recorded like a `trove fix`, so `trove undo` can reverse it.
	if own, err := fixer.FixInPlace(context.Background(), x.deps.Fixer, st.FixID); err != nil || !own {
		t.Fatalf("fix not in place: %v %v", own, err)
	}
	// `trove status` shows what was set in this repo, why, and how to undo it.
	f, _ := config.LoadAutopilot(x.dir)
	text := RepoStatusOf(f, repoKey).Text()
	for _, want := range []string{"repo_cache_ttl", "on [" + st.FixID + "]", "set promptCacheTtl=1h in this repo for new sessions", "(estimated)", "trove undo " + st.FixID} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q:\n%s", want, text)
		}
	}
	// Judged again within six hours: nothing moves.
	if _, err := AdvanceRepoSettings(context.Background(), x.dir, x.deps, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestRepoCacheTTLNeverOverUserKey(t *testing.T) {
	const keep = "{\n  \"promptCacheTtl\": \"5m\"\n}\n"
	cases := []struct {
		name    string
		prepare func(x *repoFx)
		env     map[string]string
		because string
	}{
		{name: "local file", prepare: func(x *repoFx) { write(t, x.local, keep) }, because: "promptCacheTtl is set in this repo's local Claude Code settings"},
		{name: "shared file", prepare: func(x *repoFx) { write(t, filepath.Join(x.project, ".claude", "settings.json"), keep) }, because: "this repo's shared"},
		{name: "user file", prepare: func(x *repoFx) { write(t, filepath.Join(x.home, ".claude", "settings.json"), keep) }, because: "your Claude Code user settings"},
		{name: "managed file", prepare: func(x *repoFx) { write(t, filepath.Join(x.home, "managed-settings.json"), keep) }, because: "your organization's managed"},
		{name: "variable", env: map[string]string{"CLAUDE_CODE_PROMPT_CACHE_TTL": "5m"}, because: "you set CLAUDE_CODE_PROMPT_CACHE_TTL in your environment"},
		{name: "forced five minutes", env: map[string]string{"FORCE_PROMPT_CACHING_5M": "1"}, because: "FORCE_PROMPT_CACHING_5M"},
		{name: "variable in a settings file", prepare: func(x *repoFx) {
			write(t, filepath.Join(x.home, ".claude", "settings.json"), "{\"env\": {\"ENABLE_PROMPT_CACHING_1H\": \"1\"}}\n")
		}, because: "env.ENABLE_PROMPT_CACHING_1H is set in your Claude Code user settings"},
		{name: "not plain JSON", prepare: func(x *repoFx) { write(t, x.local, "{\n  // a comment\n}\n") }, because: "not plain JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			if c.prepare != nil {
				c.prepare(x)
			}
			x.deps.Fixer.Getenv = func(k string) string { return c.env[k] }
			before := read(t, x.local)
			x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
			st := x.advance(t, t0, fixer.RepoCacheTTL)
			if st.State == config.AutopilotOn || !strings.Contains(st.Reason, c.because) {
				t.Fatalf("state %q reason %q; want it left alone because %q", st.State, st.Reason, c.because)
			}
			if read(t, x.local) != before {
				t.Fatal("the local settings changed")
			}
		})
	}
}

func TestRepoCacheTTLRefusals(t *testing.T) {
	cases := []struct {
		name    string
		apiKey  bool
		plan    string
		gaps    []int
		because string
	}{
		{name: "subscription session", apiKey: false, plan: "subscription", gaps: pausing, because: "not on an API key"},
		{name: "some requests on a subscription", apiKey: true, plan: "subscription", gaps: pausing, because: "not on an API key, so a dollar saving cannot be shown"},
		{name: "no pauses", apiKey: true, plan: "api_key", gaps: []int{1, 2, 1, 2, 1}, because: "do not show that a one-hour cache would clearly pay"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			x.deps.APIKey = c.apiKey
			x.seed(t, "p", t0.Add(-10*24*time.Hour), c.gaps, false, c.plan)
			st := x.advance(t, t0, fixer.RepoCacheTTL)
			if st.State == config.AutopilotOn || !strings.Contains(st.Reason, c.because) {
				t.Fatalf("state %q reason %q; want %q", st.State, st.Reason, c.because)
			}
			if _, err := os.Stat(x.local); !os.IsNotExist(err) {
				t.Fatal("the local settings file was created")
			}
		})
	}
}

func TestRepoCacheTTLOtherSessionWaits(t *testing.T) {
	x := newRepoFx(t)
	x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
	busy := filepath.Join(x.home, ".claude", "projects", "-other", "other-session.jsonl")
	write(t, busy, "{}\n")
	if err := os.Chtimes(busy, t0.Add(-2*time.Minute), t0.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	st := x.advance(t, t0, fixer.RepoCacheTTL)
	if st.State == config.AutopilotOn || !strings.Contains(st.Reason, "waiting because another agent session") {
		t.Fatalf("state %q reason %q", st.State, st.Reason)
	}
	if _, err := os.Stat(x.local); !os.IsNotExist(err) {
		t.Fatal("written while another session was open")
	}
}

func TestRepoCacheTTLRollbackIsByteExact(t *testing.T) {
	cases := []struct {
		name   string
		before string // "" = no file
	}{
		{name: "existing file", before: "{\n  \"permissions\": {\n    \"allow\": [\"Bash(go test:*)\"]\n  }\n}\n"},
		{name: "no file", before: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			if c.before != "" {
				write(t, x.local, c.before)
			}
			x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
			if st := x.advance(t, t0, fixer.RepoCacheTTL); st.State != config.AutopilotOn {
				t.Fatalf("not applied: %s", st.Reason)
			}
			// After the change the person stops pausing, so the one-hour premium buys nothing.
			x.seed(t, "after", t0.Add(time.Hour), []int{1, 2, 1, 2, 1}, true, "api_key")
			if st := x.advance(t, t0.Add(7*24*time.Hour), fixer.RepoCacheTTL); st.State != config.AutopilotOn || !strings.Contains(st.Reason, "checked again on") {
				t.Fatalf("judged before 14 days: %q %q", st.State, st.Reason)
			}
			st := x.advance(t, t0.Add(15*24*time.Hour), fixer.RepoCacheTTL)
			if st.State != config.AutopilotShadow || !strings.Contains(st.Reason, "taken back") || len(st.Keys) != 0 {
				t.Fatalf("not taken back: %q %q", st.State, st.Reason)
			}
			_, err := os.Stat(x.local)
			if got := read(t, x.local); got != c.before || (c.before == "" && !os.IsNotExist(err)) {
				t.Fatalf("not byte-identical:\n%q\nwant\n%q", got, c.before)
			}
			// Cooldown: the old evidence does not turn it straight back on.
			if st := x.advance(t, t0.Add(16*24*time.Hour), fixer.RepoCacheTTL); st.State == config.AutopilotOn || !strings.Contains(st.Reason, "waiting") {
				t.Fatalf("no cooldown: %q %q", st.State, st.Reason)
			}
		})
	}
}

func TestRepoCacheTTLKeepsUserEditsOnRollback(t *testing.T) {
	x := newRepoFx(t)
	x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
	if st := x.advance(t, t0, fixer.RepoCacheTTL); st.State != config.AutopilotOn {
		t.Fatalf("not applied: %s", st.Reason)
	}
	// The user adds a key of their own after Autopilot's change.
	upd, err := fixer.SetJSONString([]byte(read(t, x.local)), "outputStyle", "Explanatory")
	if err != nil {
		t.Fatal(err)
	}
	write(t, x.local, string(upd))
	x.deps.Fixer.Now = t0.Add(time.Hour)
	if _, err := AdvanceRepoSettings(context.Background(), x.dir, x.deps, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveAutopilot(x.dir, func() config.AutopilotFile {
		f, _ := config.LoadAutopilot(x.dir)
		f.Paused = true // withdraw: Autopilot is paused
		return f
	}()); err != nil {
		t.Fatal(err)
	}
	st := x.advance(t, t0.Add(2*time.Hour), fixer.RepoCacheTTL)
	got := read(t, x.local)
	if st.State != config.AutopilotOff || strings.Contains(got, "promptCacheTtl") || !strings.Contains(got, `"outputStyle": "Explanatory"`) {
		t.Fatalf("state %q file:\n%s", st.State, got)
	}
}

func TestRepoCacheTTLUserUndoIsFinal(t *testing.T) {
	x := newRepoFx(t)
	before := "{\n  \"theme\": \"dark\"\n}\n"
	write(t, x.local, before)
	x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
	st := x.advance(t, t0, fixer.RepoCacheTTL)
	if st.State != config.AutopilotOn {
		t.Fatalf("not applied: %s", st.Reason)
	}
	res, err := setup.UndoSelected(x.dir, []string{st.FixID})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixer.MarkReverted(x.dir, res, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := read(t, x.local); got != before {
		t.Fatalf("`trove undo` not byte-identical:\n%s", got)
	}
	st = x.advance(t, t0.Add(7*time.Hour), fixer.RepoCacheTTL)
	if st.State != config.AutopilotOff || !strings.Contains(st.Reason, "you undid") {
		t.Fatalf("state %q reason %q", st.State, st.Reason)
	}
	st = x.advance(t, t0.Add(60*24*time.Hour), fixer.RepoCacheTTL)
	if st.State != config.AutopilotOff || read(t, x.local) != before {
		t.Fatalf("set again after the user undid it: %q %q", st.State, st.Reason)
	}
}

func TestRepoSettingsNeedConsent(t *testing.T) {
	x := newRepoFx(t)
	f, _ := config.LoadAutopilot(x.dir)
	f.RepoSettingsPolicy = ""
	if err := config.SaveAutopilot(x.dir, f); err != nil {
		t.Fatal(err)
	}
	x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
	if RepoSettingsDue(f, repoKey, t0) {
		t.Fatal("due without the user's agreement")
	}
	x.advance(t, t0, fixer.RepoCacheTTL)
	if _, err := os.Stat(x.local); !os.IsNotExist(err) {
		t.Fatal("written without the user's agreement")
	}
}

// git runs git in dir, skipping the test when git is not installed.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".no-global"), "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestRepoSettingsGitRules(t *testing.T) {
	cases := []struct {
		name    string
		ignore  bool
		want    string // "root" or "" (not written)
		because string
	}{
		{name: "git ignores the file", ignore: true, want: "root"},
		{name: "git would commit the file", ignore: false, because: "git does not ignore that file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(x.project, ".no-global"))
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			git(t, x.project, "init", "-q")
			if c.ignore {
				write(t, filepath.Join(x.project, ".gitignore"), ".claude/settings.local.json\n")
			}
			// The session starts in a subfolder: the local file belongs at the repository root.
			sub := filepath.Join(x.project, "cmd", "tool")
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			x.deps.Fixer.ProjectDir = sub
			x.seed(t, "p", t0.Add(-10*24*time.Hour), pausing, false, "api_key")
			st := x.advance(t, t0, fixer.RepoCacheTTL)
			root := read(t, x.local)
			if _, err := os.Stat(filepath.Join(sub, ".claude", "settings.local.json")); !os.IsNotExist(err) {
				t.Fatal("written in the starting folder, not the repository root")
			}
			switch c.want {
			case "root":
				if st.State != config.AutopilotOn || !strings.Contains(root, `"promptCacheTtl": "1h"`) {
					t.Fatalf("state %q reason %q file %q", st.State, st.Reason, root)
				}
			default:
				if st.State == config.AutopilotOn || root != "" || !strings.Contains(st.Reason, c.because) {
					t.Fatalf("state %q reason %q file %q", st.State, st.Reason, root)
				}
			}
		})
	}
}

// limitEnds stores one limit sample per session, newest last, with the 5-hour share used.
func (x *repoFx) limitEnds(t *testing.T, prefix string, start time.Time, fives ...float64) {
	t.Helper()
	for i, five := range fives {
		key := fmt.Sprintf("%s%d", prefix, i)
		x.deps.Sessions[key] = true
		v := five
		if _, err := x.db.InsertLimitSampleIfChanged(context.Background(), store.LimitSample{TS: start.Add(time.Duration(i) * time.Hour),
			SessionKey: key, FiveHourPct: &v}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepoBackgroundOff(t *testing.T) {
	cases := []struct {
		name    string
		fives   []float64
		env     map[string]string
		user    string // the user's own settings file
		on      bool
		because string
	}{
		{name: "two of the last three near the limit", fives: []float64{20, 85, 92}, on: true, because: "2 of this repo's last 3 sessions ended near a usage limit (measured"},
		{name: "one near", fives: []float64{85, 30, 40}, because: "1 of this repo's last 3 sessions"},
		{name: "older sessions do not count", fives: []float64{90, 95, 10, 20, 30}, because: "0 of this repo's last 3 sessions"},
		{name: "no meter (API key)", because: "usage meter has not been seen"},
		{name: "the user chose suggestions", fives: []float64{85, 90, 95}, user: "{\"promptSuggestionEnabled\": true}\n", because: "promptSuggestionEnabled is set in your Claude Code user settings"},
		{name: "a variable outranks it", fives: []float64{85, 90, 95}, env: map[string]string{"CLAUDE_CODE_ENABLE_AWAY_SUMMARY": "1"}, because: "CLAUDE_CODE_ENABLE_AWAY_SUMMARY"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			x.deps.APIKey = false
			x.deps.Fixer.Getenv = func(k string) string { return c.env[k] }
			if c.user != "" {
				write(t, filepath.Join(x.home, ".claude", "settings.json"), c.user)
			}
			x.limitEnds(t, "s", t0.Add(-24*time.Hour), c.fives...)
			st := x.advance(t, t0, fixer.RepoBackgroundOff)
			got := read(t, x.local)
			if c.on {
				if st.State != config.AutopilotOn || !strings.Contains(got, `"promptSuggestionEnabled": false`) || !strings.Contains(got, `"awaySummaryEnabled": false`) {
					t.Fatalf("state %q reason %q file %q", st.State, st.Reason, got)
				}
				if len(st.Keys) != 2 || st.Estimate != nil || strings.Contains(st.Reason, "$") {
					t.Fatalf("keys %v estimate %+v reason %q: no saving figure may be shown", st.Keys, st.Estimate, st.Reason)
				}
			} else if st.State == config.AutopilotOn || got != "" {
				t.Fatalf("state %q file %q", st.State, got)
			}
			if !strings.Contains(st.Reason, c.because) {
				t.Fatalf("reason %q; want %q", st.Reason, c.because)
			}
		})
	}
}

func TestRepoBackgroundOffTakenBack(t *testing.T) {
	x := newRepoFx(t)
	x.deps.APIKey = false
	before := "{\n  \"theme\": \"dark\"\n}\n"
	write(t, x.local, before)
	x.limitEnds(t, "s", t0.Add(-24*time.Hour), 85, 90, 95)
	if st := x.advance(t, t0, fixer.RepoBackgroundOff); st.State != config.AutopilotOn {
		t.Fatalf("not applied: %s", st.Reason)
	}
	// Two calm sessions: one of the last three still ended near the limit, so it stays.
	x.limitEnds(t, "calm", t0.Add(time.Hour), 20, 30)
	if st := x.advance(t, t0.Add(7*time.Hour), fixer.RepoBackgroundOff); st.State != config.AutopilotOn {
		t.Fatalf("taken back too early: %s", st.Reason)
	}
	x.limitEnds(t, "later", t0.Add(8*time.Hour), 25)
	st := x.advance(t, t0.Add(14*time.Hour), fixer.RepoBackgroundOff)
	if st.State != config.AutopilotShadow || !strings.Contains(st.Reason, "taken back: none of this repo's last 3 sessions") {
		t.Fatalf("state %q reason %q", st.State, st.Reason)
	}
	if got := read(t, x.local); got != before {
		t.Fatalf("not byte-identical:\n%s", got)
	}
}

// labelsOf builds a label count: n prompts of which share were short follow-ups.
func labelsOf(n int, share float64) map[string]int {
	simple := int(float64(n)*share + 0.5)
	return map[string]int{"confirm": simple / 2, "question": simple - simple/2, "fix": n - simple}
}

func TestRepoEffortShadowOnly(t *testing.T) {
	cases := []struct {
		name    string
		apiKey  bool
		labels  map[string]int
		user    string
		env     map[string]string
		would   string
		because string
	}{
		{name: "mostly follow-ups", apiKey: true, labels: labelsOf(100, 0.85), would: "effortLevel=low", because: "85% of this repo's 100 labelled prompts"},
		{name: "many follow-ups", apiKey: true, labels: labelsOf(100, 0.65), would: "effortLevel=medium", because: "it is not written until a benchmark verdict"},
		{name: "real work", apiKey: true, labels: labelsOf(100, 0.30), because: "too few to lower the effort"},
		{name: "too few prompts", apiKey: true, labels: labelsOf(20, 0.9), because: "20 of the 50 labelled prompts"},
		{name: "subscription", apiKey: false, labels: labelsOf(100, 0.85), because: "on a subscription Trove never changes the main conversation's effort"},
		{name: "a saved level per model", apiKey: true, labels: labelsOf(100, 0.85),
			user: "{\"modelSettings\": {\"claude-opus-5-5\": {\"effortLevel\": \"high\"}}}\n", because: "modelSettings is set in your Claude Code user settings"},
		{name: "the environment", apiKey: true, labels: labelsOf(100, 0.85), env: map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "high"}, because: "CLAUDE_CODE_EFFORT_LEVEL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			x.deps.APIKey = c.apiKey
			x.deps.Labels = c.labels
			x.deps.Fixer.Getenv = func(k string) string { return c.env[k] }
			if c.user != "" {
				write(t, filepath.Join(x.home, ".claude", "settings.json"), c.user)
			}
			st := x.advance(t, t0, fixer.RepoEffort)
			if st.State != config.AutopilotShadow || st.Would != c.would || !strings.Contains(st.Reason, c.because) {
				t.Fatalf("state %q would %q reason %q; want would %q because %q", st.State, st.Would, st.Reason, c.would, c.because)
			}
			if _, err := os.Stat(x.local); !os.IsNotExist(err) {
				t.Fatal("a shadow item wrote the local settings")
			}
		})
	}
}

// The label mix grows at every session end while the policy is agreed to, even when the repo is not judged then,
// and fades by halving.
func TestRepoLabelsAccumulate(t *testing.T) {
	x := newRepoFx(t)
	x.deps.Labels = map[string]int{"fix": 3}
	x.advance(t, t0, fixer.RepoEffort)
	x.deps.Labels = map[string]int{"fix": 2, "question": 1}
	x.advance(t, t0.Add(time.Hour), fixer.RepoEffort) // not due: only the labels are added
	f, _ := config.LoadAutopilot(x.dir)
	if got := f.Repos[repoKey].Labels; got["fix"] != 5 || got["question"] != 1 {
		t.Fatalf("labels %v", got)
	}
	x.deps.Labels = map[string]int{"confirm": 400}
	x.advance(t, t0.Add(2*time.Hour), fixer.RepoEffort)
	f, _ = config.LoadAutopilot(x.dir)
	if got := f.Repos[repoKey].Labels; got["confirm"] != 200 || got["fix"] != 2 {
		t.Fatalf("not halved: %v", got)
	}
	// Without the user's agreement nothing is counted.
	f.RepoSettingsPolicy = ""
	if err := config.SaveAutopilot(x.dir, f); err != nil {
		t.Fatal(err)
	}
	x.deps.Labels = map[string]int{"fix": 50}
	x.advance(t, t0.Add(3*time.Hour), fixer.RepoEffort)
	g, _ := config.LoadAutopilot(x.dir)
	if g.Repos[repoKey].Labels["fix"] != 2 {
		t.Fatalf("counted without agreement: %v", g.Repos[repoKey].Labels)
	}
}

// seedModel stores n main-conversation requests of the repo on model, one session per 10 requests.
func (x *repoFx) seedModel(t *testing.T, prefix, model string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		session := fmt.Sprintf("%s%d", prefix, i/10)
		x.deps.Sessions[session] = true
		if _, err := x.db.Exec(`INSERT INTO history_requests (request_key, source, session_key, sidechain, ts, model, plan)
			VALUES (?, 'claude_code', ?, 0, ?, ?, 'api_key')`, fmt.Sprintf("%s-%d", prefix, i), session,
			t0.Add(-time.Duration(n-i)*time.Minute).UnixMilli(), model); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepoModelShadowOnly(t *testing.T) {
	cases := []struct {
		name    string
		apiKey  bool
		model   string
		reqs    int
		labels  map[string]int
		user    string
		env     map[string]string
		would   string
		because string
	}{
		{name: "Opus with mostly follow-ups", apiKey: true, model: "claude-opus-5-5", reqs: 150, labels: labelsOf(100, 0.7), would: "model=sonnet", because: "it is not written until a benchmark verdict"},
		{name: "already Sonnet", apiKey: true, model: "claude-sonnet-5-5", reqs: 150, labels: labelsOf(100, 0.9), because: "do not mostly run on Opus"},
		{name: "real work", apiKey: true, model: "claude-opus-5-5", reqs: 150, labels: labelsOf(100, 0.3), because: "too few for a cheaper model"},
		{name: "too little history", apiKey: true, model: "claude-opus-5-5", reqs: 40, labels: labelsOf(100, 0.9), because: "40 of the 100 main-conversation requests"},
		{name: "subscription", apiKey: false, model: "claude-opus-5-5", reqs: 150, labels: labelsOf(100, 0.9), because: "on a subscription Trove never changes the main conversation's model"},
		{name: "the user saved a model", apiKey: true, model: "claude-opus-5-5", reqs: 150, labels: labelsOf(100, 0.9),
			user: "{\"model\": \"opus\"}\n", because: "model is set in your Claude Code user settings"},
		{name: "ANTHROPIC_MODEL", apiKey: true, model: "claude-opus-5-5", reqs: 150, labels: labelsOf(100, 0.9), env: map[string]string{"ANTHROPIC_MODEL": "opus"}, because: "ANTHROPIC_MODEL"},
		{name: "ANTHROPIC_DEFAULT_MODEL", apiKey: true, model: "claude-opus-5-5", reqs: 150, labels: labelsOf(100, 0.9), env: map[string]string{"ANTHROPIC_DEFAULT_MODEL": "opus"}, because: "ANTHROPIC_DEFAULT_MODEL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newRepoFx(t)
			x.deps.APIKey = c.apiKey
			x.deps.Labels = c.labels
			x.deps.Fixer.Getenv = func(k string) string { return c.env[k] }
			if c.user != "" {
				write(t, filepath.Join(x.home, ".claude", "settings.json"), c.user)
			}
			x.seedModel(t, "m", c.model, c.reqs)
			st := x.advance(t, t0, fixer.RepoModel)
			if st.State != config.AutopilotShadow || st.Would != c.would || !strings.Contains(st.Reason, c.because) {
				t.Fatalf("state %q would %q reason %q; want would %q because %q", st.State, st.Would, st.Reason, c.would, c.because)
			}
			if _, err := os.Stat(x.local); !os.IsNotExist(err) {
				t.Fatal("a shadow item wrote the local settings")
			}
		})
	}
}
