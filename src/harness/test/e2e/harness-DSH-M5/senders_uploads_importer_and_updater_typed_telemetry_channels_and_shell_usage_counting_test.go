//go:build e2e

package e2e

// Stage 3.1 (Typed Telemetry Channels and Shell Usage Counting) acceptance
// scenarios. Every host boots in process (boot.Process over the built-in
// catalogue) on a fresh temp home, with util.egress replaced by the egress
// recorder: a request to anything but the loopback uploadsink fails the
// scenario. The report interval is 10 ms on the real clock (P-24).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/report"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/usage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// ttcOuterT is the suite's *testing.T. Steps run on godog's subtest goroutine,
// so they never fail it directly: the testkit helpers get a ttcTB instead.
var ttcOuterT *testing.T

// ttcTB is the testing.TB the testkit helpers (uploadsink, egresstest, the
// fake model) run under for one scenario: their errors fail that scenario
// and their cleanups run when it ends.
type ttcTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *ttcTB) Helper() {}

func (t *ttcTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *ttcTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *ttcTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *ttcTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(fmt.Sprintf("ttc: fatal: "+format, args...))
}

func (t *ttcTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

// finish runs the cleanups, last first, and returns every error reported.
func (t *ttcTB) finish() error {
	t.mu.Lock()
	fs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		fs[i]()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "\n"))
}

// ttcM5Kinds are the eight registry kinds that get their first production
// sender in M5; a fresh home points every one's endpoint at uploadsink.
var ttcM5Kinds = []sharing.Kind{
	sharing.SessionUpload, sharing.SessionLogContribution, sharing.Feedback, sharing.Analytics,
	sharing.Telemetry, sharing.UpdateCheck, sharing.Translation, sharing.SpeechAudio,
}

const (
	// ttcReportEvery is host.report's flushInterval in every launch (10 ms).
	ttcReportEvery = 10 * time.Millisecond
	// ttcIdle is 50 report intervals on the real clock.
	ttcIdle = 50 * ttcReportEvery
	// ttcFakeRoute is the keyless in-process model route a turn runs on.
	ttcFakeRoute = "fake"
	// ttcWait bounds every wait for the host to do something.
	ttcWait = 30 * time.Second
	// ttcDeepseekRoute is the route llm.deepseek registers.
	ttcDeepseekRoute = "deepseek-official"
)

// ttcChannelsLayer inserts the typed channels (host.otlplog, host.report at
// ttcReportEvery) as the layer that opts in does.
const ttcChannelsLayer = "- insert:\n    - id: otlplog\n      name: host.otlplog\n" +
	"    - id: report\n      name: host.report\n      config:\n        flushInterval: 10000000\n"

// ttcHandOver is a probe item that hands the service under key to got once
// mounted.
func ttcHandOver[T any](name string, key cordis.ServiceKey[T], got chan<- T) catalog.Item {
	return catalog.Item{Name: name, Component: cordis.Define(name, func(ctx *cordis.Context, _ cordis.None) error {
		v, err := key.Get(ctx)
		if err == nil {
			select {
			case got <- v:
			default:
			}
		}
		return err
	}, cordis.WithInject(key.Name()))}
}

// ttcRouteItem registers ttcFakeRoute, answering through tr, on llm.runtime.
func ttcRouteItem(tr *fakemodel.Transport) catalog.Item {
	return catalog.Item{Name: "x.route", Component: cordis.Define("x.route", func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = ctx.Effect("x.route", func() (cordis.Disposer, error) {
			reg, err := rt.Register("x.route", llm.Route{ID: ttcFakeRoute, Models: []llm.Model{{Name: fakemodel.ModelName}}, Adapter: fakemodel.NewAdapter(tr)})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name()))}
}

// ttcSignIn follows a fresh launch link and opens the shell's landing page
// again: the shell's page path runs twice.
func ttcSignIn(a auth.Service) error {
	link, err := a.Mint()
	if err != nil {
		return err
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: ttcWait}
	for i, u := range []string{link, strings.SplitN(link, "?", 2)[0]} {
		resp, err := c.Get(u)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %d of the landing page: %s", i+1, resp.Status)
		}
	}
	return nil
}

// ttcTurnWeb runs one turn through the conversation commands the shell's
// composer posts to.
func ttcTurnWeb(cmds conversation.Commands, workspace string) error {
	ctx, cancel := context.WithTimeout(context.Background(), ttcWait)
	defer cancel()
	c, err := cmds.Create(ctx, conversation.CreateRequest{Workspace: workspace})
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	_, err = cmds.Prompt(ctx, conversation.PromptRequest{Session: c.Session, RequestID: "m1", Text: "ping"})
	return err
}

// ttcTurnSDK is the sdk client over the pipes: initialize, a session on the
// fake route, one prompt and the wait for its turn.
func ttcTurnSDK(in io.Writer, out io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), ttcWait)
	defer cancel()
	conn := jsonrpc.Serve(ctx, out, in, jsonrpc.Options{})
	defer conn.Close()
	var init protocol.InitializeResult
	if err := conn.Call(ctx, protocol.InitializeMethod, protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "ttc-e2e", Version: "0"}}, &init); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	var created protocol.SessionCreateResult
	if err := conn.Call(ctx, "session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: ttcFakeRoute, Model: fakemodel.ModelName}}, &created); err != nil {
		return fmt.Errorf("session/create: %w", err)
	}
	var prompted protocol.SessionPromptResult
	if err := conn.Call(ctx, "session/prompt", protocol.SessionPromptParams{SessionID: created.SessionID, MessageID: "m1", Content: []protocol.ContentBlock{{Type: "text", Text: "ping"}}}, &prompted); err != nil {
		return fmt.Errorf("session/prompt: %w", err)
	}
	var waited protocol.LastSeqResult
	if err := conn.Call(ctx, "session/wait", protocol.SessionRef{SessionID: created.SessionID}, &waited); err != nil {
		return fmt.Errorf("session/wait: %w", err)
	}
	return nil
}

