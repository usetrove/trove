package stress

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/features"
	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/technique"
)

// The hook half of the replay: every main-thread tool call of a session through each hook's shadow path, every
// session's turns through the rebuild guards, and each use valued over the rest of its session. Same privacy rules
// as replay.go: in memory only, aggregates out, per-session results by index.

// limitToolDefsPerHook is the hook replay's limit on the shared tool definitions. The policy replay charges them
// once per session instead, so it leaves this line out.
const limitToolDefsPerHook = "Trove's MCP tool definitions are charged in full to each hook that needs them, as if it were the only one on, so these per-hook figures do not add up."

// unsizedHooks act without an estimate of what they keep out: a hint, a quieter command.
var unsizedHooks = map[string]bool{config.OptimizerHookLargeOutput: true, config.OptimizerHookQuietCommands: true}

// replayGapReasons says why a T1 technique the replay does not run cannot be replayed, by technique ID. A built T1
// technique that is neither replayed nor listed here fails TestReplayCoversEveryT1Technique.
var replayGapReasons = map[string]string{
	"B4":  "It moves volatile text to the end of the prompt so more of it is cached. Its effect is on what the provider caches, which a replay cannot observe; it removes no bytes.",
	"B5":  "It places cache breakpoints. Its effect is on what the provider caches, which a replay cannot observe; it removes no bytes.",
	"B9":  "It is a tool the agent chooses to call. A replay cannot know which calls the agent would have made through it.",
	"B10": "A one-time change to the agent's configuration. Its effect is on the system prompt and tool definitions, which the logs do not contain.",
	"B12": "Autopilot decides optimizer states between sessions from measured results. It changes nothing in a request.",
	"B13": "A check of the agent's settings files. It changes nothing in a request.",
	"B14": "A one-time change to the agent's settings. Its effect is on requests the logs show already changed or not.",
	"C1":  "It changes the prompt cache lifetime. Its effect is on what the provider keeps cached, which a replay cannot observe.",
	"C3":  "It collapses identical requests sent at the same moment by parallel clients. A log holds one session's requests, one after another.",
	"C5":  "A spending limit stops requests rather than shrinking them, and a replay cannot know which the user would have allowed.",
	"C9":  "Agent settings that cap tool output. Claude Code applies them before the log records the output.",
	"C10": "Agent settings for when compaction runs. A replay cannot know what the compacted sessions would have contained.",
	"C11": "An agent setting that loads tool definitions on demand. Tool definitions are not in the logs.",
	"C16": "It changes what trove_run returns, a tool the agent chooses to call. A replay cannot know which commands the agent would have run through it.",
	"C17": "Not replayed yet: it needs each earlier version of a file kept between reads, which the replay does not provide. The Read results a log records could supply them, so this is a gap still to close.",
	"C18": "Not replayed yet: a log records a Grep or Glob result as the text the model was shown, while the hook acts on the tool's own response (a file list is an array of paths there). The replay would have to rebuild that shape, so this is a gap still to close.",
	"C20": "Not replayed yet: the replay could run it on the MCP results a log records (the text the model was shown), but adding a hook changes the replay's hand-checked policy comparisons, which must be worked out again first. A gap still to close.",
	"C23": "A press-Enter notice; what changes depends on whether the user rewinds and to which turn, which a replay cannot know.",
	"C24": "A press-Enter suggestion; what it saves depends on whether the user pastes /compact and on the summary Claude Code writes, which a replay cannot know.",
	"C25": "A press-Enter suggestion; whether the user clears instead of going on is their choice, which a replay cannot know.",
	"C26": "A press-Enter suggestion; whether the user switches, and how the cheaper model or lower effort does, a replay cannot know.",
	"C28": "A settings change written between sessions; the background requests it stops are made by Claude Code and are not in the logs.",
	"C29": "A default model chosen between sessions, in shadow only; a replay cannot judge the answers another model would give.",
	"C34": "A press-Enter settings change; the background requests it stops are made by Claude Code and are not in the logs.",
	"C14": "It sends extra requests to keep the cache warm. Its effect is on what the provider keeps cached, which a replay cannot observe.",
}

