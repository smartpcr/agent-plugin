package auth

import (
	"net/http"
	"os"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Name is the component's catalogue name.
const Name = "host.auth"

// Key is host.auth's service.
var Key = cordis.NewServiceKey[Service]("host.auth")

// The /auth/ prefix and its two actions. Both are Action routes of the host.web
// table: the listener's origin check runs before the cookie is read, and the
// pipeline's forgery check needs the peer's form token.
const (
	Prefix        = "/auth/"
	SignOutPath   = Prefix + "sign-out"
	RevokeAllPath = Prefix + "revoke-all"
)

// Component is host.auth: it opens the session table in the database under
// kv.DBKey, answers listen.Authenticate and listen.Exchange, registers the /auth/
// routes in the host.web table and provides the service under Key. Sign-ins are announced on standard error, the
// host's terminal. Unloading it ends every peer's context; the rows stay, so a
// restart signs nobody out.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	var a *Auth
	if _, err := ctx.Effect("session table", func() (cordis.Disposer, error) {
		var err error
		a, err = New(ctx.Lifetime(), db, Options{Config: cfg, Audience: l.Origin(), Secure: l.Secure(), Notice: os.Stderr})
		if err != nil {
			return nil, err
		}
		return a.Close, nil
	}); err != nil {
		return err
	}
	if _, err := listen.Authenticate.On(ctx, func(_ *cordis.Context, c *listen.Credentials) (listen.Peer, bool, error) {
		return a.Authenticate(c)
	}); err != nil {
		return err
	}
	if _, err := listen.Exchange.On(ctx, func(_ *cordis.Context, c *listen.Credentials) ([]*http.Cookie, bool, error) {
		return a.Exchange(c)
	}); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, a.Routes()...); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, Service(a))
	return err
}, cordis.WithInject(listen.Key.Name(), web.Key.Name(), kv.DBKey.Name()))

// Routes are the /auth/ actions: auth.sign-out ends this browser's session and
// expires its cookie, for every admitted peer; auth.revoke-all ends every session,
// for the owner only.
func (a *Auth) Routes() []web.Route {
	return []web.Route{
		{Name: "auth.sign-out", Method: http.MethodPost, Pattern: SignOutPath, Access: access.Admitted(), Kind: web.Action,
			Handle: func(rq *web.Request) web.Response {
				return a.ended(rq, a.SignOut(rq.Context(), rq.Peer().ID()))
			}},
		{Name: "auth.revoke-all", Method: http.MethodPost, Pattern: RevokeAllPath, Access: access.Owner(), Kind: web.Action,
			Handle: func(rq *web.Request) web.Response { return a.ended(rq, a.RevokeAll(rq.Context())) }},
	}
}

// ended answers a sign-out or revoke-all: 204 expiring the caller's cookie, or 500.
func (a *Auth) ended(rq *web.Request, err error) web.Response {
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.NoContent(&http.Cookie{Name: a.cookieFor(rq.Principal()), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: a.opts.Secure})
}
