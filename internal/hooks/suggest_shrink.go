package hooks

import (
	"context"
	"os"
	"path/filepath"

	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/notify"
)

// pinShrinkChecked marks that the CLAUDE.md item ran this session: it runs once per session.
const pinShrinkChecked = "s:shrink_checked"

// itemShrink offers the context_tidy fix once per session when the project's CLAUDE.md (or AGENTS.md) is over
// fixer.TidyThresholdTokens. The dialog names `trove fix <id>`, which shows the diff; Enter writes it, with undo.
func (h *handler) itemShrink(b *batch, in Input, st *sessionState) {
	if in.Cwd == "" || st.Pins[pinShrinkChecked] != "" {
		return
	}
	st.do(op{T: "pin", N: pinShrinkChecked, V: "1"})
	big := false
	for _, rel := range []string{"CLAUDE.md", filepath.Join(".claude", "CLAUDE.md"), "AGENTS.md"} {
		if fi, err := os.Stat(filepath.Join(in.Cwd, rel)); err == nil && fi.Size() > fixer.TidyThresholdTokens*4 {
			big = true
		}
	}
	if !big {
		return
	}
	// No Claude Code folder: the fixer then skips the project history scan, which is too slow for a hook.
	home, _ := os.UserHomeDir()
	fe := &fixer.Env{Home: home, ProjectDir: in.Cwd, DataDir: h.dir, Getenv: h.getenv, Now: h.now()}
	fs, _ := fixer.DetectKind(context.Background(), fe, fixer.ContextTidy)
	for _, f := range fs {
		if !f.Applicable() || f.ResentTokensPerRequest <= 0 {
			continue
		}
		name := filepath.Base(f.Path)
		b.offer(notify.Suggestion{Kind: notify.KindShrink, Title: "Make " + name + " shorter",
			Body: name + " has lines that repeat earlier ones or headings with nothing under it, and it goes with every request. " +
				"Trove removes them, by rules and without writing new text. See the change first with `trove fix " + f.ID + "`.",
			Saving: notify.Saving{Text: "about " + kTokens(f.ResentTokensPerRequest) + " fewer tokens in every request", Label: "estimated"},
			Action: notify.Action{Type: notify.ActionApplySettings, FixID: f.ID},
		})
		return
	}
}
