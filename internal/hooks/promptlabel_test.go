package hooks

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

func promptInput(t *testing.T, r *rig, id, prompt string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": sessionID, "prompt_id": id, "hook_event_name": "UserPromptSubmit",
		"cwd": r.files, "permission_mode": "default", "prompt": prompt})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The prompt-submit hook writes the label and length bucket of each prompt that goes through, and nothing else of it.
func TestPromptLabelIsWrittenToTheJournal(t *testing.T) {
	cases := []struct{ prompt, want string }{
		{"fix the flaky scheduler test", "fix tiny"},
		{"why is the cache cold after a resume?", "question tiny"},
		{"run the tests", "run_tests tiny"},
		{"refactor the loader " + strings.Repeat("so that it is split into smaller parts ", 10), "refactor medium"},
	}
	for i, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			r := newRig(t, map[string]string{})
			r.start()
			if out, code := r.run(EventPromptSubmit, promptInput(t, r, "p"+string(rune('a'+i)), c.prompt)); code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			if got := loadSession(r.dir, r.key()).LastLabel; got != c.want {
				t.Errorf("journal label = %q, want %q", got, c.want)
			}
		})
	}
}

// A prompt with a unique marker leaves no trace of its text anywhere in the data folder: the journal, the spool,
// the hook events, the snapshot. The prompt-reading hooks are on, so every path that sees the prompt runs.
func TestNoPromptTextOnDisk(t *testing.T) {
	const marker = "zq-unique-marker-7f3a91"
	r := newRig(t, map[string]string{
		config.OptimizerHookRoutineSteer:      stateOn,
		config.OptimizerHookColdResume:        stateOn,
		config.OptimizerHookSessionCheckpoint: stateOn,
	})
	r.start()
	for i, p := range []string{
		"fix the bug in " + marker,
		"why does " + marker + " fail?",
		marker,
		"yes " + marker,
		strings.Repeat(marker+" ", 500),
	} {
		if out, code := r.run(EventPromptSubmit, promptInput(t, r, "p"+string(rune('a'+i)), p)); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	}
	if got := loadSession(r.dir, r.key()).LastLabel; got == "" {
		t.Fatal("no label was written, so the test did not exercise the label path")
	}
	files := 0
	err := filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(p) //nolint:gosec // a file the test's own data folder holds
		if err != nil {
			return err
		}
		if strings.Contains(string(b), marker) || strings.Contains(string(b), "7f3a91") {
			t.Errorf("%s holds prompt text", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("the data folder is empty, so nothing was checked")
	}
}

// The journal reader keeps only known labels and buckets, so a damaged or tampered line cannot carry text back in.
func TestLabelLineAcceptsOnlyFixedWords(t *testing.T) {
	for _, c := range []struct {
		line string
		ok   bool
	}{
		{"L fix tiny", true},
		{"L question huge", true},
		{"L fix-the-bug tiny", false},
		{"L fix enormous", false},
		{"L fix", false},
		{"L fix tiny extra", false},
	} {
		if _, ok := parseOp([]byte(c.line)); ok != c.ok {
			t.Errorf("parseOp(%q) ok = %v, want %v", c.line, ok, c.ok)
		}
	}
}

// Compacting the journal keeps the latest label.
func TestCompactKeepsTheLatestLabel(t *testing.T) {
	dir := t.TempDir()
	st := loadSession(dir, "k")
	st.do(op{T: "label", L: "fix tiny"})
	st.do(op{T: "label", L: "question short"})
	if err := st.save(dir, "k"); err != nil {
		t.Fatal(err)
	}
	if err := loadSession(dir, "k").compact(dir, "k"); err != nil {
		t.Fatal(err)
	}
	if got := loadSession(dir, "k").LastLabel; got != "question short" {
		t.Errorf("after compact LastLabel = %q", got)
	}
}
