package hooks

import (
	"encoding/json"
	"testing"
)

// withAgent sets agent_id on a hook input, as Claude Code does for calls a subagent makes.
func withAgent(t *testing.T, in, agentID string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(in), &m); err != nil {
		t.Fatal(err)
	}
	m["agent_id"] = agentID
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// readAs is rig.read for a call made inside the subagent agentID ("" for the main conversation).
func (r *rig) readAs(path, prompt, agentID string) string {
	r.t.Helper()
	pre := r.input("claude_pre_read.json", "{{FILE}}", path, "{{PROMPT}}", prompt)
	post := r.input("claude_post_read.json", "{{FILE}}", path, "{{PROMPT}}", prompt)
	if agentID != "" {
		pre, post = withAgent(r.t, pre, agentID), withAgent(r.t, post, agentID)
	}
	out, code := r.run(EventPreRead, pre)
	if code != 0 {
		r.t.Fatalf("exit code %d", code)
	}
	if out == "" {
		if o, c := r.run(EventPostRead, post); o != "" || c != 0 {
			r.t.Fatalf("post read: out=%q code=%d", o, c)
		}
	}
	return out
}

// A subagent has its own context window: a file it read is not in the main conversation's context, nor a file
// the main conversation read in the subagent's, nor one subagent's read in another's. None of these may be denied.
func TestRepeatReadNeverCrossesContextWindows(t *testing.T) {
	noCallClock(t)
	cases := []struct {
		name          string
		first, second string // agent ids; "" is the main conversation
	}{
		{"subagent then main", "agent-sub1", ""},
		{"main then subagent", "", "agent-sub1"},
		{"one subagent then another", "agent-sub1", "agent-sub2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, on)
			p := r.file("a.go", "package a\n")
			r.start()
			if out := r.readAs(p, "p1", c.first); out != "" {
				t.Fatalf("first read must go through, got %q", out)
			}
			if out := r.readAs(p, "p2", c.second); out != "" {
				t.Fatalf("a read in another context window was denied: %q", out)
			}
		})
	}
}

// Within one subagent the repeat is still recognised and denied, as in the main conversation.
func TestRepeatReadInsideOneSubagentIsDenied(t *testing.T) {
	noCallClock(t)
	r := newRig(t, on)
	p := r.file("a.go", "package a\n")
	r.start()
	r.readAs(p, "p1", "agent-sub1")
	out := r.readAs(p, "p2", "agent-sub1")
	if out == "" {
		t.Fatal("a repeat read inside the same subagent should be denied")
	}
	if dec, _ := decision(t, out); dec != "deny" {
		t.Fatalf("decision = %q", dec)
	}
}
