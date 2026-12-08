package sharing_test

import (
	"context"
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
	"testing"
	"time"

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
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/usage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// m5Kinds are the eight registry kinds that get their first production sender
// in M5 (architecture.md sec. 2, "M5 optional sender kinds").
var m5Kinds = []sharing.Kind{
	sharing.SessionUpload, sharing.SessionLogContribution, sharing.Feedback, sharing.Analytics,
	sharing.Telemetry, sharing.UpdateCheck, sharing.Translation, sharing.SpeechAudio,
}

// browse is the x.browse probe: it hands over the host's sign-in service, so
// the test can sign in through a fresh launch link once the launch is ready.
func browse(got chan<- auth.Service) catalog.Item {
	return catalog.Item{Name: "x.browse", Component: cordis.Define("x.browse", func(ctx *cordis.Context, _ cordis.None) error {
		a, err := auth.Key.Get(ctx)
		if err == nil {
			select {
			case got <- a:
			default:
			}
		}
		return err
	}, cordis.WithInject(auth.Key.Name()))}
}

// signIn follows a fresh launch link and opens the shell's landing page again
// (setup, on a fresh home): the shell's page path runs twice.
func signIn(a auth.Service) error {
	link, err := a.Mint()
	if err != nil {
		return err
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second}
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

// fakeRoute is the keyless model route a turn runs on: x.route registers it
// on llm.runtime in process, so its calls never pass util.egress.
const fakeRoute = "fake"

// routeItem is the x.route catalogue item: it registers fakeRoute, answering
// through tr, on llm.runtime for as long as its fiber lives.
func routeItem(tr *fakemodel.Transport) catalog.Item {
	return catalog.Item{Name: "x.route", Component: cordis.Define("x.route", func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = ctx.Effect("x.route", func() (cordis.Disposer, error) {
			reg, err := rt.Register("x.route", llm.Route{ID: fakeRoute, Models: []llm.Model{{Name: fakemodel.ModelName}}, Adapter: fakemodel.NewAdapter(tr)})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name()))}
}

// handOver is a probe item that hands the service under key to got once mounted.
func handOver[T any](name string, key cordis.ServiceKey[T], got chan<- T) catalog.Item {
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

// launch is one boot of launchOn: the overlay layer, the extra catalogue items,
// the process's standard streams (nil: an input nobody writes) and what runs
// once the launch is ready (nil: nothing).
type launch struct {
	layer string
	items []catalog.Item
	args  []string
	stdio *bootlaunch.Stdio
	while func()
}

// launchOn boots def on a fresh temp home whose every M5 kind's endpoint is
// the sink, with l's overlay layer, the egress recorder in place of
// util.egress (any request but to the sink fails the test) and l's items in
// the catalogue; when ready it runs l.while (if any), then stops the launch,
// which may have stopped itself (headless, after its one task).
func launchOn(t *testing.T, def profile.Definition, sink *uploadsink.Sink, l launch) *egresstest.Recorder {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	homeDir := filepath.Join(dir, "home")
	var kinds strings.Builder
	for _, k := range m5Kinds {
		fmt.Fprintf(&kinds, "      %s:\n        endpoint: %s\n", k, sink.Endpoint(string(k)))
	}
	overlay := "- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n" + kinds.String() + l.layer
	if def.Name == profile.Web {
		overlay += "- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n" +
			"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n"
	}
	file := filepath.Join(dir, "overlay.yml")
	temphome.Write(t, file, overlay)

	rec := egresstest.New(t, sink.Origin())
	sets := builtin.Sets()
	for _, set := range sets {
		for i := range set {
			if set[i].Name == egress.Name {
				set[i].Component = rec.Component()
			}
		}
	}
	if len(l.items) > 0 {
		sets = append(sets, l.items)
	}
	cat, err := catalog.Build(sets...)
	if err != nil {
		t.Fatal(err)
	}
	app := bootlaunch.NewApp()
	var stderr testkit.Buffer
	args := append([]string{"dsh", def.Name}, l.args...)
	opts := boot.Options{
		Request: bootlaunch.Request{Args: args, Cwd: dir, Home: homeDir, Profile: def.Name, Overlays: []string{file}},
		Profile: def, Catalog: cat, App: app, Stderr: &stderr,
	}
	opts.Stdio = l.stdio
	if opts.Stdio == nil {
		// The headless runner and the sdk carrier read an input nobody writes.
		in, w := io.Pipe()
		t.Cleanup(func() { _ = w.Close() })
		opts.Stdio = &bootlaunch.Stdio{In: in, Out: io.Discard}
	}
	done := make(chan int, 1)
	go func() { done <- boot.Process(context.Background(), opts) }()
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("%s ended with %d before ready:\n%s", def.Name, status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("%s never reached ready:\n%s", def.Name, stderr.String())
	}
	if l.while != nil {
		l.while()
		if t.Failed() {
			t.Logf("%s's diagnostics:\n%s", def.Name, stderr.String())
		}
	}
	app.Stop(bootlaunch.Completed, output.OK)
	select {
	case status := <-done:
		if status != output.OK {
			t.Fatalf("%s stopped with %d:\n%s", def.Name, status, stderr.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("%s did not stop:\n%s", def.Name, stderr.String())
	}
	return rec
}

// reportEvery is the report interval the fresh-home launches run with: the
// typed channels flush a record at most this long after it is queued.
const reportEvery = 10 * time.Millisecond

// idleFor is how long a launch idles after its turn: many report intervals,
// ended early (and failed) by any request reaching the collector.
const idleFor = 50 * reportEvery

// sendersLayer mounts the typed channels (host.otlplog, host.report at
// reportEvery) as the layer that opts in inserts them, with every kind still
// off, the x.record probe that hands the reporter over and the fake model
// route. Only web mounts
// storage.db, the home database host.report keeps the identifier in; the
// layer adds it to the others.
func sendersLayer(def profile.Definition) string {
	layer := "- insert:\n    - id: otlplog\n      name: host.otlplog\n" +
		"    - id: report\n      name: host.report\n      config:\n        flushInterval: 10000000\n" +
		"    - id: record\n      name: x.record\n    - id: route\n      name: x.route\n"
	if def.Name != profile.Web {
		layer += "    - id: storage.db\n      name: storage.db\n"
	}
	return layer
}

// turnSDK is the sdk client over the pipes: initialize, a session on the fake
// route, one prompt and the wait for its turn.
func turnSDK(in io.Writer, out io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn := jsonrpc.Serve(ctx, out, in, jsonrpc.Options{})
	defer conn.Close()
	var init protocol.InitializeResult
	if err := conn.Call(ctx, protocol.InitializeMethod, protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "freshhome", Version: "0"}}, &init); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	var created protocol.SessionCreateResult
	if err := conn.Call(ctx, "session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: fakeRoute, Model: fakemodel.ModelName}}, &created); err != nil {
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

// turnWeb runs one turn on the fake route through the conversation commands the
// shell's composer posts to.
func turnWeb(cmds conversation.Commands, workspace string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := cmds.Create(ctx, conversation.CreateRequest{Workspace: workspace})
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	_, err = cmds.Prompt(ctx, conversation.PromptRequest{Session: c.Session, RequestID: "m1", Text: "ping"})
	return err
}

// M5-TC-07, INV-M5-1: every shipped profile, launched on a fresh home whose M5
// sender kinds all name the recording collector, sends nothing -- no request
// leaves the egress at all -- while the page is opened (web), a turn runs on
// the model route (every profile with a model-facing entry: web, headless,
// sdk), an event of each typed channel is recorded and the host idles for many
// report intervals with the typed channels mounted, all kinds still off.
// Admin mounts no egress, model or report channel: it only boots and idles.
//
//dsh:test DH-T-HOST-22
func TestAFreshHomeSendsNothingInAnyProfile(t *testing.T) {
	for _, def := range profile.Definitions() {
		t.Run(def.Name, func(t *testing.T) {
			sink := uploadsink.New(t)
			tr := fakemodel.NewTransport(t)
			reporters := make(chan report.Reporter, 1)
			l := launch{}
			if def.Name != profile.Admin {
				l.layer = sendersLayer(def)
				l.items = append(l.items, routeItem(tr), handOver("x.record", report.Key, reporters))
			}
			workspace := t.TempDir()
			var turn func() error
			switch def.Name {
			case profile.Web:
				got := make(chan auth.Service, 1)
				cmds := make(chan conversation.Commands, 1)
				l.items = append(l.items, browse(got), handOver("x.turn", conversation.Key, cmds))
				l.layer += "    - id: browse\n      name: x.browse\n    - id: turn\n      name: x.turn\n" +
					"- id: host.conversation\n  name: host.conversation\n  merge:\n    route: " + fakeRoute + "\n    models: [" + fakemodel.ModelName + "]\n"
				turn = func() error {
					if err := signIn(<-got); err != nil {
						return fmt.Errorf("the shell: %w", err)
					}
					return turnWeb(<-cmds, workspace)
				}
			case profile.Headless:
				// The task is read from the input; the run stops the launch
				// once its turn is done, so the idle comes first.
				in, w := io.Pipe()
				t.Cleanup(func() { _ = w.Close() })
				l.stdio = &bootlaunch.Stdio{In: in, Out: io.Discard}
				l.layer += "- id: cli.headless\n  name: cli.headless\n  merge:\n    route: " + fakeRoute + "\n"
				turn = func() error {
					_, err := io.WriteString(w, "ping\n")
					_ = w.Close()
					return err
				}
			case profile.SDK:
				serverIn, cin := io.Pipe()
				cout, serverOut := io.Pipe()
				t.Cleanup(func() { _ = cin.Close(); _ = serverOut.Close() })
				l.stdio = &bootlaunch.Stdio{In: serverIn, Out: serverOut}
				turn = func() error { return turnSDK(cin, cout) }
			}
			if turn != nil {
				tr.Script(fakemodel.Reply("pong"))
			}
			l.while = func() {
				var rep report.Reporter
				if def.Name != profile.Admin {
					select {
					case rep = <-reporters:
					case <-time.After(30 * time.Second):
						t.Error("the reporter never mounted")
					}
				}
				if turn != nil {
					if err := turn(); err != nil {
						t.Errorf("the turn: %v", err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					if err := tr.WaitRequests(ctx, 1); err != nil {
						t.Errorf("the turn never reached the model route: %v", err)
					}
					cancel()
				}
				if rep != nil {
					ctx := context.Background()
					if err := rep.Record(ctx, "ui.page_view", report.Fields{"view": "setup"}); err != nil {
						t.Errorf("recording a product event: %v", err)
					}
					if err := rep.Record(ctx, "process.start", report.Fields{"os": osName()}); err != nil {
						t.Errorf("recording an operational event: %v", err)
					}
				}
				if sink.Wait(idleFor, func(r []uploadsink.Request) bool { return len(r) > 0 }) {
					t.Errorf("a request reached the collector while %s idled", def.Name)
				}
				if s, ok := rep.(*report.Service); ok {
					if st := s.Stats(); st.Sent != 0 || st.Dropped < 2 {
						t.Errorf("the reporter's stats %+v, want nothing sent and both events dropped", st)
					}
				}
			}
			rec := launchOn(t, def, sink, l)
			if reqs := rec.Requests(); len(reqs) != 0 {
				t.Errorf("a fresh %s home made %d requests: %+v", def.Name, len(reqs), reqs)
			}
			if n := sink.Count(); n != 0 {
				t.Errorf("the collector got %d requests from a fresh %s home", n, def.Name)
			}
		})
	}
}

// osName is process.start's os value for this host.
func osName() string {
	switch runtime.GOOS {
	case "windows", "linux", "darwin":
		return runtime.GOOS
	}
	return "other"
}

// M5-TC-07, INV-M5-1: each M5 kind turned on by itself in the web profile,
// with the typed channels and usage counting mounted as the layer that opts in
// inserts them: the shell's page views reach the collector only under
// analytics, as declared ui.page_view events, and no request reaches any other
// kind's endpoint. A kind whose sender is not built yet sends nothing.
//
//dsh:test DH-T-HOST-22
//dsh:test DH-T-UICORE-15
func TestEachM5KindOnByItselfSendsOnlyItsOwn(t *testing.T) {
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range m5Kinds {
		t.Run(string(k), func(t *testing.T) {
			sink := uploadsink.New(t)
			got := make(chan auth.Service, 1)
			probe := browse(got)
			layer := fmt.Sprintf("- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n      %s:\n        enabled: true\n", k) +
				"- insert:\n    - id: otlplog\n      name: host.otlplog\n" +
				"    - id: report\n      name: host.report\n      config:\n        flushInterval: 10000000\n" +
				"    - id: usage\n      name: ui.usage\n" +
				"    - id: browse\n      name: x.browse\n"
			launchOn(t, def, sink, launch{layer: layer, items: []catalog.Item{probe}, while: func() {
				if err := signIn(<-got); err != nil {
					t.Errorf("the shell: %v", err)
				}
				if k == sharing.Analytics && !sink.Wait(10*time.Second, func(r []uploadsink.Request) bool { return len(r) > 0 }) {
					t.Error("no page view reached the collector under analytics")
				}
			}})
			kinds := sink.Kinds()
			switch {
			case k == sharing.Analytics:
				if !slices.Equal(kinds, []string{string(k)}) {
					t.Errorf("requests reached %v, want only %s", kinds, k)
				}
				for _, r := range sink.Requests() {
					if !strings.Contains(string(r.Body), `"ui.page_view"`) || !strings.Contains(string(r.Body), `{"key":"view","value":{"stringValue":"setup"}}`) {
						t.Errorf("an analytics request is not the setup page view: %s", r.Body)
					}
				}
			case len(kinds) != 0:
				t.Errorf("with only %s on, requests reached %v", k, kinds)
			}
		})
	}
}

// P-23 (DH-E-HOST-3 Then (2), per row): the sharing rows a fresh home reads
// after boot. With one model provider route configured -- llm.deepseek over a
// loopback model fake, model-request enabled for its endpoint -- web-fetch
// reads on with no permitted origin (a permit to any origin is refused),
// model-request reads on, and every other kind reads off or unavailable with
// its description. The same read on a fresh home with no route shows
// model-request off. The boot itself sends nothing to the fake.
//
//dsh:test DH-T-HOST-22
func TestFreshHomeSharingRowsReadAsSettled(t *testing.T) {
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	modelFake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the boot reached the model fake: %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	t.Cleanup(modelFake.Close)
	route := fmt.Sprintf("- insert:\n    - id: deepseek\n      name: llm.deepseek\n      config:\n        baseURL: %[1]q\n"+
		"- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n      model-request:\n        enabled: true\n        endpoint: %[1]q\n", modelFake.URL)
	for _, tc := range []struct {
		name         string
		layer        string
		modelRequest sharing.State
	}{
		{"one route", route, sharing.StateOn},
		{"no route", "", sharing.StateOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := uploadsink.New(t)
			gates := make(chan *sharing.Gate, 1)
			runtimes := make(chan *llm.Runtime, 1)
			layer := tc.layer + "- insert:\n    - id: gate\n      name: x.gate\n    - id: runtime\n      name: x.runtime\n"
			items := []catalog.Item{handOver("x.gate", sharing.ConfiguredKey, gates), handOver("x.runtime", llm.RuntimeKey, runtimes)}
			launchOn(t, def, sink, launch{layer: layer, items: items, while: func() {
				var g *sharing.Gate
				var rt *llm.Runtime
				for g == nil || rt == nil {
					select {
					case g = <-gates:
					case rt = <-runtimes:
					case <-time.After(30 * time.Second):
						t.Error("the gate or the model runtime was never handed over")
						return
					}
				}
				if routed := slices.Contains(rt.Routes(), "deepseek-official"); routed != (tc.modelRequest == sharing.StateOn) {
					t.Errorf("the deepseek route registered: %t, want %t (routes %v)", routed, tc.modelRequest == sharing.StateOn, rt.Routes())
				}
				rows := g.Senders()
				if len(rows) != len(sharing.Kinds()) {
					t.Errorf("%d sender rows, want one per registry kind (%d)", len(rows), len(sharing.Kinds()))
				}
				for _, st := range rows {
					if st.About == "" {
						t.Errorf("%s has no description", st.Kind)
					}
					switch st.Kind {
					case sharing.WebFetch:
						if st.State != sharing.StateOn {
							t.Errorf("web-fetch reads %s (%s), want on", st.State, st.Reason)
						}
						if _, err := g.PermitTo(context.Background(), sharing.WebFetch, modelFake.URL); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
							t.Errorf("a web-fetch permit on a fresh home: %v, want %s (no permitted origin)", err, sharing.ReasonOriginNotAllowed)
						}
					case sharing.ModelRequest:
						if st.State != tc.modelRequest {
							t.Errorf("model-request reads %s (%s), want %s", st.State, st.Reason, tc.modelRequest)
						}
					default:
						if st.State != sharing.StateOff && st.State != sharing.StateUnavailable {
							t.Errorf("%s reads %s, want off or unavailable", st.Kind, st.State)
						}
					}
				}
			}})
			if n := sink.Count(); n != 0 {
				t.Errorf("the collector got %d requests", n)
			}
		})
	}
}
