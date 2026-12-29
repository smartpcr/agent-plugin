//go:build scenario

package shell_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access builds the access service and owner principal that gate the host/web routes the browser signs into; neither scenario nor launcher exposes them
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/assets mounts the host's asset component so the page loads the real served scripts and styles under test
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/listen listen.Peer is the type the in-process host/web server's peer resolver returns to name the scenario's owner
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/routes/sessions mounts the product's session routes the stream script talks to
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/stream mounts the host stream component whose live tail the stream script follows
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/web serves the page and routes under test in process through the product's own web server, config and response types
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the user message appended to the session to drive the live tail
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session creates the session the page under test renders, through the product session service
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/event appends the user-message event the stream must deliver to the page
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/query builds the query service the page under test reads sessions through
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/store/sqlite opens the embedded SQLite store under t.TempDir() that backs the session the page renders
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/shell the component under test: its stream source, regions and reconnect give-up run in the browser
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The stream script against a real headless Chromium (Stage 3.3; F5,
// DH-E-UICORE-2 step 7): the page, host/assets, the host/stream hub and the
// shell's source are the real ones, served by httptest behind faults, which
// stands where the plan names testkit/faultserver (a model-provider fault
// server, with no pass-through): it counts the stream requests and ends,
// refuses, parks or resets them, and can fail or hold the reset's refetch of #main.

// composer stands in for the session page's composer (a later stage): a field
// the server draws in #main, so a draft must survive #main being redrawn; the
// number and select stand for the settings page's controls, whose drafts do too.
const composer = `<textarea id="composer" name="prompt"></textarea>` +
	`<input type="number" id="probe-retries" value="3" data-keep-draft>` +
	`<select id="probe-on" data-keep-draft><option value="true" selected>on</option><option value="false">off</option></select>`

// spy records, before the page's scripts run, the ids of the session events
// the page receives and each state #ui-state shows.
const spy = `(() => {
  const ES = window.EventSource;
  const d = window.__dsh = { ids: [], states: [] };
  window.EventSource = function (u) {
    const s = new ES(u);
    s.addEventListener('session', (e) => d.ids.push(e.lastEventId));
    return s;
  };
  window.EventSource.prototype = ES.prototype;
  document.addEventListener('DOMContentLoaded', () => {
    const el = document.getElementById('ui-state');
    new MutationObserver(() => {
      if (d.states[d.states.length - 1] !== el.dataset.state) d.states.push(el.dataset.state);
    }).observe(el, { attributes: true, attributeFilter: ['data-state'] });
  });
})();`

type faults struct {
	next    http.Handler
	mu      sync.Mutex
	at      []time.Time   // each stream request's arrival
	queue   []string      // the next stream requests' modes, then mode
	mode    string        // "end", "pass", "park", "429", "503", "open", "reset", "reset-frame", "reset-tail", "reset-active", "reset-end", "drop"
	refetch int           // the status of the reset's refetch of the session page; 0 serves it
	hold    chan struct{} // when set, the first refetch waits for it to close
	kick    chan struct{} // closing it ends the open streams of mode "open"
	partial int           // refetches of #main so far; the first draws snap old, later ones new
	// refetched is closed at the first refetch of #main.
	refetched chan struct{}
}

func (f *faults) partials() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.partial
}

func (f *faults) set(mode string, queue ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.queue = mode, queue
}

func (f *faults) requests() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.at)
}

