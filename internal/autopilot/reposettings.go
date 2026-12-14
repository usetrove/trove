package autopilot

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/store"
)

// The repo settings policy (repo-settings-v1, plan Phase 6 group D): at a session end, Autopilot decides settings for
// the next session in the same repo and writes them to the repo's .claude/settings.local.json through the `trove fix`
// machinery: a diff, a backup, a record in the fixes table and `trove undo`. docs/autopilot.md, "Repo settings policy".
//
// Rules it keeps (PRINCIPLES.md): only the settings the policy names, only after the user agreed to it, and never over
// a key the user set anywhere Trove can see, or a variable that outranks it (rule 6); written and taken back only at
// a session end with no other agent session active, so no running session sees a change (rule 5); a failure changes
// nothing (rule 4); every figure labelled, and none without enough data (rules 6 and 9); numbers, names and a salted
// repo hash only in autopilot.json, never a path (rule 7). T3 items (effort, model) are judged in shadow only until a
// benchmark verdict, and never on a subscription (the technique tiers).

// Repo settings thresholds. Placeholders until a benchmark sets them.
const (
	repoEvalEvery     = 6 * time.Hour
	repoLookbackDays  = 30
	repoTripwireDays  = 14
	repoCooldownDays  = 30
	repoMaxAttempts   = 2
	repoLabelsMaxSeen = 400 // the label counts are halved past this total, so old sessions fade
)

// RepoDeps is what judging one repo reads. Paths and ids are held in memory only.
type RepoDeps struct {
	DB      *store.DB
	Fixer   *fixer.Env // ProjectDir is the ending session's folder; ClaudeDir, DataDir, Getenv, Now
	Pricing *pricing.Table
	// SessionID is the raw id of the ending session, so its own transcript is not taken for another running session.
	SessionID string
	// RepoKey is the salted hash of the folder (features.RepoKey): the only name the repo has in autopilot.json.
	RepoKey string
	// APIKey is true when the ending session's login is an API key by Trove's evidence (no subscription or OAuth).
	APIKey bool
	// Sessions are the hashed keys of the repo's Claude Code sessions (fixer.RepoSessionKeys).
	Sessions map[string]bool
	// Labels counts the ending session's prompt labels by kind.
	Labels map[string]int
}

// repoItem is one setting the policy names.
type repoItem struct {
	name string // the fix kind, and the item's name in autopilot.json
	// live items are written; the others are judged in shadow only.
	live bool
	// keys are the settings it writes; envs the variables that outrank them.
	keys, envs []string
	// judge says whether the repo's evidence supports the change: the settings to write and why, or why not.
	// refuse, when set, is a reason that does not depend on the evidence (a subscription login).
	judge func(ctx context.Context, d RepoDeps, r config.AutopilotRepo, now time.Time) (kv []fixer.RepoSetting, why, refuse string, est *config.AutopilotSettingEstimate)
	// keep, for an item that is on, says whether to take it back and why.
	keep func(ctx context.Context, d RepoDeps, st config.AutopilotSetting, now time.Time) (back bool, why string)
	// written is what a live item writes, for taking it back.
	written []fixer.RepoSetting
}

// repoItems are the settings the policy names, in the order they are judged.
var repoItems = []repoItem{repoCacheTTLItem, repoBackgroundItem, repoEffortItem, repoModelItem}

// RepoItemNames lists the items, for the registry cross-check and `trove status`.
func RepoItemNames() []string {
	out := make([]string, 0, len(repoItems))
	for _, it := range repoItems {
		out = append(out, it.name)
	}
	return out
}

// RepoSettingsDue reports whether the repo has anything to judge now: the policy is on and the repo's last judgement
// is old enough, or a change Autopilot made there must be taken back.
func RepoSettingsDue(f config.AutopilotFile, repoKey string, now time.Time) bool {
	r, ok := f.Repos[repoKey]
	if !f.RepoSettingsActive() {
		return ok && r.HasOn()
	}
	return !ok || r.EvalMS == 0 || now.Sub(time.UnixMilli(r.EvalMS)) >= repoEvalEvery
}

