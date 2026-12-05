// Package settings is the settings half of C150's DH-D-API-7 (architecture.md
// §5.2, F15): a person reads the live settings and the credentials, and edits
// them with a version precondition (If-Match), so a write made against a stale
// version changes nothing and answers 409 settings/conflict carrying the current
// version. Settings are written through storage/settings (config.Service.Apply);
// credentials through the secret store, and no answer ever carries a stored
// secret: a credential is described by presence, source and masked preview.
// It imports no other route package (archtest rule 7).
package settings

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Layer is the one layer the routes edit: the user layer, which config.Service
// writes; the others are read through it.
const Layer = "user"

// Deps are the services the routes call, looked up per request.
type Deps struct {
	// Form is the live settings form; false answers 503.
	Form func() (*form.Service, bool)
	// Secrets is the secret store; false answers 503.
	Secrets func() (*secret.Store, bool)
	// Log reports a failure answered 500.
	Log func(format string, args ...any)
	// Audit records every edit of a setting these routes attempted (who, the
	// field, its value before and after, the outcome; a secret's values never
	// named); nil records none.
	Audit func(format string, args ...any)
	// Changed wakes the open forms after a write these routes applied; nil
	// leaves them to their next comparison.
	Changed func()
}

type (
	settingForm struct {
		ID   string `json:"id" dsh:"min=1"`
		Path string `json:"path" dsh:"min=1"`
		// Value is the field's JSON value, or with As "text" the text of a
		// string field (a plain text input), which may be empty.
		Value string `json:"value"`
		As    string `json:"as,omitempty" dsh:"enum=json|text"`
	}
	// clearForm names the field to reset in the body, or (a DELETE from the
	// page, whose htmx puts its fields in the URL) in the query.
	clearForm struct {
		ID   string `json:"id,omitempty"`
		Path string `json:"path,omitempty"`
	}
	credentialForm struct {
		Value string `json:"value" dsh:"min=1"`
	}
)

// Routes are the settings and credential routes over d.
func Routes(d Deps) []web.Route {
	h := handlers{d}
	layer := access.On(access.Opaque("layer"))
	name := access.On(access.Opaque("name"))
	return []web.Route{
		{Name: "settings.get", Method: http.MethodGet, Pattern: "/api/settings/{layer}", Kind: web.Fragment, Access: layer, Handle: h.owner(h.get)},
		{Name: "settings.put", Method: http.MethodPut, Pattern: "/api/settings/{layer}", Kind: web.Action, Access: layer, Form: &settingForm{}, Handle: h.owner(h.put)},
		{Name: "settings.clear", Method: http.MethodDelete, Pattern: "/api/settings/{layer}", Kind: web.Action, Access: layer, Form: &clearForm{}, Handle: h.owner(h.clear)},
		{Name: "credential.get", Method: http.MethodGet, Pattern: "/api/credentials/{name...}", Kind: web.Fragment, Access: name, Handle: h.owner(h.credential)},
		{Name: "credential.put", Method: http.MethodPut, Pattern: "/api/credentials/{name...}", Kind: web.Action, Access: name, Form: &credentialForm{}, Handle: h.owner(h.setCredential)},
		{Name: "credential.delete", Method: http.MethodDelete, Pattern: "/api/credentials/{name...}", Kind: web.Action, Access: name, Handle: h.owner(h.unsetCredential)},
	}
}

type handlers struct{ d Deps }

// Actor names rq's principal as an audit record does: its kind, and its id
// when it has one.
func Actor(rq *web.Request) string {
	p := rq.Principal()
	if p.ID != "" {
		return p.Kind + ":" + p.ID
	}
	return p.Kind
}

// owner keeps configuration and credentials to the owner whatever a registered
// access policy allows.
func (h handlers) owner(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "settings and credentials are the owner's"}
		}
		return next(rq)
	}
}

// LayerView is a settings layer as the routes answer it (SettingsLayer).
type LayerView struct {
	Layer   string       `json:"layer"`
	Version string       `json:"version"`
	Pending bool         `json:"pending,omitempty"`
	Entries []form.Entry `json:"entries"`
}

