package cli

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/config"
)

// optimizeItems says, in plain English, what each item of the optimize policy does. It is the text the user agrees
// to, so every name the policy names must have a line here (TestOptimizeConsentNamesEveryItem).
var optimizeItems = map[string]string{
	config.OptimizerHookColdResume:    "Cold-resume guard (ask mode): when you resume a large session whose cache has expired, it stops the first prompt once and says what continuing will cost; send it again to go ahead. It only warns until Trove has checked that a stop reaches you",
	config.OptimizerHookModelSwitch:   "Model-switch guard: adds what a switch will cost on a large, warm context to Claude Code's own confirmation",
	config.OptimizerHookColdCompact:   "Cold-compact guard: stops a manual /compact once when the cache has expired and the history is large; run it again to go ahead",
	"noise_normalizer":                "Remove colour codes, progress frames and repeated blank lines from tool output (lossless)",
	"duplicate_result_collapser":      "Replace a repeated identical tool result with a pointer (lossless, gateway only)",
	"effort_routine_prompts":          "Low effort for the turn after a routine prompt (API key through the gateway only)",
	"thinking_clear":                  "Clear old thinking in very long sessions (API key through the gateway only)",
	config.OptimizerHookRoutineSteer:  "Ask for a direct answer on routine prompts",
	"task_routine_agents":             "Routine subagents for tests and lint on a cheaper model",
	"task_explore":                    "The Explore subagent on a cheaper model",
	"ext_ponytail":                    "Ponytail rules, which ask the agent to write less code (needs `trove external install ponytail`)",
	config.OptimizerHookWriteToEdit:   "Write-to-Edit nudge",
	config.OptimizerHookEditBatch:     "Edit-batch nudge",
	config.OptimizerHookOutputPreview: "Output preview: a successful command, search or MCP output of 6 KB or more is replaced by its first and last lines and every error, warning and summary line; the agent can fetch the whole output back",
	config.OptimizerHookCommandFilter: "Command output filters: a successful test run, git log, search or install output would lose its passing tests, commit details, extra hits or progress lines, always keeping the first failure and the last 20 lines; estimated only",
	config.OptimizerHookDeltaReread:   "Delta re-read: a whole-file re-read of a changed file would get a diff from the version the agent saw instead of the file; estimated only (each version read is kept in the recovery store)",
	config.OptimizerHookTerseReply:    "Terse-reply nudge: a prompt that asks a question would get two sentences asking for a short, direct reply; never a request to change code; estimated only",
	config.OptimizerHookRepeatFailure: "Repeated-failure note: a Bash command failing the same way a third time in a row would get a one-line note suggesting a different approach; estimated only",
	config.OptimizerHookMCPTrim:       "MCP trim: a large page snapshot or JSON document from a browser MCP tool would lose hidden nodes, most of each run of similar items and what lies below depth 12, with counts of the rest; estimated only",
	config.OptimizerHookSubagentModel: "Subagent model per spawn: a subagent started under one of your [[subagent_model]] rules would run on the model that rule names; estimated only (no rule is set by default)",
	config.OptimizerHookSearchGroup:   "Search grouping: a long Grep or Glob result would be grouped by file or directory, at most 5 hits per file and 50 in all, with counts of the rest; estimated only",
	config.OptimizerHookOutputDedup:   "Repeat-output collapse: an output identical to an earlier one in the session becomes a one-line pointer; the agent can fetch it back",
	config.OptimizerOutputTrimmer:     "Test and build trimmer: long test and build output keeps its failures and the first and last lines; the agent can fetch the whole output back",
	config.OptimizerHookReadLimit:     "Read limit: the first full read of a file of 40 KB or more gets its first 400 lines and a note saying how to read the rest; the agent can read more with offset and limit",
	config.OptimizerHookReadOutline:   "Read outline: the first full read of a source file of 40 KB or more gets an outline of its functions and types with line ranges; reading it whole again goes through, or the agent can fetch it",
	config.OptimizerHookRepeatRead:    "Repeat-read block: a second full read of a file that has not changed since is refused with a note; the agent can read it again",
}

