package access

import (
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
	ids  map[string]bool
}

// Kind is the resource kind f filters.
func (f Filter) Kind() string { return f.kind }

// Allows reports whether the resource of f's kind with id may be listed.
func (f Filter) Allows(id string) bool { return f.all || f.ids[id] }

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
