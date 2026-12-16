package fixer

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/usetrove/trove/internal/gateway/session"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestRepoLocalPath(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(base, "no-global"))
	repo := filepath.Join(base, "repo")
	sub := filepath.Join(repo, "a", "b")
	plain := filepath.Join(base, "plain")
	for _, d := range []string{sub, plain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "x")
	tree := filepath.Join(base, "tree")
	gitIn(t, repo, "worktree", "add", "-q", tree)
	local := func(d string) string { return filepath.Join(d, ".claude", "settings.local.json") }
	cases := []struct {
		name, home, start, want string
	}{
		{"repository root", base, repo, local(repo)},
		{"subfolder: the repository root", base, sub, local(repo)},
		{"worktree: the main checkout", base, tree, local(repo)},
		{"not a repository: stays", base, plain, local(plain)},
		{"root is the home folder: stays", repo, sub, local(sub)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := RepoLocalPath(&Env{Home: c.home}, c.start); got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestRepoSessionKeys(t *testing.T) {
	claude := t.TempDir()
	project := "/work/proj"
	dir := filepath.Join(claude, "projects", encodeProject(project))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"s1.jsonl", "s2.jsonl", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := RepoSessionKeys(&Env{ClaudeDir: claude, ProjectDir: project})
	if len(got) != 2 || !got[session.ClaudeCodeKey("s1")] || !got[session.ClaudeCodeKey("s2")] {
		t.Fatalf("keys %v", got)
	}
	if n := len(RepoSessionKeys(&Env{ClaudeDir: claude})); n != 0 {
		t.Fatalf("no folder: %d keys", n)
	}
}
