package fixer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/usetrove/trove/internal/gateway/session"
	"github.com/usetrove/trove/internal/settings"
	"github.com/usetrove/trove/internal/setup"
)

// Settings Autopilot writes per repo, between sessions, under the repo settings policy (docs/autopilot.md, "Repo
// settings policy"). These are the file-level steps; the decisions are internal/autopilot's.
//
// Where (code.claude.com/docs/en/settings, read 2026-12-13): `.claude/settings.local.json` in the project is the
// "project local" scope, for one person's overrides in one repo. "Settings precedence, highest first: managed
// settings, command line, project local, shared project, user." Environment variables are not a level in that stack;
// each key's own variable outranks it (see each item). Every key written here is listed with scope "Any file" in the
// settings reference. "Claude Code keeps it out of git when it creates the file; if you create it by hand, add it to
// `.gitignore` yourself": so Trove creates the file only where git already ignores it.
//
// Claude Code "watches your settings files and reloads them when they change", so a change is written only while no
// other agent session is active (OtherSessionActive), and it reaches the next session (PRINCIPLES.md rule 5).

// Fix kinds of the repo settings policy, one per item.
const (
	RepoCacheTTL      = "repo_cache_ttl"
	RepoBackgroundOff = "repo_background_off"
	RepoEffort        = "repo_effort"
	RepoModel         = "repo_model"
)

// RepoSetting is one key and the value Autopilot writes: a string or a bool.
type RepoSetting struct {
	Key   string
	Value any
}

