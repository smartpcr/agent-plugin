// Package web is the keyless browser lane's harness (impl.md 21.12,
// DH-D-WEBAPP-6, C85): Start runs the built `dsh web --port 0 --no-open` on a
// temp home with the replay layer in place of the provider, opens a fresh
// headless Chromium profile through internal/testkit/browser after
// browser.Require, and hands the test the origin, the sign-in link and the
// browser. When the test ends the run is stopped, its tripwires are checked
// (Tripwires: a console error, an unused recording or a stream reset fails the
// test) and, on a failure, its evidence is saved under the test's artifact
// directory (go test -artifacts keeps it).
//
// A package whose tests call Start needs the dshbin TestMain:
//
//	func TestMain(m *testing.M) { dshbin.Main(m) }
package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// TermHost is the terminal host program Start runs dsh through: host.launch
// prints the launch link only on a character device.
const TermHost = "./internal/testkit/web/testdata/termhost"

// LinkTimeout bounds the wait for the launch link.
var LinkTimeout = 2 * time.Minute

// linkWait is the context Start waits for the launch link under: LinkTimeout
// from now. The kit's own tests replace it to end the wait on a handshake.
var linkWait = func() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), LinkTimeout)
}

// Options is one run of the lane.
type Options struct {
	// Binary is the dsh binary; empty is dshbin.Path(t), this checkout's release build.
	Binary string
	// Home is the DSH_HOME the run uses and the caller owns; empty is a fresh
	// temp home, removed when the test ends.
	Home string
	// Replay is a recording directory (session.jsonl, and scenario.json naming
	// the route and model); when set, a layer inserts llm.replay over it, so
	// every model attempt is answered from it and no key is needed.
	Replay string
	// Browser is the Chromium binary, exported as DSH_BROWSER for the test (so
	// a parallel test cannot set it); empty keeps DSH_BROWSER, else the runner's Chrome.
	Browser string
	// Profile is the browser profile directory, absent or empty; empty is a
	// fresh one under the test's temp directory.
	Profile string
	// Env is added to dsh's environment after DSH_HOME.
	Env []string
	// Layers are more configuration layer files, applied after the replay's.
	Layers []string
}

// Instance is a started run.
type Instance struct {
	// URL is the origin dsh web listens on (http://127.0.0.1:PORT).
	URL string
	// SignIn is the launch link host.launch printed; navigating to it signs the
	// browser in.
	SignIn string
	// Browser is the run's headless Chromium, its console and requests recorded.
	Browser *browser.Browser
	// Home is the DSH_HOME of the run.
	Home string

	t        testing.TB
	host     *launcher.Host
	page     page
	cancel   context.CancelFunc
	replay   string
	requests string

	once  sync.Once
	wires Tripwires
}

// page is what Start and Stop need of the browser; Chromium in the lane, a
// stand-in in the harness's own test, where the stub browser speaks no CDP.
type page interface {
	BeforeEachDocument(js string) error
	Evidence() browser.Evidence
	Close() error
	evalString(expr string) (string, error)
}

type chromium struct{ *browser.Browser }

func (c chromium) evalString(expr string) (string, error) {
	return browser.Eval[string](c.Browser, expr)
}

// The seams the harness's own test replaces.
var (
	requireBrowser = func(t testing.TB) { t.Helper(); browser.Require(t) }
	openPage       = func(ctx context.Context, profile string) (page, *browser.Browser, error) {
		b, err := browser.New(ctx, profile)
		if err != nil {
			return nil, nil, err
		}
		return chromium{b}, b, nil
	}
)

var (
	launchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	token      = regexp.MustCompile(`([?&]token=)[A-Za-z0-9_\-]+`)
	formToken  = regexp.MustCompile(`(name="_token"[^>]*?\svalue=")[^"]+`)
	control    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
)

// redact blanks every launch token and page form token in s: the test's output
// and its saved evidence outlive the run and are uploaded by the lane, and each
// token is a credential.
func redact(s string) string {
	return formToken.ReplaceAllString(token.ReplaceAllString(s, "${1}REDACTED"), "${1}REDACTED")
}

// quietT is a testing.TB that redacts what the kit prints: a tripwire can quote
// the launch link the browser opened, and launcher.Spawn logs a surviving
// tree's whole terminal text.
type quietT struct{ testing.TB }

func (q quietT) Logf(f string, a ...any) {
	q.TB.Helper()
	q.TB.Log(redact(fmt.Sprintf(f, a...)))
}

func (q quietT) Errorf(f string, a ...any) {
	q.TB.Helper()
	q.TB.Error(redact(fmt.Sprintf(f, a...)))
}

func (q quietT) Fatalf(f string, a ...any) {
	q.TB.Helper()
	q.TB.Fatal(redact(fmt.Sprintf(f, a...)))
}

