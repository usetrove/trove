package optimize

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/textdiff"
)

// DeltaReread is the hook_delta_reread optimizer (technique C17, from the public description of alexgreensh's Token
// Optimizer, survey row 34). When the agent reads a whole file again and the file changed since the version it last
// saw in this context, the agent gets a unified diff from that version to the current one instead of the whole
// file, if the diff is under deltaMaxPercent of the file. Otherwise, and on the first read, the file comes through
// whole. An unchanged re-read is hook_repeat_read's (B6), which denies it before it runs; this one leaves it alone.
//
// Every full read's text is kept in the recovery store (Session.Keep), and the ledger holds only its id, a hash;
// the contents are never written to the database (PRINCIPLES.md rule 7). The current version is stored too, so
// trove_fetch_full returns the whole file byte for byte.
//
// The version diffed against must still be in the agent's context. The ledger is per context window (main
// conversation or subagent) and is cleared at compaction, /clear and resume, so a version from before those is
// never used. A read that failed (the file was deleted) forgets the version, so a file made again later starts over.
//
// It is a pure function of the two versions: the same pair always gives the same bytes.
type DeltaReread struct{}

// Delta re-read parameters. They are fixed, not tuned: there is no benchmark to tune them from yet.
const (
	// deltaMaxPercent: the diff is used only when it is under this share of the current file.
	deltaMaxPercent = 40
	// deltaMaxCells bounds the diff's work (changed old lines times changed new lines), so the hook stays inside its
	// time budget; past it the file comes through whole.
	deltaMaxCells = 4_000_000
)

// Name implements Base.
func (DeltaReread) Name() string { return config.OptimizerHookDeltaReread }

// Tier implements Base: the whole current file stays fetchable.
func (DeltaReread) Tier() Tier { return TierRecoverable }

// Points implements Capable.
func (DeltaReread) Points() []Point { return []Point{PointToolOutput} }

// OverheadTokens implements Capable: the note and the diff replace the file, so their size is netted out of
// BytesRemoved. The MCP tool definitions it relies on are charged per session in the technique registry.
func (DeltaReread) OverheadTokens() int { return 0 }

// Support implements SupportOverrider.
func (DeltaReread) Support(a Adapter) (Support, bool) {
	switch a {
	case AdapterGateway:
		return Support{LevelImpossible, "changing a tool result in history would break the cached prefix; this acts when the tool returns"}, true
	case AdapterPlugin:
		return Support{LevelImpossible, "keeps each version of a file the agent read in the recovery store, which `trove engine serve` does not give a plugin session"}, true
	}
	return Support{}, false
}

// seenKey is the ledger key holding the recovery id of the last full version of a file the agent saw in this
// context. The path is hashed (readKey), never stored.
func (s Session) seenKey(path string) string { return "s:" + s.readKey(path, 0, 0) }

// DeltaKey is the ledger key under which a file answered with a diff is remembered, so a later fetch-back of its
// whole text is attributed to this optimizer.
func DeltaKey(id string) string { return "dl:" + id }

// deltaMarker matches the note's first line; group 1 is the current file's recovery id.
var deltaMarker = regexp.MustCompile(`^\[Trove: this file changed since you read it .*; current file: trove_fetch_full output_id=([0-9a-f]{16})\]$`)

// DeltaIDs returns the recovery ids named by delta notes in text.
func DeltaIDs(text string) []string {
	var ids []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(l, "[Trove: this file changed") {
			continue
		}
		if m := deltaMarker.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// TransformOutput implements ToolOutputOptimizer.
func (DeltaReread) TransformOutput(_ context.Context, call ToolCall, out ToolOutput, s Session) (ToolOutput, Report) {
	if call.Name != "Read" || s.Ledger == nil || s.Keep == nil || len(out.Parts) != 1 {
		return out, Report{}
	}
	a, ok := parseReadArgs(call.Input)
	if !ok || a.FilePath == "" || a.Offset != 0 || a.Limit != 0 {
		return out, Report{} // only whole-file reads are compared; a range is not "the version the agent saw"
	}
	key := s.seenKey(a.FilePath)
	prev, seen := s.Ledger.Get(key)
	if out.IsError {
		if seen { // the file is gone or unreadable: forget the version, so a new file of that name starts over
			s.Ledger.Delete(key)
			_ = s.Ledger.Save()
		}
		return out, Report{}
	}
	if len(OutlineIDs(out.Parts[0].Text)) > 0 {
		return out, Report{} // the agent is shown an outline, not the file: nothing to record or compare
	}
	src := sourceText(s.Raw, 0, out.Parts[0].Text)
	if src == "" || len(src) > MaxHashBytes {
		return out, Report{}
	}
	id := recoveryID(src)
	if seen && prev.Sum == id {
		return out, Report{} // unchanged: hook_repeat_read's to deny, or the agent asked again on purpose
	}
	// Keep this version before recording it: the ledger must never name a version the store does not hold.
	if _, err := s.Keep(src); err != nil {
		return out, Report{}
	}
	s.Ledger.Put(key, ReadEntry{Sum: id, Prompt: s.Ledger.Prompts(), At: s.Now.Unix()})
	if err := s.Ledger.Save(); err != nil || !seen || s.Recall == nil {
		return out, Report{}
	}
	old, ok := s.Recall(prev.Sum)
	if !ok {
		return out, Report{} // the earlier version expired from the store: the whole file comes through
	}
	diff, ok := textdiff.UnifiedWithin(filepath.Base(a.FilePath), []byte(old), []byte(src), deltaMaxCells)
	if !ok || diff == "" || len(diff)*100 >= len(src)*deltaMaxPercent {
		return out, Report{}
	}
	note := fmt.Sprintf("[Trove: this file changed since you read it at prompt #%d (%s ago); below is a unified diff from that version to the current one; current file: trove_fetch_full output_id=%s]\n%s",
		prev.Prompt, ago(s.Now, prev.At), id, diff)
	return ToolOutput{Parts: []Part{{Text: note}}}, Report{Name: config.OptimizerHookDeltaReread, Originals: []string{src}}
}
