package fixer

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
)

// background_off (plan Phase 5.2 item 5): turn off two of Claude Code's background requests in the user's settings.
//
// What this relies on (code.claude.com/docs/en/costs, "Background token usage", and settings-reference, read
// 2026-12-13): with prompt suggestions on, Claude Code "sends a short request to the model your session is using after
// Claude responds"; `promptSuggestionEnabled: false` hides them and stops those requests. `awaySummaryEnabled: false`
// turns off the session recap shown when you come back to the terminal, which Claude Code generates in the
// background. Both are user settings keys. CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION takes precedence over the setting
// (env-vars page). Idle compaction is left alone: turning it off can make a later resume dearer.
//
// Only an existing settings file is edited, never created: no file means the user never chose, and a suggestion that
// writes their first settings file is more than this item is for.

// backgroundKeys are the settings turned off, in the order they are written.
var backgroundKeys = []string{"promptSuggestionEnabled", "awaySummaryEnabled"}

func detectBackgroundOff(_ context.Context, e *Env) ([]*Fix, error) {
	if e.ClaudeDir == "" {
		return nil, nil
	}
	path := filepath.Join(e.ClaudeDir, "settings.json")
	raw, err := e.readFile(path)
	if err != nil || len(raw) == 0 {
		return nil, nil
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return nil, nil // not strict JSON: Trove edits nothing it cannot parse
	}
	upd := raw
	var on []string
	for _, k := range backgroundKeys {
		var v bool
		if r, ok := doc[k]; ok && json.Unmarshal(r, &v) == nil && !v {
			continue // already off
		}
		on = append(on, k)
		if upd != nil {
			if upd, err = SetJSONBool(upd, k, false); err != nil {
				upd = nil
			}
		}
	}
	if len(on) == 0 {
		return nil, nil
	}
	f := &Fix{
		ID: fixID(BackgroundOff, path), Kind: BackgroundOff, Agent: "claude_code", Path: path, Suggestion: true,
		Title: "Turn off Claude Code's background requests: prompt suggestions and session recap",
		Why: "With prompt suggestions on, Claude Code sends a short request after each reply to suggest your next prompt, and the " +
			"session recap is written in the background when you come back to the terminal. Both count against your usage. " +
			"Near your usage limit they are the easiest requests to give up.",
		Evidence: []string{fmt.Sprintf("on in %s (not set to false): %v", displayName(e, path), on)},
		Notes: []string{
			"No saving is estimated: Trove does not see how many of these requests Claude Code sent.",
			"It changes your user settings, so every project. A project's own settings file can turn them back on there. Undo with `trove undo`.",
		},
		old: raw, updated: upd,
	}
	if e.getenv("CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION") != "" {
		f.Notes = append(f.Notes, "CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION is set in your environment, and it outranks the setting for prompt suggestions.")
	}
	if upd == nil {
		f.Advisory = fmt.Sprintf("%s cannot be edited safely. Set %v to false there yourself.", displayName(e, path), on)
	}
	return []*Fix{f}, nil
}
