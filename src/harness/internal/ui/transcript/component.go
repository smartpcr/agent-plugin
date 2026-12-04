package transcript

import (
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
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
// hub's renderer as an effect, so unloading it uninstalls it. It is a build
// catalogue item (boot/builtin UI) and the web bundle composes it after
// host.stream, so host.routes.sessions finds Key in the assembled host.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	t := &tree{ctx: ctx}
	s := New(Options{Query: t.query, DB: func() (kv.DB, bool) { return kv.DBKey.Lookup(ctx) }, Page: cfg.page(), Warn: ctx.Logger().Warnf, Known: t.known})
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
	return err
}, cordis.WithInject(stream.Key.Name()))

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

// known is text with the values the tree's secret store has released masked;
// without a store, text as it is.
func (t *tree) known(text string) string {
	if st, ok := secret.Key.Lookup(t.ctx); ok && st != nil {
		return st.MaskString(text)
	}
	return text
}