// optimizeConsent is what `trove setup` and `trove autopilot on` ask, in plain words. The lists come from the policy,
// so the words cannot drift from what the code does.
func optimizeConsent(p autopilot.Policy) string {
	line := func(n string) string { return "    - " + optimizeItems[n] + "\n" }
	var direct, armed, first, gated, shadow strings.Builder
	for _, n := range p.Direct {
		direct.WriteString(line(n))
	}
	for _, n := range p.Armed {
		armed.WriteString(line(n))
	}
	for _, n := range append(append([]string{}, p.Eligible...), p.Probation...) {
		if autopilot.VerdictBlocker(n) != "" {
			gated.WriteString(line(n))
		} else {
			first.WriteString(line(n))
		}
	}
	first.WriteString("    - The subagent cache lifetime: one Claude Code setting (subagentPromptCacheTtl in ~/.claude/settings.json),\n" +
		"      set to one hour only when your history shows it pays. It is backed up and `trove undo` reverses it\n")
	for _, n := range p.Held {
		gated.WriteString(line(n))
	}
	for _, n := range p.ShadowOnly {
		shadow.WriteString(line(n))
	}
	armedText := ""
	if armed.Len() > 0 {
		armedText = fmt.Sprintf(optimizeArmedFmt, armed.String())
	}
	return fmt.Sprintf(optimizeConsentFmt, direct.String(), armedText, first.String(), gated.String(), strings.TrimSuffix(shadow.String(), "\n"))
}

const optimizeConsentFmt = `Turn on the optimize policy? Your one yes covers the list below and nothing else.
Every item is measured, and is rolled back on its own if it hurts.

On from your next session. These are guards: they never change what is sent to the model.
%s%s
Watched in shadow first (estimates only, nothing changed), and turned on only when your own sessions
show it pays:
%s
Also watched in shadow, but each changes what the agent is told or which model runs, so it also needs
a benchmark verdict before it is tried on half of your sessions. None has a verdict yet:
%s
Shadow only. Trove estimates these and never turns them on:
%s

  - How it is judged: the share of your plan limit each session uses (subscription; tokens per session
    until Trove has fitted your plan-limit meter), or its cost at API prices (API key), plus guardrails
    for failing tests, extra turns and tool errors.
  - Changes reach only sessions that start afterwards, never one in progress.
  - Anything you set yourself in config.toml is left exactly as you set it.
  - It never touches your login, and nothing leaves your machine.
  - The thresholds are placeholders, not yet validated by a benchmark.

Undo it any time with ` + "`trove autopilot off`" + ` (or ` + "`trove undo`" + ` for everything).`

// optimizeArmedFmt is the consent's section for the hooks optimize-v2 arms. They change what the model sees, so the
// text says so, says how the full text comes back, and how each one is judged and switched off.
const optimizeArmedFmt = `
Also on from your next session, and each one acts only when its trigger appears. These change what the model
sees, but never lose anything: the full text stays on your machine and the agent can get it back. Every use is
valued on your own sessions, and each one goes back to shadow by itself if the agent keeps getting the text back
or it costs more than it saves:
%s  - The preview, the collapse, the trimmer and the outline need the Trove MCP server (about 350 tokens of tool definitions on
    every request, counted against what they save) and a one-time hook test (` + "`trove hooks verify`" + `); until
    then they only estimate, and ` + "`trove status`" + ` says why.
`

// trialCandidates says, in plain English, what each trial candidate changes. It is the text the user agrees to,
// so every name in a policy's Probation list must have a line here (TestTrialsConsentNamesEveryCandidate).
var trialCandidates = map[string]string{
	"hook_repeat_read":    "refusing a repeat read of a file that has not changed (the agent can read it again)",
	"hook_quiet_commands": "adding a quiet flag to a few noisy commands such as `npm install` (the agent can run it again without the flag)",
	"output_trimmer":      "shortening very long test and build output to its failures and the first and last lines, with the full text kept on your machine for the agent to fetch back (needs the Trove MCP server, which adds about 350 tokens of tool definitions to every session)",
	"hook_large_output":   "suggesting the Trove MCP tool trove_run for known-noisy commands (a hint of about 55 tokens each time; needs the Trove MCP server)",
	"hook_read_limit":     "limiting the first read of a very large file to its first 400 lines, with a note telling the agent how to read the rest",
}

