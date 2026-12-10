package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/recovery"
)

// The golden files hold the summary trove_run returns for each fixture in testdata/runsummary (made-up output shaped
// like the real tools'). Regenerate with UPDATE_GOLDEN=1 after reviewing the change.
func TestRunSummaryGolden(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("testdata", "runsummary", "*.txt"))
	if err != nil || len(paths) < 5 {
		t.Fatalf("fixtures: %v %v", paths, err)
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".txt")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(p) //nolint:gosec // test fixture
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) < summaryMinBytes {
				t.Fatalf("fixture is %d bytes, under the %d-byte threshold", len(raw), summaryMinBytes)
			}
			got := runSummary(string(raw), recovery.ID(raw))
			if len(got) > len(raw)/3 {
				t.Errorf("summary is %d bytes of %d", len(got), len(raw))
			}
			if runSummary(string(raw), recovery.ID(raw)) != got {
				t.Error("the same output must give the same summary")
			}
			golden := filepath.Join("testdata", "runsummary", name+".golden")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden) //nolint:gosec // test fixture
			if err != nil {
				t.Fatalf("%v (run with UPDATE_GOLDEN=1 to create it)", err)
			}
			if got != string(want) {
				t.Errorf("summary changed; review it, then run with UPDATE_GOLDEN=1\n%s", got)
			}
		})
	}
}

// The summary keeps what the prompt asks for: the first error even when hundreds of passing lines follow it, the
// runner's own result line, and the last lines.
func TestRunSummaryKeepsTheFirstErrorAndTheEnd(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		want    []string
	}{
		{"go_test_early_failure", []string{"first error (line 43):", "    cart_test.go:41: total = 1999, want 2000", "--- FAIL: TestCartTotal (0.00s)", "tests: 320 passed, 1 failed, 1 skipped", "FAIL\tgithub.com/acme/shop/internal/cart\t0.412s"}},
		{"pytest_failure", []string{"E       assert 1999 == 2000", "runner summary: ============= 1 failed, 259 passed, 1 warning in 12.04s =============", "FAILED tests/test_api.py::test_checkout - assert 1999 == 2000"}},
		{"cargo_test_pass", []string{"first error: none found", "tests: 398 passed, 0 failed, 2 skipped", "runner summary: test result: ok. 398 passed"}},
		{"build_warnings_only", []string{"0 lines report a failure, 6 a warning", "Build finished: 400 objects, 4 warnings.", "[… "}},
		{"failure_in_tail", []string{"first error (line 601): in the last lines below", "Error: batch 600 failed: connection reset by peer"}},
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", "runsummary", tc.fixture+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		got := runSummary(string(raw), recovery.ID(raw))
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: summary lacks %q:\n%s", tc.fixture, w, got)
			}
		}
	}
}

// Through trove_run: a big passing output is summarized too, and the recovery store returns its exact bytes.
func TestRunSummarizesBigPassingOutputAndStoresItExactly(t *testing.T) {
	r := runProject(t, map[string][]string{"test": {"bigpass"}}, nil)
	blob := &memBlob{}
	got, err := Run(context.Background(), r, blob, allowAll{}, RunArgs{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	raw := bigPassingOutput()
	id := recovery.ID([]byte(raw))
	if !strings.HasPrefix(got, "test: PASS") || !strings.Contains(got, "trove_fetch_full output_id="+id) || !strings.Contains(got, "output_id: "+id) {
		t.Fatalf("result:\n%s", got)
	}
	if string(blob.data[id]) != raw {
		t.Fatal("the stored output must be the command's own, byte for byte")
	}
	if len(got)*5 > len(raw) {
		t.Errorf("result %d bytes vs raw %d", len(got), len(raw))
	}
}

// Under the threshold nothing changes: the output comes back whole or condensed, as before.
func TestRunSmallOutputIsNotSummarized(t *testing.T) {
	r := runProject(t, map[string][]string{"test": {"pass"}}, nil)
	got, err := Run(context.Background(), r, &memBlob{}, allowAll{}, RunArgs{Name: "test"})
	if err != nil || strings.Contains(got, "summarized") || !strings.Contains(got, "ok  \texample/pkg") {
		t.Fatalf("%v\n%s", err, got)
	}
}
