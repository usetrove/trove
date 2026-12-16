package optimize

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
)

// memStore is a recovery store in memory, for Session.Keep and Session.Recall.
type memStore struct{ m map[string]string }

func (m *memStore) keep(text string) (string, error) {
	if m.m == nil {
		m.m = map[string]string{}
	}
	id := recoveryID(text)
	m.m[id] = text
	return id, nil
}

func (m *memStore) recall(id string) (string, bool) { t, ok := m.m[id]; return t, ok }

// pyFile is a source file of n small functions, about 60 bytes a line.
func pyFile(n int, change map[int]string) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		body := fmt.Sprintf("    return total_%d * rate + adjustment_for_case(%d)", i, i)
		if c, ok := change[i]; ok {
			body = c
		}
		fmt.Fprintf(&b, "def price_%d(total_%d, rate):\n%s\n\n", i, i, body)
	}
	return b.String()
}

type deltaRig struct {
	l   *memLedger
	st  *memStore
	now time.Time
}

func newDeltaRig() *deltaRig {
	return &deltaRig{l: newMemLedger(), st: &memStore{}, now: time.Unix(1_800_000_000, 0)}
}

func (r *deltaRig) read(t *testing.T, text string, isErr bool, mode string) (string, Report) {
	t.Helper()
	s := Session{Ledger: r.l, Now: r.now, Mode: mode, Keep: r.st.keep, Recall: r.st.recall}
	out := ToolOutput{Parts: []Part{{Text: text}}, IsError: isErr}
	res, rep := DeltaReread{}.TransformOutput(context.Background(), readCall("/repo/pricing.py", 0, 0), out, s)
	return res.Parts[0].Text, rep
}

// The four cases the prompt names, in one session: a first read, an unchanged re-read, a small change, a large
// change and a deleted file.
func TestDeltaReread(t *testing.T) {
	v1 := pyFile(120, nil)
	small := pyFile(120, map[int]string{40: "    return round(total_40 * rate, 2)"})
	large := pyFile(120, func() map[int]string {
		c := map[int]string{}
		for i := 0; i < 120; i += 2 {
			c[i] = fmt.Sprintf("    raise NotImplementedError(%d)", i)
		}
		return c
	}())

	r := newDeltaRig()
	if got, rep := r.read(t, v1, false, config.StateOn); got != v1 || rep.Name != "" {
		t.Fatal("a first read must come through whole")
	}
	if r.st.m[recoveryID(v1)] != v1 {
		t.Fatal("the version the agent saw must be kept in the recovery store")
	}
	for k, e := range r.l.m {
		if strings.Contains(k, "pricing") || e.Sum != recoveryID(v1) {
			t.Errorf("the ledger must hold only hashes: %q %+v", k, e)
		}
	}

	t.Run("unchanged", func(t *testing.T) {
		if got, rep := r.read(t, v1, false, config.StateOn); got != v1 || rep.Name != "" {
			t.Fatal("an unchanged re-read is hook_repeat_read's; this one must leave it alone")
		}
	})

	t.Run("small change", func(t *testing.T) {
		r.l.prompts = 4
		r.now = r.now.Add(5 * time.Minute)
		got, rep := r.read(t, small, false, config.StateOn)
		if rep.Name != config.OptimizerHookDeltaReread || len(rep.Originals) != 1 || rep.Originals[0] != small {
			t.Fatalf("report %+v", rep)
		}
		lines := strings.Split(got, "\n")
		if !deltaMarker.MatchString(lines[0]) || !strings.Contains(lines[0], "at prompt #1 (about 5 min ago)") {
			t.Fatalf("note: %q", lines[0])
		}
		for _, want := range []string{"--- pricing.py", "+++ pricing.py", "-    return total_40 * rate + adjustment_for_case(40)", "+    return round(total_40 * rate, 2)"} {
			if !containsLine(lines, want) {
				t.Errorf("diff lacks %q:\n%s", want, got)
			}
		}
		if len(got)*100 >= len(small)*deltaMaxPercent {
			t.Errorf("%d bytes for a %d-byte file", len(got), len(small))
		}
		if ids := DeltaIDs(got); len(ids) != 1 || ids[0] != recoveryID(small) || r.st.m[ids[0]] != small {
			t.Errorf("the note must name the current file, kept byte for byte: %v", ids)
		}
		// The diff applies to what the agent saw: replaying it on v1 gives the current file.
		if applyUnified(t, v1, got) != small {
			t.Error("the diff does not turn the earlier version into the current one")
		}
	})

	t.Run("large change", func(t *testing.T) {
		if got, rep := r.read(t, large, false, config.StateOn); got != large || rep.Name != "" {
			t.Fatal("a diff of 40% or more of the file must give the whole file")
		}
		// The whole file was seen, so it is the version the next read is compared with.
		if e := r.l.m[(Session{}).seenKey("/repo/pricing.py")]; e.Sum != recoveryID(large) {
			t.Error("the whole file the agent saw must become the version to compare with")
		}
	})

	t.Run("file deleted", func(t *testing.T) {
		if got, _ := r.read(t, "File does not exist.", true, config.StateOn); got != "File does not exist." {
			t.Fatal("a failed read must reach the agent unchanged")
		}
		if len(r.l.m) != 0 {
			t.Fatalf("a deleted file's version must be forgotten: %v", r.l.m)
		}
		if got, rep := r.read(t, small, false, config.StateOn); got != small || rep.Name != "" {
			t.Fatal("a file made again after a deletion starts over: the whole file comes through")
		}
	})
}

