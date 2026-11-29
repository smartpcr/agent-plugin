package interaction

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Container is the element pending items are appended to; StripID the grant
// strip's element.
const (
	Container = "interactions"
	StripID   = "grants"
)

type (
	optionData struct {
		ID      string
		Outcome human.Outcome
		Label   kit.Text
		Default bool
	}
	pendingData struct {
		Region   string
		ID       string
		Action   string
		Token    string
		Title    kit.Text
		Question bool
		Options  []optionData
	}
	settledData struct {
		Region  string
		ID      string
		Outcome string
		Text    kit.Text
	}
	noticeData struct {
		ID    string
		State string
		Text  kit.Text
	}
	stripRow struct {
		ID     string
		Label  kit.Data
		Action string
	}
	stripData struct {
		Headers string
		Grants  []stripRow
	}
)

var views = template.Must(kit.Template("interaction").Parse(
	`{{define "interaction/pending"}}<div hx-swap-oob="beforeend:#` + Container + `">` +
		`<section id="{{.Region}}" class="ia" data-iid="{{.ID}}" data-state="pending" aria-labelledby="{{.Region}}-title">` +
		`<h3 id="{{.Region}}-title">{{template "kit/text" .Title}}</h3>` +
		`<form method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-swap="none">` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{.Token}}">` +
		`{{if .Question}}<input type="text" id="{{.Region}}-text" name="text" aria-labelledby="{{.Region}}-title">{{end}}` +
		`{{range .Options}}<button type="submit" id="{{.ID}}" name="outcome" value="{{.Outcome}}"{{if .Default}} autofocus data-default="true"{{end}}>{{template "kit/text" .Label}}</button>{{end}}` +
		`</form></section></div>{{end}}` +
		`{{define "interaction/settled"}}<section id="{{.Region}}" hx-swap-oob="true" class="ia" data-iid="{{.ID}}" data-state="settled" data-outcome="{{.Outcome}}">` +
		`<p role="status">{{template "kit/text" .Text}}</p></section>{{end}}` +
		`{{define "interaction/grant"}}<p class="grant-notice" data-grant="{{.ID}}" data-state="{{.State}}">{{template "kit/text" .Text}}</p>{{end}}` +
		`{{define "interaction/strip"}}<section id="` + StripID + `" hx-swap-oob="true" class="grant-strip" aria-labelledby="` + StripID + `-title">` +
		`<h3 id="` + StripID + `-title">{{t "grant.strip"}}</h3>` +
		`{{if .Grants}}<ul>{{range .Grants}}<li data-grant="{{.ID}}"><span>{{template "kit/data" .Label}}</span> ` +
		`<button type="button" id="grant-{{.ID}}-revoke" hx-delete="{{.Action}}" hx-headers="{{$.Headers}}" hx-swap="none">{{t "grant.revoke"}}</button></li>{{end}}</ul>` +
		`{{else}}<p>{{t "grant.none"}}</p>{{end}}</section>{{end}}`))

var (
	pendingView = ui.Register[pendingData]("interaction/pending", views)
	settledView = ui.Register[settledData]("interaction/settled", views)
	noticeView  = ui.Register[noticeData]("interaction/grant", views)
	stripView   = ui.Register[stripData]("interaction/strip", views)
)

var outcomeLabels = map[human.Outcome]msg.Key{
	human.OutcomeAllowedOnce: msg.InteractionAllowOnce, human.OutcomeAllowedSession: msg.InteractionAllowSession,
	human.OutcomeDenied: msg.InteractionDeny, human.OutcomeAnswered: msg.InteractionAnswer,
}

// settledLabels say what settled an item; another reason (unavailable,
// cancelled) is shown as it is.
var settledLabels = map[human.Outcome]msg.Key{
	human.OutcomeAllowedOnce: msg.InteractionAllowOnce, human.OutcomeAllowedSession: msg.InteractionSessionWide,
	human.OutcomeDenied: msg.InteractionDeny, human.OutcomeAnswered: msg.InteractionAnswer,
}

// Region is the element id, and the stream region, an item is drawn in. An id
// that is not a plain token is hex-encoded.
func Region(id human.ID) string {
	s := string(id)
	for _, r := range s {
		if !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return fmt.Sprintf("ia-x%x", s)
		}
	}
	return "ia-" + s
}

// Pending is it drawn as its answer form, appended to #interactions, with its
// default option focused.
func Pending(env ui.Req, it Item) (ui.SafeHTML, error) {
	region := Region(it.ID)
	action := "/interactions/" + url.PathEscape(string(it.ID))
	d := pendingData{Region: region, ID: string(it.ID), Action: action, Token: env.FormToken, Question: it.Kind == human.KindQuestion}
	if d.Question {
		d.Title = kit.Verbatim(it.Text)
	} else {
		d.Title = kit.Msg(msg.InteractionApproval, it.Tool)
	}
	for _, o := range it.Options {
		label := kit.Msg(outcomeLabels[o.Outcome])
		if o.Scope != nil {
			label = kit.Msg(msg.InteractionAllowSession, ScopeLabel(*o.Scope))
		}
		d.Options = append(d.Options, optionData{ID: region + "-" + string(o.Outcome), Outcome: o.Outcome, Label: label, Default: o.Outcome == it.Default})
	}
	return pendingView.HTML(env, d)
}

// Settled is the row that replaces item id once it settled for why.
func Settled(env ui.Req, id human.ID, why human.Reason) (ui.SafeHTML, error) {
	said := string(why)
	if k, ok := settledLabels[human.Outcome(why)]; ok {
		said = env.T(k)
	}
	return settledView.HTML(env, settledData{Region: Region(id), ID: string(id), Outcome: string(why), Text: kit.Msg(msg.InteractionSettled, said)})
}

// Strip is the grant strip of session sid: each live grant with its revoke
// button (grant.revoke), or the empty state.
func Strip(env ui.Req, sid session.ID, grants []approval.Grant) (ui.SafeHTML, error) {
	h, err := json.Marshal(map[string]string{web.HeaderToken: env.FormToken})
	if err != nil {
		return ui.SafeHTML{}, err
	}
	d := stripData{Headers: string(h)}
	for _, g := range grants {
		d.Grants = append(d.Grants, stripRow{ID: g.ID, Label: kit.Data{Value: ScopeLabel(g.Subject)},
			Action: "/sessions/" + url.PathEscape(string(sid)) + "/grants/" + url.PathEscape(g.ID)})
	}
	return stripView.HTML(env, d)
}
