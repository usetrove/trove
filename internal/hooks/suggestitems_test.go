package hooks

import (
	"fmt"
	"time"

	"github.com/usetrove/trove/internal/notify"
)

// usageLine is one main-conversation transcript line with usage only: no text of any kind.
func usageLine(at time.Time, model string, input, read, create int64) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":%q,"usage":{"input_tokens":%d,"cache_read_input_tokens":%d,`+
		`"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":0}}}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), model, input, read, create, create)
}

// transcript writes a transcript whose first request had first tokens and whose last, at last, had prompt tokens.
func (r *suggestRig) transcript(model string, first, prompt int64, last time.Time) string {
	r.t.Helper()
	return r.file("t.jsonl", usageLine(last.Add(-time.Hour), model, 10, 0, first-10)+usageLine(last, model, 10, prompt-1010, 1000))
}

func (r *suggestRig) stopWith(transcript string) {
	r.t.Helper()
	r.hook(EventStop, map[string]any{"hook_event_name": "Stop", "stop_hook_active": false, "transcript_path": transcript})
}

// labels journals prompt labels and pins for the session, as the prompt hooks would.
func (r *suggestRig) labels(pins map[string]string, ls ...string) {
	r.t.Helper()
	st := loadSession(r.dir, r.key())
	for _, l := range ls {
		st.do(op{T: "label", L: l})
	}
	for k, v := range pins {
		st.do(op{T: "pin", N: k, V: v})
	}
	if err := st.save(r.dir, r.key()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *suggestRig) pending(kind string) (notify.Suggestion, bool) {
	r.t.Helper()
	st, err := notify.Load(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, s := range st.Pending {
		if s.Kind == kind {
			if s.Session != r.key() {
				r.t.Errorf("%s is about session %q", kind, s.Session)
			}
			return s, true
		}
	}
	return notify.Suggestion{}, false
}

// withEnv adds variables to the rig's environment, and points Claude Code's folder at a temporary one.
func (r *suggestRig) withEnv(vars map[string]string) string {
	cfgDir := r.t.TempDir()
	all := map[string]string{"CLAUDE_CONFIG_DIR": cfgDir}
	for k, v := range vars {
		all[k] = v
	}
	prev := r.env
	r.env = func(k string) string {
		if v, ok := all[k]; ok {
			return v
		}
		return prev(k)
	}
	return cfgDir
}
