package product

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.product"

// The routes of DH-D-WEBAPP-4/5 (app-web.md §6.2).
const (
	AboutPath   = "/about"
	StopPath    = "/host/stop"
	BrowserPath = "/settings/this-browser"
	// NotifyCookie is the per-browser notification choice: "on" or absent. It
	// is not HttpOnly: the island sets it after the browser granted permission.
	NotifyCookie = "dsh-notify"
	// NotifyTag is the island that asks for permission and sends the test.
	NotifyTag = "dsh-notify"
	// AskWait is how long the stop page waits for the work summary; no answer
	// by then is shown as "work is running".
	AskWait = 2 * time.Second
)

//go:embed notify.js
var notifyModule []byte

// NotifyModulePath is where product.notify.module serves the island's module,
// named by its hash so it is cached for good.
var NotifyModulePath = func() string {
	sum := sha256.Sum256(notifyModule)
	return "/ui/product/" + hex.EncodeToString(sum[:8]) + "-notify.js"
}()

// Config is product.Config. Nil fields are true. The update notice is not
// offered at M4 (M4-DIS-2): no route of this area checks, downloads or replaces.
type Config struct {
	StopFromUI  *bool `json:"stopFromUI,omitempty"`
	InstallHint *bool `json:"installHint,omitempty"`
}

func on(b *bool) bool { return b == nil || *b }

// Status is what #product-status and /about say about the running host.
type Status struct {
	Release, Commit, Profile, Home, Origin, Mode string
	// Unclean is the report of the dead host this launch explained; "" none.
	Unclean string
	// Safe is a --safe launch: plugins and optional bundles are off.
	Safe bool
	// Plain is a listener other machines reach without TLS.
	Plain bool
}

// Row is one notice of Status: its id, message and argument.
type Row struct {
	ID  string
	Key msg.Key
	Arg string
}

// Rows are s's notices, in a fixed order; a healthy local host has none.
func (s Status) Rows() []Row {
	var rows []Row
	if s.Unclean != "" {
		rows = append(rows, Row{"unclean", msg.ProductUnclean, s.Unclean})
	}
	if s.Safe {
		rows = append(rows, Row{"safe", msg.ProductSafe, ""})
	}
	if s.Plain {
		rows = append(rows, Row{"plain", msg.ProductPlain, s.Origin})
	}
	return rows
}

// Deps are what the routes read per request.
type Deps struct {
	Config Config
	Status func() Status
	// Ask is host.stop in its ask-first mode; nil reports no work.
	Ask func() launch.Work
	// Stop is A24's one stop function (host.stop); nil offers no stop.
	Stop func() error
	// After is the clock the ask waits on; nil is time.After.
	After func(time.Duration) <-chan time.Time
	// Shell draws the notify island; nil draws its fallback alone.
	Shell shell.Shell
	// Log reports a stop that failed; nil drops it.
	Log func(string, ...any)
}

// Service serves the routes; one stop runs per process.
type Service struct {
	d    Deps
	once sync.Once
}

// New is the service over d.
func New(d Deps) *Service {
	if d.After == nil {
		d.After = time.After
	}
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return &Service{d: d}
}

// Component is ui.product: the routes, #product-status in shell.notices and
// the <dsh-notify> island.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	s := New(Deps{Config: cfg, Status: func() Status { return TreeStatus(ctx) }, Shell: sh, Log: ctx.Logger().Warnf,
		Ask: func() launch.Work {
			if h, ok := launch.Key.Lookup(ctx); ok && h != nil {
				r, _ := h.Stop(true)
				return r.Work
			}
			return launch.Work{}
		},
		Stop: func() error {
			h, ok := launch.Key.Lookup(ctx)
			if !ok || h == nil {
				return errNoHost
			}
			_, err := h.Stop(false)
			return err
		}})
	if _, err := routes.Handle(ctx, s.Routes()...); err != nil {
		return err
	}
	if err := sh.AddIsland(ctx, s.Island()); err != nil {
		return err
	}
	return sh.Contribute(ctx, shell.Contribution{Region: shell.RegionNotices, ID: "product.status",
		Render: func(c context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return s.Notice(c, rq)
		}})
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))

// Notice is #product-status: every row of the current Status, drawn whole, so
// a page's baseline is complete and a redraw replaces it.
func (s *Service) Notice(_ context.Context, rq ui.Req) (ui.SafeHTML, error) {
	return statusView.HTML(rq, s.d.Status())
}

var errNoHost = errors.New("product: no host.launch is loaded")

func tokenHeaders(token string) string {
	h, _ := json.Marshal(map[string]string{web.HeaderToken: token})
	return string(h)
}

