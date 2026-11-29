package interaction

import (
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// GrantSource is where the strip reads a session's live grants: the grant
// table and the live agent of a session. Either may be missing (nil, false),
// and the strip is then not drawn.
type GrantSource func() (*approval.Grants, agent.Registry, bool)

// Source is the "interaction" topic (stream.EventInteraction, a State class).
// Each stream's always-on subscription sends as its baseline the whole
// #interactions region (List): the settled items the answerer remembers and
// every pending item of the "ui" channel in reg (on a session stream only
// those listed in that session's region: its own agent's and its subagents',
// by their root). It then appends each item that arrives and redraws an item
// it drew as the settled row once it settles, whichever tab answered. A
// reconnect attaches again and so replaces the region whole. A session stream
// also draws the grant strip of the session's live incarnation and redraws it
// on each change of the grant table.
func Source(reg human.Registry, a *Answerer, grants GrantSource) stream.Source {
	return stream.Source{Topic: stream.EventInteraction, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				return nil
			}
			d := &drawer{reg: reg, a: a, sub: sub, drawn: map[human.ID]*slot{}}
			changed := a.Changed()
			var grantChanged chan struct{}
			if sub.Session() != "" && grants != nil {
				if g, agents, ok := grants(); ok && g != nil {
					grantChanged = make(chan struct{}, 1)
					cancel := g.Subscribe(func() {
						select {
						case grantChanged <- struct{}{}:
						default:
						}
					})
					d.strip = func() { d.drawStrip(g, agents) }
					go func() { <-sub.Context().Done(); cancel() }()
				}
			}
			d.baseline()
			if d.strip != nil {
				d.strip()
			}
			go func() {
				for {
					select {
					case <-sub.Context().Done():
						return
					case <-changed:
						changed = a.Changed()
						d.items()
					case <-grantChanged:
						d.strip()
					}
				}
			}()
			return nil
		}}
}

// drawer is one subscription's drawing; only its goroutine changes drawn.
// drawn holds a slot for every item it drew, so an item is drawn pending once.
type drawer struct {
	reg   human.Registry
	a     *Answerer
	sub   stream.Subscription
	drawn map[human.ID]*slot
	strip func()
}

// slot is one drawn item's region. sent is set by the render that writes the
// pending form to the tab; the stream coalesces a region to its latest value,
// so an item settled before its form went out is appended settled instead of
// replacing an element the tab never had.
type slot struct {
	settled bool
	sent    atomic.Bool
}

// rooter is the human registry's Root (registry.go): the agent at the end of
// a Via chain.
type rooter interface {
	Root(agent.Ref) (agent.Ref, bool)
}

// root is the session whose region lists it: its agent's root's, so a
// subagent's request is listed in the root session's region; its own when the
// chain has no root.
func (d *drawer) root(it human.Item) session.ID {
	if r, ok := d.reg.(rooter); ok {
		if ref, ok := r.Root(it.To.Agent); ok {
			return ref.Session
		}
	}
	return it.Session
}

// baseline replaces the whole interaction region with what the session may
// show now: the settled items the answerer remembers (at most keepBaseline,
// the latest) and every pending item, each drawn once. Every attachment sends
// it, so a reconnected tab whose page kept its region loses a row drawn twice
// and the form of an item settled while it was away.
func (d *drawer) baseline() {
	sid := d.sub.Session()
	var rows, settled []Row
	for _, r := range d.a.Recent() {
		if sid == "" || r.Item.Root == sid {
			settled = append(settled, r)
		}
	}
	if len(settled) > keepBaseline {
		settled = settled[len(settled)-keepBaseline:]
	}
	for _, r := range settled {
		s := &slot{settled: true}
		s.sent.Store(true)
		d.drawn[r.Item.ID] = s
		rows = append(rows, r)
	}
	for _, it := range d.pending() {
		s := &slot{}
		s.sent.Store(true)
		d.drawn[it.ID] = s
		rows = append(rows, Row{Item: it})
	}
	d.sub.Replace("#"+Container, func() (ui.SafeHTML, error) { return List(d.sub.Env(), rows) })
}

// keepBaseline is the most settled rows a baseline lists.
const keepBaseline = 20

// pending is each pending item of the region the drawer has not drawn yet, as
// drawn by the answerer, with the root that lists it noted.
func (d *drawer) pending() []Item {
	sid := d.sub.Session()
	var out []Item
	for _, it := range d.reg.PendingAll() {
		if _, seen := d.drawn[it.ID]; seen {
			continue
		}
		root := d.root(it)
		if sid != "" && root != sid {
			continue
		}
		b, settled, ok := d.a.rooted(it.ID, root)
		if !ok || settled {
			continue
		}
		out = append(out, b)
	}
	return out
}

func (d *drawer) items() {
	for _, b := range d.pending() {
		s := &slot{}
		d.drawn[b.ID] = s
		d.sub.Replace("#"+Region(b.ID), func() (ui.SafeHTML, error) {
			s.sent.Store(true)
			return Pending(d.sub.Env(), b)
		})
	}
	for id, s := range d.drawn {
		if s.settled {
			continue
		}
		if _, settled, why, _ := d.a.Lookup(id); settled {
			s.settled = true
			d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) {
				return Settled(d.sub.Env(), id, why, !s.sent.Swap(true))
			})
		}
	}
}

func (d *drawer) drawStrip(g *approval.Grants, agents agent.Registry) {
	sid := d.sub.Session()
	var list []approval.Grant
	if ag, ok := agents.Get(sid); ok {
		list = g.List(ag.Ref())
	}
	d.sub.Replace("#"+StripID, func() (ui.SafeHTML, error) { return Strip(d.sub.Env(), sid, list) })
}

// Name is the component's catalogue name; GrantsName the grant notices'.
const (
	Name       = "ui.interaction"
	GrantsName = "ui.interaction.grants"
)

// Component is ui.interaction: it registers a fresh Answerer as the human
// registry's "ui" answerer and its Source with the stream hub, reading grants
// from the approval service and the live agents when they are loaded.
// Unloading it settles the items it holds unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := human.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	a := NewAnswerer()
	if _, err := reg.RegisterAnswerer(ctx, Channel, a); err != nil {
		return err
	}
	return hub.Register(ctx, Source(reg, a, func() (*approval.Grants, agent.Registry, bool) {
		svc, ok := approval.Key.Lookup(ctx)
		if !ok || svc == nil || svc.Grants() == nil {
			return nil, nil, false
		}
		agents, ok := agent.Agents.Lookup(ctx)
		return svc.Grants(), agents, ok && agents != nil
	}))
}, cordis.WithInject(human.Key.Name(), stream.Key.Name()))

// GrantsComponent is ui.interaction.grants: it registers GrantDef with the
// tree's transcript service (C79), so each grant/created and grant/ended is
// drawn in the transcript.
var GrantsComponent = cordis.Define(GrantsName, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := transcript.Key.Get(ctx)
	if err != nil {
		return err
	}
	return svc.Register(ctx, GrantDef())
}, cordis.WithInject(transcript.Key.Name()))
