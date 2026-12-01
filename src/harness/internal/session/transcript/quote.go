// Package transcript writes a session's committed events as an archive or a
// readable Markdown transcript, and marks and recognises quoted passages
// (session-views.md DH-D-VIEW-8). It exposes functions only; the carriers own
// the transport and the file.
package transcript

import "strings"

// Segment is a run of lines that are all quoted or all not; Text is the lines
// joined by "\n", without their quote marks.
type Segment struct {
	Quote bool
	Text  string
}

// Quote marks every line of text as quoted: "> " before it, ">" alone before an
// empty line. RecognizeQuotes(Quote(s)) is one quoted segment holding s.
func Quote(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n")
}

// RecognizeQuotes splits text into quoted and plain segments. A quoted line is
// up to three spaces, the quote mark ">" and an optional space; nothing else is,
// so a quote is never guessed from wording. A line inside a fenced block (``` or
// ~~~) is never a quote, and there is no lazy continuation: a line without the
// mark ends the quote.
func RecognizeQuotes(text string) []Segment {
	var (
		out   []Segment
		cur   []string
		quote bool
		fence string
	)
	flush := func() {
		if cur != nil {
			out = append(out, Segment{Quote: quote, Text: strings.Join(cur, "\n")})
			cur = nil
		}
	}
	for _, l := range strings.Split(text, "\n") {
		body, q := l, false
		switch {
		case fence != "":
			if closesFence(l, fence) {
				fence = ""
			}
		case openFence(l) != "":
			fence = openFence(l)
		default:
			body, q = quoted(l)
		}
		if q != quote {
			flush()
			quote = q
		}
		cur = append(cur, body)
	}
	flush()
	return out
}

// quoted is l without its quote mark, and whether it carries one.
func quoted(l string) (string, bool) {
	rest, ok := indent(l)
	if !ok || !strings.HasPrefix(rest, ">") {
		return l, false
	}
	return strings.TrimPrefix(rest[1:], " "), true
}

// indent is l after at most three leading spaces; false when it has more.
func indent(l string) (string, bool) {
	n := len(l) - len(strings.TrimLeft(l, " "))
	if n > 3 {
		return l, false
	}
	return l[n:], true
}

// openFence is the fence l opens (three or more backticks or tildes), or "".
// A backtick fence's info string may not hold a backtick.
func openFence(l string) string {
	rest, ok := indent(l)
	if !ok {
		return ""
	}
	for _, c := range []string{"`", "~"} {
		n := len(rest) - len(strings.TrimLeft(rest, c))
		if n >= 3 && (c == "~" || !strings.Contains(rest[n:], "`")) {
			return rest[:n]
		}
	}
	return ""
}

// closesFence reports whether l closes fence: at least as many of its
// characters and nothing after but spaces.
func closesFence(l, fence string) bool {
	rest, ok := indent(l)
	if !ok {
		return false
	}
	n := len(rest) - len(strings.TrimLeft(rest, fence[:1]))
	return n >= len(fence) && strings.TrimSpace(rest[n:]) == ""
}
