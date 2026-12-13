package hookcaps

import (
	_ "embed"
	"encoding/json"
	"sort"
	"strings"
)

// MethodShipped marks an entry copied from the results Trove ships (Shipped): a live probe the Trove project ran on
// that exact agent version. It counts like a live or session result, and only for the version it names.
const MethodShipped = "shipped"

// knownJSON is docs/hook-capabilities.json, embedded (a test keeps the two identical): the live probe results the
// project ran, per agent version, and what the agents' documentation says.
//
//go:embed known.json
var knownJSON []byte

// Known is the shipped record.
type Known struct {
	V     int    `json:"v"`
	About string `json:"about"`
	// Known are live probe results, one entry per agent, version and tool. Only these are ever applied.
	Known []Capability `json:"known"`
	// Documented are documentation-only results, kept for reference. They are never applied.
	Documented []Capability `json:"documented"`
}

// LoadKnown parses the shipped record. A record this version cannot read is empty, which ships nothing.
func LoadKnown() Known {
	var k Known
	if json.Unmarshal(knownJSON, &k) != nil || k.V != Version {
		return Known{}
	}
	return k
}

// Shipped returns the shipped results for one agent at exactly version, ready to store (method MethodShipped). An
// empty or unlisted version returns none: a version nobody probed is never assumed to behave like a listed one.
func Shipped(agent, version string) []Capability {
	if version == "" {
		return nil
	}
	var out []Capability
	for _, e := range LoadKnown().Known {
		if e.Agent != agent || e.AgentVersion != version || e.Method != "live" || e.Tool == ToolPrompt {
			continue
		}
		e.Method = MethodShipped
		e.Evidence = "shipped with Trove: the Trove project's live probe on " + agentName(agent) + " " + version + " (" + day(e.ProbedAt) + ") saw " + e.Evidence
		out = append(out, e)
	}
	return out
}

// ApplyShipped merges the shipped results for agent at version into c. A shipped entry replaces the stored entry for
// its tool unless that one is the user's own live or session result for the same version, which is the better
// evidence. It reports how many entries it applied.
func ApplyShipped(c Capabilities, agent, version string) (Capabilities, int) {
	ship := Shipped(agent, version)
	if len(ship) == 0 {
		return c, 0
	}
	out := Capabilities{V: Version}
	byTool := map[string]Capability{}
	for _, e := range ship {
		byTool[e.Tool] = e
	}
	applied := 0
	for _, e := range c.Entries {
		s, ok := byTool[e.Tool]
		if e.Agent != agent || !ok {
			out.Entries = append(out.Entries, e)
			continue
		}
		delete(byTool, e.Tool)
		if (e.Method == "live" || e.Method == "session") && e.AgentVersion == version {
			out.Entries = append(out.Entries, e)
			continue
		}
		out.Entries = append(out.Entries, s)
		applied++
	}
	for _, e := range ship { // in the shipped order, the tools the record did not have
		if _, left := byTool[e.Tool]; left {
			out.Entries = append(out.Entries, e)
			applied++
		}
	}
	return out, applied
}

func agentName(agent string) string {
	if agent == "claude" {
		return "Claude Code"
	}
	return agent
}

func day(rfc3339 string) string {
	if d, _, ok := strings.Cut(rfc3339, "T"); ok {
		return d
	}
	return rfc3339
}

// WithLive returns k with the live results in entries added: each replaces the known entry for its agent, version
// and tool, and the rest stay. Entries that are not live, or have no version, are left out, so a documentation run
// can never ship anything. The result is sorted by agent, version and tool, so a regenerated file diffs cleanly.
func (k Known) WithLive(entries []Capability) Known {
	key := func(e Capability) string { return e.Agent + "\x00" + e.AgentVersion + "\x00" + e.Tool }
	fresh := map[string]Capability{}
	for _, e := range entries {
		if e.Method == "live" && e.AgentVersion != "" && e.Tool != ToolPrompt {
			fresh[key(e)] = e
		}
	}
	out := k
	out.V = Version
	out.Known = nil
	for _, e := range k.Known {
		if _, replaced := fresh[key(e)]; !replaced {
			out.Known = append(out.Known, e)
		}
	}
	for _, e := range fresh {
		out.Known = append(out.Known, e)
	}
	sort.Slice(out.Known, func(i, j int) bool { return key(out.Known[i]) < key(out.Known[j]) })
	return out
}

// Marshal is the file form of k: indented JSON with a final newline.
func (k Known) Marshal() ([]byte, error) {
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
