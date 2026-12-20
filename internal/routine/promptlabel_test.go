package routine

import (
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPromptLabel(t *testing.T) {
	cases := []struct{ prompt, want string }{
		// Routine prompts, from Classify.
		{"yes", LabelConfirm},
		{"ok, continue", LabelConfirm},
		{"go ahead", LabelConfirm},
		{"commit and push", LabelConfirm},
		{"thanks, keep going", LabelConfirm},
		{"run the tests", LabelRunTests},
		{"rerun tests please", LabelRunTests},
		{"lint it", LabelRunTests},
		{"build", LabelRunTests},
		// Corrections are fix.
		{"no, that's wrong", LabelFix},
		{"still failing", LabelFix},
		{"try again", LabelFix},
		// Code-writing verbs, after polite or framing words.
		{"fix the login bug", LabelFix},
		{"please can you fix the race in the scheduler?", LabelFix},
		{"debug why the server hangs on shutdown", LabelFix},
		{"the parser test fails on empty input", LabelFix},
		{"refactor the config loader into two packages", LabelRefactor},
		{"ok now rename Foo to Bar everywhere", LabelRefactor},
		{"clean up the handlers", LabelRefactor},
		{"find where the cache key is built", LabelExplore},
		{"look into how sessions are stored", LabelExplore},
		{"could you show me the call sites of Open", LabelExplore},
		// Questions.
		{"how does the gateway pick a model?", LabelQuestion},
		{"why is this slow", LabelQuestion},
		{"explain the retry logic", LabelQuestion},
		{"can you explain what Pin does", LabelQuestion},
		{"is this thread-safe?", LabelQuestion},
		{"the docs say X, is that right?", LabelQuestion},
		{"why does the build crash?", LabelQuestion},
		// Other.
		{"add a --json flag to trove status", LabelOther},
		{"implement the export command", LabelOther},
		{"do the refactor we planned", LabelOther},
		{"", LabelOther},
		{"   ", LabelOther},
		{"/compact", LabelOther},
		{"corrige el error en el analizador", LabelOther},
		{"修复登录错误", LabelOther},
		{"Behebe den Fehler im Parser bitte", LabelOther},
		{"\xff\xfe", LabelOther},
	}
	for _, c := range cases {
		if got := PromptLabel(c.prompt); got != c.want {
			t.Errorf("PromptLabel(%q) = %q, want %q", c.prompt, got, c.want)
		}
	}
}

// Every label is a fixed word from Labels, so nothing of the prompt can leave through it (rule 7).
func TestLabelsAreFixedWords(t *testing.T) {
	word := regexp.MustCompile(`^[a-z_]+$`)
	known := map[string]bool{}
	for _, l := range Labels {
		if !word.MatchString(l) || known[l] {
			t.Errorf("label %q is not a fixed word or is listed twice", l)
		}
		known[l] = true
	}
	for _, p := range []string{"yes", "fix it", "why?", "secret-marker-123 fix", strings.Repeat("x", 5000)} {
		if l := PromptLabel(p); !known[l] {
			t.Errorf("PromptLabel(%q) = %q, not in Labels", p, l)
		}
	}
	for _, n := range []int{0, 79, 80, 319, 320, 1279, 1280, 5119, 5120, 1 << 20} {
		if b := LengthBucket(n); !word.MatchString(b) {
			t.Errorf("LengthBucket(%d) = %q", n, b)
		}
	}
}

func TestLengthBucket(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{{0, "tiny"}, {79, "tiny"}, {80, "short"}, {319, "short"}, {320, "medium"}, {1279, "medium"}, {1280, "long"}, {5119, "long"}, {5120, "huge"}} {
		if got := LengthBucket(c.n); got != c.want {
			t.Errorf("LengthBucket(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

// The plan's budget: under 1 ms on a 10 KB prompt. The best of five batches is checked: a loaded CI machine or the
// race detector only ever adds time, so the fastest batch is the closest to the function's own cost.
func TestPromptLabelIsFastOnALongPrompt(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("timing test")
	}
	p := "please fix the flaky test in the scheduler " + strings.Repeat("and here is a long log line with numbers 12345 ", 220)
	if len(p) < 10<<10 {
		t.Fatalf("prompt is %d bytes", len(p))
	}
	const batches, n = 5, 50
	best := time.Duration(math.MaxInt64)
	for b := 0; b < batches; b++ {
		start := time.Now()
		for i := 0; i < n; i++ {
			_ = PromptLabel(p)
		}
		best = min(best, time.Since(start)/n)
	}
	if best > time.Millisecond {
		t.Errorf("PromptLabel took %v on a %d-byte prompt, want under 1ms", best, len(p))
	}
}

func TestPromptLabelIsDeterministic(t *testing.T) {
	for _, p := range []string{"fix the bug", "why?", "yes", "refactor x"} {
		if a, b := PromptLabel(p), PromptLabel(p); a != b {
			t.Errorf("%q: %q then %q", p, a, b)
		}
	}
}

func FuzzPromptLabel(f *testing.F) {
	for _, s := range []string{"yes", "fix the bug", "how?", "", "\xff", "修复", strings.Repeat("a ", 3000)} {
		f.Add(s)
	}
	known := map[string]bool{}
	for _, l := range Labels {
		known[l] = true
	}
	f.Fuzz(func(t *testing.T, s string) {
		if l := PromptLabel(s); !known[l] {
			t.Errorf("PromptLabel(%q) = %q", s, l)
		}
		_ = LengthBucket(len(s))
	})
}
