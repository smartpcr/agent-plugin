package inspect

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	// part is one field of a multipart form: its headers, its name, its value.
	part = regexp.MustCompile(`(?is)(content-disposition:\s*form-data;[^\r\n]*?\bname=(?:"((?:\\.|[^"\\\r\n])*)"?|([^\s;"]*))[^\r\n]*(?:\r?\n[^\r\n]+)*\r?\n\r?\n)(.*?)(\r?\n--|$)`)
	// element is an XML start tag and the text behind it.
	element = regexp.MustCompile(`(?s)(<([\w:.-]+)(?:\s[^<>]*)?>)(<!\[CDATA\[.*?(?:\]\]>|$)|[^<]+)`)
	address = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>\\]+`)
	// userinfo is for an address that does not parse.
	userinfo = regexp.MustCompile(`(://)[^/?#@\s]*@`)
	pairName = regexp.MustCompile(`([^\s?&;,="'<>]+)=`)
	scheme   = regexp.MustCompile(`(?i)^(?:bearer|basic|digest|token)[ \t]+`)
	escape   = regexp.MustCompile(`(?s)(?:\\u[0-9a-fA-F]{4})+|\\.`)
	// counts is a usage object: nothing but numbers of tokens.
	counts = regexp.MustCompile(`^\{(?:\s*"\w*tokens\w*"\s*:\s*\d+\s*,?)*\s*\}$`)
)

// maxDepth is how deep text looks into strings and parameters within each other. It
// reads a string both as JSON and for addresses, so each level can double the work,
// and a server chooses how many there are.
const maxDepth = 4

// text masks a header value, a body or an error in whichever of the forms it has:
// JSON (whole, cut off, one per line or in an event stream), a form, XML, and
// addresses and name=value pairs within prose. Below maxDepth a text that could hold
// any of these is masked whole.
func (m masker) text(s string) string {
	if m.depth > maxDepth {
		if strings.ContainsAny(s, `"<=`) || strings.Contains(s, "://") {
			return Masked
		}
		return m.values(s)
	}
	if json.Valid([]byte(s)) {
		return m.values(m.fields(s))
	}
	// First, so that no rule below takes a released value apart.
	s = m.values(s)
	if eq := strings.Index(s, "="); eq >= 0 && !strings.ContainsAny(s, " \t\r\n\"'<>") {
		if at := strings.Index(s, "://"); at < 0 || at > eq {
			return m.form(s)
		}
	}
	s = replace(part, s, func(p []string) string {
		if !sensitive(p[2] + p[3]) {
			return p[0]
		}
		return p[1] + Masked + p[5]
	})
	s = replace(element, m.fields(s), func(p []string) string {
		if !sensitive(p[2]) || strings.TrimSpace(p[3]) == "" {
			return p[0]
		}
		return p[1] + Masked
	})
	s = address.ReplaceAllStringFunc(s, func(a string) string {
		if masked := m.address(a); strings.Contains(masked, Masked) {
			return masked
		}
		return a
	})
	return m.values(m.pairs(s))
}

func replace(re *regexp.Regexp, s string, with func(groups []string) string) string {
	return re.ReplaceAllStringFunc(s, func(found string) string { return with(re.FindStringSubmatch(found)) })
}

// fields masks the JSON in s: whatever value stands under a sensitive name, and
// what text masks within every other string. Each quote is taken as the start of a
// string, so that a stray one before the JSON does not hide a field.
func (m masker) fields(s string) string {
	var b strings.Builder
	for {
		open := unescapedQuote(s)
		if open < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:open+1])
		s = s[open+1:]
		end := unescapedQuote(s)
		if end < 0 {
			b.WriteString(m.literal(s))
			return b.String()
		}
		raw, rest := s[:end], s[end+1:]
		value := strings.TrimLeft(rest, " \t\r\n")
		if name := unescape(raw); strings.HasPrefix(value, ":") && sensitive(name) {
			value = strings.TrimLeft(value[1:], " \t\r\n")
			n := valueEnd(value)
			b.WriteString(raw + s[end:len(s)-len(value)])
			if keep(name, value[:n]) {
				b.WriteString(value[:n])
			} else {
				b.WriteString(`"` + Masked + `"`)
			}
			s = value[n:]
			continue
		}
		b.WriteString(m.literal(raw))
		s = s[end:]
	}
}

