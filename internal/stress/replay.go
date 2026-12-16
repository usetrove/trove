package stress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/optimize"
)

// Replay reads Claude Code session logs (JSONL) and runs the engine on requests rebuilt from them. Privacy
// rules for this file (PRINCIPLES.md rules 1, 7 and 12):
//
//   - Files are opened read-only and read as a stream. Nothing is written, not to the scratch folder, not to
//     the report, not to git.
//   - Rebuilt requests exist only in memory, for one engine call each.
//   - The result is aggregates: counts and byte totals per optimizer. It holds no message text, no file path,
//     no session identifier. Session keys are derived from paths in memory and never leave the function.
//   - Errors name no path and no content. A log that cannot be read is counted, not described.
//
// The engine is run with noise normalization and duplicate collapsing on, the
// trimmer in shadow (it estimates and never changes the request). Every figure is an estimate.
//
// The hook optimizers are replayed on the tool calls of each session's main thread through hooks.ReplayEstimate,
// in shadow and in memory, and each use is valued the way measure.UseValuer values a recorded one. The rebuild
// guards' triggers are counted with hooks.ReplayGuards. Per-session results are kept in memory only, under a
// session index, never a key or a path, and are never marshalled.

// replayMaxBody is the gateway's own limit: larger requests are not optimized and are counted as too big.
const replayMaxBody = optimize.MaxBody

// ReplaySummary is the aggregate of one replay. Labeled estimated.
type ReplaySummary struct {
	Label           string            `json:"label"` // always "estimated"
	LogFiles        int               `json:"log_files"`
	FilesUnreadable int               `json:"log_files_unreadable"`
	Sessions        int               `json:"sessions"`
	Turns           int               `json:"assistant_turns"`
	PerSession      int               `json:"requests_sampled_per_session"`
	Optimizers      []ReplayOptimizer `json:"optimizers"`
	Limits          []string          `json:"limits"`
	// Hooks, Guards and NotReplayable cover the rest of the T1 techniques.
	Hooks         []ReplayHook  `json:"hooks,omitempty"`
	Guards        []ReplayGuard `json:"guards,omitempty"`
	NotReplayable []ReplayGap   `json:"not_replayable,omitempty"`
	// Verdicts and Decision say, per hook, whether it paid for itself on these logs (see decideReplay).
	Verdicts []ReplayVerdict `json:"verdicts,omitempty"`
	Decision string          `json:"decision,omitempty"`

	// sessions is one entry per replayed session, by index. It is for comparing policies in memory and is never
	// marshalled (unexported); it holds no key, path or text.
	sessions []replaySession
}

// ReplayHook is one hook optimizer's totals over every replayed tool call, in shadow, and what its uses were worth
// over the rest of their sessions (estimated). Saved, Overhead and Net are in Metric.
type ReplayHook struct {
	Name string `json:"name"`
	Mode string `json:"mode"` // always "shadow (estimate only)"
	// Sized is false for a hook that acts without an estimate of what it keeps out (a hint, a quieter command):
	// only its uses and overhead are counted.
	Sized            bool  `json:"sized"`
	Calls            int   `json:"tool_calls_seen"`
	Uses             int   `json:"uses"`
	Sessions         int   `json:"sessions_with_uses"`
	BytesKeptOut     int64 `json:"bytes_kept_out"`
	EstTokensKeptOut int64 `json:"est_tokens_kept_out"`
	// The kept-out tokens followed over the rest of the session: one cache write, then a read per later request.
	SavedCacheWriteTokens int64 `json:"saved_cache_write_tokens"`
	SavedCacheReadTokens  int64 `json:"saved_cache_read_tokens"`
	// The technique registry's declared overhead, charged the same way.
	OverheadPerSession int64   `json:"overhead_tokens_per_session"`
	OverheadPerUse     int64   `json:"overhead_tokens_per_use"`
	Metric             string  `json:"metric"`
	Saved              float64 `json:"saved"`
	Overhead           float64 `json:"overhead"`
	Net                float64 `json:"net"`
}

// ReplayGuard is one rebuild guard's triggers. A guard changes no request, so it removes nothing: the figure is
// the cache rebuild it would have flagged (estimated), and the cost of its own text.
type ReplayGuard struct {
	Name             string `json:"name"`
	Mode             string `json:"mode"` // always "shadow (estimate only)"
	Triggers         int    `json:"triggers"`
	EstRebuildTokens int64  `json:"est_rebuild_tokens_flagged"`
	OverheadPerUse   int64  `json:"overhead_tokens_per_use"`
	// OverheadTokens is the declared text charged, once per trigger. Overhead is what it was worth over the rest of
	// the session: zero for text a compaction then summarised away.
	OverheadTokens int64   `json:"overhead_tokens_charged"`
	Metric         string  `json:"metric"`
	Overhead       float64 `json:"overhead"`
}

