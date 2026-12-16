package notify

import (
	"bytes"
	"errors"
	"os/exec"
	"strconv"
	"strings"
)

// Runner runs a fixed program with arguments and standard input, and returns its standard output and exit code.
// err is set only when the program could not be run at all.
type Runner func(stdin, name string, args ...string) (stdout string, code int, err error)

// ExecRunner runs programs for real.
func ExecRunner(stdin, name string, args ...string) (string, int, error) {
	cmd := exec.Command(name, args...) //nolint:gosec // fixed programs; text goes as arguments or stdin, never a shell
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, err
	}
	return out.String(), 0, nil
}

// Dialog programs.
const (
	ToolOsascript = "osascript"
	ToolZenity    = "zenity"
	ToolKdialog   = "kdialog"
)

// Button labels.
const (
	labelNotNow = "Not now"
	labelNever  = "Don't ask again"
)

// GiveUpSeconds is how long a dialog waits for an answer before it closes by itself (counted as "Not now").
const GiveUpSeconds = 60

// Platform is what channel choice depends on. Tests fill it in.
type Platform struct {
	GOOS   string
	Getenv func(string) string
	// LookPath reports whether a program is installed.
	LookPath func(string) bool
}

func (p Platform) env(k string) string {
	if p.Getenv == nil {
		return ""
	}
	return p.Getenv(k)
}

// HasDesktop reports whether a dialog can reach the user: macOS outside an SSH session, or Linux with a display.
func (p Platform) HasDesktop() bool {
	switch p.GOOS {
	case "darwin":
		return p.env("SSH_CONNECTION") == "" && p.env("SSH_TTY") == ""
	case "linux":
		return p.env("DISPLAY") != "" || p.env("WAYLAND_DISPLAY") != ""
	}
	return false
}

// DialogTool is the dialog program to use, or "" when there is none. On Linux, zenity comes first, then kdialog.
func (p Platform) DialogTool() string {
	if !p.HasDesktop() || p.LookPath == nil {
		return ""
	}
	switch p.GOOS {
	case "darwin":
		if p.LookPath(ToolOsascript) {
			return ToolOsascript
		}
	case "linux":
		for _, t := range []string{ToolZenity, ToolKdialog} {
			if p.LookPath(t) {
				return t
			}
		}
	}
	return ""
}

// Usable reports whether tool may be used for suggestions. osascript was checked on 2026-12-13 (Enter returned
// Apply, Esc cancelled; the decision record). The Linux programs' keys are not documented, so each is used only
// after `trove notify test` saw Enter return Apply on this machine (checked names it).
func Usable(tool, checked string) bool {
	switch tool {
	case ToolOsascript:
		return true
	case ToolZenity, ToolKdialog:
		return checked == tool
	}
	return false
}

// applyLabel is the default button's label for an action.
func applyLabel(a Action) string {
	switch a.Type {
	case ActionCopyCommand:
		return "Copy command"
	case ActionNotice:
		return "OK"
	}
	return "Apply"
}

// DialogText is the dialog's text: the body, the saving with its label, and what Enter does.
func DialogText(s Suggestion) string {
	var b strings.Builder
	b.WriteString(s.Body)
	if s.Saving.Text != "" {
		b.WriteString("\n\nSaving: " + s.Saving.Text + " (" + s.Saving.Label + ").")
	}
	b.WriteString("\n\n")
	switch s.Action.Type {
	case ActionCopyCommand:
		b.WriteString("Enter copies " + s.Action.Command + " to your clipboard (replacing what is there) and brings your terminal forward. Paste it into Claude Code and send it; Trove does not run it.")
	case ActionApplySettings:
		b.WriteString("Enter applies this change for your next session. `trove undo` reverses it.")
	case ActionNotice:
		b.WriteString("Enter: OK.")
	}
	b.WriteString(" Esc: not now (30 minutes).")
	return b.String()
}

