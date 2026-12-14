package hooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/tasks"
)

// subagentModelControl is the "off" arm of the model-per-subagent trial (plan item 7.3). A subagent whose file
// carries a model line Trove wrote (tasks.ModelMarker) would run on that model; in an off session the Agent call's
// per-invocation model is set to the main conversation's model instead, which is what the subagent ran on before
// the fix. The per-invocation model wins over the file and takes only an alias (checked live 2026-11-18 on Claude
// Code 2.1.327), so the main model is mapped to its family alias. Everything uncertain goes through untouched
// (rule 4): an unpinned or "on" session, a rolled-back feature, a call that names a model itself, a subagent the
// user configured, an unreadable transcript, a model with no alias. It returns the PreToolUse reply, or nil.
func (h *handler) subagentModelControl(in Input, key string) []byte {
	if loadSession(h.dir, key).Pins[tasks.FeatureSubagentModel] != stateOff {
		return nil
	}
	for _, n := range h.snap.RolledBack {
		if n == tasks.FeatureSubagentModel {
			return nil
		}
	}
	if in.ToolInput.SubagentType == "" || in.Cwd == "" || !troveSetModelFor(in.Cwd, in.ToolInput.SubagentType) {
		return nil
	}
	return restoreMainModel(in)
}

// troveExploreIn reports whether the project's Explore subagent is the one Trove wrote (task_explore).
func troveExploreIn(cwd string) bool {
	b, err := readCapped(filepath.Join(cwd, ".claude", "agents", tasks.ExploreFile+".md"), 64<<10)
	return err == nil && bytes.Contains(b, []byte(tasks.Managed)) && frontmatterName(b) == tasks.ExploreAgent
}

// restoreMainModel is the PreToolUse reply that sets the Agent call's per-invocation model to the main
// conversation's model alias, or nil when that is uncertain or the call names a model itself.
func restoreMainModel(in Input) []byte {
	alias, ok := tasks.ModelAlias(mainModel(in.TranscriptPath))
	if !ok {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(in.ToolInput.Raw, &fields) != nil || fields == nil {
		return nil
	}
	if _, set := fields["model"]; set {
		return nil // the agent chose a model for this call; that is not the fix's doing
	}
	fields["model"], _ = json.Marshal(alias)
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return updatedInputJSON(raw, "")
}

// troveSetModelFor reports whether the project subagent called name has a model line Trove wrote. Claude Code
// matches subagent_type against the frontmatter name, so every file in .claude/agents is checked by that field.
// Files are read in memory only; nothing about them is stored.
func troveSetModelFor(cwd, name string) bool {
	dir := filepath.Join(cwd, ".claude", "agents")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		b, err := readCapped(filepath.Join(dir, e.Name()), 64<<10)
		if err != nil || frontmatterName(b) != name {
			continue
		}
		return tasks.TroveSetModel(b)
	}
	return false
}

// frontmatterName returns the name: field of a --- frontmatter block, or "".
func frontmatterName(b []byte) string {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return ""
	}
	for _, line := range strings.Split(s[4:], "\n") {
		if line == "---" {
			break
		}
		if v, ok := strings.CutPrefix(line, "name:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// mainModel returns the model of the newest main-conversation (not subagent) assistant message in a Claude Code
// transcript, reading at most its last 1 MiB. "" when there is none.
func mainModel(path string) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	const tail = 1 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tail {
		if _, err := f.Seek(st.Size()-tail, io.SeekStart); err != nil {
			return ""
		}
	}
	model := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), tail)
	for sc.Scan() {
		ln := sc.Bytes()
		if !bytes.Contains(ln, []byte(`"assistant"`)) {
			continue
		}
		var l struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     *struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(ln, &l) == nil && l.Type == "assistant" && !l.IsSidechain && l.Message != nil && strings.HasPrefix(l.Message.Model, "claude-") {
			model = l.Message.Model
		}
	}
	return model
}

func readCapped(path string, n int64) ([]byte, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, n))
}

