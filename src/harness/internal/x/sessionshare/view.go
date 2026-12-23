package sessionshare

import (
	"encoding/hex"
	"encoding/json"
	"html/template"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The rendered share surfaces (x-liveshare-webworker.md §6.2, "Visible
// indicator"): the owner's badge in a shared session's header, the viewer's
// banner, the owner's panel with the create form under the exposure statement,
// and the owner's page of live shares and recent audit rows. A client that asks
// for JSON gets the same data as JSON.

// badge is share.status drawn for its principal.
type badge struct {
	Viewer  bool
	Session string
	Shares  []shareRow
	Token   string
	Headers string
	// Panel is the owner's share action: share.panel, opened in place.
	Panel string
}

// shareRow is one share as the owner's surfaces draw it. Stop is the stop
// control's path; it is empty for a share this host process does not hold (a
// row another process left open in the shared audit), which is shown read-only
// with the origin of the Listener that serves it.
type shareRow struct {
	ID, Label, State, Until, Joined, Stop, Listener string
}

type panelView struct {
	Session    string
	Operations []string
	Default    int
	Max        int
	Action     string
	Shares     []shareRow
	Token      string
	Headers    string
	Invite     string
	// Local draws the notice that the link works on this machine only.
	Local bool
}

type listView struct {
	Live    []shareRow
	Audit   []auditRow
	Token   string
	Headers string
}

type auditRow struct {
	Share, Session, Label, Creator, Created, Until, Joined, Ended, Reason, Listener string
	Open                                                                            bool
}

var views = template.Must(ui.Template("sessionshare").Funcs(template.FuncMap{"stopOf": stopOf, "requestID": requestID}).Parse(
	`{{define "share.stop"}}{{if .Stop}}<form class="share-stop" method="post" action="{{.Stop}}" hx-delete="{{.Stop}}" hx-headers="{{.Headers}}"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit" class="k-button" data-variant="ghost" data-share-stop="{{.ID}}">{{t "share.stop"}}</button></form>{{else}}<span class="share-readonly" data-share-readonly="{{.ID}}">{{t "share.elsewhere" .Listener}}</span>{{end}}{{end}}` +
		`{{define "share.row"}}<li class="share-row" data-share="{{.ID}}" data-state="{{.State}}"><span class="share-label">{{if .Label}}{{.Label}}{{else}}{{t "share.unlabelled"}}{{end}}</span> <span class="share-state">{{if .Joined}}{{t "share.joined"}}{{else}}{{t "share.waiting"}}{{end}}</span> <time class="share-until" datetime="{{.Until}}">{{t "share.until" .Until}}</time></li>{{end}}` +
		`{{define "share.status"}}<div class="share-status" id="share-status" data-session="{{.Session}}" role="status">` +
		`{{if .Viewer}}{{range .Shares}}<p class="share-banner" id="share-banner" data-share="{{.ID}}">{{t "share.banner" $.Session .Until}}</p>{{end}}` +
		`{{else}}{{range .Shares}}<span class="share-badge" id="share-badge-{{.ID}}" data-share="{{.ID}}" data-state="{{.State}}">{{t "share.badge"}} <span class="share-label">{{.Label}}</span> <span class="share-state">{{if .Joined}}{{t "share.joined"}}{{else}}{{t "share.waiting"}}{{end}}</span> <time datetime="{{.Until}}">{{t "share.until" .Until}}</time> {{template "share.stop" (stopOf . $.Token $.Headers)}}</span>{{end}}<a class="share-action k-button" id="share-action" data-variant="ghost" href="{{.Panel}}" hx-get="{{.Panel}}" hx-target="#dialogs" hx-swap="innerHTML">{{t "share.action"}}</a>{{end}}</div>{{end}}` +
		`{{define "share.mark"}}<span class="share-mark" data-share-mark="{{.}}">{{t "share.badge"}}</span>{{end}}` +
		`{{define "share.dialog"}}<k-dialog data-island id="share-dialog"><dialog class="k-dialog" data-modal open aria-labelledby="share-panel-title">{{template "share.panel" .}}<form method="dialog"><button type="submit" class="k-button" data-variant="outline" id="share-panel-close">{{t "kit.close"}}</button></form></dialog></k-dialog>{{end}}` +
		`{{define "share.panel"}}<section class="share-panel" id="share-panel" data-session="{{.Session}}" aria-labelledby="share-panel-title"><h2 id="share-panel-title">{{t "share.panel.title"}}</h2>` +
		`<div class="share-exposure" id="share-exposure"><p>{{t "share.exposure"}}</p><ul>{{range .Operations}}<li data-op="{{.}}">{{.}}</li>{{end}}</ul><p class="share-not-redacted">{{t "share.not-redacted"}}</p></div>` +
		`{{if .Invite}}<p class="share-invite" id="share-invite">{{t "share.invite"}} <input type="text" readonly value="{{.Invite}}" id="share-invite-link"></p>{{end}}` +
		`<form class="share-create" id="share-create" method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-headers="{{.Headers}}" hx-target="#share-panel" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="requestId" value="{{requestID}}">` +
		`{{if .Local}}<p class="share-local" id="share-local">{{t "share.local"}}</p>{{end}}` +
		`<label for="share-label">{{t "share.label"}}</label> <input type="text" id="share-label" name="label" maxlength="80">` +
		`<label for="share-lifetime">{{t "share.lifetime"}}</label> <input type="number" id="share-lifetime" name="lifetime" min="1" max="{{.Max}}" value="{{.Default}}" required>` +
		`<label class="share-ack"><input type="checkbox" id="share-acknowledged" name="acknowledged" value="true" required> {{t "share.acknowledge"}}</label>` +
		`<button type="submit" class="k-button" id="share-create-submit">{{t "share.create"}}</button></form>` +
		`<h3>{{t "share.live"}}</h3>{{if .Shares}}<ul class="share-live">{{range .Shares}}{{template "share.row" .}}{{template "share.stop" (stopOf . $.Token $.Headers)}}{{end}}</ul>{{else}}<p class="share-none">{{t "share.none"}}</p>{{end}}</section>{{end}}` +
		`{{define "share.list"}}<section class="share-list" id="share-list" aria-labelledby="share-list-title"><h1 id="share-list-title">{{t "share.list.title"}}</h1>` +
		`<h2>{{t "share.live"}}</h2>{{if .Live}}<ul class="share-live">{{range .Live}}{{template "share.row" .}}{{template "share.stop" (stopOf . $.Token $.Headers)}}{{end}}</ul>{{else}}<p class="share-none">{{t "share.none"}}</p>{{end}}` +
		`<h2>{{t "share.audit"}}</h2><table class="share-audit" id="share-audit"><tbody>{{range .Audit}}<tr data-share="{{.Share}}" data-open="{{.Open}}"><td>{{.Session}}</td><td>{{.Label}}</td><td class="share-creator">{{.Creator}}</td><td>{{.Created}}</td><td>{{.Until}}</td><td>{{.Joined}}</td><td>{{if .Open}}{{t "share.open"}}{{else}}{{.Ended}} {{.Reason}}{{end}}</td><td>{{.Listener}}</td></tr>{{end}}</tbody></table></section>{{end}}`))

// stopControl is one share's stop control.
type stopControl struct {
	ID, Stop, Listener, Token, Headers string
}

func stopOf(r shareRow, token, headers string) stopControl {
	return stopControl{ID: r.ID, Stop: r.Stop, Listener: r.Listener, Token: token, Headers: headers}
}

// requestID makes each drawn create form one request: a resubmitted form is
// answered as the same share (Registry.Create).
func requestID() string {
	b, err := randomBytes(16)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

var (
	statusView = ui.Register[badge]("share.status", views)
	markView   = ui.Register[string]("share.mark", views)
	dialogHTML = ui.Register[panelView]("share.dialog", views)
	panelHTML  = ui.Register[panelView]("share.panel", views)
	listHTML   = ui.Register[listView]("share.list", views)
)

// stamp is t as the surfaces show it.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (h *handlers) rows(shares []Share) []shareRow {
	out := make([]shareRow, 0, len(shares))
	for _, sh := range shares {
		out = append(out, shareRow{ID: string(sh.ID), Label: sh.Label, State: string(sh.State), Until: stamp(sh.Until),
			Joined: stamp(sh.Joined), Stop: "/sessions/" + string(sh.Session) + "/shares/" + string(sh.ID)})
	}
	return out
}

// formHeaders is the htmx header that carries rq's form token.
func formHeaders(env ui.Req) string {
	b, _ := json.Marshal(map[string]string{web.HeaderToken: env.FormToken})
	return string(b)
}
