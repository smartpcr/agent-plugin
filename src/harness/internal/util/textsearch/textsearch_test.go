package textsearch_test

import (
	"fmt"
	"runtime"
	"slices"
	"testing"
	"weak"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/textsearch"
)

func names(ns ...string) []textsearch.Keys {
	out := make([]textsearch.Keys, len(ns))
	for i, n := range ns {
		out[i] = textsearch.Keys{Fuzzy: []string{n}}
	}
	return out
}

// candidates200 is the TC-28 gate-half list: 192 fillers that match neither
// term of "rv fl", and eight crafted rows spread through the list.
func candidates200() []textsearch.Keys {
	crafted := map[int]textsearch.Keys{
		3:   {Fuzzy: []string{"flrv"}},
		5:   {Fuzzy: []string{"variant floor"}}, // r and v, but r is not at a word start
		17:  {Fuzzy: []string{"review flow"}},
		40:  {Fuzzy: []string{"rv-flags"}},
		60:  {Fuzzy: []string{"Review File Layout"}},
		80:  {Fuzzy: []string{"rover flight"}},
		120: {Fuzzy: []string{"revival"}, Substring: []string{"flush the cache"}},
		150: {Fuzzy: []string{"RvFl"}},
		190: {Fuzzy: []string{"Rêve Flâneur"}},
	}
	out := make([]textsearch.Keys, 200)
	for i := range out {
		if k, ok := crafted[i]; ok {
			out[i] = k
			continue
		}
		out[i] = textsearch.Keys{Fuzzy: []string{fmt.Sprintf("cmd-%03d", i)}, Substring: []string{"does nothing"}}
	}
	return out
}

// Given 200 candidates, the filter with "rv fl" ranks by worst tier, tier sum,
// letters score and list order (TC-28 gate half, scenario "Pick-list filter and
// argument reader").
//
//dsh:test DH-T-FUZZYSORT-1
func TestSearch200CandidatesRvFl(t *testing.T) {
	ix := textsearch.New(candidates200())
	got := ix.Search("rv fl")
	// worst 2: flrv (rv substring, fl prefix), rv-flags and RvFl (rv prefix, fl substring), in list order;
	// worst 3 sum 5: review flow, rover flight, Rêve Flâneur (equal letters score), in list order;
	// worst 3 sum 6: Review File Layout; worst 4: revival (fl only in its description).
	want := []int{3, 40, 150, 17, 80, 190, 60, 120}
	if !slices.Equal(got, want) {
		t.Fatalf("Search(rv fl) = %v, want %v", got, want)
	}
	for range 5 {
		if again := ix.Search("rv fl"); !slices.Equal(again, got) {
			t.Fatalf("repeated Search = %v, want %v", again, got)
		}
	}
}

// Upstream's examples: cpt finds compact, fab is not found inside "Refactor
// build", the four tiers rank in order, every term must match, ties keep the
// list's order, and a blank query returns the list unchanged.
//
//dsh:test DH-T-FUZZYSORT-1
func TestTiersAndTerms(t *testing.T) {
	cases := []struct {
		term string
		keys textsearch.Keys
		want textsearch.Tier
	}{
		{"cpt", textsearch.Keys{Fuzzy: []string{"compact"}}, textsearch.NameLetters},
		{"fab", textsearch.Keys{Fuzzy: []string{"Refactor build"}}, 0},
		{"com", textsearch.Keys{Fuzzy: []string{"compact"}}, textsearch.NamePrefix},
		{"pac", textsearch.Keys{Fuzzy: []string{"compact"}}, textsearch.NameSubstring},
		{"cache", textsearch.Keys{Fuzzy: []string{"clear"}, Substring: []string{"drop the cache"}}, textsearch.DescriptionSubstring},
		{"cdc", textsearch.Keys{Fuzzy: []string{"clear"}, Substring: []string{"drop the cache"}}, 0}, // descriptions take no letters-in-order
		{"COMPACT", textsearch.Keys{Fuzzy: []string{"compact"}}, textsearch.NamePrefix},
	}
	for _, c := range cases {
		if got, _ := textsearch.Match(c.term, c.keys); got != c.want {
			t.Errorf("Match(%q, %v) = %v, want %v", c.term, c.keys, got, c.want)
		}
	}

	ix := textsearch.New([]textsearch.Keys{
		{Fuzzy: []string{"x"}, Substring: []string{"compact helper"}},
		{Fuzzy: []string{"c-o-m-p-a-c-t"}},
		{Fuzzy: []string{"recompact"}},
		{Fuzzy: []string{"compact"}},
		{Fuzzy: []string{"compactor"}},
	})
	if got, want := ix.Search("compact"), []int{3, 4, 2, 1, 0}; !slices.Equal(got, want) {
		t.Errorf("tier order: Search(compact) = %v, want %v", got, want)
	}
	if got, want := ix.Search("comp help"), []int{0}; !slices.Equal(got, want) {
		t.Errorf("every term must match: Search(comp help) = %v, want %v", got, want)
	}
	if got, want := ix.Search("  "), []int{0, 1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Errorf("blank query = %v, want %v", got, want)
	}
	tied := textsearch.New(names("model b", "model a", "model c"))
	if got, want := tied.Search("mod"), []int{0, 1, 2}; !slices.Equal(got, want) {
		t.Errorf("ties: Search(mod) = %v, want %v", got, want)
	}
	if got := (*textsearch.Index)(nil).Search("x"); len(got) != 0 {
		t.Errorf("nil index Search = %v, want none", got)
	}
}

