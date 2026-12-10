package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/stress"
)

func newReplayPolicies(a *App) *cobra.Command {
	var replay string
	c := &cobra.Command{
		Use:   "replay-policies",
		Short: "Compare always-on, switching and hindsight on your own session logs, per task",
		Long: "Replays the hook optimizers and guards on Claude Code session logs (JSONL) under three policies:\n" +
			"always on; switching, decided at each session start from the repo's earlier sessions by a small rules\n" +
			"table; and hindsight, an upper bound no policy could reach. Reports net tokens per task, overhead, how\n" +
			"often items are off and, when Trove has a limit fit, the share of your plan limits, then a decision line.\n" +
			"The logs are read-only. The output holds counts, token totals and percentages only. All figures are estimated.",
		Example: "  trove bench replay-policies --replay-dir ~/.claude/projects\n" +
			"  trove bench replay-policies --replay-dir ~/.claude/projects --json",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if replay == "" {
				return fmt.Errorf("--replay-dir is required: pass the folder of Claude Code session logs, for example ~/.claude/projects")
			}
			var fit *limitfit.Result
			if dir, err := a.ResolveDataDir(); err == nil {
				fit = limitfit.ReadCache(dir) // nil when there is none: the report then says why it has no plan share
			}
			rep, err := stress.ReplayPolicies(replay, fit, time.Now())
			if err != nil {
				return err
			}
			return a.emit(rep, stress.PolicyText(rep))
		},
	}
	c.Flags().StringVar(&replay, "replay-dir", "", "folder of Claude Code session logs (JSONL) to replay: read-only, reports aggregates only, all figures estimated")
	return c
}
