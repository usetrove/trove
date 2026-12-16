package hooks

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/optimize"
)

// repeatFailure runs hook_repeat_failure on a Bash call that post_tool_test_result sees: every Bash call reaches it
// once, PostToolUse for a success and PostToolUseFailure for a failure, so the engine's streak counts each call once.
// The engine decides; this tells it how the call ended, counts the decision and, when the note is due and the
// optimizer is on, returns it as PostToolUseFailure additionalContext: "String added to Claude's context alongside
// the error", shown next to the tool result (code.claude.com/docs/en/hooks, read 2026-12-13). The note is far under
// the 10,000-character cap on that field (same page).
//
// An interrupted call is neither a success nor a failure of the command and leaves the streak as it is. The error
// text is read in memory only and hashed by the engine; it is never stored (PRINCIPLES.md rule 7).
func (h *handler) repeatFailure(in Input, key string) ([]byte, error) {
	name := config.OptimizerHookRepeatFailure
	if in.ToolName != "Bash" || strings.TrimSpace(in.ToolInput.Command) == "" {
		return nil, nil
	}
	st := h.session(key, in)
	if p := st.Pins[name]; p == "" || p == stateOff {
		return nil, nil // off when the session started
	}
	var out optimize.ToolOutput
	outcome := optimize.OutcomeSucceeded
	switch in.Event {
	case "PostToolUse":
		if interrupted(in.ToolResponse) {
			return nil, nil
		}
	case "PostToolUseFailure":
		if in.IsInterrupt {
			return nil, nil
		}
		// A failure with no "Exit code N" line (the shell could not start) is still a failure of this command.
		outcome = optimize.OutcomeFailed
		out = optimize.ToolOutput{IsError: true, Parts: []optimize.Part{{Text: in.Error}}}
	default:
		return nil, nil
	}
	sess := h.sess(key, st, in.ToolName)
	all := sess.State
	sess.State = func(n string) string {
		if n != name {
			return stateOff // only this optimizer acts here; the others have post_tool_output
		}
		return all(n)
	}
	sess.Outcome = outcome
	_, reps := h.engine().TransformToolOutput(context.Background(), toolCall(in), out, sess)
	if err := failure(reps); err != nil {
		return nil, err
	}
	var note string
	for _, r := range reps {
		d := r.Decision
		if r.Name != name || d == nil {
			continue
		}
		if d.Kind == optimize.KindAdvised && !canAdvise(h.agent) {
			continue // the agent has no field that shows the note, so it is neither sent nor counted
		}
		if err := h.emit(key, name, d.Kind, d.Bytes, d.Tokens); err != nil {
			return nil, err
		}
		if d.Kind == optimize.KindAdvised {
			note = d.Message
		}
		if d.Kind == optimize.KindAdvised || d.Kind == optimize.KindWouldAdvise {
			h.offerRewind(key) // the loop signal, on or in shadow: a press-Enter notice (C23)
		}
	}
	if note == "" {
		return nil, nil
	}
	return failureContextJSON(note), nil
}

// failureContextJSON adds text beside a failed tool's error (PostToolUseFailure hookSpecificOutput.additionalContext,
// code.claude.com/docs/en/hooks, read 2026-12-13).
func failureContextJSON(text string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PostToolUseFailure", "additionalContext": text}})
	return b
}