// Each skipped letter costs: a tighter alignment scores higher and ranks
// first even when listed after a looser one.
//
//dsh:test DH-T-FUZZYSORT-1
func TestGapLengthCosts(t *testing.T) {
	score := func(name string) int {
		tier, s := textsearch.Match("ab", textsearch.Keys{Fuzzy: []string{name}})
		if tier != textsearch.NameLetters {
			t.Fatalf("Match(ab, %q) tier = %v, want NameLetters", name, tier)
		}
		return s
	}
	if a, b, c := score("axb"), score("axxb"), score("axxxxxb"); !(a > b && b > c) {
		t.Errorf("scores axb=%d axxb=%d axxxxxb=%d, want strictly falling with the gap", a, b, c)
	}
	idx := textsearch.New(names("axxxxxb", "axxb"))
	if got, want := idx.Search("ab"), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("Search(ab) = %v, want the tighter axxb first %v", got, want)
	}
}

// Width, accents, strokes, camel-case humps and unspaced scripts fold and split
// words as specified.
//
//dsh:test DH-T-FUZZYSORT-2
func TestFoldingAndWordStarts(t *testing.T) {
	cases := []struct {
		term, name string
		want       textsearch.Tier
	}{
		{"comp", "ＣＯＭＰＡＣＴ", textsearch.NamePrefix},       // full-width
		{"ＣＯＭ", "compact", textsearch.NamePrefix},        // full-width query
		{"カタ", "ｶﾀｶﾅ", textsearch.NamePrefix},            // half-width katakana
		{"ガイ", "ｶﾞｲﾄﾞ", textsearch.NamePrefix},           // half-width kana with a voicing mark
		{"cafe", "Café", textsearch.NamePrefix},          // accent
		{"café", "CAFE", textsearch.NamePrefix},          // accent in the query
		{"lodz", "Łódź", textsearch.NamePrefix},          // stroke and accents
		{"soren", "Søren", textsearch.NamePrefix},        // stroke
		{"gun", "getUserName", textsearch.NameLetters},   // humps
		{"un", "get_user-name", textsearch.NameLetters},  // separators
		{"ser", "getUserName", textsearch.NameSubstring}, // inside a word, as a substring
		{"sn", "getUserName", 0},                         // s is not a word start
		{"模型", "设置模型", textsearch.NameSubstring},         // Chinese
		{"设型", "设置模型", textsearch.NameLetters},           // every Han character starts a word
		{"開く", "ファイルを開く", textsearch.NameSubstring},      // Japanese
		{"フ開", "ファイルを開く", textsearch.NameLetters},        // kana and kanji are word starts
		{"열기", "파일 열기", textsearch.NameSubstring},        // Korean
		{"파열", "파일 열기", textsearch.NameLetters},          // Korean words start after a space
	}
	for _, c := range cases {
		if got, _ := textsearch.Match(c.term, textsearch.Keys{Fuzzy: []string{c.name}}); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.term, c.name, got, c.want)
		}
	}
	// A hump scores above the same letters inside one word.
	ix := textsearch.New(names("getusername", "getUserName"))
	if got, want := ix.Search("gun"), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("Search(gun) = %v, want %v", got, want)
	}
	// A later word start is found even when an earlier letter matches first.
	_, inside := textsearch.Match("rl", textsearch.Keys{Fuzzy: []string{"rolling log"}})
	_, plain := textsearch.Match("rl", textsearch.Keys{Fuzzy: []string{"rollingxlog"}})
	if inside <= plain {
		t.Errorf("letters score with word start %d, want above %d", inside, plain)
	}
}

// Update reuses prepared strings, and a dropped index is collectable.
//
//dsh:test DH-T-FUZZYSORT-3
func TestUpdateReusesAndReleases(t *testing.T) {
	items := make([]textsearch.Keys, 200)
	for i := range items {
		items[i] = textsearch.Keys{Fuzzy: []string{fmt.Sprintf("Command Number %d With Ünïcödé", i)}, Substring: []string{fmt.Sprintf("description %d", i)}}
	}
	ix := textsearch.New(items)
	fresh := testing.AllocsPerRun(10, func() { textsearch.New(items) })
	reused := testing.AllocsPerRun(10, func() { ix.Update(items) })
	if reused*2 > fresh {
		t.Errorf("Update allocated %.0f, New %.0f: unchanged strings were prepared again", reused, fresh)
	}
	changed := slices.Clone(items)
	changed[7] = textsearch.Keys{Fuzzy: []string{"brand new"}}
	next := ix.Update(changed)
	if got := next.Search("brand"); !slices.Equal(got, []int{7}) {
		t.Errorf("updated Search(brand) = %v, want [7]", got)
	}
	if got := ix.Search("brand"); len(got) != 0 {
		t.Errorf("the old index changed: Search(brand) = %v", got)
	}

	w := weak.Make(textsearch.New(items))
	for range 5 {
		runtime.GC()
		if w.Value() == nil {
			return
		}
	}
	t.Error("a dropped index was not collected")
}

// BenchmarkSearch5000 records the time per query over 5,000 items.
//
//dsh:test DH-T-FUZZYSORT-3
func BenchmarkSearch5000(b *testing.B) {
	items := make([]textsearch.Keys, 5000)
	for i := range items {
		items[i] = textsearch.Keys{Fuzzy: []string{fmt.Sprintf("session %d review flow", i)}, Substring: []string{fmt.Sprintf("path/to/file-%d.go", i)}}
	}
	ix := textsearch.New(items)
	for b.Loop() {
		ix.Search("rv fl")
	}
}
