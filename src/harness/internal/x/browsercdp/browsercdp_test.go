package browsercdp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp/launch"
)

var me = agent.Ref{Session: "cdp-1", Incarnation: 1}

// chrome is the browser the tests drive: DSH_BROWSER, else an installed stable
// Chrome. The browser lane (internal/testkit/web) requires one; here a machine
// without it skips.
func chrome(t *testing.T) string {
	t.Helper()
	path, err := launch.Find(os.Getenv("DSH_BROWSER"))
	if err != nil {
		t.Skip(err)
	}
	return path
}

func plan(context.Context) (sandbox.Launch, error) { return sandbox.Untrusted("a test's Chrome"), nil }

// serve routes every *.example host of the browser to h.
func serve(t *testing.T, h http.Handler) (hostRules string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return "MAP *.example " + strings.TrimPrefix(srv.URL, "http://")
}

func provider(t *testing.T, o browsercdp.Options) *browsercdp.Provider {
	t.Helper()
	if o.RunDir == "" {
		o.RunDir = filepath.Join(t.TempDir(), "run")
	}
	if o.Plan == nil {
		o.Plan = plan
	}
	p, err := browsercdp.New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(context.Background()); err != nil {
			t.Errorf("close the provider: %v", err)
		}
		if left, _ := os.ReadDir(o.RunDir); len(left) != 0 {
			t.Errorf("the provider left %v", left)
		}
	})
	return p
}

// public answers a public address for the fixture's hosts.
func public(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
}

func TestConformance(t *testing.T) {
	path, rules := chrome(t), serve(t, &stubmcp.Site{})
	conformance.Run(t, conformance.Suite{
		New: func() browser.Provider {
			return provider(t, browsercdp.Options{Config: browsercdp.Config{Path: path}, HostRules: rules})
		},
		Fixture: conformance.Fixture{Public: stubmcp.SitePublic, Login: stubmcp.SiteLogin, MetadataRedirect: stubmcp.SiteRedirect, Download: stubmcp.SiteDownload},
		Options: browser.Options{Resolve: public},
	})
}

// guarded records what the provider asks its guard and refuses by URL.
type guarded struct {
	asked  chan browser.DocumentRequest
	refuse string
}

func (g *guarded) check(_ context.Context, r browser.DocumentRequest) error {
	g.asked <- r
	if g.refuse != "" && strings.Contains(r.URL, g.refuse) {
		return herr.New(browser.ReasonNavigationRefused, "refused by the test")
	}
	return nil
}

func (g *guarded) next(t *testing.T, part string) browser.DocumentRequest {
	t.Helper()
	for {
		select {
		case r := <-g.asked:
			if strings.Contains(r.URL, part) {
				return r
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the guard was not asked about %s", part)
		}
	}
}

func open(t *testing.T, h http.Handler, g *guarded) browser.Browser {
	t.Helper()
	path := chrome(t)
	g.asked = make(chan browser.DocumentRequest, 100)
	p := provider(t, browsercdp.Options{Config: browsercdp.Config{Path: path, CallTimeout: 15 * time.Second}, HostRules: serve(t, h)})
	b, err := p.Open(t.Context(), browser.OpenRequest{Session: me, Mode: browser.ModeLaunch, Downloads: browser.DownloadsDeny, Guard: g.check})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return b
}

func pages(m map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		body, ok := m[host+r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>"+r.URL.Path+"</title>"+body)
	})
}

// ref is the ref of the snapshot line that holds part.
func ref(t *testing.T, b browser.Browser, part string) string {
	t.Helper()
	sn, err := b.Snapshot(t.Context(), "", browser.SnapshotOptions{MaxNodes: 500})
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(sn.Text) {
		if _, r, ok := strings.Cut(line, "[ref="); ok && strings.Contains(line, part) {
			r, _, _ = strings.Cut(r, "]")
			return r
		}
	}
	t.Fatalf("no ref for %q in\n%s", part, sn.Text)
	return ""
}

