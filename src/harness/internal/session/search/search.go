// Package search is the full-text search of sessions (DH-D-VIEW-6, C92): what a
// committed event contributes to the index, how its text is prepared for the
// stock FTS5 tokenizer, how a user's query becomes one quoted FTS5 phrase, and
// how the matching documents are ordered and paged (session-views.md §5,
// "Search").
//
// The package does no I/O. The store (internal/session/store/sqlite, the only
// importer of the SQLite driver) writes the search_docs row and its event_fts
// row in the same transaction as the event, so a search in any process sees an
// event as soon as it is committed and never before. The store reads at most
// MaxCandidates matching documents; Rank orders them here on keys that each
// belong to one document, so a keyset cursor stays valid when other documents
// or sessions change.
//
// Text in Chinese, Japanese and Korean has no spaces between words, and the
// stock unicode61 tokenizer would make a whole run one token. Prepare writes
// each run as its overlapping two-character pieces plus its last character;
// a query is prepared the same way without that last character, so a query of
// two or more characters is a phrase of pieces found wherever the run occurs,
// and a one-character query is a prefix query on that character.
package search

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/retain"
)

// CodeBadCursor is the error of a cursor that is malformed or belongs to a
// query of the other mode.
const CodeBadCursor store.Code = "search/bad-cursor"

// CodeUnsupported is the error of a search the store cannot run: an unknown
// mode, or a store without a search index.
const CodeUnsupported store.Code = "search/unsupported"

// MaxCandidates bounds the matching documents one search ranks; the newest are
// kept, and Page.Truncated says the cut happened.
const MaxCandidates = 1000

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
	// Ranked matches the prepared query as one phrase of whole tokens.
	Ranked Mode = iota
	// Literal matches the query as a case-folded substring of the text, also
	// inside a token.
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
	// session. A search of exactly one session returns its events; any other
	// search groups by session and returns each session's strongest event.
	Sessions []string
	// Group makes a search of one session return its strongest event alone, as
	// a search of several does.
	Group bool
	// Filter narrows the matches before the candidate cut.
	Filter Filter
	// Visible, when set, says whether the reader may see a session; hits of a
	// session it may not see are dropped before ranking and grouping, so a
	// page never holds them and they never shift the cursor.
	// internal/session/query sets it from the caller's visibility.
	Visible func(session string) (bool, error)
	// Admit, when set, is asked about each event of a visible session; an event
	// it refuses is dropped before ranking, as a hidden session's is.
	// internal/session/query sets it from Filter.Surfaces.
	Admit func(session string, seq store.Seq) (bool, error)
	// Limit is the page size, DefaultLimit when 0, at most MaxLimit.
	Limit int
	// Cursor is the Next of the previous page, "" for the first.
	Cursor string
}

// Filter narrows a search; its clauses are ANDed and a zero clause filters
// nothing. Every bound is inclusive.
type Filter struct {
	// Except is a session whose events never match.
	Except string
	// CreatedFrom and CreatedTo bound the session's creation.
	CreatedFrom, CreatedTo time.Time
	// Parents keeps the sessions whose parent is one of these ids, and Roots
	// those without a parent; with both, either. A session's parent is the
	// session that created it, else the one it was forked from.
	Parents []string
	Roots   bool
	// SeqFrom and SeqTo bound the event's seq.
	SeqFrom store.Seq
	SeqTo   *store.Seq
	// TimeFrom and TimeTo bound the event's commit time.
	TimeFrom, TimeTo time.Time
	// Types are the event types that match.
	Types []string
	// Surfaces are the surface classes that match (views.ClassCurrent and its
	// siblings). The index does not hold them: a store applies the clause
	// through Query.Admit.
	Surfaces []string
}

// Grouped reports whether q returns one hit per session.
func (q Query) Grouped() bool { return q.Group || len(q.Sessions) != 1 }

// Searcher is a store with a full-text index.
type Searcher interface {
	Search(ctx context.Context, q Query) (Page, error)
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
	// Count is how often the query occurs in the event's text.
	Count int
}

