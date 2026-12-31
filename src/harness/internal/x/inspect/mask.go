package inspect

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
)

// Masked stands in a stored exchange for a credential.
const Masked = "***"

// sensitiveWords mark the name of a header, a query parameter or a body field that
// carries a credential, wherever they stand in it; sensitiveNames are such names as
// a whole.
var (
	sensitiveWords = []string{"key", "token", "secret", "password", "passwd", "credential", "signature", "authorization", "cookie"}
	sensitiveNames = []string{"auth", "x-auth", "sig", "code", "code_verifier", "assertion", "client_assertion"}
)

func sensitive(name string) bool {
	n := strings.ToLower(name)
	return sensitiveSegment(n) || slices.ContainsFunc(sensitiveWords, func(w string) bool { return strings.Contains(n, w) })
}

// masker writes Masked over credentials: by name, and by value for every value the
// secret store has released.
type masker struct {
	released secret.Snapshot
	depth    int // of the text at hand: how many strings and parameters it is within
}

func (m masker) values(s string) string {
	return strings.ReplaceAll(m.released.MaskString(s), secret.Redacted, Masked)
}

// holds reports whether s, as written or percent-decoded, has a released value.
func (m masker) holds(s string) bool {
	return slices.ContainsFunc([]string{s, unpercent(s), unpercent(strings.ReplaceAll(s, "+", " "))}, func(s string) bool {
		return len(m.released.Occurrences(s)) > 0
	})
}

var percent = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// unpercent is s percent-decoded; what is no escape stays.
func unpercent(s string) string {
	return percent.ReplaceAllStringFunc(s, func(e string) string {
		if d, err := url.PathUnescape(e); err == nil {
			return d
		}
		return e
	})
}

// written masks the released values in s, which may be percent-encoded; it is
// decoded only when one shows in no other way.
func (m masker) written(s string) string {
	s = m.values(s)
	if !m.holds(s) {
		return s
	}
	q := unpercent(s)
	if masked := m.values(q); masked != q {
		return masked
	}
	return Masked
}

// url masks an address, absolute or not: its user, its parameters by name, and each
// released value, percent-encoded or not. Masked stands in it as it is, unescaped.
func (m masker) url(u *url.URL) string {
	if u == nil {
		return ""
	}
	path := m.pairs(m.written(u.EscapedPath()))
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme + ":")
	}
	b.WriteString(m.values(m.pairs(u.Opaque)))
	if u.Host != "" || u.User != nil {
		b.WriteString("//")
	}
	if u.User != nil {
		b.WriteString(Masked + "@")
	}
	b.WriteString(m.values(u.Host) + path)
	if u.RawQuery != "" {
		b.WriteString("?" + m.query(u.RawQuery))
	}
	if u.Fragment != "" {
		b.WriteString("#" + m.form(u.EscapedFragment()))
	}
	return b.String()
}

// addressHeaders hold one address, which may be relative.
var addressHeaders = []string{"Location", "Content-Location", "Referer"}

// address masks an address as it is written; one that does not parse, by its parts.
func (m masker) address(v string) string {
	if u, err := url.Parse(v); err == nil {
		return m.url(u)
	}
	v = userinfo.ReplaceAllString(v, "${1}"+Masked+"@")
	before, query, found := strings.Cut(v, "?")
	before = m.pairs(m.written(before))
	if !found {
		return before
	}
	return before + "?" + m.query(query)
}

func (m masker) header(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for name, values := range h {
		for _, v := range values {
			switch {
			case sensitive(name):
				v = Masked
			case slices.Contains(addressHeaders, http.CanonicalHeaderKey(name)):
				v = m.address(v)
			default:
				v = m.text(v)
			}
			out[name] = append(out[name], v)
		}
	}
	return out
}

// body is the masked text of raw, at most limit bytes of it; cut says that some was
// left out. Unless raw is a whole body, it may end within a released value, and then
// the start of that value is masked. The limit applies to what masking made, which
// can be longer than what was sent.
func (m masker) body(raw []byte, limit int, whole bool) (body string, cut bool) {
	s := string(raw)
	if !whole {
		s = m.brokenOff(s)
	}
	if !utf8.ValidString(s) {
		// A released value may itself be no UTF-8.
		s = strings.ToValidUTF8(m.values(s), "\uFFFD")
	}
	s = m.text(s)
	if len(s) <= limit {
		return s, false
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}

// spellings undo, one after the other, the ways a body may write a value: a JSON
// string, also one within another, and a form. Each finds an escape that the end of
// the text cuts as well.
var spellings = []struct {
	escape *regexp.Regexp
	decode func(string) string
}{
	{cutEscape, unescape},
	{cutEscape, unescape},
	{regexp.MustCompile(`%[0-9a-fA-F]{2}|%[0-9a-fA-F]?$|\+`), func(e string) string { return unpercent(strings.ReplaceAll(e, "+", " ")) }},
}

var cutEscape = regexp.MustCompile(`(?s)(?:\\u[0-9a-fA-F]{4})+|\\(?:u[0-9a-fA-F]{0,3})?$|\\.`)

// brokenOff masks the released value that the end of s goes through.
func (m masker) brokenOff(s string) string {
	at := m.released.CutAt(s)
	text := s
	from := make([]int, len(s)+1) // of each byte of text, its offset in s
	for i := range from {
		from[i] = i
	}
	for _, sp := range spellings {
		escapes := sp.escape.FindAllStringIndex(text, -1)
		if escapes == nil {
			continue
		}
		var b strings.Builder
		var origin []int
		done := 0
		for _, e := range escapes {
			b.WriteString(text[done:e[0]])
			origin = append(origin, from[done:e[0]]...)
			done = e[1]
			d := sp.decode(text[e[0]:e[1]])
			if done == len(text) && d == text[e[0]:] {
				break // cut
			}
			b.WriteString(d)
			for range len(d) {
				origin = append(origin, from[e[0]])
			}
		}
		b.WriteString(text[done:])
		text, from = b.String(), append(origin, from[done:]...)
		if i := m.released.CutAt(text); i < len(text) {
			at = min(at, from[i])
		}
	}
	if at == len(s) {
		return s
	}
	return s[:at] + Masked
}
