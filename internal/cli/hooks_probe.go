package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/usetrove/trove/internal/gateway/auth"
	"github.com/usetrove/trove/internal/hookcaps"
	"github.com/usetrove/trove/internal/hooks"
	hookprobe "github.com/usetrove/trove/internal/hooks/probe"
)

// runProbeHook runs a probe hook (`trove hook probe_pre|probe_post`). It returns
// false when args are not a probe event.
func runProbeHook(args []string, stdin io.Reader, stdout io.Writer) bool {
	if len(args) == 0 || (args[0] != "probe_pre" && args[0] != "probe_post" && args[0] != "probe_prompt" && args[0] != "probe_context") {
		return false
	}
	getenv := os.Getenv
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "--state" {
			state := args[i+1]
			getenv = func(k string) string {
				if k == hookprobe.StateEnv {
					return state
				}
				return os.Getenv(k)
			}
		}
	}
	if args[0] == "probe_prompt" {
		hookprobe.PromptHookMain(stdin, stdout, getenv)
		return true
	}
	if args[0] == "probe_context" {
		hookprobe.ContextHookMain(stdin, stdout, getenv)
		return true
	}
	hookprobe.HookMain(strings.TrimPrefix(args[0], "probe_"), stdin, stdout, getenv)
	return true
}

type hooksProbeFlags struct {
	live      bool
	maxUSD    float64
	model     string
	claude    string
	tools     []string
	recordDir string
}

func newHooksProbe(a *App) *cobra.Command {
	var fl hooksProbeFlags
	c := &cobra.Command{
		Use:   "probe",
		Short: "Check which tool calls your agent version lets hooks rewrite",
		Long: "Hooks can change a tool's input before it runs and its output before the model sees it, but an agent version can\n" +
			"silently ignore either for some tools. The probe finds out. Without --live it only reads the version and reports what\n" +
			"the documentation says; nothing is run. With --live it runs one tiny Claude Code session per tool (a few cents on a\n" +
			"small model, capped by --max-usd) in a throwaway folder and records the result. --live starts model requests by itself, so it runs only when\n" +
			"Claude Code uses your own API key and is refused on a Claude.ai login (Free, Pro, Max, Ultra, Team, Enterprise).\n" +
			"On a Claude.ai plan run `trove hooks verify` instead: you start the session and Trove starts nothing.\n" +
			"Until a tool has passed, Trove's rewriting optimizers stay in shadow mode for it. Run it again after each agent update.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runHooksProbe(cmd.Context(), a, fl) },
	}
	c.Flags().BoolVar(&fl.live, "live", false, "run real agent sessions (costs a few cents; needs --max-usd)")
	c.Flags().Float64Var(&fl.maxUSD, "max-usd", 0, "spending cap in USD for a live run, split across tools")
	c.Flags().StringVar(&fl.model, "model", "claude-haiku-5-5", "model for the probe sessions")
	c.Flags().StringVar(&fl.claude, "claude", "claude", "path of the Claude Code binary")
	c.Flags().StringSliceVar(&fl.tools, "tools", hookprobe.DefaultTools, "tools to probe")
	c.Flags().StringVar(&fl.recordDir, "record-dir", "", "save redacted copies of the hook inputs the agent sent (for test fixtures)")
	return c
}

