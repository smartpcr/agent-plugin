package ui

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
)

// Integrity is the subresource-integrity value of b, "sha384-<base64>": what a
// script's integrity attribute, the import map's integrity entry and, quoted, the
// CSP hash source of the same bytes all carry (F-5, M3-C-3).
func Integrity(b []byte) string {
	s := sha512.Sum384(b)
	return "sha384-" + base64.StdEncoding.EncodeToString(s[:])
}

// ImportMap is a page's import map (DH-D-UICORE-4, F-5): the URL each bare
// specifier (an island's tag) imports and the integrity of each module URL.
// host/web composes it at the table swap from the same scripts whose hashes it
// joins to the CSP, and the page layout draws Script from that table, so the two
// cannot disagree.
type ImportMap struct {
	Imports   map[string]string `json:"imports"`
	Integrity map[string]string `json:"integrity"`
}

// Empty reports whether m imports nothing; an empty map is not drawn.
func (m ImportMap) Empty() bool { return len(m.Imports) == 0 }

// Text is the body of m's <script type="importmap"> element: JSON with its keys
// sorted and <, > and & escaped, so it is the same bytes on every call and can
// never end the element.
func (m ImportMap) Text() string {
	out := ImportMap{Imports: map[string]string{}, Integrity: map[string]string{}}
	for k, v := range m.Imports {
		out.Imports[k] = v
	}
	for k, v := range m.Integrity {
		out.Integrity[k] = v
	}
	b, err := json.Marshal(out)
	if err != nil {
		// Unreachable: maps of strings always marshal.
		panic("ui: import map: " + err.Error())
	}
	return string(b)
}

// Hash is the integrity of Text, the CSP hash source that admits the inline
// import map without 'unsafe-inline'.
func (m ImportMap) Hash() string { return Integrity([]byte(m.Text())) }

// Script is m's <script type="importmap"> element, nothing for an empty map.
func (m ImportMap) Script() SafeHTML {
	if m.Empty() {
		return SafeHTML{}
	}
	return trusted(`<script type="importmap">` + m.Text() + `</script>`)
}

// Attr is one attribute of a CustomElement.
type Attr struct{ Name, Value string }

var (
	customTag = regexp.MustCompile(`^[a-z][a-z0-9]*-[a-z0-9-]*$`)
	dataAttr  = regexp.MustCompile(`^data-[a-z][a-z0-9-]*$`)
)

// CustomElement is <tag ...attrs>inner</tag> for a custom element name: a
// template cannot name its element by a value, so islands are drawn here. The tag
// must be lower-case, start with a letter and hold a hyphen; every attribute is a
// data- attribute whose value is escaped, so nothing here runs or requests.
func CustomElement(tag string, attrs []Attr, inner SafeHTML) (SafeHTML, error) {
	if !customTag.MatchString(tag) {
		return SafeHTML{}, fmt.Errorf("ui: %q is not a custom element name", tag)
	}
	var b strings.Builder
	b.WriteString("<" + tag)
	for _, a := range attrs {
		if !dataAttr.MatchString(a.Name) {
			return SafeHTML{}, fmt.Errorf("ui: <%s>: attribute %q is not a data- attribute", tag, a.Name)
		}
		b.WriteString(" " + a.Name + `="` + html.EscapeString(a.Value) + `"`)
	}
	b.WriteString(">" + inner.s + "</" + tag + ">")
	return trusted(b.String()), nil
}
