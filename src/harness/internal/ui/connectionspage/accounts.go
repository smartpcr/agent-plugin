package connectionspage

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sync/atomic"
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

// The account routes, whose {name} is a configured server with an OAuth
// account, and the skill-set routes, whose {name} is a registered skill set.
const (
	LinkPattern    = "/connections/{name}/authorize"
	UnlinkPattern  = "/connections/{name}/sign-out"
	InstallPattern = "/connectors/{name}/install"
	VerifyPattern  = "/connectors/{name}/verify"
)

// SetsEvery is how often a watching tab reads the skill sets again: each read
// hashes every installed file, so they are not read on each interval. An action
// of this page makes the next interval read them, see Deps.Acted.
const SetsEvery = 10 * time.Second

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
	// SignOut forgets server's grant and says what became of its revocation. The
	// error is that of the local deletion.
	SignOut(ctx context.Context, server string) (oauth.Revocation, error)
	// Accounts is called on every interval of every watching tab, so it must
	// not read the saved grants each time (oauth.GrantsEvery).
	Accounts(ctx context.Context) []oauth.Account
}

// SkillSets are the skill-set connectors and what a person can do to one.
type SkillSets interface {
	connector.AccountSource
	// Do installs or verifies the registered set name.
	Do(ctx context.Context, name string, action connector.Action) error
}

// Deps is what the servers' and connectors' parts of the section and their
// routes read.
type Deps struct {
	// Servers are the configured MCP servers; MCPOff is set while no MCP
	// service is mounted.
	Servers []Server
	MCPOff  bool
	// Accounts is nil while no account service is mounted.
	Accounts Accounts
	// Hosted picks the hosted connectors' accounts out of what Accounts
	// answered, so one answer draws both; nil when none is.
	Hosted func([]oauth.Account) []connector.AccountView
	// Connectors are the other mounted sources that answer from memory;
	// SkillSets, nil while not mounted, reads the disk.
	Connectors []connector.AccountSource
	SkillSets  SkillSets
	// Acted counts the finished actions of Routes, failed ones included. Routes
	// and Source share it, so that a watching tab reads the skill sets again
	// after an action and does not redraw them as they were before it. Without
	// it a tab reads them only every SetsEvery.
	Acted *atomic.Uint64
	Audit func(format string, args ...any)
}

func (d Deps) acted() uint64 {
	if d.Acted == nil {
		return 0
	}
	return d.Acted.Load()
}

// Account is a server's account row.
type Account struct {
	Server, Phase, Problem string
	Label                  msg.Key
	// Link is the link button's text, "" when the account cannot be linked now.
	Link   msg.Key
	Unlink bool
	// Slot is the prefix of the account's answer slot.
	Slot string
	// Path is the prefix of the account's routes.
	Path, Token string
}

// Connector is a connector's row.
type Connector struct {
	connector.AccountView
	// Buttons are the actions this page can run; Elsewhere are those the
	// connector offers and only its own command-line tool runs.
	Buttons   []Button
	Elsewhere []msg.Key
	// Slot is the prefix of the row's own answer slot; a hosted connector has
	// none, since its buttons answer into its server's account row.
	Slot string
}

// Button posts to Path and shows the answer in the slot Slot.
type Button struct {
	Action     connector.Action
	Label      msg.Key
	Path, Slot string
}

// Answer is the slot an account or connector action answers into.
type Answer struct {
	// Slot is the prefix of the slot's element id; Server names the server or
	// the skill set.
	Slot, Server string
	// Outcome is "authorize", "unlinked", "installed", "verified" or "failed".
	Outcome string
	// URL is the authorization page; Problem is an error code.
	URL, Problem string
	// Revocation is what became of the revocation of an "unlinked" account.
	Revocation oauth.Revocation
}

type acted struct {
	Answer Answer
	Live   Data
}

