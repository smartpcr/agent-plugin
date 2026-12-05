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
		OOB     bool
	}
	rowData struct {
		Pending  *pendingData
		Settled  *settledData
		Question *questionData
	}
	listData struct {
		Rows []rowData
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

// reviewFeedback is the change request field's pattern: any text but one that
// exit_plan_mode would read as approve or dismiss (case and spaces ignored).
const reviewFeedback = `(?!\s*([Aa][Pp][Pp][Rr][Oo][Vv][Ee]|[Dd][Ii][Ss][Mm][Ii][Ss][Ss])\s*$)[\s\S]+`

var views = template.Must(kit.Template("interaction").Parse(
	`{{define "interaction/form"}}` +
		`<section id="{{.Region}}" class="ia" data-iid="{{.ID}}" data-state="pending" aria-labelledby="{{.Region}}-title">` +
		`<h3 id="{{.Region}}-title">{{template "kit/text" .Title}}</h3>` +
		`{{if .Facts}}<dl>{{range .Facts}}<dt>{{t .Label}}</dt><dd data-fact="{{.Name}}">{{template "kit/data" .Value}}</dd>{{end}}</dl>{{end}}` +
		`{{if .Display}}<pre class="ia-display">{{.Display}}</pre>{{end}}` +
		`<form method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-swap="none">` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{.Token}}">` +
		`{{if .Question}}<input type="text" id="{{.Region}}-text" name="text" aria-labelledby="{{.Region}}-title" autofocus required>{{end}}` +
		`{{range .Options}}<button type="submit" id="{{.ID}}" name="outcome" value="{{.Outcome}}"` +
		`{{if .Default}}{{if not $.Question}} autofocus{{end}} data-default="true"{{else if $.Question}} formnovalidate{{end}}>{{template "kit/text" .Label}}</button>{{end}}` +
		`</form></section>{{end}}` +
		`{{define "interaction/pending"}}<div hx-swap-oob="beforeend:#` + Container + `">{{template "interaction/form" .}}</div>{{end}}` +
		`{{define "interaction/row"}}<section id="{{.Region}}"{{if .OOB}} hx-swap-oob="true"{{end}} class="ia" data-iid="{{.ID}}" data-state="settled" data-outcome="{{.Outcome}}">` +
		`<p role="status">{{template "kit/text" .Text}}</p></section>{{end}}` +
		`{{define "interaction/settled"}}{{if .Append}}<div hx-swap-oob="beforeend:#` + Container + `">{{template "interaction/row" .}}</div>` +
		`{{else}}{{template "interaction/row" .}}{{end}}{{end}}` +
		`{{define "interaction/list"}}<div id="` + Container + `" hx-swap-oob="true" class="interactions">` +
		`{{range .Rows}}{{if .Pending}}{{template "interaction/form" .Pending}}{{else if .Question}}{{template "question/card" .Question}}` +
		`{{else}}{{template "interaction/row" .Settled}}{{end}}{{end}}</div>{{end}}` +
		`{{define "question/card"}}<section id="{{.Region}}"{{if .OOB}} hx-swap-oob="true"{{end}} class="ia ia-question" data-iid="{{.ID}}" data-call="{{.Call}}" data-state="{{.State}}"` +
		`{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}} aria-labelledby="{{.Region}}-title">` +
		`<h3 id="{{.Region}}-title">{{template "kit/text" .Title}}</h3>` +
		`{{if .HasNote}}<p role="status">{{template "kit/text" .Note}}</p>{{end}}` +
		`{{if .Action}}{{if .Review}}{{template "question/review" .}}{{else}}<form method="post" action="{{.Action}}" hx-post="{{.Action}}"` +
		`{{if .Live}} hx-swap="none"{{else}} hx-target="#{{.Region}}" hx-swap="outerHTML"{{end}}>` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{.Token}}">` +
		`{{if .RequestID}}<input type="hidden" name="requestId" value="{{.RequestID}}">{{end}}` +
		`<input type="text" id="{{.Region}}-text" name="text" aria-labelledby="{{.Region}}-title"{{if .Choices}} list="{{.Region}}-choices"{{end}} autofocus required>` +
		`{{if .Choices}}<datalist id="{{.Region}}-choices">{{range .Choices}}<option value="{{.}}">{{end}}</datalist>{{end}}` +
		`<button type="submit" id="{{.Region}}-answered"{{if .Live}} name="outcome" value="answered"{{end}} data-default="true">{{t "interaction.answer"}}</button>` +
		`{{if .Live}}<button type="submit" id="{{.Region}}-denied" name="outcome" value="denied" formnovalidate>{{t "interaction.deny"}}</button>{{end}}` +
		`</form>{{end}}{{end}}</section>{{end}}` +
		// The plan review: each answer is the text delegate/plan's exit_plan_mode
		// reads; a change request that is only "approve" or "dismiss" is refused
		// in the field, so it is never read as that answer.
		`{{define "question/review"}}{{$tok := .Token}}` +
		`<form class="review-approve" method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-swap="none">` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{$tok}}"><input type="hidden" name="text" value="approve">` +
		`<button type="submit" id="{{.Region}}-approve" name="outcome" value="answered" data-default="true">{{t "review.approve"}}</button></form>` +
		`<form class="review-changes" method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-swap="none">` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{$tok}}">` +
		`<label for="{{.Region}}-text">{{t "review.changes.label"}}</label>` +
		`<input type="text" id="{{.Region}}-text" name="text" required pattern="` + reviewFeedback + `">` +
		`<button type="submit" id="{{.Region}}-changes" name="outcome" value="answered">{{t "review.changes"}}</button></form>` +
		`<form class="review-dismiss" method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-swap="none">` +
		`<input type="hidden" name="` + web.TokenField + `" value="{{$tok}}"><input type="hidden" name="text" value="dismiss">` +
		`<button type="submit" id="{{.Region}}-dismiss" name="outcome" value="answered">{{t "review.dismiss"}}</button></form>{{end}}` +
		`{{define "question/late"}}{{if .Append}}<div hx-swap-oob="beforeend:#` + Container + `">{{template "question/card" .}}</div>` +
		`{{else}}{{template "question/card" .}}{{end}}{{end}}` +
		`{{define "question/unread"}}<div hx-swap-oob="beforeend:` + web.Notices + `"><div class="notice notice-error" role="alert" data-code="question/unread">` +
		`{{t "question.unread"}}</div></div>{{end}}` +
		`{{define "interaction/grant"}}<p class="grant-notice" data-grant="{{.ID}}" data-state="{{.State}}">{{template "kit/text" .Text}}</p>{{end}}` +
		`{{define "interaction/strip"}}<section id="` + StripID + `" hx-swap-oob="true" class="grant-strip" aria-labelledby="` + StripID + `-title">` +
		`<h3 id="` + StripID + `-title">{{t "grant.strip"}}</h3>` +
		`{{if .Grants}}<ul>{{range .Grants}}<li data-grant="{{.ID}}"><span>{{template "kit/data" .Label}}</span> ` +
		`<button type="button" id="grant-{{.ID}}-revoke" hx-delete="{{.Action}}" hx-headers="{{$.Headers}}" hx-swap="none">{{t "grant.revoke"}}</button></li>{{end}}</ul>` +
		`{{else}}<p>{{t "grant.none"}}</p>{{end}}</section>{{end}}` +
		`{{define "interaction/attention"}}<i data-attention="{{.ID}}" data-session="{{.Session}}"{{if .Settled}} data-settled></i>{{else}} data-kind="{{.Kind}}" data-body="{{t .Body}}">{{.Title}}</i>{{end}}{{end}}` +
		`{{define "interaction/seat"}}{{if .}}<div id="` + StripID + `"></div>{{end}}<div id="` + Container + `" class="interactions"></div>{{end}}`))

