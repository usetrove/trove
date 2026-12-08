package stress

import (
	"fmt"
	"strings"
)

// PolicyText is the report as plain text. Every figure is estimated; like the JSON it holds no key, path or text.
func PolicyText(r PolicyReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Policy replay (estimated): %d sessions from %d log files in %d repos (%d without a working directory); %d closed tasks, %d open.\n",
		r.Sessions, r.LogFiles, r.Repos, r.SessionsWithoutRepo, r.ClosedTasks, r.OpenTasks)
	if r.FilesUnreadable > 0 {
		fmt.Fprintf(&b, "%d log files could not be read whole and were replayed as far as they could be.\n", r.FilesUnreadable)
	}
	b.WriteString("\nTokens are cache writes and reads over the rest of each session (estimated).\n\n")
	fmt.Fprintf(&b, "%-11s %14s %14s %14s %16s %16s %8s\n", "policy", "saved", "overhead", "net", "net/closed task", "net, open tasks", "off")
	for _, p := range r.Policies {
		name := p.Name
		if name == PolicyHindsight {
			name += "*"
		}
		fmt.Fprintf(&b, "%-11s %14d %14d %14d %16.0f %16d %7.1f%%\n", name, p.SavedTokens, p.OverheadTokens, p.NetTokens,
			p.ClosedTasks.NetTokensPerTask, p.OpenTasks.NetTokens, p.OffPct)
	}
	b.WriteString("* hindsight is an upper bound: it is decided from each session's own outcome and could never ship.\n\n")
	fmt.Fprintf(&b, "Switching keeps %s of always-on's saving (%s of its net) and avoids %s of its overhead.\n",
		pctText(r.SwitchingKeepsSavingPct), pctText(r.SwitchingKeepsNetPct), pctText(r.SwitchingAvoidsOverheadPct))

	b.WriteString("\n" + r.PlanShare + "\n")
	for _, p := range r.Policies {
		if p.PlanShare == nil {
			continue
		}
		for _, w := range []struct {
			name string
			s    *PolicyShare
		}{{"5-hour", p.PlanShare.FiveHour}, {"weekly", p.PlanShare.Week}} {
			if w.s == nil {
				continue
			}
			fmt.Fprintf(&b, "  %-11s %s limit: net %.3f%% (90%% interval %.3f to %.3f)", p.Name, w.name, w.s.Net.Point, w.s.Net.Lo, w.s.Net.Hi)
			if t := w.s.PerClosedTask; t != nil {
				fmt.Fprintf(&b, ", per closed task %.4f%% (%.4f to %.4f)", t.Point, t.Lo, t.Hi)
			}
			fmt.Fprintf(&b, ", %s", w.s.Basis)
			if w.s.UnweighedModels > 0 {
				fmt.Fprintf(&b, "; %d models left out (the fit could not weigh them)", w.s.UnweighedModels)
			}
			b.WriteString("\n")
		}
	}

	fmt.Fprintf(&b, "\nSwitching rules (each decides once per session, from the repo's last %d sessions):\n", r.RuleWindow)
	for _, c := range r.Rules {
		fmt.Fprintf(&b, "  %-15s on %d (first session %d), off %d: %s\n", c.Rule, c.On, c.FirstSession, c.Off, strings.Join(c.Items, ", "))
	}
	for _, p := range r.Policies {
		if len(p.Off) == 0 {
			continue
		}
		parts := make([]string, len(p.Off))
		for i, o := range p.Off {
			parts[i] = fmt.Sprintf("%s %d", o.Item, o.SessionsOff)
		}
		fmt.Fprintf(&b, "  %s had items off (sessions): %s\n", p.Name, strings.Join(parts, ", "))
	}

	b.WriteString("\nLimits:\n")
	for _, l := range r.Limits {
		b.WriteString("  - " + l + "\n")
	}
	b.WriteString("\n" + r.Decision)
	return b.String()
}

func pctText(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", *p)
}