func row(a oauth.Account, token string) *Account {
	r := &Account{Server: a.Server, Phase: string(a.Phase), Problem: a.Problem, Slot: accountSlot(a.Server),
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

func accountSlot(server string) string { return "account-" + server }
func setSlot(name string) string       { return "connector-" + name }

var actionLabels = map[connector.Action]msg.Key{connector.Link: msg.SettingsConnectionsAcctLink, connector.Unlink: msg.SettingsConnectionsAcctUnlink,
	connector.Install: msg.SettingsConnectionsSetInstall, connector.Verify: msg.SettingsConnectionsSetVerify}

// connectorRow draws v's actions as given: a hosted connector's run through
// the account routes of its server, a skill set's through its own routes.
func connectorRow(v connector.AccountView) Connector {
	name := url.PathEscape(v.Connector)
	path := map[connector.Kind]map[connector.Action]string{
		connector.Hosted:   {connector.Link: "/connections/" + name + "/authorize", connector.Unlink: "/connections/" + name + "/sign-out"},
		connector.SkillSet: {connector.Install: "/connectors/" + name + "/install", connector.Verify: "/connectors/" + name + "/verify"},
	}[v.Kind]
	c, slot := Connector{AccountView: v}, setSlot(v.Connector)
	switch v.Kind {
	case connector.Hosted:
		slot = accountSlot(v.Connector)
	case connector.SkillSet:
		c.Slot = slot
	}
	for _, a := range v.Actions {
		if p := path[a]; p != "" {
			c.Buttons = append(c.Buttons, Button{Action: a, Label: actionLabels[a], Path: p, Slot: slot})
		} else if l := actionLabels[a]; l != "" {
			c.Elsewhere = append(c.Elsewhere, l)
		}
	}
	return c
}

// Live is the part of the section a stream frame redraws: the servers, their
// accounts and the connectors. An account whose server is not among d.Servers
// gets a row of its own. It verifies the skill sets.
func (d Deps) Live(ctx context.Context, env ui.Req) Data {
	return d.live(ctx, env, d.sets(ctx))
}

func (d Deps) sets(ctx context.Context) []connector.AccountView {
	if d.SkillSets == nil {
		return nil
	}
	return d.SkillSets.Accounts(ctx)
}

func (d Deps) live(ctx context.Context, env ui.Req, sets []connector.AccountView) Data {
	c := Data{Token: env.FormToken, MCPOff: d.MCPOff && d.Accounts == nil, Servers: slices.Clone(d.Servers),
		ShowConnectors: d.Accounts != nil || len(d.Connectors) > 0 || d.SkillSets != nil}
	var hosted []connector.AccountView
	if d.Accounts != nil {
		accounts := slices.SortedFunc(slices.Values(d.Accounts.Accounts(ctx)), func(a, b oauth.Account) int { return cmp.Compare(a.Server, b.Server) })
		for _, a := range accounts {
			i := slices.IndexFunc(c.Servers, func(s Server) bool { return s.Name == a.Server })
			if i < 0 {
				c.Servers = append(c.Servers, Server{Name: a.Server})
				i = len(c.Servers) - 1
			}
			c.Servers[i].Account = row(a, env.FormToken)
		}
		if d.Hosted != nil {
			hosted = d.Hosted(accounts)
		}
	}
	for _, v := range connector.Accounts(ctx, append(slices.Clone(d.Connectors), read(hosted), read(sets))...) {
		c.Connectors = append(c.Connectors, connectorRow(v))
	}
	return c
}

// read is a list of accounts already read, as a source.
type read []connector.AccountView

func (r read) Accounts(context.Context) []connector.AccountView { return r }

type tokenForm struct{}

// action is one owner's action on the server or skill set of a route's {name}.
type action struct {
	name, pattern, verb, slot string
	known                     func(context.Context, Deps, string) bool
	run                       func(context.Context, Deps, string) (Answer, error)
}

// Routes are the account and skill-set actions over deps, which is read on
// each request; the servers and connectors are redrawn beside the answer. They
// are the owner's, whatever an access policy allows, and carry the form token.
func Routes(deps func() Deps) []web.Route {
	account := func(ctx context.Context, d Deps, server string) bool {
		return d.Accounts != nil && slices.ContainsFunc(d.Accounts.Accounts(ctx), func(a oauth.Account) bool { return a.Server == server })
	}
	set := func(ctx context.Context, d Deps, name string) bool {
		return slices.ContainsFunc(d.sets(ctx), func(v connector.AccountView) bool { return v.Connector == name })
	}
	do := func(a connector.Action, outcome string) func(context.Context, Deps, string) (Answer, error) {
		return func(ctx context.Context, d Deps, name string) (Answer, error) {
			return Answer{Outcome: outcome}, d.SkillSets.Do(ctx, name, a)
		}
	}
	var out []web.Route
	for _, a := range []action{
		{"connections.authorize", LinkPattern, "link account of", accountSlot(""), account, func(ctx context.Context, d Deps, server string) (Answer, error) {
			u, err := d.Accounts.Link(ctx, server)
			return Answer{Outcome: "authorize", URL: u}, err
		}},
		{"connections.sign-out", UnlinkPattern, "unlink account of", accountSlot(""), account, func(ctx context.Context, d Deps, server string) (Answer, error) {
			rev, err := d.Accounts.SignOut(ctx, server)
			return Answer{Outcome: "unlinked", Revocation: rev}, err
		}},
		{"connectors.install", InstallPattern, "install skill set", setSlot(""), set, do(connector.Install, "installed")},
		{"connectors.verify", VerifyPattern, "verify skill set", setSlot(""), set, do(connector.Verify, "verified")},
	} {
		out = append(out, web.Route{Name: a.name, Method: http.MethodPost, Pattern: a.pattern, Kind: web.Action, Access: access.On(access.Opaque("name")), Form: &tokenForm{},
			Handle: func(rq *web.Request) web.Response { return a.handle(rq, deps()) }})
	}
	return out
}

func (a action) handle(rq *web.Request, d Deps) web.Response {
	if !rq.Principal().IsOwner() {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "accounts and connectors are the owner's"}
	}
	name := rq.Param("name")
	if !a.known(rq.Context(), d, name) {
		return &web.Problem{Status: http.StatusNotFound, Detail: "no account or skill set of this name"}
	}
	ans, err := a.run(rq.Context(), d, name)
	if d.Acted != nil {
		d.Acted.Add(1)
	}
	if err != nil {
		// The error text can quote the authorization server; its code cannot.
		ans = Answer{Outcome: "failed", Problem: cmp.Or(string(herr.Kind(err)), "connections/action-failed")}
	}
	ans.Slot, ans.Server = a.slot+name, name
	if d.Audit != nil {
		d.Audit("connections: %s %s %q: %s %s", rq.Principal().ID, a.verb, name, ans.Outcome, ans.Problem)
	}
	live := d.Live(rq.Context(), rq.Env())
	live.OOB = true
	return web.View(actedView, acted{Answer: ans, Live: live})
}

// Source is the section's live interest: every interval the servers, their
// accounts and the connectors are compared with what the tab shows and redrawn
// when they changed. The web providers are not: a redraw would undo a choice
// being made. The skill sets are read again every SetsEvery and after each action
// of Routes, the saved grants every oauth.GrantsEvery and after each change of
// an account. A row that appears brings its answer slot. Once an
// account no longer waits for its authorization, the link in its slot is spent
// and is taken away; any other answer in the slot stays, such as the reason an
// unlink failed.
func Source(interval time.Duration, deps func() Deps) stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				go follow(sub, interval, deps)
			}
			return nil
		}}
}

