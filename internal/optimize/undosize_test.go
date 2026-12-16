package optimize

import (
	"context"
	"testing"

	"github.com/usetrove/trove/internal/config"
)

// The read limit's extra read carries what it put back, estimated as the limit estimates what it kept out: 60 bytes
// a line, never more than the file past the offset, never more than the agent's read cap.
func TestReadLimitExtraReadCarriesItsSize(t *testing.T) {
	capB, _ := outputCapBytes("Read", DefaultBytesPerToken)
	const file = 100_000
	stat := func(path string, limit int, hash bool) (FileStat, bool) {
		if path != "/big.go" {
			return FileStat{}, false
		}
		return statOf(file, 1, limit), true
	}
	cases := []struct {
		name   string
		input  string
		want   int64
		counts bool
	}{
		{"the next 400 lines", `{"file_path":"/big.go","offset":401,"limit":400}`, 400 * bytesPerLine, true},
		{"the rest from an offset", `{"file_path":"/big.go","offset":401}`, file - 400*bytesPerLine, true},
		{"a limit past the end stops at the file", `{"file_path":"/big.go","offset":1001,"limit":2000}`, file - 1000*bytesPerLine, true},
		{"a whole read is capped at the agent's read cap", `{"file_path":"/big.go","offset":1,"limit":100000}`, min(file, capB), true},
		{"an unreadable file is sized by its lines", `{"file_path":"/gone.go","offset":401,"limit":300}`, 300 * bytesPerLine, true},
		{"inside the first 400 lines: not an extra read", `{"file_path":"/big.go","offset":10,"limit":20}`, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newMemLedger()
			for _, p := range []string{"/big.go", "/gone.go"} {
				l.Put(limitedKey(p), ReadEntry{Prompt: 1})
			}
			s := Session{Ledger: l, Mode: config.StateOn, Stat: stat}
			_, rep := ReadLimit{}.TransformInput(context.Background(), ToolCall{Name: "Read", Input: []byte(c.input)}, s)
			if !c.counts {
				if rep.Decision != nil {
					t.Fatalf("counted: %+v", rep.Decision)
				}
				return
			}
			if rep.Decision == nil || rep.Decision.Kind != KindExtraRead {
				t.Fatalf("decision %+v", rep.Decision)
			}
			if rep.Decision.Bytes != c.want || rep.Decision.Tokens != EstTokensAt(c.want, DefaultBytesPerToken) {
				t.Fatalf("size %d bytes / %d tokens, want %d bytes", rep.Decision.Bytes, rep.Decision.Tokens, c.want)
			}
		})
	}
}

// The outline's extra read is the whole output that went through, measured.
func TestReadOutlineExtraReadCarriesTheOutputSize(t *testing.T) {
	l := newMemLedger()
	l.Put(OutlinedKey("/big.go"), ReadEntry{Prompt: 1})
	text := "package big\n" + string(make([]byte, 50_000))
	call := ToolCall{Name: "Read", Input: []byte(`{"file_path":"/big.go"}`)}
	_, rep := ReadOutline{}.TransformOutput(context.Background(), call, ToolOutput{Parts: []Part{{Text: text}}}, Session{Ledger: l, Mode: config.StateOn})
	if rep.Decision == nil || rep.Decision.Kind != KindExtraRead || rep.Decision.Bytes != int64(len(text)) || rep.Decision.Tokens != EstTokensAt(int64(len(text)), DefaultBytesPerToken) {
		t.Fatalf("decision %+v, want %d bytes", rep.Decision, len(text))
	}
}
