// Command checkclaims keeps launch drafts honest. Every figure in docs/launch
// must sit inside a slot of the form
//
//	[MEASURED: what it is — source: path/to/results/file]
//	[ESTIMATED: what it is — source: path/to/results/file]
//
// In draft mode a slot whose source still has a <placeholder> is allowed. With
// --publish every slot's source must be an existing file, so a draft cannot be
// published while it holds an invented or unresolved number.
//
// A source in the private benchmark lab is written trove-data:<path>@<commit>
// (usetrove/trove-data). A public clone cannot open it, so only its form is
// checked: a relative path and a commit of 7 to 40 hex characters. It is listed
// as "private source, not checked" and never fails the run; a malformed one does.
//
// Usage: go run ./scripts/checkclaims [--publish] [--root DIR] [FILE...]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	slotRe = regexp.MustCompile(`\[(MEASURED|ESTIMATED):([^\]]*)\]`)
	// A figure that reads as a claim: money, percentages, multipliers, token counts.
	claimRe = regexp.MustCompile(`\$\d|\d\s?%|\d(\.\d+)?\s?x\b|\d\s?[kKmM]?\s?tokens?\b`)
	// privateRe is a source in the private benchmark lab: trove-data:<relative path>@<commit sha>.
	privateRe = regexp.MustCompile(`^trove-data:([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*/?)@([0-9a-f]{7,40})$`)
)

const privatePrefix = "trove-data:"

// privateSourceOK reports whether src is a well-formed trove-data source: a relative path with no ".." step and a commit.
func privateSourceOK(src string) bool {
	m := privateRe.FindStringSubmatch(src)
	if m == nil {
		return false
	}
	for _, step := range strings.Split(strings.TrimSuffix(m[1], "/"), "/") {
		if step == "." || step == ".." {
			return false
		}
	}
	return true
}

type problem struct {
	file string
	line int
	msg  string
}

// check returns the problems found in one document, and notes: sources it accepted without checking.
func check(file, text, root string, publish bool) (ps, notes []problem) {
	inFence := false
	for i, line := range strings.Split(text, "\n") {
		n := i + 1
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, m := range slotRe.FindAllStringSubmatch(line, -1) {
			body := m[2]
			idx := strings.LastIndex(body, "source:")
			if idx < 0 {
				ps = append(ps, problem{file, n, "slot has no `source:`: " + m[0]})
				continue
			}
			src := strings.TrimSpace(body[idx+len("source:"):])
			unresolved := strings.ContainsAny(src, "<>") || src == "" || strings.EqualFold(src, "pending")
			switch {
			case unresolved && publish:
				ps = append(ps, problem{file, n, "unresolved source in publish mode: " + m[0]})
			case unresolved:
			case strings.HasPrefix(src, privatePrefix) && privateSourceOK(src):
				notes = append(notes, problem{file, n, "private source, not checked: " + src})
			case strings.HasPrefix(src, privatePrefix):
				ps = append(ps, problem{file, n, "malformed private source (want trove-data:<relative path>@<commit sha>): " + src})
			default:
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(src))); err != nil { //nolint:gosec // developer tool reading paths cited in the repo's own launch drafts
					ps = append(ps, problem{file, n, "source file does not exist: " + src})
				}
			}
		}
		bare := slotRe.ReplaceAllString(line, "")
		if loc := claimRe.FindString(bare); loc != "" {
			ps = append(ps, problem{file, n, fmt.Sprintf("figure %q is outside a MEASURED/ESTIMATED slot", strings.TrimSpace(loc))})
		}
	}
	return ps, notes
}

func main() {
	publish := flag.Bool("publish", false, "fail on any slot whose source is not an existing file")
	root := flag.String("root", ".", "repository root that slot sources are relative to")
	flag.Parse()
	files := flag.Args()
	if len(files) == 0 {
		var err error
		if files, err = filepath.Glob(filepath.Join(*root, "docs", "launch", "*.md")); err != nil {
			fmt.Fprintf(os.Stderr, "checkclaims: cannot list docs/launch: %v\n", err)
			os.Exit(2)
		}
		if len(files) == 0 {
			// Launch drafts are kept out of the repository, so a clean checkout has none to check. Pass file paths to
			// check a draft kept elsewhere.
			fmt.Println("checkclaims: no launch drafts in docs/launch, nothing to check")
			return
		}
	}
	bad := 0
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // developer-supplied draft path
		if err != nil {
			fmt.Fprintf(os.Stderr, "checkclaims: cannot read %s: %v\n", f, err)
			os.Exit(2)
		}
		ps, notes := check(f, string(b), *root, *publish)
		for _, p := range notes {
			fmt.Printf("%s:%d: %s\n", p.file, p.line, p.msg)
		}
		for _, p := range ps {
			fmt.Printf("%s:%d: %s\n", p.file, p.line, p.msg)
			bad++
		}
	}
	if bad > 0 {
		fmt.Fprintf(os.Stderr, "checkclaims: %d problem(s). Put each figure in a slot with a real source, or remove it.\n", bad)
		os.Exit(1)
	}
	fmt.Printf("checkclaims: %d file(s) ok\n", len(files))
}
