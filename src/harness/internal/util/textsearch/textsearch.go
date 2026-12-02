// Package textsearch is the one pick-list filter of the harness (DH-D-UTIL-12,
// DH-LIB-FUZZYSORT, upstream util.text-search): every menu and completion list
// matches typed text by the same rule.
//
// Each item offers fuzzy keys (names, titles) and substring keys (descriptions,
// paths). A query is split into terms at white space; every term must match some
// key of an item. A term scores by its best tier, best first:
//
//  1. a prefix of a name;
//  2. a substring of a name;
//  3. the term's letters in order inside a name, the first letter at a word start;
//  4. a substring of a description.
//
// An item ranks by its worst term's tier, then by the sum of its terms' tiers, then
// by the letters-in-order score (higher first), then by its place in the list, so
// ties keep the list's own order and the same list and query always give the same
// order. A blank query returns the list unchanged. No typing error is tolerated
// (DH-ADR-UTIL-9).
//
// Text is folded before comparing: case, full-width and half-width forms
// (compatibility decomposition), the combining accents U+0300 to U+036F and the
// letters with a built-in stroke such as ł and ø. A word starts after a separator,
// at a capital that follows a lower-case letter, and at every character of a
// script written without spaces.
//
// An Index is immutable and holds memory only: it cannot fail and owns no
// resource. Update reuses the preparation of strings the old index already held.
package textsearch

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Keys are the strings an item offers to the filter.
type Keys struct {
	// Fuzzy are names and titles: matched by prefix, substring and letters in order.
	Fuzzy []string
	// Substring are descriptions and paths: matched by substring only.
	Substring []string
}

// Tier is how a term matched, best first. Zero is no match.
type Tier int

// The tiers.
const (
	NamePrefix Tier = iota + 1
	NameSubstring
	NameLetters
	DescriptionSubstring
)

// Index is a prepared list. A nil *Index is an empty list.
type Index struct {
	items []preparedItem
	cache map[string]*prepared
}

type preparedItem struct {
	fuzzy     []*prepared
	substring []*prepared
}

// prepared is one folded string: its runes and which of them start a word.
type prepared struct {
	runes []rune
	start []bool
}

// New prepares items for searching.
func New(items []Keys) *Index {
	return (*Index)(nil).Update(items)
}

// Update returns a new index over items. A string the receiver already prepared
// is reused, not folded again; the receiver is unchanged, and the new index keeps
// only the strings of items. A nil receiver prepares everything.
func (ix *Index) Update(items []Keys) *Index {
	var old map[string]*prepared
	if ix != nil {
		old = ix.cache
	}
	next := &Index{items: make([]preparedItem, len(items)), cache: map[string]*prepared{}}
	get := func(s string) *prepared {
		if p, ok := next.cache[s]; ok {
			return p
		}
		p, ok := old[s]
		if !ok {
			p = prepare(s)
		}
		next.cache[s] = p
		return p
	}
	for i, it := range items {
		pi := preparedItem{fuzzy: make([]*prepared, len(it.Fuzzy)), substring: make([]*prepared, len(it.Substring))}
		for j, s := range it.Fuzzy {
			pi.fuzzy[j] = get(s)
		}
		for j, s := range it.Substring {
			pi.substring[j] = get(s)
		}
		next.items[i] = pi
	}
	return next
}

// Len is the number of items.
func (ix *Index) Len() int {
	if ix == nil {
		return 0
	}
	return len(ix.items)
}

// Search returns the positions of the items that match query, in rank order.
func (ix *Index) Search(query string) []int {
	terms := strings.Fields(query)
	if len(terms) == 0 {
		all := make([]int, ix.Len())
		for i := range all {
			all[i] = i
		}
		return all
	}
	folded := make([][]rune, len(terms))
	for i, t := range terms {
		folded[i] = prepare(t).runes
	}
	type hit struct {
		pos, worst, sum, score int
	}
	var hits []hit
	if ix != nil {
		for pos, it := range ix.items {
			h := hit{pos: pos}
			matched := true
			for _, term := range folded {
				tier, score := it.best(term)
				if tier == 0 {
					matched = false
					break
				}
				h.worst = max(h.worst, int(tier))
				h.sum += int(tier)
				h.score += score
			}
			if matched {
				hits = append(hits, h)
			}
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(a.worst, b.worst), cmp.Compare(a.sum, b.sum), cmp.Compare(b.score, a.score), cmp.Compare(a.pos, b.pos))
	})
	out := make([]int, len(hits))
	for i, h := range hits {
		out[i] = h.pos
	}
	return out
}

// Match reports the best tier of one query term against keys, and the
// letters-in-order score when that is the tier; Tier 0 is no match. It is the
// rule Search applies to each term.
func Match(term string, keys Keys) (Tier, int) {
	return New([]Keys{keys}).items[0].best(prepare(strings.TrimSpace(term)).runes)
}