func runHooksProbe(ctx context.Context, a *App, fl hooksProbeFlags) error {
	dir, cfg, err := loadConfig(a)
	if err != nil {
		return err
	}
	bin, err := troveBinary(a)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	apiKey := false
	if fl.live {
		// Same evidence `trove setup` requires before it touches Claude Code; no credential is read.
		home, herr := a.HomeDir()
		if herr != nil {
			return errors.New("cannot find your home directory; set HOME and try again")
		}
		// A live run spends money on the key in ANTHROPIC_API_KEY. Only a recognised Console API key
		// is accepted; a key of any other kind (an OAuth token, an admin key, an unknown prefix) is refused
		// before anything starts. The key's value is never printed or stored.
		if key := a.Getenv("ANTHROPIC_API_KEY"); key != "" && !auth.IsConsoleAPIKey(key) {
			return errors.New("ANTHROPIC_API_KEY is not a Claude Console API key, so the live probe will not run. " +
				"Trove accepts only Console API keys (sk-ant-api03-... or sk-ant-usr-...); OAuth tokens (sk-ant-oat...) are refused. " +
				"Create a key in the Console and set it for this shell. " +
				"Nothing was run")
		}
		apiKey = auth.IsConsoleAPIKey(a.Getenv("ANTHROPIC_API_KEY")) &&
			claudeNeedsAPIKey(a, supportedAgents[0].configDir(a, home), cfg.History.Plan) == ""
	}
	rep, err := hookprobe.Run(ctx, hookprobe.Options{
		APIKeyAuth: apiKey,
		Claude:     fl.claude, Live: fl.live, MaxUSD: fl.maxUSD, Model: fl.model, Tools: fl.tools, RecordDir: fl.recordDir,
		HookCommand: func(mode string) string { return shellQuote(bin) + " hook probe_" + mode },
		TroveBin:    bin,
	})
	if err != nil {
		return err
	}
	merged := mergeCapabilities(hooks.LoadCapabilities(dir), rep.Capabilities)
	if err := hooks.SaveCapabilities(dir, merged); err != nil {
		return fmt.Errorf("could not save the probe result: %v. Check the permissions of %s", err, dir)
	}
	return a.emit(rep, RenderProbe(rep))
}

// mergeCapabilities replaces the stored entries of every agent that was probed
// and keeps the rest. A prompt-block result from the user's own session is kept
// over the documentation-only entry every probe writes: the probe never tests it.
func mergeCapabilities(old, fresh hooks.Capabilities) hooks.Capabilities {
	probed := map[string]bool{}
	for _, e := range fresh.Entries {
		probed[e.Agent] = true
	}
	var out hooks.Capabilities
	kept := map[string]bool{}
	for _, e := range old.Entries {
		switch {
		case !probed[e.Agent]:
			out.Entries = append(out.Entries, e)
		case e.Tool == hookcaps.ToolPrompt && (e.Method == "live" || e.Method == "session"):
			out.Entries = append(out.Entries, e)
			kept[e.Agent] = true
		}
	}
	for _, e := range fresh.Entries {
		if e.Tool == hookcaps.ToolPrompt && e.Method == "docs" && kept[e.Agent] {
			continue
		}
		out.Entries = append(out.Entries, e)
	}
	return out
}

// RenderProbe is the plain-text result of a probe run.
func RenderProbe(rep hookprobe.Report) string {
	var b strings.Builder
	mode := "documentation only (nothing was run)"
	if rep.Live {
		mode = fmt.Sprintf("live (spent about $%.2f)", rep.SpentUSD)
	}
	fmt.Fprintf(&b, "Hook capabilities, Claude Code %s, %s\n\n", rep.AgentVersion, mode)
	for _, e := range rep.Capabilities.Entries {
		if e.Tool == hookcaps.ToolPrompt {
			fmt.Fprintf(&b, "%s %s: block a typed prompt %s [%s]\n    %s\n", e.Agent, e.Tool, orUntested(e.Block), e.Method, e.Evidence)
			if e.Context != "" {
				fmt.Fprintf(&b, "%s %s: added context stays after the cached prefix %s [%s]\n    %s\n", e.Agent, e.Tool, e.Context, e.Method, e.ContextEvidence)
			}
			continue
		}
		fmt.Fprintf(&b, "%s %s: rewrite input %s, rewrite output %s [%s]\n    %s\n", e.Agent, e.Tool, e.InputRewrite, e.OutputRewrite, e.Method, e.Evidence)
	}
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, "\n%s\n", n)
	}
	b.WriteString("\nTrove rewrites a tool's input or output only where this shows \"yes\" from a live run. Run it again after updating the agent.\n")
	return b.String()
}