func (f *faults) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/live") || r.URL.Path == "/events" {
		f.mu.Lock()
		f.at = append(f.at, time.Now())
		mode := f.mode
		if len(f.queue) > 0 {
			mode, f.queue = f.queue[0], f.queue[1:]
		}
		f.mu.Unlock()
		switch mode {
		case "end", "park", "open", "reset", "reset-frame", "reset-tail", "reset-active", "reset-end":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			switch mode {
			case "park":
				_, _ = fmt.Fprint(w, "event: park\ndata: \n\n")
			case "reset", "reset-end":
				_, _ = fmt.Fprint(w, "event: reset\ndata: \n\n")
			case "reset-frame": // a region frame behind the reset, held until its refetch
				_, _ = fmt.Fprint(w, "event: reset\ndata: \n\nevent: notice\ndata: <div id=\"announce\" hx-swap-oob=\"true\">dsh-held</div>\n\n")
			case "reset-tail": // a live tail, then the settlement that clears it, both already in the snapshot;
				// a pending approval's baseline and a fresh nav, which it does not hold, come before them
				_, _ = fmt.Fprint(w, "event: reset\ndata: \n\n"+
					"event: notice\ndata: <div id=\"announce\" hx-swap-oob=\"true\">dsh-held</div>\n\n"+
					"event: interaction\ndata: <div id=\"interactions\" hx-swap-oob=\"true\"><form data-state=\"pending\">dsh-approval</form></div>\n\n"+
					"event: shell\ndata: <nav id=\"nav\" hx-swap-oob=\"true\">dsh-fresh-nav</nav>\n\n"+
					"event: live\ndata: <div id=\"transcript-live\" hx-swap-oob=\"true\">dsh-stale-tail</div>\n\n"+
					"event: session\nid: s1:1\ndata: <div hx-swap-oob=\"beforeend:#transcript\"><article class=\"dsh-dup\">dsh-settled</article></div><div id=\"transcript-live\" hx-swap-oob=\"true\"></div>\n\n")
			case "reset-active": // an attempt's live tail, then a journal record already in the snapshot that does not settle it
				_, _ = fmt.Fprint(w, "event: reset\ndata: \n\n"+
					"event: live\ndata: <div id=\"transcript-live\" hx-swap-oob=\"true\">dsh-active-tail</div>\n\n"+
					"event: session\nid: s1:1\ndata: <div hx-swap-oob=\"beforeend:#transcript\"><article class=\"dsh-dup\">dsh-spliced</article></div>\n\n")
			}
			w.(http.Flusher).Flush()
			switch mode {
			case "open":
				select {
				case <-r.Context().Done():
				case <-f.kick:
				}
			case "reset", "reset-frame", "reset-tail", "reset-active":
				<-r.Context().Done()
			case "reset-end": // ends once its reset's refetch is under way
				select {
				case <-f.refetched:
				case <-r.Context().Done():
				}
			}
			return
		case "drop": // no response: a network failure
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = c.Close()
			}
			return
		case "429", "503":
			w.Header().Set("Retry-After", "1")
			code := http.StatusTooManyRequests
			if mode == "503" {
				code = http.StatusServiceUnavailable
			}
			http.Error(w, "busy", code)
			return
		}
	}
	if r.Method != http.MethodGet || r.URL.Path != "/sessions/s1" {
		f.next.ServeHTTP(w, r)
		return
	}
	f.mu.Lock()
	refetch, hold := f.refetch, f.hold
	partial := r.Header.Get("HX-Request") == "true"
	snap := `<p id="snap">new</p>`
	if partial && refetch == 0 {
		if f.partial++; f.partial == 1 {
			close(f.refetched)
		}
		if f.partial == 1 && hold != nil {
			snap = `<p id="snap">old</p>`
		} else {
			hold = nil
		}
	}
	f.mu.Unlock()
	if partial && hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if partial && refetch != 0 {
		http.Error(w, "down", refetch)
		return
	}
	rec := httptest.NewRecorder()
	f.next.ServeHTTP(rec, r)
	body := rec.Body.String()
	if i := strings.Index(body, `id="main"`); i >= 0 && !partial {
		j := i + strings.IndexByte(body[i:], '>') + 1
		body = body[:j] + composer + body[j:]
	} else if partial {
		// the seat's placeholder, which the stream fills
		body = composer + snap + `<div id="interactions"></div>` + body
	}
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(rec.Code)
	_, _ = w.Write([]byte(body))
}

type scenarioOwner struct{}

