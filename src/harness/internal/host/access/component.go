package access

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Name is the catalogue name of Component.
const Name = "host.access"

// Key is the access service.
var Key = cordis.NewServiceKey[Service]("host.access")

// Resource is what an action acts on. Kind "global" has no ID. Session is set
// only on a workspace Resolve derived from a session: the ID of that session.
type Resource struct {
	Kind    string `json:"kind"`
	ID      string `json:"id,omitempty"`
	Session string `json:"session,omitempty"`
}

// Decision is the answer of Decide: allowed, or denied with a reason.
type Decision struct {
	Allowed bool
	Reason  string
}

// ReasonOwner allows the owner: the constant owner path.
const ReasonOwner = "access/owner"

// ReasonNoPolicy denies a principal whose kind no policy covers.
const ReasonNoPolicy = "access/no-policy"

// ReasonNoAllow denies a principal whose policy binds no role allowing the action
// on every resource of the request.
const ReasonNoAllow = "access/no-allow"

// ReasonPolicyFailed denies a principal whose policy panicked: a failing policy
// fails closed.
const ReasonPolicyFailed = "access/policy-failed"

// ReasonPolicy allows a non-owner a registered policy's bindings cover.
const ReasonPolicy = "access/policy"

// Service decides what a principal may do (api.md §6.2). Decide and Allows are the
// one decision function: Allows is it for rendering and Filter for list routes.
type Service interface {
	Decide(ctx context.Context, p Principal, action string, rs []Resource) Decision
	Allows(ctx context.Context, p Principal, action string, r Resource) bool
	// Filter is what of kind p may see in a list route.
	Filter(ctx context.Context, p Principal, kind string) Filter
	// RegisterKind adds a resource kind list routes may filter by.
	RegisterKind(k Kind) error
	// RegisterPolicy makes pol decide for the principals of kind principal until
	// owner unloads (never, for a nil owner); one policy per kind, never the owner's.
	RegisterPolicy(owner *cordis.Context, principal string, pol Policy) error
	// Invalidate raises Changed for p, nil for every principal.
	Invalidate(p *Principal)
}

// service is the owner path as a constant (DH-D-API-3) plus the registered
// policies (DH-D-API-10); a principal whose kind has none is denied, so access
// fails closed.
type service struct {
	ctx      *cordis.Context
	mu       sync.RWMutex
	kinds    map[string]bool
	policies map[string]*registration
	expiry   expiry
}

type registration struct {
	pol    Policy
	failed sync.Once
}

// NewService is the service raising Changed on ctx; a nil ctx raises nothing.
func NewService(ctx *cordis.Context) Service {
	s := &service{ctx: ctx, kinds: map[string]bool{}, policies: map[string]*registration{}}
	for _, k := range builtinKinds {
		s.kinds[k] = true
	}
	s.expiry.fire = func(p Principal) { s.Invalidate(&p) }
	return s
}

func (s *service) Decide(_ context.Context, p Principal, action string, rs []Resource) Decision {
	if p.IsOwner() {
		return Decision{Allowed: true, Reason: ReasonOwner}
	}
	bs, reason := s.bindings(p)
	if reason != "" {
		return Decision{Reason: reason}
	}
	if len(rs) == 0 {
		return Decision{Reason: ReasonNoAllow}
	}
	now := time.Now()
	for _, r := range rs {
		if !covers(bs, action, r, now) && !containedSession(bs, action, r, rs, now) {
			return Decision{Reason: ReasonNoAllow}
		}
	}
	return Decision{Allowed: true, Reason: ReasonPolicy}
}

// bindings asks p's policy now; a reason is a denial.
func (s *service) bindings(p Principal) (bs []Binding, reason string) {
	s.mu.RLock()
	reg := s.policies[p.Kind]
	s.mu.RUnlock()
	if reg == nil {
		return nil, ReasonNoPolicy
	}
	defer func() {
		if v := recover(); v != nil {
			reg.failed.Do(func() {
				if s.ctx != nil {
					s.ctx.Logger().Errorf("access: the policy for %q failed: %v", p.Kind, v)
				}
			})
			bs, reason = nil, ReasonPolicyFailed
		}
	}()
	bs = reg.pol.Bindings(p)
	s.expiry.watch(p, bs, time.Now())
	return bs, ""
}

