package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/usetrove/trove/internal/config"
)

// MCPTrim is the hook_mcp_trim optimizer (technique C20, from the public descriptions of lean-ctx, survey row 26,
// and of browser-output formats, row 70). When an MCP tool whose name matches optimize.mcp_trim_tools returns a
// large accessibility tree or a large JSON document, it trims it, and stores the whole output in the recovery store
// first, so trove_fetch_full returns it byte for byte:
//   - hidden nodes are dropped: a tree node marked [hidden], [aria-hidden] or [invisible], an empty none or
//     presentation node, a JSON array element with "hidden": true, "ignored": true, "visible": false,
//     "isVisible": false or "aria-hidden": true; a tree wrapper with no name and nothing but a ref (generic, group,
//     none, presentation) is replaced by its children;
//   - runs of mcpTrimRun or more siblings of the same shape (same roles below them, names aside; or JSON values of
//     the same type and keys) keep their first mcpTrimKeepHead and last mcpTrimKeepTail, with a count of the rest;
//   - nothing below optimize.mcp_trim_max_depth is shown, only a count of what was cut there.
//
// A tree is the indented "- role "name" [attr]:" text that browser MCP servers return as a page snapshot; lines
// around it (a page URL, a code fence) are kept as they are. A JSON document is a text that parses whole as an
// object or array; its key order, numbers and indentation style are kept.
//
// It never acts on an error result, Trove's own tools, a tool outside the patterns, a text under mcpTrimMinBytes,
// output past the agent's inline limit (the agent saves that to a file with its own preview), or a text it would not
// shorten by at least mcpTrimMinSavePercent. The agent's built-in web fetch is out of scope: its output cannot be
// replaced (code.claude.com/docs/en/hooks, read 2026-12-13).
//
// It is a pure function of the text and the two settings: the same output gives the same bytes.
type MCPTrim struct{}

// MCP trim parameters. The patterns and the depth are settings; these are fixed, not tuned: there is no benchmark to
// tune them from yet.
const (
	// mcpTrimMinBytes is the smallest text worth trimming, the output preview's floor.
	mcpTrimMinBytes = 6000
	// mcpTrimMinSavePercent: a trimmed text is used only if it is at most (100 - this) percent of the original.
	mcpTrimMinSavePercent = 25
	// mcpTrimRun is the shortest run of same-shape siblings that is collapsed; mcpTrimKeepHead and mcpTrimKeepTail
	// are how many of its first and last are kept.
	mcpTrimRun      = 6
	mcpTrimKeepHead = 3
	mcpTrimKeepTail = 1
	// mcpTreeMinNodes is the fewest node lines for a text to be taken for a tree, and mcpTreeMinShare the least
	// share of its non-blank lines they must be, in percent.
	mcpTreeMinNodes = 20
	mcpTreeMinShare = 50
)

var (
	// mcpTrimMarker matches the note; group 1 is the recovery id.
	mcpTrimMarker = regexp.MustCompile(`^\[Trove: trimmed a large MCP output \((?:accessibility tree|JSON)[^\]]*; full output: trove_fetch_full output_id=([0-9a-f]{16})\]$`)
	// treeLine is one node line of a tree: indent, then "- ", then the node.
	treeLine = regexp.MustCompile(`^( *)- (\S.*)$`)
	// treeRole is a node's role: a word at the start of the node (letters, digits, '/', '-', '_').
	treeRole = regexp.MustCompile(`^[A-Za-z/][A-Za-z0-9/_-]*`)
	// treeHidden marks a node the page does not show.
	treeHidden = regexp.MustCompile(`\[(?:hidden|invisible|aria-hidden(?:=true)?)\]`)
	// treeWrapper is a node with no name and nothing but a ref: a layout wrapper whose children can stand in for it.
	treeWrapper = regexp.MustCompile(`^(?:generic|group|none|presentation)(?: \[ref=[^\]\s]+\])?:?$`)
	// treeEmpty is an empty none or presentation node.
	treeEmpty = regexp.MustCompile(`^(?:none|presentation)(?: \[[^\]]*\])*:?$`)
)

// Name implements Base.
func (MCPTrim) Name() string { return config.OptimizerHookMCPTrim }

// Tier implements Base: the whole output stays fetchable.
func (MCPTrim) Tier() Tier { return TierRecoverable }

// Points implements Capable.
func (MCPTrim) Points() []Point { return []Point{PointToolOutput} }

