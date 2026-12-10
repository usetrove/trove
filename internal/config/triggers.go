package config

import (
	"fmt"
	"sort"

	"github.com/usetrove/trove/internal/routine"
)

// Trigger is a per-call rule for a hook optimizer that is on ([triggers.<optimizer>] in config.toml). It is checked
// on every tool call, and the optimizer acts on a call only when every condition set matches; on any other call it
// does nothing. An empty condition does not narrow anything.
type Trigger struct {
	// Tools are the tool names it acts on ("Bash", "Read", "mcp" for every MCP tool).
	Tools []string `toml:"tools"`
	// MinOutputBytes is the smallest tool output it acts on. It is checked once the output exists; a call before
	// the tool runs is not narrowed by it.
	MinOutputBytes int64 `toml:"min_output_bytes"`
	// Labels are the prompt labels (routine.Labels) of the prompt the call belongs to. A session whose agent sends
	// no prompt text has no label, so a trigger with labels never matches there.
	Labels []string `toml:"labels"`
}

// validateTriggers checks [triggers]: a valid optimizer name, known labels, a size that is not negative.
func (c Config) validateTriggers(add func(string, ...any)) {
	known := map[string]bool{}
	for _, l := range routine.Labels {
		known[l] = true
	}
	names := make([]string, 0, len(c.Triggers))
	for n := range c.Triggers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t := c.Triggers[n]
		if !optimizerName.MatchString(n) {
			add("triggers.%q is not a valid optimizer name; use lowercase letters, digits, '-' or '_'.", n)
		}
		if t.MinOutputBytes < 0 {
			add("triggers.%s.min_output_bytes is %d; use 0 or more bytes.", n, t.MinOutputBytes)
		}
		for _, l := range t.Labels {
			if !known[l] {
				add("triggers.%s.labels contains %q; use one of %s.", n, l, fmt.Sprint(routine.Labels))
			}
		}
		for _, tool := range t.Tools {
			if tool == "" {
				add("triggers.%s.tools contains an empty name; list tool names such as \"Bash\" or \"Read\".", n)
			}
		}
	}
}