// ttcOSName is process.start's os value for this host.
func ttcOSName() string {
	switch runtime.GOOS {
	case "windows", "linux", "darwin":
		return runtime.GOOS
	}
	return "other"
}

// ttcHold holds every request to the sink open in the egress (its Observe
// hook, which runs on the request's permit-joined context before the
// transport): a held request ends only when that context does, so the cause
// it ends with is the cause its permit context ended with.
type ttcHold struct {
	origin string
	mu     sync.Mutex
	open   bool // new requests pass: set once the off-switch is
	held   []*ttcHeld
	signal chan struct{} // closed and replaced on every new hold
}

type ttcHeld struct {
	kind  string
	done  chan struct{}
	cause error
}

func newTTCHold(origin string) *ttcHold {
	return &ttcHold{origin: origin, signal: make(chan struct{})}
}

func (h *ttcHold) observe(req *http.Request) error {
	if !strings.HasPrefix(req.URL.String(), h.origin+"/") {
		return nil
	}
	e := &ttcHeld{kind: strings.TrimPrefix(req.URL.Path, "/"), done: make(chan struct{})}
	h.mu.Lock()
	if h.open {
		h.mu.Unlock()
		return nil
	}
	h.held = append(h.held, e)
	close(h.signal)
	h.signal = make(chan struct{})
	h.mu.Unlock()
	defer close(e.done)
	select {
	case <-req.Context().Done():
		e.cause = context.Cause(req.Context())
	case <-time.After(2 * time.Minute):
		e.cause = errors.New("the held request was never released")
	}
	return fmt.Errorf("ttc: held request ended: %w", e.cause)
}

// waitKinds waits until a request of every kind in kinds is held.
func (h *ttcHold) waitKinds(kinds []string, within time.Duration) error {
	deadline := time.After(within)
	for {
		h.mu.Lock()
		missing := slices.DeleteFunc(slices.Clone(kinds), func(k string) bool {
			return slices.ContainsFunc(h.held, func(e *ttcHeld) bool { return e.kind == k })
		})
		signal := h.signal
		h.mu.Unlock()
		if len(missing) == 0 {
			return nil
		}
		select {
		case <-signal:
		case <-deadline:
			return fmt.Errorf("no request of %v was held within %s", missing, within)
		}
	}
}

// release lets every later request through to the sink; held ones stay held.
func (h *ttcHold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open = true
}

func (h *ttcHold) all() []*ttcHeld {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.held)
}

// ttcHeldEgress is util.egress built from the entry's config with the hold as
// its Observe, chained after the recorder's check.
func ttcHeldEgress(rec *egresstest.Recorder, h *ttcHold) *cordis.Component {
	return cordis.Define(egress.Name, func(ctx *cordis.Context, c egress.Config) error {
		c.Observe = h.observe
		s := egress.New(rec.Config(c))
		if _, err := ctx.Effect("ttc held egress", func() (cordis.Disposer, error) {
			return func() error { s.CloseIdleConnections(); return nil }, nil
		}); err != nil {
			return err
		}
		_, err := egress.Key.Provide(ctx, s)
		return err
	})
}

// ttcLaunch is one boot: its overlay layer, extra catalogue items, standard
// streams (nil: an input nobody writes) and the egress hold (nil: none).
// noSinkEndpoints leaves out the overlay that points every M5 kind's endpoint
// at the sink, so the home carries only l's layer.
type ttcLaunch struct {
	layer           string
	items           []catalog.Item
	stdio           *bootlaunch.Stdio
	hold            *ttcHold
	noSinkEndpoints bool
}

// ttcHost is one running launch.
type ttcHost struct {
	name    string
	app     *bootlaunch.Control
	done    chan int
	stderr  *testkit.Buffer
	rec     *egresstest.Recorder
	stopped bool
	stopErr error
}

// stop stops the launch (which may have stopped itself) and checks that it
// ended with status OK.
func (h *ttcHost) stop() error {
	if h.stopped {
		return h.stopErr
	}
	h.stopped = true
	h.app.Stop(bootlaunch.Completed, output.OK)
	select {
	case status := <-h.done:
		if status != output.OK {
			h.stopErr = fmt.Errorf("%s stopped with %d:\n%s", h.name, status, h.stderr.String())
		}
	case <-time.After(60 * time.Second):
		h.stopErr = fmt.Errorf("%s did not stop:\n%s", h.name, h.stderr.String())
	}
	return h.stopErr
}

// running reports whether the launch is still up: no stop was asked and
// boot.Process has not returned. A reporter counts an event recorded after its
// launch closed as dropped, so a drop only proves the sharing gate held while
// the launch is running.
func (h *ttcHost) running() bool {
	if h.stopped || len(h.done) > 0 {
		return false
	}
	select {
	case <-h.app.Stopping():
		return false
	default:
		return true
	}
}

// ttcProfileRun is what one profile did in the fresh-home scenario.
type ttcProfileRun struct {
	name      string
	wantTurn  bool
	booted    bool
	turned    bool
	stopped   bool
	problems  []string
	requests  []egresstest.Request
	reporter  bool
	stats     report.Stats
	reachSink bool
}

// ttcPlan is one profile's prepared launch in the fresh-home scenario.
type ttcPlan struct {
	def       profile.Definition
	l         ttcLaunch
	tr        *fakemodel.Transport
	reporters chan report.Reporter
	turn      func() error
	// turnLast runs the turn after the events are recorded and the host idled:
	// headless reads its task to end of input and stops the launch once the
	// turn ends, so its turn must come last.
	turnLast bool
}