// In shadow the agent gets the whole file, the saving is estimated, and versions are still kept, so the estimate
// can be made.
func TestDeltaRereadShadow(t *testing.T) {
	r := newDeltaRig()
	v1 := pyFile(120, nil)
	v2 := pyFile(120, map[int]string{7: "    return 0"})
	r.read(t, v1, false, config.StateShadow)
	_, rep := r.read(t, v2, false, config.StateShadow)
	if rep.Name != config.OptimizerHookDeltaReread {
		t.Fatalf("shadow must still report what it would do: %+v", rep)
	}
	if len(r.st.m) != 2 {
		t.Errorf("both versions must be kept in shadow too: %d", len(r.st.m))
	}
}

// What it never acts on: a ranged read, an outline the agent was shown instead of the file, a version that expired
// from the store, and a session without a store.
func TestDeltaRereadLeavesAlone(t *testing.T) {
	v1 := pyFile(120, nil)
	v2 := pyFile(120, map[int]string{3: "    return 1"})

	r := newDeltaRig()
	s := Session{Ledger: r.l, Now: r.now, Mode: config.StateOn, Keep: r.st.keep, Recall: r.st.recall}
	for i := 0; i < 2; i++ {
		res, rep := DeltaReread{}.TransformOutput(context.Background(), readCall("/repo/pricing.py", 10, 50), ToolOutput{Parts: []Part{{Text: v1}}}, s)
		if res.Parts[0].Text != v1 || rep.Name != "" || len(r.l.m) != 0 {
			t.Fatal("a ranged read is never recorded or diffed")
		}
	}

	outlined := "[Trove: this file is large (9 lines, 9 bytes), so only its outline is shown. full file sha256:0123456789abcdef]\nfunc F 1-3\n"
	if got, _ := r.read(t, outlined, false, config.StateOn); got != outlined || len(r.l.m) != 0 {
		t.Fatal("an outline is not the file: nothing may be recorded")
	}

	r.read(t, v1, false, config.StateOn)
	r.st.m = nil // the earlier version expired
	if got, rep := r.read(t, v2, false, config.StateOn); got != v2 || rep.Name != "" {
		t.Fatal("without the earlier version the whole file must come through")
	}

	res, rep := DeltaReread{}.TransformOutput(context.Background(), readCall("/repo/pricing.py", 0, 0), ToolOutput{Parts: []Part{{Text: v1}}}, Session{Ledger: newMemLedger(), Mode: config.StateOn})
	if res.Parts[0].Text != v1 || rep.Name != "" {
		t.Fatal("without a store it does nothing")
	}
}

// Through the engine with a real store on disk: on stores the current file before the diff leaves, and the version
// kept for the next read is the file's own bytes.
func TestDeltaRereadThroughTheEngine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pricing.py")
	v1 := pyFile(120, nil)
	v2 := pyFile(120, map[int]string{60: "    return -1"})
	st, l, store := &memStore{}, newMemLedger(), &memRecovery{}
	cfg := config.Default()
	cfg.Optimize.BudgetMS = 1000
	cfg.Optimizers[config.OptimizerHookDeltaReread] = config.StateOn
	e := New(Options{Config: cfg, Getenv: func(string) string { return "" }, Recovery: store})
	only := func(n string) string {
		if n == config.OptimizerHookDeltaReread {
			return config.StateOn
		}
		return config.StateOff
	}
	s := Session{State: only, Ledger: l, Keep: st.keep, Recall: st.recall}
	for i, v := range []string{v1, v2} {
		if err := os.WriteFile(path, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		out, reps := e.TransformToolOutput(context.Background(), readCall(path, 0, 0), ToolOutput{Parts: []Part{{Text: v}}}, s)
		if i == 0 {
			if out.Parts[0].Text != v1 || len(reps) != 0 {
				t.Fatalf("first read: %+v", reps)
			}
			continue
		}
		if len(reps) != 1 || !reps[0].Changed || reps[0].BytesRemoved <= 0 || reps[0].State != config.StateOn {
			t.Fatalf("reports %+v", reps)
		}
		if store.got[recoveryID(v2)] != v2 || !strings.Contains(out.Parts[0].Text, "output_id="+recoveryID(v2)) {
			t.Fatal("the current file must be stored, byte for byte, under the id the note names")
		}
	}
}

// applyUnified applies a delta note's diff to old, for the test above. It checks every context and removed line.
func applyUnified(t *testing.T, old, note string) string {
	t.Helper()
	src := strings.SplitAfter(old, "\n")
	if src[len(src)-1] == "" {
		src = src[:len(src)-1]
	}
	var out []string
	pos := 0
	lines := strings.Split(note, "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if !strings.HasPrefix(l, "@@ -") {
			continue
		}
		var from, n int
		if _, err := fmt.Sscanf(l, "@@ -%d,%d", &from, &n); err != nil {
			t.Fatalf("hunk header %q: %v", l, err)
		}
		for pos < from-1 {
			out = append(out, src[pos])
			pos++
		}
		for i+1 < len(lines) && len(lines[i+1]) > 0 && strings.ContainsRune(" -+", rune(lines[i+1][0])) {
			i++
			h := lines[i]
			switch h[0] {
			case ' ', '-':
				if strings.TrimSuffix(src[pos], "\n") != h[1:] {
					t.Fatalf("line %d is %q, the diff says %q", pos+1, src[pos], h[1:])
				}
				if h[0] == ' ' {
					out = append(out, src[pos])
				}
				pos++
			case '+':
				out = append(out, h[1:]+"\n")
			}
		}
	}
	out = append(out, src[pos:]...)
	return strings.Join(out, "")
}
