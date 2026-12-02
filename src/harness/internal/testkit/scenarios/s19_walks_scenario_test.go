//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// s19WalkOutEnv names the file TestS19ManualWalks writes its report (s19Walk)
// to, which harness-gate's DH-S-19 e2e renders as manual register rows.
const s19WalkOutEnv = "DSH_S19_WALK_OUT"

// s19NoOpen keeps the host from handing its link to the system browser: the
// walk signs in through the printed link itself.
const s19NoOpen = "- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n"

// s19Tab is the tab id a session page carries in its hx-headers.
var s19Tab = regexp.MustCompile(`"X-Dsh-Tab":"([^"]+)"`)

// s19Spy records, before the page's scripts run, every EventSource the page
// opens and the id of each session event it receives.
const s19Spy = `(() => {
  const ES = window.EventSource;
  const d = window.__s19 = { ids: [], urls: [], sources: [] };
  window.EventSource = function (u, o) {
    const s = new ES(u, o);
    d.urls.push(String(u)); d.sources.push(s);
    s.addEventListener('session', (e) => d.ids.push(e.lastEventId));
    return s;
  };
  window.EventSource.prototype = ES.prototype;
})();`

// s19Resume reopens the stream at url from the page with Last-Event-ID and
// returns the session event ids read until a second passes without one.
const s19Resume = `(async (u, last) => {
  const r = await fetch(u, { headers: { 'Last-Event-ID': last, 'Accept': 'text/event-stream' } });
  const rd = r.body.getReader(), dec = new TextDecoder();
  let buf = '', ev = '', id = '';
  const ids = [], end = Date.now() + 30000;
  while (Date.now() < end) {
    const tick = new Promise((res) => setTimeout(() => res({ quiet: true }), ids.length ? 1000 : 30000));
    const got = await Promise.race([rd.read(), tick]);
    if (got.quiet || got.done) break;
    buf += dec.decode(got.value, { stream: true });
    for (let i; (i = buf.indexOf('\n')) >= 0; ) {
      const l = buf.slice(0, i).replace(/\r$/, ''); buf = buf.slice(i + 1);
      if (l === '') { if (ev === 'session') ids.push(id); ev = ''; id = ''; }
      else if (l.startsWith('event: ')) ev = l.slice(7);
      else if (l.startsWith('id: ')) id = l.slice(4);
    }
  }
  rd.cancel().catch(() => {});
  return { status: r.status, ids };
})(%q, %q)`

// s19NoToken posts a prompt from the signed-in page without the form token.
const s19NoToken = `fetch(%q, { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' },
  body: 'text=forged&requestId=s19-no-token' }).then(async (r) => ({ status: r.status, body: await r.text() }))`

// s19Walk is the report of the two impl.md DH-S-19 walks (TC-26m).
type s19Walk struct {
	Browser  string       `json:"browser"`
	Session  string       `json:"session"`
	Cuts     []s19Cut     `json:"cuts"`
	Refusals []s19Refusal `json:"refusals"`
}

// s19Cut is one client's event ids before and after a cut of the stream.
type s19Cut struct {
	Client string   `json:"client"`
	Before []string `json:"before"`
	After  []string `json:"after"`
}

// s19Refusal is one state-changing request of manual check 2 and its answer.
type s19Refusal struct {
	Request string `json:"request"`
	Client  string `json:"client"`
	Status  int    `json:"status"`
	Code    string `json:"code"`
}