func (h handlers) form(rq *web.Request) (*form.Service, web.Response) {
	if rq.Param("layer") != Layer {
		return nil, &web.Problem{Status: http.StatusNotFound, Detail: "only the user layer is edited here"}
	}
	if h.d.Form != nil {
		if f, ok := h.d.Form(); ok && f != nil {
			return f, nil
		}
	}
	return nil, unavailable("the settings form is not running")
}

func (h handlers) get(rq *web.Request) web.Response {
	f, bad := h.form(rq)
	if bad != nil {
		return bad
	}
	desc, err := f.Describe()
	if err != nil {
		return h.fail(rq, err)
	}
	// The tab keeps the form current on its stream (live.go); a request with no
	// tab still gets its answer.
	_ = rq.Tab().Watch(Topic, Layer)
	return answerJSON(LayerView{Layer: Layer, Version: desc.Revision, Pending: desc.Pending, Entries: desc.Entries})
}

func (h handlers) put(rq *web.Request) web.Response {
	v, bad := web.FormAs[*settingForm](rq)
	if bad != nil {
		return bad
	}
	value := json.RawMessage(v.Value)
	if v.As == "text" {
		value, _ = json.Marshal(v.Value)
	}
	if !json.Valid(value) {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: "value is not JSON"}
	}
	return h.apply(rq, v.ID, v.Path, value)
}

func (h handlers) clear(rq *web.Request) web.Response {
	v, bad := web.FormAs[*clearForm](rq)
	if bad != nil {
		return bad
	}
	id, path := v.ID, v.Path
	if id == "" && path == "" {
		u := rq.URL()
		q := u.Query()
		id, path = q.Get("id"), q.Get("path")
	}
	if id == "" || path == "" {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: "name the setting's id and path"}
	}
	return h.apply(rq, id, path, json.RawMessage("null"))
}

func (h handlers) apply(rq *web.Request, id, path string, value json.RawMessage) web.Response {
	f, bad := h.form(rq)
	if bad != nil {
		return bad
	}
	version, bad := ifMatch(rq)
	if bad != nil {
		return bad
	}
	var before form.Field
	if desc, err := f.Describe(); err == nil {
		before, _ = desc.Field(id, path)
	}
	res := f.Apply(rq.Context(), version, id, path, value)
	if h.d.Audit != nil {
		h.d.Audit("%s", form.Edit{By: Actor(rq), Channel: "web", ID: id, Path: path, Before: before.Value, After: value, Secret: before.Secret, Result: res}.Audit())
	}
	switch res.Status {
	case form.Applied:
		if h.d.Changed != nil {
			h.d.Changed()
		}
		return answerJSON(map[string]string{"layer": Layer, "version": res.Revision})
	case form.Stale:
		current := ""
		if desc, err := f.Describe(); err == nil {
			current = desc.Revision
		}
		return conflict(current)
	case form.Overridden:
		return &web.Problem{Status: http.StatusConflict, Detail: "the " + res.Layer + " layer overrides this setting"}
	case form.Failed:
		msgs := make([]string, 0, len(res.Issues))
		for _, i := range res.Issues {
			msgs = append(msgs, i.Error())
		}
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: strings.Join(msgs, "; ")}
	}
	return h.fail(rq, res.Err)
}

// CredentialView describes a credential without its value.
type CredentialView struct {
	Name       string `json:"name"`
	Configured bool   `json:"configured"`
	Source     string `json:"source,omitempty"`
	Protection string `json:"protection,omitempty"`
	Preview    string `json:"preview,omitempty"`
	Version    string `json:"version,omitempty"`
}

