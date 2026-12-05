// Package modelpicker is the composer's model and reasoning-effort control
// (DH-D-UICHAT-7, docs/harness/areas/ui-chat.md): one form over the model
// catalogue, grouped by route, the session's current choice marked, posting
// session.model. The effort list is the levels the runtime advertises for the
// chosen model; the vendor route has none (D-7, M4-C-24: its effort levels are
// not read from the vendor listing, a published known limit).
package modelpicker

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

// Route is the picker fragment (ui-chat.md §6.1 model.picker).
const Route = "model.picker"

// VendorRoute is the route that offers no effort selector (D-7).
const VendorRoute = deepseek.RouteID

// Option is one model of the catalogue.
type Option struct {
	ID, Label string
	Current   bool
}

// Group is one route's models.
type Group struct {
	Route   string
	Options []Option
}

// Picker is what the form draws for one session.
type Picker struct {
	Session session.ID
	Token   string
	Groups  []Group
	// Chosen is the entry selected in the form; Efforts are its levels,
	// lowest first (none draws no effort selector), Effort the current one.
	Chosen  string
	Efforts []string
	Effort  string
	// Missing is a current selection the catalogue does not hold: the form
	// shows "Select model" (Send stays enabled).
	Missing bool
}

// Path is the session's route path with the given suffix.
func (p Picker) Path(suffix string) string {
	return "/sessions/" + url.PathEscape(string(p.Session)) + "/" + suffix
}

// Build is the picker over cat: chosen is the entry the effort list is for
// ("" is the current selection's entry, else the catalogue's default); cur is
// the session's current selection (zero when unknown); efforts lists a
// route's model levels (nil: none).
func Build(cat *llm.Catalogue, efforts func(vocab.RouteID, string) []string, cur agent.ModelSelection, chosen string) Picker {
	var p Picker
	if cat == nil {
		return p
	}
	curID := ""
	byRoute := map[vocab.RouteID]int{}
	for _, e := range cat.Entries() {
		isCur := curID == "" && cur.Route == e.Route && (cur.Model == "" || cur.Model == e.Model)
		if isCur {
			curID = string(e.ID)
		}
		i, ok := byRoute[e.Route]
		if !ok {
			i = len(p.Groups)
			byRoute[e.Route] = i
			p.Groups = append(p.Groups, Group{Route: string(e.Route)})
		}
		label := e.DisplayName
		if label == "" {
			label = string(e.ID)
		}
		p.Groups[i].Options = append(p.Groups[i].Options, Option{ID: string(e.ID), Label: label, Current: isCur})
	}
	p.Missing = cur.Route != "" && curID == ""
	if chosen == "" {
		chosen = curID
	}
	e, err := cat.Lookup(vocab.RouteID(chosen))
	if err != nil {
		e = cat.Default()
	}
	if !p.Missing || chosen != "" {
		p.Chosen = string(e.ID)
	}
	if e.Route != VendorRoute && efforts != nil {
		p.Efforts = efforts(e.Route, e.Model)
	}
	if string(e.ID) == curID {
		p.Effort = cur.Controls.Effort
	}
	return p
}

var views = template.Must(kit.Template("modelpicker").Parse(
	`{{define "modelpicker/form"}}<form class="model-picker" id="model-picker" data-route="session.model" hx-put="{{.Path "model"}}" hx-swap="none">` +
		`<input type="hidden" name="_token" value="{{.Token}}">` +
		`<label class="k-field-label" for="model-picker-model">{{t "composer.model"}}</label>` +
		`<select class="k-input" id="model-picker-model" name="model" hx-get="{{.Path "model"}}" hx-trigger="change" hx-target="#model-picker" hx-swap="outerHTML">` +
		`{{if .Missing}}<option value=""{{if not .Chosen}} selected{{end}}>{{t "composer.modelSelect"}}</option>{{end}}` +
		`{{$chosen := .Chosen}}{{range .Groups}}<optgroup label="{{.Route}}">{{range .Options}}<option value="{{.ID}}"{{if eq .ID $chosen}} selected{{end}}{{if .Current}} data-current="yes"{{end}}>{{.Label}}</option>{{end}}</optgroup>{{end}}</select>` +
		`{{if .Efforts}}{{$effort := .Effort}}<label class="k-field-label" for="model-picker-effort">{{t "composer.effort"}}</label>` +
		`<select class="k-input" id="model-picker-effort" name="effort"><option value=""></option>{{range .Efforts}}<option value="{{.}}"{{if eq . $effort}} selected{{end}}>{{.}}</option>{{end}}</select>{{end}}` +
		`<button type="submit" class="k-button" data-variant="ghost" data-size="sm"><span class="k-button-label">{{t "composer.modelApply"}}</span></button></form>{{end}}`))

