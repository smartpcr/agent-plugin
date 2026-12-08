package product_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

var (
	own   = peer{access.Principal{Kind: access.KindOwner, ID: "owner-1"}}
	guest = peer{access.Principal{Kind: "guest", ID: "guest-1"}}
)

func serve(t *testing.T, who peer, s *product.Service) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return who, true }})
	rf, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, s.Routes()...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rf.Dispose)
	if err := rf.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

// get sends a navigation (or a form post when fields is set) with cookie.
func get(t *testing.T, srv *httptest.Server, who peer, method, target, cookie string, fields url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if fields != nil {
		fields.Set(web.TokenField, who.FormToken())
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, srv.URL+target, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set(web.HeaderToken, who.FormToken())
	req.Header.Set("HX-Request", "true")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// DH-T-WEBAPP-8: the card follows this browser's dsh-notify cookie, so two
// cookie jars render differently, and "sign out this browser" posts to
// auth.sign-out (which ends only the caller's session) with this tab's token.
func TestThisBrowserFollowsItsCookie(t *testing.T) {
	srv := serve(t, own, product.New(product.Deps{}))
	_, off := get(t, srv, own, http.MethodGet, product.BrowserPath, "", nil)
	_, on := get(t, srv, own, http.MethodGet, product.BrowserPath, "dsh_session=x; dsh-notify=on", nil)
	_, other := get(t, srv, own, http.MethodGet, product.BrowserPath, "dsh-notify=yes", nil)
	if !strings.Contains(off, `data-notify="off"`) || !strings.Contains(on, `data-notify="on"`) || !strings.Contains(other, `data-notify="off"`) {
		t.Fatalf("choice does not follow the cookie:\noff=%s\non=%s\nother=%s", off, on, other)
	}
	if !strings.Contains(off, `id="install-hint"`) {
		t.Error("the install hint is missing")
	}
	if !strings.Contains(on, `hx-post="`+auth.SignOutPath+`"`) || !strings.Contains(on, `value="`+own.FormToken()+`"`) {
		t.Errorf("sign-out form does not post this browser's token to %s:\n%s", auth.SignOutPath, on)
	}
	no := false
	srv = serve(t, own, product.New(product.Deps{Config: product.Config{InstallHint: &no}}))
	if _, b := get(t, srv, own, http.MethodGet, product.BrowserPath, "", nil); strings.Contains(b, "install-hint") {
		t.Error("InstallHint false still draws the hint")
	}
}

// DH-T-WEBAPP-9: each fact renders in #product-status and on /about; a
// healthy host draws an empty element; no update row exists without
// update.check (DH-D-WEBAPP-10).
func TestStatusRows(t *testing.T) {
	cases := []struct {
		name string
		st   product.Status
		want []string
	}{
		{"healthy", product.Status{Origin: "http://127.0.0.1:3080", Mode: "local"}, nil},
		{"unclean", product.Status{Unclean: "/h/reports/dsh-report-1.txt"}, []string{`data-product-row="unclean"`, "/h/reports/dsh-report-1.txt"}},
		{"safe", product.Status{Safe: true}, []string{`data-product-row="safe"`, "--safe"}},
		{"plain", product.Status{Plain: true, Origin: "http://192.0.2.7:3080"}, []string{`data-product-row="plain"`, "http://192.0.2.7:3080"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := c.st
			st.Release = "v9.8.7"
			s := product.New(product.Deps{Status: func() product.Status { return st }})
			h, err := s.Notice(context.Background(), ui.Req{Lang: "en"})
			if err != nil {
				t.Fatal(err)
			}
			notice := h.String()
			_, about := get(t, serve(t, own, s), own, http.MethodGet, product.AboutPath, "", nil)
			if !strings.HasPrefix(notice, `<div id="product-status"`) || !strings.Contains(about, "v9.8.7") {
				t.Fatalf("notice=%s\nabout=%s", notice, about)
			}
			if c.want == nil && strings.Contains(notice, "data-product-row") {
				t.Errorf("a healthy host shows a row: %s", notice)
			}
			for _, w := range c.want {
				if !strings.Contains(notice, w) || !strings.Contains(about, w) {
					t.Errorf("%q missing:\nnotice=%s\nabout=%s", w, notice, about)
				}
			}
			for _, b := range []string{notice, about} {
				if strings.Contains(b, `data-product-row="update`) || strings.Contains(b, "dsh update") || strings.Contains(b, `id="about-update"`) || strings.Contains(b, "%!") {
					t.Errorf("an update row without the update component: %s", b)
				}
			}
		})
	}
}

// app-web.md §6.1: #product-status names the peer rule and the sandbox
// exposures beside its rows, in the page and in the stream's replacement, as
// /about does; no exposure is said as none.
func TestStatusNamesPeerRuleAndExposures(t *testing.T) {
	s := product.New(product.Deps{Status: func() product.Status { return product.Status{PeerRule: "best-effort"} },
		Exposed: func() []string { return []string{"network", "fs-write"} }})
	h, err := s.Notice(context.Background(), ui.Req{Lang: "en"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := watching{ctx: ctx, drawn: make(chan string, 1)}
	if err := s.Source().Open(w); err != nil {
		t.Fatal(err)
	}
	streamed := <-w.drawn
	_, about := get(t, serve(t, own, s), own, http.MethodGet, product.AboutPath, "", nil)
	for name, b := range map[string]string{"notice": h.String(), "stream": streamed} {
		for _, want := range []string{`data-product-fact="peer-rule">Peer rule: <code>best-effort</code>`, `data-exposed="network"`, `data-exposed="fs-write"`} {
			if !strings.Contains(b, want) {
				t.Errorf("%s lacks %q: %s", name, want, b)
			}
		}
		if strings.Contains(b, "data-product-row") {
			t.Errorf("%s: facts are drawn as notices: %s", name, b)
		}
	}
	if !strings.Contains(about, `id="about-peer-rule">best-effort<`) || !strings.Contains(about, `data-exposed="network"`) {
		t.Errorf("/about lost the facts: %s", about)
	}
	s = product.New(product.Deps{Status: func() product.Status { return product.Status{PeerRule: "pid"} }, Exposed: func() []string { return nil }})
	if h, _ := s.Notice(context.Background(), ui.Req{Lang: "en"}); !strings.Contains(h.String(), `data-product-fact="exposed">Sandbox exposures: none<`) {
		t.Errorf("no exposures is not said: %s", h)
	}
}

// DH-T-WEBAPP-11, unit half: the "host not reachable" notice names this
// profile's launch word in English and Chinese, and is in the page hidden by
// the stylesheet, not by script, so it shows when the host cannot answer.
func TestHostGoneNamesTheLaunchWord(t *testing.T) {
	s := product.New(product.Deps{Status: func() product.Status { return product.Status{Profile: "web"} }})
	for lang, word := range map[string]string{"en": "Host not reachable", "zh": "无法连接到主机"} {
		h, err := s.Gone(context.Background(), ui.Req{Lang: lang})
		if err != nil {
			t.Fatal(err)
		}
		got := h.String()
		if !strings.Contains(got, `id="product-gone"`) || !strings.Contains(got, "data-host-gone") || !strings.Contains(got, word) ||
			!strings.Contains(got, "dsh web") || strings.Contains(got, " hidden") || strings.Contains(got, "%!") {
			t.Errorf("%s: %s", lang, got)
		}
	}
	if product.Launch("") != "dsh" {
		t.Errorf("no profile launches %q", product.Launch(""))
	}
}

// DH-T-WEBAPP-10: the ask lists running work, shows "work is running" when no
// summary came within AskWait under a fake clock, and is the owner's.
func TestStopAsk(t *testing.T) {
	never := func(time.Duration) <-chan time.Time { return nil }
	fired := func(time.Duration) <-chan time.Time {
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	cases := []struct {
		name  string
		ask   func() (product.Work, error)
		after func(time.Duration) <-chan time.Time
		want  string
	}{
		{"idle", func() (product.Work, error) { return product.Work{}, nil }, never, `data-work="0"`},
		{"commands", func() (product.Work, error) { return product.Work{Commands: 3}, nil }, never, `data-work="3"`},
		{"no answer", func() (product.Work, error) { <-block; return product.Work{}, nil }, fired, `data-work="unknown"`},
		{"unread", func() (product.Work, error) { return product.Work{Jobs: 2}, errors.New("schedules: store closed") },
			never, `data-work="unknown">The running work could not be read (schedules: store closed)`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := product.New(product.Deps{Ask: c.ask, After: c.after, Stop: func() error { return nil }})
			code, b := get(t, serve(t, own, s), own, http.MethodGet, product.StopPath, "", nil)
			if code != http.StatusOK || !strings.Contains(b, c.want) || !strings.Contains(b, `id="host-stop-confirm"`) {
				t.Fatalf("%d %s", code, b)
			}
		})
	}
	s := product.New(product.Deps{Ask: func() (product.Work, error) { return product.Work{}, nil }})
	if code, _ := get(t, serve(t, guest, s), guest, http.MethodGet, product.StopPath, "", nil); code != http.StatusForbidden {
		t.Errorf("a guest's ask = %d, want 403", code)
	}
}

// DH-T-WEBAPP-10: concurrent stops call the stop function once and all answer
// "stopping"; StopFromUI false and a guest stop nothing (403).
func TestStopJoins(t *testing.T) {
	var calls atomic.Int32
	stopped := make(chan struct{}, 4)
	s := product.New(product.Deps{Stop: func() error { calls.Add(1); stopped <- struct{}{}; return nil }})
	srv := serve(t, own, s)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, b := get(t, srv, own, http.MethodPost, product.StopPath, "", url.Values{}); code != http.StatusOK || !strings.Contains(b, `id="host-stopping"`) {
				t.Errorf("stop = %d %s", code, b)
			}
		}()
	}
	wg.Wait()
	// The first request started the stop before any other was answered, so
	// the others joined it; the stop runs once its answer is delivered.
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the delivered stop never called the stop function")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("stop called %d times, want 1", n)
	}

	off := false
	var none atomic.Int32
	s = product.New(product.Deps{Config: product.Config{StopFromUI: &off}, Stop: func() error { none.Add(1); return nil }})
	if code, _ := get(t, serve(t, own, s), own, http.MethodPost, product.StopPath, "", url.Values{}); code != http.StatusForbidden {
		t.Errorf("StopFromUI false: %d, want 403", code)
	}
	s = product.New(product.Deps{Stop: func() error { none.Add(1); return nil }})
	if code, _ := get(t, serve(t, guest, s), guest, http.MethodPost, product.StopPath, "", url.Values{}); code != http.StatusForbidden {
		t.Errorf("guest stop: %d, want 403", code)
	}
	// A refused stop is answered 403 before any stop is scheduled.
	if none.Load() != 0 {
		t.Error("a refused stop called the stop function")
	}
}

// DH-T-WEBAPP-10/15: no route of this area downloads anything but its own
// module or replaces the binary; the only actions are the stop and "check
// now", whose only update route is product.update.check.
func TestNoUpdatePath(t *testing.T) {
	for _, r := range product.New(product.Deps{}).Routes() {
		if r.Kind == web.Download && r.Pattern != product.NotifyModulePath {
			t.Errorf("%s downloads %s", r.Name, r.Pattern)
		}
		if r.Method != http.MethodGet && r.Name != "product.stop" && r.Name != "product.update.check" {
			t.Errorf("%s %s is an action", r.Method, r.Name)
		}
		if (strings.Contains(r.Name, "update") || strings.Contains(r.Pattern, "update")) &&
			(r.Name != "product.update.check" || r.Pattern != product.UpdateCheckPath || r.Method != http.MethodPost) {
			t.Errorf("%s %s %s is an update route other than check now", r.Method, r.Name, r.Pattern)
		}
		for _, w := range []string{"install", "download", "apply"} {
			if strings.Contains(r.Name, w) || strings.Contains(r.Pattern, w) {
				t.Errorf("%s %s installs", r.Name, r.Pattern)
			}
		}
	}
}

// app-web.md §6.2: every product route carries access.Owner(); a guest reads
// neither /about (it names the home and the report paths) nor this browser's card.
func TestProductPagesAreTheOwners(t *testing.T) {
	s := product.New(product.Deps{Status: func() product.Status { return product.Status{Home: "/h"} }})
	srv := serve(t, guest, s)
	for _, p := range []string{product.AboutPath, product.BrowserPath, product.StopPath} {
		if code, b := get(t, srv, guest, http.MethodGet, p, "", nil); code != http.StatusForbidden || strings.Contains(b, "/h") {
			t.Errorf("guest GET %s = %d %s, want 403", p, code, b)
		}
	}
	for _, r := range s.Routes() {
		if r.Kind != web.Download && !reflect.DeepEqual(r.Access, access.Owner()) {
			t.Errorf("%s is not the owner's", r.Name)
		}
	}
}

// app-web.md §6.1: /about shows the listener's peer rule, the sandbox
// exposures and the third-party notices.
func TestAboutNamesPeerRuleExposuresAndNotices(t *testing.T) {
	s := product.New(product.Deps{Status: func() product.Status { return product.Status{PeerRule: "best-effort"} },
		Exposed: func() []string { return []string{"network", "fs-read"} }})
	_, b := get(t, serve(t, own, s), own, http.MethodGet, product.AboutPath, "", nil)
	for _, w := range []string{`id="about-peer-rule">best-effort<`, `data-exposed="network"`, `data-exposed="fs-read"`,
		`id="about-notices"`, "Third-party notices: dsh", "github.com/aymerick/douceur"} {
		if !strings.Contains(b, w) {
			t.Errorf("/about lacks %q", w)
		}
	}
	_, b = get(t, serve(t, own, product.New(product.Deps{Status: func() product.Status { return product.Status{} }})), own, http.MethodGet, product.AboutPath, "", nil)
	if !strings.Contains(b, `id="about-exposed">none<`) {
		t.Errorf("no exposures is not said: %s", b)
	}
}

// DH-T-WEBAPP-10: the ask lists agents, queued input, jobs and armed
// schedules beside commands, each part on its own line.
func TestStopAskListsAllWork(t *testing.T) {
	w := product.Work{Agents: 1, Queued: 2, Jobs: 3, Schedules: 4}
	s := product.New(product.Deps{Ask: func() (product.Work, error) { return w, nil }, Stop: func() error { return nil }})
	_, b := get(t, serve(t, own, s), own, http.MethodGet, product.StopPath, "", nil)
	if !strings.Contains(b, `data-work="10"`) || strings.Contains(b, `data-work-part="commands"`) {
		t.Fatalf("total or commands wrong: %s", b)
	}
	for _, p := range []string{`data-work-part="agents">1 agents`, `data-work-part="queued">2 queued`, `data-work-part="jobs">3 background jobs`, `data-work-part="schedules">4 schedules`} {
		if !strings.Contains(b, p) {
			t.Errorf("ask lacks %q: %s", p, b)
		}
	}
}

// DH-T-WEBAPP-10: a stop that failed is logged, and the stopping notice asks
// again and then draws the failure and the form; the next request stops again;
// once a stop succeeded later requests join it.
func TestStopFailureIsRetried(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	var logged atomic.Value
	s := product.New(product.Deps{Stop: func() error {
		calls.Add(1)
		if fail.Load() {
			return errors.New("no stop function")
		}
		return nil
	}, Log: func(f string, a ...any) { logged.Store(fmt.Sprintf(f, a...)) }})
	srv := serve(t, own, s)
	_, b := get(t, srv, own, http.MethodPost, product.StopPath, "", url.Values{})
	if !strings.Contains(b, `id="host-stopping"`) || !strings.Contains(b, `hx-get="`+product.StopPath+`"`) {
		t.Fatalf("the stop answer is not the stopping notice that asks again: %s", b)
	}
	_, b = get(t, srv, own, http.MethodGet, product.StopPath, "", nil)
	if !strings.Contains(b, `id="host-stop-failed"`) || !strings.Contains(b, "no stop function") || !strings.Contains(b, `id="host-stop-confirm"`) || strings.Contains(b, `id="host-stopping"`) {
		t.Fatalf("the ask after a failed stop: %s", b)
	}
	if l, _ := logged.Load().(string); !strings.Contains(l, "no stop function") {
		t.Errorf("the failure was not logged: %q", l)
	}
	fail.Store(false)
	for range 2 {
		if _, b = get(t, srv, own, http.MethodPost, product.StopPath, "", url.Values{}); !strings.Contains(b, `id="host-stopping"`) {
			t.Fatalf("retry: %s", b)
		}
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("stop called %d times, want 2 (one failure, one success, then joined)", n)
	}
	if _, b = get(t, srv, own, http.MethodGet, product.StopPath, "", nil); !strings.Contains(b, `id="host-stopping"`) {
		t.Errorf("the ask while a stop runs is not the stopping notice: %s", b)
	}
}

// app-web.md §6.2 product.stop: the response is written before unload begins.
// The stop function blocks until this client has read the whole answer; were it
// called before the answer was written, it would wait out its bound and say so.
func TestStopAnswersBeforeItStops(t *testing.T) {
	read := make(chan struct{})
	early := make(chan bool, 1)
	s := product.New(product.Deps{Stop: func() error {
		select {
		case <-read:
			early <- false
		case <-time.After(5 * time.Second):
			early <- true
		}
		return nil
	}})
	srv := serve(t, own, s)
	req, err := http.NewRequest(http.MethodPost, srv.URL+product.StopPath, strings.NewReader(url.Values{web.TokenField: {own.FormToken()}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set(web.HeaderToken, own.FormToken())
	req.Header.Set("HX-Request", "true")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !strings.Contains(string(b), `id="host-stopping"`) || resp.ContentLength != int64(len(b)) {
		t.Fatalf("answer %d (length %d) %q: %v", len(b), resp.ContentLength, b, err)
	}
	close(read)
	if <-early {
		t.Fatal("the stop began before the browser held its answer")
	}
}

// app-web.md §6.2: the stop is reachable from the page: /about and Settings >
// General's "this browser" card carry an owner entry that loads the
// confirmation into the page; with StopFromUI off neither draws it.
func TestStopEntryLoadsTheConfirmation(t *testing.T) {
	stop := func() error { return nil }
	srv := serve(t, own, product.New(product.Deps{Stop: stop, Status: func() product.Status { return product.Status{} }}))
	for _, p := range []string{product.AboutPath, product.BrowserPath} {
		_, b := get(t, srv, own, http.MethodGet, p, "", nil)
		if !strings.Contains(b, `id="host-stop-open"`) || !strings.Contains(b, `hx-get="`+product.StopPath+`" hx-target="#host-stop-slot"`) || !strings.Contains(b, `id="host-stop-slot"`) {
			t.Errorf("%s has no stop entry: %s", p, b)
		}
	}
	off := false
	srv = serve(t, own, product.New(product.Deps{Config: product.Config{StopFromUI: &off}, Stop: stop, Status: func() product.Status { return product.Status{} }}))
	for _, p := range []string{product.AboutPath, product.BrowserPath} {
		if _, b := get(t, srv, own, http.MethodGet, p, "", nil); strings.Contains(b, "host-stop-open") {
			t.Errorf("%s offers a stop the config turned off", p)
		}
	}
}

// DH-T-WEBAPP-10: a schedule store that cannot be read makes the work unknown
// with the store's error, not a partial count shown as known.
func TestArmedSchedulesFailingStore(t *testing.T) {
	n, err := product.ArmedSchedules(func(context.Context, schedule.Caller, schedule.Query) ([]schedule.Schedule, error) {
		return []schedule.Schedule{{NextAt: time.Now()}}, errors.New("database is locked")
	})
	if err == nil || !strings.Contains(err.Error(), "database is locked") || n != 0 {
		t.Fatalf("ArmedSchedules = %d, %v", n, err)
	}
	n, err = product.ArmedSchedules(func(context.Context, schedule.Caller, schedule.Query) ([]schedule.Schedule, error) {
		return []schedule.Schedule{{NextAt: time.Now()}, {}, {NextAt: time.Now()}}, nil
	})
	if err != nil || n != 2 {
		t.Fatalf("ArmedSchedules = %d, %v, want 2", n, err)
	}
}

// exposing is a sandbox whose one backend leaves what open.
type exposing struct {
	sandbox.Service
	what  sandbox.Effect
	calls *atomic.Int32
}

func (e exposing) Describe(context.Context) []sandbox.Status {
	e.calls.Add(1)
	return []sandbox.Status{{Backend: sandbox.BackendBwrap, Available: true, Governed: sandbox.Effects, Exposed: []sandbox.Effect{e.what}}}
}

// A10: the exposure list is probed once per load of ui.product, not once per
// process: a second composition over another sandbox sees its own exposures.
func TestExposuresArePerLoad(t *testing.T) {
	var calls atomic.Int32
	first := product.MemoExposed(func() (sandbox.Service, bool) { return exposing{what: sandbox.EffectHarnessHome, calls: &calls}, true })
	second := product.MemoExposed(func() (sandbox.Service, bool) {
		return exposing{what: sandbox.EffectDelegatedExecution, calls: &calls}, true
	})
	for range 2 {
		if a, b := first(), second(); !reflect.DeepEqual(a, []string{"harness-home"}) || !reflect.DeepEqual(b, []string{"delegated-execution"}) {
			t.Fatalf("first=%v second=%v", a, b)
		}
	}
	if calls.Load() != 2 {
		t.Errorf("probed %d times, want once per load", calls.Load())
	}
	none := product.MemoExposed(func() (sandbox.Service, bool) { return nil, false })
	if got := none(); got != nil {
		t.Errorf("no sandbox = %v", got)
	}
}

// watching is the stream's always-on subscription; each redraw of a region
// arrives on drawn as "region=html".
type watching struct {
	ctx   context.Context
	drawn chan string
}

func (w watching) Context() context.Context   { return w.ctx }
func (watching) Principal() access.Principal  { return access.OwnerPrincipal() }
func (watching) Env() ui.Req                  { return ui.Req{Lang: "en"} }
func (watching) Key() string                  { return "" }
func (watching) Session() session.ID          { return "" }
func (watching) Delivered() (event.Seq, bool) { return 0, false }
func (watching) Notify(stream.Event)          {}
func (w watching) Replace(region string, render func() (ui.SafeHTML, error)) {
	h, err := render()
	if err != nil {
		h = ui.SafeHTML{}
	}
	w.drawn <- region + "=" + h.String()
}

// app-web.md §6.2: the "product" source (class State, owner) draws
// #product-status whole on connect and replaces it whole on product.Changed,
// with no page load; an interest subscription draws nothing.
func TestProductSourceReplacesStatusOnChanged(t *testing.T) {
	var mu sync.Mutex
	st := product.Status{}
	s := product.New(product.Deps{Status: func() product.Status { mu.Lock(); defer mu.Unlock(); return st }})
	src := s.Source()
	if src.Topic != product.Topic || src.Class != stream.State || !reflect.DeepEqual(src.Access, access.Owner()) {
		t.Fatalf("source = %s %v", src.Topic, src.Class)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := watching{ctx: ctx, drawn: make(chan string, 4)}
	if err := src.Open(w); err != nil {
		t.Fatal(err)
	}
	next := func() string {
		t.Helper()
		select {
		case d := <-w.drawn:
			return d
		case <-time.After(5 * time.Second):
			t.Fatal("no redraw")
			return ""
		}
	}
	if d := next(); !strings.HasPrefix(d, `#product-status=<div id="product-status"`) || strings.Contains(d, "data-product-row") || !strings.Contains(d, `hx-swap-oob="true"`) {
		t.Fatalf("baseline = %s", d)
	}
	if h, _ := s.Notice(context.Background(), ui.Req{Lang: "en"}); strings.Contains(h.String(), "hx-swap-oob") {
		t.Errorf("the page's own #product-status is drawn out of band: %s", h)
	}
	mu.Lock()
	st.Safe = true
	mu.Unlock()
	s.Notify()
	if d := next(); !strings.Contains(d, `data-product-row="safe"`) || !strings.Contains(d, `hx-swap-oob="true"`) {
		t.Fatalf("after Changed = %s", d)
	}
	cancel()
	s.Notify()
	select {
	case d := <-w.drawn:
		t.Errorf("a closed stream was redrawn: %s", d)
	case <-time.After(50 * time.Millisecond):
	}
}
