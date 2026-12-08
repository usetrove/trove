package stress

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/technique"
)

// canary is planted in message text and tool output. It must never appear in anything the replay returns, and
// the logs themselves must be left byte for byte as they were.
const canary = "TROVE_CANARY_REPLAY_7f3a9c"

// writeFixtureLog writes one synthetic Claude Code session log: user prompts, streamed assistant responses and
// a long tool result of test-runner-like lines, which is what the trimmer acts on.
func writeFixtureLog(t *testing.T, dir, name string, turns int) string {
	t.Helper()
	var b bytes.Buffer
	enc := func(v any) {
		line, _ := json.Marshal(v)
		b.Write(line)
		b.WriteByte('\n')
	}
	enc(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": "keep the tests green " + canary}})
	for i := 0; i < turns; i++ {
		rid := "req_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		enc(map[string]any{"type": "assistant", "requestId": rid, "message": map[string]any{"role": "assistant",
			"model": "claude-sonnet-5-5", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_" + rid,
				"name": "Bash", "input": map[string]any{"command": "go test ./..."}}}}})
		var out strings.Builder
		for l := 0; l < 200; l++ {
			out.WriteString("ok   pkg" + string(rune('a'+l%9)) + "  0.0" + string(rune('0'+l%9)) + "s " + canary + "\n")
		}
		enc(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_" + rid, "content": out.String()}}}})
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReplayOutputIsAggregatesOnly(t *testing.T) {
	logs := t.TempDir()
	writeFixtureLog(t, logs, "session-one.jsonl", 6)
	writeFixtureLog(t, logs, "session-two.jsonl", 4)
	writeHookFixtureLog(t, logs, "session-hooks.jsonl") // the hook and guard paths: paths, file text, prompts
	if err := os.WriteFile(filepath.Join(logs, "broken.jsonl"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	before := snapshotFiles(t, logs)
	sum, err := replayLogs(logs, 8)
	if err != nil {
		t.Fatal(err)
	}
	after := snapshotFiles(t, logs)
	if !equalSnapshots(before, after) {
		t.Fatal("replay changed a log file")
	}

	b, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	// The per-session results are never marshalled; they are checked as they sit in memory too.
	for _, out := range []string{string(b), fmt.Sprintf("%+v", sum.sessions)} {
		if strings.Contains(out, canary) {
			t.Fatal("replay output contains message or tool text")
		}
		if strings.Contains(out, logs) || strings.Contains(out, "session-one") || strings.Contains(out, "session-hooks") {
			t.Fatal("replay output contains a path or file name")
		}
	}
	if sum.LogFiles != 4 || sum.Sessions != 3 || sum.Turns != 20 {
		t.Fatalf("counts: files=%d sessions=%d turns=%d, want 4, 3, 20", sum.LogFiles, sum.Sessions, sum.Turns)
	}
	if len(sum.sessions) != sum.Sessions {
		t.Fatalf("per-session results: %d, want %d", len(sum.sessions), sum.Sessions)
	}
	if pv := hookRow(t, sum, config.OptimizerHookOutputPreview); pv.Uses == 0 {
		t.Fatal("the hook paths did not run in this test")
	}
	// A line that is not JSON is skipped, not fatal: the broken file is read, yields no turns, and is not an
	// I/O failure. Unreadable means the file could not be opened or streamed.
	if sum.FilesUnreadable != 0 {
		t.Fatalf("unreadable files = %d, want 0; a malformed line is skipped, not an I/O failure", sum.FilesUnreadable)
	}
	if sum.Label != "estimated" {
		t.Fatalf("label = %q, want estimated", sum.Label)
	}
	if len(sum.Optimizers) != len(replayTargets) {
		t.Fatalf("optimizers = %d, want %d", len(sum.Optimizers), len(replayTargets))
	}
}

// The replay must not leave anything in the scratch folder either: it has no reason to, and a stray file
// would be a leak path.
func TestReplayWritesNothingToScratch(t *testing.T) {
	scratch, err := scratchDir()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	logs := t.TempDir()
	writeFixtureLog(t, logs, "s.jsonl", 3)
	writeHookFixtureLog(t, logs, "h.jsonl")
	if _, err := replayLogs(logs, 4); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(scratch)
	if len(entries) != 0 {
		t.Fatalf("scratch folder has %d entries after replay", len(entries))
	}
}

func TestReplayRejectsAFileAndAMissingFolder(t *testing.T) {
	logs := t.TempDir()
	p := writeFixtureLog(t, logs, "one.jsonl", 1)
	if _, err := replayLogs(p, 2); err == nil {
		t.Fatal("a single file was accepted as a folder")
	}
	if _, err := replayLogs(filepath.Join(logs, "nope"), 2); err == nil {
		t.Fatal("a missing folder was accepted")
	}
}

type fileSnap struct {
	size int64
	data string
}

func snapshotFiles(t *testing.T, dir string) map[string]fileSnap {
	t.Helper()
	out := map[string]fileSnap{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, _ := e.Info()
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out[e.Name()] = fileSnap{size: info.Size(), data: string(b)}
	}
	return out
}

func equalSnapshots(a, b map[string]fileSnap) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// writeHookFixtureLog writes a session log with timestamps and usage, shaped so every replayed hook and guard has
// something to do:
//   - one huge test-runner output with colour codes (hook_output_preview, output_trimmer, noise_normalizer)
//   - the same output twice (hook_output_dedup)
//   - an unchanged file read twice (hook_repeat_read)
//   - a known-noisy command (hook_large_output) and one with a quiet flag to add (hook_quiet_commands)
//   - an unlimited Read of a large Go file (hook_read_limit, hook_read_outline)
//   - a switch to another model while the cache is warm (hook_model_switch)
//   - a manual /compact, then a typed prompt, after a 61-minute idle gap on a large context (hook_cold_compact,
//     hook_cold_resume)
//
// The canary is in the prompts, the outputs, the files' text and the files' paths.
func writeHookFixtureLog(t *testing.T, dir, name string) (path string, fileText string) {
	t.Helper()
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	var b bytes.Buffer
	enc := func(v map[string]any, at time.Duration) {
		v["timestamp"] = t0.Add(at).Format(time.RFC3339Nano)
		line, _ := json.Marshal(v)
		b.Write(line)
		b.WriteByte('\n')
	}
	usage := func(input, read, write int64) map[string]any {
		return map[string]any{"input_tokens": input, "output_tokens": 200, "cache_read_input_tokens": read, "cache_creation_input_tokens": write}
	}
	n := 0
	call := func(at time.Duration, tool string, input map[string]any, out string, u map[string]any) {
		n++
		id := fmt.Sprintf("toolu_%d", n)
		enc(map[string]any{"type": "assistant", "requestId": fmt.Sprintf("req_%d", n), "message": map[string]any{"role": "assistant",
			"model": "claude-sonnet-5-5", "usage": u, "content": []any{map[string]any{"type": "tool_use", "id": id, "name": tool, "input": input}}}}, at)
		enc(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "content": out}}}}, at+5*time.Second)
	}
	var huge strings.Builder
	for l := 0; l < 300; l++ {
		fmt.Fprintf(&huge, "ok  \texample.com/work/pkg%03d\t0.%02ds %s\x1b[0m\n", l, l%100, canary)
	}
	var status strings.Builder
	for l := 0; l < 20; l++ {
		fmt.Fprintf(&status, "\tmodified:   internal/pkg%02d/file.go %s\n", l, canary)
	}
	var file, numbered strings.Builder
	for l := 1; l <= 30; l++ {
		line := fmt.Sprintf("var v%02d = %q", l, canary)
		file.WriteString(line + "\n")
		fmt.Fprintf(&numbered, "%6d→%s\n", l, line)
	}
	readPath := "/work/" + canary + "/main.go"
	var big, bigNumbered strings.Builder
	big.WriteString("package main\n")
	for f := 0; big.Len() < 50000; f++ {
		fmt.Fprintf(&big, "\n// f%03d returns its name.\nfunc f%03d() string {\n\treturn %q\n}\n", f, f, canary)
	}
	for i, line := range strings.Split(strings.TrimSuffix(big.String(), "\n"), "\n") {
		fmt.Fprintf(&bigNumbered, "%6d→%s\n", i+1, line)
	}
	bigPath := "/work/" + canary + "/big.go"

	enc(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "fix the build " + canary}}, 0)
	call(5*time.Second, "Bash", map[string]any{"command": "go test -count=1 ./internal/..."}, huge.String(), usage(2000, 0, 180000))
	call(30*time.Second, "Bash", map[string]any{"command": "git status"}, status.String(), usage(100, 182000, 500))
	call(40*time.Second, "Bash", map[string]any{"command": "git status"}, status.String(), usage(100, 182500, 500))
	call(50*time.Second, "Read", map[string]any{"file_path": readPath}, numbered.String(), usage(100, 183000, 500))
	call(60*time.Second, "Read", map[string]any{"file_path": readPath}, numbered.String(), usage(100, 183500, 500))
	call(70*time.Second, "Bash", map[string]any{"command": "go test ./..."}, "ok  \tpkg\t0.1s "+canary+"\n", usage(100, 184000, 500))
	call(80*time.Second, "Bash", map[string]any{"command": "pip install requests"}, "Successfully installed requests "+canary+"\n", usage(100, 184500, 500))
	call(90*time.Second, "Read", map[string]any{"file_path": bigPath}, bigNumbered.String(), usage(100, 185000, 500))
	// The user switches model while the cache is warm: the new model's cache is written from scratch.
	enc(map[string]any{"type": "assistant", "requestId": "req_done", "message": map[string]any{"role": "assistant",
		"model": "claude-opus-5-5", "usage": usage(50, 0, 200000), "content": []any{map[string]any{"type": "text", "text": "done " + canary}}}}, 100*time.Second)
	// 61 minutes later, past the one-hour default cache lifetime: a manual /compact, then a typed prompt.
	enc(map[string]any{"type": "system", "subtype": "compact_boundary", "compactMetadata": map[string]any{"trigger": "manual", "preTokens": 200050}}, 100*time.Second+61*time.Minute)
	enc(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "carry on " + canary}}, 100*time.Second+62*time.Minute)
	enc(map[string]any{"type": "assistant", "requestId": "req_after", "message": map[string]any{"role": "assistant",
		"model": "claude-opus-5-5", "usage": usage(100, 0, 20000), "content": []any{map[string]any{"type": "text", "text": "ok"}}}}, 100*time.Second+63*time.Minute)

	path = filepath.Join(dir, name)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, file.String()
}