// trialsConsent is what the user agrees to for trials under the given policy. It is a second, separate yes: the
// first agreement covers only lossless changes, and a trial changes what the model sees for half of the sessions.
// The numbers and the list come from the policy, so the words cannot drift from what the code does.
func trialsConsent(p autopilot.Policy) string {
	var list strings.Builder
	for _, n := range p.Probation {
		list.WriteString("    - " + trialCandidates[n] + "\n")
	}
	return fmt.Sprintf(trialsConsentFmt, len(p.Probation), list.String(), p.ProbationMinSessionsPerArm, p.ProbationMaxDays)
}

const trialsConsentFmt = `Trials let Autopilot try a few changes that are not lossless: they hide or shorten
something the model could otherwise see, which the agent can get back, at a cost, if it needs it.
Today that is %d:
%s

  - Nothing starts on a hunch. Each is first watched in shadow mode, as everything else is.
  - Then one at a time it runs for about half of your new sessions, chosen at random, and is off for the
    rest, so Trove can compare real sessions with and without it.
  - It is kept only if the comparison is clean: fewer tokens, and no more turns or tool errors.
    Otherwise it goes back to shadow and Trove tells you why.
  - It needs at least %d sessions on each side, so a trial takes weeks, not days. If there is no clear
    difference after %d days it is dropped. These numbers are placeholders, not yet validated.
  - Each also has its own guardrail that puts it back to shadow by itself if the agent keeps undoing it.
  - Sessions already running are never changed, and a session never switches sides.
  - For this Trove reads your local Claude Code history (counts only, never text) when a session ends.
  - It does not run if you have turned off A/B comparison ([experiment] enabled = false).
  - Anything you set yourself in config.toml is left exactly as you set it.

Withdraw it any time with ` + "`trove autopilot trials off`" + `. That also removes anything a trial kept.`

// settingsConsent is what the user agrees to for the settings policy (settings-v1). It is a separate yes because
// it edits a file outside ~/.trove: the agent's own settings.
const settingsConsent = `The settings policy lets Autopilot change one setting in your Claude Code user settings
(~/.claude/settings.json): subagentPromptCacheTtl, the prompt cache lifetime of subagents, compaction and
other requests outside your main conversation (Claude Code 2.1.242 or later).

  - It sets it to "1h" only when your own history shows the one-hour lifetime pays: enough subagent
    rebuilds after pauses of 5 to 60 minutes to outweigh the higher one-hour write price (2x the input
    price, against 1.25x for five minutes). The figure is estimated from your plan-limit meter when Trove
    has fitted it, otherwise from API list prices, and says which.
  - It never changes a value you set: not the setting in any settings file, not the
    CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL, FORCE_PROMPT_CACHING_5M or ENABLE_PROMPT_CACHING_1H variables,
    and not a cacheTtl in one of your subagents.
  - It writes only when a session ends and no other agent session is open, so no running session changes.
  - After 14 days it checks the last 14 days of history again, and keeps checking. If the one-hour
    lifetime no longer pays, it removes what it set. If you undo it yourself, it never sets it again.
  - Every change is backed up; ` + "`trove undo <id>`" + ` reverses it.
  - For this Trove reads your local Claude Code history (counts only, never text) when a session ends.
    The thresholds are placeholders, not yet validated by a benchmark.

Withdraw it any time with ` + "`trove autopilot settings off`" + `.`

