package webtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// PolicyName is web_fetch's policy listener in tools.Decide.
const PolicyName = "tool.web/fetch"

// ReasonNetworkDenied refuses a fetch when the agent's sandbox denies the network.
const ReasonNetworkDenied = "web/network-denied"

// approvalTTL bounds how long the destination of an Ask waits for its call's
// body; an Ask that was refused leaves an entry no body takes.
const approvalTTL = 10 * time.Minute

type approval struct {
	url   string
	addrs []netip.Addr
	at    time.Time
}

// SandboxNetwork is Options.Network over the sandbox resolver: the network
// setting of the session's resolved policy.
func SandboxNetwork(r sandbox.Resolver) func(context.Context, session.ID) (bool, error) {
	return func(ctx context.Context, s session.ID) (bool, error) {
		p, err := r.Resolve(ctx, sandbox.Request{Session: s})
		if err != nil {
			return false, err
		}
		return p.Network(), nil
	}
}

// Policy is web_fetch's policy listener (§6.2 "Fetch safety", steps 2 and 3);
// other tools are not its concern. A session whose sandbox denies the network is
// refused web/network-denied, and a fetch whose origin the sharing gate would
// not permit (Options.Origin) is refused with the gate's reason before anything
// is resolved. The host is resolved: a metadata, link-local or
// other always-forbidden address is refused web/forbidden-address; a loopback or
// private one, unless the operator exempted it, is an Ask with no subject, so no
// session grant answers it and it is asked every time. The addresses the Ask
// named are handed to the approved call's body, which may reach those and no
// other of their class. Public addresses are allowed, unless FetchApproval is
// ApprovalAlways: then every fetch the destination check passes is an Ask.
func (s *Set) Policy(ctx context.Context, c tools.Call) tools.Decision {
	if c.Name() != FetchName {
		return tools.Allow()
	}
	// Each decision starts clean: a candidate an earlier execution of this call
	// id left (refused, cancelled or stopped by another policy) is dropped, so
	// only this decision's Ask can hand addresses to the body.
	key := callKey(c.Agent(), c.ID())
	s.take(key)
	if s.opts.Network != nil {
		ok, err := s.opts.Network(ctx, c.Agent().Session)
		if err != nil {
			return tools.Deny(ReasonNetworkDenied, fmt.Sprintf("the sandbox policy cannot be resolved: %v", err))
		}
		if !ok {
			return tools.Deny(ReasonNetworkDenied, "the agent's sandbox policy denies the network")
		}
	}
	in, ok := fetchInput(c)
	if !ok {
		return tools.Deny(tools.CodeInvalidArguments, "web_fetch's arguments cannot be read")
	}
	u, err := guard.CheckURL(in.URL)
	if err != nil {
		return tools.Deny(tools.Code(guard.ReasonInvalidURL), err.Error())
	}
	// Egress is the only network path: a fetch the sharing gate would not
	// permit is refused here, before its host is resolved and without an Ask
	// for a fetch certain to fail.
	if s.opts.Origin != nil {
		if err := s.opts.Origin(fetchOrigin(u)); err != nil {
			code := tools.Code(herr.Kind(err))
			if code == "" {
				code = ReasonNetworkDenied
			}
			return tools.Deny(code, err.Error())
		}
	}
	always := s.opts.FetchApproval == ApprovalAlways
	addrs, err := guard.Addrs(ctx, s.resolver(), u)
	if err != nil {
		if always {
			s.record(key, approval{url: in.URL, at: time.Now()})
			return tools.Ask(fmt.Sprintf("web_fetch to %s (fetchApproval: always)", u.Host), "Fetch "+u.Redacted())
		}
		// The body resolves again; an answer it gets that is not public and
		// was not approved here is refused at connection.
		return tools.Allow()
	}
	widest := guard.Policy{AllowLoopback: true, AllowPrivate: true}
	strict := guard.Policy{Allow: s.exempt()}
	var ask []netip.Addr
	for _, a := range addrs {
		if err := widest.Check(a); err != nil {
			return tools.Deny(tools.Code(guard.ReasonForbiddenAddress), fmt.Sprintf("%s: %v", u.Hostname(), err))
		}
		if strict.Check(a) != nil {
			ask = append(ask, a)
		}
	}
	if len(ask) == 0 && !always {
		return tools.Allow()
	}
	s.record(key, approval{url: in.URL, addrs: ask, at: time.Now()})
	if len(ask) == 0 {
		return tools.Ask(fmt.Sprintf("web_fetch to %s (fetchApproval: always)", u.Host), "Fetch "+u.Redacted())
	}
	return tools.Ask(fmt.Sprintf("web_fetch to %s reaches a loopback or private address (%s)", u.Host, ask[0]),
		"Fetch "+u.Redacted())
}

func fetchInput(c tools.Call) (FetchIn, bool) {
	switch v := c.Input().(type) {
	case FetchIn:
		return v, true
	case *FetchIn:
		return *v, v != nil
	}
	var in FetchIn
	return in, json.Unmarshal(c.Arguments(), &in) == nil
}

// callKey names one call across sessions: model call ids repeat between them.
func callKey(a agent.Ref, id string) string { return fmt.Sprintf("%v/%s", a, id) }

// fetchOrigin is the origin a fetch's first request goes to, in the form the
// fetch provider asks the sharing gate for (scheme://host[:port]).
func fetchOrigin(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// resolver is Options.Resolver, else the egress service's at this call; nil is
// guard.Addrs's pure-Go resolver.
func (s *Set) resolver() *net.Resolver {
	if s.opts.Resolver != nil {
		return s.opts.Resolver
	}
	if s.opts.LiveResolver != nil {
		return s.opts.LiveResolver()
	}
	return nil
}

// exempt is Options.Exempt plus the exemptions of the fetch provider the
// service would use, so the policy and the provider share one destination rule.
func (s *Set) exempt() []netip.Prefix {
	out := slices.Clone(s.opts.Exempt)
	if src, ok := s.svc.(interface{ FetchExempt() []netip.Prefix }); ok {
		out = append(out, src.FetchExempt()...)
	}
	return out
}

func (s *Set) record(id string, a approval) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.approved {
		if a.at.Sub(v.at) > approvalTTL {
			delete(s.approved, k)
		}
	}
	s.approved[id] = a
}

// take is the destination the Ask of call id named, once.
func (s *Set) take(id string) (approval, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.approved[id]
	delete(s.approved, id)
	return a, ok && time.Since(a.at) <= approvalTTL
}
