//go:build scenario

package scenarios

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestBrowserSignInReuseAndOtherOrigins is the DH-E-HOST-1 scenario
// (docs/harness/areas/host-telemetry.md; DH-D-HOST-2, DH-D-HOST-3; tech-spec sec.
// 4.5: authored in DH-S-15, run in DH-S-22 step 22.2): a real browser is signed in
// by dsh, a second dsh reuses the host, and other origins are refused.
//
// Given the binary built from this checkout, a fresh home, headless Chromium
// (internal/testkit/browser; the preflight fails the run without one) standing in
// for the default browser, a second local web server on another port serving
// a page with a cross-site form and a script, and a host name resolving to
// 127.0.0.1,
// When (1) dsh runs and Chromium opens the link it prints; (2) the page is
// reloaded and the printed URL pasted into a private window; (3) dsh runs again
// and Chromium opens the fresh link the running host prints for it; (4) the host restarts and
// the page reloads; (5) the second server's page submits its form and fetches a
// UI page, and the UI is loaded through the extra host name; (6) one browser
// signs out through the page; (7) the second server at 127.0.0.1 records the
// cookies it receives,
// Then (1) the UI shows with no token in the address bar or history; (2) the reload
// works and the pasted URL is refused; (3) the second process exits zero, the
// running host prints a link different from the first that answers 200 on the
// same origin, and no second listener exists; (4) the page loads
// without a new token; (5) all three are refused with 403; (6) only that browser is
// signed out; (7) the cookies are logged as the answer to host-telemetry.md sec. 10
// item 2, not a pass or fail.
// Cleanup: the hosts, servers and browsers stop and the home and profiles are
// deleted here. If step 5 was not refused, the responses are logged.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_BROWSER (the preflight's
// Chromium, else the runner's); DSH_SCENARIO_HOST1_ALIAS, a host name that
// resolves to 127.0.0.1 and is not a trusted host. Every host starts with
// s19NoOpen (host.launch open: false): it prints its links and Chromium opens them.
//
//dsh:scenario DH-E-HOST-1
func TestBrowserSignInReuseAndOtherOrigins(t *testing.T) {
	drive := newChromium(t)
	alias := need(t, "DSH_SCENARIO_HOST1_ALIAS", "a host name resolving to 127.0.0.1")
	noOpen := writeLayer(t, s19NoOpen)
	bin := dshBinary(t)
	for _, browser := range []string{"chromium"} {
		t.Run(browser, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "home")
			step := func(name, url string) browserState { return drive.step(t, browser, name, url) }

			// (1) The link dsh prints signs the browser in.
			h := startWebHost(t, bin, root, nil, noOpen)
			origin := h.origin()
			first := step("open", h.link)
			if first.Status != http.StatusOK || !strings.HasPrefix(first.URL, origin) {
				t.Fatalf("(1) the browser shows %s (%d), want the UI at %s", first.URL, first.Status, origin)
			}
			noTokenShown(t, "(1)", first)

			// (2) Reload works; the used link pasted into a private window is refused.
			if s := step("reload", ""); s.Status != http.StatusOK {
				t.Errorf("(2) the reload answered %d, want 200", s.Status)
			}
			if s := step("private", h.link); s.Status != http.StatusUnauthorized && s.Status != http.StatusForbidden {
				t.Errorf("(2) the pasted link answered %d in a private window, want it refused", s.Status)
			}

			// (3) A second dsh asks the running host for a link and exits zero; the
			// running host (open: false) prints a fresh link, which signs in on the
			// same origin. The scenario opens that link itself, so the tab count
			// proves nothing and is not checked.
			rec := oneRecord(t, root)
			second := runDsh(t, time.Minute, []string{"DSH_HOME=" + root}, bin,
				append([]string{"--home", root}, needList(t, webArgsEnv, "arguments starting a listening host")...)...)
			if second.code != 0 {
				t.Errorf("(3) the second dsh exited %d, want 0:\n%s%s", second.code, second.stdout, second.stderr)
			}
			next := h.nextLink(t, h.link)
			if next == h.link {
				t.Errorf("(3) the running host printed the used link %s again, want a fresh one", next)
			}
			if s := step("open", next); s.Status != http.StatusOK || !strings.HasPrefix(s.URL, origin) {
				t.Errorf("(3) the fresh link answered %s %d, want the UI at %s", s.URL, s.Status, origin)
			}
			if again := oneRecord(t, root); again.PID != rec.PID || again.Origin != rec.Origin {
				t.Errorf("(3) the runtime record changed from %+v to %+v: a second listener", rec, again)
			}

			// (4) A restart keeps the browser signed in: the session row is durable.
			stopHost(t, h.dshHost)
			h = startWebHost(t, bin, root, nil, noOpen)
			if s := step("reload", ""); s.Status != http.StatusOK || !strings.HasPrefix(s.URL, origin) {
				t.Errorf("(4) after the restart the reload answered %s %d, want the UI without a new token", s.URL, s.Status)
			} else {
				noTokenShown(t, "(4)", s)
			}

			// (5) Another origin's form and fetch, and the extra host name, are refused.
			other := startOtherOrigin(t, origin)
			visit := step("visit", other.url+"/")
			var toHost []browserResponse
			for _, r := range visit.Responses {
				if strings.HasPrefix(r.URL, origin) {
					toHost = append(toHost, r)
				}
			}
			if len(toHost) < 2 {
				t.Errorf("(5) the cross-site page reached the host %d times, want the form and the fetch: %+v", len(toHost), visit.Responses)
			}
			for _, r := range toHost {
				if r.Status != http.StatusForbidden {
					t.Errorf("(5) the cross-site request %s answered %d, want 403", r.URL, r.Status)
				}
			}
			_, port, _ := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(origin, "http://"), "https://"))
			if s := step("open", "http://"+net.JoinHostPort(alias, port)+"/"); s.Status != http.StatusForbidden {
				t.Errorf("(5) the UI through %s answered %d, want 403", alias, s.Status)
			}

			// (6) Sign one browser out; the other, signed in with a fresh link, stays in.
			// The alias check left the normal window's active tab on its 403 page:
			// bring that window back to the host and check it is signed in first.
			back := step("open", origin+"/")
			if back.Status != http.StatusOK || !strings.HasPrefix(back.URL, origin) {
				t.Fatalf("(6) the normal window back at %s answered %s %d, want the signed-in UI", origin, back.URL, back.Status)
			}
			held, ok := back.sessionCookie()
			if !ok {
				t.Fatalf("(6) the normal window holds no session cookie before sign-out")
			}
			mustControl(t, oneRecord(t, root).Socket, "launch.open", map[string]any{"print": true})
			fresh := h.nextLink(t, h.link)
			if s := step("private", fresh); s.Status != http.StatusOK {
				t.Fatalf("(6) the fresh link answered %d in a private window, want the UI", s.Status)
			}
			if cur := step("current", ""); !strings.HasPrefix(cur.URL, origin) {
				t.Fatalf("(6) the normal window's active tab is %s, want the host before sign-out", cur.URL)
			}
			if code := replayCookie(t, origin+"/", held); code != http.StatusOK {
				t.Fatalf("(6) the normal window's cookie replayed before sign-out answered %d, want 200", code)
			}
			step("sign-out", "")
			// What the UI reaches after sign-out is decided by the host, not by the
			// cookie jar: the reload must be refused, and so must the session cookie
			// the browser held before, replayed outside it (checked to work first).
			if s := step("reload", ""); s.Status != http.StatusUnauthorized && s.Status != http.StatusForbidden {
				t.Errorf("(6) after sign-out the reload answered %d at %s, want it refused", s.Status, s.URL)
			} else if s.Status == http.StatusUnauthorized && !strings.Contains(drive.html(t), "auth/unauthorized") {
				// TC-21s: "/" after sign-out is the host's sign-in prompt, its 401 page.
				t.Errorf("(6) after sign-out %s answered 401 without the sign-in prompt (auth/unauthorized)", s.URL)
			}
			if code := replayCookie(t, origin+"/", held); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("(6) the signed-out session's cookie %s still answers %d, want it refused", held.Name, code)
			}
			if s := step("reload-private", ""); s.Status != http.StatusOK {
				t.Errorf("(6) signing one browser out signed the other out too (%d)", s.Status)
			} else if _, ok := s.sessionCookie(); !ok {
				t.Errorf("(6) the private window lost its session cookie when the other browser signed out")
			}

			// (7) Observation, not a verdict: what the browser sends to another port.
			step("open", "http://"+net.JoinHostPort("127.0.0.1", other.port)+"/cookies")
			t.Logf("(7) cookies the second server on 127.0.0.1:%s received: %q (host-telemetry.md sec. 10 item 2)", other.port, other.cookies())
			stopHost(t, h.dshHost)
		})
	}
}