// Start runs o and fails t (never skips it) when the browser is missing, too
// old or does not start, or when dsh prints no launch link. The run is stopped
// and checked when t ends; Stop does it sooner.
func Start(t testing.TB, o Options) *Instance {
	t.Helper()
	t = quietT{t}
	if o.Browser != "" {
		t.Setenv(browser.EnvBrowser, o.Browser)
	}
	requireBrowser(t)
	bin := o.Binary
	if bin == "" {
		bin = dshbin.Path(t)
	}
	host := dshbin.Program(t, TermHost)
	short := shortT{t}
	root := o.Home
	if root == "" {
		root = temphome.New(short).Root()
	}
	in := &Instance{Home: root, t: t, replay: o.Replay}
	args := []string{host, bin, "--home", root}
	if o.Replay != "" {
		layer, requests, err := replayLayer(short.TempDir(), o.Replay)
		if err != nil {
			t.Fatalf("web: %v", err)
		}
		in.requests = requests
		args = append(args, "--layer", layer)
	}
	for _, l := range o.Layers {
		args = append(args, "--layer", l)
	}
	args = append(args, "web", "--port", "0", "--no-open")
	in.host = launcher.Spawn(t, launcher.Program{Argv: args, Env: append([]string{"DSH_HOME=" + root}, o.Env...)})
	t.Cleanup(func() { in.Stop() })

	ctx, cancel := linkWait()
	defer cancel()
	exited := false
	err := procwait.Poll(ctx, func() bool {
		in.SignIn = launchLink.FindString(in.terminal())
		select {
		case <-in.host.Process.Exited():
			exited = true
		default:
		}
		return in.SignIn != "" || exited
	})
	if err != nil || in.SignIn == "" {
		t.Fatalf("web: dsh web printed no launch link (exited=%v, %v):\nstdout:\n%s\nterminal:\n%s", exited, err, in.host.Stdout.String(), in.terminal())
	}
	in.URL, _, _ = strings.Cut(in.SignIn, "/?token=")
	if !strings.HasPrefix(in.URL, "http://127.0.0.1:") {
		t.Fatalf("web: dsh web listens on %s, not IPv4 loopback", in.URL)
	}

	profile := o.Profile
	if profile == "" {
		profile = filepath.Join(t.TempDir(), "profile")
	}
	bctx, bcancel := context.WithCancel(context.Background())
	p, b, err := openPage(bctx, profile)
	if err != nil {
		bcancel()
		t.Fatalf("web: %v", err)
	}
	in.page, in.Browser, in.cancel = p, b, bcancel
	if err := p.BeforeEachDocument(resetRecorder); err != nil {
		t.Fatalf("web: installing the reset recorder: %v", err)
	}
	return in
}

// SignInAgain is a fresh launch link for another browser, as a person asks a
// running dsh for one: launch.open with print on the control endpoint of the
// host's runtime record, then the new link it prints on its terminal. Launch
// tokens are one-time and a browser session cookie is one peer, so a second
// browser signs in with its own link rather than a copy of the first's cookie.
func (in *Instance) SignInAgain(t testing.TB) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(in.Home, "run", "web-*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("web: %s/run holds runtime records %v (%v), want exactly one", in.Home, paths, err)
	}
	data, err := os.ReadFile(paths[0])
	var rec struct {
		Socket string `json:"socket"`
	}
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil || rec.Socket == "" {
		t.Fatalf("web: the runtime record %s names no control socket (%v)", paths[0], err)
	}
	seen := len(launchLink.FindAllString(in.terminal(), -1))
	ctx, cancel := context.WithTimeout(context.Background(), LinkTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", rec.Socket)
	if err != nil {
		t.Fatalf("web: dialling the control endpoint: %v", err)
	}
	c := jsonrpc.Serve(ctx, conn, conn, jsonrpc.Options{})
	var how json.RawMessage
	err = c.Call(ctx, "launch.open", map[string]any{"print": true}, &how)
	c.Close()
	conn.Close()
	if err != nil {
		t.Fatalf("web: launch.open: %v", err)
	}
	var link string
	if procwait.Poll(ctx, func() bool {
		if all := launchLink.FindAllString(in.terminal(), -1); len(all) > seen {
			link = all[len(all)-1]
		}
		return link != ""
	}) != nil {
		t.Fatalf("web: launch.open answered %s but dsh printed no new launch link", how)
	}
	return link
}

// terminal is what dsh rendered on its terminal, control sequences removed.
func (in *Instance) terminal() string {
	return control.ReplaceAllString(in.host.Stderr.String(), "")
}

