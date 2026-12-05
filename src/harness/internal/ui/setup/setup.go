// Package setup is ui.setup (docs/harness/areas/app-web.md §6.1, DH-D-WEBAPP-3,
// DH-ADR-WEBAPP-3): the first run of the web product. It says whether a model
// can be called now and, while none can, collects one provider and its API key.
//
// Readiness is computed on every call, never remembered: a model is usable when
// a route serving it is registered and the credential its route names resolves.
// "Set up later" lasts for the component's fiber only, so the next host process
// asks again. While no model is usable every page carries one notice with a link
// to the setup page (shell.notices), and the shell's root route sends a browser
// to /setup while the product is neither ready nor deferred.
package setup

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Name is the catalogue name of Component.
const Name = "ui.setup"

// NoticeOrder places the setup notice in shell.notices: ahead of the product
// status, and by order rather than load sequence, so the page is stable.
const NoticeOrder = 10

// Key is the product's readiness; the root route reads it.
var Key = cordis.NewServiceKey[Readiness]("ui.setup")

// The setup routes (app-web.md §6.2).
const (
	Path           = "/setup"
	CredentialPath = "/setup/credential"
	LaterPath      = "/setup/later"
	// SharingHref is the settings section that switches model requests on.
	SharingHref = "/settings?section=sharing"
)

// State is whether a model can be called now. Usable names each such model as
// "route/model"; Deferred is set while the owner chose "set up later" in this
// host process.
type State struct {
	Ready, Deferred bool
	Usable          []string
}

// Open reports whether the product shows its session view: a model is usable
// or setup was deferred.
func (s State) Open() bool { return s.Ready || s.Deferred }

// Readiness says whether a model can be called. State is computed on each call;
// Defer holds in memory until the fiber that provides it ends or a credential is
// saved.
type Readiness interface {
	State(ctx context.Context) (State, error)
	Defer()
}

// Config is ui.setup's configuration. Enabled, true by default, is off for a
// deployment provisioned by configuration: no route, notice or redirect.
type Config struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// On reports whether setup is enabled.
func (c Config) On() bool { return c.Enabled == nil || *c.Enabled }

// Route is one served model route as readiness reads it: its id, the models it
// can call now, and the secret reference its credential resolves from ("" when
// it names none: a client route arrives authenticated, DH-ADR-41).
type Route struct {
	ID     string
	Models []string
	Key    string
}

// Usable are the models of routes whose credential resolves, as "route/model",
// in route order. configured reports whether a secret reference resolves.
func Usable(routes []Route, configured func(ref string) bool) []string {
	var out []string
	for _, r := range routes {
		if r.Key != "" && (configured == nil || !configured(r.Key)) {
			continue
		}
		for _, m := range r.Models {
			out = append(out, r.ID+"/"+m)
		}
	}
	return out
}

// Credential is what the setup form saves: a provider protocol, its API key,
// an optional base address and the model to call.
type Credential struct {
	Provider, Key, BaseURL, Model string
}

// Refusal is a save refused with a reason the person can act on. Its text never
// carries the key. Left is the reference of a key the refused save stored and
// could not remove again; empty when the save stored nothing.
type Refusal struct{ Why, Left string }

func (r *Refusal) Error() string { return r.Why }

// ErrNoConsent is a save refused because model requests are off: nothing leaves
// the machine until the person turns them on (DH-ADR-9).
var ErrNoConsent = errors.New("setup: model requests are off")

// Deps are what the service reads and writes, looked up on each call.
type Deps struct {
	// Routes are the served model routes; nil reads as none.
	Routes func(ctx context.Context) ([]Route, error)
	// Configured reports whether a secret reference resolves.
	Configured func(ctx context.Context, ref string) bool
	// Consent reports whether model requests are switched on; nil is off.
	Consent func() bool
	// Protocols are the provider protocols the form offers.
	Protocols []string
	// Save stores the credential and adds its provider; on any failure it
	// stores nothing.
	Save func(ctx context.Context, c Credential) error
	// Settle bounds how long a save waits for the new route to be served
	// before it answers; zero is DefaultSettle.
	Settle time.Duration
	// Log reports a refused save (never with the key); nil drops it.
	Log func(format string, args ...any)
}

// DefaultSettle is how long a save waits for its provider's route to be served.
const DefaultSettle = 10 * time.Second

// Service is the readiness and the setup routes over Deps.
type Service struct {
	d        Deps
	deferred atomic.Bool
}

// New is the service over d.
func New(d Deps) *Service { return &Service{d: d} }

// State computes readiness now.
func (s *Service) State(ctx context.Context) (State, error) {
	st := State{Deferred: s.deferred.Load()}
	if s.d.Routes == nil {
		return st, nil
	}
	routes, err := s.d.Routes(ctx)
	if err != nil {
		return st, err
	}
	configured := func(ref string) bool { return s.d.Configured != nil && s.d.Configured(ctx, ref) }
	st.Usable = Usable(routes, configured)
	st.Ready = len(st.Usable) > 0
	return st, nil
}

// Defer holds "set up later" until the service is dropped or a credential is
// saved.
func (s *Service) Defer() { s.deferred.Store(true) }

func (s *Service) consent() bool { return s.d.Consent != nil && s.d.Consent() }

type credentialForm struct {
	Provider string `json:"provider" dsh:"min=1"`
	Key      string `json:"key,omitempty"`
	BaseURL  string `json:"baseURL,omitempty"`
	Model    string `json:"model,omitempty"`
}

// Routes are setup.show, setup.save and setup.later; each is the owner's.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Name: "setup.show", Method: http.MethodGet, Pattern: Path, Kind: web.Page, Access: access.Owner(), Handle: owner(s.show)},
		{Name: "setup.save", Method: http.MethodPost, Pattern: CredentialPath, Kind: web.Action, Access: access.Owner(), Form: &credentialForm{}, Handle: owner(s.save)},
		{Name: "setup.later", Method: http.MethodPost, Pattern: LaterPath, Kind: web.Action, Access: access.Owner(), Handle: owner(s.later)},
	}
}

func owner(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "setup is the owner's"}
		}
		return next(rq)
	}
}
