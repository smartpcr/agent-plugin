//go:build testhook

package builtin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// TestShareName is the catalogue name of the testhook share: until area X2's
// live share registers the first real policy (api.md DH-D-API-10), it is the
// non-owner path a built-binary test drives. It registers a Grants policy for
// principal kind TestShareKind and two routes on the session, whose actions
// no role grants (so the owner's only): POST
// /testkit/share/{sid} binds the reader role on session sid to the guest and
// answers a guest session cookie (auth.Issue), and DELETE revokes the binding,
// which invalidates the guest so its open streams re-check. No release build
// carries the tag.
const TestShareName = "host.testkit-share"

// TestShareKind is the guest's principal kind; TestShareGuest its id.
const (
	TestShareKind  = "share"
	TestShareGuest = "testkit-guest"
)

// TestShareCookie is the grant's answer: the guest's session cookie.
type TestShareCookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var testShare = cordis.Define(TestShareName, func(ctx *cordis.Context, _ struct{}) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	signIn, err := auth.Key.Get(ctx)
	if err != nil {
		return err
	}
	grants := access.NewGrants(acc)
	if err := acc.RegisterPolicy(ctx, TestShareKind, grants); err != nil {
		return err
	}
	guest := access.Principal{Kind: TestShareKind, ID: TestShareGuest}
	session := func(rq *web.Request) access.Resource {
		return access.Resource{Kind: access.ResourceSession, ID: rq.Session("sid")}
	}
	grant := func(rq *web.Request) web.Response {
		reader, _ := access.SessionRole("reader")
		if err := grants.Grant(guest, access.Binding{Role: reader, Resource: session(rq)}); err != nil {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: err.Error()}
		}
		c, err := signIn.Issue(rq.Context(), guest, time.Hour)
		if err != nil {
			return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
		}
		b, _ := json.Marshal(TestShareCookie{Name: c.Name, Value: c.Value})
		return web.Bytes("application/json", bytes.NewBuffer(b), web.CacheControl("no-store"))
	}
	revoke := func(rq *web.Request) web.Response {
		grants.Revoke(guest, session(rq))
		return web.NoContent()
	}
	// The share actions belong to no role, so only the owner holds them.
	onSession := access.On(access.Session("sid"))
	_, err = routes.Handle(ctx,
		web.Route{Name: "testkit-share.grant", Method: http.MethodPost, Pattern: "/testkit/share/{sid}", Kind: web.Action, Access: onSession, Handle: grant},
		web.Route{Name: "testkit-share.revoke", Method: http.MethodDelete, Pattern: "/testkit/share/{sid}", Kind: web.Action, Access: onSession, Handle: revoke})
	return err
}, cordis.WithInject(web.Key.Name(), access.Key.Name(), auth.Key.Name()))

func init() {
	extra = append(extra, catalog.Item{Name: TestShareName, Component: testShare})
}