// AdvanceRepoSettings judges the ending session's repo. It returns whether autopilot.json changed.
func AdvanceRepoSettings(ctx context.Context, dir string, d RepoDeps, now time.Time) (bool, error) {
	if d.RepoKey == "" {
		return false, errors.New("no repo key")
	}
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return false, err
	}
	r := f.Repos[d.RepoKey]
	if r.Items == nil {
		r.Items = map[string]config.AutopilotSetting{}
	}
	active := f.RepoSettingsActive()
	if !RepoSettingsDue(f, d.RepoKey, now) {
		if !active || len(d.Labels) == 0 {
			return false, nil
		}
		addLabels(&r, d.Labels)
		return saveRepo(dir, f, d.RepoKey, r, nil)
	}
	if active {
		addLabels(&r, d.Labels)
	}
	var events []config.AutopilotEvent
	for _, it := range repoItems {
		st, ok := r.Items[it.name]
		if !ok {
			st = config.AutopilotSetting{AutopilotEntry: config.AutopilotEntry{State: config.AutopilotShadow, SinceMS: now.UnixMilli(), Reason: "collecting evidence"}}
		}
		var ev *config.AutopilotEvent
		if active {
			st, ev = judgeRepoItem(ctx, d, it, r, st, now)
		} else {
			st, ev = withdrawRepoItem(ctx, d, it, st, now)
		}
		r.Items[it.name] = st
		if ev != nil {
			events = append(events, *ev)
		}
	}
	if active {
		r.EvalMS = now.UnixMilli()
	}
	return saveRepo(dir, f, d.RepoKey, r, events)
}

func saveRepo(dir string, f config.AutopilotFile, key string, r config.AutopilotRepo, events []config.AutopilotEvent) (bool, error) {
	if f.Repos == nil {
		f.Repos = map[string]config.AutopilotRepo{}
	}
	f.Repos[key] = r
	for _, e := range events {
		f.Record(e)
	}
	return true, config.SaveAutopilot(dir, f)
}

// addLabels adds the ending session's label counts to the repo's, halving them past repoLabelsMaxSeen.
func addLabels(r *config.AutopilotRepo, add map[string]int) {
	if len(add) == 0 {
		return
	}
	if r.Labels == nil {
		r.Labels = map[string]int{}
	}
	total := 0
	for k, n := range add {
		r.Labels[k] += n
	}
	for _, n := range r.Labels {
		total += n
	}
	if total > repoLabelsMaxSeen {
		for k := range r.Labels {
			r.Labels[k] /= 2
		}
	}
}

func repoEvent(it repoItem, now time.Time, from, to, why string) *config.AutopilotEvent {
	return &config.AutopilotEvent{AtMS: now.UnixMilli(), Optimizer: it.name, From: from, To: to, Reason: why}
}