// OverheadTokens implements Capable: the note and the count lines are part of the trimmed text, so they are netted
// out of BytesRemoved. The MCP tool definitions it relies on are charged per session in the technique registry.
func (MCPTrim) OverheadTokens() int { return 0 }

// Support implements SupportOverrider.
func (MCPTrim) Support(a Adapter) (Support, bool) {
	if a == AdapterGateway {
		return Support{LevelImpossible, "changing a tool result in history would break the cached prefix; this acts when the tool returns"}, true
	}
	return Support{}, false
}

// MCPTrimKey is the ledger key under which a trimmed output is remembered, so a later fetch-back is attributed to
// this optimizer.
func MCPTrimKey(id string) string { return "mt:" + id }

// MCPTrimIDs returns the recovery ids named by MCP-trim notes in text.
func MCPTrimIDs(text string) []string {
	var ids []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(l, "[Trove: trimmed a large MCP output") {
			continue
		}
		if m := mcpTrimMarker.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// MCPTrimSettings returns the tool patterns and the depth cap: the session's settings, or the defaults where unset.
func (s Session) MCPTrimSettings() (tools []string, depth int) {
	d := config.Default().Optimize
	tools, depth = s.MCPTrimTools, s.MCPTrimMaxDepth
	if tools == nil {
		tools = d.MCPTrimTools
	}
	if depth <= 0 {
		depth = d.MCPTrimMaxDepth
	}
	return tools, depth
}

// MCPTrimTool reports whether hook_mcp_trim may act on a tool: an MCP tool that is not Trove's own and matches one of
// the patterns (a tool name, or a prefix ending in "*").
func MCPTrimTool(patterns []string, name string) bool {
	return strings.HasPrefix(name, "mcp__") && !strings.Contains(name, "__trove_") && Passthrough(patterns, name)
}

// trimStats counts what a trim left out.
type trimStats struct{ hidden, repeated, deep int }

func (t trimStats) any() bool { return t.hidden+t.repeated+t.deep > 0 }

// TransformOutput implements ToolOutputOptimizer.
func (MCPTrim) TransformOutput(ctx context.Context, call ToolCall, out ToolOutput, s Session) (ToolOutput, Report) {
	tools, depth := s.MCPTrimSettings()
	if out.IsError || !MCPTrimTool(tools, call.Name) {
		return out, Report{}
	}
	ceiling, hasCeiling := outputCapBytes(call.Name, s.bytesPerToken())
	res := ToolOutput{Parts: make([]Part, len(out.Parts)), IsError: out.IsError}
	var originals []string
	for i, p := range out.Parts {
		res.Parts[i] = p
		if len(p.Text) < mcpTrimMinBytes {
			continue
		}
		if ctx.Err() != nil {
			return out, Report{Err: "time budget exceeded"}
		}
		src := sourceText(s.Raw, i, p.Text)
		if hasCeiling && int64(len(src)) > ceiling {
			continue // the agent saves this one to a file and shows its own preview
		}
		kind, body, st, ok := trimMCPText(p.Text, depth)
		if !ok || !st.any() {
			continue
		}
		note := fmt.Sprintf("[Trove: trimmed a large MCP output (%s, %d bytes): left out %d hidden or wrapper nodes, %d repeated items and %d nodes below depth %d; full output: trove_fetch_full output_id=%s]",
			kind, len(p.Text), st.hidden, st.repeated, st.deep, depth, recoveryID(src))
		t := note + "\n" + body
		if len(t)*100 > len(p.Text)*(100-mcpTrimMinSavePercent) {
			continue
		}
		res.Parts[i] = Part{Text: t}
		originals = append(originals, src)
	}
	return res, Report{Name: config.OptimizerHookMCPTrim, Originals: originals}
}

// trimMCPText trims text as JSON if it parses whole as an object or array, else as an accessibility tree if it holds
// one. ok is false when it is neither.
func trimMCPText(text string, depth int) (kind, body string, st trimStats, ok bool) {
	if t := strings.TrimSpace(text); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		if b, st, ok := trimJSON(t, depth); ok {
			return "JSON", b, st, true
		}
	}
	if b, st, ok := trimTree(text, depth); ok {
		return "accessibility tree", b, st, true
	}
	return "", "", trimStats{}, false
}

// ---- Accessibility trees --------------------------------------------------------------------------------------

