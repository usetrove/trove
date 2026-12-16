package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/notify"
)

// fakeDesk replaces the dialog, clipboard and `open` programs for one test.
type fakeDesk struct {
	calls  []string
	stdins []string
	dialog string // what the dialog prints
}

func useFakeDesk(t *testing.T, goos string, tools ...string) *fakeDesk {
	t.Helper()
	f := &fakeDesk{}
	oldRun, oldPlat := notifyRunner, notifyPlatform
	notifyRunner = func(stdin, name string, args ...string) (string, int, error) {
		f.calls = append(f.calls, name)
		f.stdins = append(f.stdins, stdin)
		if name == notify.ToolOsascript || name == notify.ToolZenity {
			return f.dialog, 0, nil
		}
		return "", 0, nil
	}
	notifyPlatform = func(a *App) notify.Platform {
		return notify.Platform{GOOS: goos, Getenv: func(k string) string {
			if k == "DISPLAY" {
				return ":0"
			}
			return ""
		}, LookPath: func(n string) bool {
			for _, x := range tools {
				if x == n {
					return true
				}
			}
			return false
		}}
	}
	t.Cleanup(func() { notifyRunner, notifyPlatform = oldRun, oldPlat })
	return f
}

func dataDirOf(t *testing.T, h *harness) string {
	t.Helper()
	d, err := h.app.ResolveDataDir()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Enter on a settings suggestion applies the `trove fix` change, and `trove undo` reverses it byte for byte.
func TestApplySettingsSuggestionAndUndo(t *testing.T) {
	h, proj, claude := fixHarness(t)
	id := listFixes(t, h, proj).Fixes[0].ID
	s := notify.Suggestion{Kind: "volatile_line", Title: "Remove a changing line from CLAUDE.md", Body: "It breaks the prompt cache.",
		Action: notify.Action{Type: notify.ActionApplySettings, FixID: id}}
	if _, err := notify.Offer(dataDirOf(t, h), s, time.Now()); err != nil {
		t.Fatal(err)
	}
	sid := notify.IDFor(s.Kind, s.Action)
	h.out.Reset()
	if code := h.run("apply", sid, "--project", proj, "--json"); code != 0 {
		t.Fatalf("apply: %s", h.err)
	}
	var r applyReport
	if err := json.Unmarshal(h.out.Bytes(), &r); err != nil || r.ID != sid || !strings.Contains(r.Detail, "trove undo "+id) {
		t.Fatalf("%+v %v %s", r, err, h.out)
	}
	if b, _ := os.ReadFile(claude); strings.Contains(string(b), "Today's date") {
		t.Fatalf("not applied: %q", b)
	}
	if st, _ := notify.Load(dataDirOf(t, h)); len(st.Pending) != 0 || st.Kinds["volatile_line"].Applied != 1 {
		t.Errorf("state %+v", st)
	}
	if code := h.run("undo", id); code != 0 {
		t.Fatalf("undo: %s", h.err)
	}
	if b, _ := os.ReadFile(claude); string(b) != dateClaudeMD {
		t.Fatalf("not byte-identical after undo: %q", b)
	}
	if code := h.run("apply", sid); code == 0 || !strings.Contains(h.err.String(), "trove notify list") {
		t.Errorf("applying twice: %d %s", code, h.err)
	}
}

// Enter on a command copies it with the (fake) clipboard and brings the terminal forward.
func TestApplyCopiesACommand(t *testing.T) {
	h := newHarness(t, map[string]string{"__CFBundleIdentifier": "com.apple.Terminal"})
	f := useFakeDesk(t, "darwin", notify.ToolOsascript)
	a := notify.Action{Type: notify.ActionCopyCommand, Command: "/compact keep: the plan"}
	if _, err := notify.Offer(dataDirOf(t, h), notify.Suggestion{Kind: "compact_now", Title: "Compact now", Body: "b", Action: a}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if code := h.run("apply", notify.IDFor("compact_now", a)); code != 0 {
		t.Fatalf("%s", h.err)
	}
	if strings.Join(f.calls, ",") != "pbcopy,open" || f.stdins[0] != "/compact keep: the plan" {
		t.Errorf("calls %v %q", f.calls, f.stdins)
	}
	if !strings.Contains(h.out.String(), "Paste it into Claude Code") {
		t.Errorf("%s", h.out)
	}
}

func TestNotifyListJSON(t *testing.T) {
	h := newHarness(t, nil)
	useFakeDesk(t, "linux", notify.ToolZenity)
	a := notify.Action{Type: notify.ActionCopyCommand, Command: "/clear"}
	_, _ = notify.Offer(dataDirOf(t, h), notify.Suggestion{Kind: "clear_instead", Title: "Clear instead", Body: "b", Action: a}, time.Now())
	if code := h.run("notify", "list", "--json"); code != 0 {
		t.Fatalf("%s", h.err)
	}
	var r notifyListReport
	if err := json.Unmarshal(h.out.Bytes(), &r); err != nil || r.Enabled || len(r.Pending) != 1 || !strings.Contains(r.Dialog, "not checked yet") {
		t.Fatalf("%+v %v %s", r, err, h.out)
	}
}

// `trove notify test` shows the sample; Enter coming back as Apply marks a Linux dialog as checked.
func TestNotifyTestChecksTheDialog(t *testing.T) {
	h := newHarness(t, nil)
	f := useFakeDesk(t, "linux", notify.ToolZenity, "xclip")
	if code := h.run("notify", "test", "--json"); code != 0 {
		t.Fatalf("%s", h.err)
	}
	var r notifyTestReport
	if err := json.Unmarshal(h.out.Bytes(), &r); err != nil || !r.Checked || r.Dialog != notify.ToolZenity {
		t.Fatalf("%+v %v", r, err)
	}
	if st, _ := notify.Load(dataDirOf(t, h)); st.DialogChecked != notify.ToolZenity {
		t.Errorf("not recorded: %+v", st)
	}
	if strings.Join(f.calls, ",") != "zenity,xclip" {
		t.Errorf("calls %v", f.calls)
	}

	h2 := newHarness(t, nil)
	useFakeDesk(t, "linux")
	if code := h2.run("notify", "test"); code != 0 || !strings.Contains(h2.out.String(), "No desktop dialog") {
		t.Errorf("no desktop: %d %s", code, h2.out)
	}
}

func TestNotifyWaitRefusesBadInput(t *testing.T) {
	h := newHarness(t, nil)
	for _, args := range [][]string{
		{"notify", "wait"},
		{"notify", "wait", "--session", "../../etc", "--stop", "1"},
		{"notify", "wait", "--session", "c-0123456789abcdef01234567", "--stop", "1", "--wait", "0"},
	} {
		if code := h.run(args...); code == 0 {
			t.Errorf("%v accepted", args)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDirOf(t, h), "notify")); err == nil {
		t.Error("a refused wait wrote state")
	}
}

// Setup's offer: off unless the user says yes; the dialog is a second yes because it shares the desktop setting.
func TestSetupSuggestionsStep(t *testing.T) {
	cases := []struct {
		name       string
		answers    string
		flag       bool
		on, dialog bool
	}{
		{"declined", "n\n", false, false, false},
		{"yes, no dialog", "y\nn\n", false, true, false},
		{"yes to both", "y\ny\n", false, true, true},
		{"--suggestions", "", true, true, true},
	}
	for _, c := range cases {
		h := newHarness(t, nil)
		useFakeDesk(t, "darwin", notify.ToolOsascript)
		h.app.In = strings.NewReader(c.answers)
		dir := dataDirOf(t, h)
		var rep setupReport
		if _, err := suggestionsStep(h.app, &rep, dir, config.Default().Notifications, c.flag); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if rep.Suggestions != c.on || rep.SuggestionsDialog != c.dialog {
			t.Errorf("%s: report %+v", c.name, rep)
		}
		cfg, err := config.Load(dir, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Notifications.Suggestions != c.on || cfg.Notifications.Desktop != c.dialog {
			t.Errorf("%s: config %+v", c.name, cfg.Notifications)
		}
	}
}
