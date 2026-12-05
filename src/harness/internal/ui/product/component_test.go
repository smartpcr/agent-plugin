package product_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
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
	srv := serve(t, guest, product.New(product.Deps{}))
	_, off := get(t, srv, guest, http.MethodGet, product.BrowserPath, "", nil)
	_, on := get(t, srv, guest, http.MethodGet, product.BrowserPath, "dsh_session=x; dsh-notify=on", nil)
	_, other := get(t, srv, guest, http.MethodGet, product.BrowserPath, "dsh-notify=yes", nil)
	if !strings.Contains(off, `data-notify="off"`) || !strings.Contains(on, `data-notify="on"`) || !strings.Contains(other, `data-notify="off"`) {
		t.Fatalf("choice does not follow the cookie:\noff=%s\non=%s\nother=%s", off, on, other)
	}
	if !strings.Contains(off, `id="install-hint"`) {
		t.Error("the install hint is missing")
	}
	if !strings.Contains(on, `hx-post="`+auth.SignOutPath+`"`) || !strings.Contains(on, `value="`+guest.FormToken()+`"`) {
		t.Errorf("sign-out form does not post this browser's token to %s:\n%s", auth.SignOutPath, on)
	}
	no := false
	srv = serve(t, guest, product.New(product.Deps{Config: product.Config{InstallHint: &no}}))
	if _, b := get(t, srv, guest, http.MethodGet, product.BrowserPath, "", nil); strings.Contains(b, "install-hint") {
		t.Error("InstallHint false still draws the hint")
	}
}

// DH-T-WEBAPP-9: each fact renders in #product-status and on /about; a
// healthy host draws an empty element; no update row exists (M4-DIS-2).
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
			_, about := get(t, serve(t, guest, s), guest, http.MethodGet, product.AboutPath, "", nil)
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
				if strings.Contains(b, "update") {
					t.Errorf("an update row without the update component: %s", b)
				}
			}
		})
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
		ask   func() launch.Work
		after func(time.Duration) <-chan time.Time
		want  string
	}{
		{"idle", func() launch.Work { return launch.Work{} }, never, `data-work="0"`},
		{"running", func() launch.Work { return launch.Work{Commands: 3} }, never, `data-work="3"`},
		{"no answer", func() launch.Work { <-block; return launch.Work{} }, fired, `data-work="unknown"`},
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
	s := product.New(product.Deps{Ask: func() launch.Work { return launch.Work{} }})
	if code, _ := get(t, serve(t, guest, s), guest, http.MethodGet, product.StopPath, "", nil); code != http.StatusForbidden {
		t.Errorf("a guest's ask = %d, want 403", code)
	}
}

// DH-T-WEBAPP-10: concurrent stops call the stop function once and all answer
// "stopping"; StopFromUI false and a guest stop nothing (403).
func TestStopJoins(t *testing.T) {
	var calls atomic.Int32
	s := product.New(product.Deps{Stop: func() error { calls.Add(1); return nil }})
	srv := serve(t, own, s)
	var wg sync.WaitGroup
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
	for deadline := time.Now().Add(2 * time.Second); calls.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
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
	time.Sleep(20 * time.Millisecond)
	if none.Load() != 0 {
		t.Error("a refused stop called the stop function")
	}
}

// DH-T-WEBAPP-10: no route of this area downloads anything but its own module
// or replaces the binary; the only action is the stop.
func TestNoUpdatePath(t *testing.T) {
	for _, r := range product.New(product.Deps{}).Routes() {
		if r.Kind == web.Download && r.Pattern != product.NotifyModulePath {
			t.Errorf("%s downloads %s", r.Name, r.Pattern)
		}
		if r.Method != http.MethodGet && r.Name != "product.stop" {
			t.Errorf("%s %s is an action", r.Method, r.Name)
		}
		if strings.Contains(r.Name, "update") || strings.Contains(r.Pattern, "update") {
			t.Errorf("%s is an update route (M4-DIS-2)", r.Name)
		}
	}
}