// RepoLocalPath is the repo's local Claude Code settings file for a session that started in start. "If you start
// Claude Code in a subdirectory of a git repository, it reads and writes that file at the repository root"; "In a
// worktree, it uses the file at the main checkout's root". "When the file stays with .claude/settings.json instead:
// outside a git repository, when the repository root is your home directory, on Windows, or when the repository
// root or its .git or .claude entry isn't owned by your user." (code.claude.com/docs/en/settings, "Where Claude Code
// keeps the local file in a git repository", read 2026-12-13; from v2.1.211, earlier versions kept it in the
// starting folder and still read a file left there.)
func RepoLocalPath(e *Env, start string) string {
	stay := filepath.Join(start, ".claude", "settings.local.json")
	if start == "" || runtime.GOOS == "windows" {
		return stay
	}
	out, err := exec.Command("git", "-C", start, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir").Output() //nolint:gosec // fixed program and arguments
	if err != nil {
		return stay // not a git repository
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return stay
	}
	root, common := filepath.Clean(lines[0]), filepath.Clean(lines[1])
	if filepath.Base(common) == ".git" {
		root = filepath.Dir(common) // a worktree: the main checkout
	}
	if e.Home != "" && filepath.Clean(e.Home) == root {
		return stay
	}
	for _, p := range []string{root, filepath.Join(root, ".git"), filepath.Join(root, ".claude")} {
		if _, err := os.Lstat(p); err == nil && !ownedByUser(p) {
			return stay
		}
	}
	return filepath.Join(root, ".claude", "settings.local.json")
}

// LocalPath is RepoLocalPath for the session's folder.
func (e *Env) LocalPath() string {
	if e.ProjectDir == "" {
		return ""
	}
	return RepoLocalPath(e, e.ProjectDir)
}

// repoFile is a settings file that can decide a repo setting, and how a reason names it.
type repoFile struct{ path, kind string }

// repoSettingsFiles are the files whose keys decide a repo setting, highest first: managed settings, the local file
// (and one an earlier version left in the starting folder), the shared project file, the user file.
func repoSettingsFiles(e *Env) []repoFile {
	managed := e.ManagedFiles
	if managed == nil {
		managed = settings.ManagedClaudeFiles(runtime.GOOS, os.ReadDir)
	}
	var out []repoFile
	for _, p := range managed {
		out = append(out, repoFile{p, "your organization's managed Claude Code settings"})
	}
	if e.ProjectDir != "" {
		local, legacy := e.LocalPath(), filepath.Join(e.ProjectDir, ".claude", "settings.local.json")
		out = append(out, repoFile{local, "this repo's local Claude Code settings"})
		if legacy != local {
			out = append(out, repoFile{legacy, "this folder's local Claude Code settings"})
		}
		out = append(out, repoFile{filepath.Join(e.ProjectDir, ".claude", "settings.json"), "this repo's shared Claude Code settings"})
	}
	if e.ClaudeDir != "" {
		out = append(out, repoFile{filepath.Join(e.ClaudeDir, "settings.json"), "your Claude Code user settings"})
	}
	return out
}

// RepoUserChoice says why Autopilot must leave keys alone in this repo: the user or their organization set one of
// them, or one of the variables that outrank them, somewhere Trove can see. ownFixID is Autopilot's own applied fix
// ("" if none); while it is in place, its keys in the local file are not the user's. It returns "" when nothing
// decides them. Values are read in memory only; the text names keys, variables and kinds of file, never a path (it
// is stored as a reason).
func RepoUserChoice(ctx context.Context, e *Env, keys, envs []string, ownFixID string) string {
	for _, k := range envs {
		if strings.TrimSpace(e.getenv(k)) != "" {
			return "you set " + k + " in your environment"
		}
	}
	local := e.LocalPath()
	own := false
	if ownFixID != "" {
		own, _ = FixInPlace(ctx, e, ownFixID)
	}
	for _, f := range repoSettingsFiles(e) {
		raw, err := e.readFile(f.path)
		if err != nil || len(raw) == 0 {
			continue
		}
		var doc map[string]json.RawMessage
		if json.Unmarshal(raw, &doc) != nil {
			return f.kind + " are not plain JSON, so Trove cannot tell what they set"
		}
		env := map[string]json.RawMessage{}
		if r, ok := doc["env"]; ok {
			_ = json.Unmarshal(r, &env)
		}
		for _, k := range envs {
			if _, ok := env[k]; ok {
				return "env." + k + " is set in " + f.kind
			}
		}
		for _, k := range keys {
			if _, ok := doc[k]; ok && !(f.path == local && own) {
				return k + " is set in " + f.kind
			}
		}
	}
	return ""
}

// LocalFileProblem says why Autopilot may not write the repo's local settings file, or "". A file that exists may be
// edited. A missing one is created only when git ignores it there, or the folder is not in a git repository, so the
// file Trove creates is never committed by mistake. Claude Code itself adds the file to the global git excludes only
// when it writes the file (code.claude.com/docs/en/settings, read 2026-12-13); Trove does not touch git's files.
func LocalFileProblem(e *Env) string {
	path := e.LocalPath()
	if path == "" {
		return "the session's folder is not known"
	}
	if _, err := os.Stat(path); err == nil {
		return ""
	}
	root := filepath.Dir(filepath.Dir(path))
	cmd := exec.Command("git", "-C", root, "check-ignore", "-q", filepath.Join(".claude", "settings.local.json")) //nolint:gosec // fixed program and arguments
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return "" // ignored
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		return "it would have to create .claude/settings.local.json, and git does not ignore that file in this repo"
	case errors.As(err, &ee):
		return "" // not a git repository (exit 128): nothing to commit it to
	}
	return "it would have to create .claude/settings.local.json, and git could not be run to check that it is ignored"
}

// repoFixID is Autopilot's id for a repo change, distinct from any `trove fix` id.
func repoFixID(kind, path string, kv []RepoSetting) string {
	parts := []string{path}
	for _, s := range kv {
		parts = append(parts, fmt.Sprintf("%s=%v", s.Key, s.Value))
	}
	return fixID(kind, append(parts, "autopilot")...)
}

// setJSONValue sets one top-level key to a string or a bool.
func setJSONValue(src []byte, key string, v any) ([]byte, error) {
	switch x := v.(type) {
	case string:
		return SetJSONString(src, key, x)
	case bool:
		return SetJSONBool(src, key, x)
	}
	return nil, fmt.Errorf("%s: unsupported value", key)
}

