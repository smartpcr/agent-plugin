// Package search is the full-text search of sessions (DH-D-VIEW-6, C92): what a
// committed event contributes to the index, how its text is prepared for the
// stock FTS5 tokenizer, how a user's query becomes an FTS5 expression whose
// operators are literal, and the keyset cursor of a result page.
//
// The package does no I/O. The store (internal/session/store/sqlite, the only
// importer of the SQLite driver) writes the search_docs row and its event_fts
// row in the same transaction as the event, so a search in any process sees an
// event as soon as it is committed and never before.
//
// Text in Chinese, Japanese and Korean has no spaces between words, and the
// stock unicode61 tokenizer would make a whole run one token. Prepare puts a
// space around every such character, so each is a token, and Match turns a run
// in a query into a phrase of its characters: one-, two- and many-character
// queries then find the run wherever it occurs.
package search

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/retain"
)

// CodeBadCursor is the error of a cursor that is malformed or belongs to a
// query of the other mode.
const CodeBadCursor store.Code = "search/bad-cursor"

// MaxDocBytes bounds the text one event contributes; a longer text keeps its
// head, cut on a rune boundary.
const MaxDocBytes = 64 << 10

// DefaultLimit is a page when the query names none; MaxLimit bounds a page.
const (
	DefaultLimit = 20
	MaxLimit     = 200
)

// Mode is how a query matches.
type Mode int

// The modes.
const (
	// Ranked matches every word of the query as a token phrase and orders hits
	// by relevance (FTS5 bm25), then by document.
	Ranked Mode = iota
	// Literal matches the query as a case-folded substring of the text, also
	// inside a token, and orders hits by document (commit order).
	Literal
)

// String names the mode.
func (m Mode) String() string {
	switch m {
	case Ranked:
		return "ranked"
	case Literal:
		return "literal"
	}
	return "mode(" + strconv.Itoa(int(m)) + ")"
}

// Doc is what one event contributes to the index.
type Doc struct {
	Seq  store.Seq
	Role string
	Text string
}

// Query is one search.
type Query struct {
	Text string
	Mode Mode
	// Sessions limits the search to these session ids; empty is every active
	// session. The caller passes what its visibility allows.
	Sessions []string
	// Limit is the page size, DefaultLimit when 0, at most MaxLimit.
	Limit int
	// Cursor is the Next of the previous page, "" for the first.
	Cursor string
}

// PageLimit is q's page size within the bounds.
func (q Query) PageLimit() int {
	switch {
	case q.Limit <= 0:
		return DefaultLimit
	case q.Limit > MaxLimit:
		return MaxLimit
	}
	return q.Limit
}

// Hit is one matching event.
type Hit struct {
	Session string
	Seq     store.Seq
	Role    string
	Snippet string
	// Rank is the FTS5 bm25 value of a ranked hit (lower is better), 0 in
	// literal mode.
	Rank float64
	// DocID is the document's key, the keyset tie-break.
	DocID int64
}

// Page is one page of hits; Next is "" after the last.
type Page struct {
	Hits []Hit
	Next string
}

// Documents is what recs contribute to the index, one Doc per record that
// carries searchable text. The extraction rule is upstream's: messages, tool
// calls and results, failure detail and titles; never reasoning. A payload the
// rule cannot read contributes nothing: the index never refuses an event.
func Documents(recs []store.Record) []Doc {
	var out []Doc
	for _, r := range recs {
		role, text := Extract(r.Type, r.Payload)
		if text == "" {
			continue
		}
		out = append(out, Doc{Seq: r.Seq, Role: role, Text: text})
	}
	return out
}

// The payload shapes the extraction reads, decoded loosely so a field it does
// not need never fails it.
type (
	textJSON  struct{ Text string }
	partJSON  struct{ Text *textJSON }
	blockJSON struct {
		Text    *textJSON
		ToolUse *struct {
			Name string
			Args json.RawMessage
		} `json:"tool_use"`
		ToolResult *struct{ Parts []partJSON } `json:"tool_result"`
	}
	messageJSON struct {
		Role   string
		Blocks []blockJSON
	}
	failureJSON struct{ Message string }
)

