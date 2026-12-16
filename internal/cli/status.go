package cli

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/store"
)

// troveStatusJSON is `trove status --json`.
type troveStatusJSON struct {
	Autopilot bool   `json:"autopilot_on"`
	Policy    string `json:"policy,omitempty"`
	// View is what the optimize policy turned on, measured and rolled back. Nil without that policy.
	View *autopilot.PolicyView `json:"optimize_policy,omitempty"`
	// PerCall is each hook's calls compared with the ones it held out (measure.PerCallStatus). Empty until a hook
	// has held out a call.
	PerCall []measure.PerCallLine `json:"per_call,omitempty"`
	// RepoSettings is what the repo settings policy set in this repo and why. Nil when the policy was never used.
	RepoSettings *autopilot.RepoStatus `json:"repo_settings,omitempty"`
}

func newStatus(a *App) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show what the optimize policy turned on, what it measured and what it rolled back",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return runStatus(a) },
	}
}

func runStatus(a *App) error {
	dir, err := a.ResolveDataDir()
	if err != nil {
		return err
	}
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return err
	}
	st := troveStatusJSON{Autopilot: f.Active(), Policy: f.Policy}
	st.View = policyView(dir, f)
	st.PerCall = perCallLines(a, dir)
	var text string
	switch {
	case st.View != nil:
		text = st.View.Text() + "\n\nMore detail: `trove autopilot` (states and planner advice) and `trove report` (spend and savings)."
	case f.Enabled:
		text = "Autopilot is on with the " + f.Policy + " policy. See it with `trove autopilot`; `trove autopilot on` offers the optimize policy."
	default:
		text = "The optimize policy is off. Turn it on with `trove autopilot on` (or `trove setup`)."
	}
	if pc := measure.PerCallText(st.PerCall, perCallDays); pc != "" {
		text += "\n\n" + pc
	}
	if st.RepoSettings = autopilot.RepoStatusOf(f, hereRepoKey(dir, f)); st.RepoSettings != nil {
		text += "\n\n" + st.RepoSettings.Text()
	}
	return a.emit(st, text)
}

// hereRepoKey is the repo key of the current folder, the way the session-end step names it, or "" when there is
// nothing to look up.
func hereRepoKey(dir string, f config.AutopilotFile) string {
	if len(f.Repos) == 0 {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, store.DBFileName)); err != nil {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	db, err := store.Open(dir)
	if err != nil {
		return ""
	}
	defer func() { _ = db.Close() }()
	salt, err := db.Features().Salt(context.Background())
	if err != nil {
		return ""
	}
	home, _ := os.UserHomeDir()
	return hooks.RepoKeyFor(cwd, home, salt)
}

// perCallDays is how far back `trove status` compares acted and held-out calls: the guardrail's window.
const perCallDays = int(measure.HookWindow / (24 * time.Hour))

// perCallLines reads the per-call numbers. A missing database or a read problem only leaves the section out.
func perCallLines(a *App, dir string) []measure.PerCallLine {
	if _, err := os.Stat(filepath.Join(dir, store.DBFileName)); err != nil {
		return nil
	}
	cfg, err := config.Load(dir, a.Getenv)
	if err != nil {
		return nil
	}
	db, err := store.Open(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	now := time.Now()
	x := cfg.Experiment
	lines, err := measure.PerCallStatus(ctx, db, measure.Window{From: now.Add(-measure.HookWindow), To: now},
		measure.PerCallOptions{WindowTurns: x.CallWindowTurns, MinHeldOut: x.MinHeldOutCalls, Seed: x.Seed,
			Valuer: hooks.UseValuer(ctx, db, dir, now)})
	if err != nil {
		return nil
	}
	return lines
}

// policyView reads the optimize policy's view, with figures when a database exists. Nil without that policy; a read
// problem only drops the figures, so neither `trove status` nor the report fails for it.
func policyView(dir string, f config.AutopilotFile) *autopilot.PolicyView {
	if !f.Enabled || !f.IsOptimize() {
		return nil
	}
	ctx := context.Background()
	now := time.Now()
	var db *store.DB
	gateway := false
	if _, err := os.Stat(filepath.Join(dir, store.DBFileName)); err == nil {
		if d, err := store.Open(dir); err == nil {
			defer func() { _ = d.Close() }()
			db = d
			if tr, err := measure.TrafficSeen(ctx, db, measure.Window{From: now.AddDate(0, 0, -autopilot.PolicyViewDays), To: now}); err == nil {
				gateway = tr.Gateway
			}
		}
	}
	return autopilot.BuildPolicyView(ctx, db, f, gateway, limitfit.ReadCache(dir), now)
}

// optimizePolicyView is the view for `trove report`. Nil unless the user agreed to the optimize policy.
func optimizePolicyView(a *App) *autopilot.PolicyView {
	dir, err := a.ResolveDataDir()
	if err != nil {
		return nil
	}
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return nil
	}
	return policyView(dir, f)
}