var (
	seatView    = ui.Register[bool]("interaction/seat", views)
	pendingView = ui.Register[pendingData]("interaction/pending", views)
	settledView = ui.Register[settledData]("interaction/settled", views)
	listView    = ui.Register[listData]("interaction/list", views)
	noticeView  = ui.Register[noticeData]("interaction/grant", views)
	stripView   = ui.Register[stripData]("interaction/strip", views)
	unreadView  = ui.Register[struct{}]("question/unread", views)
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
// that is not a plain token is hex-encoded under the distinct prefix "ia_",
// which a plain id (always "ia-" plus the token) can never produce, so two
// ids never share a region.
func Region(id human.ID) string {
	s := string(id)
	for _, r := range s {
		if !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return fmt.Sprintf("ia_%x", s)
		}
	}
	return "ia-" + s
}

// Pending is it drawn as its answer form, appended to #interactions, with its
// default option focused; a question is drawn as its open card (QuestionCard),
// which focuses, and requires, its text input instead, so Enter cannot submit
// an empty answer (Deny skips validation).
func Pending(env ui.Req, it Item) (ui.SafeHTML, error) {
	if it.Kind == human.KindQuestion {
		return lateCard(env, questionItem(it, QuestionOpen), true)
	}
	return pendingView.HTML(env, pendingOf(env, it))
}

func pendingOf(env ui.Req, it Item) pendingData {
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
	return d
}

// Row is one item of the interaction region: pending, or settled for Why.
// Question, when set, is the question the row draws as its card, in the state
// the questions fold gives it.
type Row struct {
	Item     Item
	Settled  bool
	Why      human.Reason
	Question *QuestionItem
}

// List is the whole interaction region: #interactions replaced with rows, each
// a pending form or a settled row. It is a stream's baseline, so a tab that
// reconnects drops whatever it showed before, a row drawn twice or a form of
// an item settled meanwhile.
func List(env ui.Req, rows []Row) (ui.SafeHTML, error) {
	var d listData
	for _, r := range rows {
		if r.Question != nil {
			c := questionOf(env, *r.Question, false)
			d.Rows = append(d.Rows, rowData{Question: &c})
		} else if q, ok := lateQuestion(r.Item, r.Why); ok && r.Settled {
			c := questionOf(env, q, false)
			d.Rows = append(d.Rows, rowData{Question: &c})
		} else if r.Settled {
			s := settledOf(env, r.Item.ID, r.Why, false, false)
			d.Rows = append(d.Rows, rowData{Settled: &s})
		} else if r.Item.Kind == human.KindQuestion {
			c := questionOf(env, questionItem(r.Item, QuestionOpen), false)
			d.Rows = append(d.Rows, rowData{Question: &c})
		} else {
			p := pendingOf(env, r.Item)
			d.Rows = append(d.Rows, rowData{Pending: &p})
		}
	}
	return listView.HTML(env, d)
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
	return settledView.HTML(env, settledOf(env, id, why, appendRow, !appendRow))
}

func settledOf(env ui.Req, id human.ID, why human.Reason, appendRow, oob bool) settledData {
	said := string(why)
	if k, ok := settledLabels[human.Outcome(why)]; ok {
		said = env.T(k)
	}
	return settledData{Region: Region(id), ID: string(id), Outcome: string(why), Text: kit.Msg(msg.InteractionSettled, said), Append: appendRow, OOB: oob}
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
