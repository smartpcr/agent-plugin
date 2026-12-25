// Package stream is area A19's event stream hub (docs/harness/areas/api.md §6.1,
// §6.2, DH-ADR-API-4; architecture.md §4.3, C60). A component registers a topic as
// an effect of its own fiber, so unloading it removes the topic. A stream is one
// connection of one tab: it attaches the sources (listeners first, then their
// baselines), writes the journal it pulls in seq order, the latest value of each
// region and the coalesced live tail, and draws through the Renderer only (rule 6).
// Tabs and their interests are memory only, so after a restart a tab is unknown
// and its stream sends reset first; session.follow resumes from the cursor the
// page carries (Last-Event-ID or after=), and resets past ReplayLimit missed
// events or a cursor beyond the log (architecture.md F5).
package stream

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Name is the catalogue name of Component.
const Name = "host.stream"

// Key is the hub.
var Key = cordis.NewServiceKey[Hub]("host.stream")

// Class is how a topic recovers after a gap (api.md §6.2).
type Class int

const (
	// State is a complete baseline, then whole replacements per region.
	State Class = iota
	// Notice may be dropped.
	Notice
	// Journal is every item once, in order, resumed from a cursor.
	Journal
)

// The SSE event names: a closed set (architecture.md §5.4).
const (
	EventSession     = "session"
	EventLive        = "live"
	EventInteraction = "interaction"
	EventShell       = "shell"
	EventView        = "view"
	EventNotice      = "notice"
	EventReset       = "reset"
	EventPark        = "park"
	EventRevoked     = "revoked"
	EventAttention   = "attention"
)

// Event is one named SSE event. A session event's ID is "<sid>:<seq>" and its
// Record is the journal record the renderer draws; Data is the drawn OOB HTML.
type Event struct {
	Name   string
	ID     string
	Data   ui.SafeHTML
	Record event.Record
}

// Source is one topic a component offers.
type Source struct {
	Topic string
	Class Class
	// Access is checked when a stream attaches the source, under the action
	// "stream.<Topic>"; the zero rule cannot register.
	Access access.Rule
	// Resources resolves the resources an On rule is decided on for one
	// subscription's key ("" for the always-on one), so each interest is decided
	// on its own session or directory. An On rule with a From requires it; nil
	// with a bare On() decides on the global resource. An error attaches nothing.
	Resources func(ctx context.Context, key string) ([]access.Resource, error)
	// Open attaches the source to one subscription: it starts its listeners, which
	// end with sub.Context(), then sends its baseline through sub.Replace. It runs
	// on the stream's writer, once per stream with Key "" and once per interest
	// of the tab in Topic with the interest's Key. Nil attaches nothing.
	Open func(sub Subscription) error
}

// Subscription is one source attached to one stream. Its methods are safe from
// any goroutine; nothing a source calls waits for the browser.
type Subscription interface {
	// Context ends when the stream closes or the interest is unwatched.
	Context() context.Context
	Principal() access.Principal
	Env() ui.Req
	// Key is the interest's key; "" for the stream's always-on subscription.
	Key() string
	// Session is the session a session stream shows; "" on any other stream.
	Session() session.ID
	// Delivered is the seq of the last journal record the stream wrote to the
	// browser, and false before it wrote one.
	Delivered() (event.Seq, bool)
	// Replace sets region's next value: the latest wins and render runs when it is
	// written. A region has one writer: the first subscription to replace it on a
	// stream owns it, and another's Replace is dropped.
	Replace(region string, render func() (ui.SafeHTML, error))
	// Notify queues a notice event (Name "" is EventNotice); dropped when the
	// queue is full.
	Notify(ev Event)
}

// Attention reports whether sub is on the tab-less attention stream (GET
// /events/attention), the one stream per browser that carries EventAttention.
// A subscription without an OnAttention method is on no attention stream.
func Attention(sub Subscription) bool {
	a, ok := sub.(interface{ OnAttention() bool })
	return ok && a.OnAttention()
}

// Registered is one registered source's topic and the fiber whose effect
// registered it.
type Registered struct {
	Topic string
	Owner *cordis.Fiber
}