func navigate(t *testing.T, b browser.Browser, url string) browser.Page {
	t.Helper()
	p, err := b.Navigate(t.Context(), "", url)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestGuardSeesInitiatorAndForm: what the guard is told of a request a page
// causes: the page's origin, and whether it submits a form, a GET form and a new
// window's included; a refused request leaves the page.
func TestGuardSeesInitiatorAndForm(t *testing.T) {
	g := &guarded{refuse: "refused"}
	b := open(t, pages(map[string]string{
		"a.example/": `<a href="http://b.example/link?q=1">plain</a>
			<a href="http://b.example/window" target="_blank" rel="noopener">window</a>
			<form action="http://b.example/get"><input name="q" aria-label="getfield"><button>getform</button></form>
			<form action="http://b.example/blank" target="_blank"><input type="hidden" name="q" value="1"><button>blankform</button></form>
			<form action="http://b.example/post" method="post"><button>postform</button></form>
			<a href="http://b.example/refused">bad</a>`,
		"b.example/link": "link", "b.example/window": "window", "b.example/get": "get", "b.example/blank": "blank", "b.example/post": "post",
	}), g)
	if p := navigate(t, b, "http://a.example/"); p.Origin != "http://a.example" || p.Title != "/" {
		t.Fatalf("page %+v", p)
	}
	if r := g.next(t, "a.example"); r.Initiator != "" || r.Form {
		t.Fatalf("the model's own navigation was %+v", r)
	}
	for _, c := range []struct {
		click, url string
		form       bool
	}{{"plain", "/link", false}, {"window", "/window", false}, {"getform", "/get", true}, {"blankform", "/blank", true}, {"postform", "/post", true}} {
		tabs, err := b.Tabs(t.Context(), browser.TabOp{Action: browser.TabList})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Tabs(t.Context(), browser.TabOp{Action: browser.TabSelect, Tab: tabs[0].ID}); err != nil {
			t.Fatal(err)
		}
		navigate(t, b, "http://a.example/")
		if err := b.Click(t.Context(), "", browser.Target{Ref: ref(t, b, c.click)}); err != nil {
			t.Fatalf("%s: %v", c.click, err)
		}
		if r := g.next(t, c.url); r.Initiator != "http://a.example" || r.Form != c.form {
			t.Errorf("%s: the guard was told %+v, want initiator http://a.example, form %v", c.click, r, c.form)
		}
	}
	navigate(t, b, "http://a.example/")
	if err := b.Click(t.Context(), "", browser.Target{Ref: ref(t, b, "bad")}); herr.Kind(err) != browser.ReasonNavigationRefused {
		t.Fatalf("a refused link: %v", err)
	}
	if p, err := b.Page(t.Context(), ""); err != nil || p.URL != "http://a.example/" {
		t.Fatalf("after a refused link the tab shows %+v, %v", p, err)
	}
}

// TestCredentialFields: a password or one-time-code field anywhere on the page,
// a shadow root and a cross-site frame included, and one that turned after the
// snapshot; and no snapshot holds what is in one.
func TestCredentialFields(t *testing.T) {
	g := &guarded{}
	b := open(t, pages(map[string]string{
		"a.example/plain":  `<input aria-label="name">`,
		"a.example/code":   `<input autocomplete="one-time-code" aria-label="code">`,
		"a.example/shadow": `<div id=h></div><script>h.attachShadow({mode:"closed"}).innerHTML="<input type=password>"</script>`,
		"a.example/frame":  `<iframe src="http://b.example/in"></iframe>`,
		"b.example/in":     `<input type=password>`,
		"a.example/filled": `<input autocomplete="one-time-code" aria-label="code" value="493817">
			<input autocomplete="current-password" aria-label="shown" value="493817"><input type=password aria-label="hidden" value="493817">
			<h2>Heading <input autocomplete="one-time-code" value="493817"></h2>
			<label><input type=checkbox>Check <input autocomplete="one-time-code" value="493817"></label>`,
		"a.example/turns": `<input id=f aria-label="field"><button onclick="f.type='password'">turn</button>`,
	}), g)
	for path, want := range map[string]bool{"plain": false, "code": true, "shadow": true, "frame": true} {
		if p := navigate(t, b, "http://a.example/"+path); p.HasCredentialField != want {
			t.Errorf("%s: HasCredentialField %v, want %v", path, p.HasCredentialField, want)
		}
	}
	navigate(t, b, "http://a.example/filled")
	sn, err := b.Snapshot(t.Context(), "", browser.SnapshotOptions{})
	if err != nil || len(sn.Credential) != 5 {
		t.Fatalf("snapshot %+v, %v", sn, err)
	}
	if strings.Contains(sn.Text, "493817") || strings.Contains(sn.Text, "•") || !strings.Contains(sn.Text, "Heading") || !strings.Contains(sn.Text, "Check") {
		t.Errorf("the snapshot of filled credential fields:\n%s", sn.Text)
	}
	navigate(t, b, "http://a.example/turns")
	sn, err = b.Snapshot(t.Context(), "", browser.SnapshotOptions{})
	if err != nil || len(sn.Refs) != 2 || len(sn.Credential) != 0 {
		t.Fatalf("snapshot %+v, %v", sn, err)
	}
	if err := b.Click(t.Context(), "", browser.Target{Ref: sn.Refs[1]}); err != nil {
		t.Fatal(err)
	}
	if err := b.Type(t.Context(), "", browser.Target{Ref: sn.Refs[0]}, "x", false); herr.Kind(err) != browser.ReasonCredentialField {
		t.Fatalf("typing into a field that turned: %v", err)
	}
}

// TestInput: typing replaces, keys and the wheel arrive, a point in a screenshot
// is the point on the page, a dialog does not hang the page, and waiting ends.
func TestInput(t *testing.T) {
	g := &guarded{}
	b := open(t, pages(map[string]string{
		"a.example/": `<style>body{margin:0;height:4000px}#p{position:absolute;left:300px;top:200px;width:40px;height:40px}</style>
			<input id=i value="old" aria-label="field" onkeydown="log.textContent+=' key:'+event.key">
			<button id=p onclick="log.textContent+=' point'">p</button>
			<button onclick="alert(1);log.textContent+=' alerted'">alert</button>
			<div id=log>log</div><iframe srcdoc="<button onclick='parent.log.append(&quot; framed&quot;)'>inner</button>"></iframe>
			<script>onscroll=()=>{log.textContent+=scrollY>0?' scrolled':''};i.oninput=()=>log.textContent+=' ['+i.value+']'</script>`,
	}), g)
	ctx := t.Context()
	navigate(t, b, "http://a.example/")
	wait := func(text string) {
		t.Helper()
		if err := b.WaitFor(ctx, "", browser.Condition{Text: text, Timeout: 3 * time.Second}); err != nil {
			t.Error(err)
		}
	}
	if err := b.Type(ctx, "", browser.Target{Ref: ref(t, b, "field")}, "héllo", false); err != nil {
		t.Fatal(err)
	}
	wait("[héllo]")
	if err := b.PressKey(ctx, "", "ArrowDown"); err != nil {
		t.Fatal(err)
	}
	wait("key:ArrowDown")
	if err := b.PressKey(ctx, "", "Shift+a"); err != nil {
		t.Fatal(err)
	}
	wait("key:A [hélloA]")
	if err := b.PressKey(ctx, "", "NoSuchKey"); err == nil {
		t.Error("an unknown key was pressed")
	}
	for _, full := range []bool{false, true} {
		if _, err := b.Screenshot(ctx, "", browser.ShotOptions{FullPage: full}); err != nil {
			t.Fatal(err)
		}
		if err := b.Click(ctx, "", browser.Target{X: 320, Y: 220}); err != nil {
			t.Fatal(err)
		}
	}
	wait("point point")
	if err := b.Click(ctx, "", browser.Target{X: 320, Y: 3900}); herr.Kind(err) != browser.ReasonStaleReference {
		t.Errorf("a point outside the viewport: %v", err)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: ref(t, b, `"alert"`)}); err != nil {
		t.Fatal(err)
	}
	wait("alerted")
	if err := b.Click(ctx, "", browser.Target{Ref: ref(t, b, "inner")}); err != nil {
		t.Fatal(err)
	}
	wait("framed")
	if err := b.Scroll(ctx, "", browser.Target{}, 0, 600); err != nil {
		t.Fatal(err)
	}
	wait("scrolled")
	if err := b.WaitFor(ctx, "", browser.Condition{Text: "log", Gone: true, Timeout: 200 * time.Millisecond}); err == nil {
		t.Error("waiting for text that stays succeeded")
	}
	if err := b.Click(ctx, "", browser.Target{Ref: "s0e1"}); herr.Kind(err) != browser.ReasonStaleReference {
		t.Errorf("an unknown ref: %v", err)
	}
}

