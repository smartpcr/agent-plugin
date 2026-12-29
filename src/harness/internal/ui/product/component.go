package product

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/setup"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the catalogue name of Component.
const Name = "ui.product"

// The routes of DH-D-WEBAPP-4/5 (app-web.md §6.2).
const (
	AboutPath   = "/about"
	StopPath    = "/host/stop"
	BrowserPath = "/settings/this-browser"
	// UpdateCheckPath is "check now" (DH-D-WEBAPP-10): one manifest check.
	UpdateCheckPath = "/updates/check"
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

// Config is product.Config. Nil fields are true. The update rows and "check
// now" exist only while update.check is mounted (DH-D-WEBAPP-10); no route of
// this area downloads or replaces the binary.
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
	// PeerRule is how the listener tells a process the host started (A18);
	// Exposed are the effects the sandbox leaves open on this machine (A10).
	PeerRule string
	Exposed  []string
	// Update is update.check's status, nil while it is not mounted.
	Update *update.Status
}

// Work is what a stop ends: running commands and agents, queued input,
// running background jobs and armed schedules (DH-T-WEBAPP-10).
type Work struct{ Commands, Agents, Queued, Jobs, Schedules int }

// Total is every part of w added up.
func (w Work) Total() int { return w.Commands + w.Agents + w.Queued + w.Jobs + w.Schedules }

// Parts are w's nonzero parts, in a fixed order, each with its message.
func (w Work) Parts() []Row {
	var rows []Row
	for _, p := range []struct {
		id  string
		key msg.Key
		n   int
	}{{"commands", msg.ProductStopRunning, w.Commands}, {"agents", msg.ProductStopAgents, w.Agents},
		{"queued", msg.ProductStopQueued, w.Queued}, {"jobs", msg.ProductStopJobs, w.Jobs},
		{"schedules", msg.ProductStopSchedules, w.Schedules}} {
		if p.n > 0 {
			rows = append(rows, Row{ID: p.id, Key: p.key, N: p.n})
		}
	}
	return rows
}

// Row is one notice of Status: its id, message and arguments; Command, when
// set, is the command the message names after Arg.
type Row struct {
	ID      string
	Key     msg.Key
	Arg     string
	Command string
	N       int
}

// Rows are s's notices, in a fixed order; a healthy local host has none.
func (s Status) Rows() []Row {
	var rows []Row
	if s.Unclean != "" {
		rows = append(rows, Row{ID: "unclean", Key: msg.ProductUnclean, Arg: s.Unclean})
	}
	if s.Safe {
		rows = append(rows, Row{ID: "safe", Key: msg.ProductSafe})
	}
	if s.Plain {
		rows = append(rows, Row{ID: "plain", Key: msg.ProductPlain, Arg: s.Origin})
	}
	if u := s.Update; u != nil {
		if u.Notice() {
			rows = append(rows, Row{ID: "update-available", Key: msg.ProductUpdateAvailable, Arg: u.Available, Command: update.InstallCommand(u.Channel)})
		}
		if u.Required {
			rows = append(rows, Row{ID: "update-unsupported", Key: msg.ProductUpdateUnsupported, Arg: u.Running, Command: update.InstallCommand(u.Channel)})
		}
		if u.RestartPending {
			rows = append(rows, Row{ID: "update-restart", Key: msg.ProductUpdateRestart})
		}
		if u.Baseline != "" {
			rows = append(rows, Row{ID: "update-baseline", Key: msg.ProductUpdateBaseline, Arg: u.Baseline})
		}
	}
	return rows
}

// Deps are what the routes read per request.
type Deps struct {
	Config Config
	Status func() Status
	// Ask is host.stop in its ask-first mode; nil reports no work. An error
	// leaves the work unknown, and is shown with it.
	Ask func() (Work, error)
	// Stop is A24's one stop function (host.stop); nil offers no stop.
	Stop func() error
	// After is the clock the ask waits on; nil is time.After.
	After func(time.Duration) <-chan time.Time
	// Shell draws the notify island; nil draws its fallback alone.
	Shell shell.Shell
	// Exposed is the sandbox exposure list /about shows; nil shows none.
	Exposed func() []string
	// Log reports a stop that failed; nil drops it.
	Log func(string, ...any)
	// Update is the optional injection of update.check's Checker, read per
	// request; nil, or nil returned, means no update rows and no "check now".
	Update func() *update.Checker
}