// hookRewritesCheck is the `trove doctor` line about hook rewriting.
func hookRewritesCheck(a *App, dir string, optimizerState func(string) string) check {
	const name = "hook rewrites"
	caps := hooks.LoadCapabilities(dir)
	type need struct{ opt, tool, kind string }
	needs := []need{
		{"hook_read_limit", "Read", hooks.RewriteInput},
		{"hook_quiet_commands", "Bash", hooks.RewriteInput},
		{"hook_read_outline", "Read", hooks.RewriteOutput},
	}
	if rewriteHooksInstalled(a) {
		needs = append(needs, need{"noise_normalizer", "Bash", hooks.RewriteOutput}, need{"output_trimmer", "Bash", hooks.RewriteOutput})
	}
	var blocked []string
	active := 0
	for _, n := range needs {
		if optimizerState(n.opt) == "off" {
			continue
		}
		active++
		if caps.Supports("claude", n.tool, n.kind) {
			continue
		}
		blocked = append(blocked, fmt.Sprintf("%s (%s %s: %s)", n.opt, n.tool, n.kind, capReason(caps, n.tool)))
	}
	switch {
	case active == 0:
		return check{name, statusInfo, "no hook rewriting optimizer is turned on", ""}
	case len(blocked) > 0:
		return check{name, statusWarn, "these optimizers stay in shadow mode for hooks because the agent has not been seen to honour the rewrite: " + strings.Join(blocked, "; "),
			"run `trove hooks verify` (you start one session of your own and Trove starts nothing); on an API key, `trove hooks probe --live --max-usd 0.25` does it for you"}
	}
	d := "every enabled rewrite has been seen to work"
	if v := installedClaudeVersion(a); v != "" {
		for _, e := range caps.Entries {
			if e.Agent == "claude" && (e.Method == "live" || e.Method == "session" || e.Method == hookcaps.MethodShipped) && e.AgentVersion != v {
				return check{name, statusWarn, fmt.Sprintf("tested on Claude Code %s, but %s is installed now; an update can change what hooks may rewrite", e.AgentVersion, v),
					"run `trove hooks verify` again"}
			}
		}
	}
	return check{name, statusOK, d, ""}
}

func orUntested(s string) string {
	if s == "" {
		return hookcaps.Untested
	}
	return s
}

func capReason(c hooks.Capabilities, tool string) string {
	e, ok := c.Find("claude", tool)
	switch {
	case !ok:
		return "never probed on this machine"
	case e.Method != "live" && e.Method != "session" && e.Method != hookcaps.MethodShipped:
		return "only the documentation was read; no test in a real session yet"
	}
	return e.Evidence
}

// applyShipped stores the hook rewrite results Trove ships for the installed Claude Code version
// (docs/hook-capabilities.json), so a user on a listed version skips the manual hook test for the tools it covers.
// It never overrides the user's own live or session result for that version. It returns the version and the tools
// now covered by a shipped or own result; a version not listed covers none, and its rewrites stay in shadow.
func applyShipped(a *App, dir string) (version string, covered []string, err error) {
	version = installedClaudeVersion(a)
	if version == "" {
		return "", nil, nil
	}
	return applyShippedFor(dir, version)
}

func applyShippedFor(dir, version string) (string, []string, error) {
	caps, n := hookcaps.ApplyShipped(hooks.LoadCapabilities(dir), "claude", version)
	if n > 0 {
		if err := hooks.SaveCapabilities(dir, caps); err != nil {
			return version, nil, fmt.Errorf("could not save the shipped hook test results: %v. Check the permissions of %s", err, dir)
		}
	}
	var covered []string
	for _, s := range hookcaps.Shipped("claude", version) {
		if e, ok := caps.Find("claude", s.Tool); ok && e.AgentVersion == version && (e.Method == hookcaps.MethodShipped || e.Method == "live" || e.Method == "session") {
			covered = append(covered, s.Tool)
		}
	}
	return version, covered, nil
}

func installedClaudeVersion(a *App) string {
	bin, err := a.LookPath("claude")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, err := hookprobe.Version(ctx, hookprobe.Options{Claude: bin})
	if err != nil {
		return ""
	}
	return v
}

// rewriteHooksInstalled reports whether the PostToolUse output hook is in the
// user's Claude Code settings, without parsing the file.
func rewriteHooksInstalled(a *App) bool {
	home, err := a.HomeDir()
	if err != nil {
		return false
	}
	b, err := os.ReadFile(home + string(os.PathSeparator) + ".claude" + string(os.PathSeparator) + "settings.json") //nolint:gosec // the user's own agent settings
	// The plugin registers the output hook too, from its own hooks.json.
	return (err == nil && strings.Contains(string(b), hooks.EventPostOutput)) ||
		(err == nil && pluginEnabled(home+string(os.PathSeparator)+".claude"+string(os.PathSeparator)+"settings.json"))
}
