package surface

import (
	"context"
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// ProjectionID names one version of a message projection.
type ProjectionID struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// IsZero reports whether no projection is named.
func (p ProjectionID) IsZero() bool { return p == ProjectionID{} }

func (p ProjectionID) String() string { return fmt.Sprintf("%s@v%d", p.Name, p.Version) }

// Projection is a pure, versioned function from derived history to the
// messages a loop request carries (DH-D-SESSION-6, step 23.5): it changes what
// the model is shown without rewriting the log. It has no context and no
// service; the same history gives the same messages. A projection keeps the
// shape of history: one message per node, in order, each with the node's id and
// role; only content may change. A change of behaviour takes a new version, and
// the old version stays available so an old request can be rebuilt.
type Projection interface {
	ID() ProjectionID
	Project(h History) ([]vocab.Message, error)
}

// Project runs p over h and checks its result against the shape rule. A nil p is
// the identity: the nodes' messages as they are.
func Project(p Projection, h History) (out []string, err error) {
	if p == nil {
		out = make([]string, len(h.nodes))
		for i, n := range h.nodes {
			out[i] = n.msg
		}
		return out, nil
	}
	id := p.ID()
	if id.Name == "" || id.Version < 1 {
		return nil, fmt.Errorf("surface: projection %q has no name or a version below 1", id)
	}
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("surface: projection %s panicked: %v", id, r)
		}
	}()
	msgs, err := p.Project(h)
	if err != nil {
		return nil, fmt.Errorf("surface: projection %s: %w", id, err)
	}
	if len(msgs) != len(h.nodes) {
		return nil, errorf(event.CodeInvalidSurface, "projection %s returned %d messages for %d nodes", id, len(msgs), len(h.nodes))
	}
	out = make([]string, len(msgs))
	for i, m := range msgs {
		n := h.nodes[i]
		if m.IsZero() || m.Role() != n.role {
			return nil, errorf(event.CodeInvalidSurface, "projection %s changed the role of node %d (seq %d): only content may change", id, i, n.seq)
		}
		old, err := n.Message()
		if err != nil {
			return nil, err
		}
		if m.ID() != old.ID() {
			return nil, errorf(event.CodeInvalidSurface, "projection %s changed the message id of node %d (seq %d): only content may change", id, i, n.seq)
		}
		raw, err := vocab.Encode(m)
		if err != nil {
			return nil, err
		}
		out[i] = string(raw)
	}
	return out, nil
}

// BuildWith is Build with the messages projected by p; a non-nil p is recorded
// on the request, in its canonical encoding and so in its digest. A nil p is
// Build.
func BuildWith(s *State, session string, p Projection) (Built, error) {
	b, err := build(s, session)
	if err != nil {
		return Built{}, err
	}
	if b.messages, err = Project(p, s.History()); err != nil {
		return Built{}, err
	}
	if p != nil {
		b.projection = p.ID()
	}
	if err := b.seal(); err != nil {
		return Built{}, err
	}
	return b, nil
}

// RebuildWith is Rebuild for a request built with p, whatever the log selects.
func RebuildWith(ctx context.Context, reg *event.Registry, read ReadFunc, session string, asOf event.Seq, p Projection) (Built, error) {
	s, _, err := ReplayPrefix(ctx, reg, read, asOf)
	if err != nil {
		return Built{}, err
	}
	return BuildWith(s, session, p)
}

var projections struct {
	sync.RWMutex
	m map[ProjectionID]Projection
}

// RegisterProjection makes p resolvable by its id, so a log that selects it
// builds and rebuilds its requests with it. Registering a second projection
// under a taken id is refused.
func RegisterProjection(p Projection) error {
	id := p.ID()
	if id.Name == "" || id.Version < 1 {
		return fmt.Errorf("surface: projection %q has no name or a version below 1", id)
	}
	projections.Lock()
	defer projections.Unlock()
	if _, ok := projections.m[id]; ok {
		return fmt.Errorf("surface: projection %s is already registered", id)
	}
	if projections.m == nil {
		projections.m = map[ProjectionID]Projection{}
	}
	projections.m[id] = p
	return nil
}

// LookupProjection is the registered projection id names; the zero id is the
// identity, nil.
func LookupProjection(id ProjectionID) (Projection, error) {
	if id.IsZero() {
		return nil, nil
	}
	projections.RLock()
	defer projections.RUnlock()
	p, ok := projections.m[id]
	if !ok {
		return nil, errorf(CodeUnknownProjection, "the log selects projection %s, which this build does not have", id)
	}
	return p, nil
}
