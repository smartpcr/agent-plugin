package msg

import (
	"strings"
	"testing"
	"testing/fstest"
)

// Has is true only for a key with non-empty text in every language: a key
// missing, or empty, in one language is not a kit label key (DH-D-UIKIT-1).
func TestHasNeedsEveryLanguage(t *testing.T) {
	if !Has(KitClose) || !Has(ShellNav) {
		t.Fatal("Has refuses a key both catalogues carry")
	}
	if Has("kit.nope") || Has("") {
		t.Fatal("Has accepts a key no catalogue carries")
	}
	saved := def
	t.Cleanup(func() { def = saved })
	def = &Catalog{tables: map[string]map[Key]string{
		"en": {"k.both": "a", "k.en-only": "a", "k.empty-zh": "a"},
		"zh": {"k.both": "甲", "k.empty-zh": ""},
	}}
	for key, want := range map[Key]bool{"k.both": true, "k.en-only": false, "k.empty-zh": false} {
		if got := Has(key); got != want {
			t.Errorf("Has(%q) = %v, want %v", key, got, want)
		}
	}
}

// loadFS reads each language's file and names what is wrong with a broken
// catalogue: no directory, an unreadable file, a file that is not a JSON object.
func TestLoadFS(t *testing.T) {
	got, err := loadFS(fstest.MapFS{
		"catalogue/en.json": {Data: []byte(`{"k.a":"A"}`)},
		"catalogue/zh.json": {Data: []byte(`{"k.a":"甲"}`)},
	})
	if err != nil || got["en"]["k.a"] != "A" || got["zh"]["k.a"] != "甲" || len(got) != 2 {
		t.Fatalf("loadFS: %v, %v", got, err)
	}
	for name, c := range map[string]struct {
		fsys fstest.MapFS
		want string
	}{
		"no directory":   {fstest.MapFS{"other/en.json": {Data: []byte(`{}`)}}, "msg:"},
		"unreadable":     {fstest.MapFS{"catalogue/en.json/x": {Data: []byte(`{}`)}}, "msg:"},
		"not an object":  {fstest.MapFS{"catalogue/en.json": {Data: []byte(`["k.a"]`)}}, "catalogue en.json"},
		"not a string":   {fstest.MapFS{"catalogue/zh.json": {Data: []byte(`{"k.a":1}`)}}, "catalogue zh.json"},
		"truncated json": {fstest.MapFS{"catalogue/en.json": {Data: []byte(`{"k.a":`)}}, "catalogue en.json"},
	} {
		if _, err := loadFS(c.fsys); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: loadFS = %v, want an error naming %q", name, err, c.want)
		}
	}
}