// ReplayGap is a T1 technique the replay cannot run, and why.
type ReplayGap struct {
	ID     string   `json:"id"`
	Names  []string `json:"names"`
	Reason string   `json:"reason"`
}

// replaySession is one session's results, in memory only.
type replaySession struct {
	index    int
	requests int
	hooks    map[string]replayHookSession
	guards   map[string]replayGuardSession

	// For the policy replay (policy.go). repo is the session's working directory hashed under the run's salt ("" when
	// the log has none); signals are what the switching rules read; items holds, per hook and guard, the tokens each
	// task saved and paid, in tasks order.
	start   time.Time
	repo    string
	signals sessionSignals
	tasks   []taskSpan
	items   map[string][]itemTask
	// shared holds, per shared overhead (technique.Overhead.Shared), the tokens it costs each task when any item
	// that relies on it is on. Those items' own entries in items leave it out.
	shared map[string][]itemTask
}

// itemTask is what one item saved and paid in one task, as cache writes and reads by model (estimated).
type itemTask struct {
	saved, overhead tokTable
}

type replayHookSession struct {
	uses               int
	bytes, tokens      int64
	carriedW, carriedR int64 // the kept-out tokens over the rest of the session, as cache writes and reads
	saved, overhead    float64
}

type replayGuardSession struct {
	triggers      int
	rebuildTokens int64
	overhead      float64
}

// ReplayOptimizer is one optimizer's totals over the replayed requests.
type ReplayOptimizer struct {
	Name             string  `json:"name"`
	Mode             string  `json:"mode"` // "on" or "shadow (estimate only)"
	Requests         int     `json:"requests"`
	Changed          int     `json:"changed"`
	Failures         int     `json:"failures"`
	Skipped          int     `json:"skipped"`
	TooBig           int     `json:"too_big"`
	BytesBefore      int64   `json:"bytes_before"`
	BytesRemoved     int64   `json:"bytes_removed"`
	BytesRemovedPct  float64 `json:"bytes_removed_pct"`
	EstTokensRemoved int64   `json:"est_tokens_removed"`
}

// replayTarget is one optimizer state the replay measures.
type replayTarget struct {
	name  string
	state string
}

var replayTargets = []replayTarget{
	{"noise_normalizer", config.StateOn},
	{"duplicate_result_collapser", config.StateOn},
	{config.OptimizerResultCompactor, config.StateOn},
	{config.OptimizerJSONTables, config.StateOn},
	{"output_trimmer", config.StateShadow},
}

// replayLogs replays every session log under dir. perSession requests are sampled evenly from each session for
// the gateway optimizers; 0 skips them (the policy replay only needs the hooks and guards).
func replayLogs(dir string, perSession int) (ReplaySummary, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return ReplaySummary{}, fmt.Errorf("the replay folder could not be read: %v. Check the path you passed to --replay-dir", err)
	}
	if !st.IsDir() {
		return ReplaySummary{}, fmt.Errorf("--replay-dir must be a folder of session logs, not a single file")
	}
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)

	engines := map[string]*optimize.Engine{}
	sums := make([]ReplayOptimizer, len(replayTargets))
	for i, tg := range replayTargets {
		engines[tg.name] = replayEngine(tg.name, tg.state)
		mode := "on"
		if tg.state == config.StateShadow {
			mode = "shadow (estimate only)"
		}
		sums[i] = ReplayOptimizer{Name: tg.name, Mode: mode}
	}

	out := ReplaySummary{Label: "estimated", LogFiles: len(files), PerSession: perSession, Limits: []string{
		"The logs do not contain the system prompt or tool definitions, so requests are smaller than the real ones.",
		"Requests are sampled evenly within each session, not all used.",
		"Token figures are the engine's estimates (3.5 bytes per token), not provider counts.",
	}}
	hr := newHookReplay()
	for _, p := range files {
		lg, err := readReplayLog(p)
		if err != nil {
			out.FilesUnreadable++
		}
		turns := lg.turns
		if len(turns) == 0 {
			continue
		}
		hr.session(out.Sessions, lg, replayTasks(p, lg.cwd))
		out.Sessions++
		out.Turns += len(turns)
		sessKey := shortHash(p)
		for _, idx := range pickEven(len(turns), perSession) {
			t := turns[idx]
			if len(t.before) == 0 {
				continue
			}
			model := t.model
			if model == "" {
				model = "claude-sonnet-5-5"
			}
			body, err := json.Marshal(map[string]any{"model": model, "max_tokens": 1024, "messages": t.before})
			if err != nil {
				continue // cannot happen for values read from valid JSON; counted nowhere because it is not a request
			}
			for i, tg := range replayTargets {
				tally(&sums[i], engines[tg.name], tg, body, fmt.Sprintf("%s#%d", sessKey, idx))
			}
		}
	}
	for i := range sums {
		if sums[i].BytesBefore > 0 {
			sums[i].BytesRemovedPct = round2(100 * float64(sums[i].BytesRemoved) / float64(sums[i].BytesBefore))
		}
	}
	out.Optimizers = sums
	hr.finish(&out)
	return out, nil
}