// replayCookie requests target as a same-origin navigation carrying only c and
// returns the status, without following a redirect.
func replayCookie(t *testing.T, target string, c browserCookie) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("replaying %s to %s: %v", c.Name, target, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// otherOrigin is the second local web server of DH-E-HOST-1.
type otherOrigin struct {
	url, port string
	mu        sync.Mutex
	seen      []string
}

func (o *otherOrigin) cookies() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.seen...)
}

// startOtherOrigin serves, on a loopback port of its own until cleanup, a page
// whose form posts to target and whose script fetches target's root with
// credentials, and /cookies, which records the Cookie header it receives.
func startOtherOrigin(t *testing.T, target string) *otherOrigin {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closing(ln))
	return serveOtherOrigin(t, ln, "http://"+ln.Addr().String(), crossPage{action: target + "/", fetch: target + "/"})
}

// closing is a cleanup that closes c, bound to c's value now, so a variable
// reassigned later still has each of its values closed.
func closing(c io.Closer) func() { return func() { _ = c.Close() } }

// crossPage is what a page of another origin does to the host: its form posts
// to action, its script fetches fetch with credentials and, when socket is not
// empty, opens a WebSocket to socket, leaving "open" or "refused" in
// window.dshSocket.
type crossPage struct{ action, fetch, socket string }

