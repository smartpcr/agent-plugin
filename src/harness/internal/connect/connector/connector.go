// Package connector is the contract every connector shares (DH-D-CONNECT-9,
// C192): one account shape for the settings page and the command line, and
// the closed list of compiled-in registrants. A connector is a named set-up
// for one third-party service:
//   - hosted: a hosted MCP server with an OAuth account, from a preset;
//   - cliaccount: a vendor command-line tool and its account commands;
//   - skillset: a pinned skill directory, checked from a local archive.
//
// No plugin capability registers a connector in protocol version 1, so the
// registrants are these compiled-in packages and nothing is downloaded by
// loading one (DH-ADR-CONNECT-10).
package connector

import (
	"cmp"
	"context"
	"slices"
)

// Kind names a registrant.
type Kind string

const (
	Hosted     Kind = "hosted"
	CLIAccount Kind = "cliaccount"
	SkillSet   Kind = "skillset"
)

// Kinds is the closed list of compiled-in registrants.
func Kinds() []Kind { return []Kind{Hosted, CLIAccount, SkillSet} }

// Phase is the state of one connector's account.
type Phase string

const (
	Off       Phase = "off"
	Connected Phase = "connected"
	// NeedsAuthorization: a person must link or re-link the account.
	NeedsAuthorization Phase = "needs-authorization"
	// Failed: the last operation failed; Problem says why.
	Failed Phase = "failed"
)

// Action is what a person can do to an account in its phase.
type Action string

const (
	Link    Action = "link"
	Unlink  Action = "unlink"
	Install Action = "install"
	Verify  Action = "verify"
)

// AccountView is the phase of one connector's account and the actions that
// apply. It carries no secret.
type AccountView struct {
	Connector string
	Kind      Kind
	Phase     Phase
	// Problem is an error code, set when Phase is Failed.
	Problem string
	Actions []Action
}

// AccountSource is a registrant that has accounts.
type AccountSource interface {
	Accounts(ctx context.Context) []AccountView
}

// Accounts lists the accounts of every source in one call, ordered by
// connector name.
func Accounts(ctx context.Context, sources ...AccountSource) []AccountView {
	var out []AccountView
	for _, s := range sources {
		out = append(out, s.Accounts(ctx)...)
	}
	slices.SortStableFunc(out, func(a, b AccountView) int { return cmp.Compare(a.Connector, b.Connector) })
	return out
}
