package hooks

import (
	"crypto/sha256"
	"encoding/binary"
	"strconv"
)

// HeldOut reports whether a call is in technique's per-call holdout: about percent of every 100 calls, by a hash of
// the hashed session key, the call's id and the technique. The same call always gets the same answer, and no draw
// depends on any other call (PRINCIPLES.md rule 6: a mid-session promotion is measured per call against a
// randomized holdout of the calls it would act on).
func HeldOut(sessionKey, callID, technique string, percent int) bool {
	if percent <= 0 || callID == "" {
		return false
	}
	sum := sha256.Sum256([]byte(sessionKey + "\x00" + callID + "\x00" + technique))
	return binary.BigEndian.Uint64(sum[:8])%10000 < uint64(percent)*100 // #nosec G115 -- percent is 0 to 50
}

// callID is the id the holdout hashes: the agent's tool_use_id, sent with PreToolUse, PostToolUse and
// PostToolUseFailure (code.claude.com/docs/en/hooks, read 2026-12-10); for an event with no tool call, the prompt's
// prompt_id. An agent that sends neither gets the time of the event in milliseconds, which is as random per event;
// only the hash is ever used, and it is not stored.
func (h *handler) callID() string {
	switch {
	case h.toolUseID != "":
		return h.toolUseID
	case h.promptID != "":
		return "p" + h.promptID
	}
	return "t" + strconv.FormatInt(h.now().UnixMilli(), 10)
}

// holdOut runs a mid-session hook that is on in shadow for this call when the call falls in its holdout, and
// marks it so its shadow decision is recorded as held_out. It returns the state to act in.
func (h *handler) holdOut(key, name, st string) string {
	if !midSession[name] {
		return st
	}
	return h.guardHoldOut(key, name, st)
}

// guardHoldOut is the holdout for one event of any optimizer that is on: the rebuild guards (hook_cold_resume,
// hook_model_switch, hook_cold_compact) use it directly. A held-out event runs in shadow, so the guard does nothing
// and records held_out.
func (h *handler) guardHoldOut(key, name, st string) string {
	if st != stateOn || !HeldOut(key, h.callID(), name, h.snap.CallHoldout) {
		return st
	}
	if h.held == nil {
		h.held = map[string]bool{}
	}
	h.held[name] = true
	return stateShadow
}

// heldKind is the kind a decision is recorded as: a shadow decision of a held-out hook is held_out.
func (h *handler) heldKind(hook, kind string) string {
	if !h.held[hook] {
		return kind
	}
	switch kind {
	case KindWouldBlock, KindWouldRewrite, KindWouldAdvise, KindWouldSteer:
		return KindHeldOut
	}
	return kind
}
