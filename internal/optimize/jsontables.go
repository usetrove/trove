package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/usetrove/trove/internal/config"
)

// JSONTables is the json_tables optimizer (technique C31): in a tool result that is one JSON document, every array of
// objects that all have the same keys and only plain values (strings, numbers, booleans, null) is written as a table:
// the keys once, then one line per object. Gateway only, API key only, like result_compactor.
//
// The idea comes from the public description of a table notation for language models (survey row 51, MIT-licensed
// spec, read 2026-12-13); no code was looked at (rule 13). This encoding is Trove's own and deliberately plainer:
// every key and every cell is written as a JSON value, so nothing new has to be learned to read it and a row decodes
// as the JSON array "[" + row + "]". That spec's authors say such a notation helps uniform arrays and that JSON may be
// smaller for nested or non-uniform data, so this acts only on uniform arrays and only when the result is clearly
// smaller than the minified JSON.
//
// Layout of the output:
//
//	[Trove: ...note...]
//	<the document as minified JSON, each table replaced by the string "@table N">
//	@table 1: <rows> rows; keys "k1","k2"
//	v1,v2
//	...
//
// Cache safety (rule 5): a pure function of the text, so a resent history gives the same bytes on every request.
type JSONTables struct {
	memo *spanMemo
}

// JSON table thresholds. Placeholders until a benchmark sets them.
const (
	tableMinBytes = 1024 // smallest tool-result text considered
	tableMinRows  = 3    // objects an array needs
	// tableMaxShare: the output must be at most this share of the minified JSON, or the text is left alone.
	tableMaxShare = 0.85
	tableRef      = "@table "
	tablesNote    = `[Trove: arrays of objects with the same keys are shown as tables below the JSON. The string "@table N" in the JSON stands for table N. A table gives its keys once, then one line per object with that object's values in the same order; keys and values are written as JSON values.]`
)

// Name implements Optimizer.
func (JSONTables) Name() string { return config.OptimizerJSONTables }

// Tier implements Optimizer.
func (JSONTables) Tier() Tier { return TierLossless }

// Points implements Capable: request-level only, in the gateway.
func (JSONTables) Points() []Point { return []Point{PointRequest} }

// OverheadTokens implements Capable: nothing is added to every request; the note is inside what it replaces.
func (JSONTables) OverheadTokens() int { return 0 }

// Applies implements Optimizer: any request with tool-result text.
func (JSONTables) Applies(r *Request, _ Session) bool { return ResultCompactor{}.Applies(r, Session{}) }

// Transform implements Optimizer.
func (j JSONTables) Transform(ctx context.Context, r *Request) (*Request, Report) {
	if err := r.Ensure(); err != nil {
		return r, Report{Err: err.Error()}
	}
	var edits []Edit
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			for _, sp := range b.Texts {
				if ctx.Err() != nil {
					return r, Report{Err: "time budget exceeded"}
				}
				if sp.Len() < tableMinBytes || sp.Len() > compactMaxBytes {
					continue
				}
				key := memoKey(r.Raw[sp.S:sp.E])
				if repl, known := j.memo.get(key); known {
					if repl != nil {
						edits = append(edits, Edit{Span: sp, New: repl})
					}
					continue
				}
				var repl []byte
				if s, ok := r.DecodeString(sp); ok {
					if out, ok := EncodeTables(s); ok {
						repl = EncodeString(out)
					}
				}
				j.memo.put(key, repl)
				if repl != nil {
					edits = append(edits, Edit{Span: sp, New: repl})
				}
			}
		}
	}
	out, err := r.Apply(edits)
	if err != nil {
		return r, Report{Err: err.Error()}
	}
	return out, Report{}
}

// uniformTable reports whether v is an array of at least tableMinRows objects with the same key set and only plain
// values (a JSON value as decodeJSON in mcptrim.go builds it, which keeps key order).
func uniformTable(v *jsonValue) bool {
	if v.kind != '[' || len(v.vals) < tableMinRows {
		return false
	}
	first := v.vals[0]
	if first.kind != '{' || len(first.keys) == 0 {
		return false
	}
	want := map[string]bool{}
	for _, k := range first.keys {
		if want[k] {
			return false // a repeated key cannot be a column
		}
		want[k] = true
	}
	for _, o := range v.vals {
		if o.kind != '{' || len(o.keys) != len(want) {
			return false
		}
		seen := map[string]bool{}
		for i, k := range o.keys {
			if !want[k] || seen[k] || o.vals[i].kind != 0 {
				return false
			}
			seen[k] = true
		}
	}
	return true
}

func field(o *jsonValue, k string) *jsonValue {
	for i, kk := range o.keys {
		if kk == k {
			return o.vals[i]
		}
	}
	return nil
}

