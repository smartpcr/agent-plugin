package settings

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"regexp"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The model providers section (DH-D-UISET-4): every keyed model route of the
// running tree with its address, models and whether its key is stored; a route
// the writable layer added has its models edited and is removed here. A key is
// written through the secret store (C136) from a write-only input and never
// read back: the section says only whether one is stored. Adding a provider
// writes the route with the reference of its key, never the key.

// ProvidersRegion is the element every provider form replaces with its answer.
const ProvidersRegion = "settings-providers"

// The provider routes (ui-settings-plugins.md §6); {route} is the provider's id.
const (
	ProvidersPath = "/providers"
	providerParam = "route"
)

type providerRow struct {
	ID, Name, BaseURL, Layer, Models string
	Editable                         bool
	// Keyed is set when the key is a secret reference this page may write;
	// KeySet when the store holds a value for it, KeyRev its revision.
	Keyed, KeySet bool
	KeyRev        string
	// KeyPreview is the store's masked preview of a set key.
	KeyPreview string
	// DeleteKey offers deleting the key with the route: the managed store holds
	// it under the route's own reference, which no other route names.
	DeleteKey bool
}

type providersData struct {
	ID, Version, Headers, Token string
	Off                         bool
	Consent                     msg.Key
	ConsentOn                   bool
	Rows                        []providerRow
	Protocols                   []string
	// Outcome is the answer of the write that drew the section: "saved",
	// "failed" or "stale"; Problem says why a write failed, or, on "saved",
	// what part of the write was not done (a removed route's key kept).
	Outcome, Problem string
	// Add re-fills the add form after a refused add; Fresh, after an applied
	// one, marks its fields so the page keeps no draft of them.
	Add struct {
		Name, ID, BaseURL, Models string
		Fresh                     bool
	}
	// FreshModels names the provider whose models this answer saved: its
	// field drops the draft just stored. Any other answer keeps a models draft
	// (data-keep-draft), marked as a conflict when the stored models it shows
	// came from elsewhere (another tab's save, seen through a stale answer).
	FreshModels string
}

