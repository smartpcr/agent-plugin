package translate

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Paragraph is one paragraph of a reasoning block's text.
type Paragraph struct {
	Text string
	// Skip marks a code block, a math block or a table: never sent, so never
	// changed.
	Skip bool
}

// Paragraphs splits text at blank lines. A fenced code block (``` or ~~~) or a
// display math block ($$) is one paragraph whatever its blank lines; it, an
// indented code block and a table (every line starting with "|") are Skip.
func Paragraphs(text string) []Paragraph {
	var out []Paragraph
	var cur []string
	var fence string
	flush := func(skip bool) {
		if len(cur) == 0 {
			return
		}
		p := strings.Join(cur, "\n")
		cur = nil
		if strings.TrimSpace(p) == "" {
			return
		}
		out = append(out, Paragraph{Text: p, Skip: skip || plainSkip(p)})
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if fence != "" {
			cur = append(cur, line)
			if closes(trim, fence) {
				fence = ""
				flush(true)
			}
			continue
		}
		if f := opener(trim); f != "" {
			flush(false)
			cur = append(cur, line)
			if f == "$$" && len(trim) > 2 && strings.HasSuffix(trim, "$$") {
				flush(true)
				continue
			}
			fence = f
			continue
		}
		if trim == "" {
			flush(false)
			continue
		}
		cur = append(cur, line)
	}
	// An unclosed fence runs to the end and is still code.
	flush(fence != "")
	return out
}

// opener is the fence a line opens, "" when it opens none. A backtick or
// tilde fence is the line's whole leading run of that character, so a longer
// opening fence is kept at its length.
func opener(trim string) string {
	if strings.HasPrefix(trim, "$$") {
		return "$$"
	}
	for _, c := range []byte{'`', '~'} {
		n := 0
		for n < len(trim) && trim[n] == c {
			n++
		}
		if n >= 3 {
			return trim[:n]
		}
	}
	return ""
}

// closes reports whether trim closes fence: for $$ any line starting with
// $$; for a backtick or tilde fence a line of only that character, at least
// as long as the opening fence (CommonMark's closing-fence rule).
func closes(trim, fence string) bool {
	if fence == "$$" {
		return strings.HasPrefix(trim, "$$")
	}
	return len(trim) >= len(fence) && strings.Trim(trim, fence[:1]) == ""
}

// plainSkip reports a paragraph without fences that is still not prose: an
// indented code block or a table.
func plainSkip(p string) bool {
	code, table := true, true
	for _, line := range strings.Split(p, "\n") {
		if !strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "\t") {
			code = false
		}
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			table = false
		}
	}
	return code || table
}

// Pieces splits text into parts of at most limit runes, at sentence ends where
// it can; a sentence longer than limit is cut at its last space within limit,
// else at the rune boundary. Text within limit is one piece.
func Pieces(text string, limit int) []string {
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	var out []string
	var cur strings.Builder
	n := 0
	emit := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
		n = 0
	}
	for _, s := range sentences(text) {
		k := utf8.RuneCountInString(s)
		if n+k > limit && n > 0 {
			emit()
		}
		for k > limit {
			cut := byteAt(s, limit)
			if j := strings.LastIndexFunc(s[:cut], unicode.IsSpace); j > 0 {
				cut = j
			}
			cur.WriteString(s[:cut])
			emit()
			s = s[cut:]
			k = utf8.RuneCountInString(s)
		}
		cur.WriteString(s)
		n += k
	}
	emit()
	return out
}

// sentences cuts text after each sentence end (., !, ? and their full-width
// forms) followed by a space or the end, keeping every rune.
func sentences(text string) []string {
	var out []string
	start := 0
	rs := []rune(text)
	pos := 0
	for i, r := range rs {
		pos += utf8.RuneLen(r)
		if !strings.ContainsRune(".!?。！？", r) {
			continue
		}
		wide := r > unicode.MaxASCII
		if wide || i+1 == len(rs) || unicode.IsSpace(rs[i+1]) {
			out = append(out, text[start:pos])
			start = pos
		}
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}

// byteAt is the byte offset of the n-th rune of s.
func byteAt(s string, n int) int {
	i := 0
	for off := range s {
		if i == n {
			return off
		}
		i++
	}
	return len(s)
}