// literal masks the inside of a JSON string, which is written anew only when
// something in it is masked.
func (m masker) literal(raw string) string {
	s := unescape(raw)
	m.depth++
	masked := m.text(s)
	switch {
	case masked == s:
		return raw
	case s == raw:
		return masked
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(masked) != nil {
		return Masked
	}
	return strings.TrimSuffix(b.String(), "\"\n")[1:]
}

// keep reports whether a value under a sensitive name is no credential: none at
// all, or a count of a model's tokens.
func keep(name, value string) bool {
	switch value {
	case "", "true", "false", "null", `""`, "[]", "{}":
		return true
	}
	if !strings.Contains(strings.ToLower(name), "tokens") {
		return false
	}
	return counts.MatchString(value) || strings.Trim(value, "0123456789") == ""
}

// valueEnd is the length of the JSON value s starts with; all of s when it is cut.
func valueEnd(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			n := unescapedQuote(s[i+1:])
			if n < 0 {
				return len(s)
			}
			if i += n + 1; depth == 0 {
				return i + 1
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth--; depth == 0 {
				return i + 1
			} else if depth < 0 {
				return i
			}
		case ',', ' ', '\t', '\r', '\n':
			if depth == 0 {
				return i
			}
		}
	}
	return len(s)
}

func unescapedQuote(s string) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// unescape reads the inside of a JSON string, and leaves what is no escape as it is.
func unescape(raw string) string {
	return escape.ReplaceAllStringFunc(raw, func(e string) string {
		var s string
		if json.Unmarshal([]byte(`"`+e+`"`), &s) != nil {
			return e
		}
		return s
	})
}

// form masks a form or a fragment, which may also be an address without a scheme,
// from its path on: that path is then no part of the first parameter's name.
func (m masker) form(s string) string {
	at := strings.IndexAny(s, "?#")
	if at < 0 || s[0] != '/' || strings.ContainsAny(s[:at], "=&") {
		return m.query(s)
	}
	return m.pairs(m.written(s[:at])) + s[at:at+1] + m.query(s[at+1:])
}

// query masks a query or a form. A parameter reaches to the next &, and its name to
// the first =, whatever other punctuation they hold, encoded or not.
func (m masker) query(s string) string {
	params := strings.Split(m.values(s), "&")
	for i, kv := range params {
		name, value, found := strings.Cut(kv, "=")
		if !found {
			name, value = "", kv
		}
		decodedName, err := url.QueryUnescape(name)
		decoded, verr := url.QueryUnescape(value)
		switch {
		case value == "":
			params[i] = m.written(kv)
		case err != nil || verr != nil || sensitive(decodedName) || m.credential(decoded):
			params[i] = Masked
			if found {
				params[i] = m.written(name) + "=" + Masked
			}
		default:
			params[i] = m.written(kv)
		}
	}
	return strings.Join(params, "&")
}

// credential reports whether the decoded value of a parameter holds one itself.
func (m masker) credential(v string) bool {
	if strings.ContainsAny(v, `"<`) || strings.Contains(v, "://") {
		m.depth++
		return m.text(v) != v
	}
	return m.values(v) != v || m.pairs(v) != v
}

// pairs masks name=value pairs within other text. The value of a sensitive name may
// be quoted, and unquoted it reaches past commas.
func (m masker) pairs(s string) string {
	var b strings.Builder
	for {
		at := pairName.FindStringSubmatchIndex(s)
		if at == nil {
			b.WriteString(s)
			return b.String()
		}
		name := s[at[2]:at[3]]
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		b.WriteString(s[:at[1]])
		s = s[at[1]:]
		n := strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`&;,="'<>`, r) })
		if n < 0 {
			n = len(s)
		}
		if sensitive(name) {
			n = pairEnd(s)
		} else if !m.holds(s[:n]) {
			continue
		}
		if n > 0 {
			b.WriteString(Masked)
		}
		s = s[n:]
	}
}

func pairEnd(s string) int {
	if s != "" && (s[0] == '"' || s[0] == '\'') {
		for i := 1; i < len(s); i++ {
			switch s[i] {
			case '\\':
				i++
			case s[0]:
				return i + 1
			}
		}
		return len(s)
	}
	start := len(scheme.FindString(s))
	if n := strings.IndexFunc(s[start:], func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`&;"'<>`, r) }); n >= 0 {
		return start + n
	}
	return len(s)
}

// sensitiveSegment reports whether one of the words of a composed name, such as
// user[code] or ns:code, is a sensitive name.
func sensitiveSegment(name string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(name, func(r rune) bool {
		return r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), func(w string) bool { return slices.Contains(sensitiveNames, w) })
}
