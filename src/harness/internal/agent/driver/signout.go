package driver

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
)

// accountKind is the vocab.Credential kind of a vendor account sign-in.
const accountKind = "account"

// signedOut is the cancel a sign-out makes: the turn ends aborted{extension}
// (a credential policy stopped it) and parked input stays for the next wake.
var signedOut = agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep}

// CancelSignedOut cancels the running turn of every live agent of reg whose
// request header in force names the account credential ref (DH-T-LLM-14). It
// reads the header each session has logged, not a provider's state, so it
// holds with the vendor provider unloaded or its route replaced, and a tool
// call running in the turn is cancelled with it. Each agent keeps its inbox.
// It returns the agents it cancelled.
func CancelSignedOut(reg agent.Registry, ref string) []agent.Ref {
	var out []agent.Ref
	for _, a := range reg.List() {
		s := a.Session()
		if s == nil {
			continue
		}
		h, ok := s.RequestHeader()
		if !ok || h.Credential == nil || h.Credential.Kind != accountKind || h.Credential.Ref != ref {
			continue
		}
		if agent.Cancel(a, agent.CauseExtension, signedOut) == nil {
			out = append(out, a.Ref())
		}
	}
	return out
}

// accountRefs is the account credentials the request headers in force of
// reg's live agents name: what a sign-out made by another process, seen by
// secret.Store.Refresh, is checked against when no lease is held on them.
func accountRefs(reg agent.Registry) []secret.Ref {
	var out []secret.Ref
	for _, a := range reg.List() {
		s := a.Session()
		if s == nil {
			continue
		}
		h, ok := s.RequestHeader()
		if !ok || h.Credential == nil || h.Credential.Kind != accountKind {
			continue
		}
		if r, err := secret.Parse(h.Credential.Ref); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// watchSignOut cancels, for as long as ctx's fiber lives, the agents of reg
// running under an account credential the process's secret store unsets: the
// local half of a sign-out (authz.Service.SignOut), or another process's seen
// by Refresh (which human.secrets runs on each change to its directory,
// secretfile.RefreshOnChange). The watch follows secret.store: set when one is provided, even
// after the driver loaded, and set again on the provider that replaces it; a
// tree without human.secrets has no sign-out to watch.
func watchSignOut(ctx *cordis.Context, reg agent.Registry) (*cordis.Fiber, error) {
	return ctx.Inject([]string{secret.Key.Name()}, func(sc *cordis.Context) error {
		store, err := secret.Key.Get(sc)
		if err != nil {
			return err
		}
		_, err = sc.Effect(Name+" sign-out", func() (cordis.Disposer, error) {
			remove := store.OnRevoke(func(r secret.Ref, cause string) {
				if cause == "unset" {
					CancelSignedOut(reg, r.String())
				}
			})
			unwatch := store.WatchRefs(func() []secret.Ref { return accountRefs(reg) })
			return func() error { unwatch(); remove(); return nil }, nil
		})
		return err
	})
}
