package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "workflows", "s.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, text string
		publish    bool
		want       string // substring of the single expected problem; "" for none
		note       string // substring of the single expected note; "" for none
	}{
		{"no figures", "Trove runs locally.", false, "", ""},
		{"bare percent", "Saves 40% of tokens.", false, "outside", ""},
		{"bare dollars", "You spent $12.", false, "outside", ""},
		{"bare multiplier", "Runs 3x faster.", false, "outside", ""},
		{"bare token count", "Wasted 12k tokens.", false, "outside", ""},
		{"slot with real source", "Saves [MEASURED: median saving 40% — source: docs/workflows/s.json].", true, "", ""},
		{"slot missing source word", "[MEASURED: 40%]", false, "no `source:`", ""},
		{"slot source not a file", "[ESTIMATED: 5% — source: docs/workflows/nope.json]", false, "does not exist", ""},
		{"missing local file still fails in publish", "[ESTIMATED: 5% — source: docs/workflows/nope.json]", true, "does not exist", ""},
		{"placeholder ok in draft", "[MEASURED: 40% — source: results/<run>/s.json]", false, "", ""},
		{"placeholder fails publish", "[MEASURED: 40% — source: results/<run>/s.json]", true, "unresolved", ""},
		{"private source", "[MEASURED: 25% — source: trove-data:published/launch-3/report.md@78bec35542c4]", false, "",
			"private source, not checked: trove-data:published/launch-3/report.md@78bec35542c4"},
		{"private source passes publish", "[MEASURED: 25% — source: trove-data:published/launch-3/report.md@78bec35]", true, "",
			"private source, not checked"},
		{"private folder source", "[MEASURED: 25% — source: trove-data:published/launch-3/@78bec35542c4]", true, "", "not checked"},
		{"private placeholder fails publish", "[MEASURED: 25% — source: trove-data:published/<id>/report.md@<sha>]", true, "unresolved", ""},
		{"private source without commit", "[MEASURED: 25% — source: trove-data:published/launch-3/report.md]", false, "malformed private source", ""},
		{"private source with short commit", "[MEASURED: 25% — source: trove-data:published/report.md@78bec]", false, "malformed private source", ""},
		{"private source with non-hex commit", "[MEASURED: 25% — source: trove-data:published/report.md@main]", false, "malformed private source", ""},
		{"private source with absolute path", "[MEASURED: 25% — source: trove-data:/etc/report.md@78bec35542c4]", false, "malformed private source", ""},
		{"private source climbing out", "[MEASURED: 25% — source: trove-data:published/../x.md@78bec35542c4]", false, "malformed private source", ""},
		{"private source with no path", "[MEASURED: 25% — source: trove-data:@78bec35542c4]", false, "malformed private source", ""},
		{"code fences ignored", "```\ntrove --budget 50%\n```", false, "", ""},
		{"number without claim shape", "A 30 to 45 second demo of version 0.1.0.", false, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps, notes := check("d.md", tc.text, root, tc.publish)
			if tc.want == "" && len(ps) != 0 {
				t.Fatalf("want no problems, got %v", ps)
			}
			if tc.want != "" && (len(ps) != 1 || !strings.Contains(ps[0].msg, tc.want)) {
				t.Fatalf("want one problem containing %q, got %v", tc.want, ps)
			}
			if tc.note == "" && len(notes) != 0 {
				t.Fatalf("want no notes, got %v", notes)
			}
			if tc.note != "" && (len(notes) != 1 || !strings.Contains(notes[0].msg, tc.note)) {
				t.Fatalf("want one note containing %q, got %v", tc.note, notes)
			}
		})
	}
}