// Extract is the role and the text of one event of type typ, "" when it has
// none to index.
func Extract(typ, payload string) (role, text string) {
	var b strings.Builder
	switch typ {
	case "user/message", "assistant/message", "tool/result":
		var p struct{ Message messageJSON }
		if json.Unmarshal([]byte(payload), &p) != nil {
			return "", ""
		}
		role = p.Message.Role
		for _, bl := range p.Message.Blocks {
			switch {
			case bl.Text != nil:
				line(&b, bl.Text.Text)
			case bl.ToolUse != nil:
				line(&b, bl.ToolUse.Name)
				line(&b, string(bl.ToolUse.Args))
			case bl.ToolResult != nil:
				for _, pt := range bl.ToolResult.Parts {
					if pt.Text != nil {
						line(&b, pt.Text.Text)
					}
				}
			}
		}
	case "tool/call":
		var p struct{ Name, Arguments string }
		if json.Unmarshal([]byte(payload), &p) != nil {
			return "", ""
		}
		role = "tool-call"
		line(&b, p.Name)
		line(&b, p.Arguments)
	case "session/title":
		var p struct{ Title string }
		if json.Unmarshal([]byte(payload), &p) != nil {
			return "", ""
		}
		role = "title"
		line(&b, p.Title)
	case "turn/end":
		var p struct {
			Reason struct {
				Detail  string `json:"reason"`
				Failure *failureJSON
			}
		}
		if json.Unmarshal([]byte(payload), &p) != nil {
			return "", ""
		}
		role = "failure"
		line(&b, p.Reason.Detail)
		if p.Reason.Failure != nil {
			line(&b, p.Reason.Failure.Message)
		}
	case "assistant/attempt":
		var p struct{ Failure *failureJSON }
		if json.Unmarshal([]byte(payload), &p) != nil || p.Failure == nil {
			return "", ""
		}
		role = "failure"
		line(&b, p.Failure.Message)
	default:
		return "", ""
	}
	if b.Len() == 0 {
		return "", ""
	}
	return role, bound(b.String())
}

func line(b *strings.Builder, s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	if b.Len() > 0 {
		b.WriteByte('\n')
	}
	b.WriteString(s)
}

// bound keeps the head of s within MaxDocBytes, on a rune boundary.
func bound(s string) string {
	if len(s) <= MaxDocBytes {
		return s
	}
	r := retain.Text(retain.Head, MaxDocBytes)
	_, _ = r.WriteString(s)
	return r.Result().Head
}

// IsCJK reports whether r is written without spaces between words: Han,
// Hiragana, Katakana or Hangul.
func IsCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// Prepare is the text the FTS5 table holds for text: every CJK character
// stands alone between spaces; everything else is left to the tokenizer.
func Prepare(text string) string {
	var b strings.Builder
	b.Grow(len(text) + len(text)/2)
	prev := false
	for _, r := range text {
		cjk := IsCJK(r)
		if cjk || prev {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prev = cjk
	}
	return b.String()
}

// Fold is the case-folded form literal mode compares.
func Fold(s string) string { return strings.ToLower(s) }

// Match is the FTS5 expression of a ranked query: each whitespace-separated
// word, prepared, becomes one quoted phrase, and the phrases are ANDed. Quoting
// makes every FTS5 operator (AND, OR, NOT, NEAR, *, ^, :, parentheses) literal
// text. ok is false when the query has no word with a letter or a digit.
func Match(q string) (expr string, ok bool) {
	var parts []string
	for _, w := range strings.Fields(q) {
		if !strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			continue
		}
		parts = append(parts, `"`+strings.ReplaceAll(Prepare(w), `"`, `""`)+`"`)
	}
	return strings.Join(parts, " "), len(parts) > 0
}

// Snippet is up to width runes on each side of the first case-folded
// occurrence of the query (of its first word, for a query with several) in
// text, with an ellipsis where text was cut. Without an occurrence it is the
// start of text.
func Snippet(text, q string, width int) string {
	fold := Fold(text)
	needle := Fold(strings.TrimSpace(q))
	at := strings.Index(fold, needle)
	if at < 0 || needle == "" {
		needle, at = "", -1
		if f := strings.Fields(Fold(q)); len(f) > 0 {
			needle = f[0]
			at = strings.Index(fold, needle)
		}
	}
	if at < 0 || len(fold) != len(text) {
		// No occurrence, or a fold that changed byte lengths and so cannot
		// map an offset back: show the start.
		at, needle = 0, ""
	}
	start := at
	for n := 0; n < width && start > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(text[:start])
		start -= size
	}
	end := at + len(needle)
	for n := 0; n < width && end < len(text); n++ {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}
	out := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		out = "…" + out
	}
	if end < len(text) {
		out += "…"
	}
	return out
}

// Cursor is the keyset position after the last hit of a page.
type Cursor struct {
	Mode  Mode
	Rank  float64
	DocID int64
}

// Encode is c as the opaque Next of a page.
func (c Cursor) Encode() string {
	return strconv.Itoa(int(c.Mode)) + ":" + strconv.FormatFloat(c.Rank, 'g', -1, 64) + ":" + strconv.FormatInt(c.DocID, 10)
}

// ParseCursor reads the Next of a page of a query of mode m; ok is false for
// "", the first page.
func ParseCursor(s string, m Mode) (c Cursor, ok bool, err error) {
	if s == "" {
		return Cursor{}, false, nil
	}
	f := strings.Split(s, ":")
	if len(f) != 3 {
		return Cursor{}, false, store.Errorf(CodeBadCursor, "search cursor %q is malformed", s)
	}
	mode, err1 := strconv.Atoi(f[0])
	rank, err2 := strconv.ParseFloat(f[1], 64)
	doc, err3 := strconv.ParseInt(f[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || Mode(mode) != m {
		return Cursor{}, false, store.Errorf(CodeBadCursor, "search cursor %q does not belong to a %s query", s, m)
	}
	return Cursor{Mode: m, Rank: rank, DocID: doc}, true, nil
}
