package hooks

import "github.com/usetrove/trove/internal/config"

// optimizerHandlers names, for each hook optimizer, the `trove hook` handlers through which it acts: where it can
// change a tool call or its output, or put something in front of the model or the user. Handlers that only record
// for it (the checkpoint journal, fetch-back and adoption counts) are not listed. The plugin's hooks.json says which
// agent event runs each handler, so the technique registry's checkpoints can be checked against the two together.
var optimizerHandlers = map[string][]string{
	config.OptimizerHookRepeatRead:    {EventPreRead},
	config.OptimizerHookReadLimit:     {EventPreRead},
	config.OptimizerHookLargeOutput:   {EventLargeOutput},
	config.OptimizerHookQuietCommands: {EventLargeOutput},
	config.OptimizerNoiseNormalizer:   {EventPostOutput},
	config.OptimizerOutputTrimmer:     {EventPostOutput},
	config.OptimizerHookOutputDedup:   {EventPostOutput},
	config.OptimizerHookOutputPreview: {EventPostOutput},
	config.OptimizerHookCommandFilter: {EventPostOutput},
	config.OptimizerHookSearchGroup:   {EventPostOutput},
	config.OptimizerHookMCPTrim:       {EventPostOutput},
	config.OptimizerHookReadOutline:   {EventPostRead},
	config.OptimizerHookDeltaReread:   {EventPostRead},
	config.OptimizerHookColdResume:    {EventPromptSubmit},
	config.OptimizerHookRoutineSteer:  {EventPromptSubmit},
	config.OptimizerHookTerseReply:    {EventPromptSubmit},
	config.OptimizerHookModelSwitch:   {EventModelSwitch},
	config.OptimizerHookColdCompact:   {EventCompactCheck},
	config.OptimizerHookWriteToEdit:   {EventCodeWrite},
	config.OptimizerHookEditBatch:     {EventCodeWrite},
	config.OptimizerHookRepeatFailure: {EventTestResult},
	config.OptimizerHookSubagentModel: {EventSubagent},
	// Saved at PreCompact (session_reset) and added back at SessionStart after /compact or /clear (session_reset).
	config.OptimizerHookSessionCheckpoint: {EventReset},
}

// HandlersOf returns the handlers the named hook optimizer acts through, or nil for a name the hooks do not
// implement.
func HandlersOf(name string) []string {
	return append([]string(nil), optimizerHandlers[name]...)
}