// best is the best tier of term over the item's keys.
func (it preparedItem) best(term []rune) (Tier, int) {
	if len(term) == 0 {
		return NamePrefix, 0
	}
	best, bestScore := Tier(0), 0
	better := func(t Tier, s int) {
		if best == 0 || t < best || (t == best && s > bestScore) {
			best, bestScore = t, s
		}
	}
	for _, p := range it.fuzzy {
		switch at := index(p.runes, term); {
		case at == 0:
			better(NamePrefix, 0)
		case at > 0:
			better(NameSubstring, 0)
		default:
			if s, ok := letters(p, term); ok {
				better(NameLetters, s)
			}
		}
	}
	if best == 0 {
		for _, p := range it.substring {
			if index(p.runes, term) >= 0 {
				better(DescriptionSubstring, 0)
				break
			}
		}
	}
	return best, bestScore
}

// The letters-in-order score: each matched letter counts one, a letter right
// after the previous one adds scoreConsecutive, a letter at a word start adds
// scoreWord, and each letter skipped between matched letters costs scoreGap,
// up to maxGapCost per gap: kept below scoreWord so a jump to a later word
// start still gains.
const (
	scoreConsecutive = 8
	scoreWord        = 6
	scoreGap         = 1
	maxGapCost       = 5
)

// letters scores the best alignment of term's letters in order in p whose first
// letter is at a word start. It tries every alignment, so a later word start is
// found even when an earlier letter would match first.
func letters(p *prepared, term []rune) (int, bool) {
	n, m := len(p.runes), len(term)
	if m > n {
		return 0, false
	}
	const none = -1 << 30
	prev := make([]int, n)
	cur := make([]int, n)
	for i := range n {
		prev[i] = none
		if p.runes[i] == term[0] && p.start[i] {
			prev[i] = 1 + scoreWord
		}
	}
	for j := 1; j < m; j++ {
		// near is the best prev[k] - scoreGap*(i-k-1) over k < i-1: every skipped
		// letter costs scoreGap, so it falls by scoreGap as i advances. far is
		// the best prev[k] - maxGapCost over the k whose gap reached the cap.
		// The capped cost of any k is the larger of the two.
		near, far := none, none
		for i := range n {
			cur[i] = none
			if near != none {
				near -= scoreGap
			}
			if i >= 2 && prev[i-2] != none {
				near = max(near, prev[i-2]-scoreGap)
			}
			if k := i - 1 - maxGapCost/scoreGap; k >= 0 && prev[k] != none {
				far = max(far, prev[k]-maxGapCost)
			}
			run := max(near, far)
			if p.runes[i] != term[j] {
				continue
			}
			gain := 1
			if p.start[i] {
				gain += scoreWord
			}
			if run != none {
				cur[i] = run + gain
			}
			if i >= 1 && prev[i-1] != none {
				cur[i] = max(cur[i], prev[i-1]+scoreConsecutive+gain)
			}
		}
		prev, cur = cur, prev
	}
	best := none
	for _, s := range prev {
		best = max(best, s)
	}
	return best, best != none
}

// index is the first rune offset of sub in s, or -1.
func index(s, sub []rune) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if slices.Equal(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

// strokes are the letters with a built-in stroke, which no decomposition removes.
var strokes = map[rune]rune{
	'ł': 'l', 'Ł': 'l', 'ø': 'o', 'Ø': 'o', 'đ': 'd', 'Đ': 'd', 'ħ': 'h', 'Ħ': 'h',
	'ŧ': 't', 'Ŧ': 't', 'ƀ': 'b', 'Ƀ': 'b', 'ɨ': 'i', 'Ɨ': 'i', 'ƶ': 'z', 'Ƶ': 'z',
}

// prepare folds s and marks its word starts: compatibility decomposition, the
// accents and strokes removed, canonical composition again (so a Hangul syllable
// or a half-width kana with its voicing mark is one rune), word starts read with
// case, then lower case rune by rune. Queries and items go through the same
// function, so they compare.
func prepare(s string) *prepared {
	var b strings.Builder
	for _, r := range norm.NFKD.String(s) {
		if r >= 0x0300 && r <= 0x036F {
			continue
		}
		if st, ok := strokes[r]; ok {
			r = st
		}
		b.WriteRune(r)
	}
	p := &prepared{}
	var last rune
	for i, r := range []rune(norm.NFC.String(b.String())) {
		ws := isWord(r) && (i == 0 || !isWord(last) || (unicode.IsLower(last) && unicode.IsUpper(r)) || unspaced(r))
		p.runes = append(p.runes, unicode.ToLower(r))
		p.start = append(p.start, ws)
		last = r
	}
	return p
}

func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// unspaced reports a rune of a script written without spaces between words.
func unspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}
