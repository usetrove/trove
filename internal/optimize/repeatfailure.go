package optimize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/usetrove/trove/internal/config"
)

// RepeatFailure is the hook_repeat_failure optimizer (technique C19, from the public description of alexgreensh's
// Token Optimizer, loop detection, survey row 34). When the same shell command fails the same way three times in a
// row in one context window (the main conversation or one subagent), it adds one short note beside the third
// failure, suggesting a different approach. It never changes the command or its output, and adds the note once per
// streak.
//
// T2 (it changes what the agent is told), so it is off by default and needs the user's explicit opt-in. Autopilot's
// optimize policy runs it in shadow only and never turns it on.
//
// "The same command" is the command with its whitespace collapsed. "The same way" is the failure text (Claude Code's
// PostToolUseFailure error: an "Exit code N" line, then the command's output) with digit runs, hex addresses and
// long hex ids replaced and whitespace collapsed, so a timestamp, a duration, a temp-dir name or a line number that
// moved does not make two failures look different. Both are hashed in memory; the session ledger holds only the
// combined hash and the count, never the command or its output (PRINCIPLES.md rule 7).
//
// A successful run of any command in that context ends the streak, and so does a failure of a different command or
// in a different way. Other tools between the failures (an Edit, a Read) do not: running the same failing command
// again after an edit is the loop this looks for.
//
// It acts only when the adapter says how the call ended (Session.Outcome); the hooks set it from post_tool_test_result,
// which sees every Bash call once, success or failure. Elsewhere it does nothing.
type RepeatFailure struct{}

// RepeatFailureAt is the failure in a streak at which the note is added. A placeholder, not set by a benchmark.
const RepeatFailureAt = 3

// repeatFailureNote is the note the agent sees; its size is the per-use overhead declared for C19.
const repeatFailureNote = "Trove: same failure 3 times in a row for this command; consider a different approach."

// KindFailedAgain is the event of the streak going on past the note (or past where the note would have been, in
// shadow): the same command failed the same way once more. Counted once per streak, so the share of streaks that
// went on can be compared between the note and no note (measured).
const KindFailedAgain = "failed_again"

// Call outcomes an adapter reports for hook_repeat_failure (Session.Outcome).
const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
)

// Name implements Base.
func (RepeatFailure) Name() string { return config.OptimizerHookRepeatFailure }

// Tier implements Base: it changes what the agent is told.
func (RepeatFailure) Tier() Tier { return TierBehavior }

// Points implements Capable.
func (RepeatFailure) Points() []Point { return []Point{PointToolOutput} }

// OverheadTokens implements Capable: the note is sent only when it acts (declared per use for C19).
func (RepeatFailure) OverheadTokens() int { return 0 }

// Support implements SupportOverrider.
func (RepeatFailure) Support(a Adapter) (Support, bool) {
	switch a {
	case AdapterGateway:
		return Support{LevelImpossible, "the note belongs beside the failure when it happens; adding it to history would break the cached prefix"}, true
	case AdapterPlugin:
		return Support{LevelImpossible, "needs to know whether each shell call failed, which `trove engine serve` is not told"}, true
	}
	return Support{}, false
}

// failKey is the ledger key of the current failure streak in this context.
func (s Session) failKey() string { return "lf:" + s.Context }

// TransformOutput implements ToolOutputOptimizer. The ledger entry holds the streak's signature hash in Sum and its
// length in MTime, as EditBatch keeps its count there.
func (RepeatFailure) TransformOutput(_ context.Context, call ToolCall, out ToolOutput, s Session) (ToolOutput, Report) {
	if call.Name != "Bash" || s.Ledger == nil || (s.Outcome != OutcomeSucceeded && s.Outcome != OutcomeFailed) {
		return out, Report{}
	}
	key := s.failKey()
	prev, had := s.Ledger.Get(key)
	if s.Outcome == OutcomeSucceeded {
		if had {
			s.Ledger.Delete(key)
			if s.Ledger.Save() != nil {
				return out, Report{Err: "ledger"}
			}
		}
		return out, Report{}
	}
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(call.Input, &a) != nil || strings.TrimSpace(a.Command) == "" {
		return out, Report{}
	}
	var text strings.Builder
	for _, p := range out.Parts {
		text.WriteString(p.Text)
		text.WriteByte('\n')
	}
	sig := FailureSignature(a.Command, text.String())
	ent := ReadEntry{Sum: sig, MTime: 1, Prompt: s.Ledger.Prompts(), At: s.Now.Unix()}
	if had && prev.Sum == sig {
		ent.MTime = prev.MTime + 1
	}
	s.Ledger.Put(key, ent)
	if s.Ledger.Save() != nil {
		return out, Report{Err: "ledger"}
	}
	name := config.OptimizerHookRepeatFailure
	switch ent.MTime {
	case RepeatFailureAt:
		d := &Decision{Kind: KindAdvised, Message: repeatFailureNote}
		if s.Mode == config.StateShadow {
			d.Kind, d.Message = KindWouldAdvise, ""
		}
		return out, Report{Name: name, Decision: d}
	case RepeatFailureAt + 1:
		return out, Report{Name: name, Decision: &Decision{Kind: KindFailedAgain}}
	}
	return out, Report{}
}

// Failure-text normalizers, in the order they apply. Long hex ids go before digit runs, so an id that mixes both is
// one token rather than several.
var (
	failHexAddr = regexp.MustCompile(`0[xX][0-9a-fA-F]+`)
	failHexID   = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)
	failDigits  = regexp.MustCompile(`[0-9]+`)
)

// FailureSignature is the hash that says two failures are "the same command failing the same way": 16 hex chars of a
// sha256 over the command with its whitespace collapsed and the normalized failure text. Nothing it reads is kept.
func FailureSignature(command, failure string) string {
	f := failHexAddr.ReplaceAllString(failure, "0x#")
	f = failHexID.ReplaceAllString(f, "#")
	f = failDigits.ReplaceAllString(f, "#")
	sum := sha256.Sum256([]byte("trove-fail\x00" + strings.Join(strings.Fields(command), " ") + "\x00" + strings.Join(strings.Fields(f), " ")))
	return hex.EncodeToString(sum[:8])
}
