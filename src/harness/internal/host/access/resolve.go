package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// ErrUnknown is a From whose parameter names no resource the reader may see; the
// route answers 404 before any decision.
var ErrUnknown = errors.New("access: no such resource")

// ErrNoResolver is a From of a kind no resolver reads.
var ErrNoResolver = errors.New("access: no resolver for the resource")

// Resolver finds the resources a From's parameter value names: the resource
// itself and what it belongs to. A missing one is ErrUnknown.
type Resolver interface {
	Resolve(ctx context.Context, f From, value string) ([]Resource, error)
}

// Resolve is the resources an On rule decides on: those its Session and
// Workspace From resolve to through res, read from the request by value; the
// global resource when it has none. An Opaque From resolves nothing; its
// parameter is readable only through the request's Param. Other rules have no
// resources.
func Resolve(ctx context.Context, res Resolver, r Rule, value func(param string) string) ([]Resource, error) {
	if r.Kind() != RuleOn {
		return nil, nil
	}
	var out []Resource
	for _, f := range r.from {
		if f.Kind() == FromOpaque {
			continue
		}
		v := value(f.Param())
		if v == "" {
			return nil, fmt.Errorf("%w: empty %s parameter %q", ErrUnknown, f.Kind(), f.Param())
		}
		if res == nil {
			return nil, fmt.Errorf("%w: %s parameter %q", ErrNoResolver, f.Kind(), f.Param())
		}
		rs, err := res.Resolve(ctx, f, v)
		if err != nil {
			return nil, err
		}
		out = append(out, rs...)
	}
	if len(out) == 0 {
		out = []Resource{{Kind: ResourceGlobal}}
	}
	return out, nil
}

// Stores resolves over the session reader and the workspace registry: a session
// exists and is visible to Sessions' caller, and resolves with the workspace it
// belongs to; a workspace is registered. A nil reader resolves nothing of its kind
// (ErrNoResolver).
type Stores struct {
	Sessions   *query.Service
	Workspaces *workspace.Registry
}

// Resolve implements Resolver.
func (s Stores) Resolve(ctx context.Context, f From, value string) ([]Resource, error) {
	switch f.Kind() {
	case FromSession:
		if s.Sessions == nil {
			return nil, fmt.Errorf("%w: session %q", ErrNoResolver, value)
		}
		ws, err := s.Sessions.WorkspaceOf(ctx, session.ID(value))
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: session %q", ErrUnknown, value)
		}
		if err != nil {
			return nil, err
		}
		rs := []Resource{{Kind: ResourceSession, ID: value}}
		if ws != "" {
			rs = append(rs, Resource{Kind: ResourceWorkspace, ID: ws, Session: value})
		}
		return rs, nil
	case FromWorkspace:
		if s.Workspaces == nil {
			return nil, fmt.Errorf("%w: workspace %q", ErrNoResolver, value)
		}
		all, err := s.Workspaces.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, w := range all {
			if w.ID == value {
				return []Resource{{Kind: ResourceWorkspace, ID: value}}, nil
			}
		}
		return nil, fmt.Errorf("%w: workspace %q", ErrUnknown, value)
	}
	return nil, fmt.Errorf("%w: %s parameter %q", ErrNoResolver, f.Kind(), f.Param())
}
