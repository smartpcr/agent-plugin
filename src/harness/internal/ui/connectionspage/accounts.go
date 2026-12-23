package connectionspage

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The account routes; {name} is a configured server with an OAuth account.
const (
	LinkPattern   = "/connections/{name}/authorize"
	UnlinkPattern = "/connections/{name}/sign-out"
)

// Topic and Key are the live interest the section's tab watches.
const (
	Topic = "settings.connections"
	Key   = "live"
)

// Accounts links and unlinks OAuth accounts (*mcp.Accounts).
type Accounts interface {
	// Link starts a link of server's account and returns the page a person
	// opens to authorize it.
	Link(ctx context.Context, server string) (string, error)
	Unlink(ctx context.Context, server string) error
	Accounts(ctx context.Context) []oauth.Account
}

// Deps is what the account rows and routes read; Accounts is nil while no
// account service is mounted.
type Deps struct {
	Accounts   Accounts
	Connectors func(context.Context) []connector.AccountView
	Audit      func(format string, args ...any)
}

// Account is a server's account row.
type Account struct {
	Server, Phase, Problem string
	Label                  msg.Key
	// Link is the link button's text, "" when the account cannot be linked now.
	Link   msg.Key
	Unlink bool
	// Path is the prefix of the account's routes.
	Path, Token string
}

// Answer is the slot an account action answers into.
type Answer struct {
	Server string
	// Outcome is "authorize", "unlinked" or "failed"; "" is an empty slot.
	Outcome string
	// URL is the authorization page; Problem is an error code.
	URL, Problem string
	OOB          bool
}

type acted struct {
	Answer Answer
	Live   Data
}

func row(a oauth.Account, token string) *Account {
	r := &Account{Server: a.Server, Phase: string(a.Phase), Problem: a.Problem,
		Path: "/connections/" + url.PathEscape(a.Server), Token: token}
	switch a.Phase {
	case oauth.Unlinked:
		r.Label, r.Link = msg.SettingsConnectionsAcctUnlinked, msg.SettingsConnectionsAcctLink
	case oauth.Linking:
		// The link may be started again, and unlinking ends the open attempt.
		r.Label, r.Link, r.Unlink = msg.SettingsConnectionsAcctLinking, msg.SettingsConnectionsAcctLink, true
	case oauth.Linked:
		r.Label, r.Link, r.Unlink = msg.SettingsConnectionsAcctLinked, msg.SettingsConnectionsAcctRelink, true
	case oauth.Expired:
		r.Label, r.Link, r.Unlink = msg.SettingsConnectionsAcctExpired, msg.SettingsConnectionsAcctRelink, true
	default:
		r.Label, r.Unlink = msg.SettingsConnectionsAcctUnavail, true
	}
	return r
}

// Fill adds the accounts and connectors of d to c. An account whose server is
// not among c.Servers gets a row of its own.
func (d Deps) Fill(ctx context.Context, env ui.Req, c Data) Data {
	c.Accounts, c.MCPOff = true, false
	accounts := slices.SortedFunc(slices.Values(d.Accounts.Accounts(ctx)), func(a, b oauth.Account) int { return cmp.Compare(a.Server, b.Server) })
	for _, a := range accounts {
		i := slices.IndexFunc(c.Servers, func(s Server) bool { return s.Name == a.Server })
		if i < 0 {
			c.Servers = append(c.Servers, Server{Name: a.Server})
			i = len(c.Servers) - 1
		}
		c.Servers[i].Account = row(a, env.FormToken)
		c.Pending = append(c.Pending, Answer{Server: a.Server})
	}
	if d.Connectors != nil {
		c.Connectors = d.Connectors(ctx)
	}
	return c
}

// Model builds the section's data for env.
type Model func(ctx context.Context, env ui.Req) Data

type tokenForm struct{}

