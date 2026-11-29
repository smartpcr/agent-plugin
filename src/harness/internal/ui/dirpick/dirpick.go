// Package dirpick is the directory chooser (C83 ui.dirpick, DH-D-UISIDE-8,
// ui-sidebar-workspace.md §6.2): a page over directory.browse that walks the
// host's folders by breadcrumbs, a keyboard list and a typed path, makes a folder
// with directory.create and adds the chosen one as a workspace with
// workspace.add (POST /workspaces). Without script it is plain links and forms;
// the <dsh-dirpick> island adds the list's arrow keys. A refusal is the one
// routes/workspaces answers the same call with (workspaces.Refusal).
package dirpick

import (
	"html/template"
	"net/url"
	"path/filepath"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

// ViewPath is where dirpick.view draws the chooser; ?path= names the folder
// (none: the roots) and ?offset= the first entry of its window.
const ViewPath = "/directories/choose"

// Chooser is what the chooser draws: one window of a folder's listing.
type Chooser struct {
	// Token is the form token of the request's peer (web.TokenField).
	Token   string
	Listing dirbrowse.Listing
}

// Crumb is one breadcrumb: a folder from a root down to the listed one.
type Crumb struct {
	Name, Path string
	// Current is the listed folder itself.
	Current bool
}

// Crumbs are the listing's ancestors, root first, then the listed folder;
// none at the roots.
func (c Chooser) Crumbs() []Crumb {
	if c.Listing.Path == "" {
		return nil
	}
	out := make([]Crumb, 0, len(c.Listing.Ancestors)+1)
	for _, a := range c.Listing.Ancestors {
		out = append(out, Crumb{Name: baseName(a), Path: a})
	}
	return append(out, Crumb{Name: baseName(c.Listing.Path), Path: c.Listing.Path, Current: true})
}

// Href is the chooser at path ("" for the roots).
func (Chooser) Href(path string) string { return href(path, 0) }

// MoreHref is the chooser at the window after this one.
func (c Chooser) MoreHref() string {
	return href(c.Listing.Path, c.Listing.Window.Offset+len(c.Listing.Entries))
}

func href(path string, offset int) string {
	q := url.Values{}
	if path != "" {
		q.Set("path", path)
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	if len(q) == 0 {
		return ViewPath
	}
	return ViewPath + "?" + q.Encode()
}

// baseName is a folder's last element; a volume or filesystem root is its whole
// path.
func baseName(p string) string {
	b := filepath.Base(p)
	if b == "." || b == string(filepath.Separator) || b == "/" {
		return p
	}
	return b
}

var views = template.Must(kit.Template("dirpick").Parse(
	`{{define "dirpick/chooser"}}<section class="dirpick" id="dirpick" data-key-scope="dirpick" aria-labelledby="dirpick-title">` +
		`<h2 id="dirpick-title">{{t "dirpick.title"}}</h2>` +
		`<nav class="dirpick-crumbs" aria-label="{{t "dirpick.crumbs"}}"><ol>` +
		`<li><a href="{{.Href ""}}"{{if not .Listing.Path}} aria-current="location"{{end}}>{{t "dirpick.roots"}}</a></li>` +
		`{{range .Crumbs}}<li><a href="{{$.Href .Path}}"{{if .Current}} aria-current="location"{{end}}>{{.Name}}</a></li>{{end}}` +
		`</ol></nav>` +
		`<form class="dirpick-path" method="get" action="` + ViewPath + `" data-route="dirpick.view">` +
		`<div class="k-field"><label class="k-field-label" for="dirpick-path">{{t "dirpick.path"}}</label>` +
		`<input class="k-input" id="dirpick-path" name="path" value="{{.Listing.Path}}" autocomplete="off" spellcheck="false"></div>` +
		`<button type="submit" id="dirpick-go" class="k-button" data-variant="ghost" data-size="md"><span class="k-button-label">{{t "dirpick.go"}}</span></button></form>` +
		`<ul class="dirpick-list" id="dirpick-list" aria-label="{{t "dirpick.folders"}}">` +
		`{{if .Listing.Path}}<li><a class="dirpick-entry" href="{{.Href .Listing.Parent}}" data-path="{{.Listing.Parent}}">{{t "dirpick.parent"}}</a></li>{{end}}` +
		`{{range .Listing.Entries}}<li><a class="dirpick-entry" href="{{$.Href .Path}}" data-path="{{.Path}}"{{if .Hidden}} data-hidden="true"{{end}}>{{.Name}}</a></li>{{end}}` +
		`</ul>` +
		`{{if not .Listing.Entries}}<p class="dirpick-empty">{{t "dirpick.empty"}}</p>{{end}}` +
		`{{if .Listing.More}}<p class="dirpick-more"><a href="{{.MoreHref}}">{{t "dirpick.more"}}</a></p>{{end}}` +
		`{{if .Listing.Path}}` +
		`<form class="dirpick-add" id="dirpick-add" method="post" action="/workspaces" data-route="workspace.add" hx-post="/workspaces" hx-swap="none">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="path" value="{{.Listing.Path}}"><input type="hidden" name="next" value="/">` +
		`<button type="submit" id="dirpick-add-button" class="k-button" data-variant="primary" data-size="md"><span class="k-button-label">{{t "dirpick.add"}}</span></button></form>` +
		`<form class="dirpick-create" id="dirpick-new" method="post" action="/directories" data-route="directory.create">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="parent" value="{{.Listing.Path}}"><input type="hidden" name="next" value="` + ViewPath + `">` +
		`<div class="k-field"><label class="k-field-label" for="dirpick-name">{{t "dirpick.name"}}</label>` +
		`<input class="k-input" id="dirpick-name" name="name" autocomplete="off" spellcheck="false"></div>` +
		`<button type="submit" id="dirpick-create" class="k-button" data-variant="ghost" data-size="md"><span class="k-button-label">{{t "dirpick.create"}}</span></button></form>` +
		`{{end}}</section>{{end}}`))

var chooserView = ui.Register[Chooser]("dirpick/chooser", views)

// HTML is c drawn for env: the chooser that works without script.
func HTML(env ui.Req, c Chooser) (ui.SafeHTML, error) { return chooserView.HTML(env, c) }
