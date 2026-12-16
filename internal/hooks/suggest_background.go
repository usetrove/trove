package hooks

import (
	"context"
	"fmt"
	"os"

	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/logs/cchistory"
	"github.com/usetrove/trove/internal/notify"
	"github.com/usetrove/trove/internal/store"
)

// The background item runs once per session; its thresholds are placeholders, not set by a benchmark.
const (
	pinBackgroundChecked = "s:background_checked"
	backgroundFiveHour   = 80.0 // share of the 5-hour limit used (percent) that counts as close to it
	backgroundSevenDay   = 90.0 // the same for the weekly limit
)

// itemBackground offers the background_off fix once per session, when the status line says the user is close to a
// usage limit.
func (h *handler) itemBackground(b *batch, key string, st *sessionState) {
	s, found := store.LatestSpooledLimitSample(h.dir, key)
	var used string
	switch {
	case !found:
	case s.FiveHourPct != nil && *s.FiveHourPct >= backgroundFiveHour:
		used = fmt.Sprintf("%.0f%% of your 5-hour limit", *s.FiveHourPct)
	case s.SevenDayPct != nil && *s.SevenDayPct >= backgroundSevenDay:
		used = fmt.Sprintf("%.0f%% of your weekly limit", *s.SevenDayPct)
	}
	if used == "" {
		b.drop(notify.KindBackground)
		return
	}
	if st.Pins[pinBackgroundChecked] != "" {
		return
	}
	st.do(op{T: "pin", N: pinBackgroundChecked, V: "1"})
	src := &cchistory.Source{Getenv: h.getenv, Home: os.UserHomeDir}
	home, _ := os.UserHomeDir()
	fe := &fixer.Env{Home: home, ClaudeDir: src.ConfigDir(), DataDir: h.dir, Getenv: h.getenv, Now: h.now()}
	fs, _ := fixer.DetectKind(context.Background(), fe, fixer.BackgroundOff)
	if len(fs) == 0 || !fs[0].Applicable() {
		return
	}
	b.offer(notify.Suggestion{Kind: notify.KindBackground, Title: "Turn off background requests near your limit",
		Body: "You have used " + used + " (measured, from Claude Code's status line). Prompt suggestions and the session " +
			"recap send requests in the background that count against it. Trove turns both off in your user settings.",
		Action: notify.Action{Type: notify.ActionApplySettings, FixID: fs[0].ID},
	})
}
