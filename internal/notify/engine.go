package notify

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// SnoozeFor is how long "Not now" (Esc, or a dialog left to give up) keeps a kind quiet.
const SnoozeFor = 30 * time.Minute

// pendingTTL drops a queued suggestion nobody acted on: what it was about is likely over.
const pendingTTL = 24 * time.Hour

func (st *State) kind(k string) *KindState {
	if st.Kinds == nil {
		st.Kinds = map[string]*KindState{}
	}
	if st.Kinds[k] == nil {
		st.Kinds[k] = &KindState{}
	}
	return st.Kinds[k]
}

// Offer queues s. It replaces a queued suggestion with the same id, or of the same kind about the same session: the
// newest finding is the true one. A kind turned off is not queued. It reports whether s is queued.
func (st *State) Offer(s Suggestion, now time.Time) (bool, error) {
	if s.ID == "" {
		s.ID = IDFor(s.Kind, s.Action)
	}
	if err := s.Validate(); err != nil {
		return false, err
	}
	if k := st.Kinds[s.Kind]; k != nil && k.Off {
		return false, nil
	}
	s.AtMS = now.UnixMilli()
	for i, p := range st.Pending {
		if p.ID == s.ID || p.Kind == s.Kind && p.Session == s.Session {
			st.Pending[i] = s
			return true, nil
		}
	}
	st.Pending = append(st.Pending, s)
	return true, nil
}

// prune drops suggestions past pendingTTL or their own UntilMS, and those of a kind turned off.
func (st *State) prune(now time.Time) {
	keep := st.Pending[:0]
	for _, s := range st.Pending {
		if k := st.Kinds[s.Kind]; k != nil && k.Off {
			continue
		}
		if now.Sub(time.UnixMilli(s.AtMS)) > pendingTTL || s.UntilMS > 0 && now.UnixMilli() >= s.UntilMS {
			continue
		}
		keep = append(keep, s)
	}
	st.Pending = keep
	for key, at := range st.Breaks {
		if now.Sub(time.UnixMilli(at)) > pendingTTL {
			delete(st.Breaks, key)
		}
	}
}

// showable reports whether s may be shown now in the session key.
func (st *State) showable(s Suggestion, key string, now time.Time) bool {
	if s.Session != "" && s.Session != key {
		return false
	}
	k := st.Kinds[s.Kind]
	return k == nil || !k.Off && now.UnixMilli() >= k.SnoozedUntil
}

// Pick chooses what the break that started at breakStart in session key shows: the oldest showable suggestion, or
// none when this break already showed one. It changes nothing; Shown records the choice.
func (st *State) Pick(key string, breakStart, now time.Time) (Suggestion, bool) {
	st.prune(now)
	if at, ok := st.Breaks[key]; ok && at >= breakStart.UnixMilli() {
		return Suggestion{}, false // at most one per break
	}
	cands := make([]Suggestion, 0, len(st.Pending))
	for _, s := range st.Pending {
		if st.showable(s, key, now) {
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		return Suggestion{}, false
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].AtMS < cands[j].AtMS })
	return cands[0], true
}

// Shown records that s was shown in the break that started at breakStart.
func (st *State) Shown(s Suggestion, key string, breakStart, now time.Time) {
	if st.Breaks == nil {
		st.Breaks = map[string]int64{}
	}
	st.Breaks[key] = breakStart.UnixMilli()
	k := st.kind(s.Kind)
	k.LastShown = now.UnixMilli()
	k.Shown++
}

// Decide records the user's answer to the suggestion id. Apply removes it from the queue (the caller has applied
// it); snooze, and an answer the channel could not read, quiet its kind for SnoozeFor; never turns the kind off and
// drops every queued suggestion of it.
func (st *State) Decide(id string, a Answer, now time.Time) (Suggestion, error) {
	i := -1
	for j, s := range st.Pending {
		if s.ID == id {
			i = j
			break
		}
	}
	if i < 0 {
		return Suggestion{}, fmt.Errorf("no queued suggestion %s; run `trove notify list` to see what is queued", id)
	}
	s := st.Pending[i]
	k := st.kind(s.Kind)
	switch a {
	case AnswerApply:
		k.Applied++
		st.Pending = append(st.Pending[:i], st.Pending[i+1:]...)
	case AnswerNever:
		k.Off = true
		st.prune(now)
	case AnswerSnooze, AnswerUnknown:
		k.Snoozed++
		k.SnoozedUntil = now.Add(SnoozeFor).UnixMilli()
	default:
		return s, errors.New("unknown answer")
	}
	return s, nil
}

// Find returns the queued suggestion with this id.
func (st *State) Find(id string) (Suggestion, bool) {
	for _, s := range st.Pending {
		if s.ID == id {
			return s, true
		}
	}
	return Suggestion{}, false
}

// Reset turns a kind back on and clears its snooze ("" for every kind).
func (st *State) Reset(kind string) {
	for k, ks := range st.Kinds {
		if kind == "" || k == kind {
			ks.Off, ks.SnoozedUntil = false, 0
		}
	}
}

// IsBreak reports whether the turn that ended at stop is still a task break at now: no prompt has come since it
// ended, and wait has passed. The user is not typing a prompt the dialog could catch.
func IsBreak(stop, lastPrompt, now time.Time, wait time.Duration) bool {
	return !lastPrompt.After(stop) && now.Sub(stop) >= wait
}

// Withdraw drops the queued suggestion of kind about session: what it was about is over.
func (st *State) Withdraw(kind, session string) {
	keep := st.Pending[:0]
	for _, s := range st.Pending {
		if s.Kind != kind || s.Session != session {
			keep = append(keep, s)
		}
	}
	st.Pending = keep
}

// Offer queues s in the state file. A convenience for producers.
func Offer(dataDir string, s Suggestion, now time.Time) (bool, error) {
	var queued bool
	err := Update(dataDir, func(st *State) error {
		var err error
		queued, err = st.Offer(s, now)
		return err
	})
	return queued, err
}