// repoSettingsConsent is what the user agrees to for the repo settings policy (repo-settings-v1). A separate yes:
// it edits a file in each repo where you use Claude Code.
const repoSettingsConsent = `The repo settings policy lets Autopilot choose settings for the next Claude Code session
in a repo, and write them in that repo's local settings (.claude/settings.local.json, at the repo's
root, the file Claude Code keeps for one person's settings in one repo). It names these settings:

  - promptCacheTtl = "1h" (API key only): the main conversation keeps its cache for an hour, when this
    repo's own sessions show the one-hour lifetime clearly pays at API list prices (estimated).
  - promptSuggestionEnabled = false and awaySummaryEnabled = false: no prompt suggestions and no
    session recap, which Claude Code makes with requests in the background, when 2 of this repo's last
    3 sessions ended near a usage limit (measured, from the status line). No saving is estimated.
  - effortLevel (API key only), in shadow: from the share of this repo's prompts that were short
    follow-ups, it records the effort it would set and writes nothing until a benchmark verdict.
    For this it keeps counts of your prompts' labels per repo (counts only).
  - model (API key only), in shadow: for a repo that runs mostly on Opus with mostly short
    follow-ups, it records that it would set Sonnet, and writes nothing until a benchmark verdict.

  - It never changes a value you or your organization set: not in any settings file Claude Code reads
    (managed, the repo's local and shared files, your user settings), and not a variable that
    outranks the setting.
  - It creates the local file only where git already ignores it, so it is never committed by mistake.
  - It writes only when a session ends and no other agent session is open, so no running session changes.
  - It removes what it set when it no longer pays: for the cache, checked from 14 days after the
    change; for background requests, once none of the last 3 sessions ended near a limit. If you
    undo a change yourself, it never sets it again in that repo.
  - Every change is backed up and recorded; ` + "`trove undo <id>`" + ` reverses it and ` + "`trove status`" + `
    shows what was set and why. For this Trove reads your local Claude Code history (counts only,
    never text) when a session ends. The thresholds are placeholders, not yet validated by a benchmark.

Withdraw it any time with ` + "`trove autopilot repo-settings off`" + `.`

type autopilotSettingJSON struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	FixID  string `json:"fix_id,omitempty"`

	Estimate *config.AutopilotSettingEstimate `json:"estimate,omitempty"`
}

type autopilotOptimizerJSON struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

type autopilotStatusJSON struct {
	Enabled bool   `json:"enabled"`
	Paused  bool   `json:"paused"`
	Policy  string `json:"policy,omitempty"`
	// Trials is true when the user has agreed to trials (policy lossless-v2 or lossless-v3).
	Trials     bool                     `json:"trials"`
	Optimizers []autopilotOptimizerJSON `json:"optimizers,omitempty"`
	// SettingsPolicy is "settings-v1" when the user agreed to it; Settings are the settings it judges.
	SettingsPolicy string                 `json:"settings_policy,omitempty"`
	Settings       []autopilotSettingJSON `json:"settings,omitempty"`
	// Thresholds are placeholders until a benchmark sets them.
	Thresholds string `json:"thresholds,omitempty"`
	// TrialRule says what a trial needs, when trials are on.
	TrialRule string `json:"trial_rule,omitempty"`
	Changed   string `json:"changed,omitempty"`
	// Summary is the last week: changes, rollbacks and the shadow planner's advice.
	Summary *autopilot.Summary `json:"summary,omitempty"`
}