// Service serves the routes. One stop runs at a time: a request while it runs
// joins it, and a stop that failed is reported and may be asked again.
type Service struct {
	d        Deps
	mu       sync.Mutex
	stopping bool
	failed   error
	changed  chan struct{}
}

// Topic is the stream source that keeps #product-status current.
const Topic = "product"

// Changed is product.Changed: it closes when the status changed (update
// status, restart pending or listener mode), so #product-status is redrawn on
// every open stream without navigation.
func (s *Service) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Notify raises product.Changed.
func (s *Service) Notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

// Source is the "product" topic (class State): each stream's always-on
// subscription draws #product-status whole on connect and replaces it whole on
// each product.Changed.
func (s *Service) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				return nil
			}
			draw := func() {
				sub.Replace("#product-status", func() (ui.SafeHTML, error) { return s.render(sub.Env(), true) })
			}
			changed, updated := s.Changed(), s.updateChanged()
			draw()
			go func() {
				for {
					select {
					case <-sub.Context().Done():
						return
					case <-changed:
					case <-updated:
					}
					if sub.Context().Err() != nil {
						return
					}
					changed, updated = s.Changed(), s.updateChanged()
					draw()
				}
			}()
			return nil
		}}
}

// checker is the mounted update.check, or nil.
func (s *Service) checker() *update.Checker {
	if s.d.Update == nil {
		return nil
	}
	return s.d.Update()
}

// updateChanged closes when update.check's status changes (a check ended or
// the program file was replaced); nil, which never closes, without it.
func (s *Service) updateChanged() <-chan struct{} {
	if c := s.checker(); c != nil {
		return c.Changed()
	}
	return nil
}

// New is the service over d.
func New(d Deps) *Service {
	if d.After == nil {
		d.After = time.After
	}
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return &Service{d: d, changed: make(chan struct{})}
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
		Update: func() *update.Checker { c, _ := update.StatusKey.Lookup(ctx); return c },
		Ask:    func() (Work, error) { return TreeWork(ctx) }, Exposed: MemoExposed(func() (sandbox.Service, bool) { return sandbox.ServiceKey.Lookup(ctx) }),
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
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := hub.Register(ctx, s.Source()); err != nil {
		return err
	}
	signIns := NewSignIns(ctx.Logger().Warnf)
	if err := hub.Register(ctx, signIns.Source()); err != nil {
		return err
	}
	// host.auth is no hard dependency: a tree without it has no sign-ins.
	if _, err := ctx.Inject([]string{auth.Key.Name()}, func(c *cordis.Context) error {
		a, err := auth.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = c.Effect("sign-in notice", func() (cordis.Disposer, error) {
			cancel := a.OnSignIn(signIns.Announce)
			return func() error { cancel(); return nil }, nil
		})
		return err
	}); err != nil {
		return err
	}
	if _, err := Key.Provide(ctx, s); err != nil {
		return err
	}
	if err := sh.AddIsland(ctx, s.Island()); err != nil {
		return err
	}
	// A share viewer is refused both the island's module and the attention stream.
	if err := sh.Contribute(ctx, shell.ForAdmitted(shell.Contribution{Region: shell.RegionNotices, ID: "product.attention", Order: setup.NoticeOrder + 30,
		Render: func(c context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return s.Attention(c, rq)
		}})); err != nil {
		return err
	}
	if err := sh.Contribute(ctx, shell.Contribution{Region: shell.RegionNotices, ID: "product.gone", Order: setup.NoticeOrder + 20,
		Render: func(c context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return s.Gone(c, rq)
		}}); err != nil {
		return err
	}
	return sh.Contribute(ctx, shell.Contribution{Region: shell.RegionNotices, ID: "product.status", Order: setup.NoticeOrder + 10,
		Render: func(c context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return s.Notice(c, rq)
		}})
}, cordis.WithInject(web.Key.Name(), shell.Key.Name(), stream.Key.Name()))

