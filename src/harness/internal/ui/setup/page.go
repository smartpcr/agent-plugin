package setup

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// FormID is the setup form's element; a refused save redraws it out of band.
const FormID = "setup-form"

// page is the data of the setup page and its form. The key is never a field:
// a redrawn form leaves its input empty.
type page struct {
	Token, Headers string
	State          State
	Consent        bool
	Protocols      []string
	Provider       string
	BaseURL, Model string
	OOB            bool
	SharingHref    string
	Later          string
	Save           string
}

var views = template.Must(ui.Template("setup").Parse(
	`{{define "setup.page"}}<section class="setup" id="setup" aria-labelledby="setup-title" data-ready="{{if .State.Ready}}true{{else}}false{{end}}"{{if .State.Deferred}} data-deferred{{end}}>` +
		`<h1 id="setup-title">{{t "setup.title"}}</h1>` +
		`<p class="setup-state" id="setup-state">{{t "setup.none"}}</p>` +
		`<p class="setup-privacy" id="setup-privacy" data-consent="{{if .Consent}}on{{else}}off{{end}}">{{t "setup.privacy"}} <a id="setup-privacy-link" href="{{.SharingHref}}">{{t "setup.privacy.link"}}</a></p>` +
		`{{template "setup.form" .}}` +
		`<form class="setup-later" id="setup-later-form" hx-post="{{.Later}}" hx-headers="{{.Headers}}"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" class="k-button" data-variant="ghost" id="setup-later">{{t "setup.later"}}</button></form></section>{{end}}` +
		`{{define "setup.form"}}<form class="setup-form" id="setup-form" hx-post="{{.Save}}" hx-headers="{{.Headers}}"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`<input type="hidden" name="_token" value="{{.Token}}">` +
		`<label for="setup-provider">{{t "setup.provider"}}</label> <select id="setup-provider" name="provider">{{range .Protocols}}<option value="{{.}}"{{if eq . $.Provider}} selected{{end}}>{{.}}</option>{{end}}</select>` +
		`<label for="setup-key">{{t "setup.key"}}</label> <input type="password" id="setup-key" name="key" autocomplete="new-password" spellcheck="false" required aria-describedby="setup-key-help">` +
		`<p class="setup-help" id="setup-key-help">{{t "setup.key.help"}}</p>` +
		`<label for="setup-base-url">{{t "setup.base-url"}}</label> <input type="url" id="setup-base-url" name="baseURL" value="{{.BaseURL}}" spellcheck="false">` +
		`<label for="setup-model">{{t "setup.model"}}</label> <input type="text" id="setup-model" name="model" value="{{.Model}}" spellcheck="false" required>` +
		`<button type="submit" class="k-button" id="setup-save">{{t "setup.save"}}</button></form>{{end}}` +
		`{{define "setup.notice"}}<p class="notice" id="setup-notice" role="status">{{t "setup.notice"}} <a id="setup-notice-link" href="{{.}}">{{t "setup.notice.link"}}</a></p>{{end}}` +
		`{{define "setup.unchecked"}}<p class="notice" id="setup-notice" role="alert" data-state="unchecked">{{t "setup.unchecked"}} <a id="setup-notice-link" href="{{.}}">{{t "setup.notice.link"}}</a></p>{{end}}`))

var (
	pageView      = ui.Register[page]("setup.page", views)
	formView      = ui.Register[page]("setup.form", views)
	noticeView    = ui.Register[string]("setup.notice", views)
	uncheckedView = ui.Register[string]("setup.unchecked", views)
)

func (s *Service) page(ctx context.Context, env ui.Req, st State) page {
	h, _ := json.Marshal(map[string]string{web.HeaderToken: env.FormToken})
	p := page{Token: env.FormToken, Headers: string(h), State: st, Consent: s.consent(), Protocols: s.d.Protocols,
		SharingHref: SharingHref, Later: LaterPath, Save: CredentialPath}
	if len(p.Protocols) > 0 {
		p.Provider = p.Protocols[0]
	}
	return p
}

// show is the setup page; a ready product answers 303 to the root.
func (s *Service) show(rq *web.Request) web.Response {
	st, err := s.State(rq.Context())
	if err != nil {
		s.log("setup: readiness: %v", err)
	}
	if st.Ready {
		return web.Go("/")
	}
	return web.PageView(pageView, s.page(rq.Context(), rq.Env(), st), ui.Page{Title: rq.Env().T(msg.SetupTitle)})
}

// later holds "set up later" and opens the session view.
func (s *Service) later(*web.Request) web.Response {
	s.Defer()
	return web.Go("/")
}

// envAssignment matches an environment line such as OPENAI_API_KEY=sk-...
var envAssignment = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*=[^=]`)

// save stores the credential and adds its provider, then waits for its route
// to be served and opens the session view. A refusal answers 422 with the form
// redrawn (its key input empty) and stores nothing.
func (s *Service) save(rq *web.Request) web.Response {
	v, bad := web.FormAs[*credentialForm](rq)
	if bad != nil {
		return bad
	}
	c := Credential{Provider: strings.TrimSpace(v.Provider), Key: strings.TrimSpace(v.Key),
		BaseURL: strings.TrimSpace(v.BaseURL), Model: strings.TrimSpace(v.Model)}
	refuse := func(key msg.Key, args ...any) web.Response {
		st, _ := s.State(rq.Context())
		p := s.page(rq.Context(), rq.Env(), st)
		p.OOB = true
		if slices.Contains(p.Protocols, c.Provider) {
			p.Provider = c.Provider
		}
		p.BaseURL, p.Model = c.BaseURL, c.Model
		oob, err := formView.HTML(rq.Env(), p)
		if err != nil {
			oob = ui.SafeHTML{}
		}
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Key: key, Args: args, OOB: oob}
	}
	switch {
	case !slices.Contains(s.d.Protocols, c.Provider):
		return refuse(msg.SetupFailed, "not a provider protocol")
	case c.Key == "":
		return refuse(msg.SetupKeyEmpty)
	case envAssignment.MatchString(c.Key):
		return refuse(msg.SetupKeyEnv)
	case c.Model == "":
		return refuse(msg.SetupModelEmpty)
	case !s.consent():
		return refuse(msg.SetupNeedsConsent)
	case s.d.Save == nil:
		return refuse(msg.SetupFailed, "no credential store is running")
	}
	if err := s.d.Save(rq.Context(), c); err != nil {
		if r := (*Refusal)(nil); errors.As(err, &r) && r.Left != "" {
			s.log("setup: a %s provider was not added (%s) and its key is still stored at %s", c.Provider, r.Why, r.Left)
			return refuse(msg.SetupKeyLeft, r.Why, r.Left)
		}
		s.log("setup: a credential for %s was not stored: %s", c.Provider, safeReason(err))
		if errors.Is(err, ErrNoConsent) {
			return refuse(msg.SetupNeedsConsent)
		}
		return refuse(msg.SetupFailed, safeReason(err))
	}
	s.deferred.Store(false)
	if !s.settle(rq.Context()) {
		return web.Go(Path)
	}
	return web.Go("/")
}