func newAutopilot(a *App) *cobra.Command {
	var yes, stop bool
	c := &cobra.Command{
		Use:       "autopilot [on|off|pause|resume|trials [on|off]|settings [on|off]|repo-settings [on|off]|trial <rule set>]",
		Short:     "Let Trove turn on proven savings by itself (with no argument: show what it is doing)",
		Args:      cobra.MaximumNArgs(2),
		ValidArgs: []string{"on", "off", "pause", "resume", "trials", "settings", "repo-settings", "trial"},
		RunE: func(_ *cobra.Command, args []string) error {
			verb := ""
			if len(args) >= 1 {
				verb = args[0]
			}
			if verb == "trial" {
				if len(args) != 2 {
					return fmt.Errorf("name the rule set to trial: `trove autopilot trial <%s>`", strings.Join(autopilot.RuleSets(), "|"))
				}
				return runRuleTrial(a, args[1], stop, yes)
			}
			if stop {
				return fmt.Errorf("--stop only goes with `trove autopilot trial <rule set>`")
			}
			if verb == "trials" || verb == "settings" || verb == "repo-settings" {
				sub := "on"
				if len(args) == 2 {
					sub = args[1]
				}
				if sub != "on" && sub != "off" {
					return fmt.Errorf("unknown action %q. Use `trove autopilot %s on` or `trove autopilot %s off`.", sub, verb, verb)
				}
				verb = verb + " " + sub
			} else if len(args) == 2 {
				return fmt.Errorf("unknown action %q. Use on, off, pause, resume or trials, or no argument to see the status.", strings.Join(args, " "))
			}
			return runAutopilot(a, verb, yes)
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "agree without asking (for `on`, `trials on`, `settings on`, `repo-settings on` and `trial`)")
	c.Flags().BoolVar(&stop, "stop", false, "stop a rule-set trial (with `trial <rule set>`)")
	return c
}

func runAutopilot(a *App, verb string, yes bool) error {
	dir, err := a.ResolveDataDir()
	if err != nil {
		return err
	}
	changed := ""
	switch verb {
	case "":
	case "on":
		cur, _ := config.LoadAutopilot(dir)
		if cur.Active() && cur.Policy == autopilot.OfferedOptimize().Name {
			changed = "Autopilot is already on, with the optimize policy."
			break
		}
		// A user on a lossless policy agreed to less. The optimize policy is a new yes, never a quiet upgrade.
		if !yes {
			if a.JSON {
				return fmt.Errorf("The optimize policy needs your agreement. Run `trove autopilot on --yes` to agree without a prompt.")
			}
			if cur.Active() {
				_, _ = fmt.Fprintf(a.Out, "Autopilot is on with the %s policy. The optimize policy covers more, listed below, and needs a new yes.\n\n", cur.Policy)
			}
			_, _ = fmt.Fprint(a.Out, optimizeConsent(autopilot.OfferedOptimize())+"\n\n")
			if !a.confirm("Turn on the optimize policy?") {
				return a.emit(autopilotStatusJSON{Changed: "Optimize policy not turned on."}, "Optimize policy not turned on. Nothing was changed.")
			}
		}
		if err := enableOptimize(a, dir); err != nil {
			return err
		}
		changed = optimizeOnText
	case "trials on":
		cur, _ := config.LoadAutopilot(dir)
		if !cur.Enabled {
			return fmt.Errorf("Autopilot is not on. Run `trove autopilot on` first, then `trove autopilot trials on`.")
		}
		tp := autopilot.TrialPolicy()
		if cur.Policy == tp.Name || (cur.IsOptimize() && cur.HasTrials()) {
			changed = "Trials are already on."
			break
		}
		// A user on an older trial policy agreed to fewer changes. Widening it is a new yes, never a quiet upgrade.
		upgrade := cur.HasTrials()
		if !yes {
			if a.JSON {
				return fmt.Errorf("Trials need your agreement. Run `trove autopilot trials on --yes` to agree without a prompt.")
			}
			if upgrade {
				had := len(autopilot.PolicyFor(cur.Policy).Probation)
				_, _ = fmt.Fprintf(a.Out, "You agreed to trials of %d changes before. This adds %d more, listed below, and needs a new yes.\n\n", had, len(tp.Probation)-had)
			}
			_, _ = fmt.Fprint(a.Out, trialsConsent(tp)+"\n\n")
			if !a.confirm("Turn on trials?") {
				return a.emit(autopilotStatusJSON{Changed: "Trials not turned on."}, "Trials not turned on. Nothing was changed.")
			}
		}
		if _, err := autopilot.EnableTrials(dir, tp, time.Now()); err != nil {
			return fmt.Errorf("cannot turn on trials: %v. Check that %s is writable.", err, dir)
		}
		changed = "Trials are on. The candidates start in shadow mode and change nothing yet."
		if upgrade {
			changed = "Trials now include the new candidates. They start in shadow mode and change nothing yet; the ones you already had keep their state."
		}
	case "trials off":
		cur, err := config.LoadAutopilot(dir)
		if err != nil {
			return err
		}
		if !cur.HasTrials() {
			changed = "Trials are already off."
			break
		}
		if _, err := autopilot.DisableTrials(dir, time.Now()); err != nil {
			return fmt.Errorf("cannot turn off trials: %v. Check that %s is writable.", err, dir)
		}
		changed = "Trials are off. New sessions are no longer split; sessions already running keep their settings. Anything a trial had kept is off again."
	case "settings on":
		cur, _ := config.LoadAutopilot(dir)
		if !cur.Enabled {
			return fmt.Errorf("Autopilot is not on. Run `trove autopilot on` first, then `trove autopilot settings on`.")
		}
		if cur.SettingsPolicy == config.AutopilotSettingsPolicy {
			changed = "The settings policy is already on."
			break
		}
		if !yes {
			if a.JSON {
				return fmt.Errorf("The settings policy needs your agreement. Run `trove autopilot settings on --yes` to agree without a prompt.")
			}
			_, _ = fmt.Fprint(a.Out, settingsConsent+"\n\n")
			if !a.confirm("Let Autopilot change this setting?") {
				return a.emit(autopilotStatusJSON{Changed: "Settings policy not turned on."}, "Settings policy not turned on. Nothing was changed.")
			}
		}
		if _, err := autopilot.EnableSettings(dir, time.Now()); err != nil {
			return fmt.Errorf("cannot turn on the settings policy: %v. Check that %s is writable.", err, dir)
		}
		changed = "The settings policy is on. Nothing is changed yet: the setting is judged when a session ends."
	case "settings off":
		id, err := autopilot.DisableSettings(dir)
		if err != nil {
			return fmt.Errorf("cannot turn off the settings policy: %v. Check that %s is writable.", err, dir)
		}
		changed = "The settings policy is off. Autopilot will not change your Claude Code settings."
		if id != "" {
			changed += " What it set is removed when a session ends with no other session open, or now with `trove undo " + id + "`."
		}
	case "repo-settings on":
		cur, _ := config.LoadAutopilot(dir)
		if !cur.Enabled {
			return fmt.Errorf("Autopilot is not on. Run `trove autopilot on` first, then `trove autopilot repo-settings on`.")
		}
		if cur.RepoSettingsPolicy == config.AutopilotRepoSettingsPolicy {
			changed = "The repo settings policy is already on."
			break
		}
		if !yes {
			if a.JSON {
				return fmt.Errorf("The repo settings policy needs your agreement. Run `trove autopilot repo-settings on --yes` to agree without a prompt.")
			}
			_, _ = fmt.Fprint(a.Out, repoSettingsConsent+"\n\n")
			if !a.confirm("Let Autopilot write these settings in your repos?") {
				return a.emit(autopilotStatusJSON{Changed: "Repo settings policy not turned on."}, "Repo settings policy not turned on. Nothing was changed.")
			}
		}
		if _, err := autopilot.EnableRepoSettings(dir, time.Now()); err != nil {
			return fmt.Errorf("cannot turn on the repo settings policy: %v. Check that %s is writable.", err, dir)
		}
		changed = "The repo settings policy is on. Nothing is changed yet: each repo is judged when a session there ends."
	case "repo-settings off":
		ids, err := autopilot.DisableRepoSettings(dir)
		if err != nil {
			return fmt.Errorf("cannot turn off the repo settings policy: %v. Check that %s is writable.", err, dir)
		}
		changed = "The repo settings policy is off. Autopilot will not write settings in your repos."
		if len(ids) > 0 {
			changed += " What it set is removed when a session in that repo ends with no other session open, or now with `trove undo " + strings.Join(ids, " ") + "`."
		}
	case "off":
		if err := autopilot.Disable(dir); err != nil {
			return fmt.Errorf("cannot turn off Autopilot: %v. Check that %s is writable.", err, dir)
		}
		changed = "Autopilot is off. New sessions use only what config.toml says; sessions already running keep their settings."
		if id := autopilot.SettingChangeLeft(dir); id != "" {
			changed += " The Claude Code setting it changed is set back when a session ends with no other session open, or now with `trove undo " + id + "`."
		}
		if cur, err := config.LoadAutopilot(dir); err == nil {
			if ids := autopilot.RepoFixIDs(cur); len(ids) > 0 {
				changed += " The repo settings it wrote are removed when a session in each repo ends with no other session open, or now with `trove undo " + strings.Join(ids, " ") + "`."
			}
		}
	case "pause", "resume":
		cur, err := config.LoadAutopilot(dir)
		if err != nil {
			return err
		}
		if !cur.Enabled {
			return fmt.Errorf("Autopilot is not on. Run `trove autopilot on` first.")
		}
		if _, err := autopilot.SetPaused(dir, verb == "pause"); err != nil {
			return fmt.Errorf("cannot %s Autopilot: %v. Check that %s is writable.", verb, err, dir)
		}
		changed = map[string]string{"pause": "Autopilot is paused. New sessions use only what config.toml says.", "resume": "Autopilot is running again."}[verb]
	default:
		return fmt.Errorf("unknown action %q. Use on, off, pause, resume or trials, or no argument to see the status.", verb)
	}
	return runAutopilotStatus(a, dir, changed)
}

// runAutopilotStatus prints Autopilot's state, with changed as the line saying what this command did.
func runAutopilotStatus(a *App, dir, changed string) error {
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return err
	}
	p := autopilot.PolicyOf(f)
	st := autopilotStatusJSON{Enabled: f.Enabled, Paused: f.Paused, Policy: f.Policy, Trials: f.HasTrials(), Changed: changed}
	st.Summary = autopilot.Summarize(f, time.Now(), 7)
	for _, n := range f.Names() {
		e := f.Entries[n]
		st.Optimizers = append(st.Optimizers, autopilotOptimizerJSON{Name: n, State: e.State, Reason: e.Reason})
	}
	st.SettingsPolicy = f.SettingsPolicy
	names := make([]string, 0, len(f.Settings))
	for n := range f.Settings {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := f.Settings[n]
		st.Settings = append(st.Settings, autopilotSettingJSON{Name: n, State: e.State, Reason: e.Reason, FixID: e.FixID, Estimate: e.Estimate})
	}
	if f.Enabled {
		st.Thresholds = fmt.Sprintf("at least %d shadow sessions and %d estimated net tokens in %d days (placeholder values, not yet validated by a benchmark)",
			p.MinSessions, p.MinNetTokens, p.LookbackDays)
		if st.Trials {
			st.TrialRule = fmt.Sprintf("at least %d sessions on each side and no more than %d days (placeholder values, not yet validated by a benchmark)",
				p.ProbationMinSessionsPerArm, p.ProbationMaxDays)
		}
	}
	return a.emit(st, renderAutopilot(st))
}