func hookRow(t *testing.T, sum ReplaySummary, name string) ReplayHook {
	t.Helper()
	for _, h := range sum.Hooks {
		if h.Name == name {
			return h
		}
	}
	t.Fatalf("no hook row for %s", name)
	return ReplayHook{}
}

func guardRow(t *testing.T, sum ReplaySummary, name string) ReplayGuard {
	t.Helper()
	for _, g := range sum.Guards {
		if g.Name == name {
			return g
		}
	}
	t.Fatalf("no guard row for %s", name)
	return ReplayGuard{}
}

func TestReplayHooksAndGuards(t *testing.T) {
	logs := t.TempDir()
	_, fileText := writeHookFixtureLog(t, logs, "hooks.jsonl")
	before := snapshotFiles(t, logs)
	sum, err := replayLogs(logs, 8)
	if err != nil {
		t.Fatal(err)
	}
	if !equalSnapshots(before, snapshotFiles(t, logs)) {
		t.Fatal("replay changed a log file")
	}

	// Every hook and guard has a row, in order, whether or not it acted.
	wantHooks := []string{config.OptimizerHookRepeatRead, config.OptimizerHookReadLimit, config.OptimizerHookLargeOutput,
		config.OptimizerHookQuietCommands, config.OptimizerNoiseNormalizer, config.OptimizerOutputTrimmer,
		config.OptimizerHookOutputDedup, config.OptimizerHookReadOutline, config.OptimizerHookOutputPreview}
	wantGuards := []string{config.OptimizerHookColdResume, config.OptimizerHookModelSwitch, config.OptimizerHookColdCompact}
	if len(sum.Hooks) != len(wantHooks) || len(sum.Guards) != len(wantGuards) {
		t.Fatalf("rows: %d hooks, %d guards; want %d and %d", len(sum.Hooks), len(sum.Guards), len(wantHooks), len(wantGuards))
	}
	for i, n := range wantHooks {
		if sum.Hooks[i].Name != n {
			t.Fatalf("hook row %d is %s, want %s", i, sum.Hooks[i].Name, n)
		}
	}
	for i, n := range wantGuards {
		if sum.Guards[i].Name != n {
			t.Fatalf("guard row %d is %s, want %s", i, sum.Guards[i].Name, n)
		}
	}

	// Every hook acts on the fixture, and its declared overhead is reported and charged: per session on every
	// request, per use on each use, except where the hook's own estimate already nets the per-use text out.
	for _, h := range sum.Hooks {
		if h.Calls != 8 || h.Uses == 0 {
			t.Fatalf("%s: saw %d calls, used %d times; want 8 calls and at least one use", h.Name, h.Calls, h.Uses)
		}
		if h.Mode != "shadow (estimate only)" || h.Metric == "" {
			t.Fatalf("%s: mode %q metric %q", h.Name, h.Mode, h.Metric)
		}
		o, ok := technique.OverheadOf(h.Name)
		if !ok {
			t.Fatalf("%s has no declared overhead", h.Name)
		}
		wantUse := o.PerUse
		if o.Netted {
			wantUse = 0
		}
		if h.OverheadPerSession != o.PerSession || h.OverheadPerUse != wantUse {
			t.Fatalf("%s: overhead %d/session %d/use, want %d and %d", h.Name, h.OverheadPerSession, h.OverheadPerUse, o.PerSession, wantUse)
		}
		if charged := o.PerSession > 0 || wantUse > 0; charged != (h.Overhead > 0) {
			t.Fatalf("%s: overhead value %v, declared %d/session %d/use", h.Name, h.Overhead, o.PerSession, wantUse)
		}
		if h.Net != round6(h.Saved-h.Overhead) {
			t.Fatalf("%s: net %v is not saved %v less overhead %v", h.Name, h.Net, h.Saved, h.Overhead)
		}
		if h.Sized != (h.BytesKeptOut > 0) || h.Sized != (h.Saved > 0) {
			t.Fatalf("%s: sized=%v but kept out %d bytes, saved %v", h.Name, h.Sized, h.BytesKeptOut, h.Saved)
		}
	}

	pv := hookRow(t, sum, config.OptimizerHookOutputPreview)
	if pv.Uses != 1 {
		t.Fatalf("preview: %d uses, want 1 on the huge output", pv.Uses)
	}
	// Kept out at the first tool result. The next request writes it to the cache and the six after read it; the
	// request on the new model writes it again (its cache is cold); the request after the compaction drops it.
	if pv.SavedCacheWriteTokens != 2*pv.EstTokensKeptOut || pv.SavedCacheReadTokens != 6*pv.EstTokensKeptOut {
		t.Fatalf("preview carried: writes=%d reads=%d, kept=%d; want two writes and six reads",
			pv.SavedCacheWriteTokens, pv.SavedCacheReadTokens, pv.EstTokensKeptOut)
	}
	if dd := hookRow(t, sum, config.OptimizerHookOutputDedup); dd.Uses != 1 {
		t.Fatalf("dedup: %d uses, want the second identical output collapsed", dd.Uses)
	}
	if rr := hookRow(t, sum, config.OptimizerHookRepeatRead); rr.Uses != 1 || rr.BytesKeptOut != int64(len(fileText)) {
		t.Fatalf("repeat_read: uses=%d bytes=%d, want 1 use of %d bytes (the file's text, line numbers removed)", rr.Uses, rr.BytesKeptOut, len(fileText))
	}
	for _, n := range []string{config.OptimizerHookReadLimit, config.OptimizerHookReadOutline, config.OptimizerHookLargeOutput, config.OptimizerHookQuietCommands} {
		if h := hookRow(t, sum, n); h.Uses != 1 {
			t.Fatalf("%s: %d uses, want 1", n, h.Uses)
		}
	}

	// Each guard triggers once and is charged its declared per-use text. The cold-compact guard's text comes before
	// the compaction it would have stopped, which then summarised it away, so it is worth nothing over the session;
	// the cold-resume warning comes on the prompt after the compaction and is carried from there.
	wantRebuild := map[string]int64{
		config.OptimizerHookModelSwitch: 100 + 185000 + 500, // the context before the switch
		config.OptimizerHookColdCompact: 50 + 200000,        // the context before the gap
		config.OptimizerHookColdResume:  50 + 200000,
	}
	for _, g := range sum.Guards {
		o, _ := technique.OverheadOf(g.Name)
		if g.Triggers != 1 || g.EstRebuildTokens != wantRebuild[g.Name] {
			t.Fatalf("%s: triggers=%d rebuild=%d, want 1 and %d", g.Name, g.Triggers, g.EstRebuildTokens, wantRebuild[g.Name])
		}
		if g.OverheadPerUse != o.PerUse || o.PerUse <= 0 || g.OverheadTokens != o.PerUse {
			t.Fatalf("%s: overhead %d/use, %d charged; declared %d", g.Name, g.OverheadPerUse, g.OverheadTokens, o.PerUse)
		}
		if worth := g.Name != config.OptimizerHookColdCompact; worth != (g.Overhead > 0) {
			t.Fatalf("%s: overhead valued %v", g.Name, g.Overhead)
		}
	}

	if len(sum.sessions) != 1 || sum.sessions[0].index != 0 || sum.sessions[0].requests != 10 {
		t.Fatalf("per-session results: %+v", sum.sessions)
	}
	if s := sum.sessions[0]; s.hooks[config.OptimizerHookRepeatRead].uses != 1 || s.guards[config.OptimizerHookColdResume].triggers != 1 {
		t.Fatalf("per-session results do not match the aggregate: %+v", s)
	}
	limits := strings.Join(sum.Limits, " ")
	for _, want := range []string{"Fetch-backs are not seen", "Behaviour change is not seen"} {
		if !strings.Contains(limits, want) {
			t.Fatalf("limits do not say %q", want)
		}
	}
}

