package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/notify"
)

// suggestRig drives the Stop, SessionStart and UserPromptSubmit hooks with a fake spawn and platform.
type suggestRig struct {
	*rig
	spawned [][]string
	tool    string // the dialog program the fake platform has, "" for none
}

func newSuggestRig(t *testing.T, suggestions, desktop bool, tool string) *suggestRig {
	t.Helper()
	r := &suggestRig{rig: newRig(t, nil), tool: tool}
	r.env = func(k string) string {
		if k == "__CFBundleIdentifier" {
			return "com.microsoft.VSCode"
		}
		return ""
	}
	old := suggestPlatform
	suggestPlatform = func(getenv func(string) string) notify.Platform {
		return notify.Platform{GOOS: "darwin", Getenv: getenv, LookPath: func(n string) bool { return n == r.tool }}
	}
	t.Cleanup(func() { suggestPlatform = old })
	cfg := "[notifications]\nsuggestions = " + strconv.FormatBool(suggestions) + "\ndesktop = " + strconv.FormatBool(desktop) + "\n"
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, config.FileName), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *suggestRig) hook(event string, in map[string]any) string {
	r.t.Helper()
	in["session_id"] = sessionID
	in["cwd"] = r.files
	b, _ := json.Marshal(in)
	var out bytes.Buffer
	code := Main(Env{Args: []string{event, "--data-dir", r.dir}, Stdin: bytes.NewReader(b), Stdout: &out, Getenv: r.env,
		Now: func() time.Time { return r.now }, Spawn: func(args []string) error { r.spawned = append(r.spawned, args); return nil }})
	if code != 0 {
		r.t.Fatalf("%s exit %d", event, code)
	}
	return out.String()
}

func (r *suggestRig) stop() string {
	return r.hook(EventStop, map[string]any{"hook_event_name": "Stop", "stop_hook_active": false})
}

func (r *suggestRig) offer() {
	r.t.Helper()
	a := notify.Action{Type: notify.ActionCopyCommand, Command: "/compact"}
	if _, err := notify.Offer(r.dir, notify.Suggestion{Kind: "compact_now", Title: "Compact now", Body: "b", Action: a}, r.now); err != nil {
		r.t.Fatal(err)
	}
}

func TestStopHookDoesNothingWhenOffOrEmpty(t *testing.T) {
	r := newSuggestRig(t, false, true, notify.ToolOsascript)
	r.offer()
	if out := r.stop(); out != "" || len(r.spawned) != 0 {
		t.Errorf("suggestions off: %q %v", out, r.spawned)
	}
	r2 := newSuggestRig(t, true, true, notify.ToolOsascript)
	if out := r2.stop(); out != "" || len(r2.spawned) != 0 {
		t.Errorf("nothing queued: %q %v", out, r2.spawned)
	}
	if _, err := os.Stat(notify.Dir(r2.dir)); err == nil {
		t.Error("a user with nothing queued got a notify folder")
	}
}

// With a desktop dialog the Stop hook starts the waiter and says nothing in the terminal.
func TestStopHookStartsTheWaiter(t *testing.T) {
	r := newSuggestRig(t, true, true, notify.ToolOsascript)
	r.offer()
	if out := r.stop(); out != "" {
		t.Errorf("terminal line beside the dialog: %q", out)
	}
	if len(r.spawned) != 1 {
		t.Fatalf("spawned %v", r.spawned)
	}
	got := strings.Join(r.spawned[0], " ")
	for _, w := range []string{"notify wait", "--session " + r.key(), "--stop " + strconv.FormatInt(r.now.UnixMilli(), 10),
		"--wait 20", "--project " + r.files, "--bundle com.microsoft.VSCode"} {
		if !strings.Contains(got, w) {
			t.Errorf("waiter args lack %q: %s", w, got)
		}
	}
}

// Without a desktop (desktop off, no dialog program, or a Linux dialog not checked yet) the Stop hook returns one
// line naming `trove apply`.
func TestStopHookTerminalLine(t *testing.T) {
	for _, c := range []struct {
		name    string
		desktop bool
		tool    string
	}{
		{"desktop off", false, notify.ToolOsascript},
		{"no dialog program", true, ""},
	} {
		r := newSuggestRig(t, true, c.desktop, c.tool)
		r.offer()
		out := r.stop()
		var v struct {
			Msg string `json:"systemMessage"`
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil || !strings.Contains(v.Msg, "trove apply n-") || len(r.spawned) != 0 {
			t.Errorf("%s: %q %v", c.name, out, r.spawned)
		}
		r.now = r.now.Add(time.Minute)
		if out := r.stop(); out != "" {
			t.Errorf("%s: repeated on the next turn: %q", c.name, out)
		}
	}
}

// A prompt is recorded for a waiting break, and a resume starts a waiter too.
func TestPromptMarkerAndResume(t *testing.T) {
	r := newSuggestRig(t, true, true, notify.ToolOsascript)
	r.offer()
	r.now = r.now.Add(time.Minute)
	r.hook(EventPromptSubmit, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "yes", "prompt_id": "p1"})
	if got := notify.LastPrompt(r.dir, r.key()); !got.Equal(r.now) {
		t.Errorf("last prompt %v, want %v", got, r.now)
	}
	r.hook(EventReset, map[string]any{"hook_event_name": "SessionStart", "source": "resume"})
	if len(r.spawned) != 1 {
		t.Errorf("resume spawned %v", r.spawned)
	}
	r.hook(EventReset, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	if len(r.spawned) != 1 {
		t.Errorf("a fresh start is not a break: %v", r.spawned)
	}
}
