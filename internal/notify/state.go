package notify

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// stateVersion is the state file's format.
const stateVersion = 1

// KindState is what is kept per kind: times and decisions, nothing else.
type KindState struct {
	// Off is "don't ask again": the kind is never shown until the user turns it back on (`trove notify reset`).
	Off bool `json:"off,omitempty"`
	// SnoozedUntil is when "Not now" ends (ms).
	SnoozedUntil int64 `json:"snoozed_until_ms,omitempty"`
	LastShown    int64 `json:"last_shown_ms,omitempty"`
	Shown        int   `json:"shown,omitempty"`
	Applied      int   `json:"applied,omitempty"`
	Snoozed      int   `json:"snoozed,omitempty"`
}

// State is notify/state.json.
type State struct {
	V       int                   `json:"v"`
	Pending []Suggestion          `json:"pending,omitempty"`
	Kinds   map[string]*KindState `json:"kinds,omitempty"`
	// Breaks maps a hashed session key to the start (ms) of the last break a suggestion was shown in, so a break
	// shows at most one.
	Breaks map[string]int64 `json:"breaks,omitempty"`
	// DialogChecked names the dialog program a `trove notify test` saw return Apply on Enter. Linux dialogs are used
	// only once it is set (the decision record: their keys are not documented).
	DialogChecked string `json:"dialog_checked,omitempty"`
}

// Dir is where the notifier keeps its files.
func Dir(dataDir string) string { return filepath.Join(dataDir, "notify") }

func statePath(dataDir string) string { return filepath.Join(Dir(dataDir), "state.json") }

// Load reads the state; a missing file is an empty state.
func Load(dataDir string) (State, error) {
	st := State{V: stateVersion}
	b, err := os.ReadFile(statePath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return State{V: stateVersion}, errors.New("notify/state.json is damaged; delete it to start again (queued suggestions are lost)")
	}
	return st, nil
}

// save writes the state through a temporary file and a rename, 0600.
func save(dataDir string, st State) error {
	st.V = stateVersion
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(Dir(dataDir), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(Dir(dataDir), "state-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		return err
	}
	return os.Rename(name, statePath(dataDir))
}

// lockWait is how long Update waits for another process holding the lock; lockStale is when a lock is taken to be
// left behind by a process that died.
const (
	lockWait  = 2 * time.Second
	lockStale = 10 * time.Second
)

// Update loads the state, lets fn change it and saves it, holding a lock file so the hooks, the waiter and the CLI
// never lose each other's writes. fn's error aborts without saving.
func Update(dataDir string, fn func(*State) error) error {
	if err := os.MkdirAll(Dir(dataDir), 0o700); err != nil {
		return err
	}
	lock := filepath.Join(Dir(dataDir), "state.lock")
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // our own data dir
		if err == nil {
			_ = f.Close()
			break
		}
		if fi, serr := os.Stat(lock); serr == nil && time.Since(fi.ModTime()) > lockStale {
			_ = os.Remove(lock)
			continue
		}
		if time.Now().After(deadline) {
			return errors.New("another Trove process is updating notify/state.json; try again in a moment")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = os.Remove(lock) }()
	st, err := Load(dataDir)
	if err != nil {
		return err
	}
	if err := fn(&st); err != nil {
		return err
	}
	return save(dataDir, st)
}

// promptMarker is the empty file whose time says when the session's last prompt came. Its name is the hashed
// session key the hooks already use; it holds nothing.
func promptMarker(dataDir, key string) string {
	return filepath.Join(Dir(dataDir), "prompt", key)
}

// NotePrompt records that the session got a prompt now. The hooks call it on every UserPromptSubmit while
// suggestions are on, so a break waiting to show knows the user went on typing.
func NotePrompt(dataDir, key string, now time.Time) error {
	p := promptMarker(dataDir, key)
	if err := os.Chtimes(p, now, now); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o600) //nolint:gosec // our own data dir, hashed name
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Chtimes(p, now, now)
}

// LastPrompt is when the session's last prompt came, zero if none was recorded.
func LastPrompt(dataDir, key string) time.Time {
	fi, err := os.Stat(promptMarker(dataDir, key))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// pruneMarkers removes prompt markers older than a day: their sessions are over.
func pruneMarkers(dataDir string, now time.Time) {
	dir := filepath.Join(Dir(dataDir), "prompt")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > 24*time.Hour {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