// A hook the replay cannot run is refused, not estimated, and a T1 technique the replay does not run is listed
// with its reason.
func TestReplayReportsWhatItCannotRun(t *testing.T) {
	_, err := hooks.ReplayEstimate(config.OptimizerHookWriteToEdit, hooks.NewReplayState(), hooks.ReplayCall{Tool: "Write"})
	if !errors.Is(err, hooks.ErrNotReplayable) {
		t.Fatalf("a hook outside the replay set gave %v, want ErrNotReplayable", err)
	}
	logs := t.TempDir()
	writeFixtureLog(t, logs, "s.jsonl", 2)
	sum, err := replayLogs(logs, 4)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range sum.NotReplayable {
		if g.Reason == "" {
			t.Fatalf("%s is not replayable but gives no reason", g.ID)
		}
		found = found || g.ID == "B5"
	}
	if !found {
		t.Fatal("cache_breakpoints (B5) is not listed as not replayable")
	}
}

// Every built or partly built T1 technique is either replayed or listed as not replayable, with a reason.
func TestReplayCoversEveryT1Technique(t *testing.T) {
	covered := map[string]bool{}
	for _, tg := range replayTargets {
		covered[tg.name] = true
	}
	for _, n := range append(append([]string{}, hooks.ReplayHooks...), hooks.ReplayGuardNames...) {
		covered[n] = true
	}
	gaps := map[string]bool{}
	for _, g := range replayGaps() {
		gaps[g.ID] = true
	}
	for _, x := range technique.All() {
		if x.Tier != technique.T1 || !replayRunnable(x) {
			continue
		}
		replayed := false
		for _, n := range x.Names {
			replayed = replayed || covered[n]
		}
		if replayed == gaps[x.ID] {
			t.Errorf("%s (%v): replayed=%v, listed as not replayable=%v; want exactly one", x.ID, x.Names, replayed, gaps[x.ID])
		}
		if gaps[x.ID] && replayGapReasons[x.ID] == "" {
			t.Errorf("%s is not replayable and has no reason in replayGapReasons", x.ID)
		}
	}
}

