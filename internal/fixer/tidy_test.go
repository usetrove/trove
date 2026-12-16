package fixer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanTidyRules(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"a repeated instruction is removed, the first kept",
			"- Always run the linter before committing.\n- Other.\n- always run the linter before committing\n",
			"- Always run the linter before committing.\n- Other.\n"},
		{"short lines, table rows and code are not compared",
			"- Go\n- Go\n| a long table cell that repeats |\n| a long table cell that repeats |\n```\nmake test && make lint again\nmake test && make lint again\n```\n",
			"- Go\n- Go\n| a long table cell that repeats |\n| a long table cell that repeats |\n```\nmake test && make lint again\nmake test && make lint again\n```\n"},
		{"an empty section, and a parent left with only empty children",
			"# T\n\nText.\n\n## Empty\n\n## Parent\n### Child\n\n## Kept\nBody.\n",
			"# T\n\nText.\n\n## Kept\nBody.\n"},
		{"a section emptied by a repeat goes too",
			"# T\n- Never edit the generated files by hand.\n## Again\n- Never edit the generated files by hand.\n",
			"# T\n- Never edit the generated files by hand.\n"},
		{"runs of blank lines become one, except in code",
			"a\n\n\n\nb\n```\n\n\n```\n",
			"a\n\nb\n```\n\n\n```\n"},
	}
	for _, c := range cases {
		b := []byte(c.in)
		p := planTidy(Lines(b))
		var drop []LineRange
		for i, d := range p.drop {
			if d {
				drop = append(drop, LineRange{i, i + 1})
			}
		}
		if got := string(DeleteLines(b, drop)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestContextTidyFix(t *testing.T) {
	dir := t.TempDir()
	rep := strings.Repeat("- Keep functions short and test every change you make.\n", 4)
	if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("# P\n\n"+rep+"\n## Empty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &Env{ProjectDir: dir}
	fs, err := DetectKind(context.Background(), e, ContextTidy)
	if err != nil || len(fs) != 1 {
		t.Fatalf("%v %v", fs, err)
	}
	f := fs[0]
	if !f.Suggestion || !f.Applicable() || f.ResentTokensPerRequest <= 0 || f.ResentLabel != "estimated" || !strings.HasPrefix(f.ID, "tidy-") ||
		!strings.Contains(f.Diff, "-## Empty") || len(f.Evidence) != 5 || f.Tier != "T2" {
		t.Fatalf("%+v", f)
	}
	all, _ := Detect(context.Background(), e)
	if Find(all, f.ID) == nil {
		t.Error("Detect does not plan the same id, so `trove apply` could not find it")
	}
	if _, err := DetectKind(context.Background(), e, MCPPrune); err == nil {
		t.Error("a kind that cannot run alone was run")
	}
}
