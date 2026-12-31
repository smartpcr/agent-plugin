package inspect

import (
	"net/http"
	"net/url"
	"regexp"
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
	return slices.Contains(sensitiveNames, n) || slices.ContainsFunc(sensitiveWords, func(w string) bool { return strings.Contains(n, w) })
}

// pair is one name=value of a query, a form or a header's parameters; jsonField is
// one string field of a JSON text, whose value may be cut off by the end.
var (
	pair      = regexp.MustCompile(`([^\s?&;,="'<>]+)=("[^"]*"?|[^\s&;,"'<>]*)`)
	jsonField = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"(\s*:\s*)"((?:[^"\\]|\\.)*)("?)`)
	userinfo  = regexp.MustCompile(`(://)[^/?#@\s]*@`)
)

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

// text masks a header value, a body or an error.
func (m masker) text(s string) string {
	s = userinfo.ReplaceAllString(s, "${1}"+Masked+"@")
	s = jsonField.ReplaceAllStringFunc(s, func(f string) string {
		p := jsonField.FindStringSubmatch(f)
		if !sensitive(p[1]) {
			return f
		}
		return `"` + p[1] + `"` + p[2] + `"` + Masked + p[4]
	})
	s = pair.ReplaceAllStringFunc(s, func(kv string) string {
		name, value, _ := strings.Cut(kv, "=")
		decoded, err := url.QueryUnescape(name)
		if err != nil {
			decoded = name
		}
		if value == "" || !sensitive(decoded) && !m.holds(value) {
			return kv
		}
		return name + "=" + Masked
	})
	return m.values(s)
}

// url masks the address of a request: its user, its parameters by name, and each
// released value, percent-encoded or not. Masked stands in it as it is, unescaped.
func (m masker) url(u *url.URL) string {
	if u == nil {
		return ""
	}
	path := u.EscapedPath()
	if m.holds(path) || m.values(u.Path) != u.Path {
		path = m.values(u.Path)
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme + "://")
	}
	if u.User != nil {
		b.WriteString(Masked + "@")
	}
	b.WriteString(m.values(u.Host) + path)
	for i, kv := range strings.Split(u.RawQuery, "&") {
		if i == 0 && kv == "" {
			break
		}
		b.WriteString(map[bool]string{true: "?", false: "&"}[i == 0])
		name, value, found := strings.Cut(kv, "=")
		decoded, err := url.QueryUnescape(name)
		switch {
		case !found && m.holds(kv):
			b.WriteString(Masked)
		case found && value != "" && (err != nil || sensitive(decoded) || m.holds(value)):
			b.WriteString(m.values(name) + "=" + Masked)
		default:
			b.WriteString(m.values(kv))
		}
	}
	return b.String()
}

func (m masker) header(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for name, values := range h {
		for _, v := range values {
			if sensitive(name) {
				v = Masked
			} else {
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
