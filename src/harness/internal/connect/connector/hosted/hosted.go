// Package hosted is the hosted-service connector (DH-D-CONNECT-9): one
// configuration row per instance turns a preset, or an explicit URL, into an
// MCP server entry whose account is linked with OAuth (package mcp/oauth) and
// one sentence that names it in the prompt.
package hosted

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonBadConfig: a row names an unknown preset, no URL, or a bad name.
const ReasonBadConfig herr.Reason = "connector/bad-config"

// Config is one connector.<name> row.
type Config struct {
	// Preset is "linear", "notion" or empty; URL and DisplayName override it.
	Preset      string `json:"preset,omitempty"`
	URL         string `json:"url,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	// Disclosure is how the server's tools load: "summary" (on demand) by
	// default.
	Disclosure string `json:"disclosure,omitempty"`
	// Credential is the grant's base reference, a secret:// reference; empty is
	// secret://mcp/<name>.
	Credential string `json:"credential,omitempty"`
	ClientID   string `json:"clientId,omitempty"`
	// Issuer is the authorization server; empty is the URL's origin.
	Issuer string `json:"issuer,omitempty"`
	// Disabled turns the connector off; unset, it is off under --safe like
	// every server of the fleet.
	Disabled *bool `json:"disabled,omitempty"`
}

// Preset is the embedded data of one hosted service.
type Preset struct {
	URL, DisplayName string
}

// Presets are the services that ship with the binary.
var Presets = map[string]Preset{
	"linear": {URL: "https://mcp.linear.app/mcp", DisplayName: "Linear"},
	"notion": {URL: "https://mcp.notion.com/mcp", DisplayName: "Notion"},
}

// Entry is what one row registers.
type Entry struct {
	Name, DisplayName, URL, Disclosure string
	OAuth                              oauth.Server
	// Sentence names the service in the prompt.
	Sentence string
}

var name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Resolve checks the row of connector n and returns its entry.
func Resolve(n string, c Config) (Entry, error) {
	if !name.MatchString(n) {
		return Entry{}, herr.Newf(ReasonBadConfig, "connector name %q is not lower-case letters, digits and -", n)
	}
	e := Entry{Name: n, URL: c.URL, DisplayName: c.DisplayName, Disclosure: c.Disclosure}
	if c.Preset != "" {
		p, ok := Presets[c.Preset]
		if !ok {
			return Entry{}, herr.Newf(ReasonBadConfig, "connector %s: unknown preset %q", n, c.Preset)
		}
		e.URL, e.DisplayName = cmp.Or(e.URL, p.URL), cmp.Or(e.DisplayName, p.DisplayName)
	}
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Entry{}, herr.Newf(ReasonBadConfig, "connector %s: url %q is not an https URL", n, e.URL)
	}
	e.DisplayName, e.Disclosure = cmp.Or(e.DisplayName, n), cmp.Or(e.Disclosure, "summary")
	if e.Disclosure != "summary" && e.Disclosure != "full" {
		return Entry{}, herr.Newf(ReasonBadConfig, "connector %s: disclosure %q is not summary or full", n, e.Disclosure)
	}
	ref := c.Credential
	if ref == "" {
		ref = "secret://mcp/" + n
	}
	cred, err := secret.Parse(ref)
	if err != nil {
		return Entry{}, herr.Newf(ReasonBadConfig, "connector %s: credential %q: %v", n, c.Credential, err)
	}
	e.OAuth = oauth.Server{Name: n, Issuer: cmp.Or(c.Issuer, u.Scheme+"://"+u.Host), Resource: e.URL,
		ClientID: cmp.Or(c.ClientID, "dsh"), Credential: cred}
	e.Sentence = fmt.Sprintf("%s is connected as the MCP server %q; its tools are named mcp__%s__<tool>.", e.DisplayName, n, n)
	return e, nil
}

// Accounts is the account source of the hosted connectors whose grants m
// holds.
type Accounts struct{ M *oauth.Manager }

// Accounts maps each OAuth account to the connector shape.
func (s Accounts) Accounts(ctx context.Context) []connector.AccountView {
	return Views(s.M.Accounts(ctx))
}

// Views are accounts as connector accounts.
func Views(accounts []oauth.Account) []connector.AccountView {
	var out []connector.AccountView
	for _, a := range accounts {
		v := connector.AccountView{Connector: a.Server, Kind: connector.Hosted}
		switch a.Phase {
		case oauth.Linked:
			v.Phase, v.Actions = connector.Connected, []connector.Action{connector.Link, connector.Unlink}
		case oauth.Expired:
			v.Phase, v.Actions = connector.NeedsAuthorization, []connector.Action{connector.Link, connector.Unlink}
		case oauth.Unavailable:
			v.Phase, v.Problem, v.Actions = connector.Failed, a.Problem, []connector.Action{connector.Unlink}
		default:
			v.Phase, v.Actions = connector.NeedsAuthorization, []connector.Action{connector.Link}
		}
		out = append(out, v)
	}
	return out
}