var formView = ui.Register[Picker]("modelpicker/form", views)

// HTML is p drawn for env.
func HTML(env ui.Req, p Picker) (ui.SafeHTML, error) { return formView.HTML(env, p) }

// Deps are what the picker reads on each request; a nil or missing one draws
// a picker without it (no catalogue: no models; no runtime: no efforts; no
// live agent and no session service: nothing marked current).
type Deps struct {
	Catalogue func() (*llm.Catalogue, bool)
	Runtime   func() (*llm.Runtime, bool)
	Agents    func() (agent.Registry, bool)
	// Sessions reads a session with no live agent, so the picker marks the
	// selection its log holds rather than the catalogue's default.
	Sessions func() (Reader, bool)
	// Log records a selection the picker could not read.
	Log func(format string, args ...any)
}

// Reader opens a stored session read-only (session.Service.OpenRead).
type Reader interface {
	OpenRead(ctx context.Context, id session.ID) (session.ReadSession, func(), error)
}

// Routes are model.picker: GET /sessions/{sid}/model, ?model= choosing the
// entry whose effort levels are drawn. The form puts session.model.
func Routes(d Deps) []web.Route {
	return []web.Route{{Name: Route, Method: http.MethodGet, Pattern: "/sessions/{sid}/model", Kind: web.Fragment,
		Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			id := session.ID(rq.Session("sid"))
			u := rq.URL()
			p, err := d.Picker(rq.Context(), id, rq.Peer().FormToken(), u.Query().Get("model"))
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.View(formView, p)
		}}}
}

// Picker is the picker of session id whose form token is token, chosen as
// Build takes it. A selection that cannot be read is an error (logged), not
// drawn as none chosen.
func (d Deps) Picker(ctx context.Context, id session.ID, token, chosen string) (Picker, error) {
	cur, err := current(ctx, lookup(d.Agents), lookup(d.Sessions), id)
	if err != nil {
		if d.Log != nil {
			d.Log("modelpicker: session %s: %v", id, err)
		}
		return Picker{}, err
	}
	p := Build(lookup(d.Catalogue), efforts(lookup(d.Runtime)), cur, chosen)
	p.Session, p.Token = id, token
	return p, nil
}

func lookup[T any](get func() (T, bool)) T {
	var zero T
	if get == nil {
		return zero
	}
	v, ok := get()
	if !ok {
		return zero
	}
	return v
}

func efforts(rt *llm.Runtime) func(vocab.RouteID, string) []string {
	if rt == nil {
		return nil
	}
	return rt.Efforts
}

// current is the live agent's next selection; with no live agent, the one
// session id's log holds (Stored). Zero when nothing names a model; an error
// when the selection cannot be read.
func current(ctx context.Context, agents agent.Registry, sessions Reader, id session.ID) (agent.ModelSelection, error) {
	if agents != nil {
		if a, ok := agents.Get(id); ok {
			sel, _, err := agent.CurrentModel(ctx, a)
			return none(sel, err)
		}
	}
	if sessions == nil {
		return agent.ModelSelection{}, nil
	}
	return Stored(ctx, sessions, id)
}

// Stored is the selection session id's next step would run with as its log
// holds it, read without resuming it: a recorded choice not yet used, else
// the latest request's. Zero when the log holds neither; an error when the
// log cannot be opened or folded.
func Stored(ctx context.Context, sessions Reader, id session.ID) (agent.ModelSelection, error) {
	rs, release, err := sessions.OpenRead(ctx, id)
	if err != nil {
		return agent.ModelSelection{}, err
	}
	defer release()
	m, err := agent.OpenModel(ctx, readOnly{rs}, agent.ModelOptions{})
	if err != nil {
		return agent.ModelSelection{}, err
	}
	sel, _, err := m.Current(ctx)
	return none(sel, err)
}

// none reads agent/no-model, nothing naming a model, as no selection.
func none(sel agent.ModelSelection, err error) (agent.ModelSelection, error) {
	if errors.Is(err, &agent.Error{Code: agent.CodeNoModel}) {
		return agent.ModelSelection{}, nil
	}
	if err != nil {
		return agent.ModelSelection{}, err
	}
	return sel, nil
}

// readOnly is a stored session as the model fold's log; nothing is appended.
type readOnly struct{ session.ReadSession }

func (readOnly) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{}, errors.New("modelpicker: a stored session is read only")
}
