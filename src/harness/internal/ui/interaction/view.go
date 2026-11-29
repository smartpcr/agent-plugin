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
		Facts    []factData
		Display  string
		Options  []optionData
	}
	factData struct {
		Name  string
		Label msg.Key
		Value kit.Data
	}
	settledData struct {
		Region  string
		ID      string
		Outcome string
		Text    kit.Text
		Append  bool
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
		`{{if .Facts}}<dl>{{range .Facts}}<dt>{{t .Label}}</dt><dd data-fact="{{.Name}}">{{template "kit/data" .Value}}</dd>{{end}}</dl>{{end}}` +
		`{{if .Display}}<pre class="ia-display">{{.Display}}</pre>{{end}}` +
		`<form method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-swap="none">` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{.Token}}">` +
		`{{if .Question}}<input type="text" id="{{.Region}}-text" name="text" aria-labelledby="{{.Region}}-title">{{end}}` +
		`{{range .Options}}<button type="submit" id="{{.ID}}" name="outcome" value="{{.Outcome}}"{{if .Default}} autofocus data-default="true"{{end}}>{{template "kit/text" .Label}}</button>{{end}}` +
		`</form></section></div>{{end}}` +
		`{{define "interaction/settled"}}{{if .Append}}<div hx-swap-oob="beforeend:#` + Container + `">{{end}}` +
		`<section id="{{.Region}}"{{if not .Append}} hx-swap-oob="true"{{end}} class="ia" data-iid="{{.ID}}" data-state="settled" data-outcome="{{.Outcome}}">` +
		`<p role="status">{{template "kit/text" .Text}}</p></section>{{if .Append}}</div>{{end}}{{end}}` +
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
		d.Facts = facts(it)
		d.Display = it.Display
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

// facts are an approval's context rows, each present only when known: the
// agent, the root session it asks through when it is a subagent's, the call
// (and the call that started it), its origin, the policy's reason, the sandbox
// mode asked for and the subject.
func facts(it Item) []factData {
	var out []factData
	add := func(name string, label msg.Key, v string) {
		if v != "" {
			out = append(out, factData{Name: name, Label: label, Value: kit.Data{Value: v}})
		}
	}
	if !it.Agent.IsZero() {
		add("agent", msg.InteractionAgent, it.Agent.String())
	}
	if it.Root != "" && it.Root != it.Session {
		add("via", msg.InteractionVia, string(it.Root))
	}
	call := it.Call
	if it.Parent != "" {
		call += " ← " + it.Parent
	}
	add("call", msg.InteractionCall, call)
	add("origin", msg.InteractionOrigin, it.Origin)
	add("reason", msg.InteractionReason, it.Reason)
	add("mode", msg.InteractionMode, it.Mode)
	if it.Subject != nil {
		add("scope", msg.InteractionScope, ScopeLabel(*it.Subject))
	}
	return out
}

// Settled is the row drawn for item id once it settled for why: a replacement
// of its pending form, or, when that form never reached the tab (append), the
// row appended to #interactions in its place.
func Settled(env ui.Req, id human.ID, why human.Reason, appendRow bool) (ui.SafeHTML, error) {
	said := string(why)
	if k, ok := settledLabels[human.Outcome(why)]; ok {
		said = env.T(k)
	}
	return settledView.HTML(env, settledData{Region: Region(id), ID: string(id), Outcome: string(why), Text: kit.Msg(msg.InteractionSettled, said), Append: appendRow})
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