// Routes are the account actions over deps, which is read on each request;
// model redraws the servers beside the answer. They are the owner's, whatever
// an access policy allows, and carry the form token.
func Routes(deps func() Deps, model Model) []web.Route {
	route := func(name, pattern, verb string, act func(context.Context, Accounts, string) (Answer, error)) web.Route {
		return web.Route{Name: name, Method: http.MethodPost, Pattern: pattern, Kind: web.Action, Access: access.On(access.Opaque("name")), Form: &tokenForm{},
			Handle: func(rq *web.Request) web.Response {
				if !rq.Principal().IsOwner() {
					return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "accounts are the owner's"}
				}
				d, server := deps(), rq.Param("name")
				if d.Accounts == nil || !slices.ContainsFunc(d.Accounts.Accounts(rq.Context()), func(a oauth.Account) bool { return a.Server == server }) {
					return &web.Problem{Status: http.StatusNotFound, Detail: "no server of this name has an account"}
				}
				ans, err := act(rq.Context(), d.Accounts, server)
				ans.Server = server
				if err != nil {
					// The error text can quote the authorization server; its code cannot.
					ans = Answer{Server: server, Outcome: "failed", Problem: cmp.Or(string(herr.Kind(err)), "mcp/account-failed")}
				}
				if d.Audit != nil {
					d.Audit("connections: %s %s account of %q: %s %s", rq.Principal().ID, verb, server, ans.Outcome, ans.Problem)
				}
				live := model(rq.Context(), rq.Env())
				live.OOB = true
				return web.View(actedView, acted{Answer: ans, Live: live})
			}}
	}
	return []web.Route{
		route("connections.authorize", LinkPattern, "link", func(ctx context.Context, a Accounts, server string) (Answer, error) {
			u, err := a.Link(ctx, server)
			return Answer{Outcome: "authorize", URL: u}, err
		}),
		route("connections.sign-out", UnlinkPattern, "unlink", func(ctx context.Context, a Accounts, server string) (Answer, error) {
			return Answer{Outcome: "unlinked"}, a.Unlink(ctx, server)
		}),
	}
}

// Source is the section's live interest: every interval the servers, their
// accounts and the connectors are compared with what the tab shows and redrawn
// when they changed. The web providers are not: a redraw would undo a choice
// being made. Once an account no longer waits for its authorization, the link
// in its answer slot is spent and the slot is emptied.
func Source(interval time.Duration, model Model) stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				go follow(sub, interval, model)
			}
			return nil
		}}
}

func follow(sub stream.Subscription, interval time.Duration, model Model) {
	ctx := sub.Context()
	t := time.NewTicker(interval)
	defer t.Stop()
	var last Data
	for drawn := false; ; drawn = true {
		all := model(ctx, sub.Env())
		if ctx.Err() != nil {
			return
		}
		m := Data{OOB: true, MCPOff: all.MCPOff, Servers: all.Servers, Accounts: all.Accounts, Connectors: all.Connectors}
		if !drawn || !reflect.DeepEqual(last, m) {
			sub.Replace("#connections-mcp", func() (ui.SafeHTML, error) { return mcpView.HTML(sub.Env(), m) })
			if m.Accounts {
				sub.Replace("#connections-connectors", func() (ui.SafeHTML, error) { return connectorsView.HTML(sub.Env(), m) })
			}
			for _, server := range spent(last, m) {
				sub.Replace("#account-"+server+"-answer", func() (ui.SafeHTML, error) {
					return answerView.HTML(sub.Env(), Answer{Server: server, OOB: true})
				})
			}
		}
		last = m
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// spent are the servers whose account waited for its authorization in was and
// does not in now, or became linked without the wait being seen.
func spent(was, now Data) []string {
	before := map[string]string{}
	for _, s := range was.Servers {
		if s.Account != nil {
			before[s.Name] = s.Account.Phase
		}
	}
	var out []string
	for _, s := range now.Servers {
		if s.Account == nil || before[s.Name] == "" {
			continue
		}
		linking, linked := string(oauth.Linking), string(oauth.Linked)
		if p := s.Account.Phase; p != before[s.Name] && (before[s.Name] == linking || p == linked) {
			out = append(out, s.Name)
		}
	}
	return out
}