// Hub is the stream hub.
type Hub interface {
	// Register adds s as an effect of owner; a topic is registered once.
	Register(owner *cordis.Context, s Source) error
	// Topics are the registered topics, sorted.
	Topics() []string
	// Sources are the registered topics with the fiber that registered each,
	// sorted by topic (host.inventory).
	Sources() []Registered
	// SetRenderer installs the renderer of journal events and the live tail; nil
	// removes it, and every journal event is then the hub's placeholder.
	SetRenderer(r Renderer)
	// NewTab mints a tab for p, at the first render of a page.
	NewTab(p access.Principal) *Tab
	// Tab is the known tab id of p.
	Tab(id string, p access.Principal) (*Tab, bool)
	// Connect opens a stream; it writes until the context ends or it is closed.
	Connect(ctx context.Context, rq Request) (*Connection, error)
	// Frame delivers a live frame (C65) to the streams of its session.
	Frame(f agent.StreamFrame)
	// Recheck re-decides the sources of p's open streams (nil: every stream), on
	// access.Changed: each stream drops its subscriptions and attaches again what
	// p may still see, so the baselines are re-sent without what was revoked.
	Recheck(p *access.Principal)
}

// Options are the hub's collaborators; every field is optional.
type Options struct {
	// Config holds the stream limits; zero fields take web's defaults.
	Config web.Config
	// Access decides an On rule of a source; nil is the owner-only service.
	Access access.Service
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Log reports a renderer or source failure; nil discards it.
	Log func(format string, args ...any)
}

// hub is the source table, the tabs and the open streams.
type hub struct {
	opts Options
	cfg  web.Config

	mu       sync.Mutex
	sources  map[string]*Source
	owners   map[*Source]*cordis.Fiber // each registered source's owner (host.inventory)
	tabs     map[string]*Tab
	conns    map[*Connection]struct{}
	renderer Renderer
	logged   map[string]bool
	// logOrder is logged's keys oldest first, so the set stays within logKeep.
	logOrder []string
	live     map[session.ID]*attempt
	// opens are the times each tab id opened a stream within ReconnectWindow.
	opens map[string][]time.Time
	// serial orders streams that started at the same instant.
	serial uint64
}

// New returns an empty hub.
func New(opts ...Options) Hub {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	return newHub(o)
}

// newHub is New's hub over o, with the nil Access, Now and Log defaulted.
func newHub(o Options) *hub {
	if o.Access == nil {
		o.Access = access.NewService(nil)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	return &hub{opts: o, cfg: o.Config.WithDefaults(), sources: map[string]*Source{}, owners: map[*Source]*cordis.Fiber{},
		tabs:  map[string]*Tab{},
		conns: map[*Connection]struct{}{}, logged: map[string]bool{}, live: map[session.ID]*attempt{},
		opens: map[string][]time.Time{}}
}

func (h *hub) Register(owner *cordis.Context, s Source) error {
	if s.Topic == "" {
		return errors.New("stream: a source needs a topic")
	}
	if s.Access.IsZero() {
		return fmt.Errorf("stream: source %q has no access rule", s.Topic)
	}
	if s.Access.Kind() == access.RuleOn && len(s.Access.From()) > 0 && s.Resources == nil {
		return fmt.Errorf("stream: source %q decides on resources but has no Resources", s.Topic)
	}
	_, err := owner.Effect("stream source "+s.Topic, func() (cordis.Disposer, error) {
		src := &s
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.sources[s.Topic]; ok {
			return nil, fmt.Errorf("stream: topic %q is already registered", s.Topic)
		}
		h.sources[s.Topic] = src
		h.owners[src] = owner.Fiber()
		// Posted under the lock, so each stream sees registrations and disposals in
		// order: an open stream attaches the new source, and a disposal detaches
		// every subscription of it and frees the regions it wrote.
		for c := range h.conns {
			c.post(func() { c.attachSource(src) })
		}
		return func() error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.sources[s.Topic] == src {
				delete(h.sources, s.Topic)
			}
			delete(h.owners, src)
			for c := range h.conns {
				c.post(func() { c.detachSource(src) })
			}
			return nil
		}, nil
	})
	return err
}