// tally runs one request through one optimizer's engine and adds the result to the totals.
func tally(s *ReplayOptimizer, eng *optimize.Engine, tg replayTarget, body []byte, key string) {
	if len(body) > replayMaxBody {
		s.TooBig++ // the gateway would not optimize a request this large either
		return
	}
	s.Requests++
	s.BytesBefore += int64(len(body))
	res := eng.TransformRequest(context.Background(), optimize.RequestIn{
		Provider: "anthropic", Path: "/v1/messages", Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
	}, optimize.Session{Key: key, Agent: "claude_code"})
	if len(res.Failures) > 0 {
		s.Failures++
	}
	if res.Skipped != "" {
		s.Skipped++
	}
	if res.Changed {
		s.Changed++
	}
	for _, a := range res.Applied {
		if a.Name == tg.name {
			s.EstTokensRemoved += a.TokensRemoved
			if tg.state == config.StateShadow {
				s.BytesRemoved += int64(a.BytesRemoved)
			}
		}
	}
	if tg.state == config.StateOn && res.Changed {
		s.BytesRemoved += int64(len(body) - len(res.Body))
	}
}

// replayEngine returns an engine with exactly one optimizer in the given state.
func replayEngine(name, state string) *optimize.Engine {
	cfg := config.Default()
	cfg.Optimizers = map[string]string{}
	for _, n := range optimize.PipelineNames {
		cfg.Optimizers[n] = config.StateOff
	}
	cfg.Optimizers[name] = state
	cfg.Optimize.BudgetMS = 5000
	return optimize.New(optimize.Options{Config: cfg, Getenv: func(string) string { return "" }})
}

// replayEntry is the subset of a Claude Code log line the replay needs.
type replayEntry struct {
	Type        string          `json:"type"`
	RequestID   string          `json:"requestId"`
	IsSidechain bool            `json:"isSidechain"`
	Timestamp   string          `json:"timestamp"`
	Subtype     string          `json:"subtype"`
	Cwd         string          `json:"cwd"`
	Message     json.RawMessage `json:"message"`
	// compactMetadata.trigger ("manual" or "auto") is observed on compact_boundary lines, not documented.
	CompactMetadata *struct {
		Trigger string `json:"trigger"`
	} `json:"compactMetadata"`
}

type replayMessage struct {
	Role    string          `json:"role"`
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
	Usage   *replayUsage    `json:"usage"`
}

