package web

import (
	"context"
	"net/http"
)

// HeaderShortcut is the header the keymap script (ui/assets keys.js) sets on a
// request that a key's command issued: the command's id. It is a hint for
// counting only and decides nothing.
const HeaderShortcut = "X-Dsh-Shortcut"

// HeaderRefresh marks a request a page's timer sent, not its reader. Its answer
// is not counted as a page view; like HeaderShortcut it decides nothing else.
const HeaderRefresh = "X-Dsh-Refresh"

// RefreshAttr is the template attribute that sets HeaderRefresh on an element's
// htmx requests. Every element that polls a Page route carries it. htmx passes it
// on to the element's descendants, so none of them may open a page through htmx.
const RefreshAttr = `hx-headers='{"` + HeaderRefresh + `":"1"}'`

// Usage is told which interactions the table served, so they can be counted
// (ui.usage, DH-D-UICORE-9). Its methods must not block: they run on the
// request's goroutine after the answer.
type Usage interface {
	// Page is a Page route's answer delivered to the browser, named by its route;
	// a timed refresh (HeaderRefresh) is not one.
	Page(ctx context.Context, route string)
	// Shortcut is an admitted request a key's command issued (HeaderShortcut),
	// answered without a Problem.
	Shortcut(ctx context.Context, command string)
}

// SetUsage installs the usage counter; nil removes it.
func (r *Routes) SetUsage(u Usage) {
	if u == nil {
		r.usage.Store(nil)
		return
	}
	r.usage.Store(&u)
}

// countPage tells the usage counter a Page route's answer was delivered, unless
// a timer asked for it.
func (r *Routes) countPage(rq *Request, e *entry) {
	if u := r.usage.Load(); u != nil && e.route.Kind == Page && rq.Header(HeaderRefresh) == "" {
		(*u).Page(context.WithoutCancel(rq.ctx), e.route.Name)
	}
}

// countShortcut tells the usage counter an admitted request carried the
// command a key performed, unless it was refused.
func (r *Routes) countShortcut(req *http.Request, rq *Request, resp Response) {
	u := r.usage.Load()
	if u == nil {
		return
	}
	if _, refused := resp.(*Problem); refused {
		return
	}
	if c := req.Header.Get(HeaderShortcut); c != "" {
		(*u).Shortcut(context.WithoutCancel(rq.ctx), c)
	}
}
