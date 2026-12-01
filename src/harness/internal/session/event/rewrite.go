package event

import (
	"fmt"
	"iter"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// Typed node rewrites (DH-ADR-SESSION-6, DH-D-SESSION-7 step 23.6). A rewrite
// is a pure function, declared with a log-only event type and bound to one of
// its payload versions, that changes the content of nodes already on model
// history without replacing them: compaction's prune and image offload
// (C103, C104) use it to make old tool output and images smaller without
// rewriting the log. It sees values only (the event and the current nodes), has
// no context and no service, and may change only content: the node's position,
// message id and role stay as they were.

// NodeView is one current node of model history as a rewrite sees it.
type NodeView struct {
	// Seq is the position of the surface event that produced the node.
	Seq Seq
	// Type is that surface event's type.
	Type    string
	Message vocab.Message
}

// NodeRewrite is new content for the current node at Seq.
type NodeRewrite struct {
	Seq     Seq
	Message vocab.Message
}

// HistoryView is the current model history as a rewrite reads it
// (DH-ADR-SESSION-6): a node at a time, so that a reader whose history lives
// outside memory, such as a transcript export, need not hold it whole
// (DH-T-VIEW-19). A view must not be used after the rewrite returns.
type HistoryView interface {
	// Len is the number of current nodes.
	Len() int
	// All is the current nodes in order; an error ends it.
	All() iter.Seq2[NodeView, error]
	// Find is the current node produced by the surface event at seq.
	Find(seq Seq) (NodeView, bool, error)
}

// Nodes is a history held as a slice.
type Nodes []NodeView

// Len is the number of nodes.
func (ns Nodes) Len() int { return len(ns) }

// All is the nodes in order.
func (ns Nodes) All() iter.Seq2[NodeView, error] {
	return func(yield func(NodeView, error) bool) {
		for _, n := range ns {
			if !yield(n, nil) {
				return
			}
		}
	}
}

// Find is the node from seq.
func (ns Nodes) Find(seq Seq) (NodeView, bool, error) {
	for _, n := range ns {
		if n.Seq == seq {
			return n, true, nil
		}
	}
	return NodeView{}, false, nil
}

// RewriteFunc is the rewrite of one payload version of a type: it emits the new
// content of some of the nodes of h, one at a time, decided from ev alone, and
// returns the first error emit or h gives it. Nothing it emits applies unless
// it returns nil, so it need neither hold its outputs nor judge them all before
// emitting the first: a rewrite of every node of a history held outside memory
// holds one node at a time (DH-T-VIEW-19).
type RewriteFunc func(ev Event, h HistoryView, emit func(NodeRewrite) error) error

// Staging holds a rewrite's checked outputs until the rewrite returns; its
// owner applies them only when Rewrite succeeds, and drops them otherwise.
type Staging interface {
	// Stage holds rw; it reports false, holding nothing, when a rewrite of
	// rw.Seq is held already.
	Stage(rw NodeRewrite) (bool, error)
}

// Collected is a Staging in memory, for a history held in memory.
type Collected struct {
	Out  []NodeRewrite
	seen map[Seq]bool
}

// Stage appends rw unless its seq is staged.
func (c *Collected) Stage(rw NodeRewrite) (bool, error) {
	if c.seen == nil {
		c.seen = map[Seq]bool{}
	}
	if c.seen[rw.Seq] {
		return false, nil
	}
	c.seen[rw.Seq] = true
	c.Out = append(c.Out, rw)
	return true, nil
}

// HasRewrite reports whether the record's type declares a rewrite for the
// record's payload version.
func (r *Registry) HasRewrite(rec Record) bool {
	_, ok := r.rewriteOf(rec)
	return ok
}

func (r *Registry) rewriteOf(rec Record) (RewriteFunc, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.types[rec.Type]
	if !ok {
		return nil, false
	}
	fn, ok := e.rewrites[rec.Version]
	return fn, ok
}

// Rewrite runs the rewrite rec's type declares for rec's payload version over
// h, the current model history, checks each output as it is emitted
// (CheckRewrite) and stages it in st; a node named twice is refused. A record
// of version 1 runs the version-1 function even when the type is now at a later
// version, so an old log derives the history it always did. A record whose type
// declares no rewrite for its version stages none. A panic in the function is
// returned as an error. After an error, what st holds must not be applied.
func (r *Registry) Rewrite(rec Record, h HistoryView, st Staging) (err error) {
	fn, ok := r.rewriteOf(rec)
	if !ok {
		return nil
	}
	defer func() {
		if p := recover(); p != nil {
			err = errorf(CodeInvalidSurface, "the rewrite of %q version %d at seq %d panicked: %v", rec.Type, rec.Version, rec.Seq, p)
		}
	}()
	var bad error
	emit := func(rw NodeRewrite) error {
		if bad != nil {
			return bad
		}
		if bad = CheckRewrite(h, rw); bad == nil {
			var fresh bool
			if fresh, bad = st.Stage(rw); bad == nil && !fresh {
				bad = errorf(CodeInvalidSurface, "a rewrite targets seq %d twice", rw.Seq)
			}
		}
		return bad
	}
	err = fn(Of(rec), h, emit)
	if bad != nil {
		err = bad
	}
	if err != nil {
		return fmt.Errorf("type %q version %d at seq %d: %w", rec.Type, rec.Version, rec.Seq, err)
	}
	return nil
}

// CheckRewrites checks rws, a rewrite's outputs, as Rewrite does: each by
// CheckRewrite, and no node named twice.
func CheckRewrites(h HistoryView, rws []NodeRewrite) error {
	var c Collected
	for _, rw := range rws {
		if err := CheckRewrite(h, rw); err != nil {
			return err
		}
		if fresh, _ := c.Stage(rw); !fresh {
			return errorf(CodeInvalidSurface, "a rewrite targets seq %d twice", rw.Seq)
		}
	}
	return nil
}

// CheckRewrite is the identity rule of one output of a rewrite: its target is a
// current node and its new message keeps the node's message id and role.
func CheckRewrite(h HistoryView, rw NodeRewrite) error {
	n, ok, err := h.Find(rw.Seq)
	switch {
	case err != nil:
		return err
	case !ok:
		return errorf(CodeInvalidSurface, "a rewrite targets seq %d, which is not a current node", rw.Seq)
	case rw.Message.IsZero():
		return errorf(CodeInvalidSurface, "a rewrite of seq %d has no message", rw.Seq)
	case rw.Message.ID() != n.Message.ID():
		return errorf(CodeInvalidSurface, "a rewrite of seq %d changes the message id %q to %q: only content may change", rw.Seq, n.Message.ID(), rw.Message.ID())
	case rw.Message.Role() != n.Message.Role():
		return errorf(CodeInvalidSurface, "a rewrite of seq %d changes the role %q to %q: only content may change", rw.Seq, n.Message.Role(), rw.Message.Role())
	}
	if err := rw.Message.Validate(); err != nil {
		return errorf(CodeInvalidSurface, "a rewrite of seq %d: %v", rw.Seq, err)
	}
	return nil
}

// checkRewrites is the declaration rule: a function per declared payload
// version, none on a surface type.
func checkRewrites(rws map[int]RewriteFunc, version int, surface bool) error {
	if len(rws) == 0 {
		return nil
	}
	if surface {
		return fmt.Errorf("a surface type cannot declare a rewrite")
	}
	for v, fn := range rws {
		if v < 1 || v > version {
			return fmt.Errorf("a rewrite for version %d is outside 1..%d", v, version)
		}
		if fn == nil {
			return fmt.Errorf("the rewrite for version %d is nil", v)
		}
	}
	return nil
}
