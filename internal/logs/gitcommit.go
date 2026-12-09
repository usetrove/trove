package logs

import (
	"hash/fnv"
	"path"
	"strconv"
	"strings"
)

// IsGitCommit says whether a shell command line runs `git commit` as one of its simple commands. It
// splits the line into words the way a shell does for plain cases (quotes, backslashes, and ; & | ( )
// and newlines between commands) and never matches text inside a quoted argument, so
// `echo "git commit"` is not a commit. Leading VAR=value assignments and git's global options
// (-C <dir>, -c <key=value>, --no-pager, ...) are skipped.
func IsGitCommit(cmd string) bool {
	for _, words := range shellCommands(cmd) {
		i := 0
		for i < len(words) && isAssignment(words[i]) {
			i++
		}
		if i >= len(words) || path.Base(words[i]) != "git" {
			continue
		}
		for i++; i < len(words); i++ {
			w := words[i]
			if gitOptWithArg[w] {
				i++
				continue
			}
			if strings.HasPrefix(w, "-") {
				continue
			}
			if w == "commit" {
				return true
			}
			break
		}
	}
	return false
}

// gitOptWithArg are git's global options that take the next word as their value.
var gitOptWithArg = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--config-env": true, "--super-prefix": true,
}

func isAssignment(w string) bool {
	name, _, ok := strings.Cut(w, "=")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// shellCommands splits a command line into simple commands, each a list of words. A line with an
// unclosed quote gives nothing: it would not have run as written.
func shellCommands(line string) [][]string {
	var out [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(words) > 0 {
			out = append(out, words)
			words = nil
		}
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil
			}
			cur.WriteString(string(rs[i+1 : j]))
			inWord, i = true, j
		case r == '"':
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil
			}
			inWord, i = true, j
		case r == '\\':
			if i+1 < len(rs) {
				i++
				if rs[i] != '\n' {
					cur.WriteRune(rs[i])
					inWord = true
				}
			}
		case r == '#' && !inWord:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			endCmd()
		case r == ' ' || r == '\t':
			endWord()
		case strings.ContainsRune(";&|()\n\r", r):
			endCmd()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	endCmd()
	return out
}

// EditKey is the stored stand-in for an edited file's path: a hash of the path salted with the session key, so it
// tells two edits of one file in one session apart from edits of other files, and cannot be matched across
// sessions. "" for an empty path.
func EditKey(sessionKey, path string) string {
	if path == "" {
		return ""
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(sessionKey))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(path))
	return strconv.FormatUint(h.Sum64(), 16)
}

// taskFacts is what history_tool_calls stores of a call's text: its edit key (nil when none) and its commit flag
// (nil when no command text was seen).
func taskFacts(sessionKey string, c ToolCall) (editKey, commit any) {
	if k := c.EditKey; k != "" {
		editKey = k
	} else if c.Path != "" {
		editKey = EditKey(sessionKey, c.Path)
	}
	switch {
	case c.Commit != nil:
		commit = boolInt(*c.Commit)
	case strings.TrimSpace(c.Command) != "":
		commit = boolInt(IsGitCommit(c.Command))
	}
	return editKey, commit
}