var providersView = ui.Register[providersData]("settings.providers", template.Must(views.Parse(
	`{{define "settings.providers"}}<div class="settings-providers" id="{{.ID}}" data-drafts{{if .Version}} data-version="{{.Version}}"{{end}}{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}}>`+
		`{{if .Off}}<p class="settings-none">{{t "settings.providers.off"}}</p>{{else}}`+
		`{{if eq .Outcome "saved"}}<p class="settings-note" id="providers-outcome" role="{{if .Problem}}alert{{else}}status{{end}}"{{if .Problem}} data-partial{{end}}>{{t "settings.providers.saved"}}{{if .Problem}} {{.Problem}}{{end}}</p>`+
		`{{else if eq .Outcome "stale"}}<p class="settings-note" id="providers-outcome" role="alert">{{t "settings.providers.stale"}}</p>`+
		`{{else if .Outcome}}<p class="settings-note" id="providers-outcome" role="alert">{{t "settings.providers.failed"}} {{.Problem}}</p>{{end}}`+
		`<p class="settings-note" id="providers-consent" data-on="{{if .ConsentOn}}true{{else}}false{{end}}">{{t "settings.providers.consent"}} {{t .Consent}} · <a id="providers-consent-link" href="/settings?section=sharing">{{t "settings.providers.consent.change"}}</a></p>`+
		`{{range .Rows}}<section class="settings-card" id="provider-{{.ID}}" data-provider="{{.ID}}" data-key="{{if .KeySet}}set{{else}}unset{{end}}" aria-labelledby="provider-{{.ID}}-title">`+
		`<h2 id="provider-{{.ID}}-title">{{.ID}} <small>{{.Name}}</small></h2>`+
		`<p class="settings-help">{{t "settings.providers.base-url"}} {{if .BaseURL}}<code>{{.BaseURL}}</code>{{else}}{{t "settings.providers.vendor-default"}}{{end}} · {{t "settings.providers.from"}} <code>{{.Layer}}</code></p>`+
		`{{if .Keyed}}<form class="settings-field" id="provider-{{.ID}}-key-form" hx-put="/providers/{{.ID}}/key" hx-headers="{{$.Headers}}" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="rev" value="{{.KeyRev}}">`+
		`<label for="provider-{{.ID}}-key">{{t "settings.providers.key"}}</label> <span id="provider-{{.ID}}-key-state">{{if .KeySet}}{{t "settings.providers.key.set"}}{{else}}{{t "settings.providers.key.unset"}}{{end}}</span>{{if .KeyPreview}} <code id="provider-{{.ID}}-key-preview">{{.KeyPreview}}</code>{{end}}`+
		`<input type="password" id="provider-{{.ID}}-key" name="key" autocomplete="new-password" spellcheck="false" aria-describedby="provider-{{.ID}}-key-help">`+
		`<p class="settings-help" id="provider-{{.ID}}-key-help">{{t "settings.providers.key.help"}}</p>`+
		`<button type="submit" class="k-button" data-size="sm" id="provider-{{.ID}}-key-save">{{t "settings.providers.key.save"}}</button></form>{{end}}`+
		`{{if .Editable}}<form class="settings-field" id="provider-{{.ID}}-models-form" hx-put="/providers/{{.ID}}/models" hx-headers="{{$.Headers}}" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><label for="provider-{{.ID}}-models">{{t "settings.providers.models"}}</label>`+
		`<textarea id="provider-{{.ID}}-models" name="models" rows="3" spellcheck="false" data-keep-draft{{if eq $.FreshModels .ID}} data-fresh{{end}}>{{.Models}}</textarea>`+
		`<p class="settings-conflict" id="provider-{{.ID}}-models-conflict" role="status">{{t "settings.live.conflict"}} <code>{{.Models}}</code></p>`+
		`<button type="submit" class="k-button" data-size="sm" id="provider-{{.ID}}-models-save">{{t "settings.providers.models.save"}}</button></form>`+
		`<form class="settings-field" id="provider-{{.ID}}-remove-form" hx-delete="/providers/{{.ID}}" hx-params="deleteKey" hx-headers="{{$.Headers}}" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`{{if .DeleteKey}}<label><input type="checkbox" id="provider-{{.ID}}-delete-key" name="deleteKey" value="1"> {{t "settings.providers.remove.key"}}</label> {{end}}`+
		`<button type="submit" class="k-button" data-size="sm" data-variant="ghost" id="provider-{{.ID}}-remove">{{t "settings.providers.remove"}}</button></form>`+
		`{{else}}<p class="settings-help">{{t "settings.providers.models"}}: {{range $i, $m := .ModelList}}{{if $i}}, {{end}}<code>{{$m}}</code>{{end}}</p>`+
		`<p class="settings-note" id="provider-{{.ID}}-read-only">{{t "settings.providers.read-only"}}</p>{{end}}</section>`+
		`{{else}}<p class="settings-none" id="providers-none">{{t "settings.providers.none"}}</p>{{end}}`+
		`<section class="settings-card" id="provider-add" aria-labelledby="provider-add-title"><h2 id="provider-add-title">{{t "settings.providers.add"}}</h2>`+
		`<form class="settings-field" id="provider-add-form" hx-post="/providers" hx-headers="{{.Headers}}" hx-target="#{{.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{.Token}}">`+
		`<label for="provider-add-name">{{t "settings.providers.protocol"}}</label> <select id="provider-add-name" name="name"{{if .Add.Fresh}} data-fresh{{end}}>{{range .Protocols}}<option value="{{.}}"{{if eq . $.Add.Name}} selected{{end}}>{{.}}</option>{{end}}</select>`+
		`<label for="provider-add-id">{{t "settings.providers.id"}}</label> <input type="text" id="provider-add-id" name="id" value="{{.Add.ID}}" spellcheck="false" required{{if .Add.Fresh}} data-fresh{{end}}>`+
		`<label for="provider-add-base-url">{{t "settings.providers.base-url"}}</label> <input type="url" id="provider-add-base-url" name="baseURL" value="{{.Add.BaseURL}}" spellcheck="false"{{if .Add.Fresh}} data-fresh{{end}}>`+
		`<label for="provider-add-models">{{t "settings.providers.models"}}</label> <textarea id="provider-add-models" name="models" rows="3" spellcheck="false"{{if .Add.Fresh}} data-fresh{{end}}>{{.Add.Models}}</textarea>`+
		`<p class="settings-help" id="provider-add-help">{{t "settings.providers.add.help"}}</p>`+
		`<button type="submit" class="k-button" data-size="sm" id="provider-add-save"{{if not .ConsentOn}} disabled{{end}}>{{t "settings.providers.add.save"}}</button></form></section>`+
		`{{end}}</div>{{end}}`)))

// envAssignment matches an environment line such as OPENAI_API_KEY=sk-...: an
// upper-case name, "=" and a value (a base64 key's trailing "=" padding is not one).
var envAssignment = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*=[^=]`)

// ModelList is a read-only row's models.
func (r providerRow) ModelList() []string { return splitModels(r.Models) }

// ProviderCards draws the providers section of the running tree for env.
func ProviderCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return providersView.HTML(env, d.providers(ctx, env))
}

func (d Deps) providers(ctx context.Context, env ui.Req) providersData {
	p := providersData{ID: ProvidersRegion, Token: env.FormToken, Protocols: form.ProviderNames, Consent: msg.SettingsSharingStateOff}
	svc := d.form()
	if svc == nil {
		p.Off = true
		return p
	}
	if f, err := svc.Describe(); err == nil {
		p.Version = f.Revision
	}
	h, _ := json.Marshal(map[string]string{"If-Match": p.Version, web.HeaderToken: env.FormToken})
	p.Headers = string(h)
	if g := d.gate(); g != nil {
		for _, st := range g.Senders() {
			if st.Kind == sharing.ModelRequest {
				p.Consent, p.ConsentOn = stateKeys[st.State], st.State == sharing.StateOn
			}
		}
	}
	store := d.secrets()
	all := svc.Providers()
	for _, pv := range all {
		row := providerRow{ID: pv.ID, Name: pv.Name, BaseURL: pv.BaseURL, Layer: pv.Layer, Editable: pv.Editable,
			Models: strings.Join(pv.Models, "\n")}
		if ref, err := secret.Parse(pv.Key); err == nil && store != nil {
			row.Keyed = true
			if info, err := store.Describe(ctx, ref); err == nil {
				row.KeySet, row.KeyRev = info.Configured, info.Revision
				if info.Configured {
					row.KeyPreview = maskOnly(info.Preview)
				}
				row.DeleteKey = pv.Editable && pv.Key == form.KeyRef(pv.ID) && info.Revision != "" &&
					info.Revision != secret.RevisionAbsent && sharedBy(all, pv.Key) == 1
			}
		}
		p.Rows = append(p.Rows, row)
	}
	return p
}

// maskOnly keeps the mask of the store's preview and drops the characters it
// reveals: no character of a key reaches a browser answer.
func maskOnly(preview string) string {
	return preview[:len(preview)-len(strings.TrimLeft(preview, "*"))]
}

func sharedBy(all []form.Provider, ref string) int {
	n := 0
	for _, p := range all {
		if p.Key == ref {
			n++
		}
	}
	return n
}

func (d Deps) form() *form.Service {
	if d.Form == nil {
		return nil
	}
	svc, ok := d.Form()
	if !ok {
		return nil
	}
	return svc
}

func (d Deps) secrets() *secret.Store {
	if d.Secrets == nil {
		return nil
	}
	s, ok := d.Secrets()
	if !ok {
		return nil
	}
	return s
}

// keyed reports whether a key reference resolves in the secret store, as setup
// decides a model is usable.
func (d Deps) keyed(ctx context.Context, ref string) bool {
	store := d.secrets()
	r, err := secret.Parse(ref)
	if store == nil || err != nil {
		return false
	}
	info, err := store.Describe(ctx, r)
	return err == nil && info.Configured
}

type (
	providerAddForm struct {
		Name    string `json:"name" dsh:"min=1"`
		ID      string `json:"id" dsh:"min=1"`
		BaseURL string `json:"baseURL,omitempty"`
		Models  string `json:"models,omitempty"`
	}
	providerModelsForm struct {
		Models string `json:"models,omitempty"`
	}
	providerKeyForm struct {
		Key string `json:"key,omitempty"`
		Rev string `json:"rev,omitempty"`
	}
)

// ProviderRoutes are the provider writes over d, each answering the section
// redrawn with its outcome. They are the owner's, whatever an access policy
// allows, and carry the form token and the settings revision in If-Match.
func ProviderRoutes(d Deps) []web.Route {
	route := access.On(access.Opaque(providerParam))
	return []web.Route{
		{Name: "provider.add", Method: http.MethodPost, Pattern: ProvidersPath, Kind: web.Action, Access: access.Owner(), Form: &providerAddForm{}, Handle: owner(d.addProvider)},
		{Name: "provider.models", Method: http.MethodPut, Pattern: ProvidersPath + "/{route}/models", Kind: web.Action, Access: route, Form: &providerModelsForm{}, Handle: owner(d.setModels)},
		{Name: "provider.key", Method: http.MethodPut, Pattern: ProvidersPath + "/{route}/key", Kind: web.Action, Access: route, Form: &providerKeyForm{}, Handle: owner(d.setKey)},
		{Name: "provider.remove", Method: http.MethodDelete, Pattern: ProvidersPath + "/{route}", Kind: web.Action, Access: route, Handle: owner(d.removeProvider)},
	}
}

func owner(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "providers are the owner's"}
		}
		return next(rq)
	}
}

