package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/notify"
)

// notifyRunner runs the dialog, clipboard and `open` programs; tests replace it with a fake.
var notifyRunner notify.Runner = notify.ExecRunner

// notifyPlatform describes this machine for channel choice; tests replace it.
var notifyPlatform = func(a *App) notify.Platform {
	return notify.Platform{GOOS: runtime.GOOS, Getenv: a.Getenv, LookPath: func(n string) bool { _, err := exec.LookPath(n); return err == nil }}
}

// sessionKeyRE is a hashed session key as the hooks make them; the waiter takes nothing else as --session.
var sessionKeyRE = regexp.MustCompile(`^[cxug]-[0-9a-f]{24}$`)

func newNotify(a *App) *cobra.Command {
	c := &cobra.Command{
		Use:   "notify",
		Short: "Press-Enter suggestions shown at task breaks",
		Long: "Suggestions are things only you can do in a running session (such as /compact) or settings changes Trove\n" +
			"would make, shown once per task break when [notifications] suggestions = true. Enter applies a settings\n" +
			"change (undo with `trove undo`) or copies a command for you to paste; Esc is \"not now\" for 30 minutes.\n" +
			"See docs/notifications.md.",
	}
	c.AddCommand(newNotifyList(a), newNotifyTest(a), newNotifyReset(a), newNotifyWait(a))
	return c
}

type notifyListReport struct {
	Enabled bool                         `json:"enabled"`
	Desktop bool                         `json:"desktop"`
	Dialog  string                       `json:"dialog"`
	Pending []notify.Suggestion          `json:"pending"`
	Kinds   map[string]*notify.KindState `json:"kinds"`
}

func newNotifyList(a *App) *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "Show the queued suggestions and what was decided per kind", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			dir, cfg, err := loadConfig(a)
			if err != nil {
				return err
			}
			st, err := notify.Load(dir)
			if err != nil {
				return err
			}
			p := notifyPlatform(a)
			tool := p.DialogTool()
			if tool != "" && !notify.Usable(tool, st.DialogChecked) {
				tool += " (not checked yet: run `trove notify test`)"
			}
			r := notifyListReport{Enabled: cfg.Notifications.Suggestions, Desktop: cfg.Notifications.Desktop, Dialog: tool,
				Pending: st.Pending, Kinds: st.Kinds}
			if r.Pending == nil {
				r.Pending = []notify.Suggestion{}
			}
			var b strings.Builder
			if !r.Enabled {
				b.WriteString("Suggestions are off. Turn them on with `suggestions = true` under [notifications] in your Trove config.\n")
			}
			if len(st.Pending) == 0 {
				b.WriteString("No suggestions queued.")
			}
			for _, s := range st.Pending {
				fmt.Fprintf(&b, "%s  %s\n    %s\n", s.ID, s.Title, s.Body)
				if s.Saving.Text != "" {
					fmt.Fprintf(&b, "    Saving: %s (%s)\n", s.Saving.Text, s.Saving.Label)
				}
				if s.Action.Type == notify.ActionCopyCommand {
					fmt.Fprintf(&b, "    Command: %s\n", s.Action.Command)
				}
				fmt.Fprintf(&b, "    Apply: trove apply %s\n", s.ID)
			}
			return a.emit(r, strings.TrimRight(b.String(), "\n"))
		},
	}
}

// applyFixFunc applies a `trove fix` fix for the project, as `trove fix --apply` does after the user said yes.
func applyFixFunc(a *App, project string) func(string) (string, error) {
	return func(id string) (string, error) {
		e, closer, err := fixEnv(a, project)
		if err != nil {
			return "", err
		}
		defer closer()
		res, err := fixer.Apply(context.Background(), e, []string{id})
		if err != nil {
			return "", err
		}
		if len(res) == 0 {
			return "", errors.New("nothing was applied")
		}
		r := res[0]
		switch r.Status {
		case "applied":
			return fmt.Sprintf("Applied. It takes effect in your next session; undo with `trove undo %s`.", id), nil
		case "queued":
			return r.Detail, nil
		}
		return "", fmt.Errorf("not applied: %s", r.Detail)
	}
}

type applyReport struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