type ttcState struct {
	tb    *ttcTB
	sink  *uploadsink.Sink
	hosts []*ttcHost

	// A fresh home sends nothing.
	plans []ttcPlan
	runs  []ttcProfileRun

	// Fresh-home sharing rows.
	modelFake  *httptest.Server
	routeLayer string
	rows       []sharing.Status
	routes     []string
	originErr  error

	// Sender registry.
	table string

	// A booted web host.
	host *ttcHost
	auth auth.Service
	rep  report.Reporter
	gate *sharing.Gate
	hold *ttcHold

	// Undeclared event refused / off-switch.
	before report.Stats
	recErr error
	after  int // events recorded after the off-switch
}

// start boots def on a fresh temp home whose every M5 kind's endpoint is the
// sink (unless l.noSinkEndpoints), with l's overlay layer, the egress recorder
// in place of util.egress and l's items in the catalogue, and returns once the
// launch is ready.
func (s *ttcState) start(def profile.Definition, l ttcLaunch) (*ttcHost, error) {
	dir, err := os.MkdirTemp("", "dshttc-")
	if err != nil {
		return nil, err
	}
	s.tb.Cleanup(func() { _ = os.RemoveAll(dir) })
	overlay := l.layer
	if !l.noSinkEndpoints {
		var kinds strings.Builder
		for _, k := range ttcM5Kinds {
			fmt.Fprintf(&kinds, "      %s:\n        endpoint: %s\n", k, s.sink.Endpoint(string(k)))
		}
		overlay = "- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n" + kinds.String() + l.layer
	}
	if def.Name == profile.Web {
		overlay += "- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n" +
			"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n"
	}
	file := filepath.Join(dir, "overlay.yml")
	if err := os.WriteFile(file, []byte(overlay), 0o600); err != nil {
		return nil, err
	}

	rec := egresstest.New(s.tb, s.sink.Origin())
	comp := rec.Component()
	if l.hold != nil {
		comp = ttcHeldEgress(rec, l.hold)
	}
	sets := builtin.Sets()
	for _, set := range sets {
		for i := range set {
			if set[i].Name == egress.Name {
				set[i].Component = comp
			}
		}
	}
	if len(l.items) > 0 {
		sets = append(sets, l.items)
	}
	cat, err := catalog.Build(sets...)
	if err != nil {
		return nil, err
	}
	h := &ttcHost{name: def.Name, app: bootlaunch.NewApp(), done: make(chan int, 1), stderr: &testkit.Buffer{}, rec: rec}
	opts := boot.Options{
		Request: bootlaunch.Request{Args: []string{"dsh", def.Name}, Cwd: dir, Home: filepath.Join(dir, "home"), Profile: def.Name, Overlays: []string{file}},
		Profile: def, Catalog: cat, App: h.app, Stderr: h.stderr, Stdio: l.stdio,
	}
	if opts.Stdio == nil {
		in, w := io.Pipe()
		s.tb.Cleanup(func() { _ = w.Close() })
		opts.Stdio = &bootlaunch.Stdio{In: in, Out: io.Discard}
	}
	go func() { h.done <- boot.Process(context.Background(), opts) }()
	s.hosts = append(s.hosts, h)
	select {
	case <-h.app.Ready():
		return h, nil
	case status := <-h.done:
		h.stopped = true
		return nil, fmt.Errorf("%s ended with %d before ready:\n%s", def.Name, status, h.stderr.String())
	case <-time.After(60 * time.Second):
		return nil, fmt.Errorf("%s never reached ready:\n%s", def.Name, h.stderr.String())
	}
}

func ttcReceive[T any](ch <-chan T, what string) (T, error) {
	select {
	case v := <-ch:
		return v, nil
	case <-time.After(ttcWait):
		var zero T
		return zero, fmt.Errorf("%s was never handed over", what)
	}
}

func ttcKinds(list string) []string {
	var out []string
	for _, k := range strings.Split(list, ",") {
		if k = strings.TrimSpace(k); k != "" {
			out = append(out, k)
		}
	}
	return out
}

// ---- A fresh home sends nothing ----

func (s *ttcState) sinkRecording() error {
	s.sink = uploadsink.New(s.tb)
	return nil
}

func (s *ttcState) prepareEveryProfile() error {
	defs := profile.Definitions()
	if len(defs) == 0 {
		return errors.New("no shipped profile")
	}
	for _, def := range defs {
		p := ttcPlan{def: def, tr: fakemodel.NewTransport(s.tb), reporters: make(chan report.Reporter, 1)}
		if def.Name != profile.Admin {
			// The typed channels with every kind still off, the reporter probe
			// and the fake route; only web mounts storage.db, where host.report
			// keeps the installation identifier.
			p.l.layer = ttcChannelsLayer + "    - id: record\n      name: x.record\n    - id: route\n      name: x.route\n"
			if def.Name != profile.Web {
				p.l.layer += "    - id: storage.db\n      name: storage.db\n"
			}
			p.l.items = append(p.l.items, ttcRouteItem(p.tr), ttcHandOver("x.record", report.Key, p.reporters))
		}
		workspace, err := os.MkdirTemp("", "dshttc-ws-")
		if err != nil {
			return err
		}
		s.tb.Cleanup(func() { _ = os.RemoveAll(workspace) })
		switch def.Name {
		case profile.Web:
			got := make(chan auth.Service, 1)
			cmds := make(chan conversation.Commands, 1)
			p.l.items = append(p.l.items, ttcHandOver("x.browse", auth.Key, got), ttcHandOver("x.turn", conversation.Key, cmds))
			// ui.usage counts the pages ttcSignIn opens, so opening the page
			// passes through the shell's usage counter too.
			p.l.layer += "    - id: usage\n      name: " + usage.Name + "\n" +
				"    - id: browse\n      name: x.browse\n    - id: turn\n      name: x.turn\n" +
				"- id: host.conversation\n  name: host.conversation\n  merge:\n    route: " + ttcFakeRoute + "\n    models: [" + fakemodel.ModelName + "]\n"
			p.turn = func() error {
				a, err := ttcReceive(got, "the sign-in service")
				if err != nil {
					return err
				}
				if err := ttcSignIn(a); err != nil {
					return fmt.Errorf("opening the page: %w", err)
				}
				c, err := ttcReceive(cmds, "the conversation commands")
				if err != nil {
					return err
				}
				return ttcTurnWeb(c, workspace)
			}
		case profile.Headless:
			in, w := io.Pipe()
			s.tb.Cleanup(func() { _ = w.Close() })
			p.l.stdio = &bootlaunch.Stdio{In: in, Out: io.Discard}
			p.l.layer += "- id: cli.headless\n  name: cli.headless\n  merge:\n    route: " + ttcFakeRoute + "\n"
			p.turnLast = true
			p.turn = func() error {
				_, err := io.WriteString(w, "ping\n")
				_ = w.Close()
				return err
			}
		case profile.SDK:
			serverIn, cin := io.Pipe()
			cout, serverOut := io.Pipe()
			s.tb.Cleanup(func() { _ = cin.Close(); _ = serverOut.Close() })
			p.l.stdio = &bootlaunch.Stdio{In: serverIn, Out: serverOut}
			p.turn = func() error { return ttcTurnSDK(cin, cout) }
		}
		if p.turn != nil {
			p.tr.Script(fakemodel.Reply("pong"))
		}
		s.plans = append(s.plans, p)
	}
	return nil
}