// TestS19ManualWalks performs the two DH-S-19 manual checks (impl.md steps 19.3
// and 19.2; TC-26m) against the dsh built from this checkout.
//
// Given browser.Preflight passing (Chrome for Testing named by DSH_BROWSER, or
// the runner's Chrome; the walk fails, never skips, without one) and dsh web on
// a scratch home signed in through its printed launch link,
// When (1) a session's event stream is opened with the session cookie, by a
// plain client and by the Chromium page, events arrive, the connection is cut,
// more are appended and the stream is reopened with Last-Event-ID; and (2) a
// prompt is posted from the signed-in Chromium page without the form token, and
// one with a foreign Origin,
// Then (1) each client's ids before and after its cut are one session's seqs,
// contiguous and without repeats; (2) both answer 403 with code web/forgery.
// The report is written to DSH_S19_WALK_OUT when set. Cleanup: the host stops,
// the browser closes and the scratch home is removed.
func TestS19ManualWalks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	home := filepath.Join(t.TempDir(), "home")
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, dshBinary(t), "--home", home, "--layer", writeLayer(t, s19NoOpen), "web")
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	c := storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))
	var walk s19Walk

	dir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var ws struct {
		ID string `json:"id"`
	}
	s19JSON(t, c, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	s19JSON(t, c, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"s19-walk"}}, &created)
	sid := created.Session
	walk.Session = sid
	sessionPath := "/sessions/" + url.PathEscape(sid)
	code, page := c.send(http.MethodGet, sessionPath, nil, "text/html")
	m := s19Tab.FindStringSubmatch(html.UnescapeString(string(page)))
	if code != http.StatusOK || m == nil {
		t.Fatalf("the session page answered %d with no tab id", code)
	}
	live := sessionPath + "/live?tab=" + url.QueryEscape(m[1])
	prompts := 0
	prompt := func() {
		prompts++
		form := url.Values{"text": {"walk " + strconv.Itoa(prompts)}, "requestId": {"s19-prompt-" + strconv.Itoa(prompts)}}
		if code, body := c.send(http.MethodPost, sessionPath+"/prompt", form, "application/json"); code/100 != 2 {
			t.Fatalf("prompting the session answered %d: %s", code, body)
		}
	}

	// (1) The plain client: read, cut, append, resume with Last-Event-ID.
	first := s19Follow(t, c, live, "")
	prompt()
	prompt()
	before := first.ids(t)
	first.close()
	prompt()
	second := s19Follow(t, c, live, before[len(before)-1])
	walk.Cuts = append(walk.Cuts, s19Cut{Client: "http", Before: before, After: second.ids(t)})
	second.close()

	// (1) Chromium: the page's own stream, cut by closing it, resumed by the page.
	// The browser lives within the walk's own bound, as when it ran on ctx.
	deadline, _ := ctx.Deadline()
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), time.Until(deadline))
	u, _ := url.Parse(c.origin)
	for _, ck := range c.http.Jar.Cookies(u) {
		if err := b.SetCookie(c.origin+"/", ck.Name, ck.Value); err != nil {
			t.Fatalf("handing the session cookie to Chromium: %v", err)
		}
	}
	if err := b.BeforeEachDocument(s19Spy); err != nil {
		t.Fatal(err)
	}
	if err := b.Navigate(c.origin + sessionPath); err != nil {
		t.Fatalf("Chromium opening the session page: %v", err)
	}
	walk.Browser = s19Version(t, b)
	var streamURL string
	s19Await(t, "the page's session stream", func() bool {
		urls, _ := scenario.Eval[[]string](b, `window.__s19.urls`)
		for _, x := range urls {
			if strings.Contains(x, "/live") {
				streamURL = x
			}
		}
		return streamURL != ""
	})
	seen := func() []string { ids, _ := scenario.Eval[[]string](b, `window.__s19.ids`); return ids }
	prompt()
	s19Await(t, "Chromium receiving the new events", func() bool { return len(seen()) > 0 })
	// The prompt's events have all arrived once a second passes without a new one.
	count, changed := -1, time.Now()
	scenario.Until(t, 30*time.Second, func() bool {
		if n := len(seen()); n != count {
			count, changed = n, time.Now()
		}
		return time.Since(changed) >= time.Second
	})
	if _, err := scenario.Eval[bool](b, `(window.__s19.sources.forEach((s) => s.close()), true)`); err != nil {
		t.Fatalf("cutting the page's stream: %v", err)
	}
	cBefore := seen()
	prompt()
	var resumed struct {
		Status int      `json:"status"`
		IDs    []string `json:"ids"`
	}
	resumed, err := scenario.Eval[struct {
		Status int      `json:"status"`
		IDs    []string `json:"ids"`
	}](b, fmt.Sprintf(s19Resume, streamURL, cBefore[len(cBefore)-1]))
	if err != nil || resumed.Status != http.StatusOK {
		t.Fatalf("Chromium resuming the stream: %d %v", resumed.Status, err)
	}
	walk.Cuts = append(walk.Cuts, s19Cut{Client: "Chromium", Before: cBefore, After: resumed.IDs})

	// (2) Forgery: no form token from the page; a foreign Origin from the client.
	var forged struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	if forged, err = scenario.Eval[struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}](b, fmt.Sprintf(s19NoToken, sessionPath+"/prompt")); err != nil {
		t.Fatalf("Chromium posting without the form token: %v", err)
	}
	walk.Refusals = append(walk.Refusals, s19Refusal{"POST " + "/sessions/{sid}/prompt without the form token", "Chromium", forged.Status, s19Code(forged.Body)})
	other := startOtherOrigin(t, c.origin)
	status, body := s19Foreign(t, c, sessionPath+"/prompt", other.url)
	walk.Refusals = append(walk.Refusals, s19Refusal{"POST /sessions/{sid}/prompt with Origin " + other.url, "http", status, s19Code(body)})

	for _, cut := range walk.Cuts {
		t.Logf("%s: before the cut %v, after %v", cut.Client, cut.Before, cut.After)
		if err := s19Contiguous(sid, append(append([]string(nil), cut.Before...), cut.After...)); err != nil || len(cut.Before) == 0 || len(cut.After) == 0 {
			t.Errorf("%s: the ids around the cut are not one contiguous run without repeats (%v): before %v, after %v", cut.Client, err, cut.Before, cut.After)
		}
	}
	for _, r := range walk.Refusals {
		t.Logf("%s (%s): %d %s", r.Request, r.Client, r.Status, r.Code)
		if r.Status != http.StatusForbidden || r.Code != "web/forgery" {
			t.Errorf("%s (%s) answered %d %q, want 403 web/forgery", r.Request, r.Client, r.Status, r.Code)
		}
	}
	if out := os.Getenv(s19WalkOutEnv); out != "" {
		data, _ := json.MarshalIndent(walk, "", "  ")
		if err := os.WriteFile(out, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// s19Contiguous reports whether ids are sid's seqs, each one above the last.
func s19Contiguous(sid string, ids []string) error {
	for i, id := range ids {
		s, n, ok := strings.Cut(id, ":")
		seq, err := strconv.Atoi(n)
		if !ok || err != nil || s != sid {
			return fmt.Errorf("%q is not an event id of %s", id, sid)
		}
		if i > 0 {
			prev, _ := strconv.Atoi(ids[i-1][strings.IndexByte(ids[i-1], ':')+1:])
			if seq != prev+1 {
				return fmt.Errorf("%s follows %s", id, ids[i-1])
			}
		}
	}
	return nil
}

func s19Code(body string) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(body), &p)
	return p.Code
}