// perSpawnModel runs hook_subagent_model on an Agent call that no trial answered: the engine picks the model from the
// [[subagent_model]] rules and this renders the rewrite and counts it (held-out calls in the per-call holdout run in
// shadow and are recorded as held_out). It stays out of every spawn the existing trials still measure, so their
// session A/B keeps working until this has a verdict: a spawn of a type whose trial is pinned in this session, and a
// subagent whose model line Trove wrote while task_subagent_model's trial is pinned. It also leaves alone a subagent
// whose file sets a model the user wrote (the user's choice, PRINCIPLES.md rule 6), and every spawn under
// CLAUDE_CODE_SUBAGENT_MODEL_FORCE, which makes Claude Code ignore the per-invocation model
// (code.claude.com/docs/en/sub-agents#run-every-subagent-on-one-model, read 2026-12-13): a rewrite counted there would
// be a wrong number.
//
// It is T3 and acts on subscription and OAuth sessions too, under the tier's one exception (PRINCIPLES.md, technique
// tiers, amended 2026-12-13): it sets only a subagent's model, through the Agent call's documented per-call model, and
// only from a [[subagent_model]] rule the user wrote; there is no default rule. The login pinned at SessionStart
// (sessionLogin) is not a gate; it is kept so a report can judge a subscription on its share of the plan limit.
func (h *handler) perSpawnModel(in Input, key string) ([]byte, error) {
	name := config.OptimizerHookSubagentModel
	if len(h.snap.SubagentRules) == 0 || h.agent != AgentClaude {
		return nil, nil
	}
	st := h.session(key, in)
	if p := st.Pins[name]; p == "" || p == stateOff {
		return nil, nil
	}
	if v := h.getenv("CLAUDE_CODE_SUBAGENT_MODEL_FORCE"); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		return nil, nil
	}
	typ := in.ToolInput.SubagentType
	if feat, ok := trialFeatureOf(typ); ok && st.Pins[feat] != "" {
		return nil, nil // that feature's session trial owns this spawn
	}
	if in.Cwd != "" && typ != "" {
		trove, user := subagentFileModel(in.Cwd, typ)
		if user || (trove && st.Pins[tasks.FeatureSubagentModel] != "") {
			return nil, nil
		}
	}
	sess := h.sess(key, st, in.ToolName)
	all := sess.State
	sess.State = func(n string) string {
		if n != name {
			return stateOff // only this optimizer acts on an Agent call
		}
		return all(n)
	}
	sess.SubagentRules, sess.PromptLabel = h.snap.SubagentRules, h.label
	sess.MainModel = func() string {
		alias, _ := tasks.ModelAlias(mainModel(in.TranscriptPath))
		return alias
	}
	cur, reps := h.engine().TransformToolInput(context.Background(), toolCall(in), sess)
	return h.render(key, cur, reps)
}

// subagentFileModel reports, for the project subagent whose frontmatter name is name, whether its file has a model
// line Trove wrote (tasks.ModelMarker) and whether it has one the user wrote. A file Trove manages (tasks.Managed)
// counts as neither: its model is Trove's, and its own trial pins it. No file, or an unreadable one, is neither. Files
// are read in memory only; nothing about them is stored.
func subagentFileModel(cwd, name string) (trove, user bool) {
	dir := filepath.Join(cwd, ".claude", "agents")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false, false
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		b, err := readCapped(filepath.Join(dir, e.Name()), 64<<10)
		if err != nil || frontmatterName(b) != name {
			continue
		}
		switch {
		case bytes.Contains(b, []byte(tasks.Managed)):
			return false, false
		case tasks.TroveSetModel(b):
			return true, false
		}
		return false, frontmatterHasModel(b)
	}
	return false, false
}

// frontmatterHasModel reports whether a --- frontmatter block has a model: field (including "inherit").
func frontmatterHasModel(b []byte) bool {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return false
	}
	for _, line := range strings.Split(s[4:], "\n") {
		if line == "---" {
			return false
		}
		if strings.HasPrefix(line, "model:") || strings.HasPrefix(line, "model :") {
			return true
		}
	}
	return false
}