func (h *hub) Sources() []Registered {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Registered, 0, len(h.sources))
	for t, s := range h.sources {
		out = append(out, Registered{Topic: t, Owner: h.owners[s]})
	}
	slices.SortFunc(out, func(a, b Registered) int { return cmp.Compare(a.Topic, b.Topic) })
	return out
}

func (h *hub) Topics() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.sources))
	for t := range h.sources {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

func (h *hub) SetRenderer(r Renderer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.renderer = r
}

func (h *hub) currentRenderer() Renderer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.renderer
}

// logKeep bounds the failures logOnce remembers; the oldest is forgotten first.
const logKeep = 1024

// logOnce logs a failure once per key (session, seq and kind), remembering at
// most logKeep keys.
func (h *hub) logOnce(key, format string, args ...any) {
	h.mu.Lock()
	seen := h.logged[key]
	if !seen {
		h.logged[key] = true
		h.logOrder = append(h.logOrder, key)
		if len(h.logOrder) > logKeep {
			delete(h.logged, h.logOrder[0])
			h.logOrder = slices.Delete(h.logOrder, 0, 1)
		}
	}
	h.mu.Unlock()
	if !seen {
		h.opts.Log(format, args...)
	}
}

// allows decides rule for p on action over rs: Public admits everyone, Admitted
// every peer that is not RoleOnly, Owner the owner, and On asks the access service; the zero rule
// admits no one. As in host/web's decide, Admitted means a peer is present:
// host.auth puts a principal on every admitted peer, so only a request without
// one carries the zero principal.
func (h *hub) allows(ctx context.Context, rule access.Rule, p access.Principal, action string, rs []access.Resource) bool {
	switch rule.Kind() {
	case access.RulePublic:
		return true
	case access.RuleAdmitted:
		return p != access.Principal{} && !p.RoleOnly()
	case access.RuleOwner:
		return p.IsOwner()
	case access.RuleOn:
		return h.opts.Access.Decide(ctx, p, action, rs).Allowed
	}
	return false
}

// webTabs is the hub's tab table as host/web reaches it from rq.Tab.
type webTabs struct{ h *hub }

func (w webTabs) Tab(id string, p access.Principal) (web.Tab, bool) {
	t, ok := w.h.Tab(id, p)
	if !ok {
		return nil, false
	}
	return t, true
}

func (w webTabs) NewTab(p access.Principal) web.Tab { return w.h.NewTab(p) }

// Component is host.stream: it provides the hub under Key, beside the route table
// its stream routes join and the access service that checks every subscription.
// It installs the hub's tabs on the route table, so rq.Tab reaches them, feeds
// the hub the agents' live frames, and re-checks the open streams on
// access.Changed.
// It registers the stream routes on the table: stream.events, session.follow,
// over the session store the tree provides when a stream opens, and
// stream.attention.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	h := newHub(Options{Config: cfg.over(routes.Config()), Access: acc})
	if _, err := ctx.Effect("stream tabs", func() (cordis.Disposer, error) {
		routes.SetTabs(webTabs{h})
		return func() error { routes.SetTabs(nil); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := agent.Streamed.On(ctx, func(_ *cordis.Context, f agent.StreamFrame) error {
		h.Frame(f)
		return nil
	}); err != nil {
		return err
	}
	if _, err := access.Changed.On(ctx, func(_ *cordis.Context, c access.Change) error {
		h.Recheck(c.Principal)
		return nil
	}); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, h.routes(func() (Journals, bool) { return treeJournals(ctx) })...); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, Hub(h))
	return err
}, cordis.WithInject(web.Key.Name(), access.Key.Name()))

// treeJournals reads the journals of the session store the tree provides now.
func treeJournals(ctx *cordis.Context) (Journals, bool) {
	st, ok := session.StoreKey.Lookup(ctx)
	if !ok || st == nil {
		return nil, false
	}
	return queryJournals{query.New(st)}, true
}

// queryJournals are the journals session/query follows.
type queryJournals struct{ q *query.Service }

func (j queryJournals) Head(ctx context.Context, id session.ID) (event.Seq, error) {
	return j.q.Head(ctx, id)
}

func (j queryJournals) Follow(ctx context.Context, id session.ID, from event.Seq) (Follower, error) {
	f, err := j.q.Follow(ctx, id, from)
	if err != nil {
		return nil, err
	}
	return f, nil
}