// Launch is the command that starts this profile's host again, the word C1's
// "host not reachable" names (ui-core.md §6.3 conn, DH-T-WEBAPP-11).
func Launch(profile string) string {
	if profile == "" {
		return "dsh"
	}
	return "dsh " + profile
}

// Gone is #product-gone: "host not reachable" with this profile's launch word,
// in the page from the start, shown by the stylesheet only while #ui-state is
// reconnecting or stalled (the host cannot draw it once it is gone).
func (s *Service) Gone(_ context.Context, rq ui.Req) (ui.SafeHTML, error) {
	return goneView.HTML(rq, Launch(s.d.Status().Profile))
}

// Key is ui.product's service: Notify raises product.Changed.
var Key = cordis.NewServiceKey[*Service]("product.service")

// Notice is #product-status: every row of the current Status, drawn whole, so
// a page's baseline is complete and a redraw replaces it.
func (s *Service) Notice(_ context.Context, rq ui.Req) (ui.SafeHTML, error) {
	return s.render(rq, false)
}

// statusData is #product-status's data; OOB marks a stream's replacement, which
// the page applies out of band (stream.js swaps nothing else).
type statusData struct {
	Status
	OOB bool
}

func (s *Service) render(rq ui.Req, oob bool) (ui.SafeHTML, error) {
	return statusView.HTML(rq, statusData{Status: s.status(), OOB: oob})
}

// status is the current Status with the sandbox's exposures.
func (s *Service) status() Status {
	st := s.d.Status()
	if s.d.Exposed != nil {
		st.Exposed = s.d.Exposed()
	}
	if c := s.checker(); c != nil {
		u := c.Status()
		st.Update = &u
	}
	return st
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
	if l, ok := listen.Key.Lookup(ctx); ok && l != nil {
		s.PeerRule = string(l.PeerRule())
	}
	return s
}

// MemoExposed is the sandbox exposure list of this machine (A10) of the
// service lookup finds, probed once per MemoExposed (one per load of ui.product):
// what the backends govern does not change while the host runs. No service yet
// is not remembered.
func MemoExposed(lookup func() (sandbox.Service, bool)) func() []string {
	var (
		mu     sync.Mutex
		done   bool
		probed []string
	)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return probed
		}
		sb, ok := lookup()
		if !ok || sb == nil {
			return nil
		}
		for _, e := range sandbox.Expect(sb.Describe(context.Background())).Exposed {
			probed = append(probed, string(e))
		}
		done = true
		return probed
	}
}

// TreeWork is the work a stop ends now: the launch's running commands, the
// running agents and their queued input, the jobs not settled and the active
// schedules with a next run. Each part reads its service when it is loaded. A
// part that cannot be read is an error: the work is then not known.
func TreeWork(ctx *cordis.Context) (Work, error) {
	var w Work
	if h, ok := launch.Key.Lookup(ctx); ok && h != nil {
		r, _ := h.Stop(true)
		w.Commands = r.Work.Commands
	}
	if reg, ok := agent.Agents.Lookup(ctx); ok && reg != nil {
		for _, a := range reg.List() {
			if a.Status() == agent.StatusRunning {
				w.Agents++
			}
			if in, ok := agent.InboxOf(a); ok {
				w.Queued += len(in.Pending(agent.ListNextStep)) + len(in.Pending(agent.ListNextTurn))
			}
		}
	}
	if reg, ok := jobs.Key.Lookup(ctx); ok && reg != nil {
		for _, v := range reg.List(jobs.Caller{Principal: true}) {
			if v.Settled == nil {
				w.Jobs++
			}
		}
	}
	if svc, ok := schedule.Key.Lookup(ctx); ok && svc != nil {
		n, err := ArmedSchedules(svc.Store().List)
		if err != nil {
			return w, err
		}
		w.Schedules = n
	}
	return w, nil
}