// treeNode is one node line of a tree, with the lines nested under it.
type treeNode struct {
	text     string // the node, after "- "
	role     string
	extra    []string // lines under the node that are not nodes, with their indent relative to the node's
	children []*treeNode
	gap      bool // a count line Trove wrote
}

// size is how many nodes the subtree holds, itself included.
func (n *treeNode) size() int {
	c := 1
	for _, k := range n.children {
		c += k.size()
	}
	return c
}

// shape is the subtree's roles, names and attributes aside: two siblings with the same shape are "similar".
func (n *treeNode) shape() string {
	var b strings.Builder
	b.WriteString(n.role)
	if len(n.children) > 0 {
		b.WriteByte('(')
		for i, k := range n.children {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(k.shape())
		}
		b.WriteByte(')')
	}
	return b.String()
}

// treeSegment is a run of text lines kept as they are, or a tree.
type treeSegment struct {
	lines []string
	roots []*treeNode
	base  int // the roots' indent
}

// trimTree finds the trees in text and trims them. ok is false when text does not hold a tree of at least
// mcpTreeMinNodes node lines making up at least mcpTreeMinShare of its non-blank lines.
func trimTree(text string, depth int) (string, trimStats, bool) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	nodes, nonBlank := 0, 0
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		nonBlank++
		if m := treeLine.FindStringSubmatch(l); m != nil && treeRole.MatchString(m[2]) {
			nodes++
		}
	}
	if nodes < mcpTreeMinNodes || nodes*100 < nonBlank*mcpTreeMinShare {
		return "", trimStats{}, false
	}
	segs := parseTree(lines)
	var st trimStats
	var b strings.Builder
	for _, sg := range segs {
		if sg.roots == nil {
			for _, l := range sg.lines {
				b.WriteString(l)
				b.WriteByte('\n')
			}
			continue
		}
		roots := trimNodes(sg.roots, 1, depth, &st)
		for _, r := range roots {
			writeNode(&b, r, sg.base)
		}
	}
	return strings.TrimRight(b.String(), "\n"), st, true
}

// parseTree splits lines into kept lines and trees. A tree starts at a node line and goes on while lines are node
// lines indented at least as far as its first, or other lines indented further (they belong to the node above).
func parseTree(lines []string) []treeSegment {
	var segs []treeSegment
	var cur *treeSegment
	type open struct {
		indent int
		node   *treeNode
	}
	var stack []open
	for _, l := range lines {
		m := treeLine.FindStringSubmatch(l)
		indent := len(l) - len(strings.TrimLeft(l, " "))
		inTree := cur != nil && cur.roots != nil
		switch {
		case m != nil && (!inTree || indent >= cur.base):
			if !inTree {
				segs = append(segs, treeSegment{base: indent, roots: []*treeNode{}})
				cur, stack = &segs[len(segs)-1], nil
			}
			n := &treeNode{text: m[2], role: treeRole.FindString(m[2])}
			for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
				stack = stack[:len(stack)-1]
			}
			if len(stack) == 0 {
				cur.roots = append(cur.roots, n)
			} else {
				p := stack[len(stack)-1].node
				p.children = append(p.children, n)
			}
			stack = append(stack, open{indent, n})
		case inTree && len(stack) > 0 && strings.TrimSpace(l) != "" && indent > stack[len(stack)-1].indent:
			top := stack[len(stack)-1]
			top.node.extra = append(top.node.extra, strings.Repeat(" ", indent-top.indent)+strings.TrimLeft(l, " "))
		default:
			if inTree || cur == nil {
				segs = append(segs, treeSegment{})
				cur, stack = &segs[len(segs)-1], nil
			}
			cur.lines = append(cur.lines, l)
		}
	}
	return segs
}

// trimNodes trims one list of siblings at depth d (roots are depth 1): hidden nodes out, wrappers replaced by their
// children, runs of similar siblings collapsed, and nothing kept below maxDepth.
func trimNodes(nodes []*treeNode, d, maxDepth int, st *trimStats) []*treeNode {
	flat := unwrap(nodes, st)
	for _, n := range flat {
		if d >= maxDepth && len(n.children) > 0 {
			cut := 0
			for _, k := range n.children {
				cut += k.size()
			}
			st.deep += cut
			n.children = []*treeNode{{text: fmt.Sprintf("[… %d nodes below this one]", cut), gap: true}}
			continue
		}
		n.children = trimNodes(n.children, d+1, maxDepth, st)
	}
	return collapseTreeRuns(flat, st)
}

