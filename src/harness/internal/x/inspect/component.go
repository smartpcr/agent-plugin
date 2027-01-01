package inspect

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostinspect "github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// The components' catalogue names, and the paths of their pages. ProfilePath is
// x/inspect/profile's, whose form the index page draws while that route exists.
const (
	TreeName = "x.inspect.tree"
	HTTPName = "x.inspect.http"

	IndexPath   = "/debug"
	TreePath    = "/debug/tree"
	HTTPPath    = "/debug/http"
	ClearPath   = "/debug/http/clear"
	ProfilePath = "/debug/profile"

	// ProviderName is the tree's provider in host.inspect's directory.
	ProviderName = "ComponentTree"
)

// The defaults of the bounds.
const (
	DefaultMaxTreeNodes  = 2048
	DefaultMaxExchanges  = 2000
	DefaultMaxTotalBytes = 64 << 20
	DefaultMaxBodyBytes  = 64 << 10

	listed = 200 // the exchanges the HTTP page lists
)

// TreeConfig is x.inspect.tree's configuration.
type TreeConfig struct {
	// MaxTreeNodes (2048) bounds one snapshot.
	MaxTreeNodes int `json:"maxTreeNodes,omitempty"`
}

// HTTPConfig is x.inspect.http's configuration.
type HTTPConfig struct {
	// MaxExchanges (2000) and MaxTotalBytes (64 MiB) bound the ring; the oldest
	// exchanges go first.
	MaxExchanges  int `json:"maxExchanges,omitempty"`
	MaxTotalBytes int `json:"maxTotalBytes,omitempty"`
	// Bodies (false) keeps a masked prefix of each body, MaxBodyBytes (64 KiB) long.
	Bodies       bool `json:"bodies,omitempty"`
	MaxBodyBytes int  `json:"maxBodyBytes,omitempty"`
}

// Items are the catalogue items of the package.
func Items() []catalog.Item {
	return []catalog.Item{
		{Name: TreeName, Component: TreeComponent, Config: reflect.TypeFor[TreeConfig]()},
		{Name: HTTPName, Component: HTTPComponent, Config: reflect.TypeFor[HTTPConfig]()},
		{Name: LogName, Component: LogComponent, Config: reflect.TypeFor[LogConfig]()},
	}
}