func (scenarioOwner) ID() string                  { return "p1" }
func (scenarioOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (scenarioOwner) Context() context.Context    { return context.Background() }
func (scenarioOwner) FormToken() string           { return "form-p1" }

// serve is the page of session s1 (two records, so its cursor is 2) behind
// faults, and the handle that appends to s1.
func serve(t *testing.T) (*httptest.Server, *faults, session.Handle) { return serveRelease(t, "", "") }

// stop closes srv. Close waits for every open stream, and a page reconnects at
// once, so the connections are cut until it returns. It runs in cleanups too,
// where t.Context is over, so it keeps its own deadline.
func stop(t *testing.T, srv *httptest.Server) {
	t.Helper()
	closed := make(chan struct{})
	go func() { srv.Close(); close(closed) }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if scenario.Poll(ctx, func() bool {
		srv.CloseClientConnections()
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}) != nil {
		t.Errorf("the host at %s did not stop within 20 s", srv.URL)
	}
}

// serveRelease is serve on addr, or on a free port when it is empty, with the
// shell of release and its reload prompt.
func serveRelease(t *testing.T, addr, release string) (*httptest.Server, *faults, session.Handle) {
	bg := context.Background()
	root := scenario.Tree(t)
	st, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	h, err := session.NewService(root, st, session.Config{}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	for i := 0; i < 2; i++ {
		appendMessage(t, h, fmt.Sprint("m", i))
	}
	q := query.New(st)
	var origin string
	routes := web.New(web.Config{ReconnectGiveUp: 8, ReconnectBurst: 1000},
		web.Options{Resolver: access.Stores{Sessions: q}, Origin: func() string { return origin },
			Peer: func(*http.Request) (listen.Peer, bool) { return scenarioOwner{}, true }})
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := session.StoreKey.Provide(ctx, st); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	for _, c := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(hostassets.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(stream.Component, stream.Config{}) },
	} {
		if cf, err := c(); err != nil || cf.Wait() != nil {
			t.Fatal(err, cf.Wait())
		}
	}
	hub, ok := stream.Key.Lookup(root)
	if !ok {
		t.Fatal("no stream hub")
	}
	// The shell as ui.shell builds it, drawn with the table's reconnect settings.
	cfg := routes.Config()
	s := shell.New(shell.WithReconnectGiveUp(cfg.ReconnectGiveUp), shell.WithRelease(release))
	sf, err := root.Apply("shell", func(ctx *cordis.Context) error {
		for _, name := range []string{shell.RegionNotices, shell.RegionNav, shell.RegionHeader} {
			if err := s.Declare(ctx, shell.Region{Name: name, Kind: shell.List}); err != nil {
				return err
			}
		}
		if err := s.Contribute(ctx, shell.ReleaseNotice(release)); err != nil {
			return err
		}
		return hub.Register(ctx, shell.Source(s))
	})
	if err != nil || sf.Wait() != nil {
		t.Fatal(err, sf.Wait())
	}
	routes.SetLayout(s.Render)
	fl := &faults{next: routes, mode: "pass", kick: make(chan struct{}), refetched: make(chan struct{})}
	srv := httptest.NewUnstartedServer(fl)
	if addr != "" {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = srv.Listener.Close()
		srv.Listener = l
	}
	srv.Start()
	t.Cleanup(func() { stop(t, srv) })
	origin = srv.URL
	return srv, fl, h
}

func appendMessage(t *testing.T, h session.Handle, text string) {
	m, err := vocab.RestoreMessage(text, vocab.RoleUser, nil, vocab.TextBlock(text))
	if err != nil {
		t.Fatal(err)
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

// open is a fresh Chromium with the spy and the scripts before it, on s1.
func open(t *testing.T, srv *httptest.Server, before ...string) *scenario.Browser {
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	for _, js := range append([]string{spy}, before...) {
		if err := b.BeforeEachDocument(js); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	return b
}

func eval[T any](t *testing.T, b *scenario.Browser, expr string) T {
	t.Helper()
	v, err := scenario.Eval[T](b, expr)
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	return v
}

func state(t *testing.T, b *scenario.Browser) string {
	return eval[string](t, b, `document.getElementById('ui-state').dataset.state`)
}

func await(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	// within plus the 20 ms interval the loop once slept.
	ctx, cancel := context.WithTimeout(t.Context(), within+20*time.Millisecond)
	defer cancel()
	if scenario.Poll(ctx, cond) != nil {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// broke watches a negative window: it polls fact, the sign the window was
// broken, for the whole of window, and stops early once it holds. fact must
// stay true once it holds (a count that only grows, a swap that is not undone),
// so the check that follows the window sees what broke it.
func broke(t *testing.T, window time.Duration, fact func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), window)
	defer cancel()
	if scenario.Poll(ctx, fact) == nil {
		t.Log("the window was broken; the check that follows reports how")
	}
}

func TestStreamScriptInABrowser(t *testing.T) {
	t.Setenv("DSH_TEST_RECONNECT_SCALE", "0.01")

	// 1 + 8 attempts, then stalled and quiet; each "try again" is one attempt,
	// and a successful one is live from the page's cursor with the draft kept.
	t.Run("stalled", func(t *testing.T) {
		srv, f, h := serve(t)
		f.set("end")
		b := open(t, srv)
		if err := b.SendKeys("#composer", "unsent draft"); err != nil {
			t.Fatal(err)
		}
		await(t, "stalled", 10*time.Second, func() bool { return state(t, b) == "stalled" })
		if n := len(f.requests()); n != 9 {
			t.Fatalf("%d stream requests before stalled, want 1 + 8", n)
		}
		if got, err := b.Text(`#ui-state [data-ui-state="stalled"]`); err != nil || got != "not live, reload" {
			t.Fatalf("stalled label %q, %v", got, err)
		}
		broke(t, 5*time.Second, func() bool { return len(f.requests()) != 9 })
		if n := len(f.requests()); n != 9 {
			t.Fatalf("%d stream requests 5 s after stalled, want 9", n)
		}
		if err := b.Click("[data-ui-retry]"); err != nil {
			t.Fatal(err)
		}
		await(t, "the retry", 5*time.Second, func() bool { return len(f.requests()) == 10 })
		broke(t, time.Second, func() bool { return len(f.requests()) != 10 })
		if n, s := len(f.requests()), state(t, b); n != 10 || s != "stalled" {
			t.Fatalf("a failed try again: %d requests, %s; want 10, stalled", n, s)
		}
		f.set("pass")
		if err := b.Click("[data-ui-retry]"); err != nil {
			t.Fatal(err)
		}
		await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
		appendMessage(t, h, "m2")
		appendMessage(t, h, "m3")
		await(t, "the new events", 5*time.Second, func() bool { return len(eval[[]string](t, b, `window.__dsh.ids`)) >= 2 })
		if ids := eval[[]string](t, b, `window.__dsh.ids`); strings.Join(ids, " ") != "s1:2 s1:3" {
			t.Errorf("event ids %q, want s1:2 s1:3 after the page's cursor 2", ids)
		}
		if n := len(f.requests()); n != 11 {
			t.Errorf("%d stream requests, want 11", n)
		}
		if v := eval[string](t, b, `document.getElementById('composer').value`); v != "unsent draft" {
			t.Errorf("composer %q after the reconnect, want the draft", v)
		}
	})

	// A parked stream stays parked, requesting nothing, until the tab has focus.
	t.Run("park", func(t *testing.T) {
		srv, f, _ := serve(t)
		f.set("pass", "park")
		b := open(t, srv)
		await(t, "parked", 5*time.Second, func() bool { return state(t, b) == "parked" })
		broke(t, time.Second, func() bool { return len(f.requests()) != 1 })
		if n, s := len(f.requests()), state(t, b); n != 1 || s != "parked" {
			t.Fatalf("parked: %d requests, %s; want 1, parked", n, s)
		}
		eval[bool](t, b, `window.dispatchEvent(new Event('focus'))`)
		await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
		if n := len(f.requests()); n != 2 {
			t.Errorf("%d stream requests after focus, want 2", n)
		}
	})

	// A reset whose refetch of #main fails is never shown live: each stream that
	// opens refetches again, stalled once the plan is spent, and a try again
	// after the fault refetches #main and is live, the draft kept.
	t.Run("reset fails", func(t *testing.T) {
		srv, f, _ := serve(t)
		// Every stream opens with a reset: the page's own tab is known to the
		// hub, so the reset is the fault's, not the hub's.
		f.set("reset")
		f.mu.Lock()
		f.refetch = http.StatusServiceUnavailable
		f.mu.Unlock()
		b := open(t, srv)
		if err := b.SendKeys("#composer", "kept"); err != nil {
			t.Fatal(err)
		}
		eval[bool](t, b, `(() => { document.getElementById('probe-retries').value = '7'; document.getElementById('probe-on').value = 'false'; return true; })()`)
		await(t, "stalled", 15*time.Second, func() bool { return state(t, b) == "stalled" })
		states := eval[[]string](t, b, `window.__dsh.states`)
		if i := slices.Index(states, "reset"); i < 0 || slices.Contains(states[i:], "live") {
			t.Fatalf("states %q: want a reset and no live after it", states)
		}
		if n := len(f.requests()); n != 9 {
			t.Errorf("%d stream requests before stalled, want 1 + 8", n)
		}
		f.mu.Lock()
		f.refetch = 0
		f.mu.Unlock()
		if err := b.Click("[data-ui-retry]"); err != nil {
			t.Fatal(err)
		}
		await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
		if v := eval[string](t, b, `document.getElementById('composer').value`); v != "kept" {
			t.Errorf("composer %q after the reset, want the draft", v)
		}
		// #main was redrawn (the reset's refetch), so these are new elements
		// holding the number and select drafts the old ones had.
		if v := eval[string](t, b, `(() => { const n = document.getElementById('probe-retries'), s = document.getElementById('probe-on');
			return [n.value, n.defaultValue, s.value, n.hasAttribute('data-conflict') || s.hasAttribute('data-conflict')].join(' '); })()`); v != "7 3 false false" {
			t.Errorf("number, its stored value, select, conflict = %q after the reset, want the drafts kept: 7 3 false false", v)
		}
	})

	// A refused stream (429, 503) waits the plan's longest delay, 300 ms at this
	// scale, which covers any Retry-After host.web gives a stream; the plan's own
	// first delay is 10 ms (operator decision retry-after-eventsource), which a
	// stream that got no response at all waits. Where the browser reports no
	// resource timing, or not yet, a stream that never opened is taken as refused.
	const noTiming = `window.PerformanceObserver = undefined; performance.getEntriesByName = () => [];`
	const lateTiming = `performance.getEntriesByName = () => [];`
	refusedWait, planned := [2]time.Duration{300 * time.Millisecond, 1500 * time.Millisecond}, [2]time.Duration{0, 250 * time.Millisecond}
	for _, c := range []struct {
		name, mode, before string
		within             [2]time.Duration
	}{
		{"429", "429", "", refusedWait}, {"503", "503", "", refusedWait},
		{"429 without timing", "429", noTiming, refusedWait}, {"503 without timing", "503", noTiming, refusedWait},
		{"429 with late timing", "429", lateTiming, refusedWait},
		{"drop", "drop", "", planned}, {"drop with late timing", "drop", lateTiming, planned},
	} {
		t.Run("refused "+c.name, func(t *testing.T) {
			srv, f, _ := serve(t)
			f.set("pass", c.mode)
			b := open(t, srv, c.before)
			await(t, "the second request", 10*time.Second, func() bool { return len(f.requests()) >= 2 })
			at := f.requests()
			if gap := at[1].Sub(at[0]); gap < c.within[0] || gap > c.within[1] {
				t.Errorf("the stream was retried after %v, want %v to %v", gap, c.within[0], c.within[1])
			}
			await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
		})
	}

	// The refetch of a stream that has since closed never touches #main, though
	// it answers after the next stream's: aborted where the browser can, and
	// dropped by its generation where it cannot.
	for _, c := range []struct{ name, before string }{
		{"stale reset aborted", ""},
		{"stale reset dropped", `window.AbortController = undefined;`},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, f, _ := serve(t)
			hold := make(chan struct{})
			f.mu.Lock()
			f.hold = hold
			f.mu.Unlock()
			f.set("open", "reset-end")
			b := open(t, srv, c.before)
			await(t, "the second refetch", 10*time.Second, func() bool { return f.partials() >= 2 })
			await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
			close(hold)
			broke(t, 500*time.Millisecond, func() bool {
				snap, err := b.Text("#snap")
				return err == nil && snap == "old"
			})
			if snap, err := b.Text("#snap"); err != nil || snap != "new" || state(t, b) != "live" {
				t.Fatalf("#snap %q (%v), state %s: want the newer stream's snapshot, live", snap, err, state(t, b))
			}
		})
	}

	// A refetch that fails while it is applied, before #main is replaced or
	// after, or while a frame held behind it is applied, is a failed attempt
	// like a refused one: no uncaught rejection, the unsent draft kept, and the
	// next stream refetches and is live.
	for _, c := range []struct{ name, before, after, mode string }{
		{"reset apply fails", `(() => {
  const rc = Element.prototype.replaceChildren;
  let n = 0;
  Element.prototype.replaceChildren = function (...a) {
    if (this.id === 'main' && n++ === 0) throw new Error('dsh-test-apply');
    return rc.apply(this, a);
  };
})();`, "", "reset"},
		{"reset process fails", "", `(() => {
  const p = htmx.process;
  let n = 0;
  htmx.process = function (el) {
    if (el.id === 'main' && n++ === 0) throw new Error('dsh-test-apply');
    return p.apply(this, arguments);
  };
  return true;
})()`, "reset"},
		{"reset held frame fails", "", `(() => {
  const s = htmx.swap;
  let n = 0;
  htmx.swap = function (el, html) {
    if (String(html).includes('dsh-held') && n++ === 0) throw new Error('dsh-test-apply');
    return s.apply(this, arguments);
  };
  return true;
})()`, "reset-frame"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, f, _ := serve(t)
			f.set("open")
			b := open(t, srv, c.before)
			await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
			if c.after != "" {
				eval[bool](t, b, c.after)
			}
			if err := b.SendKeys("#composer", "unsent draft"); err != nil {
				t.Fatal(err)
			}
			f.set(c.mode)
			close(f.kick)
			await(t, "live after the reset", 10*time.Second, func() bool { return f.partials() >= 2 && state(t, b) == "live" })
			states := eval[[]string](t, b, `window.__dsh.states`)
			if i := slices.Index(states, "reset"); i < 0 || !slices.Contains(states[i:], "reconnecting") || states[len(states)-1] != "live" {
				t.Errorf("states %q: want reset, reconnecting, then live", states)
			}
			if n := len(f.requests()); n != 3 {
				t.Errorf("%d stream requests, want 3", n)
			}
			if snap, err := b.Text("#snap"); err != nil || snap != "new" {
				t.Errorf("#snap %q (%v) after the second refetch", snap, err)
			}
			if c.mode == "reset-frame" {
				if v, err := b.Text("#announce"); err != nil || v != "dsh-held" {
					t.Errorf("#announce %q (%v): the held frame was not applied after the second refetch", v, err)
				}
			}
			if v := eval[string](t, b, `document.getElementById('composer').value`); v != "unsent draft" {
				t.Errorf("composer %q after the failed reset, want the draft", v)
			}
			for _, e := range b.Evidence().ConsoleErrors {
				if strings.Contains(e, "dsh-test-apply") {
					t.Errorf("uncaught: %s", e)
				}
			}
		})
	}

	// A live tail held behind a reset, then the settlement that cleared it, both
	// below the snapshot's cut: the snapshot supersedes them, so the settled
	// state stays and the tail does not come back. Frames for state the
	// snapshot of #main does not hold (a notice, a pending approval's baseline
	// in the seat's empty placeholder, the nav) still apply, though held before them.
	t.Run("reset drops a tail the snapshot settled", func(t *testing.T) {
		srv, f, _ := serve(t)
		f.set("open")
		b := open(t, srv)
		await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
		f.set("open", "reset-tail")
		close(f.kick)
		await(t, "live after the reset", 10*time.Second, func() bool { return f.partials() >= 1 && state(t, b) == "live" })
		if snap, err := b.Text("#snap"); err != nil || snap != "new" {
			t.Errorf("#snap %q (%v): want the snapshot's, not a held frame it superseded", snap, err)
		}
		if v, err := b.Text("#announce"); err != nil || v != "dsh-held" {
			t.Errorf("#announce %q (%v): the held notice was not applied", v, err)
		}
		if v, err := b.Text("#interactions form[data-state=pending]"); err != nil || v != "dsh-approval" {
			t.Errorf("pending approval %q (%v): its held baseline was dropped", v, err)
		}
		if v, err := b.Text("#nav"); err != nil || v != "dsh-fresh-nav" {
			t.Errorf("#nav %q (%v): the held shell frame was dropped", v, err)
		}
		got := eval[[]any](t, b, `[document.getElementById('transcript-live').textContent,
  document.querySelectorAll('#transcript-live').length, document.querySelectorAll('.dsh-dup').length]`)
		if fmt.Sprint(got) != "[ 1 0]" {
			t.Errorf("tail, tails, settled copies = %v, want an empty tail, once, and no copy", got)
		}
	})

	// An attempt's live tail held behind a reset, then a journal record below the
	// cut that does not settle it (a splice): the snapshot draws the record but
	// an empty tail, so the tail still applies and the record is not drawn twice.
	t.Run("reset keeps a tail the snapshot did not settle", func(t *testing.T) {
		srv, f, _ := serve(t)
		f.set("open")
		b := open(t, srv)
		await(t, "live", 5*time.Second, func() bool { return state(t, b) == "live" })
		f.set("open", "reset-active")
		close(f.kick)
		await(t, "live after the reset", 10*time.Second, func() bool { return f.partials() >= 1 && state(t, b) == "live" })
		got := eval[[]any](t, b, `[document.getElementById('transcript-live').textContent,
  document.querySelectorAll('#transcript-live').length, document.querySelectorAll('.dsh-dup').length]`)
		if fmt.Sprint(got) != "[dsh-active-tail 1 0]" {
			t.Errorf("tail, tails, spliced copies = %v, want [dsh-active-tail 1 0]", got)
		}
	})
}