// unwrap drops hidden and empty nodes from a list of siblings and puts each wrapper's children in its place, the
// children's own children untouched.
func unwrap(nodes []*treeNode, st *trimStats) []*treeNode {
	var flat []*treeNode
	for _, n := range nodes {
		switch {
		case treeHidden.MatchString(n.text) || (treeEmpty.MatchString(n.text) && len(n.children) == 0 && len(n.extra) == 0):
			st.hidden += n.size()
		case treeWrapper.MatchString(n.text) && len(n.children) > 0 && len(n.extra) == 0:
			st.hidden++
			flat = append(flat, unwrap(n.children, st)...)
		default:
			flat = append(flat, n)
		}
	}
	return flat
}

// collapseTreeRuns keeps the first mcpTrimKeepHead and last mcpTrimKeepTail of each run of at least mcpTrimRun siblings
// with the same shape, and puts one count line in place of the rest.
func collapseTreeRuns(nodes []*treeNode, st *trimStats) []*treeNode {
	shapes := make([]string, len(nodes))
	for i, n := range nodes {
		if !n.gap {
			shapes[i] = n.shape()
		}
	}
	var out []*treeNode
	for i := 0; i < len(nodes); {
		j := i + 1
		for j < len(nodes) && shapes[i] != "" && shapes[j] == shapes[i] {
			j++
		}
		if j-i < mcpTrimRun {
			out = append(out, nodes[i:j]...)
			i = j
			continue
		}
		left := 0
		for _, n := range nodes[i+mcpTrimKeepHead : j-mcpTrimKeepTail] {
			left += n.size()
		}
		st.repeated += j - i - mcpTrimKeepHead - mcpTrimKeepTail
		out = append(out, nodes[i:i+mcpTrimKeepHead]...)
		out = append(out, &treeNode{text: fmt.Sprintf("[… %d more similar %s items (%d nodes)]", j-i-mcpTrimKeepHead-mcpTrimKeepTail, nodes[i].role, left), gap: true})
		out = append(out, nodes[j-mcpTrimKeepTail:j]...)
		i = j
	}
	return out
}

// writeNode writes a node and its subtree, two spaces per level from indent.
func writeNode(b *strings.Builder, n *treeNode, indent int) {
	pad := strings.Repeat(" ", indent)
	b.WriteString(pad + "- " + n.text + "\n")
	for _, e := range n.extra {
		b.WriteString(pad + e + "\n")
	}
	for _, k := range n.children {
		writeNode(b, k, indent+2)
	}
}

// ---- JSON -------------------------------------------------------------------------------------------------------

// jsonValue is a decoded JSON value that keeps object key order and numbers as written.
type jsonValue struct {
	kind  byte // '{', '[', or 0 for a scalar
	keys  []string
	vals  []*jsonValue
	raw   json.RawMessage // a scalar, re-encoded as it was
	count int             // values in the subtree, itself included
}