// answer redraws the section for rq with outcome, letting fill adjust it.
func (d Deps) answer(rq *web.Request, outcome, problem string, fill func(*providersData)) web.Response {
	p := d.providers(rq.Context(), rq.Env())
	p.Outcome, p.Problem = outcome, problem
	if fill != nil {
		fill(&p)
	}
	return web.View(providersView, p)
}

// result answers a settings edit's res.
func (d Deps) result(rq *web.Request, res form.Result, fill func(*providersData)) web.Response {
	switch res.Status {
	case form.Applied:
		return d.answer(rq, "saved", "", nil)
	case form.Stale:
		return d.answer(rq, "stale", "", fill)
	}
	why := make([]string, 0, len(res.Issues))
	for _, i := range res.Issues {
		why = append(why, i.Message)
	}
	if len(why) == 0 && res.Err != nil {
		why = append(why, res.Err.Error())
	}
	return d.answer(rq, "failed", strings.Join(why, "; "), fill)
}

func (d Deps) addProvider(rq *web.Request) web.Response {
	v, bad := web.FormAs[*providerAddForm](rq)
	if bad != nil {
		return bad
	}
	refill := func(p *providersData) {
		p.Add.Name, p.Add.ID, p.Add.BaseURL, p.Add.Models = v.Name, v.ID, v.BaseURL, v.Models
	}
	svc := d.form()
	if svc == nil {
		return d.answer(rq, "failed", rq.Env().T(msg.SettingsProvidersOff), refill)
	}
	if !d.providers(rq.Context(), rq.Env()).ConsentOn {
		return d.answer(rq, "failed", rq.Env().T(msg.SettingsProvidersNeedConsent), refill)
	}
	rev, bad := ifMatch(rq)
	if bad != nil {
		return bad
	}
	res := svc.AddProvider(rq.Context(), rev, v.Name, v.ID, strings.TrimSpace(v.BaseURL), splitModels(v.Models))
	if res.Status == form.Applied {
		return d.answer(rq, "saved", "", func(p *providersData) { p.Add.Fresh = true })
	}
	return d.result(rq, res, refill)
}

