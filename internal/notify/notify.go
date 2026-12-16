// Package notify offers press-Enter suggestions at task breaks (plan Phase 5, group C;
// docs/decisions/press-enter-notifications.md, DECIDED 2026-12-13).
//
// A suggestion is something only the user can do (a built-in command in a running Claude Code session) or a change
// Trove proposes and the user approves (a settings change through the `trove fix` machinery, with undo). It is
// queued by whoever finds it (Offer) and shown at the next task break, at most one per break, through one channel:
// a desktop dialog where Enter applies and Esc snoozes, or, with no desktop, one line from the Stop hook and
// `trove apply <id>`.
//
// Nothing here ever runs a command in the agent's session or types into a terminal. Enter on an in-session item
// copies the command to the clipboard and brings the terminal forward; the user pastes and sends it.
//
// Stored (notify/state.json, 0600): the queued suggestions, which hold only fixed words, numbers and command
// templates (never prompt text, code, paths or tool output; PRINCIPLES.md rule 7), and per kind the times and
// decisions. Per session, an empty marker file named by the hashed session key records when the last prompt came.
package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// Action types.
const (
	// ActionApplySettings applies a `trove fix` fix by its id: Trove writes the change itself, records it with a
	// backup, and `trove undo` reverses it. While an agent session is active the fix is queued, as `trove fix`
	// does, and applied with `trove fix --apply-queued`.
	ActionApplySettings = "apply_settings"
	// ActionCopyCommand copies a built-in command to the clipboard and brings the terminal forward. Trove never
	// runs it.
	ActionCopyCommand = "copy_command"
	// ActionNotice only tells: Enter dismisses it. For a step Trove cannot ready, such as choosing the turn to
	// rewind to.
	ActionNotice = "notice"
)

// Kinds of suggestion (plan Phase 5.2). Each is a technique in internal/technique/registry.go.
const (
	KindCompact    = "compact_now"         // C24
	KindClear      = "clear_instead"       // C25
	KindRewind     = "rewind_hint"         // C23
	KindSwitch     = "switch_model_effort" // C26
	KindBackground = "background_off"      // C34; the same word is its `trove fix` kind
	KindShrink     = "shrink_claude_md"    // C27
)

// Kinds lists the item kinds; "test" (`trove notify test`) is not one.
var Kinds = []string{KindCompact, KindClear, KindRewind, KindSwitch, KindBackground, KindShrink}

// Action is what Enter does.
type Action struct {
	Type string `json:"type"`
	// FixID is the `trove fix` id, for ActionApplySettings.
	FixID string `json:"fix_id,omitempty"`
	// Command is the text copied, for ActionCopyCommand: a slash command built from fixed words and numbers.
	Command string `json:"command,omitempty"`
}

// Saving is what a suggestion is expected to save, always labelled (rule 6). An empty Text means no figure.
type Saving struct {
	Text  string `json:"text,omitempty"`
	Label string `json:"label,omitempty"` // "measured" or "estimated"
}

// Suggestion is one press-Enter item.
type Suggestion struct {
	// ID is stable for the same kind and action (IDFor), so offering the same thing twice queues it once.
	ID string `json:"id"`
	// Kind is a fixed word naming the item ("compact_now", "test"). "Don't ask again" turns a kind off.
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Saving Saving `json:"saving"`
	Action Action `json:"action"`
	// AtMS is when it was offered; Session is the hashed key of the session it is about, "" for any.
	AtMS    int64  `json:"at_ms"`
	Session string `json:"session,omitempty"`
	// UntilMS, when set, is when the suggestion stops being true (a warm cache expires), so it is dropped unshown.
	UntilMS int64 `json:"until_ms,omitempty"`
}

var (
	kindRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	fixIDRE   = regexp.MustCompile(`^[a-z]+-[0-9a-f]{8}$`)
	commandRE = regexp.MustCompile(`^/[a-z][a-z-]*( [A-Za-z0-9 .,:;=_+-]*)?$`)
)

// Limits on what a suggestion may carry. A dialog is read at a glance, and the limits keep anything long, such as
// pasted text, out of the state file.
const (
	maxTitle   = 80
	maxBody    = 400
	maxCommand = 200
)

// Validate checks a suggestion before it is queued: a known action, a fixed-word kind, a command that is a single
// slash command line, and lengths within the limits. Suggestions are built by Trove from templates; this is the
// guard that keeps free text out of the state file (rule 7).
func (s Suggestion) Validate() error {
	if !kindRE.MatchString(s.Kind) {
		return fmt.Errorf("suggestion kind %q is not a fixed word (lowercase letters, digits and _)", s.Kind)
	}
	if s.Title == "" || len(s.Title) > maxTitle || strings.ContainsAny(s.Title, "\r\n") {
		return fmt.Errorf("suggestion %s: the title must be one line of 1 to %d bytes", s.Kind, maxTitle)
	}
	if len(s.Body) > maxBody {
		return fmt.Errorf("suggestion %s: the body is over %d bytes", s.Kind, maxBody)
	}
	if s.Saving.Text != "" && s.Saving.Label != "measured" && s.Saving.Label != "estimated" {
		return fmt.Errorf("suggestion %s: a saving must be labelled measured or estimated", s.Kind)
	}
	switch s.Action.Type {
	case ActionApplySettings:
		if !fixIDRE.MatchString(s.Action.FixID) {
			return fmt.Errorf("suggestion %s: %q is not a trove fix id", s.Kind, s.Action.FixID)
		}
	case ActionCopyCommand:
		if len(s.Action.Command) > maxCommand || !commandRE.MatchString(s.Action.Command) {
			return fmt.Errorf("suggestion %s: the command must be one slash command line of at most %d bytes", s.Kind, maxCommand)
		}
	case ActionNotice:
		if s.Action.FixID != "" || s.Action.Command != "" {
			return fmt.Errorf("suggestion %s: a notice carries no command and no fix", s.Kind)
		}
	default:
		return fmt.Errorf("suggestion %s: unknown action %q", s.Kind, s.Action.Type)
	}
	return nil
}

// IDFor is the stable id of a suggestion: "n-" and 8 hex digits of a hash of its kind and action.
func IDFor(kind string, a Action) string {
	h := sha256.Sum256([]byte(kind + "\x00" + a.Type + "\x00" + a.FixID + "\x00" + a.Command))
	return "n-" + hex.EncodeToString(h[:])[:8]
}

// Answer is what the user did with a shown suggestion.
type Answer string

// Answers.
const (
	AnswerApply   Answer = "apply"
	AnswerSnooze  Answer = "snooze"  // "Not now", Esc, or the dialog gave up
	AnswerNever   Answer = "never"   // "Don't ask again for this kind"
	AnswerUnknown Answer = "unknown" // the channel could not tell
)
