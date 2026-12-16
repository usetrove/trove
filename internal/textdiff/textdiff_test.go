package textdiff

import (
	"fmt"
	"strings"
	"testing"
)

func TestUnified(t *testing.T) {
	for _, tc := range []struct{ name, old, updated, want string }{
		{"equal", "a\nb\n", "a\nb\n", ""},
		{"one change", "a\nb\nc\n", "a\nB\nc\n", "--- f\n+++ f\n@@ -1,3 +1,3 @@\n a\n-b\n+B\n c\n"},
		{"added at the end", "a\n", "a\nb\n", "--- f\n+++ f\n@@ -1,1 +1,2 @@\n a\n+b\n"},
		{"from empty", "", "a\n", "--- f\n+++ f\n@@ -0,0 +1,1 @@\n+a\n"},
		{"no final newline", "a\nb", "a\nc", "--- f\n+++ f\n@@ -1,2 +1,2 @@\n a\n-b\n\\ No newline at end of file\n+c\n\\ No newline at end of file\n"},
	} {
		if got := Unified("f", []byte(tc.old), []byte(tc.updated)); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
}

// UnifiedWithin refuses, without computing, a change whose alignment would need more cells than allowed; Unified
// lists such a change as removed and added instead.
func TestUnifiedWithinRefusesLargeWork(t *testing.T) {
	var a, b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&a, "old %d\n", i)
		fmt.Fprintf(&b, "new %d\n", i)
	}
	if _, ok := UnifiedWithin("f", []byte(a.String()), []byte(b.String()), 300*300-1); ok {
		t.Error("300 x 300 changed lines is past a bound of 89,999 cells")
	}
	if d, ok := UnifiedWithin("f", []byte(a.String()), []byte(b.String()), 300*300); !ok || !strings.Contains(d, "-old 0\n") {
		t.Error("at the bound the diff is computed")
	}
}