func describe(kv []fixer.RepoSetting) string {
	var parts []string
	for _, s := range kv {
		parts = append(parts, fmt.Sprintf("%s=%v", s.Key, s.Value))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

func keysOf(kv []fixer.RepoSetting) []string {
	out := make([]string, 0, len(kv))
	for _, s := range kv {
		out = append(out, s.Key)
	}
	return out
}

// judgeRepoItem moves one item of an active policy.
func judgeRepoItem(ctx context.Context, d RepoDeps, it repoItem, r config.AutopilotRepo, st config.AutopilotSetting, now time.Time) (config.AutopilotSetting, *config.AutopilotEvent) {
	st.EvalMS = now.UnixMilli()
	if st.State == config.AutopilotOn {
		own, err := fixer.FixInPlace(ctx, d.Fixer, st.FixID)
		if err != nil {
			st.Reason = "on; cannot read Trove's record of the change, so nothing was judged"
			return st, nil
		}
		if !own {
			st.State, st.FixID, st.Keys, st.Attempts, st.SinceMS = config.AutopilotOff, "", nil, repoMaxAttempts, now.UnixMilli()
			st.Reason = "you undid Autopilot's change, so it will not set this again in this repo"
			return st, repoEvent(it, now, config.AutopilotOn, config.AutopilotOff, st.Reason)
		}
		back, why := it.keep(ctx, d, st, now)
		if !back {
			st.Reason = why
			return st, nil
		}
		return takeBack(ctx, d, it, st, now, why)
	}
	st.Would = ""
	if st.State == config.AutopilotOff && st.Attempts >= repoMaxAttempts {
		if !strings.HasPrefix(st.Reason, "you undid") {
			st.Reason = fmt.Sprintf("left alone: it was taken back %d time(s); set it yourself if you want it", st.Attempts)
		}
		return st, nil
	}
	if st.Attempts > 0 {
		if until := time.UnixMilli(st.SinceMS).AddDate(0, 0, repoCooldownDays); now.Before(until) {
			st.Reason = fmt.Sprintf("waiting %d more day(s) after it was taken back", int(until.Sub(now).Hours()/24)+1)
			return st, nil
		}
	}
	if why := fixer.RepoUserChoice(ctx, d.Fixer, it.keys, it.envs, ""); why != "" {
		st.Reason = "left alone: " + why
		return st, nil
	}
	kv, why, refuse, est := it.judge(ctx, d, r, now)
	if est != nil {
		st.Estimate = est
	}
	switch {
	case refuse != "":
		st.Reason = refuse
		return st, nil
	case kv == nil:
		st.Reason = why
		return st, nil
	case !it.live:
		st.Would = describe(kv)
		st.Reason = "shadow: would set " + st.Would + " (" + why + "); it is not written until a benchmark verdict"
		return st, nil
	}
	if p := fixer.LocalFileProblem(d.Fixer); p != "" {
		st.Reason = "would set " + describe(kv) + ", but " + p
		return st, nil
	}
	if busy, wait := fixer.OtherSessionActive(ctx, d.Fixer, d.SessionID); busy {
		st.EvalMS = 0 // try again at the next session end
		st.Reason = "would set " + describe(kv) + " (" + why + "), waiting because " + wait
		return st, nil
	}
	id, err := fixer.SetRepoSettings(ctx, d.Fixer, it.name, kv, "Autopilot (repo-settings-v1): "+why)
	if err != nil {
		st.Reason = "would set " + describe(kv) + ", but could not edit this repo's local Claude Code settings safely (for example, they are not plain JSON)"
		return st, nil
	}
	from := st.State
	st.State, st.FixID, st.Keys, st.SinceMS = config.AutopilotOn, id, keysOf(kv), now.UnixMilli()
	st.Attempts++
	st.Reason = "set " + describe(kv) + " in this repo for new sessions: " + why
	return st, repoEvent(it, now, from, config.AutopilotOn, st.Reason)
}

// takeBack removes Autopilot's own change, at a quiet session end.
func takeBack(ctx context.Context, d RepoDeps, it repoItem, st config.AutopilotSetting, now time.Time, why string) (config.AutopilotSetting, *config.AutopilotEvent) {
	if busy, wait := fixer.OtherSessionActive(ctx, d.Fixer, d.SessionID); busy {
		st.EvalMS = 0
		st.Reason = "would take it back (" + why + "), waiting because " + wait
		return st, nil
	}
	if err := fixer.RevertRepoSettings(ctx, d.Fixer, st.FixID, it.written); err != nil {
		st.Reason = "would take it back, but could not edit this repo's local Claude Code settings. Run `trove undo " + st.FixID + "` to remove it yourself"
		return st, nil
	}
	st.State, st.FixID, st.Keys, st.SinceMS = config.AutopilotShadow, "", nil, now.UnixMilli()
	st.Reason = "taken back: " + why
	return st, repoEvent(it, now, config.AutopilotOn, config.AutopilotShadow, st.Reason)
}

// withdrawRepoItem takes Autopilot's own change back once the user withdrew the policy or turned Autopilot off or
// paused it.
func withdrawRepoItem(ctx context.Context, d RepoDeps, it repoItem, st config.AutopilotSetting, now time.Time) (config.AutopilotSetting, *config.AutopilotEvent) {
	st.Would = ""
	if st.State != config.AutopilotOn {
		return st, nil
	}
	own, err := fixer.FixInPlace(ctx, d.Fixer, st.FixID)
	if err != nil {
		return st, nil // cannot tell: try again at the next session end
	}
	if own {
		if busy, _ := fixer.OtherSessionActive(ctx, d.Fixer, d.SessionID); busy {
			return st, nil
		}
		if err := fixer.RevertRepoSettings(ctx, d.Fixer, st.FixID, it.written); err != nil {
			return st, nil
		}
	}
	st.State, st.FixID, st.Keys, st.SinceMS, st.EvalMS = config.AutopilotOff, "", nil, now.UnixMilli(), now.UnixMilli()
	st.Reason = "taken back because the repo settings policy is no longer agreed to or Autopilot is not running"
	return st, repoEvent(it, now, config.AutopilotOn, config.AutopilotOff, st.Reason)
}

// EnableRepoSettings records the user's agreement to the repo settings policy. It needs Autopilot on and writes
// nothing outside ~/.trove: settings are judged, and perhaps written, only at later session ends.
func EnableRepoSettings(dir string, now time.Time) (config.AutopilotFile, error) {
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return f, err
	}
	if !f.Enabled {
		return f, fmt.Errorf("Autopilot is not on. Run `trove autopilot on` first")
	}
	f.RepoSettingsPolicy, f.RepoSettingsConsentedAt = config.AutopilotRepoSettingsPolicy, now.UnixMilli()
	return f, config.SaveAutopilot(dir, f)
}

// DisableRepoSettings withdraws the agreement and returns the ids of the changes Autopilot still has in place, so the
// user can undo them now with `trove undo <id>`; otherwise each is taken back at the next quiet session end in its
// repo.
func DisableRepoSettings(dir string) ([]string, error) {
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return nil, err
	}
	f.RepoSettingsPolicy, f.RepoSettingsConsentedAt = "", 0
	return RepoFixIDs(f), config.SaveAutopilot(dir, f)
}

