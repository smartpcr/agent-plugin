package workspaces

import (
	"encoding/hex"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// What the sidebar's archive draws over these routes (ui-sidebar-workspace.md
// "Session and workspace actions"): an archive answers a notice that offers
// undo; the undo answers a notice in its place; an archive refused because the
// session works opens a dialog listing that work and offering "stop and
// archive". Each is drawn only for htmx; a JSON or plain-form caller gets the
// routes' answers as before.
type archiveView struct {
	// ID is the session id hex-encoded, so any id makes a valid element id.
	ID, Path, Token string
	// Work lists the running work (the dialog), Close the dialog to remove once
	// the stop-and-archive lands.
	Work, Close string
}

const archiveTemplates = `{{define "ws.archived"}}<div class="notice" role="status" id="archived-{{.ID}}">{{t "workspaces.archived"}} <form class="ws-undo" id="archived-{{.ID}}-undo" hx-delete="{{.Path}}" hx-target="#archived-{{.ID}}" hx-swap="outerHTML"><button type="submit" class="k-button" id="archived-{{.ID}}-do" data-size="small">{{t "workspaces.undo"}}</button></form></div>
{{- with .Close}}<div id="{{.}}" hx-swap-oob="delete"></div>{{end}}{{end}}
{{define "ws.restored"}}<div class="notice" role="status" id="archived-{{.ID}}">{{t "workspaces.restored"}}</div>{{end}}
{{define "ws.stop"}}<div hx-swap-oob="beforeend:#dialogs"><k-dialog data-island id="stop-{{.ID}}"><dialog class="k-dialog" data-modal open role="alertdialog" aria-labelledby="stop-{{.ID}}-title" aria-describedby="stop-{{.ID}}-body">
{{- /**/ -}}
<h2 class="k-dialog-title" id="stop-{{.ID}}-title">{{t "workspaces.stop-title"}}</h2><p class="k-dialog-body" id="stop-{{.ID}}-body">{{t "workspaces.stop-body" .Work}}</p>
{{- /**/ -}}
<form class="k-dialog-actions" id="stop-{{.ID}}-form" method="post" action="{{.Path}}" hx-post="{{.Path}}" hx-target="#notices" hx-swap="beforeend"><input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="stop" value="1">
{{- /**/ -}}
<button type="submit" class="k-button" id="stop-{{.ID}}-ok" data-variant="danger">{{t "workspaces.stop-archive"}}</button></form>
{{- /**/ -}}
<form method="dialog"><button type="submit" class="k-button" data-variant="outline" id="stop-{{.ID}}-cancel" autofocus>{{t "kit.cancel"}}</button></form></dialog></k-dialog></div>{{end}}`

var archiveViews = func() struct{ Archived, Restored, Stop ui.View[archiveView] } {
	set := template.Must(kit.Template("workspaces").Parse(archiveTemplates))
	return struct{ Archived, Restored, Stop ui.View[archiveView] }{
		Archived: ui.Register[archiveView]("ws.archived", set),
		Restored: ui.Register[archiveView]("ws.restored", set),
		Stop:     ui.Register[archiveView]("ws.stop", set),
	}
}()

// drawn reports a request whose answer htmx swaps into the page.
func drawn(rq *web.Request) bool { return rq.Header("HX-Request") != "" && !wantsJSON(rq) }

func archiveViewOf(rq *web.Request, sid session.ID) archiveView {
	return archiveView{ID: hex.EncodeToString([]byte(sid)), Path: "/sessions/" + url.PathEscape(string(sid)) + "/archive",
		Token: rq.Env().FormToken}
}

// archived is the answer to a landed archive: the undo notice, and with stop
// the dialog that asked it removed.
func archived(rq *web.Request, sid session.ID, stop bool) web.Response {
	if !drawn(rq) {
		return web.NoContent()
	}
	v := archiveViewOf(rq, sid)
	if stop {
		v.Close = "stop-" + v.ID
	}
	return web.View(archiveViews.Archived, v)
}

// restored is the answer to a landed unarchive: the notice the undo replaces.
func restored(rq *web.Request, sid session.ID) web.Response {
	if !drawn(rq) {
		return web.NoContent()
	}
	return web.View(archiveViews.Restored, archiveViewOf(rq, sid))
}

// working is the 409 of an archive refused because the session works: the
// notice names the work and, for htmx, the stop-and-archive dialog follows.
func working(rq *web.Request, sid session.ID, active *workspace.ActiveError) web.Response {
	work := make([]string, len(active.Activity))
	for i, a := range active.Activity {
		work[i] = a.Provider + ": " + a.Detail
	}
	p := &web.Problem{Status: http.StatusConflict, Key: msg.WorkspacesSessionWorking, Args: []any{strings.Join(work, "; ")}}
	if sid == "" || !drawn(rq) {
		return p
	}
	v := archiveViewOf(rq, sid)
	v.Work = strings.Join(work, "; ")
	if oob, err := archiveViews.Stop.HTML(rq.Env(), v); err == nil {
		p.OOB = oob
	}
	return p
}