// TreeStatus folds the launch data, the listener and the explained unclean exit.
func TreeStatus(ctx *cordis.Context) Status {
	var s Status
	if d, ok := bootlaunch.DataKey.Lookup(ctx); ok {
		s.Release, s.Commit, s.Profile, s.Home, s.Safe = d.Version, d.Build.Revision, d.Profile, d.Home, d.Safe
	}
	if l, ok := listen.Key.Lookup(ctx); ok && l != nil {
		s.Origin, s.Mode = l.Origin(), l.Mode().String()
		s.Plain = l.Mode() == listen.Remote && !l.Secure()
	}
	s.Unclean, _ = diag.Explained()
	return s
}

// Routes are product.about, product.stop.ask, product.stop, product.browser
// and product.notify.module. Nothing here downloads or replaces the binary.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Name: "product.about", Method: http.MethodGet, Pattern: AboutPath, Kind: web.Page, Access: access.Admitted(), Handle: s.about},
		{Name: "product.stop.ask", Method: http.MethodGet, Pattern: StopPath, Kind: web.Fragment, Access: access.Owner(), Handle: owner(s.ask)},
		{Name: "product.stop", Method: http.MethodPost, Pattern: StopPath, Kind: web.Action, Access: access.Owner(), Handle: owner(s.stop)},
		{Name: "product.browser", Method: http.MethodGet, Pattern: BrowserPath, Kind: web.Fragment, Access: access.Admitted(), Handle: s.browser},
		{Name: "product.notify.module", Method: http.MethodGet, Pattern: NotifyModulePath, Kind: web.Download, Access: access.On(),
			Handle: func(*web.Request) web.Response {
				return web.Bytes("text/javascript; charset=utf-8", bytes.NewReader(notifyModule), web.CacheControl("public, max-age=31536000, immutable"))
			}},
	}
}

func owner(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "stopping the host is the owner's"}
		}
		return next(rq)
	}
}

func (s *Service) about(rq *web.Request) web.Response {
	return web.PageView(aboutView, s.d.Status(), ui.Page{Title: rq.Env().T(msg.ProductAbout)})
}

// inspect is the work summary, or false when none came within AskWait.
func (s *Service) inspect() (launch.Work, bool) {
	if s.d.Ask == nil {
		return launch.Work{}, true
	}
	got := make(chan launch.Work, 1)
	go func() { got <- s.d.Ask() }()
	select {
	case w := <-got:
		return w, true
	case <-s.d.After(AskWait):
		return launch.Work{}, false
	}
}

type askData struct {
	Work           launch.Work
	Known, CanStop bool
	Token, Headers string
}

func (s *Service) ask(rq *web.Request) web.Response {
	w, known := s.inspect()
	env := rq.Env()
	return web.View(askView, askData{Work: w, Known: known, CanStop: on(s.d.Config.StopFromUI) && s.d.Stop != nil,
		Token: env.FormToken, Headers: tokenHeaders(env.FormToken)})
}

// stop calls the stop function once; a second request joins the first. The
// stop runs after the answer reached the browser where the layout can say so,
// else on its own goroutine: the listener drains answers in flight.
func (s *Service) stop(rq *web.Request) web.Response {
	if !on(s.d.Config.StopFromUI) || s.d.Stop == nil {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "this host is not stopped from the page"}
	}
	s.once.Do(func() {
		run := func() {
			if err := s.d.Stop(); err != nil {
				s.d.Log("product: stop: %v", err)
			}
		}
		if !web.AfterDelivery(rq.Context(), run) {
			go run()
		}
	})
	return web.View(stoppingView, "")
}

type browserData struct {
	On, Hint                bool
	Token, Headers, SignOut string
	Island                  ui.SafeHTML
}

// browser is the "this browser" fragment, drawn from this browser's cookie.
func (s *Service) browser(rq *web.Request) web.Response {
	env := rq.Env()
	d := browserData{On: notifyOn(rq.Header("Cookie")), Hint: on(s.d.Config.InstallHint), Token: env.FormToken,
		Headers: tokenHeaders(env.FormToken), SignOut: auth.SignOutPath}
	sc := shell.Scope{Data: d}
	if s.d.Shell != nil {
		d.Island = s.d.Shell.RenderIsland(rq.Context(), env, NotifyTag, sc)
	} else {
		d.Island, _ = notifyView.HTML(env, d)
	}
	return web.View(browserView, d)
}

// notifyOn reads the dsh-notify cookie out of a Cookie header.
func notifyOn(header string) bool {
	c, err := (&http.Request{Header: http.Header{"Cookie": {header}}}).Cookie(NotifyCookie)
	return err == nil && c.Value == "on"
}

// Island is <dsh-notify>: the module at NotifyModulePath around the choice its
// scope's Data holds; without the module the choice is read-only text.
func (s *Service) Island() shell.Island {
	return shell.Island{Tag: NotifyTag, Module: shell.Module{URL: NotifyModulePath, Integrity: ui.Integrity(notifyModule)},
		Fallback: func(_ context.Context, rq ui.Req, sc shell.Scope) (ui.SafeHTML, error) {
			d, _ := sc.Data.(browserData)
			return notifyView.HTML(rq, d)
		}}
}
