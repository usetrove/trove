package hooks

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/notify"
	"github.com/usetrove/trove/internal/routine"
	"github.com/usetrove/trove/internal/store"
)

// The compact item's pin and thresholds. The thresholds are placeholders, not set by a benchmark.
const (
	// pinTestsFailing is "1" when the session's latest allowlisted test command failed, "0" when it passed.
	pinTestsFailing      = "s:tests_failing"
	compactMinPct        = 60     // context fill at which compacting is offered
	compactSummaryTokens = 10_000 // what the summary and kept context are taken to weigh after a /compact (estimated)
	compactMinSaving     = 20_000 // the least a compact must save per later request to be offered
	firstRequestScan     = 512 << 10
)

// itemCompact offers /compact with a focus when the turn has ended, the cache is warm and the context is over
// compactMinPct full. Compacting while the cache is warm reads the history at the cache price; after it expires the
// same /compact rewrites all of it (Claude Code docs: costs and prompt caching, survey row 9).
func (h *handler) itemCompact(b *batch, in Input, key string, st *sessionState, t mainRequest, ok bool, now time.Time) {
	if !ok || t.prompt <= 0 {
		b.drop(notify.KindCompact)
		return
	}
	pct := t.prompt * 100 / contextWindow(t.model)
	ttl := h.ttlInEffect(key, t)
	warm := now.Sub(t.at) < ttl
	// The status line's own word wins when it is newer than the request (prompt_cache.warm, v2.1.251+).
	if s, found := store.LatestSpooledLimitSample(h.dir, key); found && s.CacheWarm != nil && !s.TS.Before(t.at) && !*s.CacheWarm {
		warm = false
	}
	save := int64(-1)
	if base := firstMainPrompt(in.TranscriptPath); base > 0 {
		save = t.prompt - base - compactSummaryTokens
	}
	if pct < compactMinPct || !warm || save >= 0 && save < compactMinSaving {
		b.drop(notify.KindCompact)
		return
	}
	s := notify.Suggestion{Kind: notify.KindCompact, Title: "Compact now, while the cache is warm",
		Body: fmt.Sprintf("The turn has ended and the context is %d%% full (%s tokens, measured). Compacting now reads the "+
			"history at the cache price; once the cache expires, the same /compact rewrites all of it.", pct, kTokens(t.prompt)),
		Action:  notify.Action{Type: notify.ActionCopyCommand, Command: compactFocus(promptLabelOf(st), st.Pins[pinTestsFailing] == "1")},
		UntilMS: t.at.Add(ttl).UnixMilli(),
	}
	if save > 0 {
		s.Saving = notify.Saving{Text: "about " + kTokens(save) + " fewer tokens in each later request", Label: "estimated"}
	}
	b.offer(s)
}

// compactFocus is the /compact line: focus instructions built from the latest prompt's label and whether the tests
// were failing, never from the conversation's text.
func compactFocus(label string, failing bool) string {
	task := map[string]string{
		routine.LabelFix:      "the fix in progress",
		routine.LabelRefactor: "the refactor in progress",
		routine.LabelExplore:  "what was found about the code",
		routine.LabelQuestion: "the answers so far",
	}[label]
	if task == "" {
		task = "the current task"
	}
	c := "/compact keep " + task + " and the decisions made"
	if failing {
		c += ", and the names of the failing tests"
	}
	return c
}

// firstMainPrompt is the prompt size of the first main-conversation request in the transcript: the system prompt,
// tools and memory files that a /compact keeps. 0 when it is not in the first firstRequestScan bytes.
func firstMainPrompt(path string) int64 {
	if path == "" {
		return 0
	}
	f, err := os.Open(path) //nolint:gosec // the transcript Claude Code named
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(io.LimitReader(f, firstRequestScan))
	sc.Buffer(make([]byte, 0, 64<<10), firstRequestScan)
	for sc.Scan() {
		ln := sc.Bytes()
		if !strings.Contains(string(ln), `"usage"`) {
			continue
		}
		var l transcriptLine
		if json.Unmarshal(ln, &l) != nil || l.IsSidechain || l.Message == nil || l.Type != "assistant" ||
			l.Message.Usage == nil || !strings.HasPrefix(l.Message.Model, "claude-") {
			continue
		}
		return l.Message.Usage.prompt()
	}
	return 0
}
