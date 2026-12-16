package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/usetrove/trove/internal/logs/cchistory"
	"github.com/usetrove/trove/internal/notify"
	"github.com/usetrove/trove/internal/routine"
)

// switchRecent is how many recent prompts must all be simple. A placeholder, not set by a benchmark.
const switchRecent = 3

// simpleLabels are the prompt labels of short follow-ups: confirmations, test runs and questions.
var simpleLabels = []string{routine.LabelConfirm, routine.LabelRunTests, routine.LabelQuestion}

// itemSwitch offers a cheaper model (API key only: T3) or a lower effort when the session's last switchRecent
// prompts were all simple. The notice states what the switch costs in cache rebuild.
//
// What this relies on (code.claude.com/docs/en/prompt-caching and model-config, read 2026-12-13): "Switching with
// `/model` means the next request reads the entire conversation history with no cache hits"; typing `/model <name>`
// also saves it as the default for new sessions. "With an API key or a Claude subscription, changing effort keeps
// the cache on Fable 5.1 and later, Opus 5.5, Sonnet 5.5, and Haiku 5.5"; other models, Bedrock and Google Cloud
// rebuild it. CLAUDE_CODE_EFFORT_LEVEL outranks /effort (env-vars).
func (h *handler) itemSwitch(b *batch, key string, st *sessionState, t mainRequest, ok bool) {
	if !ok || t.prompt <= 0 || len(st.Recent) < switchRecent {
		b.drop(notify.KindSwitch)
		return
	}
	for _, l := range st.Recent[len(st.Recent)-switchRecent:] {
		if w, _, _ := strings.Cut(l, " "); !has(simpleLabels, w) {
			b.drop(notify.KindSwitch)
			return
		}
	}
	model := strings.TrimSuffix(t.model, "[1m]")
	follow := "The last 3 prompts were short follow-ups (confirmations, test runs or questions). "
	if strings.HasPrefix(model, "claude-opus") && sessionLogin(h.getenv, h.snap.HistoryPlan) == loginAPIKey {
		r := rebuild{tokens: t.prompt, ttl: h.ttlInEffect(key, t), model: "claude-sonnet-5-5"}
		h.priceRebuild(&r)
		b.offer(notify.Suggestion{Kind: notify.KindSwitch, Title: "Switch to Sonnet for the next prompts",
			Body: follow + "Sonnet may handle what comes next for less. " + rebuildText("Switching models", r) +
				" Claude Code also makes it your default for new sessions.",
			Action: notify.Action{Type: notify.ActionCopyCommand, Command: "/model sonnet"},
		})
		return
	}
	if h.getenv("CLAUDE_CODE_EFFORT_LEVEL") != "" || h.userEffort() == "low" {
		b.drop(notify.KindSwitch) // the environment outranks /effort, or it is low already
		return
	}
	cost := "On this model Claude Code keeps the cache when the effort changes, so the switch rebuilds nothing."
	if !effortKeepsCache(model, h.getenv) {
		r := rebuild{tokens: t.prompt, ttl: h.ttlInEffect(key, t), model: t.model}
		h.priceRebuild(&r)
		cost = rebuildText("Changing effort on this model", r)
	}
	b.offer(notify.Suggestion{Kind: notify.KindSwitch, Title: "Lower the effort for the next prompts",
		Body:   follow + "A lower effort spends fewer thinking tokens on them. " + cost + " Claude Code may keep it as your default; /effort auto clears that.",
		Action: notify.Action{Type: notify.ActionCopyCommand, Command: "/effort low"},
	})
}

// rebuildText states a cache rebuild's cost, estimated.
func rebuildText(what string, r rebuild) string {
	s := what + " rebuilds the cache: about " + kTokens(r.tokens) + " tokens written"
	if r.usd > 0 {
		s += fmt.Sprintf(", about $%.2f", r.usd)
	}
	return s + " (estimated)."
}

// effortKeepsCache reports whether changing effort keeps the cache (see itemSwitch for the source).
func effortKeepsCache(model string, getenv func(string) string) bool {
	if getenv("CLAUDE_CODE_USE_BEDROCK") != "" || getenv("CLAUDE_CODE_USE_VERTEX") != "" {
		return false
	}
	switch model {
	case "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5":
		return true
	}
	return strings.HasPrefix(model, "claude-fable-5-") && model != "claude-fable-5-0"
}

// userEffort is effortLevel in the user's Claude Code settings, "" when unset or unreadable.
func (h *handler) userEffort() string {
	src := &cchistory.Source{Getenv: h.getenv, Home: os.UserHomeDir}
	b, err := os.ReadFile(filepath.Join(src.ConfigDir(), "settings.json")) //nolint:gosec // the user's own settings
	if err != nil {
		return ""
	}
	var doc struct {
		EffortLevel string `json:"effortLevel"`
	}
	_ = json.Unmarshal(b, &doc)
	return doc.EffortLevel
}