// Page is one page of hits; Next is "" after the last. Truncated says matches
// were left out of the ranking: more than MaxCandidates documents matched and
// only the newest were ranked, or internal/session/query could not apply
// Filter.Surfaces to every session within its bound.
type Page struct {
	Hits      []Hit
	Next      string
	Truncated bool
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

// Prepare is the text the FTS5 table holds for text: each run of CJK
// characters stands apart, written as its overlapping two-character pieces
// and then its last character; everything else is left to the tokenizer.
func Prepare(text string) string {
	s, _ := prepare(text, false)
	return s
}

// prepare is Prepare; for a query (query set) the run that ends the query
// omits its last character, since the text's run may go on past it, and when
// that run is one character, prefix says the phrase's last token is a prefix.
func prepare(text string, query bool) (s string, prefix bool) {
	rs := []rune(text)
	var b strings.Builder
	b.Grow(len(text) * 2)
	for i := 0; i < len(rs); {
		if !IsCJK(rs[i]) {
			b.WriteRune(rs[i])
			i++
			continue
		}
		j := i
		for j < len(rs) && IsCJK(rs[j]) {
			j++
		}
		run, ends := rs[i:j], query && !slices.ContainsFunc(rs[j:], isWord)
		b.WriteByte(' ')
		for k := 0; k+1 < len(run); k++ {
			b.WriteString(string(run[k : k+2]))
			b.WriteByte(' ')
		}
		if !ends || len(run) == 1 {
			b.WriteRune(run[len(run)-1])
			b.WriteByte(' ')
		}
		prefix = ends && len(run) == 1
		i = j
	}
	return b.String(), prefix
}

// Fold is the case-folded form literal mode compares.
func Fold(s string) string { return strings.ToLower(s) }

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// Match is the FTS5 expression of a ranked query: the prepared query bound as
// one quoted phrase, so its words match only adjacent and in order, and every
// FTS5 operator (AND, OR, NOT, NEAR, *, ^, :, parentheses) is literal text.
// A query that ends in a one-character CJK run is a prefix phrase (its last
// token a prefix), so a one-character query finds every piece it starts. ok is
// false when the query has no letter or digit.
func Match(q string) (expr string, ok bool) {
	q = strings.TrimSpace(q)
	if !strings.ContainsFunc(q, isWord) {
		return "", false
	}
	p, prefix := prepare(q, true)
	expr = `"` + strings.ReplaceAll(p, `"`, `""`) + `"`
	if prefix {
		expr += "*"
	}
	return expr, true
}

// tokens approximates the unicode61 tokens of prepared text: case-folded runs
// of letters and digits.
func tokens(s string) []string {
	return strings.FieldsFunc(Fold(s), func(r rune) bool { return !isWord(r) })
}

// counter is how often q occurs in a document's text: in ranked mode the
// phrase occurrences in its prepared tokens (the last token as a prefix when
// Match made it one), in literal mode the case-folded substring occurrences.
// A matched document counts at least once.
func counter(q Query) func(text string) int {
	text := strings.TrimSpace(q.Text)
	var count func(string) int
	if q.Mode == Literal {
		needle := Fold(text)
		count = func(t string) int { return strings.Count(Fold(t), needle) }
	} else {
		p, prefix := prepare(text, true)
		phrase := tokens(p)
		count = func(t string) int {
			doc, n := tokens(Prepare(t)), 0
			for i := 0; len(phrase) > 0 && i+len(phrase) <= len(doc); i++ {
				last := len(phrase) - 1
				if slices.Equal(doc[i:i+last], phrase[:last]) &&
					(doc[i+last] == phrase[last] || prefix && strings.HasPrefix(doc[i+last], phrase[last])) {
					n++
				}
			}
			return n
		}
	}
	return func(t string) int { return max(count(t), 1) }
}

// Candidate is one matching document as the store read it.
type Candidate struct {
	Session string
	Seq     store.Seq
	Role    string
	Text    string
	// Time is the event's time, Unix milliseconds.
	Time int64
}

// Key is a hit's place in the order: more occurrences, then shorter text, then
// newer, then session and seq. Every field is a property of one document.
type Key struct {
	Count   int
	Len     int
	Time    int64
	Session string
	Seq     store.Seq
}

// Compare is -1 when k comes before o, 1 after, 0 for the same document.
func (k Key) Compare(o Key) int {
	return cmp.Or(cmp.Compare(o.Count, k.Count), cmp.Compare(k.Len, o.Len), cmp.Compare(o.Time, k.Time),
		strings.Compare(k.Session, o.Session), cmp.Compare(k.Seq, o.Seq))
}

// Rank is the page of q over the store's candidates: those of sessions q may
// not see dropped, ordered by Key, grouped by session unless q searches one,
// and cut after q's cursor. truncated says the store cut the candidates.
func Rank(q Query, cands []Candidate, truncated bool) (Page, error) {
	cur, after, err := ParseCursor(q.Cursor, q.Mode)
	if err != nil {
		return Page{}, err
	}
	type ranked struct {
		k Key
		c Candidate
	}
	count := counter(q)
	seen := map[string]bool{}
	hs := make([]ranked, 0, len(cands))
	for _, c := range cands {
		if q.Visible != nil {
			ok, known := seen[c.Session]
			if !known {
				if ok, err = q.Visible(c.Session); err != nil {
					return Page{}, err
				}
				seen[c.Session] = ok
			}
			if !ok {
				continue
			}
		}
		hs = append(hs, ranked{Key{Count: count(c.Text), Len: len(c.Text), Time: c.Time, Session: c.Session, Seq: c.Seq}, c})
	}
	slices.SortFunc(hs, func(a, b ranked) int { return a.k.Compare(b.k) })
	if q.Grouped() {
		strongest := map[string]bool{}
		hs = slices.DeleteFunc(hs, func(h ranked) bool {
			if strongest[h.c.Session] {
				return true
			}
			strongest[h.c.Session] = true
			return false
		})
	}
	if after {
		i := 0
		for i < len(hs) && hs[i].k.Compare(cur.Key) <= 0 {
			i++
		}
		hs = hs[i:]
	}
	page := Page{Truncated: truncated}
	limit := q.PageLimit()
	for i, h := range hs {
		if i == limit {
			page.Next = Cursor{Mode: q.Mode, Key: hs[i-1].k}.Encode()
			break
		}
		page.Hits = append(page.Hits, Hit{Session: h.c.Session, Seq: h.c.Seq, Role: h.c.Role,
			Snippet: Snippet(h.c.Text, q.Text, snippetWidth), Count: h.k.Count})
	}
	return page, nil
}

// snippetWidth is how many runes a hit's snippet shows on each side of the
// match.
const snippetWidth = 40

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

// Cursor is the keyset position after the last hit of a page: that hit's Key.
type Cursor struct {
	Mode Mode
	Key  Key
}

// Encode is c as the opaque Next of a page; the session id is last, so it may
// hold any character.
func (c Cursor) Encode() string {
	k := c.Key
	return strings.Join([]string{strconv.Itoa(int(c.Mode)), strconv.Itoa(k.Count), strconv.Itoa(k.Len),
		strconv.FormatInt(k.Time, 10), strconv.FormatUint(uint64(k.Seq), 10), k.Session}, ":")
}

// ParseCursor reads the Next of a page of a query of mode m; ok is false for
// "", the first page.
func ParseCursor(s string, m Mode) (c Cursor, ok bool, err error) {
	if s == "" {
		return Cursor{}, false, nil
	}
	f := strings.SplitN(s, ":", 6)
	if len(f) != 6 {
		return Cursor{}, false, store.Errorf(CodeBadCursor, "search cursor %q is malformed", s)
	}
	mode, err1 := strconv.Atoi(f[0])
	count, err2 := strconv.Atoi(f[1])
	n, err3 := strconv.Atoi(f[2])
	t, err4 := strconv.ParseInt(f[3], 10, 64)
	seq, err5 := strconv.ParseUint(f[4], 10, 64)
	if err := cmp.Or(err1, err2, err3, err4, err5); err != nil || Mode(mode) != m {
		return Cursor{}, false, store.Errorf(CodeBadCursor, "search cursor %q does not belong to a %s query", s, m)
	}
	return Cursor{Mode: m, Key: Key{Count: count, Len: n, Time: t, Session: f[5], Seq: store.Seq(seq)}}, true, nil
}
