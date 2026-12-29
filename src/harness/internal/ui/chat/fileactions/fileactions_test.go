package fileactions_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The chips of a message name its files once each, on the session's byte route.
func TestAttached(t *testing.T) {
	got := fileactions.Attached("s 1", "see [a.png](dsh-attachment:img:1) and [b:c.txt](dsh-attachment:file:2) again [a.png](dsh-attachment:img:1)")
	if len(got) != 2 || got[0].Name != "a.png" || !got[0].Image() || got[1].Name != "b:c.txt" || got[1].Image() {
		t.Fatalf("attached %+v", got)
	}
	if u := got[0].URL(); u != "/sessions/s%201/attachments/img:1" {
		t.Errorf("URL %q", u)
	}
	if u := got[1].DownloadURL(); u != "/sessions/s%201/attachments/file:2?download=b%3Ac.txt" {
		t.Errorf("DownloadURL %q", u)
	}
	if fileactions.Attached("s1", "no chips here") != nil {
		t.Error("text without chips names files")
	}
}

// DH-T-UICHAT-17: the gallery draws an image as a link to its byte route that
// opens a modal lightbox (fit, actual size, download, close), a file as a
// download link; every download link carries the disposition query, every
// drag the byte route, and nothing carries an inline handler or script.
func TestGallery(t *testing.T) {
	files := fileactions.Attached("s1", "[pic.png](dsh-attachment:img:1) [notes.txt](dsh-attachment:file:2)")
	h, err := fileactions.Gallery(ui.Req{Lang: "en"}, "n1-files", files)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	for _, want := range []string{
		`<dsh-filedrag data-island="" class="fa-gallery" id="n1-files">`,
		`<a class="fa-open" href="/sessions/s1/attachments/img:1" data-lightbox="n1-files-lb-0" data-drag="/sessions/s1/attachments/img:1" draggable="true">`,
		`<img class="fa-thumb" src="/sessions/s1/attachments/img:1" alt="pic.png"`,
		`<template id="n1-files-lb-0"><k-dialog><dialog data-modal class="fa-lightbox" aria-label="pic.png">`,
		`data-view-set="fit">Fit</button>`, `data-view-set="actual">Actual size</button>`,
		`<a class="fa-download" href="/sessions/s1/attachments/img:1?download=pic.png" download="pic.png">Download</a>`,
		`<form method="dialog"><button type="submit">Close</button></form>`,
		`<a class="fa-name" href="/sessions/s1/attachments/file:2?download=notes.txt" download="notes.txt" data-drag="/sessions/s1/attachments/file:2" draggable="true">notes.txt</a>`,
		`<button type="button" class="fa-copy" data-copy="/sessions/s1/attachments/file:2" data-copied="Link copied" data-copy-failed="Could not copy">Copy link</button> <span class="fa-status" role="status"></span>`,
		`<button type="button" class="fa-copy" data-copy="/sessions/s1/attachments/img:1" data-copy-image data-copied="Image copied" data-copied-link="Could not copy the image; its link is copied" data-copy-failed="Could not copy">Copy image</button>`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("gallery lacks %s:\n%s", want, s)
		}
	}
	if strings.Count(s, "<dialog") != 1 {
		t.Errorf("want one lightbox, for the one image:\n%s", s)
	}
	if regexp.MustCompile(`(?i)\son[a-z]+=|<script|style=`).MatchString(s) {
		t.Errorf("the gallery carries an inline handler, script or style:\n%s", s)
	}
	for _, a := range regexp.MustCompile(`<a [^>]*download="[^"]*"`).FindAllString(s, -1) {
		if !strings.Contains(a, "?download=") {
			t.Errorf("a download link without the disposition query: %s", a)
		}
	}
	if h, err := fileactions.Gallery(ui.Req{Lang: "en"}, "x", nil); err != nil || h.String() != "" {
		t.Errorf("no files drew %q, %v", h.String(), err)
	}
	zh, err := fileactions.Gallery(ui.Req{Lang: "zh"}, "n1-files", files)
	if err != nil || !strings.Contains(zh.String(), ">下载</a>") || !strings.Contains(zh.String(), ">复制图片</button>") {
		t.Errorf("zh gallery: %v\n%s", err, zh.String())
	}
}

// An image part has no name: its media type says it is an image and names it.
// A ref the text also names as a chip is one file, and a type that is no
// image's is a file whatever its name.
func TestCarried(t *testing.T) {
	got := fileactions.Carried("drew [plot.png](dsh-attachment:image:1)", []vocab.Image{
		{MediaType: "image/png", Ref: "image:1"}, {MediaType: "image/png", Ref: "image:2"},
		{MediaType: "image/jpeg", Ref: "image:3"}, {MediaType: "image/png", Ref: "image:2"}})
	want := []fileactions.File{{Ref: "image:1", Name: "plot.png"}, {Ref: "image:2", Name: "image.png", Type: "image/png"},
		{Ref: "image:3", Name: "image-2.jpg", Type: "image/jpeg"}}
	if !slices.Equal(got, want) {
		t.Fatalf("carried %+v, want %+v", got, want)
	}
	for _, f := range got {
		if !f.Image() {
			t.Errorf("%+v is not drawn as an image", f)
		}
	}
	if (fileactions.File{Name: "a.png", Type: "application/pdf"}).Image() {
		t.Error("a PDF is drawn as an image for its name")
	}
}

// Every image extension the store keeps on an admitted name is drawn as an
// image, in any case; the .jpe and .jfif spellings of JPEG are among them.
func TestImageNames(t *testing.T) {
	for name, want := range map[string]bool{"a.png": true, "a.jpg": true, "a.jpeg": true, "a.jpe": true, "a.jfif": true, "A.JFIF": true,
		"a.gif": true, "a.webp": true, "a.svg": false, "a.txt": false, "jfif": false} {
		files := fileactions.Attached("s1", "["+name+"](dsh-attachment:x:1)")
		if len(files) != 1 || files[0].Image() != want {
			t.Errorf("%s: %+v, want an image: %v", name, files, want)
			continue
		}
		h, err := fileactions.Gallery(ui.Req{Lang: "en"}, "g", files)
		if err != nil {
			t.Fatal(err)
		}
		if s := h.String(); strings.Contains(s, "data-lightbox=") != want || strings.Contains(s, "data-copy-image") != want {
			t.Errorf("%s: lightbox and image copy drawn, want %v:\n%s", name, want, s)
		}
	}
}