func (s *ttcState) runEveryProfile() error {
	for _, p := range s.plans {
		s.runs = append(s.runs, s.runProfile(p))
	}
	return nil
}

func (s *ttcState) runProfile(p ttcPlan) ttcProfileRun {
	r := ttcProfileRun{name: p.def.Name, wantTurn: p.turn != nil}
	fail := func(format string, args ...any) { r.problems = append(r.problems, fmt.Sprintf(format, args...)) }
	h, err := s.start(p.def, p.l)
	if err != nil {
		fail("boot: %v", err)
		return r
	}
	r.booted = true
	var rep report.Reporter
	if p.def.Name != profile.Admin {
		if rep, err = ttcReceive(p.reporters, "the reporter"); err != nil {
			fail("%v", err)
		}
	}
	turn := func() {
		if err := p.turn(); err != nil {
			fail("the turn: %v", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), ttcWait)
		defer cancel()
		if err := p.tr.WaitRequests(ctx, 1); err != nil {
			fail("the turn never reached the model route: %v", err)
		} else {
			r.turned = true
		}
	}
	if p.turn != nil && !p.turnLast {
		turn()
	}
	if rep != nil {
		if !h.running() {
			fail("the launch stopped before the events were recorded:\n%s", h.stderr.String())
		}
		ctx := context.Background()
		if err := rep.Record(ctx, usage.EventPageView, report.Fields{"view": "setup"}); err != nil {
			fail("recording a product event: %v", err)
		}
		if err := rep.Record(ctx, "process.start", report.Fields{"os": ttcOSName()}); err != nil {
			fail("recording an operational event: %v", err)
		}
	}
	r.reachSink = s.sink.Wait(ttcIdle, func(q []uploadsink.Request) bool { return len(q) > 0 })
	if rep != nil && !h.running() {
		fail("the launch stopped during the idle, so its drops are not the sharing gate's:\n%s", h.stderr.String())
	}
	if svc, ok := rep.(*report.Service); ok {
		r.reporter = true
		r.stats = svc.Stats()
	} else if rep != nil {
		fail("the reporter is a %T, not the host.report service", rep)
	}
	if p.turn != nil && p.turnLast {
		turn()
		if s.sink.Count() > 0 {
			r.reachSink = true
		}
	}
	if err := h.stop(); err != nil {
		fail("%v", err)
	} else {
		r.stopped = true
	}
	r.requests = h.rec.Requests()
	return r
}

