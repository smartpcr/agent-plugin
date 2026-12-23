package scenarios

import (
	"slices"
	"strings"
	"testing"
	"unicode"
)

// xmisc3NamesTask reports whether a title names the task of xmisc3Change,
// counting the lines of Go files: it holds a word for Go, one for lines and one
// for counting.
func xmisc3NamesTask(title string) bool {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) })
	has := func(want ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(want, w) })
	}
	return has("go", "golang") && has("line", "lines", "loc") &&
		has("count", "counts", "counter", "counting", "loc", "wc", "tally", "total")
}

func TestXmisc3NamesTask(t *testing.T) {
	for title, want := range map[string]bool{
		"Count Lines in .go Files":            true,
		"Shell one-liner to count Go lines":   true,
		"Go LOC One-Liner Skipping vendor":    true,
		"Golang line counter without vendor":  true,
		"Hash Map Collision Resolution":       false,
		"Go hash map collisions":              false,
		"New Task":                            false,
		"Shell One-Liner":                     false,
		"Counting on good timelines":          false,
		"Hash collisions, continued in lines": false,
	} {
		if got := xmisc3NamesTask(title); got != want {
			t.Errorf("%q names the task: %v, want %v", title, got, want)
		}
	}
}
