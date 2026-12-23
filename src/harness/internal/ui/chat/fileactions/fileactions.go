// Package fileactions is the file part of ui.chat (C235, DH-D-UICHAT-9,
// DH-ADR-UICHAT-9): one gallery partial for the files a message carries, an
// image opening in a modal lightbox with fit and actual-size views, and every
// file downloadable, copyable and draggable out of the page.
//
// Every address is A19's byte route session.attachment: the image is drawn
// from it, the download link adds ?download=<name> for the attachment
// disposition, and the drag carries it as DownloadURL
// (application/octet-stream:<name>:<absolute byte route>, the name from the
// figure's data-name). The markup works
// without script (the image is a link to its bytes, the download a plain
// link); the filedrag island (assets.Filedrag) opens the lightbox in #dialogs,
// sets the drag data and implements the copy button. No element carries an
// inline handler.
package fileactions

import (
	"html/template"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Tag is the filedrag island's element; the gallery is drawn inside it.
const Tag = "dsh-filedrag"

// File is one file a message carries: the session it was uploaded through,
// its attachment ref and its name.
type File struct {
	Session, Ref, Name string
}

// imageExt are the names drawn as images; the store admits only these image
// types (attachments.ImageTypes) and keeps a name whose extension is one of
// these, so any other is a file.
var imageExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".jpe": true, ".jfif": true, ".gif": true, ".webp": true}

// Image reports whether f is drawn as an image.
func (f File) Image() bool { return imageExt[strings.ToLower(path.Ext(f.Name))] }

// URL is f's byte route, session.attachment.
func (f File) URL() string {
	return "/sessions/" + url.PathEscape(f.Session) + "/attachments/" + url.PathEscape(f.Ref)
}

// DownloadURL is f's byte route answered as a download saved under its name.
func (f File) DownloadURL() string { return f.URL() + "?download=" + url.QueryEscape(f.Name) }

// token is an attachment chip, "[name](dsh-attachment:<ref>)" (DH-ADR-21);
// group 1 is the name, group 2 the ref.
var token = regexp.MustCompile(`\[([^\]\n]*)\]\(dsh-attachment:([^)\s]+)\)`)

// Attached are the files text's attachment chips name, in order, each once.
func Attached(session, text string) []File {
	var out []File
	seen := map[string]bool{}
	for _, m := range token.FindAllStringSubmatch(text, -1) {
		if seen[m[2]] {
			continue
		}
		seen[m[2]] = true
		out = append(out, File{Session: session, Ref: m[2], Name: m[1]})
	}
	return out
}

// Data is the gallery's data: the files of one message, and the id its
// lightboxes are named from.
type Data struct {
	ID    string
	Files []File
}

var view = ui.Register[Data]("chat/gallery", template.Must(ui.Template("chat.gallery").Parse(
	`{{define "chat/gallery"}}<`+Tag+` data-island="" class="fa-gallery" id="{{.ID}}">{{range $i, $f := .Files}}`+
		`<figure class="fa-file" data-name="{{$f.Name}}" data-ref="{{$f.Ref}}">`+
		`{{if $f.Image}}<a class="fa-open" href="{{$f.URL}}" data-lightbox="{{$.ID}}-lb-{{$i}}" data-drag="{{$f.URL}}" draggable="true">`+
		`<img class="fa-thumb" src="{{$f.URL}}" alt="{{$f.Name}}" loading="lazy" draggable="false"></a>`+
		`<template id="{{$.ID}}-lb-{{$i}}"><k-dialog><dialog data-modal class="fa-lightbox" aria-label="{{$f.Name}}">`+
		`<div class="fa-stage" data-view="fit"><img class="fa-full" src="{{$f.URL}}" alt="{{$f.Name}}"></div>`+
		`<div class="fa-bar"><button type="button" data-view-set="fit">{{t "chat.file.fit"}}</button>`+
		`<button type="button" data-view-set="actual">{{t "chat.file.actual"}}</button>`+
		`<a class="fa-download" href="{{$f.DownloadURL}}" download="{{$f.Name}}">{{t "chat.file.download"}}</a>`+
		`<form method="dialog"><button type="submit">{{t "kit.close"}}</button></form></div></dialog></k-dialog></template>`+
		`{{else}}<a class="fa-name" href="{{$f.DownloadURL}}" download="{{$f.Name}}" data-drag="{{$f.URL}}" draggable="true">{{$f.Name}}</a>{{end}}`+
		`<figcaption><a class="fa-download" href="{{$f.DownloadURL}}" download="{{$f.Name}}">{{t "chat.file.download"}}</a>`+
		` {{if $f.Image}}<button type="button" class="fa-copy" data-copy="{{$f.URL}}" data-copy-image data-copied="{{t "chat.file.image-copied"}}" data-copied-link="{{t "chat.file.link-instead"}}" data-copy-failed="{{t "chat.file.copy-failed"}}">{{t "chat.file.copy-image"}}</button>`+
		`{{else}}<button type="button" class="fa-copy" data-copy="{{$f.URL}}" data-copied="{{t "chat.file.copied"}}" data-copy-failed="{{t "chat.file.copy-failed"}}">{{t "chat.file.copy"}}</button>{{end}}`+
		` <span class="fa-status" role="status"></span></figcaption>`+
		`</figure>{{end}}</`+Tag+`>{{end}}`)))

// View is the gallery partial.
func View() ui.View[Data] { return view }

// Gallery draws files under id; nothing for none.
func Gallery(env ui.Req, id string, files []File) (ui.SafeHTML, error) {
	if len(files) == 0 {
		return ui.SafeHTML{}, nil
	}
	return view.HTML(env, Data{ID: id, Files: files})
}
