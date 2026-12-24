package access

import (
	"errors"
	"fmt"
)

// Resource kinds a rule's From resolves to (architecture.md §4.2). ResourceGlobal has
// no ID and is what On() with no From decides on.
const (
	ResourceGlobal      = "global"
	ResourceSession     = "session"
	ResourceWorkspace   = "workspace"
	ResourceDirectory   = "directory"
	ResourceInteraction = "interaction"
	ResourceGrant       = "grant"
)

// Public classes of A18: a public route either needs no principal at all or is an
// authentication callback.
const (
	ClassAnonymous = "anonymous"
	ClassCallback  = "callback"
)

// RuleKind is which of the four rule shapes a Rule is. The zero RuleKind is no rule.
type RuleKind int

const (
	ruleNone RuleKind = iota
	// RuleOwner admits the owner only.
	RuleOwner
	// RuleOn decides the route's action on the resources its From resolve to.
	RuleOn
	// RuleAdmitted admits every admitted principal, owner or not, except one that
	// is RoleOnly.
	RuleAdmitted
	// RulePublic needs no principal.
	RulePublic
)

// String names k for diagnostics.
func (k RuleKind) String() string {
	switch k {
	case RuleOwner:
		return "owner"
	case RuleOn:
		return "on"
	case RuleAdmitted:
		return "admitted"
	case RulePublic:
		return "public"
	}
	return "none"
}

// Rule is the access a route or stream source declares (api.md §6.1, DH-D-API-3).
// The zero Rule declares nothing and is rejected where a rule is required.
type Rule struct {
	kind   RuleKind
	from   []From
	class  string
	reason string
}

// Owner is the rule that admits the owner only, whatever a policy allows. from
// binds the pattern's path parameters for the handler; none is resolved to a
// resource, so the handler answers an unknown one.
func Owner(from ...From) Rule {
	return Rule{kind: RuleOwner, from: append([]From(nil), from...)}
}

// On is the rule that decides the route's action on the resources from resolves to;
// with no from it decides on the global resource.
func On(from ...From) Rule {
	return Rule{kind: RuleOn, from: append([]From(nil), from...)}
}

// Admitted is the rule that admits every admitted principal, owner or not, except
// a share viewer (Principal.RoleOnly).
func Admitted() Rule { return Rule{kind: RuleAdmitted} }

// Public is the rule that needs no principal. class is A18's ClassAnonymous or
// ClassCallback and reason says why the route is public; both are required.
func Public(class, reason string) (Rule, error) {
	var errs []error
	switch class {
	case ClassAnonymous, ClassCallback:
	case "":
		errs = append(errs, errors.New("access: public rule needs a class"))
	default:
		errs = append(errs, fmt.Errorf("access: public rule class %q is not %q or %q", class, ClassAnonymous, ClassCallback))
	}
	if reason == "" {
		errs = append(errs, errors.New("access: public rule needs a reason"))
	}
	if err := errors.Join(errs...); err != nil {
		return Rule{}, err
	}
	return Rule{kind: RulePublic, class: class, reason: reason}, nil
}

// IsZero reports whether r declares no rule.
func (r Rule) IsZero() bool { return r.kind == ruleNone }

// Kind is r's shape.
func (r Rule) Kind() RuleKind { return r.kind }

// From is where an On rule's resources come from (empty means global), or the
// path parameters an Owner rule binds.
func (r Rule) From() []From { return append([]From(nil), r.from...) }

// Class is a Public rule's class.
func (r Rule) Class() string { return r.class }

// Reason is why a Public rule is public.
func (r Rule) Reason() string { return r.reason }

// FromKind is how a From resolves its request parameter.
type FromKind int

const (
	_ FromKind = iota
	// FromSession resolves the parameter as a session id.
	FromSession
	// FromWorkspace resolves the parameter as a workspace id.
	FromWorkspace
	// FromOpaque binds the parameter without resolving a resource; it is readable
	// only through the request's Param.
	FromOpaque
)

// String names k for diagnostics.
func (k FromKind) String() string {
	switch k {
	case FromSession:
		return "session"
	case FromWorkspace:
		return "workspace"
	case FromOpaque:
		return "opaque"
	}
	return "none"
}

// From names the request path parameter a rule reads and how it is resolved.
type From struct {
	kind  FromKind
	param string
}

// Session resolves path parameter param to a session resource.
func Session(param string) From { return From{kind: FromSession, param: param} }

// Workspace resolves path parameter param to a workspace resource.
func Workspace(param string) From { return From{kind: FromWorkspace, param: param} }

// Opaque declares path parameter param bound but not a resource.
func Opaque(param string) From { return From{kind: FromOpaque, param: param} }

// Kind is how f resolves its parameter.
func (f From) Kind() FromKind { return f.kind }

// Param is the path parameter f reads.
func (f From) Param() string { return f.param }

// Resource is the resource kind f resolves to; an Opaque From resolves none.
func (f From) Resource() string {
	switch f.kind {
	case FromSession:
		return ResourceSession
	case FromWorkspace:
		return ResourceWorkspace
	}
	return ""
}