// attachable starts a Chrome that shows its scrollbars, which a headless launch
// hides, and returns its DevTools endpoint.
func attachable(t *testing.T, hostRules string) string {
	t.Helper()
	cmd := exec.Command(chrome(t), "--headless=new", "--remote-debugging-port=0", "--no-first-run", "--window-size=1000,800",
		"--force-device-scale-factor=2", "--host-resolver-rules="+hostRules, "--user-data-dir="+filepath.Join(t.TempDir(), "profile"), "about:blank")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	endpoint := make(chan string, 1)
	go func() {
		for sc := bufio.NewScanner(stderr); sc.Scan(); {
			if _, ws, ok := strings.Cut(sc.Text(), "DevTools listening on "); ok {
				endpoint <- strings.TrimSpace(ws)
			}
		}
	}()
	select {
	case ws := <-endpoint:
		return ws
	case <-time.After(30 * time.Second):
		t.Fatal("Chrome printed no DevTools endpoint")
		return ""
	}
}

// TestPointBesideScrollbar: a point in a screenshot is the point on the page
// when a scrollbar takes part of the window, in an attached browser.
func TestPointBesideScrollbar(t *testing.T) {
	// The styled scrollbar takes its room on every system, overlay ones too.
	rules := serve(t, pages(map[string]string{
		"a.example/": `<style>::-webkit-scrollbar{width:40px}body{margin:0;height:4000px}#log{position:fixed}
				button{position:absolute;left:800px;width:16px;height:16px;padding:0}</style>
			<div id=log></div><button style="top:500px" onclick="log.textContent+=' top'"></button>
			<button style="top:1100px" onclick="log.textContent+=' lower'"></button>
			<script>log.textContent='gutter '+(innerWidth-document.documentElement.clientWidth)
			onscroll=()=>{if(scrollY==600)log.textContent+=' scrolled'}</script>`,
	}))
	g := &guarded{asked: make(chan browser.DocumentRequest, 100)}
	p := provider(t, browsercdp.Options{Config: browsercdp.Config{CallTimeout: 15 * time.Second}})
	ctx := t.Context()
	b, err := p.Open(ctx, browser.OpenRequest{Session: me, Mode: browser.ModeAttach, AttachEndpoint: attachable(t, rules), Downloads: browser.DownloadsDeny, Guard: g.check})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	navigate(t, b, "http://a.example/")
	wait := func(text string) {
		t.Helper()
		if err := b.WaitFor(ctx, "", browser.Condition{Text: text, Timeout: 3 * time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	click := func(full bool, x, y int) {
		t.Helper()
		if _, err := b.Screenshot(ctx, "", browser.ShotOptions{FullPage: full}); err != nil {
			t.Fatal(err)
		}
		if err := b.Click(ctx, "", browser.Target{X: x, Y: y}); err != nil {
			t.Fatal(err)
		}
	}
	wait("gutter 40")
	// The middle of a button, at two image pixels to the page's one.
	click(false, 2*808, 2*508)
	wait("gutter 40 top")
	if err := b.Scroll(ctx, "", browser.Target{}, 0, 600); err != nil {
		t.Fatal(err)
	}
	wait("top scrolled")
	click(false, 2*808, 2*508)
	wait("scrolled lower")
	click(true, 2*808, 2*1108)
	wait("lower lower")
}

// TestFramesOfAnAttachedBrowser: in attach mode the guard decides the documents
// of frames in the session's tab, at any depth and across sites, and is not
// asked about those in the user's tab, which load.
func TestFramesOfAnAttachedBrowser(t *testing.T) {
	site := map[string]string{}
	for _, who := range []string{"my-", "user-"} {
		site[who+"a.example/"] = `<iframe src="/same"></iframe><iframe src="http://` + who + `b.example/cross"></iframe>`
		site[who+"a.example/same"] = `<iframe src="http://` + who + `c.example/refused-in-same"></iframe>`
		site[who+"b.example/cross"] = `<iframe src="/deep"></iframe>`
		site[who+"b.example/deep"] = `<iframe src="http://` + who + `c.example/refused-in-deep"></iframe>`
	}
	served := make(chan string, 100)
	endpoint := attachable(t, serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served <- r.Host + r.URL.Path
		pages(site).ServeHTTP(w, r)
	})))
	g := &guarded{asked: make(chan browser.DocumentRequest, 100), refuse: "refused"}
	p := provider(t, browsercdp.Options{Config: browsercdp.Config{CallTimeout: 15 * time.Second}})
	b, err := p.Open(t.Context(), browser.OpenRequest{Session: me, Mode: browser.ModeAttach, AttachEndpoint: endpoint, Downloads: browser.DownloadsDeny, Guard: g.check})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	navigate(t, b, "http://my-a.example/")
	host, _, _ := strings.Cut(strings.TrimPrefix(endpoint, "ws://"), "/")
	userTab := func() {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://"+host+"/json/new?http://user-a.example/", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("the user's tab: %s", res.Status)
		}
	}
	userTab()
	// About one new tab in a hundred does not load beside an attached session,
	// frames in it or not, so another is opened when it takes long.
	again := time.NewTicker(5 * time.Second)
	defer again.Stop()
	asked := map[string]bool{"/same": true, "/cross": true, "/deep": true, "/refused-in-same": true, "/refused-in-deep": true}
	loaded := map[string]bool{"/refused-in-same": true, "/refused-in-deep": true}
	for end := time.After(30 * time.Second); len(asked)+len(loaded) > 0; {
		select {
		case r := <-g.asked:
			if strings.Contains(r.URL, "user-") {
				t.Errorf("the guard was asked about the user's %s", r.URL)
			}
			delete(asked, r.URL[strings.LastIndex(r.URL, "/"):])
		case u := <-served:
			mine, path := strings.HasPrefix(u, "my-"), u[strings.LastIndex(u, "/"):]
			if mine && strings.Contains(path, "refused") {
				t.Errorf("the session's tab loaded %s", u)
			}
			if !mine {
				delete(loaded, path)
			}
		case <-again.C:
			userTab()
		case <-end:
			t.Fatalf("the guard was not asked about %v, the user's tab did not load %v", asked, loaded)
		}
	}
}
func TestTabs(t *testing.T) {
	g := &guarded{}
	b := open(t, pages(map[string]string{"a.example/": "one"}), g)
	ctx := t.Context()
	if v := b.(browser.Versioned).Version(); !strings.Contains(v, "/") {
		t.Errorf("version %q", v)
	}
	navigate(t, b, "http://a.example/")
	tabs, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabList})
	if err != nil || len(tabs) != 1 || tabs[0].URL != "http://a.example/" || tabs[0].Title != "/" || !tabs[0].Active {
		t.Fatalf("tabs %+v, %v", tabs, err)
	}
	// Closing the last tab leaves an empty one, not a browser that ended.
	if tabs, err = b.Tabs(ctx, browser.TabOp{Action: browser.TabClose, Tab: tabs[0].ID}); err != nil || len(tabs) != 1 || tabs[0].URL != "about:blank" || !tabs[0].Active {
		t.Fatalf("after closing the last tab: %+v, %v", tabs, err)
	}
	navigate(t, b, "http://a.example/")
	if _, err := b.Navigate(ctx, "nope", "http://a.example/"); herr.Kind(err) != browser.ReasonUnknownTab {
		t.Errorf("an unknown tab: %v", err)
	}
	if _, err := b.Navigate(ctx, "", "http://a.example:1/"); err == nil || herr.Kind(err) == browser.ReasonLost {
		t.Errorf("a URL that does not load: %v", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(ctx); err != nil {
		t.Errorf("a second close: %v", err)
	}
	if _, err := b.Page(ctx, ""); herr.Kind(err) != browser.ReasonLost {
		t.Errorf("a closed browser: %v", err)
	}
}

func TestConfig(t *testing.T) {
	var c browsercdp.Config
	if err := json.Unmarshal([]byte(`{"headless":false,"startTimeout":"5s"}`), &c); err != nil || c.StartTimeout != 5*time.Second || *c.Headless {
		t.Fatalf("%+v, %v", c, err)
	}
	if err := json.Unmarshal([]byte(`{"callTimeout":5}`), &c); err == nil {
		t.Error("a timeout given as a number was accepted")
	}
	for _, bad := range []browsercdp.Config{{Path: "chrome"}, {StartTimeout: -1}, {CallTimeout: -1}} {
		if _, err := browsercdp.New(browsercdp.Options{Config: bad, Plan: plan, RunDir: t.TempDir()}); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	if _, err := browsercdp.New(browsercdp.Options{RunDir: t.TempDir()}); err == nil {
		t.Error("a provider without a plan was made")
	}
}

// TestOpenFailures: a browser that is not there, one that does not answer, a
// refused plan and a closed provider all fail as unavailable and leave nothing.
func TestOpenFailures(t *testing.T) {
	req := browser.OpenRequest{Session: me, Mode: browser.ModeLaunch, Guard: (&guarded{asked: make(chan browser.DocumentRequest, 9)}).check}
	missing := provider(t, browsercdp.Options{Config: browsercdp.Config{Path: filepath.Join(t.TempDir(), "chrome")}})
	if _, err := missing.Open(t.Context(), req); herr.Kind(err) != browser.ReasonUnavailable {
		t.Errorf("a missing browser: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// This test binary exits at once on Chrome's flags.
	silent := provider(t, browsercdp.Options{Config: browsercdp.Config{Path: self, StartTimeout: 5 * time.Second}})
	if _, err := silent.Open(t.Context(), req); herr.Kind(err) != browser.ReasonUnavailable {
		t.Errorf("a browser that does not answer: %v", err)
	}
	if err := silent.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := silent.Open(t.Context(), req); herr.Kind(err) != browser.ReasonUnavailable {
		t.Errorf("a closed provider: %v", err)
	}
	attach := provider(t, browsercdp.Options{Config: browsercdp.Config{StartTimeout: 2 * time.Second}})
	req.Mode, req.AttachEndpoint = browser.ModeAttach, "http://127.0.0.1:1"
	if _, err := attach.Open(t.Context(), req); herr.Kind(err) != browser.ReasonUnavailable {
		t.Errorf("an endpoint nothing answers: %v", err)
	}
}
