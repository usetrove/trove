package hooks

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/features"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/histscan"
	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/logs/cchistory"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/store"
)

// settingsScanBudget bounds the history read before the settings policy judges (at most every six hours).
const settingsScanBudget = 500 * time.Millisecond

// settingsStep runs Autopilot's settings policies at a session end (docs/autopilot.md, "Settings policy" and "Repo
// settings policy"). Best effort: any failure leaves the settings and autopilot.json as they were. The session id and
// folder are used in memory only, to tell this session's transcript from others', to read the project's settings and
// to find the repo's sessions; the repo is named in autopilot.json only by its salted hash.
func settingsStep(ctx context.Context, db *store.DB, dir string, cfg config.Config, in Input, labels map[string]int, getenv func(string) string, now time.Time) {
	f, err := config.LoadAutopilot(dir)
	if err != nil {
		return
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	home, _ := os.UserHomeDir()
	// The folder the session started in: Claude Code gives command hooks CLAUDE_PROJECT_DIR, "the directory the
	// session started in", while the input's cwd follows a `cd` (code.claude.com/docs/en/hooks, read 2026-12-13;
	// that part of the page was read in summary form). The repo is keyed by the folder of its local settings file,
	// so sessions started in two folders of one repo share one state.
	project := getenv("CLAUDE_PROJECT_DIR")
	if project == "" {
		project = in.Cwd
	}
	repoKey := ""
	if project != "" && (f.RepoSettingsActive() || len(f.Repos) > 0) {
		if salt, err := db.Features().Salt(ctx); err == nil {
			repoKey = RepoKeyFor(project, home, salt)
		}
	}
	userDue := autopilot.SettingsDue(f, now)
	repoDue := repoKey != "" && autopilot.RepoSettingsDue(f, repoKey, now)
	if !repoDue && repoKey != "" && f.RepoSettingsActive() && len(labels) > 0 {
		// Not judged now, but the session's label counts still go into the repo's mix.
		_, _ = autopilot.AdvanceRepoSettings(ctx, dir, autopilot.RepoDeps{RepoKey: repoKey, Labels: labels}, now)
	}
	if !userDue && !repoDue {
		return
	}
	src := &cchistory.Source{Getenv: getenv, Home: os.UserHomeDir}
	tbl, perr := pricing.Default()
	if perr != nil {
		tbl = nil
	}
	plan := logs.DetectClaudeCodePlan(getenv, src.ConfigDir(), cfg.History.Plan).Plan
	if cfg.History.Enabled && ((userDue && f.SettingsActive()) || (repoDue && f.RepoSettingsActive())) {
		sc, cancel := context.WithTimeout(ctx, settingsScanBudget)
		_, _ = histscan.New(db, tbl, src, nil, plan, logs.PlanUnknown).Scan(sc, logs.Options{Since: now.AddDate(0, 0, -31)})
		cancel()
	}
	fe := &fixer.Env{Home: home, ProjectDir: project, ClaudeDir: src.ConfigDir(), DataDir: dir, Getenv: getenv, Now: now,
		DB: db.DB, Pricing: tbl, Cfg: cfg.Fixer}
	if userDue {
		_, _ = autopilot.AdvanceSettings(ctx, dir, autopilot.SettingsDeps{DB: db, Fixer: fe, Pricing: tbl,
			Fit: limitfit.ReadCache(dir), SessionID: in.SessionID}, now)
	}
	if repoDue {
		_, _ = autopilot.AdvanceRepoSettings(ctx, dir, autopilot.RepoDeps{DB: db, Fixer: fe, Pricing: tbl,
			SessionID: in.SessionID, RepoKey: repoKey, APIKey: plan == logs.PlanAPIKey,
			Sessions: fixer.RepoSessionKeys(fe), Labels: labels}, now)
	}
}

// RepoKeyFor is the repo settings policy's key for a session started in project: the salted hash of the folder that
// holds the repo's local settings file.
func RepoKeyFor(project, home, salt string) string {
	local := fixer.RepoLocalPath(&fixer.Env{Home: home}, project)
	return features.RepoKey(filepath.Dir(filepath.Dir(local)), salt)
}