// TreeComponent is x.inspect.tree: the index page, the component tree page and,
// where host.inspect is, the tree as one of its providers.
var TreeComponent = cordis.Define(TreeName, func(ctx *cordis.Context, cfg TreeConfig) error {
	if cfg.MaxTreeNodes < 0 {
		return fmt.Errorf("%s: maxTreeNodes must be positive", TreeName)
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	snapshot := func() treePage {
		//lint:ignore rootcall the page is the whole host's tree, which starts at the root; Snapshot only reads fiber state there and injects, listens to and registers nothing
		tree, truncated := Snapshot(ctx.Root(), cfg.MaxTreeNodes)
		store, _ := secret.Key.Lookup(ctx)
		maskErrors(&tree, masker{released: released(store)})
		p := treePage{Tree: tree, Truncated: truncated}
		p.join(ctx)
		if hasRoute(routes, settingsPath) {
			link(&p.Tree)
		}
		return p
	}
	if _, err := ctx.Inject([]string{hostinspect.Key.Name()}, func(ctx *cordis.Context) error {
		reg, err := hostinspect.Key.Get(ctx)
		if err != nil {
			return err
		}
		_, err = reg.Register(ctx, hostinspect.Provider{Name: ProviderName, Description: "The live component tree of this host",
			Methods: []hostinspect.Method{{Name: "tree", Description: "Every fiber with its entry, state, dependencies, services and effects",
				Read: func(hostinspect.Request) (any, error) { return snapshot(), nil }}}})
		return err
	}); err != nil {
		return err
	}
	if _, err := ctx.Inject([]string{stream.Key.Name()}, func(ctx *cordis.Context) error { return live(ctx, snapshot) }); err != nil {
		return err
	}
	_, err = routes.Handle(ctx,
		page(web.Route{Name: "debug.index", Pattern: IndexPath, Kind: web.Page, Access: access.Owner(), Handle: func(rq *web.Request) web.Response {
			v := indexPage{HTTP: hasRoute(routes, HTTPPath), Profile: hasRoute(routes, ProfilePath)}
			return web.PageView(indexView, v, title(rq, msg.InspectTitle))
		}}),
		page(web.Route{Name: "debug.tree", Pattern: TreePath, Kind: web.Page, Access: access.Owner(), Handle: func(rq *web.Request) web.Response {
			_ = rq.Tab().Watch(TreeTopic, TreeKey) // a page's first request has no tab: its #debug-tree-watch does
			if u := rq.URL(); u.Query().Get("watch") != "" {
				return web.NoContent()
			}
			v := snapshot()
			if wantsJSON(rq) {
				return answer(v)
			}
			return web.PageView(treeView, v, title(rq, msg.InspectTree))
		}}))
	return err
}, cordis.WithInject(web.Key.Name()))

// HTTPComponent is x.inspect.http: the ring, attached to egress for as long as the
// component lives, and its page.
var HTTPComponent = cordis.Define(HTTPName, func(ctx *cordis.Context, cfg HTTPConfig) error {
	if min(cfg.MaxExchanges, cfg.MaxTotalBytes, cfg.MaxBodyBytes) < 0 {
		return fmt.Errorf("%s: maxExchanges, maxTotalBytes and maxBodyBytes must be positive", HTTPName)
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	out, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	store, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	rec := NewRecorder(Options{MaxExchanges: cfg.MaxExchanges, MaxTotalBytes: cfg.MaxTotalBytes, MaxBodyBytes: cfg.MaxBodyBytes,
		Bodies: cfg.Bodies, Released: func() secret.Snapshot { return released(store) }})
	if _, err := ctx.Effect("x.inspect.http.observer", func() (cordis.Disposer, error) {
		detach := out.Attach(rec.Observe)
		return func() error { detach(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(rec)...)
	return err
}, cordis.WithInject(web.Key.Name(), egress.Key.Name(), secret.Key.Name()))

func released(s *secret.Store) secret.Snapshot {
	if s == nil {
		return secret.Snapshot{}
	}
	return s.Snapshot()
}

func maskErrors(n *Node, m masker) {
	if n.Err != "" {
		n.Err = m.text(n.Err)
	}
	for i := range n.Children {
		maskErrors(&n.Children[i], m)
	}
}

type httpQuery struct {
	ID uint64 `json:"id,omitempty"`
}

// Routes are the owner-only routes over rec: its page, one exchange by ?id=, and
// the action that clears it.
func Routes(rec *Recorder) []web.Route {
	return []web.Route{
		page(web.Route{Name: "debug.http", Pattern: HTTPPath, Kind: web.Page, Access: access.Owner(), Form: new(httpQuery), Handle: func(rq *web.Request) web.Response {
			q, _ := rq.Form().(*httpQuery)
			if q != nil && q.ID != 0 {
				e, ok := rec.Get(q.ID)
				switch {
				case !ok:
					return &web.Problem{Status: http.StatusNotFound, Detail: "exchange " + strconv.FormatUint(q.ID, 10) + " is not in the ring"}
				case wantsJSON(rq):
					return answer(e)
				}
				return web.PageView(exchangeView, e, title(rq, msg.InspectHTTP))
			}
			v := httpPage{Exchanges: rec.Recent(listed), Dropped: rec.Dropped(), Token: rq.Env().FormToken}
			if wantsJSON(rq) {
				return answer(v)
			}
			return web.PageView(httpView, v, title(rq, msg.InspectHTTP))
		}}),
		{Name: "debug.http.clear", Method: http.MethodPost, Pattern: ClearPath, Kind: web.Action, Access: access.Owner(),
			Handle: Owner(func(*web.Request) web.Response {
				rec.Clear()
				return web.Go(HTTPPath)
			})},
	}
}

// page is r as a GET answered to the owner alone. Its callers write the whole literal, name and
// kind on one line, because ui/usage's test finds the module's pages by it.
func page(r web.Route) web.Route {
	r.Method, r.Handle = http.MethodGet, Owner(r.Handle)
	return r
}

// Owner is h for the owner alone; every other principal is answered 403, whatever
// the access policy says.
func Owner(h func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "the inspector is the owner's"}
		}
		return h(rq)
	}
}

func title(rq *web.Request, key msg.Key) ui.Page {
	return ui.Page{Title: rq.Env().T(ui.MsgKey(key))}
}

func wantsJSON(rq *web.Request) bool { return cmp.Or(rq.Header("Accept"), "*/*") == "application/json" }

func answer(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}