// serveOtherOrigin serves p on ln, reached at base, until cleanup: / is the page
// (its form posting into an iframe), /top the same form posted by the whole tab,
// so the tab shows the host's answer, and /cookies records the Cookie header it
// receives, as every path does.
func serveOtherOrigin(t *testing.T, ln net.Listener, base string, p crossPage) *otherOrigin {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	o := &otherOrigin{url: base, port: u.Port()}
	socket := ""
	if p.socket != "" {
		socket = fmt.Sprintf(`window.dshSocket = "pending";
try {
  var ws = new WebSocket(%[1]s);
  ws.onopen = function () { window.dshSocket = "open"; ws.close(); };
  ws.onerror = ws.onclose = function () { if (window.dshSocket === "pending") window.dshSocket = "refused"; };
} catch (e) { window.dshSocket = "refused"; }
`, jsString(p.socket))
	}
	page := fmt.Sprintf(`<!doctype html><html><body>
<iframe name="sink"></iframe>
<form id="f" method="post" action="%[1]s" target="sink"><input name="x" value="1"></form>
<script>
document.getElementById("f").submit();
fetch(%[2]s, {credentials: "include"}).catch(function () {});
%[3]s</script></body></html>`, p.action, jsString(p.fetch), socket)
	top := fmt.Sprintf(`<!doctype html><html><body>
<form id="f" method="post" action="%[1]s"><input name="x" value="1"></form>
<script>document.getElementById("f").submit();</script></body></html>`, p.action)
	record := func(r *http.Request) {
		o.mu.Lock()
		o.seen = append(o.seen, r.Header.Values("Cookie")...)
		o.mu.Unlock()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("content-type", "text/html")
		_, _ = w.Write([]byte(page))
	})
	mux.HandleFunc("/top", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("content-type", "text/html")
		_, _ = w.Write([]byte(top))
	})
	mux.HandleFunc("/cookies", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_, _ = w.Write([]byte("recorded"))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return o
}
