// Package local is the in-process child provider (DH-D-SUBAGENT-4, C122): a
// child agent run in this process, begun fresh (Spawn) or forked from the
// completed-turn prefix of its creator's log (Fork, 23.6). The manager binds
// every local child Via its creator and caps its sandbox at its creator's
// mode; there is no remote child (NG-M4-9).
package local

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Spawn is the fresh child: its log begins empty.
func Spawn() subagent.Preparer { return spawn{} }

type spawn struct{}

// local is what an in-process child can do: it keeps a durable session, takes a
// preset and a model and asks through its creator's answerer.
var local = subagent.Capabilities{Continuable: true, Preset: true, ModelOptions: true, CanAsk: true}

func (spawn) Capabilities() subagent.Capabilities { return local }

func (spawn) Prepare(context.Context, subagent.PrepareRequest) (subagent.Seed, error) {
	return subagent.Seed{Kind: subagent.KindSpawn}, nil
}

// Fork is the forked child: its log begins with its creator's events through
// the creator's last durable completed turn, so the child inherits the
// conversation so far and its own task follows it. A creator with no
// completed turn has nothing to fork.
func Fork(sessions session.Service) subagent.Preparer { return fork{sessions} }

type fork struct{ sessions session.Service }

func (fork) Capabilities() subagent.Capabilities {
	c := local
	c.InheritsContext = true
	return c
}

func (f fork) Prepare(ctx context.Context, r subagent.PrepareRequest) (subagent.Seed, error) {
	if r.Creator.IsZero() {
		return subagent.Seed{}, fmt.Errorf("local: a fork needs a creator")
	}
	src := r.Creator.Session
	var rs session.ReadSession
	if s, ok := f.sessions.Get(src); ok {
		rs = s
	} else {
		s, done, err := f.sessions.OpenRead(ctx, src)
		if err != nil {
			return subagent.Seed{}, err
		}
		defer done()
		rs = s
	}
	through, ok, err := lastTurnEnd(ctx, rs)
	if err != nil {
		return subagent.Seed{}, err
	}
	if !ok {
		return subagent.Seed{}, fmt.Errorf("local: creator %q has no completed turn to fork", src)
	}
	return subagent.Seed{Kind: subagent.KindFork, ForkOf: src, Through: through}, nil
}

// lastTurnEnd is the seq of the last durable turn end of s.
func lastTurnEnd(ctx context.Context, s session.ReadSession) (event.Seq, bool, error) {
	evs, err := s.Read(ctx, 0, 0)
	if err != nil {
		return 0, false, err
	}
	durable := s.Durable()
	for i := len(evs) - 1; i >= 0; i-- {
		if e := evs[i]; e.Type() == event.TurnEndType.Name() && e.Seq() < durable {
			return e.Seq(), true, nil
		}
	}
	return 0, false, nil
}
