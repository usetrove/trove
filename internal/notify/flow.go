package notify

import (
	"errors"
	"fmt"
	"time"
)

// Deps is what acting on a suggestion needs from outside.
type Deps struct {
	Run      Runner
	Platform Platform
	// Bundle is the terminal app's macOS bundle id, to bring it forward after a copy ("" for none).
	Bundle string
	// ApplyFix applies a `trove fix` fix by id and says what happened in one line (applied with its undo id, or
	// queued until the agent is idle). Nil means settings actions cannot be applied here.
	ApplyFix func(fixID string) (string, error)
}

// Act does what Enter means for s and says what happened in one line.
func Act(d Deps, s Suggestion) (string, error) {
	switch s.Action.Type {
	case ActionCopyCommand:
		if err := Copy(d.Run, d.Platform, s.Action.Command); err != nil {
			return "", err
		}
		Front(d.Run, d.Platform, d.Bundle)
		return fmt.Sprintf("Copied %s to your clipboard. Paste it into Claude Code and send it.", s.Action.Command), nil
	case ActionApplySettings:
		if d.ApplyFix == nil {
			return "", errors.New("this change can only be applied from the command line: run `trove apply " + s.ID + "`")
		}
		return d.ApplyFix(s.Action.FixID)
	case ActionNotice:
		return "Noted.", nil
	}
	return "", fmt.Errorf("unknown action %q", s.Action.Type)
}

// BreakResult says what a break did. Shown is "" when it showed nothing.
type BreakResult struct {
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Answer Answer `json:"answer,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Break is one task break: the turn of session Key ended at Stop (the Stop hook), or the session was resumed then.
type Break struct {
	DataDir string
	Key     string
	Stop    time.Time
	// Wait is how long no prompt must come before the break counts ([notifications] break_seconds).
	Wait  time.Duration
	Now   func() time.Time
	Sleep func(time.Duration)
}

// AtBreak runs in the background after a turn ends: it waits out b.Wait, and if no prompt came meanwhile, shows the
// break's one suggestion in a dialog through tool, acts on Enter and records the answer. Every failure leaves the
// suggestion queued.
func AtBreak(b Break, tool string, d Deps) (BreakResult, error) {
	if left := b.Wait - b.Now().Sub(b.Stop); left > 0 {
		b.Sleep(left)
	}
	now := b.Now()
	pruneMarkers(b.DataDir, now)
	if !IsBreak(b.Stop, LastPrompt(b.DataDir, b.Key), now, b.Wait) {
		return BreakResult{}, nil // the user went on typing: not a break
	}
	var s Suggestion
	var ok bool
	if err := Update(b.DataDir, func(st *State) error {
		if !Usable(tool, st.DialogChecked) {
			return nil
		}
		if s, ok = st.Pick(b.Key, b.Stop, now); ok {
			st.Shown(s, b.Key, b.Stop, now) // recorded first: a break shows one, even if the dialog fails
		}
		return nil
	}); err != nil || !ok {
		return BreakResult{}, err
	}
	ans, err := Ask(d.Run, tool, s)
	res := BreakResult{ID: s.ID, Kind: s.Kind, Answer: ans}
	if err != nil {
		ans = AnswerUnknown
	}
	if ans == AnswerApply {
		msg, aerr := Act(d, s)
		if aerr != nil {
			ans, err = AnswerUnknown, aerr
		}
		res.Detail = msg
	}
	res.Answer = ans
	if uerr := Update(b.DataDir, func(st *State) error {
		_, derr := st.Decide(s.ID, ans, b.Now())
		return derr
	}); uerr != nil && err == nil {
		err = uerr
	}
	return res, err
}

// StopLine is the no-desktop channel: one line for the Stop hook's systemMessage naming the break's suggestion and
// how to apply it, or "". Shown counts as "Not now", so the next turns do not repeat it for SnoozeFor.
func StopLine(dataDir, key string, stop time.Time) (string, error) {
	var line string
	err := Update(dataDir, func(st *State) error {
		s, ok := st.Pick(key, stop, stop)
		if !ok {
			return nil
		}
		st.Shown(s, key, stop, stop)
		if s.Action.Type == ActionNotice { // nothing to apply: shown once, then gone
			_, err := st.Decide(s.ID, AnswerApply, stop)
			line = "Trove: " + s.Title + ". " + s.Body
			return err
		}
		if _, err := st.Decide(s.ID, AnswerSnooze, stop); err != nil {
			return err
		}
		line = "Trove suggests: " + s.Title + "."
		if s.Saving.Text != "" {
			line += " Saving: " + s.Saving.Text + " (" + s.Saving.Label + ")."
		}
		line += " Run `trove apply " + s.ID + "` to apply it, or `trove notify list`."
		return nil
	})
	return line, err
}
