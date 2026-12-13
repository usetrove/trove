package hookcaps

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite docs/hook-capabilities.json and known.json in canonical form")

// The shipped file is docs/hook-capabilities.json; the binary embeds a copy. They must be the same bytes, in the
// form the probe script writes, and every known entry must be a live result for one exact version.
func TestShippedFileIsTheDocsFileAndWellFormed(t *testing.T) {
	docs := filepath.Join("..", "..", "docs", "hook-capabilities.json")
	k := LoadKnown()
	if k.V != Version || len(k.Known) == 0 {
		t.Fatalf("the embedded record does not load: v=%d, %d known", k.V, len(k.Known))
	}
	canon, err := k.WithLive(nil).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		for _, p := range []string{docs, "known.json"} {
			if err := os.WriteFile(p, canon, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	d, err := os.ReadFile(docs)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(d, knownJSON) {
		t.Fatal("docs/hook-capabilities.json and internal/hookcaps/known.json differ; run: go test ./internal/hookcaps -run TestShippedFile -update")
	}
	if !bytes.Equal(knownJSON, canon) {
		t.Fatal("known.json is not in canonical form; run: go test ./internal/hookcaps -run TestShippedFile -update")
	}
	seen := map[string]bool{}
	for _, e := range k.Known {
		if e.Method != "live" || e.AgentVersion == "" || e.ProbedAt == "" || e.Evidence == "" || e.Tool == ToolPrompt {
			t.Errorf("known entry %+v must be a live result for one version, with evidence and a date", e)
		}
		key := e.Agent + "/" + e.AgentVersion + "/" + e.Tool
		if seen[key] {
			t.Errorf("%s is listed twice", key)
		}
		seen[key] = true
	}
	for _, e := range k.Documented {
		if e.Method == "live" || e.Method == "session" || e.Method == MethodShipped {
			t.Errorf("documented entry %s/%s claims a test (%s)", e.Agent, e.Tool, e.Method)
		}
	}
}

func TestShippedResultsAreForTheExactVersionOnly(t *testing.T) {
	listed := LoadKnown().Known[0]
	cases := []struct {
		name, agent, version string
		want                 bool
	}{
		{"the listed version", listed.Agent, listed.AgentVersion, true},
		{"a later version", listed.Agent, listed.AgentVersion + "1", false},
		{"a version prefix", listed.Agent, strings.TrimSuffix(listed.AgentVersion, listed.AgentVersion[len(listed.AgentVersion)-1:]), false},
		{"an unknown version", listed.Agent, "", false},
		{"another agent", "codex", listed.AgentVersion, false},
	}
	for _, c := range cases {
		got := Shipped(c.agent, c.version)
		if (len(got) > 0) != c.want {
			t.Errorf("%s: %d entries", c.name, len(got))
		}
		for _, e := range got {
			if e.Method != MethodShipped || !strings.HasPrefix(e.Evidence, "shipped with Trove") {
				t.Errorf("%s: %+v", c.name, e)
			}
		}
	}
}

// A listed version's shipped results count as tested; an unlisted one changes nothing, so its rewrites stay in
// shadow; the user's own result for the same version always wins; an old result for another version is replaced.
func TestApplyShipped(t *testing.T) {
	listed := LoadKnown().Known[0]
	ver, tool := listed.AgentVersion, listed.Tool
	own := Capability{Agent: "claude", AgentVersion: ver, Tool: tool, InputRewrite: No, OutputRewrite: No, Method: "session"}
	stale := Capability{Agent: "claude", AgentVersion: "1.0.0", Tool: tool, InputRewrite: No, OutputRewrite: No, Method: "live"}
	docs := Capability{Agent: "claude", Tool: tool, InputRewrite: Untested, OutputRewrite: Untested, Method: "docs"}
	prompt := Capability{Agent: "claude", Tool: ToolPrompt, Block: Yes, Method: "session"}
	other := Capability{Agent: "codex", Tool: "Bash", InputRewrite: Yes, Method: "live", AgentVersion: "9"}

	c, n := ApplyShipped(Capabilities{V: Version}, "claude", "0.0.0-unlisted")
	if n != 0 || len(c.Entries) != 0 || c.Supports("claude", tool, RewriteInput) {
		t.Fatalf("an unlisted version must change nothing: %d %+v", n, c)
	}
	c, n = ApplyShipped(Capabilities{V: Version, Entries: []Capability{docs, prompt, other}}, "claude", ver)
	if n != len(Shipped("claude", ver)) {
		t.Fatalf("applied %d", n)
	}
	if got := c.Supports("claude", tool, RewriteInput); got != (listed.InputRewrite == Yes) {
		t.Fatalf("a shipped %s input result must count: %v", tool, got)
	}
	if !c.Supports("claude", ToolPrompt, PromptBlock) || !c.Supports("codex", "Bash", RewriteInput) {
		t.Fatal("entries for other tools and agents must stay")
	}
	c, _ = ApplyShipped(Capabilities{V: Version, Entries: []Capability{own}}, "claude", ver)
	if e, _ := c.Find("claude", tool); e.Method != "session" || c.Supports("claude", tool, RewriteInput) {
		t.Fatalf("the user's own result for this version must win: %+v", e)
	}
	c, _ = ApplyShipped(Capabilities{V: Version, Entries: []Capability{stale}}, "claude", ver)
	if e, _ := c.Find("claude", tool); e.Method != MethodShipped || e.AgentVersion != ver {
		t.Fatalf("a result for another version must be replaced: %+v", e)
	}
}

func TestWithLiveShipsOnlyLiveVersionedResults(t *testing.T) {
	base := Known{V: Version, Known: []Capability{{Agent: "claude", AgentVersion: "2.0.0", Tool: "Bash", InputRewrite: Yes, Method: "live", Evidence: "old"}}}
	k := base.WithLive([]Capability{
		{Agent: "claude", AgentVersion: "2.0.0", Tool: "Bash", InputRewrite: No, Method: "live", Evidence: "new"},
		{Agent: "claude", AgentVersion: "2.0.1", Tool: "Read", InputRewrite: Yes, Method: "live", Evidence: "e"},
		{Agent: "claude", AgentVersion: "2.0.1", Tool: "Grep", InputRewrite: Yes, Method: "docs"},
		{Agent: "claude", AgentVersion: "", Tool: "Glob", InputRewrite: Yes, Method: "live"},
		{Agent: "claude", AgentVersion: "2.0.1", Tool: ToolPrompt, Block: Yes, Method: "live"},
	})
	if len(k.Known) != 2 || k.Known[0].Evidence != "new" || k.Known[1].Tool != "Read" {
		t.Fatalf("known = %+v", k.Known)
	}
}