// hookReplay accumulates the hook and guard results of every session.
type hookReplay struct {
	cfg      config.Config
	salt     string // hashes working directories into repo keys; random per run and never output
	valuer   measure.UseValuer
	priced   bool
	sessions []replaySession
	calls    map[string]int
}

func newHookReplay() *hookReplay {
	h := &hookReplay{cfg: config.Default(), calls: map[string]int{}, salt: runSalt()}
	if tbl, err := pricing.Default(); err == nil {
		h.valuer, h.priced = measure.UseValuer{Prices: tbl}, true
	}
	return h
}

// overhead is a technique's declared overhead, per session and per use (zero per use when its estimate already
// nets it out).
func overhead(name string) (perSession, perUse int64) {
	o, ok := technique.OverheadOf(name)
	if !ok {
		return 0, 0
	}
	if o.Netted {
		return o.PerSession, 0
	}
	return o.PerSession, o.PerUse
}

// sharedKey names what a technique's per-session overhead pays for when other techniques rely on it too ("" when
// it is the technique's own).
func sharedKey(name string) string {
	o, _ := technique.OverheadOf(name)
	return o.Shared
}

// session replays one session's tool calls and turns. tasks are its tasks in time order (at least one).
func (h *hookReplay) session(index int, lg replayLog, tasks []taskSpan) {
	if len(tasks) == 0 {
		tasks = []taskSpan{{}}
	}
	var reqs []measure.ReplayRequest
	var greqs []hooks.ReplayRequest
	var last time.Time
	for _, t := range lg.turns {
		if t.usage == nil || t.at.IsZero() || !strings.HasPrefix(t.model, "claude-") {
			continue // no usage, no time, or a line Claude Code wrote itself
		}
		u := t.usage
		var w5, w1 int64
		if u.Split != nil {
			w5, w1 = u.Split.Eph5m, u.Split.Eph1h
		}
		reqs = append(reqs, measure.ReplayRequest{At: t.at, Model: t.model, Input: u.Input, CacheRead: u.CacheRead,
			Write5m: w5, Write1h: w1, WriteOther: max(0, u.CacheCreation-w5-w1), Output: u.Output, Compacted: t.compacted, CompactedAt: t.boundAt})
		greqs = append(greqs, hooks.ReplayRequest{At: t.at, Model: t.model, Input: u.Input, CacheRead: u.CacheRead,
			CacheCreation: u.CacheCreation, CacheWrite5m: w5, CacheWrite1h: w1})
		last = t.at
	}
	sort.SliceStable(reqs, func(i, j int) bool { return reqs[i].At.Before(reqs[j].At) })
	rs := replaySession{index: index, requests: len(reqs), hooks: map[string]replayHookSession{}, guards: map[string]replayGuardSession{},
		start: lg.start, signals: readSignals(lg.calls, policyRules.Thresholds), tasks: tasks, items: map[string][]itemTask{},
		shared: map[string][]itemTask{}}
	if lg.cwd != "" {
		rs.repo = features.RepoKey(lg.cwd, h.salt)
	}
	// reqFrom[k] is the first request of task k; the requests of a task are contiguous because both are in time order.
	reqFrom := make([]int, len(tasks)+1)
	for k := 1; k < len(tasks); k++ {
		reqFrom[k] = sort.Search(len(reqs), func(j int) bool { return !reqs[j].At.Before(tasks[k].start) })
	}
	reqFrom[len(tasks)] = len(reqs)

	st := hooks.NewReplayState()
	for _, name := range hooks.ReplayHooks {
		saved, cost := measure.NewReplayLedger(reqs), measure.NewReplayLedger(reqs)
		perSession, perUse := overhead(name)
		if perSession > 0 {
			cost.Fixed(perSession)
		}
		var hs replayHookSession
		perTask := newTaskLedgers(reqs, len(tasks))
		// The hook's own figure charges a shared cost in full, as if it were the only one on. The policy replay
		// pays a shared cost once per session, so its per-task copy is kept apart from the hook's own ledgers.
		key := sharedKey(name)
		if perSession > 0 && (key == "" || rs.shared[key] == nil) {
			fixed := perTask
			if key != "" {
				fixed = newTaskLedgers(reqs, len(tasks))
			}
			for k := range tasks {
				fixed.cost[k].FixedRange(reqFrom[k], reqFrom[k+1], perSession)
			}
			if key != "" {
				rs.shared[key] = fixed.tokens()
			}
		}
		for _, c := range lg.calls {
			res, err := hooks.ReplayEstimate(name, st, c)
			if err != nil {
				break // cannot happen for a name from ReplayHooks
			}
			h.calls[name]++
			if !res.Acted {
				continue
			}
			hs.uses++
			hs.bytes += res.Bytes
			hs.tokens += res.Tokens
			saved.Use(c.At, res.Tokens)
			k := taskAt(tasks, c.At)
			perTask.saved[k].Use(c.At, res.Tokens)
			if perUse > 0 {
				cost.Use(c.At, perUse)
				perTask.cost[k].Use(c.At, perUse)
			}
		}
		rs.items[name] = perTask.tokens()
		hs.carriedW, hs.carriedR = saved.Tokens()
		hs.saved, hs.overhead = h.value(saved, last), h.value(cost, last)
		rs.hooks[name] = hs
	}
	guardTask := map[string]*taskLedgers{}
	for _, name := range hooks.ReplayGuardNames {
		guardTask[name] = newTaskLedgers(reqs, len(tasks))
	}
	for _, tr := range hooks.ReplayGuards(h.cfg, greqs, lg.prompts, lg.compacts) {
		gs := rs.guards[tr.Guard]
		gs.triggers++
		gs.rebuildTokens += tr.RebuildTokens
		if _, perUse := overhead(tr.Guard); perUse > 0 {
			cost := measure.NewReplayLedger(reqs)
			cost.Use(tr.At, perUse)
			gs.overhead += h.value(cost, last)
			if tl := guardTask[tr.Guard]; tl != nil {
				tl.cost[taskAt(tasks, tr.At)].Use(tr.At, perUse)
			}
		}
		rs.guards[tr.Guard] = gs
	}
	for name, tl := range guardTask {
		rs.items[name] = tl.tokens()
	}
	h.sessions = append(h.sessions, rs)
}

