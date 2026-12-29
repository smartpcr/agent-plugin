package transcript

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "ui.transcript"

// Config bounds the session page's first transcript page; a zero field takes
// host.conversation's default (50 messages across 2 turns, at most 500).
type Config struct {
	PageMinMessages int `json:"pageMinMessages,omitempty"`
	PageMinTurns    int `json:"pageMinTurns,omitempty"`
	PageMaxMessages int `json:"pageMaxMessages,omitempty"`
}

func (c Config) page() conversation.Config {
	return conversation.Config{PageMinMessages: c.PageMinMessages, PageMinTurns: c.PageMinTurns, PageMaxMessages: c.PageMaxMessages}
}

// Key is where the component provides its Service.
var Key = cordis.NewServiceKey[*Service]("ui.transcript")

// Component is ui.transcript: it provides a Service over the tree's session
// store and storage.db, read on each call, and installs it as the stream
// hub's renderer as an effect, so unloading it uninstalls it. It registers the
// remote-image routes (remoteimage.load, remoteimage.image) on host.web. It is a build
// catalogue item (boot/builtin UI) and the web bundle composes it after
// host.stream, so host.routes.sessions finds Key in the assembled host.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	t := &tree{ctx: ctx}
	fb := feedbackui.Deps{Service: func() (*feedback.Service, bool) { return feedback.Key.Lookup(ctx) },
		Can: feedbackui.AccessCan(func() (access.Service, bool) { return access.Key.Lookup(ctx) }), Log: ctx.Logger().Warnf,
		Uploads: func() (feedbackui.Uploads, bool) {
			u, ok := upload.Key.Lookup(ctx)
			return u, ok && u != nil
		},
		Identity: func(rc context.Context) string {
			if u, ok := upload.Key.Lookup(ctx); ok && u != nil {
				return u.Installation(rc)
			}
			return ""
		}}
	s := New(Options{Query: t.query, DB: func() (kv.DB, bool) { return kv.DBKey.Lookup(ctx) }, Page: cfg.page(), Warn: ctx.Logger().Warnf, Known: t.known,
		Footer: func(env ui.Req, sid string) func(int64) (ui.SafeHTML, error) {
			return fb.Controls(context.Background(), env, sid)
		},
		CanLoadImage: func(env ui.Req, sid string) bool {
			return fb.Can(context.Background(), access.Principal{Kind: env.Principal.Kind, ID: env.Principal.ID}, remoteimage.RouteLoad, sid)
		},
		Redraw: func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
			return fb.Redraw(context.Background(), env, sid, ev)
		}})
	// The components load side by side, so the shell can come after the
	// transcript; a build without one draws no feedback button and no settled
	// reasoning.
	header := feedbackui.Header(fb) // before the scope below, which runs beside this one
	joined, err := ctx.Apply(Name, func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		if err := sh.Declare(ctx, shell.Region{Name: RegionReasoningBody, Kind: shell.Wrap,
			Doc: "Each settled reasoning block's body; scope key <seq>:<block>, data transcript.ReasoningBlock, inner the reasoning partial."}); err != nil {
			return err
		}
		if _, err := ctx.Effect("reasoning region", func() (cordis.Disposer, error) {
			s.region.use(sh)
			return func() error { s.region.use(nil); return nil }, nil
		}); err != nil {
			return err
		}
		return sh.Contribute(ctx, header)
	}, shell.Key.Name())
	if err != nil {
		return err
	}
	// With the shell already there, the region is declared before Key is provided.
	if _, ok := shell.Key.Lookup(ctx); ok {
		if err := joined.Wait(); err != nil {
			return err
		}
	}
	if _, err := Key.Provide(ctx, s); err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = ctx.Effect("stream renderer", func() (cordis.Disposer, error) {
		hub.SetRenderer(s)
		return func() error { hub.SetRenderer(nil); return nil }, nil
	})
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, remoteimage.Routes(remoteimage.Deps{Message: s.AssistantText, Fetch: t.fetch, Log: ctx.Logger().Warnf})...)
	if err != nil {
		return err
	}
	// The feedback routes check the message a form names against this
	// service's transcript; without the check they refuse every change.
	fb.Message = s.AssistantText
	_, err = routes.Handle(ctx, feedbackui.Routes(fb)...)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, feedbackui.SessionRoutes(fb)...)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, s.Routes()...)
	return err
}, cordis.WithInject(stream.Key.Name(), web.Key.Name()))

// tree reads the tree's session store, one query service per store.
type tree struct {
	ctx *cordis.Context

	mu sync.Mutex
	st store.Store
	q  *query.Service
}

func (t *tree) query() (*query.Service, bool) {
	st, ok := session.StoreKey.Lookup(t.ctx)
	if !ok || st == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.q == nil || t.st != st {
		t.st, t.q = st, query.New(st)
	}
	return t.q, true
}

// fetch is the remote-image fetcher over the tree's egress service and
// sharing gate, read on each load; none while either is missing.
func (t *tree) fetch() (remoteimage.Fetch, bool) {
	e, ok := egress.Key.Lookup(t.ctx)
	if !ok || e == nil {
		return nil, false
	}
	g, ok := sharing.Key.Lookup(t.ctx)
	if !ok || g == nil {
		return nil, false
	}
	return remoteimage.Egress(e, httpfetch.GatePermits(g), nil, guard.Policy{}), true
}

// known is text with the values the tree's secret store has released masked;
// without a store, text as it is.
func (t *tree) known(text string) string {
	if st, ok := secret.Key.Lookup(t.ctx); ok && st != nil {
		return st.MaskString(text)
	}
	return text
}