// Stop reads the tripwires, closes the browser, stops dsh's process tree,
// fails the test on every tripwire that fired and, when the test failed, saves
// the run's evidence. It returns the record; it is idempotent.
func (in *Instance) Stop() Tripwires {
	in.once.Do(func() {
		t := in.t
		var html string
		if in.page != nil {
			// Run the page's queued tasks before sampling, so a reset that
			// was already in flight is counted, not lost in Close's drain.
			if _, err := in.page.evalString(drainTasks); err != nil {
				in.wires.ConsoleErrors = append(in.wires.ConsoleErrors, "web: draining the page: "+err.Error())
			}
			if s, err := in.page.evalString(readResets); err != nil {
				in.wires.ConsoleErrors = append(in.wires.ConsoleErrors, "web: reading the recorded resets: "+err.Error())
			} else if r, err := parseResets(s); err != nil {
				in.wires.ConsoleErrors = append(in.wires.ConsoleErrors, err.Error())
			} else {
				in.wires.Resets = r
			}
			html, _ = in.page.evalString(`document.documentElement ? document.documentElement.outerHTML : ''`)
			closeErr := in.page.Close()
			in.cancel()
			ev := in.page.Evidence()
			in.wires.ConsoleErrors = append(append([]string(nil), ev.ConsoleErrors...), in.wires.ConsoleErrors...)
			if closeErr != nil {
				in.wires.ConsoleErrors = append(in.wires.ConsoleErrors, closeErr.Error())
			}
		}
		if err := in.host.Stop(); err != nil {
			t.Errorf("web: stopping dsh web: %v", err)
		}
		if in.requests != "" {
			unused, err := unusedRecordings(in.replay, in.requests)
			if err != nil {
				t.Errorf("web: counting the unused recordings: %v", err)
			}
			in.wires.UnusedRecordings = unused
		}
		for _, l := range [][]string{in.wires.ConsoleErrors, in.wires.Resets} {
			for i := range l {
				l[i] = redact(l[i])
			}
		}
		in.wires.Check(t)
		if t.Failed() {
			in.saveEvidence(html)
		}
	})
	return in.wires
}

// saveEvidence writes the run's evidence under t's artifact directory.
func (in *Instance) saveEvidence(html string) {
	t := in.t
	dir := t.ArtifactDir()
	files := map[string]string{
		"host.log": redact("stdout:\n" + in.host.Stdout.String() + "\nterminal:\n" + in.terminal()),
	}
	if b, err := json.MarshalIndent(in.wires, "", "  "); err == nil {
		files["tripwires.json"] = string(b) + "\n"
	}
	if in.page != nil {
		ev := in.page.Evidence()
		var log strings.Builder
		for _, s := range ev.ConsoleErrors {
			fmt.Fprintf(&log, "error: %s\n", s)
		}
		for _, v := range ev.Violations {
			fmt.Fprintf(&log, "csp: %s blocked %s at %s:%d\n", v.Directive, v.BlockedURI, v.SourceFile, v.Line)
		}
		for _, r := range ev.Requests {
			fmt.Fprintf(&log, "request: %s %s %d %s\n", r.Method, r.URL, r.Status, r.Failed)
		}
		for _, s := range ev.Faults {
			fmt.Fprintf(&log, "fault: %s\n", s)
		}
		files["console.log"] = redact(log.String())
		files["page.html"] = redact(html)
	}
	var errs []error
	for name, text := range files {
		errs = append(errs, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	if err := errors.Join(errs...); err != nil {
		t.Errorf("web: saving the evidence: %v", err)
		return
	}
	t.Logf("web: the run's evidence is in %s", dir)
}

// replayLayer writes, in work, the layer inserting llm.replay over dir and the
// requests directory the replay writes each attempt into.
func replayLayer(work, dir string) (layer, requests string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	route, model := "replay", "replay"
	if _, err := os.Stat(filepath.Join(abs, replay.ScenarioFile)); err == nil {
		m, err := replay.ReadScenario(abs)
		if err != nil {
			return "", "", err
		}
		route, model = m.Route, cmp.Or(m.Model, model)
	}
	requests = filepath.Join(work, "requests")
	if err := os.MkdirAll(requests, 0o700); err != nil {
		return "", "", err
	}
	text := "- insert:\n    - id: replay\n      name: llm.replay\n      config:\n" +
		"        scenario: " + strconv.Quote(abs) + "\n" +
		"        mode: replay\n" +
		"        route: " + strconv.Quote(route) + "\n" +
		"        model: " + strconv.Quote(model) + "\n" +
		"        requests: " + strconv.Quote(requests) + "\n"
	layer = filepath.Join(work, "replay.yml")
	return layer, requests, os.WriteFile(layer, []byte(text), 0o600)
}

// shortT roots temp directories in a short directory of their own: dsh web
// binds its control socket under <home>/run, and under t.TempDir (named after
// the test) that path can exceed the 108-byte limit of a Unix socket address.
type shortT struct{ testing.TB }

func (t shortT) TempDir() string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshweb")
	if err != nil {
		t.Fatalf("web: short temp dir: %v", err)
	}
	t.Cleanup(func() { removeAll(t, dir) })
	return dir
}

// removeAll removes dir, retrying while a just-stopped process (or, on
// Windows, a virus scanner) still holds a file, and fails t when it cannot.
func removeAll(t testing.TB, dir string) {
	t.Helper()
	var err error
	for range 40 {
		if err = os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("web: removing %s: %v", dir, err)
}