// hasRef reports whether any string or key in the document contains the table reference, which would be ambiguous.
func hasRef(v *jsonValue) bool {
	if v.kind == 0 {
		return bytes.Contains(v.raw, []byte(tableRef))
	}
	for i, c := range v.vals {
		if (v.kind == '{' && strings.Contains(v.keys[i], tableRef)) || hasRef(c) {
			return true
		}
	}
	return false
}

func quoteKey(k string) string {
	b, _ := marshalNoEscape(k)
	return string(b)
}

type tableWriter struct {
	doc    bytes.Buffer
	tables []string
}

// write writes v as minified JSON, turning each uniform array into a table reference.
func (w *tableWriter) write(v *jsonValue) {
	switch {
	case v.kind == 0:
		w.doc.Write(v.raw)
	case uniformTable(v):
		cols := v.vals[0].keys
		num := len(w.tables) + 1
		qk := make([]string, len(cols))
		for i, k := range cols {
			qk[i] = quoteKey(k)
		}
		var t strings.Builder
		fmt.Fprintf(&t, "%s%d: %d rows; keys %s", tableRef, num, len(v.vals), strings.Join(qk, ","))
		for _, o := range v.vals {
			t.WriteByte('\n')
			for i, k := range cols {
				if i > 0 {
					t.WriteByte(',')
				}
				t.Write(field(o, k).raw)
			}
		}
		w.tables = append(w.tables, t.String())
		w.doc.WriteString(quoteKey(tableRef + strconv.Itoa(num)))
	default:
		end := byte(']')
		if v.kind == '{' {
			end = '}'
		}
		w.doc.WriteByte(v.kind)
		for i, c := range v.vals {
			if i > 0 {
				w.doc.WriteByte(',')
			}
			if v.kind == '{' {
				w.doc.WriteString(quoteKey(v.keys[i]))
				w.doc.WriteByte(':')
			}
			w.write(c)
		}
		w.doc.WriteByte(end)
	}
}

// EncodeTables returns s with its uniform arrays of objects written as tables, when s is one JSON object or array
// and the result is clearly smaller than the minified JSON. It is a pure function of s.
func EncodeTables(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if len(t) < tableMinBytes || (t[0] != '{' && t[0] != '[') || !json.Valid([]byte(t)) {
		return "", false
	}
	dec := json.NewDecoder(strings.NewReader(t))
	dec.UseNumber()
	root, err := decodeJSON(dec)
	if err != nil {
		return "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	if hasRef(root) {
		return "", false
	}
	var w tableWriter
	w.write(root)
	if len(w.tables) == 0 {
		return "", false
	}
	out := tablesNote + "\n" + w.doc.String() + "\n" + strings.Join(w.tables, "\n")
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(t)) != nil || float64(len(out)) > tableMaxShare*float64(compact.Len()) {
		return "", false
	}
	return out, true
}

// DecodeTables reverses EncodeTables: it returns the JSON document the tables stand for (minified, with each table
// row an object in header order). Tests use it to check that meaning survives the round trip.
func DecodeTables(s string) (string, error) {
	lines := strings.Split(s, "\n")
	if len(lines) < 3 || lines[0] != tablesNote {
		return "", errors.New("not a table encoding")
	}
	doc := lines[1]
	tables := map[string]string{}
	for i := 2; i < len(lines); {
		head := lines[i]
		name, rest, ok := strings.Cut(head, ": ")
		if !ok || !strings.HasPrefix(name, tableRef) {
			return "", fmt.Errorf("bad table header %q", head)
		}
		var rows int
		var keysPart string
		if n, err := fmt.Sscanf(rest, "%d rows;", &rows); n != 1 || err != nil {
			return "", fmt.Errorf("bad row count in %q", head)
		}
		_, keysPart, _ = strings.Cut(rest, "keys ")
		var keys []string
		if err := json.Unmarshal([]byte("["+keysPart+"]"), &keys); err != nil {
			return "", err
		}
		var objs []string
		for r := 0; r < rows; r++ {
			var vals []json.RawMessage
			if err := json.Unmarshal([]byte("["+lines[i+1+r]+"]"), &vals); err != nil || len(vals) != len(keys) {
				return "", fmt.Errorf("bad row %d of %s", r+1, name)
			}
			parts := make([]string, len(keys))
			for k := range keys {
				parts[k] = quoteKey(keys[k]) + ":" + string(vals[k])
			}
			objs = append(objs, "{"+strings.Join(parts, ",")+"}")
		}
		tables[quoteKey(name)] = "[" + strings.Join(objs, ",") + "]"
		i += 1 + rows
	}
	for ref, arr := range tables {
		if strings.Count(doc, ref) != 1 {
			return "", fmt.Errorf("%s is referenced %d times", ref, strings.Count(doc, ref))
		}
		doc = strings.Replace(doc, ref, arr, 1)
	}
	return doc, nil
}
