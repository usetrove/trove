package hooks

import (
	"context"
	"os"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/histscan"
	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/logs/cchistory"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/store"
)

// trialScanBudget caps how long a session end spends reading history for a trial. SessionEnd has about two and
// a half seconds in all and the receipt is written after this, so the scan gets a small slice and gives up
// quietly: the files it did not finish are read next time, or by the next `trove` command.
// A variable only so the end-to-end trial test can give a loaded CI runner more time; nothing else changes it.
var trialScanBudget = 700 * time.Millisecond

// scanTrialHistory reads the agent's local history while something in the hooks needs it: an optimizer on trial
// (a user with no gateway has no priced sessions, so the trial's comparison is built from this history, see
// experiment.AnalyzeHookTrial), or a hook that is on and judged per use (measure.HookUseValueOf follows each use
// through the session's requests, which come from this history). It runs at a session boundary, never in the
// agent's way, and reads only files changed since it is needed from. It uses the same reader as `trove logs scan`,
// so the rows it writes are priced and annotated exactly as that command would have. Best effort: an error or a
// timeout leaves nothing worse than a figure that has less data.
func scanTrialHistory(ctx context.Context, db *store.DB, dir string, cfg config.Config, getenv func(string) string, now time.Time) {
	if !cfg.History.Enabled {
		return
	}
	since := int64(0)
	f, ferr := config.LoadAutopilot(dir)
	if cfg.Experiment.Enabled {
		if ferr == nil && f.Active() {
			for _, n := range hookTrials(cfg.WithAutopilot(f)) {
				if at := f.Entries[n].SinceMS; since == 0 || at < since {
					since = at
				}
			}
		}
		// An installed scout or cascade is trialled too, from the day it was installed.
		if _, at, err := installedTasks(ctx, db); err == nil && at > 0 && (since == 0 || at < since) {
			since = at
		}
	}
	// A hook judged per use needs the requests of the sessions it acted in, as far back as the rule looks.
	eff := cfg
	if ferr == nil && f.Active() {
		eff = cfg.WithAutopilot(f)
	}
	for _, n := range measure.PerUseJudged() {
		if eff.OptimizerState(n) == config.StateOn {
			if at := now.Add(-measure.HookWindow).UnixMilli(); since == 0 || at < since {
				since = at
			}
			break
		}
	}
	if since == 0 {
		return // nothing in the hooks needs the history
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	src := &cchistory.Source{Getenv: getenv, Home: os.UserHomeDir}
	tbl, perr := pricing.Default()
	if perr != nil {
		tbl = nil
	}
	plan := logs.DetectClaudeCodePlan(getenv, src.ConfigDir(), cfg.History.Plan).Plan
	in := histscan.New(db, tbl, src, nil, plan, logs.PlanUnknown)
	ctx, cancel := context.WithTimeout(ctx, trialScanBudget)
	defer cancel()
	_, _ = in.Scan(ctx, logs.Options{Since: time.UnixMilli(since).Add(-24 * time.Hour)})
}
