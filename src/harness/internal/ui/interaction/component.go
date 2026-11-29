package interaction

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// GrantSource is where the strip reads a session's live grants: the grant
// table and the live agent of a session. Either may be missing (nil, false),
// and the strip is then not drawn.
type GrantSource func() (*approval.Grants, agent.Registry, bool)

// Source is the "interaction" topic (stream.EventInteraction, a State class).
// Each stream's always-on subscription draws every pending item of the "ui"
// channel in reg (only the stream's session's on a session stream) when it
// opens and as items arrive, and redraws an item it drew as the settled row
// once it settles, whichever tab answered. A session stream also draws the
// grant strip of the session's live incarnation and redraws it on each change
// of the grant table.
func Source(reg human.Registry, a *Answerer, grants GrantSource) stream.Source {
	return stream.Source{Topic: stream.EventInteraction, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				return nil
			}
			d := &drawer{reg: reg, a: a, sub: sub, drawn: map[human.ID]bool{}}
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
			d.items()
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

// drawer is one subscription's drawing; only its goroutine uses it. drawn
// holds the items it drew, true once drawn settled.
type drawer struct {
	reg   human.Registry
	a     *Answerer
	sub   stream.Subscription
	drawn map[human.ID]bool
	strip func()
}

func (d *drawer) items() {
	sid := d.sub.Session()
	for _, it := range d.reg.PendingAll() {
		if d.drawn[it.ID] || sid != "" && it.Session != sid {
			continue
		}
		b, settled, _, ok := d.a.Lookup(it.ID)
		if !ok || settled {
			continue
		}
		d.drawn[it.ID] = false
		d.sub.Replace("#"+Region(it.ID), func() (ui.SafeHTML, error) { return Pending(d.sub.Env(), b) })
	}
	for id, done := range d.drawn {
		if done {
			continue
		}
		if _, settled, why, _ := d.a.Lookup(id); settled {
			d.drawn[id] = true
			d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) { return Settled(d.sub.Env(), id, why) })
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
