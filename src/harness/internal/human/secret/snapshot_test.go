package secret

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// refSource supplies the value set for each reference.
type refSource map[Ref]string

func (refSource) Origin() string { return "fake" }

func (m refSource) Lookup(_ context.Context, r Ref) (Value, bool, error) {
	v, ok := m[r]
	return NewValue(v), ok, nil
}

// releasing is a store that has released values in this order, each under a
// reference of its own (secret://t/v0, v1, ...).
func releasing(t *testing.T, values ...string) *Store {
	t.Helper()
	src := refSource{}
	store := NewStore(src)
	for i, v := range values {
		r := MustParse(fmt.Sprintf("secret://t/v%d", i))
		src[r] = v
		if _, _, err := store.Resolve(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// A snapshot names every released value with the reference that released it and
// keeps what it had when another value is released; a nil store's is empty.
//
//dsh:test DH-T-HUMAN-12
func TestSnapshotKeepsItsReferences(t *testing.T) {
	a, b := MustParse("secret://acme/a"), MustParse("secret://acme/b")
	src := refSource{a: "one", b: "one"}
	store := NewStore(src)
	resolve := func(refs ...Ref) {
		t.Helper()
		for _, r := range refs {
			if _, _, err := store.Resolve(context.Background(), r); err != nil {
				t.Fatal(err)
			}
		}
	}
	resolve(b, a, b)
	before := store.Snapshot()
	src[a] = "two"
	resolve(a)
	one, two := NewValue("one"), NewValue("two")
	if got := before.Released(); !slices.Equal(got, []Released{{b, one}, {a, one}}) {
		t.Fatalf("the snapshot holds %d values, want b's and a's as they were", len(got))
	}
	if got := before.MaskString("one two"); got != Redacted+" two" {
		t.Fatalf("the earlier snapshot masks %q", got)
	}
	if got := store.Snapshot().Released(); !slices.Equal(got, []Released{{b, one}, {a, one}, {a, two}}) {
		t.Fatalf("the later snapshot holds %d values, want both of a's", len(got))
	}
	for _, s := range []string{fmt.Sprintf("%+v", before), fmt.Sprintf("%#v", struct{ s Snapshot }{before}), fmt.Sprintf("%+v", before.Released())} {
		if strings.Contains(s, "one") {
			t.Fatalf("a printed snapshot shows the value: %s", s)
		}
	}
	var none *Store
	if none.Snapshot().Released() != nil || none.Snapshot().Occurrences("one") != nil || none.MaskString("one") != "one" {
		t.Fatal("a nil store's snapshot is not empty")
	}
	if NewSnapshot(Released{Ref: a}).Released() != nil {
		t.Fatal("an empty value is in a snapshot")
	}
}

// Occurrences gives every place of every value: twice for two references with
// the same value, a value inside another, overlapping ones, one that overlaps
// itself, and the quoted forms by their name. None of it holds a value.
//
//dsh:test DH-T-HUMAN-12
func TestOccurrencesCountsEveryPlace(t *testing.T) {
	at := func(v, offset, length int, spelling string) Occurrence {
		return Occurrence{Ref: MustParse(fmt.Sprintf("secret://t/v%d", v)), Offset: offset, Length: length, Spelling: spelling}
	}
	for name, c := range map[string]struct {
		values []string
		text   string
		want   []Occurrence
	}{
		"same value":  {[]string{"key", "key"}, "a key", []Occurrence{at(0, 2, 3, "value"), at(1, 2, 3, "value")}},
		"inside":      {[]string{"bc", "abcd"}, "abcd", []Occurrence{at(1, 0, 4, "value"), at(0, 1, 2, "value")}},
		"overlapping": {[]string{"bcd", "abc"}, "abcd", []Occurrence{at(1, 0, 3, "value"), at(0, 1, 3, "value")}},
		"itself":      {[]string{"aa"}, "aaa", []Occurrence{at(0, 0, 2, "value"), at(0, 1, 2, "value")}},
		"quoted":      {[]string{"a\x01<"}, `a\x01< a\u0001\u003c a\u0001<`, []Occurrence{at(0, 0, 6, "go"), at(0, 7, 13, "json-html"), at(0, 21, 8, "json")}},
		"absent":      {[]string{"key"}, "none", nil},
	} {
		got := releasing(t, c.values...).Snapshot().Occurrences(c.text)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
		for _, v := range c.values {
			if strings.Contains(fmt.Sprintf("%+v", got), v) {
				t.Errorf("%s: the occurrences hold the value: %+v", name, got)
			}
		}
	}
}

// Masking joins the places that share a byte into one mark and depends on
// neither the order of release nor a value that is not in the text.
//
//dsh:test DH-T-HUMAN-12
func TestMaskIsOnePassInNoOrder(t *testing.T) {
	for _, c := range []struct {
		values     []string
		text, want string
	}{
		{[]string{"abc", "bcd"}, "abcd", Redacted},
		{[]string{"abc", "bcd", "cde"}, "xabcdey", "x" + Redacted + "y"},
		{[]string{"abc", "def"}, "abcdef", Redacted + Redacted},
		{[]string{"abcdef", "cd"}, "abcdef", Redacted},
		{[]string{"aa"}, "aaa", Redacted},
		{[]string{"abc", "redacted"}, "abc x", Redacted + " x"},
	} {
		back := slices.Clone(c.values)
		slices.Reverse(back)
		for _, order := range [][]string{c.values, back} {
			store := releasing(t, order...)
			if got := store.MaskString(c.text); got != c.want {
				t.Errorf("%q with %q released: %q, want %q", c.text, order, got, c.want)
			}
			if got := string(store.Mask([]byte(c.text))); got != c.want {
				t.Errorf("Mask(%q) with %q released: %q, want %q", c.text, order, got, c.want)
			}
		}
	}
}

// CutAt finds the value that a text's end goes through, however little of the value
// the text holds, in each form, and with the values that overlap it.
//
//dsh:test DH-T-HUMAN-12
func TestCutAtFindsTheValueTheEndGoesThrough(t *testing.T) {
	long := strings.Repeat("ab", 50_000) + "c"
	for name, c := range map[string]struct {
		values []string
		text   string
		want   int
	}{
		"none":              {[]string{"key"}, "a key b", 7},
		"empty":             {[]string{"key"}, "", 0},
		"start":             {[]string{"key-1"}, "a ke", 2},
		"whole at the end":  {[]string{"key"}, "a key", 2},
		"longest start":     {[]string{"aabaaab"}, "x aabaaa", 2},
		"start again":       {[]string{"aabaaab"}, "aabaab", 3},
		"longer than text":  {[]string{long}, "xx" + long[:70_000], 2},
		"first of two":      {[]string{"cde", "bcdef"}, "abcd", 1},
		"overlapped before": {[]string{"cdef", "abcd", "xab"}, "xabcd", 0},
		"quoted":            {[]string{"a\"b<c"}, `x a\"b\u00`, 2},
	} {
		if got := releasing(t, c.values...).Snapshot().CutAt(c.text); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if got := (Snapshot{}).CutAt("text"); got != 4 {
		t.Errorf("without a value: %d, want 4", got)
	}
}