func follow(sub stream.Subscription, interval time.Duration, deps func() Deps) {
	ctx := sub.Context()
	t := time.NewTicker(interval)
	defer t.Stop()
	var last Data
	var sets []connector.AccountView
	var setsRead time.Time
	var setsActed uint64
	for drawn := false; ; drawn = true {
		d := deps()
		if d.SkillSets == nil {
			sets, setsRead = nil, time.Time{}
		} else if acted := d.acted(); setsRead.IsZero() || acted != setsActed || time.Since(setsRead) >= SetsEvery {
			// acted was counted before the read, so an action that ends during
			// the read makes the next interval read again.
			sets, setsRead, setsActed = d.sets(ctx), time.Now(), acted
		}
		m := d.live(ctx, sub.Env(), sets)
		if ctx.Err() != nil {
			return
		}
		m.OOB = true
		if !drawn || !reflect.DeepEqual(last, m) {
			sub.Replace("#connections-mcp", func() (ui.SafeHTML, error) { return mcpView.HTML(sub.Env(), m) })
			sub.Replace("#connections-connectors", func() (ui.SafeHTML, error) { return connectorsView.HTML(sub.Env(), m) })
			for _, server := range spent(last, m) {
				sub.Replace("#account-"+server+"-authorize", func() (ui.SafeHTML, error) { return spentView.HTML(sub.Env(), server) })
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