func newApply(a *App) *cobra.Command {
	var project string
	c := &cobra.Command{
		Use:   "apply <id>",
		Short: "Apply a queued suggestion (what Enter does in its dialog)",
		Long: "Applies the suggestion with this id, from `trove notify list` or the line Trove showed at the end of a turn.\n" +
			"A settings change is written through `trove fix` (undo with `trove undo`); a command is copied to your\n" +
			"clipboard for you to paste into Claude Code. Trove never runs a command in your session.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dir, err := a.ResolveDataDir()
			if err != nil {
				return err
			}
			st, err := notify.Load(dir)
			if err != nil {
				return err
			}
			s, ok := st.Find(args[0])
			if !ok {
				return fmt.Errorf("no queued suggestion %s; run `trove notify list` to see what is queued", args[0])
			}
			d := notify.Deps{Run: notifyRunner, Platform: notifyPlatform(a), Bundle: a.Getenv("__CFBundleIdentifier"),
				ApplyFix: applyFixFunc(a, project)}
			msg, err := notify.Act(d, s)
			if err != nil {
				return err
			}
			if err := notify.Update(dir, func(st *notify.State) error {
				_, derr := st.Decide(s.ID, notify.AnswerApply, time.Now())
				return derr
			}); err != nil {
				return err
			}
			return a.emit(applyReport{ID: s.ID, Kind: s.Kind, Action: s.Action.Type, Detail: msg}, msg)
		},
	}
	c.Flags().StringVar(&project, "project", "", "project folder a settings change is for (default: the current folder)")
	return c
}

type notifyTestReport struct {
	Dialog  string        `json:"dialog"`
	Answer  notify.Answer `json:"answer"`
	Checked bool          `json:"checked"`
	Detail  string        `json:"detail"`
}

// testSuggestion is the sample `trove notify test` shows. Enter copies a harmless command.
func testSuggestion() notify.Suggestion {
	a := notify.Action{Type: notify.ActionCopyCommand, Command: "/help"}
	return notify.Suggestion{ID: notify.IDFor("test", a), Kind: "test", Title: "Test suggestion",
		Body: "This is how a Trove suggestion looks. Press Enter to check that it applies.", Action: a}
}

func newNotifyTest(a *App) *cobra.Command {
	return &cobra.Command{
		Use: "test", Short: "Show a sample suggestion dialog and check that Enter applies it", Args: cobra.NoArgs,
		Long: "Shows a sample dialog. Press Enter: the sample copies /help to your clipboard. On Linux, suggestions use a\n" +
			"dialog only after this test saw Enter apply on this machine. Without a desktop it says what you will see instead.",
		RunE: func(*cobra.Command, []string) error {
			dir, err := a.ResolveDataDir()
			if err != nil {
				return err
			}
			p := notifyPlatform(a)
			tool := p.DialogTool()
			if tool == "" {
				msg := "No desktop dialog is available here (no display, an SSH session, or no osascript, zenity or kdialog). " +
					"Suggestions will show as one line when a turn ends, and `trove apply <id>` applies them."
				return a.emit(notifyTestReport{Detail: msg}, msg)
			}
			s := testSuggestion()
			ans, err := notify.Ask(notifyRunner, tool, s)
			if err != nil {
				return fmt.Errorf("the %s dialog could not be shown: %v", tool, err)
			}
			r := notifyTestReport{Dialog: tool, Answer: ans}
			switch ans {
			case notify.AnswerApply:
				msg, err := notify.Act(notify.Deps{Run: notifyRunner, Platform: p, Bundle: a.Getenv("__CFBundleIdentifier")}, s)
				if err != nil {
					return err
				}
				if err := notify.Update(dir, func(st *notify.State) error { st.DialogChecked = tool; return nil }); err != nil {
					return err
				}
				r.Checked, r.Detail = true, "Enter applied. "+msg+" Suggestions may use the "+tool+" dialog."
			default:
				r.Detail = "The dialog did not return Apply (" + string(ans) + "). If you pressed Enter, suggestions will not use the " +
					tool + " dialog on this machine; they will show as a line at the end of a turn instead."
			}
			return a.emit(r, r.Detail)
		},
	}
}