func s19Await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if scenario.Poll(ctx, cond) != nil {
		t.Fatalf("no %s within 30s", what)
	}
}

// s19Version is the browser's full version, such as "158.0.8127.37", read from
// the page's high-entropy client hints. It fails t rather than guess: the
// reduced user agent string ("Chrome/158.0.0.0") would pass for a full version
// with zeroed parts, so it is never used, and the report records no version
// that is wrong.
func s19Version(t *testing.T, b *scenario.Browser) string {
	t.Helper()
	v, err := scenario.Eval[string](b, `navigator.userAgentData.getHighEntropyValues(['fullVersionList']).then((d) => (d.fullVersionList.find((x) => /Chrom/.test(x.brand)) || {}).version || '')`)
	if err != nil || !s19FullVersion.MatchString(v) {
		t.Fatalf("reading Chromium's full version from the page: %q %v", v, err)
	}
	return v
}

// s19FullVersion is a full four-part version whose build is not the reduced
// user agent's zero.
var s19FullVersion = regexp.MustCompile(`^\d+\.\d+\.[1-9]\d*\.\d+$`)

// s19JSON posts form to path and decodes the 2xx JSON answer into out.
func s19JSON(t *testing.T, c *storageClient, path string, form url.Values, out any) {
	t.Helper()
	code, body := c.send(http.MethodPost, path, form, "application/json")
	if code/100 != 2 {
		t.Fatalf("POST %s answered %d: %s", path, code, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("POST %s: %v: %s", path, err, body)
	}
}

// s19Foreign posts a prompt to path with the session cookie and the form token
// but origin as its Origin.
func s19Foreign(t *testing.T, c *storageClient, path, origin string) (int, string) {
	t.Helper()
	form := url.Values{"text": {"forged"}, "requestId": {"s19-foreign"}}
	req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.origin+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("X-DSH-Token", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatalf("POST %s with a foreign Origin: %v", path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

// s19Stream is one open event stream, its events (name, id) as they arrive.
type s19Stream struct {
	resp   *http.Response
	events chan [2]string
}

func (s *s19Stream) close() { s.resp.Body.Close() }

// s19Follow opens the event stream at path with the client's cookie and, when
// lastID is set, Last-Event-ID.
func s19Follow(t *testing.T, c *storageClient, path, lastID string) *s19Stream {
	t.Helper()
	req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, c.origin+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := (&http.Client{Jar: c.http.Jar}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	s := &s19Stream{resp: resp, events: make(chan [2]string, 256)}
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		resp.Body.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the event stream reader was not released")
		}
	})
	go func() {
		defer close(done)
		defer close(s.events)
		sc := bufio.NewScanner(resp.Body)
		var name, id string
		for sc.Scan() {
			switch l := sc.Text(); {
			case l == "":
				if name != "" {
					select {
					case s.events <- [2]string{name, id}:
					case <-stop:
						return
					}
				}
				name, id = "", ""
			case strings.HasPrefix(l, "event: "):
				name = strings.TrimPrefix(l, "event: ")
			case strings.HasPrefix(l, "id: "):
				id = strings.TrimPrefix(l, "id: ")
			}
		}
	}()
	return s
}

// ids reads session event ids until a second passes without one after the
// first; none within 30 seconds fails the walk.
func (s *s19Stream) ids(t *testing.T) []string {
	t.Helper()
	var out []string
	for {
		wait := 30 * time.Second
		if len(out) > 0 {
			wait = time.Second
		}
		select {
		case ev, ok := <-s.events:
			if !ok {
				return out
			}
			if ev[0] == "session" {
				out = append(out, ev[1])
			}
		case <-time.After(wait):
			if len(out) == 0 {
				t.Fatalf("no session event within %s", wait)
			}
			return out
		}
	}
}
