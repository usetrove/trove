package config

import (
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestTriggersParseAndValidate(t *testing.T) {
	cases := []struct {
		name, toml string
		want       string // "" when valid, else a piece of the error
	}{
		{"valid", "[triggers.hook_output_preview]\ntools = [\"Bash\", \"mcp\"]\nmin_output_bytes = 20000\nlabels = [\"explore\", \"other\"]\n", ""},
		{"empty", "[triggers.hook_output_dedup]\n", ""},
		{"unknown label", "[triggers.hook_output_dedup]\nlabels = [\"debug\"]\n", `labels contains "debug"`},
		{"negative size", "[triggers.hook_output_dedup]\nmin_output_bytes = -1\n", "min_output_bytes is -1"},
		{"empty tool", "[triggers.hook_output_dedup]\ntools = [\"\"]\n", "empty name"},
		{"bad name", "[triggers.\"Hook Dedup\"]\n", "not a valid optimizer name"},
	}
	for _, c := range cases {
		cfg := Default()
		if err := toml.Unmarshal([]byte(c.toml), &cfg); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		err := cfg.Validate()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: error %v, want one containing %q", c.name, err, c.want)
		}
	}
	cfg := Default()
	if err := toml.Unmarshal([]byte("[triggers.hook_output_preview]\ntools = [\"Bash\"]\nmin_output_bytes = 5\nlabels = [\"fix\"]\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	got := cfg.Triggers["hook_output_preview"]
	if len(got.Tools) != 1 || got.Tools[0] != "Bash" || got.MinOutputBytes != 5 || len(got.Labels) != 1 || got.Labels[0] != "fix" {
		t.Errorf("parsed %+v", got)
	}
}
