package inspect

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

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
type masker struct{ released secret.Snapshot }

func (m masker) values(s string) string {
	return strings.ReplaceAll(m.released.MaskString(s), secret.Redacted, Masked)
}

// holds reports whether s, as written or percent-decoded, has a released value.
func (m masker) holds(s string) bool {
	if len(m.released.Occurrences(s)) > 0 {
		return true
	}
	q, err := url.QueryUnescape(s)
	return err == nil && q != s && len(m.released.Occurrences(q)) > 0
}

// url masks an address, absolute or not: its user, its parameters by name, and each
// released value, percent-encoded or not. Masked stands in it as it is, unescaped.
func (m masker) url(u *url.URL) string {
	if u == nil {
		return ""
	}
	path := u.EscapedPath()
	if m.holds(path) || m.values(u.Path) != u.Path {
		path = m.values(u.Path)
	}
	path = m.pairs(path)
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
		b.WriteString("#" + m.query(u.EscapedFragment()))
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
	before = m.values(m.pairs(before))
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

// body masks the first limit bytes of raw. A released value across the limit is
// taken whole, so that no part of it is left unmasked.
func (m masker) body(raw []byte, limit int) string {
	s := string(raw)
	cut := min(limit, len(s))
	for _, o := range m.released.Occurrences(s) {
		if o.Offset < cut && o.Offset+o.Length > cut {
			cut = o.Offset + o.Length
		}
	}
	return m.text(strings.ToValidUTF8(s[:cut], "\uFFFD"))
}
