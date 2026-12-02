// Package fileref is the file half of DH-D-CONTEXT-4 (component C102,
// context-compaction-skill.md §6.1 and DH-ADR-CONTEXT-9): the mention grammar
// and the path candidates for `@file` completion.
//
// A file mention stays text: picking a candidate inserts `@path` and reads
// nothing; content enters the request only when the model reads the file.
// Candidates come from a bounded index over the filesystem seam of the
// session's workspace (Index), which says when it is incomplete, so a huge
// repository costs bounded memory and a mention of an unindexed path still
// works as plain text. The grammar (Parse) is pure and is shared with
// context/sessionref, which resolves the session mentions it finds.
package fileref

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The kinds of a mention.
const (
	// KindFile is `@path` or `@"quoted path"`.
	KindFile = "file"
	// KindSession is a `dsh-session:<id>` link, bare or as the target of a
	// markdown link `[label](dsh-session:<id>)`.
	KindSession = "session"
)

// SessionScheme is the link scheme of a session mention.
const SessionScheme = "dsh-session:"

// Mention is one mention in a text. Start and End are byte offsets of the whole
// mention (for a markdown link, the whole `[label](...)`), so a caller can
// reword it in place.
type Mention struct {
	Kind  string
	Value string
	// Label is the markdown label of a session link, "" for none.
	Label      string
	Start, End int
}

// Parse returns the mentions of text in order. A mention begins at the start
// of text or after white space or an opening bracket: `@` followed by a quoted
// path (`@"a b.go"`, with `\"` and `\\` escapes) or by a run of non-space
// characters, less trailing sentence punctuation; or `dsh-session:` followed
// by an id of letters, digits, `-`, `_` and `.`. An `@` inside a word (an e-mail
// address) is not a mention, nor is an empty value or an unterminated quote.
func Parse(text string) []Mention {
	var out []Mention
	for i := 0; i < len(text); {
		if !boundary(text, i) {
			_, n := utf8.DecodeRuneInString(text[i:])
			i += n
			continue
		}
		if m, ok := sessionLink(text, i); ok {
			out = append(out, m)
			i = m.End
			continue
		}
		if m, ok := fileMention(text, i); ok {
			out = append(out, m)
			i = m.End
			continue
		}
		_, n := utf8.DecodeRuneInString(text[i:])
		i += n
	}
	return out
}

// boundary reports whether a mention may begin at byte i.
func boundary(text string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return unicode.IsSpace(r) || r == '(' || r == '['
}

func fileMention(text string, i int) (Mention, bool) {
	if text[i] != '@' {
		return Mention{}, false
	}
	j := i + 1
	if j < len(text) && text[j] == '"' {
		var b strings.Builder
		for k := j + 1; k < len(text); k++ {
			switch c := text[k]; {
			case c == '\\' && k+1 < len(text) && (text[k+1] == '"' || text[k+1] == '\\'):
				b.WriteByte(text[k+1])
				k++
			case c == '"':
				if b.Len() == 0 {
					return Mention{}, false
				}
				return Mention{Kind: KindFile, Value: b.String(), Start: i, End: k + 1}, true
			case c == '\n':
				return Mention{}, false
			default:
				b.WriteByte(c)
			}
		}
		return Mention{}, false
	}
	k := j
	for k < len(text) {
		r, n := utf8.DecodeRuneInString(text[k:])
		if unicode.IsSpace(r) {
			break
		}
		k += n
	}
	for k > j && strings.ContainsRune(".,;:!?)]'\"", rune(text[k-1])) {
		k--
	}
	if k == j {
		return Mention{}, false
	}
	return Mention{Kind: KindFile, Value: text[j:k], Start: i, End: k}, true
}

func sessionLink(text string, i int) (Mention, bool) {
	if text[i] == '[' {
		close := strings.Index(text[i:], "](")
		if close < 0 || strings.ContainsAny(text[i+1:i+close], "\n]") {
			return Mention{}, false
		}
		at := i + close + 2
		id, end, ok := sessionID(text, at)
		if !ok || end >= len(text) || text[end] != ')' {
			return Mention{}, false
		}
		return Mention{Kind: KindSession, Value: id, Label: text[i+1 : i+close], Start: i, End: end + 1}, true
	}
	id, end, ok := sessionID(text, i)
	if !ok {
		return Mention{}, false
	}
	return Mention{Kind: KindSession, Value: id, Start: i, End: end}, true
}

// sessionID reads `dsh-session:<id>` at i.
func sessionID(text string, i int) (string, int, bool) {
	if !strings.HasPrefix(text[i:], SessionScheme) {
		return "", 0, false
	}
	j := i + len(SessionScheme)
	k := j
	for k < len(text) {
		c := text[k]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' {
			k++
			continue
		}
		break
	}
	for k > j && text[k-1] == '.' {
		k--
	}
	if k == j {
		return "", 0, false
	}
	return text[j:k], k, true
}

// Format renders path as a mention that Parse reads back: bare when it has no
// space, quote or backslash and does not end with punctuation Parse trims,
// quoted otherwise.
func Format(path string) string {
	bare := path != "" && !strings.ContainsFunc(path, func(r rune) bool {
		return unicode.IsSpace(r) || r == '"' || r == '\\'
	}) && !strings.ContainsRune(".,;:!?)]'", rune(path[len(path)-1]))
	if bare {
		return "@" + path
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `@"` + r.Replace(path) + `"`
}