// settle waits until a model is usable, at most Settle: the provider's route
// is served once the tree reloads.
func (s *Service) settle(ctx context.Context) bool {
	limit := s.d.Settle
	if limit <= 0 {
		limit = DefaultSettle
	}
	deadline := time.Now().Add(limit)
	for {
		if st, err := s.State(ctx); err == nil && st.Ready {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// safeReason is a refusal's own words; any other failure is named generically,
// so no store's error text reaches an answer.
func safeReason(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Why
	}
	return "the credential could not be stored"
}

func (s *Service) log(format string, args ...any) {
	if s.d.Log != nil {
		s.d.Log(format, args...)
	}
}

// Notice is the one notice every page carries while no model is usable: a link
// to setup. It draws nothing once a model is usable. A readiness that cannot be
// read is logged and drawn as a notice that says so, linking to setup; the
// answer never carries the error's text.
func (s *Service) Notice(ctx context.Context, rq ui.Req) (ui.SafeHTML, error) {
	st, err := s.State(ctx)
	if err != nil {
		s.log("setup: whether a model is usable cannot be read: %v", err)
		return uncheckedView.HTML(rq, Path)
	}
	if st.Ready {
		return ui.SafeHTML{}, nil
	}
	return noticeView.HTML(rq, Path)
}