// taskLedgers are one item's saved and paid tokens in one session, a ledger per task.
type taskLedgers struct {
	saved, cost []*measure.ReplayLedger
}

func newTaskLedgers(reqs []measure.ReplayRequest, n int) *taskLedgers {
	t := &taskLedgers{}
	for range n {
		t.saved = append(t.saved, measure.NewReplayLedger(reqs))
		t.cost = append(t.cost, measure.NewReplayLedger(reqs))
	}
	return t
}

func (t *taskLedgers) tokens() []itemTask {
	out := make([]itemTask, len(t.saved))
	for k := range t.saved {
		out[k] = itemTask{saved: t.saved[k].ByModel(), overhead: t.cost[k].ByModel()}
	}
	return out
}

func (h *hookReplay) value(l *measure.ReplayLedger, at time.Time) float64 {
	if !h.priced {
		return 0
	}
	v, _ := l.Value(h.valuer, at)
	return v
}

// finish writes the aggregates, the gaps and the limits into the summary, and hands it the per-session results.
func (h *hookReplay) finish(out *ReplaySummary) {
	metric := h.valuer.Metric()
	for _, name := range hooks.ReplayHooks {
		perSession, perUse := overhead(name)
		row := ReplayHook{Name: name, Mode: "shadow (estimate only)", Sized: !unsizedHooks[name], Calls: h.calls[name],
			OverheadPerSession: perSession, OverheadPerUse: perUse, Metric: metric}
		for _, s := range h.sessions {
			hs := s.hooks[name]
			row.Uses += hs.uses
			row.BytesKeptOut += hs.bytes
			row.EstTokensKeptOut += hs.tokens
			row.Saved += hs.saved
			row.Overhead += hs.overhead
			if hs.uses > 0 {
				row.Sessions++
			}
		}
		row.SavedCacheWriteTokens, row.SavedCacheReadTokens = h.carried(name)
		row.Saved, row.Overhead = round6(row.Saved), round6(row.Overhead)
		row.Net = round6(row.Saved - row.Overhead)
		out.Hooks = append(out.Hooks, row)
	}
	for _, name := range hooks.ReplayGuardNames {
		_, perUse := overhead(name)
		row := ReplayGuard{Name: name, Mode: "shadow (estimate only)", OverheadPerUse: perUse, Metric: metric}
		for _, s := range h.sessions {
			gs := s.guards[name]
			row.Triggers += gs.triggers
			row.EstRebuildTokens += gs.rebuildTokens
			row.OverheadTokens += int64(gs.triggers) * perUse
			row.Overhead += gs.overhead
		}
		row.Overhead = round6(row.Overhead)
		out.Guards = append(out.Guards, row)
	}
	out.NotReplayable = replayGaps()
	out.Limits = append(out.Limits,
		"Hooks and guards are replayed in shadow on the main thread's tool calls and turns; subagents' calls are left out.",
		"Each hook is replayed on its own, as if it were the only one on. Their figures overlap and do not add up.",
		"Fetch-backs are not seen: the logs do not show which shortened outputs the agent would have fetched back with trove_fetch_full, so hook values leave out that cost and are upper bounds.",
		"Behaviour change is not seen: the later turns are the ones the agent took without the hook. A denied read, a hint or a quieter command would have changed them.",
		"A Read is described by the text the log recorded, so a repeat read counts as unchanged when both reads returned the same text.",
		"hook_large_output and hook_quiet_commands act without a size estimate: only their uses and overhead are counted.",
		"A use is valued as one cache write and a cache read on every later request of its session, at API list prices for every session, subscription ones included. Declared overhead is charged the same way.",
		limitToolDefsPerHook,
		"Guards: the cold-resume guard's resume case and the plan-limit share are not in the logs, so only the idle case and the token threshold are used. A model switch is read from consecutive requests' models, which also change when Claude Code switches by itself.",
	)
	if !h.priced {
		out.Limits = append(out.Limits, "The price table could not be read, so values are zero; token figures stand.")
	}
	out.sessions = h.sessions
	out.Verdicts = decideReplay(h.sessions)
	out.Decision = decisionLine(out.Verdicts)
}