// osascriptDialog is the macOS dialog. The texts go as arguments to the run handler, so nothing in them is ever
// read as AppleScript.
var osascriptDialog = []string{
	"-e", "on run argv",
	"-e", `set r to display dialog (item 2 of argv) with title (item 1 of argv) buttons {"` + labelNever + `", "` + labelNotNow + `", (item 3 of argv)} default button 3 cancel button 2 giving up after (item 4 of argv as integer)`,
	"-e", `if gave up of r then return "gave up"`,
	"-e", "return button returned of r",
	"-e", "end run",
}

// Ask shows s in a dialog and returns the answer. Enter is the default button (apply); Esc is "Not now".
func Ask(run Runner, tool string, s Suggestion) (Answer, error) {
	title, text, apply := "Trove: "+s.Title, DialogText(s), applyLabel(s.Action)
	give := strconv.Itoa(GiveUpSeconds)
	switch tool {
	case ToolOsascript:
		out, code, err := run("", ToolOsascript, append(append([]string{}, osascriptDialog...), title, text, apply, give)...)
		if err != nil {
			return AnswerUnknown, err
		}
		switch strings.TrimSpace(out) {
		case apply:
			return AnswerApply, nil
		case labelNever:
			return AnswerNever, nil
		}
		if code != 0 || strings.TrimSpace(out) == "gave up" {
			return AnswerSnooze, nil // Esc is the cancel button: "User canceled. (-128)", exit 1
		}
		return AnswerUnknown, nil
	case ToolZenity:
		out, code, err := run("", ToolZenity, "--question", "--no-markup", "--title", title, "--text", text,
			"--ok-label", apply, "--cancel-label", labelNotNow, "--extra-button", labelNever, "--timeout", give)
		if err != nil {
			return AnswerUnknown, err
		}
		switch {
		case code == 0:
			return AnswerApply, nil
		case strings.TrimSpace(out) == labelNever:
			return AnswerNever, nil
		}
		return AnswerSnooze, nil // Cancel (1) or timeout (5)
	case ToolKdialog:
		// Two buttons only: which key gives which answer is not documented for a third.
		_, code, err := run("", ToolKdialog, "--title", title, "--yes-label", apply, "--no-label", labelNotNow, "--yesno", text)
		if err != nil {
			return AnswerUnknown, err
		}
		if code == 0 {
			return AnswerApply, nil
		}
		return AnswerSnooze, nil
	}
	return AnswerUnknown, errors.New("no dialog program")
}

// Copy puts text on the clipboard: pbcopy on macOS, wl-copy on Wayland, xclip on X11.
func Copy(run Runner, p Platform, text string) error {
	var name string
	var args []string
	switch {
	case p.GOOS == "darwin":
		name = "pbcopy"
	case p.GOOS == "linux" && p.env("WAYLAND_DISPLAY") != "" && p.LookPath != nil && p.LookPath("wl-copy"):
		name = "wl-copy"
	case p.GOOS == "linux" && p.LookPath != nil && p.LookPath("xclip"):
		name, args = "xclip", []string{"-selection", "clipboard"}
	default:
		return errors.New("no clipboard program found (pbcopy, wl-copy or xclip); copy the command from `trove notify list` instead")
	}
	_, code, err := run(text, name, args...)
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New(name + " failed; copy the command from `trove notify list` instead")
	}
	return nil
}

// bundleIDRE-like check: a macOS bundle id is letters, digits, dots and hyphens.
func validBundle(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r == '.' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// Front brings the terminal's app forward on macOS (`open -b <bundle id>`, the bundle id the terminal exports as
// __CFBundleIdentifier). It activates the app, not a window or tab. Elsewhere it does nothing.
func Front(run Runner, p Platform, bundle string) {
	if p.GOOS != "darwin" || !validBundle(bundle) {
		return
	}
	_, _, _ = run("", "open", "-b", bundle)
}