// trimJSON trims a JSON object or array. ok is false when text is not one JSON value.
func trimJSON(text string, depth int) (string, trimStats, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := decodeJSON(dec)
	if err != nil || v.kind == 0 {
		return "", trimStats{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", trimStats{}, false
	}
	var st trimStats
	v = trimJSONValue(v, 1, depth, &st)
	indent := jsonIndent(text)
	var b bytes.Buffer
	writeJSON(&b, v, indent, 0)
	return b.String(), st, true
}

func decodeJSON(dec *json.Decoder) (*jsonValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		v := &jsonValue{kind: '[', count: 1}
		if t == '{' {
			v.kind = '{'
		}
		for dec.More() {
			if t == '{' {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				ks, _ := k.(string)
				v.keys = append(v.keys, ks)
			}
			c, err := decodeJSON(dec)
			if err != nil {
				return nil, err
			}
			v.vals = append(v.vals, c)
			v.count += c.count
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return v, nil
	default:
		raw, err := marshalNoEscape(t)
		return &jsonValue{raw: raw, count: 1}, err
	}
}

// marshalNoEscape encodes a scalar without escaping <, > and &, so a string comes out as the tool wrote it.
func marshalNoEscape(x any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(x); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// jsonHidden reports whether an array element is an object marked as not shown.
func jsonHidden(v *jsonValue) bool {
	if v.kind != '{' {
		return false
	}
	for i, k := range v.keys {
		r := string(v.vals[i].raw)
		switch k {
		case "hidden", "ignored", "aria-hidden", "ariaHidden":
			if r == "true" || r == `"true"` {
				return true
			}
		case "visible", "isVisible":
			if r == "false" {
				return true
			}
		}
	}
	return false
}

// jsonShape is an element's type and, for an object, its sorted keys: elements with the same shape are "similar".
func jsonShape(v *jsonValue) string {
	switch v.kind {
	case '{':
		k := append([]string(nil), v.keys...)
		sort.Strings(k)
		return "{" + strings.Join(k, ",") + "}"
	case '[':
		return "[]"
	}
	switch v.raw[0] {
	case '"':
		return "s"
	case 't', 'f':
		return "b"
	case 'n':
		return "n"
	}
	return "0"
}

func jsonString(s string) *jsonValue {
	raw, _ := marshalNoEscape(s)
	return &jsonValue{raw: raw, count: 1}
}

// trimJSONValue trims v at depth d (the top value is depth 1).
func trimJSONValue(v *jsonValue, d, maxDepth int, st *trimStats) *jsonValue {
	if v.kind == 0 {
		return v
	}
	if d > maxDepth {
		st.deep += v.count - 1
		if v.kind == '{' {
			return jsonString(fmt.Sprintf("[… object with %d keys, %d values below]", len(v.keys), v.count-1))
		}
		return jsonString(fmt.Sprintf("[… array of %d items, %d values below]", len(v.vals), v.count-1))
	}
	if v.kind == '{' {
		for i := range v.vals {
			v.vals[i] = trimJSONValue(v.vals[i], d+1, maxDepth, st)
		}
		return v
	}
	var kept []*jsonValue
	for _, e := range v.vals {
		if jsonHidden(e) {
			st.hidden++ // one node, as a tree's hidden subtree is counted by its nodes and not by every value in it
			continue
		}
		kept = append(kept, e)
	}
	var out []*jsonValue
	for i := 0; i < len(kept); {
		j := i + 1
		for j < len(kept) && jsonShape(kept[j]) == jsonShape(kept[i]) {
			j++
		}
		if j-i < mcpTrimRun || kept[i].kind == 0 {
			out = append(out, kept[i:j]...) // a run of plain numbers or strings is data, not repeated structure
			i = j
			continue
		}
		n := j - i - mcpTrimKeepHead - mcpTrimKeepTail
		st.repeated += n
		out = append(out, kept[i:i+mcpTrimKeepHead]...)
		out = append(out, jsonString(fmt.Sprintf("[… %d more similar items]", n)))
		out = append(out, kept[j-mcpTrimKeepTail:j]...)
		i = j
	}
	for i := range out {
		out[i] = trimJSONValue(out[i], d+1, maxDepth, st)
	}
	v.vals = out
	return v
}

// jsonIndent is the indentation unit of a pretty-printed document (the leading spaces or tab of its second line),
// or "" for a compact one.
func jsonIndent(text string) string {
	i := strings.IndexByte(text, '\n')
	if i < 0 {
		return ""
	}
	rest := text[i+1:]
	if j := strings.IndexFunc(rest, func(r rune) bool { return r != ' ' && r != '\t' }); j > 0 {
		return rest[:j]
	}
	return ""
}

// writeJSON writes v compact (indent "") or pretty-printed with indent per level.
func writeJSON(b *bytes.Buffer, v *jsonValue, indent string, level int) {
	if v.kind == 0 {
		b.Write(v.raw)
		return
	}
	open, shut := byte('['), byte(']')
	if v.kind == '{' {
		open, shut = '{', '}'
	}
	b.WriteByte(open)
	if len(v.vals) == 0 {
		b.WriteByte(shut)
		return
	}
	for i, c := range v.vals {
		if i > 0 {
			b.WriteByte(',')
		}
		if indent != "" {
			b.WriteByte('\n')
			b.WriteString(strings.Repeat(indent, level+1))
		}
		if v.kind == '{' {
			k, _ := marshalNoEscape(v.keys[i])
			b.Write(k)
			b.WriteByte(':')
			if indent != "" {
				b.WriteByte(' ')
			}
		}
		writeJSON(b, c, indent, level+1)
	}
	if indent != "" {
		b.WriteByte('\n')
		b.WriteString(strings.Repeat(indent, level))
	}
	b.WriteByte(shut)
}