// SetRepoSettings writes kv into the repo's local settings as one recorded change (backed up, in the fixes table,
// reversible with `trove undo`) and returns its id. The caller has checked RepoUserChoice, LocalFileProblem and
// OtherSessionActive.
func SetRepoSettings(_ context.Context, e *Env, kind string, kv []RepoSetting, why string) (string, error) {
	if e.ProjectDir == "" {
		return "", errors.New("the session's folder is not known")
	}
	path := e.LocalPath()
	old, err := os.ReadFile(path) //nolint:gosec // the repo's local agent settings
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	upd := old
	for _, s := range kv {
		if upd, err = setJSONValue(upd, s.Key, s.Value); err != nil {
			return "", fmt.Errorf("%s cannot be edited safely: %v", displayName(e, path), err)
		}
	}
	var names []string
	for _, s := range kv {
		names = append(names, fmt.Sprintf("%s = %v", s.Key, s.Value))
	}
	f := &Fix{ID: repoFixID(kind, path, kv), Kind: kind, Agent: "claude_code", Path: path, Suggestion: true,
		Title: "Autopilot (repo settings): " + strings.Join(names, ", "), Why: why, old: old, updated: upd}
	if old == nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // the agent's own folder in the repo
			return "", err
		}
	}
	edit := setup.NewFixEdit(f.Kind, f.ID, f.Path, UnifiedDiff(displayName(e, path), old, upd), f.Title, old, upd)
	changes, err := setup.Apply(e.DataDir, []*setup.Edit{edit}, e.now())
	if err != nil {
		return "", err
	}
	if len(changes) == 1 {
		if err := register(e, f, changes[0]); err != nil {
			return f.ID, fmt.Errorf("the setting was written but not recorded for measurement: %v", err)
		}
	}
	return f.ID, nil
}

// RevertRepoSettings undoes Autopilot's own repo change. When the file was edited since, the byte-exact undo leaves
// it alone; then only the keys that still hold the values Autopilot wrote are deleted, as a new recorded change.
// A key that holds another value is the user's now and stays.
func RevertRepoSettings(_ context.Context, e *Env, fixID string, kv []RepoSetting) error {
	res, err := setup.UndoSelected(e.DataDir, []string{fixID})
	if err != nil {
		return err
	}
	for _, r := range res {
		if r.FixID == fixID && r.Action != "left_alone" {
			return MarkReverted(e.DataDir, res, e.now())
		}
	}
	if e.ProjectDir == "" {
		return errors.New("the change can only be taken back from a session in its repo")
	}
	path := e.LocalPath()
	old, err := os.ReadFile(path) //nolint:gosec // the repo's local agent settings
	if err != nil {
		if os.IsNotExist(err) {
			return MarkReverted(e.DataDir, []setup.UndoResult{{FixID: fixID, Action: "already_gone"}}, e.now())
		}
		return err
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(old, &doc) != nil {
		return fmt.Errorf("%s is not plain JSON. Remove Autopilot's keys there yourself", displayName(e, path))
	}
	upd := old
	for _, s := range kv {
		want, _ := json.Marshal(s.Value)
		if cur, ok := doc[s.Key]; !ok || strings.TrimSpace(string(cur)) != string(want) {
			continue // changed since: the user's now
		}
		if upd, err = DeleteJSONKey(upd, s.Key); err != nil {
			return fmt.Errorf("%s cannot be edited safely: %v. Remove %s there yourself", displayName(e, path), err, s.Key)
		}
	}
	if string(upd) != string(old) {
		edit := setup.NewFixEdit(SettingsCheck, fixID+"-revert", path, UnifiedDiff(displayName(e, path), old, upd), "Autopilot: remove its repo settings", old, upd)
		if _, err := setup.Apply(e.DataDir, []*setup.Edit{edit}, e.now()); err != nil {
			return err
		}
	}
	return MarkReverted(e.DataDir, []setup.UndoResult{{FixID: fixID, Action: "removed_our_lines"}}, e.now())
}

// RepoSessionKeys returns the hashed keys of the Claude Code sessions recorded for the project, from the names of
// the transcript files in its history folder. Names only: no file is opened, and nothing is stored.
func RepoSessionKeys(e *Env) map[string]bool {
	out := map[string]bool{}
	if e.ProjectDir == "" || e.ClaudeDir == "" {
		return out
	}
	matches, _ := filepath.Glob(filepath.Join(e.ClaudeDir, "projects", encodeProject(e.ProjectDir), "*.jsonl"))
	sort.Strings(matches)
	for _, m := range matches {
		out[session.ClaudeCodeKey(strings.TrimSuffix(filepath.Base(m), ".jsonl"))] = true
	}
	return out
}