func (d Deps) setModels(rq *web.Request) web.Response {
	v, bad := web.FormAs[*providerModelsForm](rq)
	if bad != nil {
		return bad
	}
	svc := d.form()
	if svc == nil {
		return d.answer(rq, "failed", rq.Env().T(msg.SettingsProvidersOff), nil)
	}
	rev, bad := ifMatch(rq)
	if bad != nil {
		return bad
	}
	id := rq.Param(providerParam)
	res := svc.SetModels(rq.Context(), rev, id, splitModels(v.Models))
	if res.Status == form.Applied {
		return d.answer(rq, "saved", "", func(p *providersData) { p.FreshModels = id })
	}
	return d.result(rq, res, nil)
}

// setKey stores the key of a provider under the reference its route names,
// made against the key's revision the form was drawn with: a write naming no
// revision is refused, so no key is replaced unseen. The value is never echoed,
// and a refused key leaves the input empty.
func (d Deps) setKey(rq *web.Request) web.Response {
	v, bad := web.FormAs[*providerKeyForm](rq)
	if bad != nil {
		return bad
	}
	if strings.TrimSpace(v.Rev) == secret.AnyRevision {
		return &web.Problem{Status: http.StatusPreconditionFailed, Detail: "a key write names the key's revision it was made against in rev"}
	}
	key := strings.TrimSpace(v.Key)
	if key == "" {
		return d.answer(rq, "failed", rq.Env().T(msg.SettingsProvidersKeyEmpty), nil)
	}
	// A pasted environment line (NAME=value) is refused, not stored as the key.
	if envAssignment.MatchString(key) {
		return d.answer(rq, "failed", rq.Env().T(msg.SettingsProvidersKeyEnv), nil)
	}
	ref, problem := d.keyRef(rq)
	if problem != "" {
		return d.answer(rq, "failed", problem, nil)
	}
	if _, err := d.secrets().Set(rq.Context(), ref, secret.NewValue(key), strings.TrimSpace(v.Rev)); err != nil {
		return d.answer(rq, "failed", secretProblem(err), nil)
	}
	return d.answer(rq, "saved", "", nil)
}