type replayUsage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	Split         *struct {
		Eph5m int64 `json:"ephemeral_5m_input_tokens"`
		Eph1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

// replayBlock is a content block: a tool_use in an assistant message, a tool_result in a user message.
type replayBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// replayTurn is one assistant response and the messages the agent had sent before it.
type replayTurn struct {
	before    []json.RawMessage
	model     string
	at        time.Time
	usage     *replayUsage // the last line's: a request's usage only grows while it streams
	compacted bool         // the first request after a compaction boundary
	boundAt   time.Time    // that boundary's time, when the log has one
}

// replayLog is what one session log holds for the replay, in memory only.
type replayLog struct {
	// cwd is the session's working directory, held only until the replay hashes it into a repo key; start is its
	// first timestamp. Neither leaves memory.
	cwd      string
	start    time.Time
	turns    []replayTurn
	calls    []hooks.ReplayCall // main-thread tool calls paired with their results, in order
	prompts  []time.Time        // typed prompts
	compacts []time.Time        // manual compactions
}

// readReplayLog rebuilds the request for every assistant turn in one log, streaming line by line, and pairs each
// tool call with its result.
func readReplayLog(path string) (replayLog, error) {
	var lg replayLog
	f, err := os.Open(path) //nolint:gosec // the user's own logs, opened read-only and streamed
	if err != nil {
		return lg, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 1<<20)

	var history []json.RawMessage
	var cur *replayTurn
	var curID string
	compacted := false
	var boundAt time.Time
	pending := map[string]replayBlock{} // tool_use by id, until its result arrives
	prompts := 0
	flush := func() {
		if cur != nil {
			lg.turns = append(lg.turns, *cur)
		}
		cur, curID = nil, ""
	}
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e replayEntry
			if json.Unmarshal(line, &e) == nil && !e.IsSidechain {
				at, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
				if lg.cwd == "" {
					lg.cwd = e.Cwd
				}
				if !at.IsZero() && (lg.start.IsZero() || at.Before(lg.start)) {
					lg.start = at
				}
				if e.Type == "system" && e.Subtype == "compact_boundary" {
					compacted, boundAt = true, at
					if e.CompactMetadata != nil && e.CompactMetadata.Trigger == "manual" && !at.IsZero() {
						lg.compacts = append(lg.compacts, at)
					}
				}
				var m replayMessage
				if len(e.Message) > 0 && json.Unmarshal(e.Message, &m) == nil && (e.Type == "user" || e.Type == "assistant") {
					if e.Type == "assistant" && e.RequestID != "" {
						if curID != e.RequestID {
							flush()
							curID = e.RequestID
							cur = &replayTurn{before: append([]json.RawMessage(nil), history...), model: m.Model, at: at, compacted: compacted}
							if compacted {
								cur.boundAt = boundAt
							}
							compacted, boundAt = false, time.Time{}
						}
						if m.Usage != nil {
							cur.usage = m.Usage
						}
						for _, b := range contentBlocks(m.Content) {
							if b.Type == "tool_use" && b.ID != "" && b.Name != "" {
								pending[b.ID] = b
							}
						}
						// Streamed chunks of one response share a request id; they are not new history.
						continue
					}
					flush()
					if e.Type == "user" {
						if hooks.TypedPromptLine(line) {
							prompts++
							if !at.IsZero() {
								lg.prompts = append(lg.prompts, at)
							}
						}
						for _, b := range contentBlocks(m.Content) {
							use, ok := pending[b.ToolUseID]
							if b.Type != "tool_result" || !ok {
								continue
							}
							delete(pending, b.ToolUseID)
							out := toolResultText(b.Content)
							if use.Name == "Read" {
								out = stripLineNumbers(out)
							}
							lg.calls = append(lg.calls, hooks.ReplayCall{Tool: use.Name, Input: use.Input, Output: out,
								IsError: b.IsError, At: at, Prompts: prompts})
						}
					}
					if m.Role == "" {
						m.Role = e.Type
					}
					if len(m.Content) > 0 && string(m.Content) != "null" {
						b, _ := json.Marshal(map[string]any{"role": m.Role, "content": json.RawMessage(m.Content)})
						history = append(history, b)
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			flush()
			return lg, err
		}
	}
	flush()
	return lg, nil
}

// contentBlocks reads a message's content as blocks; a plain string has none.
func contentBlocks(raw json.RawMessage) []replayBlock {
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var bs []replayBlock
	_ = json.Unmarshal(raw, &bs)
	return bs
}

// toolResultText is a tool_result's text: a string, or its text blocks joined.
func toolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []string
	var bs []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &bs) == nil {
		for _, b := range bs {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// readLineNo matches the line number Claude Code puts before each line of a Read result ("    12→" or "    12\t").
var readLineNo = regexp.MustCompile(`^ *\d+(→|\t)`)

// stripLineNumbers turns a Read result back into the file's text, which is what the hooks see, when every line
// carries a number. Anything else is left as it is.
func stripLineNumbers(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l == "" && i == len(lines)-1 {
			continue
		}
		m := readLineNo.FindString(l)
		if m == "" {
			return s
		}
		lines[i] = l[len(m):]
	}
	return strings.Join(lines, "\n")
}

// pickEven returns up to n indices, evenly spaced over [0, total).
func pickEven(total, n int) []int {
	if total <= n {
		out := make([]int, total)
		for i := range out {
			out[i] = i
		}
		return out
	}
	out := make([]int, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, i*total/n)
	}
	return out
}

// shortHash identifies a path for session grouping. It is used in memory only.
func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}