func (s *ttcState) everyProfileRanCleanly() error {
	if len(s.runs) == 0 || len(s.runs) != len(profile.Definitions()) {
		return fmt.Errorf("%d profiles ran, want every shipped profile (%d)", len(s.runs), len(profile.Definitions()))
	}
	var bad []string
	for _, r := range s.runs {
		switch {
		case len(r.problems) > 0:
			bad = append(bad, fmt.Sprintf("%s: %s", r.name, strings.Join(r.problems, "; ")))
		case !r.booted || !r.stopped:
			bad = append(bad, fmt.Sprintf("%s: booted %t, stopped cleanly %t", r.name, r.booted, r.stopped))
		case r.wantTurn && !r.turned:
			bad = append(bad, r.name+": the turn did not run")
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

func (s *ttcState) sinkRecordedZero() error {
	var reached []string
	for _, r := range s.runs {
		if r.reachSink {
			reached = append(reached, r.name)
		}
	}
	if n := s.sink.Count(); n != 0 || len(reached) > 0 {
		return fmt.Errorf("uploadsink recorded %d requests (kinds %v) while %v idled", n, s.sink.Kinds(), reached)
	}
	return nil
}

func (s *ttcState) noOutboundRequest() error {
	var bad []string
	for _, r := range s.runs {
		if len(r.requests) != 0 {
			bad = append(bad, fmt.Sprintf("%s made %d requests: %+v", r.name, len(r.requests), r.requests))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

func (s *ttcState) reportersSentNothing() error {
	var bad []string
	for _, r := range s.runs {
		if r.name == profile.Admin {
			continue // admin mounts no report channel
		}
		if !r.reporter {
			bad = append(bad, r.name+": no reporter mounted")
			continue
		}
		// Both directly recorded events; on web also ui.usage's two page views
		// from ttcSignIn opening the page twice.
		want, what := 2, "both events"
		if r.name == profile.Web {
			want, what = 4, "both events and both page views"
		}
		if r.stats.Sent != 0 || r.stats.Dropped < want || r.stats.Refused != 0 {
			bad = append(bad, fmt.Sprintf("%s: stats %+v, want nothing sent and %s dropped", r.name, r.stats, what))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// ---- Fresh-home sharing rows ----

func (s *ttcState) loopbackModelFake() error {
	tb := s.tb
	s.modelFake = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tb.Errorf("the boot reached the model fake: %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	tb.Cleanup(s.modelFake.Close)
	return nil
}

func (s *ttcState) routeHome(kind string) error {
	if s.modelFake == nil {
		return errors.New("no loopback model fake")
	}
	s.routeLayer = fmt.Sprintf("- insert:\n    - id: deepseek\n      name: llm.deepseek\n      config:\n        baseURL: %[1]q\n"+
		"- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n      %[2]s:\n        enabled: true\n        endpoint: %[1]q\n", s.modelFake.URL, kind)
	return nil
}

// readSenders boots web on a fresh home carrying only layer (no sink
// endpoints), reads the gate's rows, the routes on llm.runtime and a
// web-fetch permit to an unlisted origin, and stops.
func (s *ttcState) readSenders(layer string) error {
	if s.sink == nil {
		s.sink = uploadsink.New(s.tb)
	}
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		return err
	}
	gates := make(chan *sharing.Gate, 1)
	runtimes := make(chan *llm.Runtime, 1)
	layer += "- insert:\n    - id: gate\n      name: x.gate\n    - id: runtime\n      name: x.runtime\n"
	items := []catalog.Item{ttcHandOver("x.gate", sharing.ConfiguredKey, gates), ttcHandOver("x.runtime", llm.RuntimeKey, runtimes)}
	h, err := s.start(def, ttcLaunch{layer: layer, items: items, noSinkEndpoints: true})
	if err != nil {
		return err
	}
	g, err := ttcReceive(gates, "the configured gate")
	if err != nil {
		return err
	}
	rt, err := ttcReceive(runtimes, "the model runtime")
	if err != nil {
		return err
	}
	s.routes = s.routes[:0]
	for _, id := range rt.Routes() {
		s.routes = append(s.routes, string(id))
	}
	s.rows = g.Senders()
	p, perr := g.PermitTo(context.Background(), sharing.WebFetch, "https://example.com")
	if p != nil {
		p.Release()
	}
	s.originErr = perr
	if err := h.stop(); err != nil {
		return err
	}
	if n := s.sink.Count(); n != 0 {
		return fmt.Errorf("uploadsink got %d requests from the boot", n)
	}
	var set []string
	for _, r := range s.rows {
		if r.Kind != sharing.ModelRequest && r.Endpoint != "" {
			set = append(set, fmt.Sprintf("%s has endpoint %q, want none on a fresh home", r.Kind, r.Endpoint))
		}
	}
	if len(set) > 0 {
		return errors.New(strings.Join(set, "\n"))
	}
	return nil
}

func (s *ttcState) bootWithRoute() error {
	if s.routeLayer == "" {
		return errors.New("no model route configured")
	}
	return s.readSenders(s.routeLayer)
}

func (s *ttcState) bootWithoutRoute() error { return s.readSenders("") }

func (s *ttcState) row(kind string) (sharing.Status, error) {
	for _, r := range s.rows {
		if string(r.Kind) == kind {
			return r, nil
		}
	}
	return sharing.Status{}, fmt.Errorf("no %s row among %d", kind, len(s.rows))
}

func (s *ttcState) routeRegistered() error {
	if !slices.Contains(s.routes, ttcDeepseekRoute) {
		return fmt.Errorf("route %s is not registered (routes %v)", ttcDeepseekRoute, s.routes)
	}
	return nil
}

func (s *ttcState) readsWithNoOrigin(kind, state string) error {
	if err := s.reads(kind, state); err != nil {
		return err
	}
	if kind != string(sharing.WebFetch) {
		return fmt.Errorf("only web-fetch is per-origin, not %s", kind)
	}
	if !herr.Has(s.originErr, sharing.ReasonOriginNotAllowed) {
		return fmt.Errorf("a web-fetch permit to an unlisted origin: %v, want %s (no permitted origin)", s.originErr, sharing.ReasonOriginNotAllowed)
	}
	return nil
}

func (s *ttcState) reads(kind, state string) error {
	r, err := s.row(kind)
	if err != nil {
		return err
	}
	if string(r.State) != state {
		return fmt.Errorf("%s reads %s (%s), want %s", kind, r.State, r.Reason, state)
	}
	if r.About == "" {
		return fmt.Errorf("%s has no description", kind)
	}
	return nil
}

func (s *ttcState) othersOffOrUnavailable(except ...sharing.Kind) error {
	if len(s.rows) != len(sharing.Kinds()) {
		return fmt.Errorf("%d sender rows, want one per registry kind (%d)", len(s.rows), len(sharing.Kinds()))
	}
	var bad []string
	for _, r := range s.rows {
		if slices.Contains(except, r.Kind) {
			continue
		}
		info, ok := sharing.Describe(r.Kind)
		switch {
		case r.State != sharing.StateOff && r.State != sharing.StateUnavailable:
			bad = append(bad, fmt.Sprintf("%s reads %s, want off or unavailable", r.Kind, r.State))
		case r.About == "" || !ok || info.About != r.About:
			bad = append(bad, fmt.Sprintf("%s's description %q is not its registry description", r.Kind, r.About))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// ---- Sender registry ----

func (s *ttcState) sendersAtHead() error {
	s.rows = sharing.New(sharing.Config{}, nil).Senders()
	return nil
}

func (s *ttcState) renderTable() error {
	var b strings.Builder
	for i, r := range s.rows {
		state := string(r.State)
		if r.Reason != "" {
			state += " (" + string(r.Reason) + ")"
		}
		fmt.Fprintf(&b, "%2d %s\n   setting:  %s\n   endpoint: %s\n   fresh:    %s\n   about:    %s\n",
			i+1, r.Kind, r.Setting, r.EndpointSetting, state, r.About)
	}
	s.table = b.String()
	return nil
}

func (s *ttcState) listsKinds(n int) error {
	kinds := make([]sharing.Kind, 0, len(s.rows))
	for _, r := range s.rows {
		kinds = append(kinds, r.Kind)
		if info, ok := sharing.Describe(r.Kind); !ok || info.About != r.About {
			return fmt.Errorf("%s: Describe disagrees with Senders", r.Kind)
		}
	}
	if len(kinds) != n {
		return fmt.Errorf("the table lists %d kinds, want %d", len(kinds), n)
	}
	if !slices.Equal(kinds, sharing.Kinds()) {
		return fmt.Errorf("the table's order %v differs from sharing.Kinds() %v", kinds, sharing.Kinds())
	}
	return nil
}

func (s *ttcState) equalsGolden(rel string) error {
	path := filepath.Join("..", "..", "..", "internal", "host", "sharing", filepath.FromSlash(rel))
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the committed golden: %w", err)
	}
	want := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if s.table == want {
		return nil
	}
	got, exp := strings.Split(s.table, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(got) || i < len(exp); i++ {
		var g, e string
		if i < len(got) {
			g = got[i]
		}
		if i < len(exp) {
			e = exp[i]
		}
		if g != e {
			return fmt.Errorf("the sender table differs from %s at line %d:\n got: %q\nwant: %q", rel, i+1, g, e)
		}
	}
	return fmt.Errorf("the sender table differs from %s", rel)
}

// ---- A booted web host ----

func (s *ttcState) sinkRecordingHeld() error {
	s.sink = uploadsink.New(s.tb)
	s.hold = newTTCHold(s.sink.Origin())
	return nil
}

func (s *ttcState) bootWebWith(list string) error {
	if s.sink == nil {
		return errors.New("uploadsink is not recording")
	}
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		return err
	}
	var on strings.Builder
	for _, k := range ttcKinds(list) {
		fmt.Fprintf(&on, "      %s:\n        enabled: true\n", k)
	}
	got := make(chan auth.Service, 1)
	reps := make(chan report.Reporter, 1)
	gates := make(chan *sharing.Gate, 1)
	layer := "- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n" + on.String() +
		ttcChannelsLayer + "    - id: usage\n      name: " + usage.Name + "\n" +
		"    - id: browse\n      name: x.browse\n    - id: record\n      name: x.record\n    - id: gate\n      name: x.gate\n"
	items := []catalog.Item{
		ttcHandOver("x.browse", auth.Key, got),
		ttcHandOver("x.record", report.Key, reps),
		ttcHandOver("x.gate", sharing.ConfiguredKey, gates),
	}
	h, err := s.start(def, ttcLaunch{layer: layer, items: items, hold: s.hold})
	if err != nil {
		return err
	}
	s.host = h
	if s.auth, err = ttcReceive(got, "the sign-in service"); err != nil {
		return err
	}
	if s.rep, err = ttcReceive(reps, "the reporter"); err != nil {
		return err
	}
	if s.gate, err = ttcReceive(gates, "the configured gate"); err != nil {
		return err
	}
	for _, k := range ttcKinds(list) {
		r, ok := ttcStatus(s.gate, k)
		if !ok || r.State != sharing.StateOn {
			return fmt.Errorf("%s reads %s (%s) after boot, want on", k, r.State, r.Reason)
		}
	}
	return nil
}

func ttcStatus(g *sharing.Gate, kind string) (sharing.Status, bool) {
	for _, r := range g.Senders() {
		if string(r.Kind) == kind {
			return r, true
		}
	}
	return sharing.Status{}, false
}

func (s *ttcState) stats() (report.Stats, error) {
	svc, ok := s.rep.(*report.Service)
	if !ok {
		return report.Stats{}, fmt.Errorf("the reporter is a %T, not the host.report service", s.rep)
	}
	return svc.Stats(), nil
}

// ttcRecords are the log records of one OTLP JSON request body.
type ttcRecord struct {
	EventName string `json:"eventName"`
	Body      struct {
		StringValue string `json:"stringValue"`
	} `json:"body"`
	Attributes []struct {
		Key string `json:"key"`
	} `json:"attributes"`
}

func ttcRecords(body []byte) ([]ttcRecord, error) {
	var doc struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []ttcRecord `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	var out []ttcRecord
	for _, rl := range doc.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			out = append(out, sl.LogRecords...)
		}
	}
	return out, nil
}

// ---- Undeclared event refused ----

func (s *ttcState) declaredRecordReachesSink(event, fields string) error {
	d, ok := report.Lookup(event)
	if !ok {
		return fmt.Errorf("%s is not declared", event)
	}
	var names []string
	for _, f := range d.Entry.Fields {
		names = append(names, f.Name)
	}
	want := ttcKinds(fields)
	if !slices.Equal(names, want) {
		return fmt.Errorf("%s is declared with fields %v, want %v", event, names, want)
	}
	if err := ttcSignIn(s.auth); err != nil {
		return fmt.Errorf("opening the page: %w", err)
	}
	// ttcSignIn opens two pages, so two page views are recorded. The baseline
	// is taken only once every record the reporter handed to its channel has
	// reached uploadsink and no new one followed: a valid record exported late
	// can then never be counted against the refused one.
	if err := s.settleExports(); err != nil {
		return err
	}
	n := 0
	for _, r := range s.sink.Requests() {
		if r.Kind != string(d.Channel.Kind()) {
			return fmt.Errorf("a request reached the %s endpoint, want only %s", r.Kind, d.Channel.Kind())
		}
		recs, err := ttcRecords(r.Body)
		if err != nil {
			return fmt.Errorf("a request body is not OTLP JSON: %v: %s", err, r.Body)
		}
		for _, x := range recs {
			if x.EventName != event {
				continue
			}
			n++
			var keys []string
			for _, a := range x.Attributes {
				keys = append(keys, a.Key)
			}
			if !slices.Equal(keys, want) || x.Body.StringValue != "" {
				return fmt.Errorf("a %s record carries attributes %v and body %q, want only %v", event, keys, x.Body.StringValue, want)
			}
		}
	}
	if n < 2 {
		return fmt.Errorf("%d %s records reached uploadsink, want one per page opened (2)", n, event)
	}
	return nil
}

// ttcExported counts the log records across every request uploadsink holds.
func ttcExported(q []uploadsink.Request) int {
	n := 0
	for _, r := range q {
		recs, _ := ttcRecords(r.Body)
		n += len(recs)
	}
	return n
}

// settleExports waits until uploadsink holds exactly the records the reporter
// has sent (Stats.Sent), with Sent unchanged across the wait, and keeps those
// stats as the baseline.
func (s *ttcState) settleExports() error {
	deadline := time.Now().Add(ttcWait)
	for time.Now().Before(deadline) {
		st, err := s.stats()
		if err != nil {
			return err
		}
		if st.Sent < 2 {
			// The page views are not all handed over yet: look again shortly.
			s.sink.Wait(5*ttcReportEvery, func([]uploadsink.Request) bool { return false })
			continue
		}
		if !s.sink.Wait(time.Until(deadline), func(q []uploadsink.Request) bool { return ttcExported(q) >= st.Sent }) {
			break
		}
		again, err := s.stats()
		if err != nil {
			return err
		}
		if again == st && ttcExported(s.sink.Requests()) == st.Sent {
			s.before = st
			return nil
		}
	}
	st, _ := s.stats()
	return fmt.Errorf("uploadsink holds %d records, the reporter sent %d (stats %+v): the exports never settled", ttcExported(s.sink.Requests()), st.Sent, st)
}

func (s *ttcState) recordsWithExtraField(event, extra string) error {
	s.recErr = s.rep.Record(context.Background(), event, report.Fields{"view": "setup", extra: "free text the user typed"})
	return nil
}

func (s *ttcState) refusedWith(reason string) error {
	if !herr.Has(s.recErr, herr.Reason(reason)) {
		return fmt.Errorf("the record returned %v (kind %q), want %s", s.recErr, herr.Kind(s.recErr), reason)
	}
	return nil
}

func (s *ttcState) nothingQueued() error {
	before := s.sink.Count()
	leaked := func(q []uploadsink.Request) bool {
		return slices.ContainsFunc(q, func(r uploadsink.Request) bool {
			return strings.Contains(string(r.Body), "free text the user typed") || strings.Contains(string(r.Body), `"note"`)
		})
	}
	if s.sink.Wait(ttcIdle, leaked) {
		return errors.New("the refused record's field reached uploadsink")
	}
	if n := s.sink.Count(); n != before {
		return fmt.Errorf("uploadsink got %d more requests after the refused record", n-before)
	}
	st, err := s.stats()
	if err != nil {
		return err
	}
	if st.Refused != s.before.Refused+1 || st.Sent != s.before.Sent || st.Dropped != s.before.Dropped {
		return fmt.Errorf("the reporter's stats went from %+v to %+v, want one more refused and nothing sent or dropped", s.before, st)
	}
	return nil
}

// ---- Off-switch ----

func (s *ttcState) pageAndOperational() error {
	if err := ttcSignIn(s.auth); err != nil {
		return fmt.Errorf("opening the page: %w", err)
	}
	return s.rep.Record(context.Background(), "process.start", report.Fields{"os": ttcOSName()})
}

func (s *ttcState) heldFromEach(list string) error {
	if s.hold == nil {
		return errors.New("the egress holds nothing")
	}
	return s.hold.waitKinds(ttcKinds(list), ttcWait)
}

func (s *ttcState) setOffSwitch() error {
	var err error
	if s.before, err = s.stats(); err != nil {
		return err
	}
	s.gate.SetOff(true)
	// From here a request would reach uploadsink: nothing holds it.
	s.hold.release()
	if off, _ := s.gate.Off(); !off {
		return errors.New("the off-switch does not read set")
	}
	return nil
}

func (s *ttcState) pageAndBothAgain() error {
	if err := ttcSignIn(s.auth); err != nil {
		return fmt.Errorf("opening the page: %w", err)
	}
	ctx := context.Background()
	if err := s.rep.Record(ctx, usage.EventPageView, report.Fields{"view": "setup"}); err != nil {
		return fmt.Errorf("recording a product event: %w", err)
	}
	if err := s.rep.Record(ctx, "process.start", report.Fields{"os": ttcOSName()}); err != nil {
		return fmt.Errorf("recording an operational event: %w", err)
	}
	s.after = 2
	return nil
}

func (s *ttcState) noRequestWithinIdle() error {
	if s.sink.Wait(ttcIdle, func(q []uploadsink.Request) bool { return len(q) > 0 }) || s.sink.Count() != 0 {
		return fmt.Errorf("uploadsink recorded %d requests (kinds %v)", s.sink.Count(), s.sink.Kinds())
	}
	return nil
}

func (s *ttcState) droppedAfterOff() error {
	st, err := s.stats()
	if err != nil {
		return err
	}
	if st.Sent != s.before.Sent || st.Dropped-s.before.Dropped < s.after || st.Refused != s.before.Refused {
		return fmt.Errorf("the reporter's stats went from %+v to %+v, want nothing more sent and at least %d more dropped", s.before, st, s.after)
	}
	return nil
}

func (s *ttcState) permitsEndWith(list, reason string) error {
	held := s.hold.all()
	for _, e := range held {
		select {
		case <-e.done:
		case <-time.After(ttcWait):
			return fmt.Errorf("a held %s request was still open after the off-switch", e.kind)
		}
	}
	for _, k := range ttcKinds(list) {
		n := 0
		for _, e := range held {
			if e.kind != k {
				continue
			}
			n++
			if !herr.Has(e.cause, herr.Reason(reason)) {
				return fmt.Errorf("a held %s request's permit context ended with %v, want %s", k, e.cause, reason)
			}
		}
		if n == 0 {
			return fmt.Errorf("no %s request was held", k)
		}
	}
	for _, e := range held {
		if !slices.Contains(ttcKinds(list), e.kind) {
			return fmt.Errorf("a request to the %s endpoint was made", e.kind)
		}
	}
	return nil
}

func InitializeScenario_senders_uploads_importer_and_updater_typed_telemetry_channels_and_shell_usage_counting(ctx *godog.ScenarioContext) {
	s := &ttcState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = ttcState{tb: &ttcTB{TB: ttcOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		var errs []error
		for _, h := range s.hosts {
			if !h.stopped {
				errs = append(errs, h.stop())
			}
		}
		errs = append(errs, s.tb.finish())
		if ferr := errors.Join(errs...); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})

	ctx.Step(`^uploadsink is recording on loopback$`, s.sinkRecording)
	ctx.Step(`^each shipped profile is prepared on a fresh temp home with every M5 sender endpoint pointed at uploadsink and host\.report's flushInterval set to 10 ms$`, s.prepareEveryProfile)
	ctx.Step(`^each profile boots, the page is opened, a turn runs, a product and an operational event are recorded and the host idles for 50 report intervals on the real clock$`, s.runEveryProfile)
	ctx.Step(`^every shipped profile booted, ran its turn and stopped cleanly$`, s.everyProfileRanCleanly)
	ctx.Step(`^uploadsink recorded zero requests$`, s.sinkRecordedZero)
	ctx.Step(`^no profile made any outbound request$`, s.noOutboundRequest)
	ctx.Step(`^every reporter sent nothing and dropped both events$`, s.reportersSentNothing)

	ctx.Step(`^a loopback model fake$`, s.loopbackModelFake)
	ctx.Step(`^a fresh temp home whose only configuration is a model provider route to the loopback model fake with "([^"]*)" switched on$`, s.routeHome)
	ctx.Step(`^the web profile boots and sharing\.Gate\.Senders\(\) is read$`, s.bootWithRoute)
	ctx.Step(`^the web profile boots on a fresh temp home with no model route and sharing\.Gate\.Senders\(\) is read$`, s.bootWithoutRoute)
	ctx.Step(`^the model provider route is registered$`, s.routeRegistered)
	ctx.Step(`^"([^"]*)" reads "([^"]*)" with no permitted origin$`, s.readsWithNoOrigin)
	ctx.Step(`^"([^"]*)" reads "([^"]*)"$`, s.reads)
	ctx.Step(`^every other kind reads "off" or "unavailable" with its description$`, func() error {
		return s.othersOffOrUnavailable(sharing.WebFetch, sharing.ModelRequest)
	})
	ctx.Step(`^every kind but "([^"]*)" reads "off" or "unavailable" with its description$`, func(kind string) error {
		return s.othersOffOrUnavailable(sharing.Kind(kind))
	})

	ctx.Step(`^sharing\.Senders\(\) at HEAD$`, s.sendersAtHead)
	ctx.Step(`^the sender table is rendered$`, s.renderTable)
	ctx.Step(`^it lists (\d+) kinds in the order of sharing\.Kinds\(\)$`, s.listsKinds)
	ctx.Step(`^it equals the committed golden "([^"]*)"$`, s.equalsGolden)

	ctx.Step(`^the web profile is booted with "([^"]*)" on toward uploadsink, the typed channels and usage counting mounted$`, s.bootWebWith)
	ctx.Step(`^a "([^"]*)" record declared with fields "([^"]*)" reaches uploadsink carrying only those fields$`, s.declaredRecordReachesSink)
	ctx.Step(`^a caller records "([^"]*)" with an extra free-text field "([^"]*)"$`, s.recordsWithExtraField)
	ctx.Step(`^the record is refused with "([^"]*)"$`, s.refusedWith)
	ctx.Step(`^nothing is queued$`, s.nothingQueued)

	ctx.Step(`^uploadsink is recording on loopback and the egress holds every request to it open$`, s.sinkRecordingHeld)
	ctx.Step(`^the shell page is opened and an operational event is recorded$`, s.pageAndOperational)
	ctx.Step(`^the egress holds an open request toward uploadsink from each of "([^"]*)"$`, s.heldFromEach)
	ctx.Step(`^the off-switch is set$`, s.setOffSwitch)
	ctx.Step(`^the shell page is opened again and a product and an operational event are recorded$`, s.pageAndBothAgain)
	ctx.Step(`^no request reaches uploadsink within 50 report intervals$`, s.noRequestWithinIdle)
	ctx.Step(`^the reporter dropped the events recorded after the off-switch$`, s.droppedAfterOff)
	ctx.Step(`^each permit context of "([^"]*)" ends with "([^"]*)"$`, s.permitsEndWith)
}

func TestE2E_senders_uploads_importer_and_updater_typed_telemetry_channels_and_shell_usage_counting(t *testing.T) {
	ttcOuterT = t
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_typed_telemetry_channels_and_shell_usage_counting",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_typed_telemetry_channels_and_shell_usage_counting,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"senders_uploads_importer_and_updater_typed_telemetry_channels_and_shell_usage_counting.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