// ArmedSchedules counts the active schedules with a next run that list returns.
func ArmedSchedules(list func(context.Context, schedule.Caller, schedule.Query) ([]schedule.Schedule, error)) (int, error) {
	all, err := list(context.Background(), schedule.Caller{}, schedule.Query{All: true, Status: schedule.StatusActive})
	if err != nil {
		return 0, fmt.Errorf("schedules: %w", err)
	}
	n := 0
	for _, sc := range all {
		if !sc.NextAt.IsZero() {
			n++
		}
	}
	return n, nil
}

// Routes are product.about, product.stop.ask, product.stop, product.browser,
// product.update.check and product.notify.module. Nothing here downloads or
// replaces the binary: "check now" reads the manifest only.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Name: "product.update.check", Method: http.MethodPost, Pattern: UpdateCheckPath, Kind: web.Action, Access: access.Owner(), Handle: owner(s.checkNow)},
		{Name: "product.about", Method: http.MethodGet, Pattern: AboutPath, Kind: web.Page, Access: access.Owner(), Handle: owner(s.about)},
		{Name: "product.stop.ask", Method: http.MethodGet, Pattern: StopPath, Kind: web.Fragment, Access: access.Owner(), Handle: owner(s.ask)},
		{Name: "product.stop", Method: http.MethodPost, Pattern: StopPath, Kind: web.Action, Access: access.Owner(), Handle: owner(s.stop)},
		{Name: "product.browser", Method: http.MethodGet, Pattern: BrowserPath, Kind: web.Fragment, Access: access.Owner(), Handle: owner(s.browser)},
		{Name: "product.notify.module", Method: http.MethodGet, Pattern: NotifyModulePath, Kind: web.Download, Access: access.On(),
			Handle: func(*web.Request) web.Response {
				return web.Bytes("text/javascript; charset=utf-8", bytes.NewReader(notifyModule), web.CacheControl("public, max-age=31536000, immutable"))
			}},
	}
}

func owner(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "this page is the owner's"}
		}
		return next(rq)
	}
}

type aboutData struct {
	Status
	Notices string
	CanStop bool
	Check   updateData
}

// updateData is the "check now" section: the automatic check's state, the
// last result and the form; absent while update.check is not mounted.
type updateData struct {
	Update *update.Status
	// Current: the running release is the latest. NoOffer: the check verified a
	// feed that offers this installation nothing, without saying it is the latest.
	Current, NoOffer, Failed bool
	Failure                  string
	Token, Headers           string
}

func (s *Service) updateSection(rq *web.Request, st *update.Status, err error) updateData {
	env := rq.Env()
	d := updateData{Update: st, Token: env.FormToken, Headers: tokenHeaders(env.FormToken)}
	if st != nil {
		// Below the minimum, the unsupported row is the answer: it says to
		// update, which neither of these lines may contradict.
		d.Current = st.Latest() && !st.Required
		d.NoOffer = st.Result == update.ResultCurrent && !st.Latest() && !st.Required
		d.Failed = err != nil || st.Result == update.ResultFailed || st.Result == update.ResultRefused
		d.Failure = st.Detail
		if err != nil {
			d.Failure = err.Error()
		}
	}
	return d
}

func (s *Service) about(rq *web.Request) web.Response {
	st := s.status()
	return web.PageView(aboutView, aboutData{Status: st, Notices: strings.TrimSpace(notices), CanStop: s.canStop(), Check: s.updateSection(rq, st.Update, nil)},
		ui.Page{Title: rq.Env().T(msg.ProductAbout)})
}

// checkNow is "check now": one manual check through update.check, which
// fetches the manifest and its signature and never an archive; it runs with
// the off-switch set (DH-ADR-27). Every open page's rows follow.
func (s *Service) checkNow(rq *web.Request) web.Response {
	c := s.checker()
	if c == nil {
		return &web.Problem{Status: http.StatusNotFound}
	}
	st, err := c.Check(rq.Context())
	s.Notify()
	return web.View(updateView, s.updateSection(rq, &st, err))
}