func newNotifyReset(a *App) *cobra.Command {
	return &cobra.Command{
		Use: "reset [kind]", Short: "Turn a kind you silenced with \"Don't ask again\" back on (all kinds with no argument)",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dir, err := a.ResolveDataDir()
			if err != nil {
				return err
			}
			kind := ""
			if len(args) == 1 {
				kind = args[0]
			}
			if err := notify.Update(dir, func(st *notify.State) error { st.Reset(kind); return nil }); err != nil {
				return err
			}
			what := "every kind"
			if kind != "" {
				what = kind
			}
			return a.emit(map[string]string{"reset": what}, "Suggestions are on again for "+what+".")
		},
	}
}

// newNotifyWait is the background waiter the Stop hook starts. Not for people.
func newNotifyWait(a *App) *cobra.Command {
	var session, bundle, project string
	var stopMS int64
	var waitSec int
	c := &cobra.Command{
		Use: "wait", Short: "Wait out a task break and show its suggestion (started by the Stop hook)", Hidden: true, Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if !sessionKeyRE.MatchString(session) || stopMS <= 0 || waitSec < 1 || waitSec > 600 {
				return errors.New("trove notify wait is started by the Stop hook with --session, --stop and --wait")
			}
			dir, err := a.ResolveDataDir()
			if err != nil {
				return err
			}
			p := notifyPlatform(a)
			tool := p.DialogTool()
			if tool == "" {
				return nil
			}
			b := notify.Break{DataDir: dir, Key: session, Stop: time.UnixMilli(stopMS), Wait: time.Duration(waitSec) * time.Second,
				Now: time.Now, Sleep: time.Sleep}
			res, err := notify.AtBreak(b, tool, notify.Deps{Run: notifyRunner, Platform: p, Bundle: bundle, ApplyFix: applyFixFunc(a, project)})
			if err != nil {
				return err
			}
			return a.emit(res, strconv.Quote(string(res.Answer)))
		},
	}
	c.Flags().StringVar(&session, "session", "", "hashed session key")
	c.Flags().Int64Var(&stopMS, "stop", 0, "when the turn ended (ms)")
	c.Flags().IntVar(&waitSec, "wait", 20, "seconds without a prompt before it is a break")
	c.Flags().StringVar(&bundle, "bundle", "", "the terminal's macOS bundle id")
	c.Flags().StringVar(&project, "project", "", "the session's project folder, for a settings change")
	return c
}

// suggestionsStep is setup's offer of press-Enter suggestions (off by default; the decision record, 2026-12-13). A
// second question asks for the desktop dialog, because it shares [notifications] desktop with the session-end
// receipt. flag turns both on without asking where a dialog exists.
func suggestionsStep(a *App, rep *setupReport, dir string, n config.Notifications, flag bool) (string, error) {
	tool := notifyPlatform(a).DialogTool()
	if n.Suggestions {
		rep.Suggestions, rep.SuggestionsDialog = true, n.Desktop && tool != ""
		return "", nil
	}
	consent := flag
	if !consent && !a.JSON {
		consent = a.confirm("Offer suggestions at task breaks? When a turn ends and you pause, Trove may offer one thing only " +
			"you can do, such as /compact, or a settings change it would make. Enter applies it (a command is copied for you " +
			"to paste; Trove never runs it), Esc means not now. Off again with `suggestions = false` under [notifications].")
	}
	if !consent {
		return "Suggestions not turned on. Turn them on later with `trove setup --suggestions`.\n\n", nil
	}
	desktop := n.Desktop
	if !desktop && tool != "" {
		desktop = flag || !a.JSON && a.confirm("Show them in a desktop dialog? It takes focus while it is open. This sets "+
			"[notifications] desktop = true, which also shows a short receipt when a session ends.")
	}
	if err := ensureConfigFile(dir); err != nil {
		return "", err
	}
	if err := config.SetNotifications(dir, true, desktop); err != nil {
		return "", err
	}
	rep.Suggestions, rep.SuggestionsDialog = true, desktop && tool != ""
	how := "as a line at the end of a turn; apply one with `trove apply <id>`"
	if rep.SuggestionsDialog {
		how = "in a dialog when you pause after a turn"
		if !notify.Usable(tool, "") {
			how += " once `trove notify test` has checked the " + tool + " dialog on this machine (until then, as a line at the end of a turn)"
		}
	}
	return "Suggestions are on. They show " + how + ". See `trove notify list`.\n\n", nil
}
