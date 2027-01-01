// Package mask is the pure half of DH-D-UICHAT-5 (C152, ui-chat.md §6.1): it
// finds credentials in user-written text so no view prints one. A credential
// is a match of the format table, compiled once into one expression, or a value
// the secret store has released (secret.Store.MaskString, passed in as known).
//
// The package reads nothing and keeps no state; usertext draws its spans and
// any other view prints user text through Masker.Text.
package mask

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Redacted is what Text writes in place of a credential: the store's and the
// error layer's one spelling.
const Redacted = herr.Redacted

// Format is one row of the format table: a credential shape by name.
type Format struct {
	Name    string
	Pattern string
}

// Formats is the format table, most specific first: where two rows match at
// one offset, the earlier row names the span.
var Formats = []Format{
	{"private-key", `-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`},
	{"anthropic", `sk-ant-[A-Za-z0-9_-]{20,}`},
	{"openai", `sk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,}`},
	{"github-pat", `github_pat_[A-Za-z0-9_]{22,}`},
	{"github", `gh[pousr]_[A-Za-z0-9]{36,}`},
	{"aws-access-key", `(?:AKIA|ASIA)[A-Z0-9]{16}`},
	{"google", `AIza[0-9A-Za-z_-]{35}`},
	{"slack", `xox[abprs]-[A-Za-z0-9-]{10,}`},
	{"jwt", `eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`},
}

// expr is the format table as one expression: one capture group per row, in
// table order.
var expr = compile(Formats)

func compile(fs []Format) *regexp.Regexp {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = "(" + f.Pattern + ")"
	}
	return regexp.MustCompile(strings.Join(parts, "|"))
}

// Span is one credential in a text: byte offsets and the format that matched.
type Span struct {
	Start, End int
	Format     string
}

// Masker masks credentials; the zero Masker uses the format table only.
type Masker struct {
	known func(string) string
}

// New is a Masker that also replaces the values known replaces (the secret
// store's released values, secret.Store.MaskString); nil knows none.
func New(known func(string) string) Masker { return Masker{known: known} }

// Spans are the format-table credentials of text, in order and disjoint. A
// match must not be glued to a word character on either side, so a key-shaped
// run inside a longer token (a path, a hash) is not cut out of it.
func (Masker) Spans(text string) []Span {
	var out []Span
	for _, m := range expr.FindAllStringSubmatchIndex(text, -1) {
		if !edge(text, m[0], m[1]) {
			continue
		}
		for g := 1; g <= len(Formats); g++ {
			if m[2*g] >= 0 {
				out = append(out, Span{Start: m[0], End: m[1], Format: Formats[g-1].Name})
				break
			}
		}
	}
	return out
}

func edge(text string, start, end int) bool {
	if start > 0 {
		if r, _ := utf8.DecodeLastRuneInString(text[:start]); word(r) {
			return false
		}
	}
	if end < len(text) {
		if r, _ := utf8.DecodeRuneInString(text[end:]); word(r) {
			return false
		}
	}
	return true
}

func word(r rune) bool { return r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// Known is text with the known values replaced by Redacted.
func (m Masker) Known(text string) string {
	if m.known == nil {
		return text
	}
	return m.known(text)
}

// Text is text with every credential replaced by Redacted: the format table's
// spans first, then the known values in what is left.
func (m Masker) Text(text string) string {
	spans := m.Spans(text)
	if len(spans) == 0 {
		return m.Known(text)
	}
	var b strings.Builder
	at := 0
	for _, s := range spans {
		b.WriteString(m.Known(text[at:s.Start]))
		b.WriteString(Redacted)
		at = s.End
	}
	b.WriteString(m.Known(text[at:]))
	return b.String()
}

// JSON is raw with every string in it masked, or raw masked as text when it is
// not JSON. A value is masked decoded: an escape would hide it from the mask.
func (m Masker) JSON(raw string) string {
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return m.Text(raw)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return m.Text(v)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, e := range v {
				out[m.Text(k)] = walk(e)
			}
			return out
		}
		return v
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(walk(v)) != nil {
		return ""
	}
	return strings.TrimSpace(b.String())
}
