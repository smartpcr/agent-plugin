// Package bind keeps the change requests a session works on (DH-D-XFORGE-5,
// C211): it reads the settled shell calls of the session, appends one
// forge/binding event per change request found and folds those events into the
// session's list, which so survives resume and fork without the rules that made
// it (DH-ADR-XFORGE-4). It runs no command and asks a code host only which
// change requests a pushed branch heads.
package bind

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Action is what a forge/binding event says of its change request.
type Action string

// The actions: a shell call created or named it, a branch lookup found it, or
// the user tracked or dismissed it.
const (
	Created    Action = "created"
	Referenced Action = "referenced"
	Discovered Action = "discovered"
	Tracked    Action = "tracked"
	Dismissed  Action = "dismissed"
)

// Payload is forge/binding.
type Payload struct {
	Action Action `json:"action"`
	// URL is the change request's canonical web address.
	URL string `json:"url"`
	// CallID is the shell call that is the evidence; empty for the user's own
	// actions and for a lookup no call caused.
	CallID string `json:"call_id,omitempty"`
}

func validPayload(p Payload) error {
	if !strings.HasPrefix(p.URL, "https://") {
		return errors.New("forge/binding: url is not a web address")
	}
	switch p.Action {
	case Created, Referenced:
		if p.CallID == "" {
			return fmt.Errorf("forge/binding: %s needs the call it is read from", p.Action)
		}
	case Discovered:
	case Tracked, Dismissed:
		if p.CallID != "" {
			return fmt.Errorf("forge/binding: %s is the user's, not a call's", p.Action)
		}
	default:
		return fmt.Errorf("forge/binding: action %q is not one of the closed set", p.Action)
	}
	return nil
}

// Type is forge/binding: durable, log-only, and ignorable by a reader that does
// not declare it.
var Type = event.MustDefine(event.Default(), event.Spec[Payload]{Name: "forge/binding", Version: 1,
	Ignorable: true, Detached: true, NoSources: true, Validate: validPayload})

// FoldKey is the key of the bindings fold.
const FoldKey = "forge.bindings"

// Binding is one change request of a session, as first bound: later evidence
// changes neither Action nor CallID.
type Binding struct {
	URL       string    `json:"url"`
	Action    Action    `json:"action"`
	CallID    string    `json:"call_id,omitempty"`
	Seq       event.Seq `json:"seq"`
	Dismissed bool      `json:"dismissed,omitempty"`
}

// Bindings is the fold's state, in the order bound.
type Bindings []Binding

func (b Bindings) index(url string) int {
	return slices.IndexFunc(b, func(x Binding) bool { return x.URL == url })
}

// Fold is forge.bindings. It reads forge/binding events only. A dismissed
// change request stays, hidden, so that no later evidence shows it again; only
// tracking it does.
func Fold() views.Definition[Bindings] {
	return views.Definition[Bindings]{Key: FoldKey, Version: 1, Stored: true, Types: []string{Type.Name()},
		Init: func(session.Header) Bindings { return nil },
		Apply: func(b Bindings, ev event.Event) (Bindings, bool) {
			p, err := Type.As(ev)
			if err != nil {
				return b, false
			}
			i := b.index(p.URL)
			switch {
			case i < 0 && p.Action == Dismissed:
				return b, false
			case i < 0:
				return append(slices.Clip(b), Binding{URL: p.URL, Action: p.Action, CallID: p.CallID, Seq: ev.Seq()}), true
			case p.Action == Dismissed && !b[i].Dismissed, p.Action == Tracked && b[i].Dismissed:
				b = slices.Clone(b)
				b[i].Dismissed = p.Action == Dismissed
				return b, true
			}
			return b, false
		}}
}
