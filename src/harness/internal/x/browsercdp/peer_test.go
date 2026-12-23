package browsercdp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// These are the protocol tests of DH-T-XCUA-5: the provider against a scripted
// DevTools peer, with no Chrome.

// command is one command the peer received.
type command struct {
	ID      int64           `json:"id"`
	Session string          `json:"sessionId"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// peer is the browser's end of a DevTools pipe. A command is answered by
// answers[method], else by an empty result; stall holds a method's answer back,
// and fail answers it with an error.
type peer struct {
	r *os.File

	mu      sync.Mutex
	w       *os.File
	got     []command
	seen    chan struct{} // closed and replaced at each command
	answers map[string]string
	stall   map[string]bool
	held    []command
	fail    map[string]bool
}

const (
	tabID     = "TAB1"
	sessionID = "S1"
)

func newPeer(t *testing.T) (*peer, context.Context, func()) {
	t.Helper()
	hostR, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r, hostW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 200, 100))); err != nil {
		t.Fatal(err)
	}
	shot, _ := json.Marshal(map[string][]byte{"data": img.Bytes()})
	p := &peer{r: r, w: w, seen: make(chan struct{}), stall: map[string]bool{}, fail: map[string]bool{}, answers: map[string]string{
		"Browser.getVersion":        `{"protocolVersion":"1.3","product":"Chrome/999.0","revision":"","userAgent":"","jsVersion":""}`,
		"Target.getTargets":         `{"targetInfos":[]}`,
		"Target.createTarget":       `{"targetId":"` + tabID + `"}`,
		"Target.attachToTarget":     `{"sessionId":"` + sessionID + `"}`,
		"Target.closeTarget":        `{"success":true}`,
		"Runtime.evaluate":          `{"result":{"type":"string","value":"complete"}}`,
		"Page.getNavigationHistory": `{"currentIndex":0,"entries":[{"id":1,"url":"http://a.example/","userTypedURL":"","title":"A","transitionType":"typed"}]}`,
		"DOM.getDocument":           `{"root":{"nodeId":1,"backendNodeId":1,"nodeType":9,"nodeName":"#document","localName":"","nodeValue":"","children":[{"nodeId":2,"backendNodeId":7,"nodeType":1,"nodeName":"INPUT","localName":"input","nodeValue":"","attributes":["type","password"]}]}}`,
		"Accessibility.getFullAXTree": `{"nodes":[
			{"nodeId":"1","ignored":false,"role":{"type":"role","value":"RootWebArea"},"name":{"type":"computedString","value":"A"},"childIds":["2","3","4"],"backendDOMNodeId":1},
			{"nodeId":"2","parentId":"1","ignored":false,"role":{"type":"role","value":"button"},"name":{"type":"computedString","value":"Go"},"backendDOMNodeId":5},
			{"nodeId":"3","parentId":"1","ignored":false,"role":{"type":"role","value":"textbox"},"name":{"type":"computedString","value":"Secret"},"value":{"type":"string","value":"hunter2"},"backendDOMNodeId":7},
			{"nodeId":"4","parentId":"1","ignored":false,"role":{"type":"role","value":"link"},"name":{"type":"computedString","value":"More"},"backendDOMNodeId":9}]}`,
		"Page.getLayoutMetrics":  `{"cssVisualViewport":{"offsetX":0,"offsetY":0,"pageX":0,"pageY":0,"clientWidth":100,"clientHeight":50,"scale":1,"zoom":1},"cssContentSize":{"x":0,"y":0,"width":100,"height":50}}`,
		"Page.captureScreenshot": string(shot),
		"Page.getFrameTree":      `{"frameTree":{"frame":{"id":"` + tabID + `","loaderId":"L0","url":"about:blank","domainAndRegistry":"","securityOrigin":"","mimeType":"text/html","secureContextType":"Secure","crossOriginIsolatedContextType":"Isolated","gatedAPIFeatures":[]}}}`,
		"Page.navigate":          `{"frameId":"` + tabID + `","loaderId":"L1"}`,
		"DOM.getContentQuads":    `{"quads":[[10,10,30,10,30,20,10,20]]}`,
		"DOM.describeNode":       `{"node":{"nodeId":0,"backendNodeId":5,"nodeType":1,"nodeName":"INPUT","localName":"input","nodeValue":"","attributes":["type","text"]}}`,
	}}
	go p.serve()
	alloc, stop := chromedp.NewAllocatorContext(context.Background(), pipeOf{hostR, hostW})
	t.Cleanup(func() { r.Close(); w.Close(); hostR.Close(); hostW.Close() })
	return p, alloc, stop
}

// pipeOf is an allocator over a pipe that is there already.
type pipeOf struct{ r, w *os.File }

func (a pipeOf) Allocate(ctx context.Context, opts ...chromedp.BrowserOption) (*chromedp.Browser, error) {
	return chromedp.NewBrowserTransport(ctx, chromedp.NewPipeConn(a.r, a.w), opts...)
}

func (pipeOf) Wait() {}

func (p *peer) serve() {
	in := bufio.NewReader(p.r)
	for {
		b, err := in.ReadBytes(0)
		if err != nil {
			return
		}
		var c command
		if json.Unmarshal(bytes.TrimSuffix(b, []byte{0}), &c) != nil {
			continue
		}
		p.mu.Lock()
		p.got = append(p.got, c)
		if p.stall[c.Method] {
			p.held = append(p.held, c)
		} else {
			p.answer(c)
		}
		close(p.seen)
		p.seen = make(chan struct{})
		p.mu.Unlock()
	}
}

// answer sends c's answer; mu is held.
func (p *peer) answer(c command) {
	m := map[string]any{"id": c.ID, "result": json.RawMessage(`{}`)}
	if a, ok := p.answers[c.Method]; ok {
		m["result"] = json.RawMessage(a)
	}
	if p.fail[c.Method] {
		delete(m, "result")
		m["error"] = map[string]any{"code": -32000, "message": "the peer refuses " + c.Method}
	}
	if c.Session != "" {
		m["sessionId"] = c.Session
	}
	p.write(m)
}

func (p *peer) write(m any) {
	b, _ := json.Marshal(m)
	_, _ = p.w.Write(append(b, 0))
}

// event sends an event of a session, or of the browser with "".
func (p *peer) event(session, method, params string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := map[string]any{"method": method, "params": json.RawMessage(params)}
	if session != "" {
		m["sessionId"] = session
	}
	p.write(m)
}

func (p *peer) set(m map[string]bool, method string, on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m[method] = on
}

// release answers what was held back.
func (p *peer) release(method string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stall[method] = false
	for _, c := range p.held {
		if c.Method == method {
			p.answer(c)
		}
	}
	p.held = slices.DeleteFunc(p.held, func(c command) bool { return c.Method == method })
}

// await is the nth command of method whose parameters hold part, once it came.
func (p *peer) await(t *testing.T, method, part string, n int) command {
	t.Helper()
	end := time.After(10 * time.Second)
	for {
		p.mu.Lock()
		found, seen := 0, p.seen
		for _, c := range p.got {
			if c.Method == method && strings.Contains(string(c.Params), part) {
				if found++; found == n {
					p.mu.Unlock()
					return c
				}
			}
		}
		p.mu.Unlock()
		select {
		case <-seen:
		case <-end:
			t.Fatalf("the peer got %d of %s with %q, want %d", found, method, part, n)
		}
	}
}

// since are the methods received after the first n commands.
func (p *peer) since(n int) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, c := range p.got[n:] {
		out = append(out, c.Method)
	}
	return out
}

func allow(context.Context, browser.DocumentRequest) error { return nil }

var quick = Config{StartTimeout: 5 * time.Second, CallTimeout: 5 * time.Second}

func attached(t *testing.T, cfg Config, guard browser.NavigationGuard) (*session, *peer) {
	t.Helper()
	p, alloc, end := newPeer(t)
	s, err := connect(t.Context(), cfg, browser.OpenRequest{Mode: browser.ModeAttach, Guard: guard}, alloc, end)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.end)
	return s, p
}

// Each method sends its protocol commands, in order.
func TestMethodsSendTheirCommands(t *testing.T) {
	s, p := attached(t, quick, allow)
	if s.Version() != "Chrome/999.0" {
		t.Errorf("version %q", s.Version())
	}
	p.await(t, "Fetch.enable", `"resourceType":"Document"`, 1)
	p.await(t, "Browser.setDownloadBehavior", `"deny"`, 1)
	sn, err := s.Snapshot(t.Context(), "", browser.SnapshotOptions{MaxNodes: 10})
	if err != nil {
		t.Fatal(err)
	}
	button := browser.Target{Ref: sn.Refs[0]}
	mouse := []string{"DOM.scrollIntoViewIfNeeded", "DOM.getContentQuads", "Input.dispatchMouseEvent", "Input.dispatchMouseEvent", "Input.dispatchMouseEvent"}
	for _, c := range []struct {
		name string
		do   func(ctx context.Context) error
		want []string
	}{
		{"page", func(ctx context.Context) error { _, err := s.Page(ctx, ""); return err }, []string{"Page.getNavigationHistory", "DOM.getDocument"}},
		{"navigate", func(ctx context.Context) error { _, err := s.Navigate(ctx, "", "http://a.example/"); return err }, []string{"Page.navigate", "Page.getNavigationHistory", "DOM.getDocument"}},
		{"click", func(ctx context.Context) error { return s.Click(ctx, "", button) }, mouse},
		{"type and submit", func(ctx context.Context) error { return s.Type(ctx, "", button, "x", true) },
			[]string{"DOM.describeNode", "DOM.focus", "Input.dispatchKeyEvent", "Input.insertText", "Input.dispatchKeyEvent", "Input.dispatchKeyEvent"}},
		{"scroll", func(ctx context.Context) error { return s.Scroll(ctx, "", browser.Target{}, 0, 100) }, []string{"Page.getLayoutMetrics", "Input.dispatchMouseEvent"}},
		{"tabs", func(ctx context.Context) error {
			_, err := s.Tabs(ctx, browser.TabOp{Action: browser.TabList})
			return err
		}, []string{"Target.getTargets"}},
	} {
		before := len(p.since(0))
		if err := c.do(t.Context()); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := p.since(before); !slices.Equal(got, c.want) {
			t.Errorf("%s sent %q, want %q", c.name, got, c.want)
		}
	}
	img, err := s.Screenshot(t.Context(), "", browser.ShotOptions{})
	if err != nil || img.MIME != "image/png" || img.Width != 200 || img.Height != 100 {
		t.Fatalf("screenshot %s %dx%d, %v", img.MIME, img.Width, img.Height, err)
	}
	// A point of the image, which has two pixels to the page's one.
	if err := s.Click(t.Context(), "", browser.Target{X: 60, Y: 40}); err != nil {
		t.Fatal(err)
	}
	p.await(t, "Input.dispatchMouseEvent", `"mousePressed","x":30,"y":20`, 1)
}

// A snapshot stops at its bound and says so; a password's value is never in it.
func TestSnapshotIsBounded(t *testing.T) {
	s, _ := attached(t, quick, allow)
	whole, err := s.Snapshot(t.Context(), "", browser.SnapshotOptions{MaxNodes: 4})
	if err != nil {
		t.Fatal(err)
	}
	if whole.Truncated || len(whole.Refs) != 3 || !whole.Page.HasCredentialField || !slices.Equal(whole.Credential, whole.Refs[1:2]) {
		t.Errorf("whole: %+v", whole)
	}
	if strings.Contains(whole.Text, "hunter2") {
		t.Errorf("the snapshot holds the password:\n%s", whole.Text)
	}
	cut, err := s.Snapshot(t.Context(), "", browser.SnapshotOptions{MaxNodes: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !cut.Truncated || strings.Count(cut.Text, "\n") != 2 || len(cut.Refs) != 1 || strings.Contains(cut.Text, "Secret") {
		t.Errorf("cut: %+v", cut)
	}
}

// Every paused document request, a redirect too, is asked about; a refusal
// fails the request and the call.
func TestPausedRequestsReachTheGuard(t *testing.T) {
	asked := make(chan string, 10)
	s, p := attached(t, quick, func(_ context.Context, r browser.DocumentRequest) error {
		asked <- r.URL
		if strings.Contains(r.URL, "metadata") {
			return herr.New(browser.ReasonNavigationRefused, "no")
		}
		return nil
	})
	p.set(p.stall, "Page.navigate", true)
	done := make(chan error, 1)
	go func() { _, err := s.Navigate(t.Context(), "", "http://a.example/go"); done <- err }()
	p.await(t, "Page.navigate", "a.example/go", 1)
	paused := func(id, url, redirected string) string {
		return `{"requestId":"` + id + `","request":{"url":"` + url + `","method":"GET","headers":{},"initialPriority":"High","referrerPolicy":"no-referrer"},"frameId":"` + tabID + `","resourceType":"Document"` + redirected + `}`
	}
	p.event("", "Fetch.requestPaused", paused("R1", "http://a.example/go", ""))
	p.await(t, "Fetch.continueRequest", `"R1"`, 1)
	p.event("", "Fetch.requestPaused", paused("R2", "http://metadata.example/", `,"redirectedRequestId":"R1"`))
	p.await(t, "Fetch.failRequest", `"R2"`, 1)
	p.release("Page.navigate")
	if err := <-done; herr.Kind(err) != browser.ReasonNavigationRefused {
		t.Fatalf("navigate: %v, want %s", err, browser.ReasonNavigationRefused)
	}
	close(asked)
	var urls []string
	for u := range asked {
		urls = append(urls, u)
	}
	// The model's own URL is asked about before the request too.
	if want := []string{"http://a.example/go", "http://a.example/go", "http://metadata.example/"}; !slices.Equal(urls, want) {
		t.Errorf("asked %q, want %q", urls, want)
	}
}

func TestDownloadFailsTheCall(t *testing.T) {
	s, p := attached(t, quick, allow)
	p.set(p.stall, "Input.dispatchKeyEvent", true)
	done := make(chan error, 1)
	go func() { done <- s.PressKey(t.Context(), "", "Enter") }()
	p.await(t, "Input.dispatchKeyEvent", "", 1)
	p.event("", "Browser.downloadWillBegin", `{"frameId":"`+tabID+`","guid":"g","url":"http://a.example/f.zip","suggestedFilename":"f.zip"}`)
	p.release("Input.dispatchKeyEvent")
	if err := <-done; herr.Kind(err) != browser.ReasonDownloadRefused {
		t.Fatalf("press: %v, want %s", err, browser.ReasonDownloadRefused)
	}
}

// A slow answer that turns out to be a download: the page has stopped loading
// by the time the browser says so.
func TestLateDownloadFailsTheCall(t *testing.T) {
	s, p := attached(t, quick, allow)
	p.set(p.stall, "Input.dispatchKeyEvent", true)
	done := make(chan error, 1)
	go func() { done <- s.PressKey(t.Context(), "", "Enter") }()
	p.await(t, "Input.dispatchKeyEvent", "", 1)
	p.event("", "Fetch.requestPaused", `{"requestId":"R1","request":{"url":"http://a.example/f.zip","method":"GET","headers":{},"initialPriority":"High","referrerPolicy":"no-referrer"},"frameId":"`+tabID+`","resourceType":"Document"}`)
	p.await(t, "Fetch.continueRequest", `"R1"`, 1)
	p.release("Input.dispatchKeyEvent")
	time.Sleep(2 * quiet)
	p.event(sessionID, "Page.frameStoppedLoading", `{"frameId":"`+tabID+`"}`)
	time.Sleep(3 * quiet)
	p.event("", "Browser.downloadWillBegin", `{"frameId":"`+tabID+`","guid":"g","url":"http://a.example/f.zip","suggestedFilename":"f.zip"}`)
	if err := <-done; herr.Kind(err) != browser.ReasonDownloadRefused {
		t.Fatalf("press: %v, want %s", err, browser.ReasonDownloadRefused)
	}
}

func TestCommandErrorFailsTheCall(t *testing.T) {
	s, p := attached(t, quick, allow)
	p.set(p.fail, "Page.getNavigationHistory", true)
	if _, err := s.Page(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "the peer refuses Page.getNavigationHistory") {
		t.Fatalf("page: %v", err)
	}
	p.set(p.fail, "Page.getNavigationHistory", false)
	if _, err := s.Page(t.Context(), ""); err != nil {
		t.Fatalf("the session is unusable after a command failed: %v", err)
	}
}

// A browser that stops answering holds no call past callTimeout, nor past its
// caller, and the tab outlives both.
func TestStalledPeerEndsTheCall(t *testing.T) {
	calls := map[string]func(ctx context.Context, s *session) error{
		"Target.getTargets":         func(ctx context.Context, s *session) error { _, err := s.Tabs(ctx, browser.TabOp{}); return err },
		"Page.getNavigationHistory": func(ctx context.Context, s *session) error { _, err := s.Page(ctx, ""); return err },
		"Target.createTarget": func(ctx context.Context, s *session) error {
			_, err := s.Tabs(ctx, browser.TabOp{Action: browser.TabNew})
			return err
		},
	}
	for method, call := range calls {
		t.Run(method, func(t *testing.T) {
			s, p := attached(t, Config{StartTimeout: 5 * time.Second, CallTimeout: 300 * time.Millisecond}, allow)
			p.set(p.stall, method, true)
			if err := call(t.Context(), s); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("past callTimeout: %v", err)
			}
			s.cfg.CallTimeout = time.Minute
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- call(ctx, s) }()
			p.await(t, method, "", len(slices.DeleteFunc(p.since(0), func(m string) bool { return m != method }))+1)
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("cancelled: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the call outlived its caller")
			}
			p.release(method)
			if _, err := s.Page(t.Context(), ""); err != nil {
				t.Errorf("the tab after it: %v", err)
			}
		})
	}
}

// The look at a tab's readiness, after it is attached, is bounded too.
func TestStalledAttachmentEndsTheCall(t *testing.T) {
	for _, method := range []string{"Target.attachToTarget", "Runtime.evaluate"} {
		t.Run(method, func(t *testing.T) {
			s, p := attached(t, quick, allow)
			s.mu.Lock()
			s.tabs[0].ctx = nil
			s.mu.Unlock()
			p.set(p.stall, method, true)
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			start := time.Now()
			if _, err := s.Page(ctx, ""); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("page: %v", err)
			}
			if took := time.Since(start); took > 3*time.Second {
				t.Errorf("the call took %v", took)
			}
			p.release(method)
			if _, err := s.Page(t.Context(), ""); err != nil {
				t.Errorf("the tab after it: %v", err)
			}
		})
	}
}

// Closing an attached session closes its tab and gives downloads back; a
// failure is reported, and a later Close tries again.
func TestCloseOfAnAttachedBrowser(t *testing.T) {
	for _, method := range []string{"Target.closeTarget", "Browser.setDownloadBehavior"} {
		t.Run(method, func(t *testing.T) {
			s, p := attached(t, quick, allow)
			p.mu.Lock()
			p.fail[method] = true
			p.answers["Target.getTargets"] = `{"targetInfos":[{"targetId":"` + tabID + `","type":"page","title":"","url":"","attached":true,"canAccessOpener":false}]}`
			p.mu.Unlock()
			if err := s.Close(t.Context()); err == nil || !strings.Contains(err.Error(), "the peer refuses "+method) {
				t.Fatalf("close: %v, want the failure of %s", err, method)
			}
			p.set(p.fail, method, false)
			if err := s.Close(t.Context()); err != nil {
				t.Fatalf("the second close: %v", err)
			}
			p.await(t, "Target.closeTarget", tabID, 2)
			p.await(t, "Browser.setDownloadBehavior", `"default"`, 1)
		})
	}
}

// An attach that fails half way undoes what it did, a tab whose answer came
// late included, or says what it could not undo.
func TestFailedAttachRestoresTheBrowser(t *testing.T) {
	try := func(t *testing.T, ctx context.Context, set func(p *peer), then func(p *peer)) (*peer, error) {
		t.Helper()
		p, alloc, end := newPeer(t)
		set(p)
		done := make(chan error, 1)
		go func() {
			_, err := connect(ctx, quick, browser.OpenRequest{Mode: browser.ModeAttach, Guard: allow}, alloc, end)
			done <- err
		}()
		then(p)
		err := <-done
		if err == nil {
			t.Fatal("the session opened")
		}
		return p, err
	}
	t.Run("command", func(t *testing.T) {
		p, err := try(t, t.Context(), func(p *peer) { p.fail["Target.attachToTarget"] = true }, func(*peer) {})
		if !strings.Contains(err.Error(), "attachToTarget") || strings.Contains(err.Error(), "not left as it was") {
			t.Errorf("err %v", err)
		}
		p.await(t, "Target.closeTarget", tabID, 1)
		p.await(t, "Browser.setDownloadBehavior", `"default"`, 1)
	})
	t.Run("late tab", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		p, err := try(t, ctx, func(p *peer) { p.stall["Target.createTarget"] = true }, func(p *peer) {
			p.await(t, "Target.createTarget", "", 1)
			cancel()
			p.release("Target.createTarget")
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
		p.await(t, "Target.closeTarget", tabID, 1)
	})
	t.Run("cleanup fails", func(t *testing.T) {
		_, err := try(t, t.Context(), func(p *peer) {
			p.fail["Target.attachToTarget"], p.fail["Target.closeTarget"], p.fail["Target.getTargets"] = true, true, true
		}, func(*peer) {})
		if !strings.Contains(err.Error(), "its tab "+tabID+" was not closed") {
			t.Errorf("err %v, want the tab it left", err)
		}
	})
}