var updateReplayFixtures = flag.Bool("update-replay", false, "rewrite internal/stress/testdata/replay from the fixture writers")

// replayFixtureDir holds the fixture logs as files, so the command can be run on them:
// trove bench stress --layers realism --replay-dir internal/stress/testdata/replay
const replayFixtureDir = "testdata/replay"

// writeReplayFixtures writes every replay fixture into dir.
func writeReplayFixtures(t *testing.T, dir string) {
	t.Helper()
	writeFixtureLog(t, dir, "session-one.jsonl", 6)
	writeFixtureLog(t, dir, "session-two.jsonl", 4)
	writeHookFixtureLog(t, dir, "session-hooks.jsonl")
	if err := os.WriteFile(filepath.Join(dir, "broken.jsonl"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The fixture files must stay the bytes the writers produce. Regenerate them on purpose with
// go test ./internal/stress -run TestReplayFixtureFilesAreCurrent -update-replay
func TestReplayFixtureFilesAreCurrent(t *testing.T) {
	fresh := t.TempDir()
	writeReplayFixtures(t, fresh)
	if *updateReplayFixtures {
		if err := os.MkdirAll(replayFixtureDir, 0o755); err != nil {
			t.Fatal(err)
		}
		entries, _ := os.ReadDir(fresh)
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join(fresh, e.Name()))
			if err := os.WriteFile(filepath.Join(replayFixtureDir, e.Name()), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !equalSnapshots(snapshotFiles(t, fresh), snapshotFiles(t, replayFixtureDir)) {
		t.Fatal("testdata/replay no longer matches the fixture writers; rerun with -update-replay")
	}
}

// The verdict rule: the guardrail's sample first, then the sign of the (upper-bound) net value. Hooks with no size
// estimate are never judged.
func TestReplayDecision(t *testing.T) {
	sess := func(uses map[string]int, net map[string]float64) replaySession {
		s := replaySession{hooks: map[string]replayHookSession{}}
		for _, n := range hooks.ReplayHooks {
			s.hooks[n] = replayHookSession{uses: uses[n], saved: max(net[n], 0), overhead: max(-net[n], 0)}
		}
		return s
	}
	pv, dd, rr := config.OptimizerHookOutputPreview, config.OptimizerHookOutputDedup, config.OptimizerHookRepeatRead
	lo := config.OptimizerHookLargeOutput
	half := measure.MinValuedUses / 2
	sessions := []replaySession{
		sess(map[string]int{pv: half, dd: half, rr: measure.MinValuedUses - 1, lo: 50}, map[string]float64{pv: 0.5, dd: -0.2, rr: 1}),
		sess(map[string]int{pv: half, dd: half, lo: 50}, map[string]float64{pv: -0.1, dd: 0.1}),
	}
	got := map[string]ReplayVerdict{}
	for _, v := range decideReplay(sessions) {
		got[v.Hook] = v
	}
	want := map[string]string{pv: VerdictTrial, dd: VerdictOff, rr: VerdictTooFew, lo: VerdictNotJudge,
		config.OptimizerHookReadOutline: VerdictTooFew}
	for h, w := range want {
		if got[h].Verdict != w {
			t.Errorf("%s: %q (uses %d in %d sessions, net %v), want %q", h, got[h].Verdict, got[h].Uses, got[h].Sessions, got[h].Net, w)
		}
	}
	// All uses in one session is too few, however many.
	one := decideReplay([]replaySession{sess(map[string]int{pv: 100}, map[string]float64{pv: 5})})
	if one[len(one)-1].Hook != pv || one[len(one)-1].Verdict != VerdictTooFew {
		t.Errorf("uses from one session: %+v, want too few", one[len(one)-1])
	}
	line := decisionLine(decideReplay(sessions))
	if !strings.HasPrefix(line, "Replay decision (estimated, upper bound): worth a trial: "+pv+"; leave off: "+dd+"; too few uses: ") ||
		!strings.HasSuffix(line, "; not judged (no size estimate): "+lo+", "+config.OptimizerHookQuietCommands+".") {
		t.Errorf("decision line: %s", line)
	}
}

// On the fixture files the replay decides, and the decision is in the summary.
func TestReplayDecidesOnTheFixtureFiles(t *testing.T) {
	sum, err := replayLogs(replayFixtureDir, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Verdicts) != len(hooks.ReplayHooks) || !strings.HasPrefix(sum.Decision, "Replay decision (estimated, upper bound): ") {
		t.Fatalf("verdicts %d, decision %q", len(sum.Verdicts), sum.Decision)
	}
	// One session with uses: below the guardrail's sample for every sized hook.
	for _, v := range sum.Verdicts {
		if want := map[bool]string{true: VerdictNotJudge, false: VerdictTooFew}[unsizedHooks[v.Hook]]; v.Verdict != want {
			t.Errorf("%s: %q, want %q", v.Hook, v.Verdict, want)
		}
	}
}
