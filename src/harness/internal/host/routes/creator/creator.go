// Package creator is the "Create your plugin" route (DH-D-UISIDE-9): it opens a
// session with the creator agent preset and a first draft. The route is absent
// while the preset registry has no usable preset of that name, so without it the
// More menus and the session panel draw no such item.
package creator

import (
	"context"
	"net/http"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Name is the component's catalogue name.
const Name = "host.routes.creator"

// Preset is the agent preset the session is opened with.
const Preset = "creator"

// Deps are the services the route calls, looked up on each request.
type Deps struct {
	Commands   func() (conversation.Commands, bool)
	Workspaces func(ctx context.Context) (*workspace.Registry, error)
	// Draft stores text as the new session's draft; nil stores none.
	Draft func(ctx context.Context, who access.Principal, id session.ID, text string) error
	Log   func(format string, args ...any)
	// Ready reports whether the creator preset can be used now; while it cannot,
	// the route is absent. nil is always.
	Ready func() bool
}

type createForm struct {
	// Workspace is a registered workspace's id; "" is the first in the owner's
	// order.
	Workspace string `json:"workspace,omitempty"`
}

// Route is plugins.create, the owner's only.
func Route(d Deps) web.Route {
	return web.Route{Name: entries.RouteCreate, Method: http.MethodPost, Pattern: "/plugins/create", Kind: web.Action,
		Access: access.Owner(), Form: &createForm{}, Handle: d.create,
		Absent: func() bool { return d.Ready != nil && !d.Ready() }}
}

func (d Deps) create(rq *web.Request) web.Response {
	ctx := rq.Context()
	fail := func(err error) web.Response {
		p := conversation.ProblemOf(err, rq.Env().Lang)
		if p.Status == http.StatusInternalServerError && d.Log != nil {
			d.Log("routes/creator: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
		}
		return p
	}
	f, bad := web.FormAs[*createForm](rq)
	if bad != nil {
		return bad
	}
	cmds, ok := d.Commands()
	if !ok {
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the conversation commands are not running", RetryAfter: 1}
	}
	reg, err := d.Workspaces(ctx)
	if err != nil {
		return fail(err)
	}
	var list []workspace.Workspace
	if reg != nil {
		if list, err = reg.List(ctx); err != nil {
			return fail(err)
		}
	}
	var w *workspace.Workspace
	for i := range list {
		if f.Workspace == "" || list[i].ID == f.Workspace {
			w = &list[i]
			break
		}
	}
	if w == nil {
		return &web.Problem{Status: http.StatusConflict, Key: msg.CreatorNoWorkspace}
	}
	c, err := cmds.Create(ctx, conversation.CreateRequest{Workspace: w.Path, Preset: Preset})
	if err != nil {
		return fail(err)
	}
	if err := reg.Attach(ctx, w.ID, c.Session); err != nil {
		return fail(err)
	}
	if d.Draft != nil {
		if err := d.Draft(ctx, rq.Principal(), c.Session, rq.Env().T(msg.CreatorDraft)); err != nil && d.Log != nil {
			d.Log("routes/creator: draft of %s: %v", c.Session, err)
		}
	}
	return web.Go("/sessions/" + url.PathEscape(string(c.Session)))
}

// Component is host.routes.creator.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	presets, err := agentpreset.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(Deps{
		// The presets are entries of their own, declared after this one may have
		// loaded, and wait for host services.
		Ready: func() bool {
			in, err := presets.Resolve(Preset)
			return err == nil && in.Broken == ""
		},
		Commands: func() (conversation.Commands, bool) { return conversation.Key.Lookup(ctx) },
		Workspaces: func(rc context.Context) (*workspace.Registry, error) {
			db, ok := kv.DBKey.Lookup(ctx)
			if !ok || db == nil {
				return nil, nil
			}
			return workspace.Open(rc, db, workspace.WithChanged(func(c workspace.Change) { workspace.Changed.Notify(ctx, c) }))
		},
		Draft: func(rc context.Context, who access.Principal, id session.ID, text string) error {
			s, ok := composer.Key.Lookup(ctx)
			if !ok || s == nil {
				return nil
			}
			cur, err := s.Get(rc, who, id)
			if err != nil || cur.Text != "" {
				return err
			}
			_, err = s.Save(rc, who, id, text, cur.Rev, "")
			return err
		},
		Log: ctx.Logger().Errorf,
	}))
	return err
}, cordis.WithInject(agentpreset.Key.Name(), web.Key.Name()))