func (h handlers) secrets(rq *web.Request) (*secret.Store, secret.Ref, web.Response) {
	ref, err := secret.Parse(secret.Scheme + rq.Param("name"))
	if err != nil {
		return nil, secret.Ref{}, &web.Problem{Status: http.StatusNotFound, Detail: "not a credential name"}
	}
	if h.d.Secrets != nil {
		if s, ok := h.d.Secrets(); ok && s != nil {
			return s, ref, nil
		}
	}
	return nil, ref, unavailable("the secret store is not running")
}

func (h handlers) describe(rq *web.Request, s *secret.Store, ref secret.Ref) (CredentialView, web.Response) {
	info, err := s.Describe(rq.Context(), ref)
	if err != nil {
		return CredentialView{}, h.fail(rq, err)
	}
	return CredentialView{Name: rq.Param("name"), Configured: info.Configured, Source: info.Source,
		Protection: info.Protection, Preview: info.Preview, Version: info.Revision}, nil
}

func (h handlers) credential(rq *web.Request) web.Response {
	s, ref, bad := h.secrets(rq)
	if bad != nil {
		return bad
	}
	view, bad := h.describe(rq, s, ref)
	if bad != nil {
		return bad
	}
	return answerJSON(view)
}

func (h handlers) setCredential(rq *web.Request) web.Response {
	s, ref, bad := h.secrets(rq)
	if bad != nil {
		return bad
	}
	v, invalid := web.FormAs[*credentialForm](rq)
	if invalid != nil {
		return invalid
	}
	version, bad := ifMatch(rq)
	if bad != nil {
		return bad
	}
	if _, err := s.Set(rq.Context(), ref, secret.NewValue(v.Value), version); err != nil {
		if herr.Has(err, secret.ReasonStale) {
			view, bad := h.describe(rq, s, ref)
			if bad != nil {
				return bad
			}
			return conflict(view.Version)
		}
		return h.fail(rq, err)
	}
	view, bad := h.describe(rq, s, ref)
	if bad != nil {
		return bad
	}
	return answerJSON(view)
}

func (h handlers) unsetCredential(rq *web.Request) web.Response {
	s, ref, bad := h.secrets(rq)
	if bad != nil {
		return bad
	}
	version, bad := ifMatch(rq)
	if bad != nil {
		return bad
	}
	if err := s.UnsetIf(rq.Context(), ref, version); err != nil {
		if herr.Has(err, secret.ReasonStale) {
			view, bad := h.describe(rq, s, ref)
			if bad != nil {
				return bad
			}
			return conflict(view.Version)
		}
		return h.fail(rq, err)
	}
	return web.NoContent()
}

// ifMatch is the version a write is made against: If-Match, unquoted. A write
// without one is refused, so no write overwrites a change it never saw.
func ifMatch(rq *web.Request) (string, web.Response) {
	v := strings.Trim(strings.TrimSpace(rq.Header("If-Match")), `"`)
	if v == "" {
		return "", &web.Problem{Status: http.StatusPreconditionFailed, Detail: "a write names the version it was made against in If-Match"}
	}
	return v, nil
}

func conflict(current string) web.Response {
	return &web.Problem{Status: http.StatusConflict, Code: web.CodeSettingsConflict, Version: current,
		Detail: "changed since it was read; re-read and retry"}
}

func (h handlers) fail(rq *web.Request, err error) web.Response {
	switch {
	case herr.Has(err, config.ReasonStale):
		return conflict("")
	case herr.Has(err, secret.ReasonReadOnly):
		return &web.Problem{Status: http.StatusConflict, Detail: "no writable secret store is configured"}
	case herr.Has(err, secret.ReasonBusy):
		return unavailable("the secret store is busy")
	}
	if h.d.Log != nil {
		h.d.Log("routes/settings: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func unavailable(detail string) web.Response {
	return &web.Problem{Status: http.StatusServiceUnavailable, Detail: detail, RetryAfter: 1}
}

func answerJSON(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	// Not a ReadSeeker: http.ServeContent would judge the write's If-Match
	// against an answer with no ETag and refuse it 412.
	return web.Bytes("application/json", io.MultiReader(bytes.NewReader(b)), web.CacheControl("no-store"))
}
