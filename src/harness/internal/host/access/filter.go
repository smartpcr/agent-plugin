package access

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// builtinKinds are the resource kinds every service knows (architecture.md §4.2).
var builtinKinds = []string{ResourceSession, ResourceWorkspace, ResourceDirectory, ResourceInteraction, ResourceGrant}

var kindName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Kind is a resource kind a list route filters by.
type Kind struct {
	Name string
}

func (k Kind) validate() error {
	if k.Name == ResourceGlobal || !kindName.MatchString(k.Name) {
		return fmt.Errorf("access: resource kind %q is not a name matching %s", k.Name, kindName)
	}
	return nil
}

// Policy decides for the principals of one kind other than the owner (API-10).
// The type is the registration surface; M3 registers none (architecture.md §1.3).
type Policy struct {
	// Name names the policy in diagnostics.
	Name string
	// Principal is the principal kind it decides for; never KindOwner.
	Principal string
	// Decide is its decision.
	Decide func(ctx context.Context, p Principal, action string, rs []Resource) Decision
}

func (p Policy) validate() error {
	var errs []error
	if p.Name == "" {
		errs = append(errs, errors.New("access: a policy needs a name"))
	}
	if p.Principal == KindOwner || !kindName.MatchString(p.Principal) {
		errs = append(errs, fmt.Errorf("access: policy %q: principal kind %q is not a non-owner kind", p.Name, p.Principal))
	}
	if p.Decide == nil {
		errs = append(errs, fmt.Errorf("access: policy %q has no decision", p.Name))
	}
	return errors.Join(errs...)
}

// ErrNoPolicies refuses a policy: access is owner-only until API-10.
var ErrNoPolicies = errors.New("no policy can be registered; access is owner-only")

// Change is what Changed carries: the principal whose access may have changed,
// nil for every principal.
type Change struct {
	Principal *Principal
}

// Changed is raised when what a principal may do may have changed (a kind or a
// policy registered, Invalidate). The stream hub re-checks the open streams of the
// principal on it.
var Changed = cordis.NewEvent[Change]("access.changed")

// Filter is what of one resource kind a principal may see in a list route; its
// zero value lets nothing through.
type Filter struct {
	kind string
	all  bool
}

// Kind is the resource kind f filters.
func (f Filter) Kind() string { return f.kind }

// Allows reports whether the resource of f's kind with id may be listed.
func (f Filter) Allows(id string) bool { return f.all }

// Keep is the items f allows, in order; id names each item's resource.
func Keep[T any](f Filter, items []T, id func(T) string) []T {
	var out []T
	for _, it := range items {
		if f.Allows(id(it)) {
			out = append(out, it)
		}
	}
	return out
}