// covers reports whether an unexpired binding allows action on r.
func covers(bs []Binding, action string, r Resource, now time.Time) bool {
	for _, b := range bs {
		if b.Resource.Kind == r.Kind && b.Resource.ID == r.ID && b.Role.ResourceKind == r.Kind && live(b, now) && slices.Contains(b.Role.Actions, action) {
			return true
		}
	}
	return false
}

// containedSession reports whether w is the workspace Resolve derived from a
// session of the request that bs covers: a binding on a session lets its holder
// act in that session's own workspace, never in another workspace the request
// names.
func containedSession(bs []Binding, action string, w Resource, rs []Resource, now time.Time) bool {
	if w.Kind != ResourceWorkspace || w.Session == "" {
		return false
	}
	parent := Resource{Kind: ResourceSession, ID: w.Session}
	return slices.Contains(rs, parent) && covers(bs, action, parent, now)
}

func live(b Binding, now time.Time) bool { return b.Until.IsZero() || now.Before(b.Until) }

func (s *service) Allows(ctx context.Context, p Principal, action string, r Resource) bool {
	return s.Decide(ctx, p, action, []Resource{r}).Allowed
}

func (s *service) Filter(_ context.Context, p Principal, kind string) Filter {
	s.mu.RLock()
	known := s.kinds[kind]
	s.mu.RUnlock()
	if !known {
		return Filter{kind: kind}
	}
	if p.IsOwner() {
		return Filter{kind: kind, all: true}
	}
	bs, reason := s.bindings(p)
	if reason != "" {
		return Filter{kind: kind}
	}
	now := time.Now()
	f := Filter{kind: kind, ids: map[string]bool{}}
	for _, b := range bs {
		if b.Resource.Kind == kind && b.Role.ResourceKind == kind && live(b, now) && len(b.Role.Actions) > 0 {
			f.ids[b.Resource.ID] = true
		}
	}
	return f
}

func (s *service) RegisterKind(k Kind) error {
	if err := k.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.kinds[k.Name] {
		s.mu.Unlock()
		return fmt.Errorf("access: resource kind %q is already registered", k.Name)
	}
	s.kinds[k.Name] = true
	s.mu.Unlock()
	s.Invalidate(nil)
	return nil
}

func (s *service) RegisterPolicy(owner *cordis.Context, principal string, pol Policy) error {
	if principal == KindOwner || !kindName.MatchString(principal) {
		return fmt.Errorf("access: principal kind %q is not a non-owner kind", principal)
	}
	if pol == nil {
		return fmt.Errorf("access: the policy for %q is nil", principal)
	}
	add := func() (cordis.Disposer, error) {
		reg := &registration{pol: pol}
		s.mu.Lock()
		if s.policies[principal] != nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("access: principal kind %q already has a policy", principal)
		}
		s.policies[principal] = reg
		s.mu.Unlock()
		s.Invalidate(nil)
		return func() error {
			s.mu.Lock()
			if s.policies[principal] == reg {
				delete(s.policies, principal)
			}
			s.mu.Unlock()
			s.Invalidate(nil)
			return nil
		}, nil
	}
	if owner == nil {
		_, err := add()
		return err
	}
	_, err := owner.Effect("access.policy."+principal, add)
	return err
}

func (s *service) Invalidate(p *Principal) {
	if s.ctx == nil {
		return
	}
	var c Change
	if p != nil {
		cp := *p
		c.Principal = &cp
	}
	Changed.Notify(s.ctx, c)
}

// expiry invalidates a principal when its earliest future binding expires, so
// its open streams re-check without a request.
type expiry struct {
	mu   sync.Mutex
	at   map[Principal]time.Time
	fire func(Principal)
}

func (e *expiry) watch(p Principal, bs []Binding, now time.Time) {
	var next time.Time
	for _, b := range bs {
		if !b.Until.IsZero() && b.Until.After(now) && (next.IsZero() || b.Until.Before(next)) {
			next = b.Until
		}
	}
	if next.IsZero() {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if at, ok := e.at[p]; ok && !at.After(next) && at.After(now) {
		return
	}
	if e.at == nil {
		e.at = map[Principal]time.Time{}
	}
	e.at[p] = next
	time.AfterFunc(next.Sub(now), func() {
		e.mu.Lock()
		if e.at[p] == next {
			delete(e.at, p)
		}
		e.mu.Unlock()
		e.fire(p)
	})
}

// Component is host.access: it provides the service under Key.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	_, err := Key.Provide(ctx, NewService(ctx))
	return err
})
