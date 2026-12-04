package remoteimage

import (
	"strings"
	"testing"
)

// Only raster pictures are kept: SVG, HTML and text are refused whatever the
// address says.
func TestRasterRefusesSVG(t *testing.T) {
	for body, want := range map[string]string{
		"\x89PNG\r\n\x1a\n\x00":                    "image/png",
		"GIF89a\x01\x00":                           "image/gif",
		"\xff\xd8\xff\xe0":                         "image/jpeg",
		"RIFF\x00\x00\x00\x00WEBPVP8 ":             "image/webp",
		`<svg xmlns="http://www.w3.org/2000/svg">`: "",
		`<?xml version="1.0"?><svg/>`:              "",
		"<html><script>":                           "",
		"just text":                                "",
	} {
		if got, ok := Raster([]byte(body)); got != want || ok != (want != "") {
			t.Errorf("Raster(%q) = %q %v, want %q", body, got, ok, want)
		}
	}
}

// The cache holds at most its bytes, the oldest images leaving first, and an
// image is served only on the session that loaded it.
func TestCacheIsBoundedAndPerSession(t *testing.T) {
	c := NewCache(10)
	a := c.put("s1", "https://x/a", "image/png", []byte(strings.Repeat("a", 6)))
	b := c.put("s1", "https://x/b", "image/png", []byte(strings.Repeat("b", 6)))
	if _, ok := c.get("s1", a); ok {
		t.Error("the oldest image stayed past the bound")
	}
	if e, ok := c.get("s1", b); !ok || string(e.body) != "bbbbbb" {
		t.Error("the newest image is gone")
	}
	if _, ok := c.get("s2", b); ok {
		t.Error("another session reads s1's image")
	}
	if ID("s1", "https://x/b") == ID("s2", "https://x/b") {
		t.Error("one address has one id across sessions")
	}
}