// RepoFixIDs lists the changes the repo settings policy has in place, in any repo.
func RepoFixIDs(f config.AutopilotFile) []string {
	var ids []string
	for _, r := range f.Repos {
		for _, st := range r.Items {
			if st.State == config.AutopilotOn && st.FixID != "" {
				ids = append(ids, st.FixID)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

// RepoItemStatus is one item of the repo settings policy in one repo, for `trove status`.
type RepoItemStatus struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	FixID  string `json:"fix_id,omitempty"`
	// Keys are the settings it wrote (State on); Would what it would write in shadow.
	Keys     []string                         `json:"keys,omitempty"`
	Would    string                           `json:"would,omitempty"`
	Estimate *config.AutopilotSettingEstimate `json:"estimate,omitempty"`
}

// RepoStatus is the repo settings policy as `trove status` shows it: the current folder's repo in full, other repos
// only as a count and the ids of their changes (a repo is known only by its hash).
type RepoStatus struct {
	Policy     string           `json:"policy,omitempty"`
	ThisRepo   []RepoItemStatus `json:"this_repo,omitempty"`
	OtherRepos int              `json:"other_repos_with_changes,omitempty"`
	FixIDs     []string         `json:"fix_ids,omitempty"`
}

// RepoStatusOf builds the status for the repo with key here ("" when the current folder is not known). Nil when the
// policy is off and nothing it set is left.
func RepoStatusOf(f config.AutopilotFile, here string) *RepoStatus {
	ids := RepoFixIDs(f)
	if f.RepoSettingsPolicy == "" && len(ids) == 0 {
		return nil
	}
	s := &RepoStatus{Policy: f.RepoSettingsPolicy, FixIDs: ids}
	for key, r := range f.Repos {
		if key != here {
			if r.HasOn() {
				s.OtherRepos++
			}
			continue
		}
		for _, name := range RepoItemNames() {
			st, ok := r.Items[name]
			if !ok {
				continue
			}
			s.ThisRepo = append(s.ThisRepo, RepoItemStatus{Name: name, State: st.State, Reason: st.Reason, FixID: st.FixID,
				Keys: st.Keys, Would: st.Would, Estimate: st.Estimate})
		}
	}
	return s
}

// Text renders the status.
func (s *RepoStatus) Text() string {
	var b strings.Builder
	b.WriteString("Repo settings policy: ")
	if s.Policy != "" {
		b.WriteString("on (" + s.Policy + ")\n")
	} else {
		b.WriteString("off; what it set is removed at the next quiet session end in each repo\n")
	}
	if len(s.ThisRepo) == 0 {
		b.WriteString("  This repo: nothing judged yet (it is judged when a session here ends).\n")
	} else {
		b.WriteString("  This repo:\n")
	}
	for _, it := range s.ThisRepo {
		line := fmt.Sprintf("    %-22s %s", it.Name, it.State)
		if it.FixID != "" {
			line += " [" + it.FixID + "]"
		}
		if it.Reason != "" {
			line += "  (" + it.Reason + ")"
		}
		b.WriteString(line + "\n")
	}
	if s.OtherRepos > 0 {
		fmt.Fprintf(&b, "  %d other repo(s) have settings Autopilot wrote; run `trove status` in a repo to see them.\n", s.OtherRepos)
	}
	if len(s.FixIDs) > 0 {
		b.WriteString("  Undo all of them now with `trove undo " + strings.Join(s.FixIDs, " ") + "`.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
