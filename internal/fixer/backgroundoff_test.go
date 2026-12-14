package fixer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetJSONBool(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "{\n  \"k\": false\n}\n"},
		{"{\n  \"k\": true,\n  \"x\": 1\n}\n", "{\n  \"k\": false,\n  \"x\": 1\n}\n"},
		{"{\n  \"x\": 1\n}\n", "{\n  \"x\": 1,\n  \"k\": false\n}\n"},
	}
	for _, c := range cases {
		got, err := SetJSONBool([]byte(c.in), "k", false)
		if err != nil || string(got) != c.want {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
	if _, err := SetJSONBool([]byte(`{"k": "yes"}`), "k", false); err == nil {
		t.Error("a string value was overwritten")
	}
}

func TestBackgroundOff(t *testing.T) {
	cases := []struct {
		name, settings string
		want           bool
		updated        string
	}{
		{"no settings file: not created", "", false, ""},
		{"both on by default", "{\n  \"theme\": \"dark\"\n}\n", true,
			"{\n  \"theme\": \"dark\",\n  \"promptSuggestionEnabled\": false,\n  \"awaySummaryEnabled\": false\n}\n"},
		{"one already off", "{\n  \"promptSuggestionEnabled\": false\n}\n", true,
			"{\n  \"promptSuggestionEnabled\": false,\n  \"awaySummaryEnabled\": false\n}\n"},
		{"both off", `{"promptSuggestionEnabled": false, "awaySummaryEnabled": false}`, false, ""},
		{"not strict JSON", "{ // comment\n}", false, ""},
	}
	for _, c := range cases {
		dir := t.TempDir()
		if c.settings != "" {
			if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(c.settings), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		fs, _ := DetectKind(context.Background(), &Env{ClaudeDir: dir}, BackgroundOff)
		if (len(fs) == 1) != c.want {
			t.Fatalf("%s: %v", c.name, fs)
		}
		if c.want && (string(fs[0].updated) != c.updated || !fs[0].Suggestion || !strings.HasPrefix(fs[0].ID, "bg-")) {
			t.Errorf("%s: %q", c.name, fs[0].updated)
		}
	}
}