func renderAutopilot(s autopilotStatusJSON) string {
	var b strings.Builder
	if s.Changed != "" {
		b.WriteString(s.Changed + "\n\n")
	}
	switch {
	case !s.Enabled:
		b.WriteString("Autopilot is off. Turn it on with `trove autopilot on`.")
		return b.String()
	case s.Paused:
		b.WriteString("Autopilot is paused.\n")
	default:
		b.WriteString("Autopilot is on.\n")
	}
	for _, o := range s.Optimizers {
		state := o.State
		if state == config.AutopilotProbation {
			state = "on trial"
		}
		line := fmt.Sprintf("  %-28s %s", o.Name, state)
		if o.Reason != "" {
			line += "  (" + o.Reason + ")"
		}
		b.WriteString(line + "\n")
	}
	if s.SettingsPolicy != "" || len(s.Settings) > 0 {
		b.WriteString("\nSettings policy: ")
		if s.SettingsPolicy != "" {
			b.WriteString("on (" + s.SettingsPolicy + ")\n")
		} else {
			b.WriteString("off. See it with `trove autopilot settings on`.\n")
		}
		for _, o := range s.Settings {
			line := fmt.Sprintf("  %-28s %s", o.Name, o.State)
			if o.Reason != "" {
				line += "  (" + o.Reason + ")"
			}
			b.WriteString(line + "\n")
		}
	}
	if s.Thresholds != "" {
		b.WriteString("\nIt turns an optimizer on after " + s.Thresholds + ". Savings shown are estimated until measured.\n")
	}
	switch {
	case s.Trials && s.TrialRule != "":
		b.WriteString("\nTrials are on: a change that is not lossless is tried on about half of new sessions, chosen at random, and kept only if the comparison is clean. A trial needs " + s.TrialRule + ". Withdraw with `trove autopilot trials off`.\n")
	case s.Trials:
		b.WriteString("\nTrials are on.\n")
	default:
		b.WriteString("\nTrials (changes that are not lossless, tried on half of your sessions to compare) are off. See them with `trove autopilot trials on`.\n")
	}
	if d := s.Summary.Details(); d != "" {
		b.WriteString("\n" + d + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// autopilotStep offers Autopilot at the end of `trove setup`. It applies only with
// its own consent: the --autopilot flag, or a yes at the prompt. --yes alone does
// not agree to it, as with the status line.
func autopilotStep(a *App, dir string, flag bool) (string, error) {
	cur, _ := config.LoadAutopilot(dir)
	if cur.Active() && cur.Policy == autopilot.OfferedOptimize().Name {
		return "The optimize policy is on (see `trove status`).\n\n", nil
	}
	if cur.Active() && !flag {
		return "Autopilot is on with the " + cur.Policy + " policy. `trove autopilot on` offers the optimize policy, which covers more.\n\n", nil
	}
	if !a.JSON && !flag {
		_, _ = fmt.Fprint(a.Out, optimizeConsent(autopilot.OfferedOptimize())+"\n\n")
	}
	consent := flag
	if !consent && !a.JSON {
		consent = a.confirm("Turn on the optimize policy?")
	}
	if !consent {
		return "Optimize policy not turned on. Turn it on any time with `trove autopilot on`.\n\n", nil
	}
	if err := enableOptimize(a, dir); err != nil {
		return "", err
	}
	return optimizeOnText + "\n\n", nil
}

// optimizeOnText is what the user sees once they agreed.
const optimizeOnText = "The optimize policy is on. The three guards and the four output hooks start with your next session; " +
	"everything else starts in shadow and changes nothing until your own sessions show it pays. See what it does with `trove status`."

// enableOptimize records the agreement to the optimize policy and rewrites the snapshot the hooks read, so the next
// session that starts has the guards. Sessions already running keep what they started with (rule 5).
func enableOptimize(a *App, dir string) error {
	if err := ensureConfigFile(dir); err != nil {
		return err
	}
	if _, err := autopilot.Enable(dir, autopilot.OfferedOptimize(), time.Now()); err != nil {
		return fmt.Errorf("cannot turn on the optimize policy: %v. Check that %s is writable.", err, dir)
	}
	// Best effort: without it the hooks pick the guards up after the next session ends.
	if cfg, err := config.Load(dir, a.Getenv); err == nil {
		_ = syncHooks(a, dir, cfg)
	}
	return nil
}

// autopilotStepFor runs autopilotStep and records the outcome in the setup report.
func autopilotStepFor(a *App, rep *setupReport, dir string, flag bool) (string, error) {
	text, err := autopilotStep(a, dir, flag)
	if err != nil {
		return "", err
	}
	if f, lerr := config.LoadAutopilot(dir); lerr == nil {
		rep.AutopilotOn = f.Active()
	}
	return text, nil
}

// autopilotSuffix is the short note the status line adds while Autopilot is on:
// "learning" until something is turned on, then how many optimizers it has on.
// It adds nothing when Autopilot is off, paused or unreadable, and it reads one
// small file, so the status line stays fast. It states no saving figure.
func autopilotSuffix(dir string) string {
	f, err := config.LoadAutopilot(dir)
	if err != nil || !f.Active() {
		return ""
	}
	on := 0
	for _, e := range f.Entries {
		if e.State == config.AutopilotOn {
			on++
		}
	}
	if on == 0 {
		return " · autopilot learning"
	}
	return fmt.Sprintf(" · autopilot %d on", on)
}

// autopilotSummary is the last week of Autopilot for `trove report`. Nil unless the
// user agreed to it, and nil on any read problem: the report never fails for this.
func autopilotSummary(a *App) *autopilot.Summary {
	dir, err := a.ResolveDataDir()
	if err != nil {
		return nil
	}
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return nil
	}
	return autopilot.Summarize(f, time.Now(), 7)
}