// inspect is the work summary, or false when none came within AskWait or it
// could not be read (with why).
func (s *Service) inspect() (Work, bool, error) {
	if s.d.Ask == nil {
		return Work{}, true, nil
	}
	type answer struct {
		w   Work
		err error
	}
	got := make(chan answer, 1)
	go func() {
		w, err := s.d.Ask()
		got <- answer{w, err}
	}()
	select {
	case a := <-got:
		if a.err != nil {
			s.d.Log("product: stop: the work is unknown: %v", a.err)
			return Work{}, false, a.err
		}
		return a.w, true, nil
	case <-s.d.After(AskWait):
		return Work{}, false, nil
	}
}

type askData struct {
	Work           Work
	Known, CanStop bool
	Token, Headers string
	// Failed is the last stop's failure, "" when none failed.
	Failed string
	// Unread is why the work could not be read, "" when it was or timed out.
	Unread string
}

// ask is the confirmation, or the stopping notice while a stop runs.
func (s *Service) ask(rq *web.Request) web.Response {
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if stopping {
		return web.View(stoppingView, "")
	}
	w, known, err := s.inspect()
	env := rq.Env()
	d := askData{Work: w, Known: known, CanStop: s.canStop(),
		Token: env.FormToken, Headers: tokenHeaders(env.FormToken)}
	if err != nil {
		d.Unread = err.Error()
	}
	s.mu.Lock()
	if s.failed != nil {
		d.Failed = s.failed.Error()
	}
	s.mu.Unlock()
	return web.View(askView, d)
}

func (s *Service) canStop() bool { return on(s.d.Config.StopFromUI) && s.d.Stop != nil }

// stop answers "stopping" and calls the stop function only once that answer
// has reached the browser whole, so the response is written before unload
// begins. A request while a stop runs joins it. A stop whose answer was not
// delivered is not started; a stop that failed is logged, and the stopping
// notice, which asks again shortly, then draws the failure and the form, so the
// owner can retry.
func (s *Service) stop(rq *web.Request) web.Response {
	if !s.canStop() {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "this host is not stopped from the page"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return web.View(stoppingView, "")
	}
	s.stopping, s.failed = true, nil
	return web.ViewThen(stoppingView, "", func(delivered bool) {
		var err error
		if delivered {
			err = s.d.Stop()
		} else {
			err = errNotDelivered
		}
		if err != nil {
			s.d.Log("product: stop: %v", err)
			s.mu.Lock()
			s.stopping, s.failed = false, err
			s.mu.Unlock()
		}
	})
}

var errNotDelivered = errors.New("the stopping answer did not reach the browser; nothing was stopped")

type browserData struct {
	On, Hint, CanStop       bool
	Token, Headers, SignOut string
	Island                  ui.SafeHTML
	// Attend draws the every-page instance, which holds the attention stream
	// at Stream for this browser while dsh-notify is on.
	Attend bool
	Stream string
}

// AttentionPath is the attention stream the every-page <dsh-notify> opens.
const AttentionPath = "/events/attention"

// Attention is the every-page <dsh-notify> in shell.notices: hidden, it turns
// the attention stream's events into notifications (DH-D-WEBAPP-4). It is
// kept (hx-preserve) when a stream redraws shell.notices, so the stream it
// holds is not opened again (DH-ADR-WEBAPP-7).
func (s *Service) Attention(c context.Context, rq ui.Req) (ui.SafeHTML, error) {
	d := browserData{Attend: true, Stream: AttentionPath}
	if s.d.Shell == nil {
		h, err := notifyView.HTML(rq, d)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		return attendView.HTML(rq, attendData{h})
	}
	return attendView.HTML(rq, attendData{s.d.Shell.RenderIsland(c, rq, NotifyTag, shell.Scope{Data: d})})
}

// browser is the "this browser" fragment, drawn from this browser's cookie.
func (s *Service) browser(rq *web.Request) web.Response {
	env := rq.Env()
	d := browserData{On: notifyOn(rq.Header("Cookie")), Hint: on(s.d.Config.InstallHint), CanStop: s.canStop(), Token: env.FormToken,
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
