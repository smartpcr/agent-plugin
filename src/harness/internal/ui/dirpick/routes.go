package dirpick

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Tag is the chooser island's element: an unframed island (C68) whose fallback
// is the plain chooser.
const Tag = "dsh-dirpick"

// The chooser's routes: the page, the owner's as directory.browse is, and the
// island's module, decided on the global resource as composer.module is.
const (
	RouteView   = "dirpick.view"
	RouteModule = "dirpick.module"
)

//go:embed dirpick.js
var module []byte

// ModulePath is where dirpick.module serves the island's module, named by its
// hash so it is cached for good.
var ModulePath = func() string {
	sum := sha256.Sum256(module)
	return "/ui/dirpick/" + hex.EncodeToString(sum[:8]) + "-dirpick.js"
}()

// Module is the island's module bytes.
func Module() []byte { return bytes.Clone(module) }

func serveModule(*web.Request) web.Response {
	return web.Bytes("text/javascript; charset=utf-8", bytes.NewReader(module), web.CacheControl("public, max-age=31536000, immutable"))
}

// Island is <dsh-dirpick>: the module at ModulePath, drawn around the chooser
// its scope's Data holds (a Chooser).
func Island() shell.Island {
	return shell.Island{
		Tag:    Tag,
		Module: shell.Module{URL: ModulePath, Integrity: ui.Integrity(module)},
		Fallback: func(_ context.Context, rq ui.Req, sc shell.Scope) (ui.SafeHTML, error) {
			c, ok := sc.Data.(Chooser)
			if !ok {
				return ui.SafeHTML{}, fmt.Errorf("dirpick: island scope holds %T, want a dirpick.Chooser", sc.Data)
			}
			return chooserView.HTML(rq, c)
		},
	}
}

// drawn is the chooser as the shell drew it inside its island.
type drawn struct{ El ui.SafeHTML }

var elementView = ui.Register[drawn]("dirpick/element", template.Must(ui.Template("dirpick.element").Parse(
	`{{define "dirpick/element"}}{{.El.HTML}}{{end}}`)))

// Browser is the host's directory browser, when one is loaded.
type Browser func() (dirbrowse.Browser, bool)

// Routes are dirpick.view and dirpick.module over browser. With sh, the chooser
// is drawn inside the registered island; without it, the plain chooser.
func Routes(browser Browser, sh shell.Shell, log func(string, ...any)) []web.Route {
	if log == nil {
		log = func(string, ...any) {}
	}
	h := routes{browser: browser, sh: sh, log: log}
	return []web.Route{
		{Name: RouteView, Method: http.MethodGet, Pattern: ViewPath, Kind: web.Page, Access: access.Owner(), Handle: h.view},
		{Name: RouteModule, Method: http.MethodGet, Pattern: ModulePath, Kind: web.Download, Access: access.On(), Handle: serveModule},
	}
}

type routes struct {
	browser Browser
	sh      shell.Shell
	log     func(string, ...any)
}

// view lists ?path= (the roots when absent) from ?offset= and draws the chooser
// over it. A path the browser refuses (outside the roots, missing, a file) is
// the problem workspaces.Refusal maps it to, the same as directory.browse.
func (h routes) view(rq *web.Request) web.Response {
	var b dirbrowse.Browser
	ok := false
	if h.browser != nil {
		b, ok = h.browser()
	}
	if !ok || b == nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, Key: msg.WorkspacesNoDirectoryBrowser, RetryAfter: 1}
	}
	u := rq.URL()
	q := u.Query()
	var w dirbrowse.Window
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Key: msg.WorkspacesNotACount, Args: []any{"offset"}}
		}
		w.Offset = n
	}
	l, err := b.List(rq.Context(), q.Get("path"), w)
	if err != nil {
		if p, ok := workspaces.Refusal(err); ok {
			h.log("dirpick: request %s refused: %v", rq.RequestID(), err)
			return p
		}
		h.log("dirpick: request %s: %v", rq.RequestID(), err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	c := Chooser{Token: rq.Peer().FormToken(), Listing: l}
	page := ui.Page{Title: rq.Env().T(msg.DirpickTitle)}
	if h.sh != nil {
		if el := h.sh.RenderIsland(rq.Context(), rq.Env(), Tag, shell.Scope{Data: c}); el.String() != "" {
			return web.PageView(elementView, drawn{el}, page)
		}
	}
	return web.PageView(chooserView, c, page)
}
