package access

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Role is a named set of actions (route names) on one resource kind (api.md §6.1).
type Role struct {
	Name         string
	ResourceKind string
	Actions      []string
}

// Binding gives a role on one resource until Until; a zero Until never expires.
type Binding struct {
	Role     Role
	Resource Resource
	Until    time.Time
}

// Policy answers which bindings a principal holds now (API-10). The service asks
// it on every decision and caches nothing across decisions; a panic denies with
// ReasonPolicyFailed.
type Policy interface {
	Bindings(p Principal) []Binding
}

// PolicyFunc is a Policy that is a function.
type PolicyFunc func(p Principal) []Binding

// Bindings implements Policy.
func (f PolicyFunc) Bindings(p Principal) []Binding { return f(p) }

// The named session roles (DH-D-API-10): each grants a fixed set of actions and
// each includes the one before it. "stream.file" is the action the stream hub
// decides when a tab attaches the file preview's live source (Topic "file"), so
// a reader who may open a preview also receives its updates (DH-D-API-9).
var (
	readerActions = []string{
		"session.open", "session.history", "session.follow", "session.attachment",
		"file.list", "file.preview", "file.search", "file.download",
		"stream.file",
	}
	operatorActions = append(slices.Clone(readerActions),
		"session.prompt", "session.cancel", "session.queue", "session.unqueue",
		"session.complete", "session.upload", "speech.transcribe")
	adminActions = append(slices.Clone(operatorActions),
		"session.rename", "session.model", "session.fork", "session.archive",
		"session.pin", "session.unpin")
	sessionRoles = map[string][]string{"reader": readerActions, "operator": operatorActions, "admin": adminActions}
)

// SessionRole is the named session role (reader, operator or admin), a copy the
// caller may keep.
func SessionRole(name string) (Role, bool) {
	actions, ok := sessionRoles[name]
	if !ok {
		return Role{}, false
	}
	return Role{Name: name, ResourceKind: ResourceSession, Actions: slices.Clone(actions)}, true
}

// Grants is a Policy over a table the owner edits: Grant binds a role on a
// resource to a principal, and Grant and Revoke invalidate that principal's
// access so its open streams re-check at once.
type Grants struct {
	svc  Service
	mu   sync.Mutex
	rows map[Principal][]Binding
}

// NewGrants is an empty table whose changes invalidate through svc.
func NewGrants(svc Service) *Grants { return &Grants{svc: svc, rows: map[Principal][]Binding{}} }

// Bindings implements Policy.
func (g *Grants) Bindings(p Principal) []Binding {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.rows[p])
}

// Grant gives p the binding b, replacing p's binding of the same role on the
// same resource.
func (g *Grants) Grant(p Principal, b Binding) error {
	if p.IsOwner() || p.Kind == "" {
		return fmt.Errorf("access: a grant needs a non-owner principal, not %+v", p)
	}
	if b.Role.Name == "" || b.Role.ResourceKind != b.Resource.Kind || b.Resource.ID == "" {
		return errors.New("access: a grant needs a named role on one resource of the role's kind")
	}
	g.mu.Lock()
	rows := slices.DeleteFunc(g.rows[p], func(o Binding) bool { return o.Role.Name == b.Role.Name && o.Resource == b.Resource })
	g.rows[p] = append(rows, b)
	g.mu.Unlock()
	g.svc.Invalidate(&p)
	return nil
}

// Revoke removes every binding p holds on r.
func (g *Grants) Revoke(p Principal, r Resource) {
	g.mu.Lock()
	g.rows[p] = slices.DeleteFunc(g.rows[p], func(o Binding) bool { return o.Resource == r })
	if len(g.rows[p]) == 0 {
		delete(g.rows, p)
	}
	g.mu.Unlock()
	g.svc.Invalidate(&p)
}