func (d Deps) keyRef(rq *web.Request) (secret.Ref, string) {
	svc, store := d.form(), d.secrets()
	if svc == nil || store == nil {
		return secret.Ref{}, "the secret store is not running"
	}
	id := rq.Param(providerParam)
	for _, p := range svc.Providers() {
		if p.ID == id {
			ref, err := secret.Parse(p.Key)
			if err != nil {
				return secret.Ref{}, "this provider's key is not a secret reference"
			}
			return ref, ""
		}
	}
	return secret.Ref{}, "no such provider"
}

// removeProvider removes the route, then, when asked and offered, its key.
func (d Deps) removeProvider(rq *web.Request) web.Response {
	svc := d.form()
	if svc == nil {
		return d.answer(rq, "failed", rq.Env().T(msg.SettingsProvidersOff), nil)
	}
	rev, bad := ifMatch(rq)
	if bad != nil {
		return bad
	}
	id := rq.Param(providerParam)
	deleteKey := false
	if u := rq.URL(); u.Query().Get("deleteKey") != "" {
		for _, row := range d.providers(rq.Context(), rq.Env()).Rows {
			deleteKey = deleteKey || row.ID == id && row.DeleteKey
		}
	}
	res := svc.RemoveProvider(rq.Context(), rev, id, d.keyed)
	if res.Status != form.Applied || !deleteKey {
		return d.result(rq, res, nil)
	}
	ref, _ := secret.Parse(form.KeyRef(id))
	store := d.secrets()
	info, err := store.Describe(rq.Context(), ref)
	if err == nil {
		err = store.UnsetIf(rq.Context(), ref, info.Revision)
	}
	if err != nil {
		// The route removal is already committed: report it as saved, and say
		// the key was left in the store and why.
		return d.answer(rq, "saved", "The provider "+id+" was removed, but its key was not deleted: "+secretProblem(err)+".", nil)
	}
	return d.answer(rq, "saved", "", nil)
}

func secretProblem(err error) string {
	switch {
	case herr.Has(err, secret.ReasonStale):
		return "the key changed since this page was drawn"
	case herr.Has(err, secret.ReasonReadOnly):
		return "no writable secret store is configured"
	case herr.Has(err, secret.ReasonBusy):
		return "the secret store is busy"
	}
	return "the secret store refused the key"
}

// ifMatch is the settings revision a write is made against; a write without
// one is refused, so no write overwrites a change it never saw.
func ifMatch(rq *web.Request) (string, *web.Problem) {
	v := strings.Trim(strings.TrimSpace(rq.Header("If-Match")), `"`)
	if v == "" {
		return "", &web.Problem{Status: http.StatusPreconditionFailed, Detail: "a write names the version it was made against in If-Match"}
	}
	return v, nil
}

// splitModels reads a models field: one model per line or comma.
func splitModels(s string) []string {
	var out []string
	for _, m := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}