// carried is the saved tokens of a hook over every session, as cache writes and reads.
func (h *hookReplay) carried(name string) (writes, reads int64) {
	for _, s := range h.sessions {
		w, r := s.hooks[name].carriedW, s.hooks[name].carriedR
		writes += w
		reads += r
	}
	return writes, reads
}

// replayGaps lists the built or partly built T1 techniques the replay does not run, with the reason. Candidates and
// third-party tools are not listed: Trove has no code path for them to run.
func replayGaps() []ReplayGap {
	covered := map[string]bool{}
	for _, tg := range replayTargets {
		covered[tg.name] = true
	}
	for _, n := range hooks.ReplayHooks {
		covered[n] = true
	}
	for _, n := range hooks.ReplayGuardNames {
		covered[n] = true
	}
	var out []ReplayGap
	for _, t := range technique.All() {
		if t.Tier != technique.T1 || !replayRunnable(t) {
			continue
		}
		var names []string
		replayed := false
		for _, n := range t.Names {
			if covered[n] {
				replayed = true
				continue
			}
			if _, tier, ok := technique.ClassOf(n); ok && tier != technique.T1 {
				continue // a name filed under this entry that belongs to another tier
			}
			names = append(names, n)
		}
		if replayed || len(names) == 0 {
			continue
		}
		out = append(out, ReplayGap{ID: t.ID, Names: names, Reason: replayGapReasons[t.ID]})
	}
	return out
}

// replayRunnable is true for a technique Trove has code for: built or partly built.
func replayRunnable(t technique.Technique) bool {
	return t.Status == technique.StatusBuilt || t.Status == technique.StatusPartial
}

func round6(x float64) float64 { return math.Round(x*1e6) / 1e6 }
