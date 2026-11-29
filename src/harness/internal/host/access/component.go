package access

import (
	"context"
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Name is the catalogue name of Component.
const Name = "host.access"

// Key is the access service.
var Key = cordis.NewServiceKey[Service]("host.access")

// Resource is what an action acts on. Kind "global" has no ID.
type Resource struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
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

// Service decides what a principal may do (api.md §6.2). Decide and Allows are the
// one decision function: Allows is it for rendering and Filter for list routes.
type Service interface {
	Decide(ctx context.Context, p Principal, action string, rs []Resource) Decision
	Allows(ctx context.Context, p Principal, action string, r Resource) bool
	// Filter is what of kind p may see in a list route.
	Filter(ctx context.Context, p Principal, kind string) Filter
	// RegisterKind adds a resource kind list routes may filter by.
	RegisterKind(k Kind) error
	// RegisterPolicy is the policy surface; M3 refuses every policy (ErrNoPolicies).
	RegisterPolicy(p Policy) error
	// Invalidate raises Changed for p, nil for every principal.
	Invalidate(p *Principal)
}

// ownerOnly is the service with no registered policy (DH-D-API-3): the owner path
// is a constant and every other principal is denied, so access fails closed until
// a policy is registered.
type ownerOnly struct {
	ctx   *cordis.Context
	mu    sync.RWMutex
	kinds map[string]bool
}

// NewService is the owner-only service raising Changed on ctx; a nil ctx raises
// nothing.
func NewService(ctx *cordis.Context) Service {
	s := &ownerOnly{ctx: ctx, kinds: map[string]bool{}}
	for _, k := range builtinKinds {
		s.kinds[k] = true
	}
	return s
}

func (*ownerOnly) Decide(_ context.Context, p Principal, _ string, _ []Resource) Decision {
	if p.IsOwner() {
		return Decision{Allowed: true, Reason: ReasonOwner}
	}
	return Decision{Reason: ReasonNoPolicy}
}

func (o *ownerOnly) Allows(ctx context.Context, p Principal, action string, r Resource) bool {
	return o.Decide(ctx, p, action, []Resource{r}).Allowed
}

func (o *ownerOnly) Filter(_ context.Context, p Principal, kind string) Filter {
	o.mu.RLock()
	known := o.kinds[kind]
	o.mu.RUnlock()
	return Filter{kind: kind, all: known && p.IsOwner()}
}

func (o *ownerOnly) RegisterKind(k Kind) error {
	if err := k.validate(); err != nil {
		return err
	}
	o.mu.Lock()
	if o.kinds[k.Name] {
		o.mu.Unlock()
		return fmt.Errorf("access: resource kind %q is already registered", k.Name)
	}
	o.kinds[k.Name] = true
	o.mu.Unlock()
	o.Invalidate(nil)
	return nil
}

func (o *ownerOnly) RegisterPolicy(p Policy) error {
	if err := p.validate(); err != nil {
		return err
	}
	return fmt.Errorf("access: policy %q: %w", p.Name, ErrNoPolicies)
}

func (o *ownerOnly) Invalidate(p *Principal) {
	if o.ctx == nil {
		return
	}
	var c Change
	if p != nil {
		cp := *p
		c.Principal = &cp
	}
	Changed.Notify(o.ctx, c)
}

// Component is host.access: it provides the owner-only service under Key.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	_, err := Key.Provide(ctx, NewService(ctx))
	return err
})
