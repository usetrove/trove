package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/optimize"
	"github.com/usetrove/trove/internal/recovery"
)

const rwDelta = config.OptimizerHookDeltaReread

func deltaRig(t *testing.T, state string) *rig {
	t.Helper()
	noClock(t)
	r := newRig(t, nil)
	r.snapshot(Snapshot{States: map[string]string{rwDelta: state}, TroveRun: true})
	r.allow(Capability{Tool: "Read", OutputRewrite: CapYes})
	r.start()
	return r
}

// srcFile is a Go file of n small functions; change replaces function i's body.
func srcFile(n int, change map[int]string) string {
	var b strings.Builder
	b.WriteString("package pricing\n\n")
	for i := 0; i < n; i++ {
		body := fmt.Sprintf("\treturn total*%d + adjustment(%d)", i+1, i)
		if c, ok := change[i]; ok {
			body = c
		}
		fmt.Fprintf(&b, "func Price%d(total int) int {\n%s\n}\n\n", i, body)
	}
	return b.String()
}

func readContent(t *testing.T, out string) string {
	t.Helper()
	var resp struct {
		File struct {
			Content string `json:"content"`
		} `json:"file"`
	}
	if err := json.Unmarshal(parseOut(t, out).H.Output, &resp); err != nil {
		t.Fatal(err)
	}
	return resp.File.Content
}

func TestAChangedFileIsAnsweredWithADiffAndItsFetchIsCharged(t *testing.T) {
	r := deltaRig(t, "on")
	v1 := srcFile(100, nil)
	p := r.file("pricing.go", v1)
	if out, code := r.postReadContent(p, v1, 0, 0); code != 0 || out != "" {
		t.Fatalf("a first read must go through untouched: %d %q; log: %s", code, out, r.hookLog())
	}
	v2 := srcFile(100, map[int]string{50: "\treturn 0"})
	if err := os.WriteFile(p, []byte(v2), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := r.postReadContent(p, v2, 0, 0)
	if code != 0 || out == "" {
		t.Fatalf("code %d output %q; log: %s", code, out, r.hookLog())
	}
	got := readContent(t, out)
	if !strings.Contains(got, "+\treturn 0") || !strings.Contains(got, "-\treturn total*51 + adjustment(50)") || len(got) > len(v2)/4 {
		t.Fatalf("content is not the diff:\n%s", got)
	}
	ids := optimize.DeltaIDs(got)
	if len(ids) != 1 {
		t.Fatalf("no recovery id in %q", got)
	}
	rec, err := recovery.Open(filepath.Join(r.dir, "recovery"), recovery.Options{MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if whole, _, err := rec.Get(ids[0], 0, 0); err != nil || whole != v2 {
		t.Fatalf("the whole current file must be fetchable byte for byte: %v", err)
	}
	// Rule 7: the contents are in the recovery store only; the session ledger holds hashes.
	led, _ := os.ReadFile(sessionPath(r.dir, r.key()))
	if strings.Contains(string(led), "Price50") || strings.Contains(string(led), "pricing.go") {
		t.Fatal("the session ledger must not hold file contents or paths")
	}
	if k := strings.Join(r.kinds(), ","); k != rwDelta+":rewritten" {
		t.Fatalf("events = %s", k)
	}
	r.fetch(ids[0])
	n := 0
	for _, e := range r.events() {
		if e.Kind == KindFetchedBack && e.Hook == rwDelta {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("a fetch of the whole file must be charged once: %v", r.kinds())
	}
}

func TestDeltaRereadShadowSendsTheWholeFile(t *testing.T) {
	r := deltaRig(t, "shadow")
	v1 := srcFile(100, nil)
	p := r.file("pricing.go", v1)
	r.postReadContent(p, v1, 0, 0)
	v2 := srcFile(100, map[int]string{3: "\treturn 1"})
	if out, _ := r.postReadContent(p, v2, 0, 0); out != "" {
		t.Fatalf("shadow changed the read: %q", out)
	}
	if k := strings.Join(r.kinds(), ","); k != rwDelta+":would_rewrite" {
		t.Fatalf("events = %s", k)
	}
}
