package hooks

import (
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/notify"
)

// EventStop runs on Claude Code's Stop event, when a turn ends: the start of a possible task break for the
// press-Enter suggestions (internal/notify, docs/decisions/press-enter-notifications.md). It never blocks the stop
// and never asks Claude to go on.
const EventStop = "stop_suggest"

// What this relies on (code.claude.com/docs/en/hooks, read 2026-12-13): Stop fires when the main agent finishes
// responding. systemMessage is a "Warning message shown to the user"; the page also says some events "discard them
// or deliver systemMessage somewhere other than the transcript", and does not say where Stop shows it. So the line is
// the no-desktop fallback only, and `trove apply` and `trove notify list` always work without it.

// lookPath reports whether a program is installed.
func lookPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// suggestPlatform describes the machine for channel choice; tests replace it.
var suggestPlatform = func(getenv func(string) string) notify.Platform {
	return notify.Platform{GOOS: runtime.GOOS, Getenv: getenv, LookPath: lookPath}
}

func (h *handler) platform() notify.Platform { return suggestPlatform(h.getenv) }

// suggestionsOn reports whether suggestions are on, and the settings. It reads the config, so it runs at a turn's end
// or a resume, never per tool call.
func (h *handler) suggestionsOn() (config.Notifications, bool) {
	cfg, err := config.Load(h.dir, h.getenv)
	if err != nil || !cfg.Notifications.Suggestions {
		return config.Notifications{}, false
	}
	return cfg.Notifications, true
}

// stopSuggest is the Stop hook. With a desktop dialog it starts the background waiter, which shows the break's one
// suggestion if no prompt comes for break_seconds; without one it returns that suggestion as a one-line
// systemMessage. It does nothing when nothing is queued.
func (h *handler) stopSuggest(in Input, key string) ([]byte, error) {
	if h.agent != AgentClaude {
		return nil, nil
	}
	n, ok := h.suggestionsOn()
	if !ok {
		return nil, nil
	}
	h.produceAtStop(in, key)
	now := h.now()
	if h.startWaiter(n, key, in.Cwd, now) {
		return nil, nil
	}
	line, err := notify.StopLine(h.dir, key, now)
	if err != nil || line == "" {
		return nil, err
	}
	b, _ := json.Marshal(map[string]any{"systemMessage": line})
	return b, nil
}

// resumeSuggest starts the waiter when a session is resumed: a resume is a task break too. Only the desktop
// channel is used here; the line waits for the session's first Stop.
func (h *handler) resumeSuggest(in Input, key string) {
	if h.agent != AgentClaude || in.Source != "resume" {
		return
	}
	if n, ok := h.suggestionsOn(); ok {
		h.itemClear(in, key)
		h.startWaiter(n, key, in.Cwd, h.now())
	}
}

// startWaiter starts `trove notify wait` in the background when the desktop channel can be used and something is
// queued that this break could show. It reports whether the desktop channel is in use, even when there was nothing
// to show, so the terminal line is not used beside it.
//
// cwd, the session's folder, goes to the waiter as an argument so a settings change is planned for that project; it is
// never stored.
func (h *handler) startWaiter(n config.Notifications, key, cwd string, at time.Time) bool {
	if !n.Desktop || h.spawn == nil {
		return false
	}
	tool := h.platform().DialogTool()
	st, err := notify.Load(h.dir)
	if err != nil || tool == "" || !notify.Usable(tool, st.DialogChecked) {
		return false
	}
	if _, ok := st.Pick(key, at, at); !ok {
		return true
	}
	args := []string{"notify", "wait", "--data-dir", h.dir, "--session", key, "--stop", strconv.FormatInt(at.UnixMilli(), 10),
		"--wait", strconv.Itoa(n.BreakSeconds)}
	if cwd != "" {
		args = append(args, "--project", cwd)
	}
	if b := h.getenv("__CFBundleIdentifier"); b != "" {
		args = append(args, "--bundle", b)
	}
	if err := h.spawn(args); err != nil {
		logf(h.dir, EventStop, "could not start the suggestion waiter: %v", err)
		return false
	}
	return true
}

// notePromptForSuggestions records that the session got a prompt, so a waiter knows the break ended. Only while the
// notifier has a folder: nothing is written for a user who never turned suggestions on.
func (h *handler) notePromptForSuggestions(key string) {
	if _, err := os.Stat(notify.Dir(h.dir)); err != nil {
		return
	}
	if err := notify.NotePrompt(h.dir, key, h.now()); err != nil {
		logf(h.dir, EventPromptSubmit, "suggestion marker: %v", err)
	}
	// A prompt after a resume has rebuilt the cache: a queued "clear instead" is over.
	b := &batch{key: key}
	b.drop(notify.KindClear)
	h.commit(b, h.now())
}
