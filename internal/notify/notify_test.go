package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

const key = "c-0123456789abcdef01234567"

func copyCmd(cmd string) Suggestion {
	a := Action{Type: ActionCopyCommand, Command: cmd}
	return Suggestion{Kind: "compact_now", Title: "Compact now", Body: "The task looks finished and the context is 64% full.",
		Saving: Saving{Text: "about 40,000 tokens per later request", Label: "estimated"}, Action: a}
}

func settingsFix() Suggestion {
	return Suggestion{Kind: "background_off", Title: "Turn off background requests", Body: "You are close to your 5-hour limit.",
		Action: Action{Type: ActionApplySettings, FixID: "settings-0a1b2c3d"}}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Suggestion)
		ok   bool
	}{
		{"copy command", func(*Suggestion) {}, true},
		{"command with an argument", func(s *Suggestion) { s.Action.Command = "/compact keep: the failing test and the plan" }, true},
		{"settings fix", func(s *Suggestion) { *s = settingsFix() }, true},
		{"kind not a fixed word", func(s *Suggestion) { s.Kind = "Compact Now" }, false},
		{"two-line title", func(s *Suggestion) { s.Title = "a\nb" }, false},
		{"long body", func(s *Suggestion) { s.Body = strings.Repeat("x", maxBody+1) }, false},
		{"saving without a label", func(s *Suggestion) { s.Saving.Label = "" }, false},
		{"not a slash command", func(s *Suggestion) { s.Action.Command = "rm -rf /" }, false},
		{"a second line in the command", func(s *Suggestion) { s.Action.Command = "/compact\n/clear" }, false},
		{"shell characters in the command", func(s *Suggestion) { s.Action.Command = "/compact $(whoami)" }, false},
		{"not a fix id", func(s *Suggestion) { *s = settingsFix(); s.Action.FixID = "../x" }, false},
		{"unknown action", func(s *Suggestion) { s.Action.Type = "run" }, false},
	}
	for _, c := range cases {
		s := copyCmd("/compact")
		c.mod(&s)
		if err := s.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// A task break is a turn that ended with no prompt since, once the wait has passed.
func TestIsBreak(t *testing.T) {
	stop := t0
	cases := []struct {
		name       string
		lastPrompt time.Time
		now        time.Time
		want       bool
	}{
		{"quiet long enough", stop.Add(-time.Minute), stop.Add(20 * time.Second), true},
		{"no prompt ever recorded", time.Time{}, stop.Add(30 * time.Second), true},
		{"too soon", stop.Add(-time.Minute), stop.Add(19 * time.Second), false},
		{"the user typed a new prompt", stop.Add(5 * time.Second), stop.Add(20 * time.Second), false},
		{"prompt at the same instant does not count as new", stop, stop.Add(20 * time.Second), true},
	}
	for _, c := range cases {
		if got := IsBreak(stop, c.lastPrompt, c.now, 20*time.Second); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// One suggestion per break; the next break may show the next one.
func TestAtMostOnePerBreak(t *testing.T) {
	var st State
	for i, s := range []Suggestion{copyCmd("/compact"), settingsFix()} {
		if ok, err := st.Offer(s, t0.Add(time.Duration(i)*time.Second)); !ok || err != nil {
			t.Fatalf("offer %d: %v %v", i, ok, err)
		}
	}
	if ok, _ := st.Offer(copyCmd("/compact"), t0.Add(time.Minute)); !ok || len(st.Pending) != 2 {
		t.Fatalf("offering the same thing again must refresh it, not queue it twice: %d", len(st.Pending))
	}
	brk := t0.Add(2 * time.Minute)
	s, ok := st.Pick(key, brk, brk)
	if !ok || s.Kind != "background_off" { // the compact suggestion was refreshed, so it is now the newer one
		t.Fatalf("first pick %v %+v", ok, s)
	}
	st.Shown(s, key, brk, brk)
	if _, ok := st.Pick(key, brk, brk.Add(time.Minute)); ok {
		t.Error("a second suggestion in the same break")
	}
	if _, ok := st.Pick("c-ffffffffffffffffffffffff", brk, brk); !ok {
		t.Error("another session's break is its own")
	}
	next := brk.Add(5 * time.Minute)
	// Shown alone does not snooze: until it is answered, the oldest queued item comes first again.
	if s2, ok := st.Pick(key, next, next); !ok || s2.ID != s.ID {
		t.Errorf("the next break: %v %+v", ok, s2)
	}
}

// Not now, Esc and a dialog left to give up all snooze the kind for 30 minutes; the suggestion stays queued.
func TestSnooze(t *testing.T) {
	for _, a := range []Answer{AnswerSnooze, AnswerUnknown} {
		var st State
		s := copyCmd("/compact")
		_, _ = st.Offer(s, t0)
		id := IDFor(s.Kind, s.Action)
		if _, err := st.Decide(id, a, t0); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			after time.Duration
			want  bool
		}{{time.Minute, false}, {29 * time.Minute, false}, {30 * time.Minute, true}} {
			at := t0.Add(c.after)
			if _, ok := st.Pick(key, at, at); ok != c.want {
				t.Errorf("%s, %v later: showable %v, want %v", a, c.after, ok, c.want)
			}
		}
		if st.Kinds["compact_now"].Snoozed != 1 || len(st.Pending) != 1 {
			t.Errorf("%s: %+v", a, st)
		}
	}
}

// "Don't ask again" turns the kind off: its queued items go, new ones are refused, other kinds go on, and a reset
// brings it back.
func TestDontAskAgain(t *testing.T) {
	var st State
	_, _ = st.Offer(copyCmd("/compact"), t0)
	other := copyCmd("/compact keep: the plan")
	other.Session = "c-other"
	_, _ = st.Offer(other, t0)
	_, _ = st.Offer(settingsFix(), t0)
	if _, err := st.Decide(IDFor("compact_now", Action{Type: ActionCopyCommand, Command: "/compact"}), AnswerNever, t0); err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 1 || st.Pending[0].Kind != "background_off" {
		t.Fatalf("pending after never: %+v", st.Pending)
	}
	if ok, err := st.Offer(copyCmd("/compact"), t0.Add(time.Hour)); ok || err != nil {
		t.Errorf("a kind turned off was queued again: %v %v", ok, err)
	}
	st.Reset("compact_now")
	if ok, _ := st.Offer(copyCmd("/compact"), t0.Add(time.Hour)); !ok {
		t.Error("reset did not turn the kind back on")
	}
}

func TestApplyRemovesItAndOldOnesExpire(t *testing.T) {
	var st State
	_, _ = st.Offer(copyCmd("/compact"), t0)
	_, _ = st.Offer(settingsFix(), t0.Add(23*time.Hour))
	id := IDFor("compact_now", Action{Type: ActionCopyCommand, Command: "/compact"})
	if _, err := st.Decide(id, AnswerApply, t0); err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 1 || st.Kinds["compact_now"].Applied != 1 {
		t.Fatalf("%+v", st)
	}
	if _, err := st.Decide(id, AnswerApply, t0); err == nil {
		t.Error("applying twice must fail")
	}
	at := t0.Add(48 * time.Hour)
	if _, ok := st.Pick(key, at, at); ok || len(st.Pending) != 0 {
		t.Error("a suggestion older than a day must expire")
	}
}

// The state file holds fixed words, numbers and command templates only, and is private.
func TestStateFileIsPrivateAndHoldsNoSessionText(t *testing.T) {
	dir := t.TempDir()
	if _, err := Offer(dir, copyCmd("/compact"), t0); err != nil {
		t.Fatal(err)
	}
	if err := NotePrompt(dir, key, t0); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(statePath(dir))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v %v", fi.Mode().Perm(), err)
	}
	if !LastPrompt(dir, key).Equal(t0) {
		t.Errorf("last prompt %v", LastPrompt(dir, key))
	}
	b, _ := os.ReadFile(filepath.Join(dir, "notify", "prompt", key))
	if len(b) != 0 {
		t.Errorf("the prompt marker holds %d bytes; it must be empty", len(b))
	}
}

// fakeRun records calls and answers from a table keyed by program name.
type fakeRun struct {
	calls []fakeCall
	reply map[string]fakeReply
}

type fakeCall struct {
	stdin, name string
	args        []string
}

type fakeReply struct {
	out  string
	code int
}

func (f *fakeRun) run(stdin, name string, args ...string) (string, int, error) {
	f.calls = append(f.calls, fakeCall{stdin, name, args})
	r := f.reply[name]
	return r.out, r.code, nil
}

func TestAskMapsEachDialogsAnswer(t *testing.T) {
	cases := []struct {
		tool string
		out  string
		code int
		want Answer
	}{
		{ToolOsascript, "Copy command\n", 0, AnswerApply},
		{ToolOsascript, "Don't ask again\n", 0, AnswerNever},
		{ToolOsascript, "0:154: execution error: User canceled. (-128)", 1, AnswerSnooze}, // Esc, tried 2026-12-13
		{ToolOsascript, "gave up\n", 0, AnswerSnooze},
		{ToolOsascript, "something else\n", 0, AnswerUnknown},
		{ToolZenity, "", 0, AnswerApply},
		{ToolZenity, "Don't ask again\n", 1, AnswerNever},
		{ToolZenity, "", 1, AnswerSnooze},
		{ToolZenity, "", 5, AnswerSnooze}, // timeout
		{ToolKdialog, "", 0, AnswerApply},
		{ToolKdialog, "", 1, AnswerSnooze},
	}
	for _, c := range cases {
		f := &fakeRun{reply: map[string]fakeReply{c.tool: {c.out, c.code}}}
		got, err := Ask(f.run, c.tool, copyCmd("/compact"))
		if err != nil || got != c.want {
			t.Errorf("%s %q/%d: %s %v, want %s", c.tool, c.out, c.code, got, err, c.want)
		}
	}
}

// The texts go to osascript as arguments of its run handler, never inside the script, so a quote in them cannot
// change what runs.
func TestOsascriptTextIsAnArgument(t *testing.T) {
	f := &fakeRun{reply: map[string]fakeReply{ToolOsascript: {"Copy command", 0}}}
	s := copyCmd("/compact")
	s.Body = `He said "end run" & do shell script "x"`
	if _, err := Ask(f.run, ToolOsascript, s); err != nil {
		t.Fatal(err)
	}
	args := f.calls[0].args
	for _, a := range args[:len(osascriptDialog)] {
		if strings.Contains(a, "do shell script") {
			t.Fatalf("the text reached the script: %q", a)
		}
	}
	if !strings.Contains(args[len(osascriptDialog)+1], `do shell script`) {
		t.Errorf("the text is not the second argument: %q", args)
	}
}

func TestDialogTextSaysWhatEnterDoes(t *testing.T) {
	c := DialogText(copyCmd("/compact"))
	for _, w := range []string{"(estimated)", "Enter copies /compact", "replacing what is there", "Trove does not run it", "Esc"} {
		if !strings.Contains(c, w) {
			t.Errorf("copy text lacks %q: %s", w, c)
		}
	}
	if s := DialogText(settingsFix()); !strings.Contains(s, "next session") || !strings.Contains(s, "trove undo") {
		t.Errorf("settings text: %s", s)
	}
}

func TestChannelChoice(t *testing.T) {
	have := func(names ...string) func(string) bool {
		return func(n string) bool {
			for _, x := range names {
				if x == n {
					return true
				}
			}
			return false
		}
	}
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	cases := []struct {
		name string
		p    Platform
		tool string
	}{
		{"macOS", Platform{GOOS: "darwin", Getenv: env(), LookPath: have(ToolOsascript)}, ToolOsascript},
		{"macOS over SSH", Platform{GOOS: "darwin", Getenv: env("SSH_CONNECTION", "1"), LookPath: have(ToolOsascript)}, ""},
		{"Linux, zenity first", Platform{GOOS: "linux", Getenv: env("DISPLAY", ":0"), LookPath: have(ToolZenity, ToolKdialog)}, ToolZenity},
		{"Linux, kdialog only", Platform{GOOS: "linux", Getenv: env("WAYLAND_DISPLAY", "w"), LookPath: have(ToolKdialog)}, ToolKdialog},
		{"Linux without a display", Platform{GOOS: "linux", Getenv: env(), LookPath: have(ToolZenity)}, ""},
		{"Windows", Platform{GOOS: "windows", Getenv: env(), LookPath: have()}, ""},
	}
	for _, c := range cases {
		if got := c.p.DialogTool(); got != c.tool {
			t.Errorf("%s: %q, want %q", c.name, got, c.tool)
		}
	}
	if !Usable(ToolOsascript, "") || Usable(ToolZenity, "") || !Usable(ToolZenity, ToolZenity) || Usable(ToolKdialog, ToolZenity) {
		t.Error("Linux dialogs must wait for `trove notify test`; osascript was checked")
	}
}

// Enter on a command copies it with a fake clipboard and brings the terminal forward; nothing is run in a session.
func TestCopyCommandAction(t *testing.T) {
	cases := []struct {
		name  string
		p     Platform
		prog  string
		front bool
	}{
		{"macOS", Platform{GOOS: "darwin"}, "pbcopy", true},
		{"Wayland", Platform{GOOS: "linux", Getenv: func(k string) string {
			if k == "WAYLAND_DISPLAY" {
				return "w"
			}
			return ""
		}, LookPath: func(n string) bool { return n == "wl-copy" }}, "wl-copy", false},
		{"X11", Platform{GOOS: "linux", LookPath: func(n string) bool { return n == "xclip" }}, "xclip", false},
	}
	for _, c := range cases {
		f := &fakeRun{}
		msg, err := Act(Deps{Run: f.run, Platform: c.p, Bundle: "com.microsoft.VSCode"}, copyCmd("/compact keep: the plan"))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if f.calls[0].name != c.prog || f.calls[0].stdin != "/compact keep: the plan" {
			t.Errorf("%s: clipboard call %+v", c.name, f.calls[0])
		}
		if c.front != (len(f.calls) == 2 && f.calls[1].name == "open" && strings.Join(f.calls[1].args, " ") == "-b com.microsoft.VSCode") {
			t.Errorf("%s: front calls %+v", c.name, f.calls)
		}
		if !strings.Contains(msg, "Paste it into Claude Code") {
			t.Errorf("%s: %s", c.name, msg)
		}
	}
	f := &fakeRun{}
	if _, err := Act(Deps{Run: f.run, Platform: Platform{GOOS: "linux"}}, copyCmd("/compact")); err == nil || !strings.Contains(err.Error(), "trove notify list") {
		t.Errorf("no clipboard program: %v", err)
	}
	f = &fakeRun{}
	Front(f.run, Platform{GOOS: "darwin"}, "com.x; rm -rf /")
	if len(f.calls) != 0 {
		t.Error("a bundle id that is not one was passed to open")
	}
}

func TestApplySettingsAction(t *testing.T) {
	var got string
	d := Deps{ApplyFix: func(id string) (string, error) { got = id; return "Applied.", nil }}
	if msg, err := Act(d, settingsFix()); err != nil || msg != "Applied." || got != "settings-0a1b2c3d" {
		t.Fatalf("%q %v %q", msg, err, got)
	}
	if _, err := Act(Deps{}, settingsFix()); err == nil || !strings.Contains(err.Error(), "trove apply") {
		t.Errorf("without ApplyFix: %v", err)
	}
}

// The waiter: a prompt during the wait means no break; otherwise the one suggestion is shown, Enter acts, and the
// answer is recorded.
func TestAtBreak(t *testing.T) {
	dir := t.TempDir()
	if _, err := Offer(dir, copyCmd("/compact"), t0); err != nil {
		t.Fatal(err)
	}
	stop := t0.Add(time.Minute)
	clock := stop
	b := Break{DataDir: dir, Key: key, Stop: stop, Wait: 20 * time.Second, Now: func() time.Time { return clock },
		Sleep: func(d time.Duration) { clock = clock.Add(d) }}
	f := &fakeRun{reply: map[string]fakeReply{ToolOsascript: {"Copy command", 0}}}
	d := Deps{Run: f.run, Platform: Platform{GOOS: "darwin"}}

	// The user typed during the wait.
	if err := NotePrompt(dir, key, stop.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if res, err := AtBreak(b, ToolOsascript, d); err != nil || res.ID != "" || len(f.calls) != 0 {
		t.Fatalf("shown although the user went on: %+v %v %d", res, err, len(f.calls))
	}

	// A later turn, with no prompt after it.
	stop2 := stop.Add(10 * time.Minute)
	b.Stop, clock = stop2, stop2
	res, err := AtBreak(b, ToolOsascript, d)
	if err != nil || res.Answer != AnswerApply || !clock.Equal(stop2.Add(20*time.Second)) {
		t.Fatalf("%+v %v, clock %v", res, err, clock)
	}
	if f.calls[0].name != ToolOsascript || f.calls[1].name != "pbcopy" {
		t.Errorf("calls %+v", f.calls)
	}
	st, _ := Load(dir)
	if len(st.Pending) != 0 || st.Kinds["compact_now"].Applied != 1 || st.Kinds["compact_now"].Shown != 1 {
		t.Errorf("state %+v", st)
	}
}

// Linux dialogs are not used until `trove notify test` checked them, and Esc snoozes.
func TestAtBreakChecksTheDialogAndSnoozes(t *testing.T) {
	dir := t.TempDir()
	_, _ = Offer(dir, copyCmd("/compact"), t0)
	clock := t0.Add(time.Hour)
	b := Break{DataDir: dir, Key: key, Stop: clock, Wait: time.Second, Now: func() time.Time { return clock },
		Sleep: func(d time.Duration) { clock = clock.Add(d) }}
	f := &fakeRun{reply: map[string]fakeReply{ToolZenity: {"", 1}}}
	d := Deps{Run: f.run, Platform: Platform{GOOS: "linux"}}
	if res, _ := AtBreak(b, ToolZenity, d); res.ID != "" || len(f.calls) != 0 {
		t.Fatalf("an unchecked zenity was used: %+v", res)
	}
	_ = Update(dir, func(st *State) error { st.DialogChecked = ToolZenity; return nil })
	if res, err := AtBreak(b, ToolZenity, d); err != nil || res.Answer != AnswerSnooze {
		t.Fatalf("%+v %v", res, err)
	}
	st, _ := Load(dir)
	if k := st.Kinds["compact_now"]; k.Snoozed != 1 || k.SnoozedUntil != clock.Add(SnoozeFor).UnixMilli() || len(st.Pending) != 1 {
		t.Errorf("%+v", k)
	}
}

// Without a desktop: one line naming `trove apply <id>`, once per break, then quiet for the snooze.
func TestStopLine(t *testing.T) {
	dir := t.TempDir()
	s := copyCmd("/compact")
	_, _ = Offer(dir, s, t0)
	line, err := StopLine(dir, key, t0.Add(time.Minute))
	id := IDFor(s.Kind, s.Action)
	if err != nil || !strings.Contains(line, "trove apply "+id) || !strings.Contains(line, "(estimated)") {
		t.Fatalf("%q %v", line, err)
	}
	if line, _ := StopLine(dir, key, t0.Add(2*time.Minute)); line != "" {
		t.Errorf("repeated within the snooze: %q", line)
	}
	if line, _ := StopLine(dir, key, t0.Add(40*time.Minute)); line == "" {
		t.Error("not shown again after the snooze")
	}
}

// The newest finding of a kind about a session replaces the queued one; a suggestion with an end drops at its end.
func TestOfferReplacesPerSessionAndExpires(t *testing.T) {
	var st State
	a, b := copyCmd("/compact"), copyCmd("/compact keep the current fix")
	a.Session, b.Session = "c-1", "c-1"
	_, _ = st.Offer(a, t0)
	_, _ = st.Offer(b, t0.Add(time.Minute))
	if len(st.Pending) != 1 || st.Pending[0].Action.Command != b.Action.Command {
		t.Fatalf("not replaced: %+v", st.Pending)
	}
	st.Pending[0].UntilMS = t0.Add(5 * time.Minute).UnixMilli()
	if _, ok := st.Pick("c-1", t0.Add(4*time.Minute), t0.Add(4*time.Minute)); !ok {
		t.Error("dropped before its end")
	}
	if _, ok := st.Pick("c-1", t0.Add(6*time.Minute), t0.Add(6*time.Minute)); ok || len(st.Pending) != 0 {
		t.Errorf("shown after its end: %+v", st.Pending)
	}
	_, _ = st.Offer(a, t0)
	st.Withdraw("compact_now", "c-1")
	if len(st.Pending) != 0 {
		t.Error("withdraw left it queued")
	}
}

// A notice carries nothing to run; Enter dismisses it, and the terminal line shows it once.
func TestNotice(t *testing.T) {
	n := Suggestion{Kind: KindRewind, Title: "Same failure 3 times", Body: "Consider /rewind.", Action: Action{Type: ActionNotice}}
	if err := n.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := n
	bad.Action.Command = "/rewind"
	if bad.Validate() == nil {
		t.Error("a notice with a command was accepted")
	}
	if msg, err := Act(Deps{}, n); err != nil || msg != "Noted." {
		t.Errorf("%q %v", msg, err)
	}
	if !strings.Contains(DialogText(n), "Enter: OK.") || applyLabel(n.Action) != "OK" {
		t.Error(DialogText(n))
	}
	dir := t.TempDir()
	if _, err := Offer(dir, n, t0); err != nil {
		t.Fatal(err)
	}
	line, err := StopLine(dir, "c-1", t0)
	if err != nil || line != "Trove: Same failure 3 times. Consider /rewind." {
		t.Fatalf("%q %v", line, err)
	}
	if st, _ := Load(dir); len(st.Pending) != 0 {
		t.Error("a notice stayed queued after it was shown")
	}
}
