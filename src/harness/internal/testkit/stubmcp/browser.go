package stubmcp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"image"
	"image/png"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
)

// BrowserTools are the tools of the browser recipe (C241), named and shaped as
// Playwright MCP's, so x.browser.mcp's playwright recipe drives the stub as it
// drives the real server.
var BrowserTools = []string{
	"browser_navigate", "browser_snapshot", "browser_click", "browser_type", "browser_press_key",
	"browser_take_screenshot", "browser_tabs", "browser_wait_for", "browser_evaluate", "browser_close",
}

// WaitLimit is how long browser_wait_for waits for text that is not there.
const WaitLimit = 10 * time.Second

// The size of the browser recipe's screenshots.
const (
	ShotWidth  = 64
	ShotHeight = 40
)

// pageState is one tab of the stub browser: a fetched page read for its title,
// links, fields, buttons and first form.
type pageState struct {
	url, title, form string
	// post says the form's method is POST; HTML's default is GET.
	post   bool
	els    []element
	values map[string]string
}

type element struct {
	ref, kind, href, typ, label string
}

// stubBrowser fetches pages over HTTP, through the proxy it was started with,
// and follows redirects as a browser does, each hop through the proxy again.
type stubBrowser struct {
	mu     sync.Mutex
	client *http.Client
	tabs   []*pageState
	cur    int
}

// loopback is what Chrome sends around its proxy by default: localhost and
// loopback addresses.
func loopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func blank() *pageState { return &pageState{url: "about:blank", values: map[string]string{}} }

func addBrowser(srv *conn.Server, o Options) {
	tr := &http.Transport{}
	if o.IgnoreHTTPSErrors {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the stub mirrors --ignore-https-errors
	}
	if o.Proxy != "" {
		if u, err := url.Parse(o.Proxy); err == nil {
			proxyLoopback := slices.Contains(strings.Split(o.ProxyBypass, ","), "<-loopback>")
			tr.Proxy = func(r *http.Request) (*url.URL, error) {
				if !proxyLoopback && loopback(r.URL.Hostname()) {
					return nil, nil
				}
				return u, nil
			}
		}
	}
	b := &stubBrowser{client: &http.Client{Transport: tr, Timeout: 30 * time.Second}, tabs: []*pageState{blank()}}
	var stalled atomic.Bool
	tool := func(name string, h func(ctx context.Context, a browserArgs) (string, error)) {
		srv.AddTool(conn.Tool{Name: name, Description: "Stub browser tool " + name + "."},
			func(ctx context.Context, raw json.RawMessage) (conn.Result, error) {
				if stalled.Load() {
					<-ctx.Done()
					return conn.Result{}, ctx.Err()
				}
				if name == o.StallAfter {
					stalled.Store(true)
				}
				var a browserArgs
				if len(raw) > 0 {
					if err := json.Unmarshal(raw, &a); err != nil {
						return errResult(err.Error()), nil
					}
				}
				b.mu.Lock()
				defer b.mu.Unlock()
				if name == "browser_take_screenshot" {
					return b.screenshot()
				}
				out, err := h(ctx, a)
				if err != nil {
					return errResult(err.Error()), nil
				}
				return conn.Result{Blocks: []conn.Block{{Type: "text", Text: out}}}, nil
			})
	}
	tool("browser_navigate", func(ctx context.Context, a browserArgs) (string, error) {
		return b.load(ctx, http.MethodGet, a.URL, nil, nil)
	})
	tool("browser_snapshot", func(context.Context, browserArgs) (string, error) { return b.snapshot(), nil })
	tool("browser_click", func(ctx context.Context, a browserArgs) (string, error) {
		el, err := b.element(a.Ref)
		if err != nil {
			return "", err
		}
		switch el.kind {
		case "a":
			return b.follow(ctx, el.href)
		case "button":
			return b.submit(ctx)
		}
		return b.snapshot(), nil
	})
	tool("browser_type", func(ctx context.Context, a browserArgs) (string, error) {
		el, err := b.element(a.Ref)
		if err != nil {
			return "", err
		}
		b.tabs[b.cur].values[el.label] = a.Text
		if a.Submit {
			return b.submit(ctx)
		}
		return b.snapshot(), nil
	})
	tool("browser_press_key", func(ctx context.Context, a browserArgs) (string, error) {
		if a.Key == "Enter" && b.tabs[b.cur].form != "" {
			return b.submit(ctx)
		}
		return b.snapshot(), nil
	})
	tool("browser_take_screenshot", nil)
	tool("browser_tabs", func(_ context.Context, a browserArgs) (string, error) {
		switch a.Action {
		case "new":
			b.tabs = append(b.tabs, blank())
			b.cur = len(b.tabs) - 1
		case "select", "close":
			if a.Index < 0 || a.Index >= len(b.tabs) {
				//lint:ignore ST1005 the text of Playwright MCP's own error, which this stub copies (BrowserTools)
				return "", fmt.Errorf("Tab %d not found", a.Index)
			}
			if a.Action == "select" {
				b.cur = a.Index
				break
			}
			b.tabs = append(b.tabs[:a.Index], b.tabs[a.Index+1:]...)
			if len(b.tabs) == 0 {
				b.tabs = []*pageState{blank()}
			}
			b.cur = min(b.cur, len(b.tabs)-1)
		}
		var s strings.Builder
		s.WriteString("### Open tabs\n")
		for i, t := range b.tabs {
			cur := ""
			if i == b.cur {
				cur = " (current)"
			}
			fmt.Fprintf(&s, "- %d:%s [%s] (%s)\n", i, cur, t.title, t.url)
		}
		return s.String(), nil
	})
	tool("browser_wait_for", func(ctx context.Context, a browserArgs) (string, error) {
		met := func() bool {
			p := b.snapshot()
			return (a.Text == "" || strings.Contains(p, a.Text)) && (a.TextGone == "" || !strings.Contains(p, a.TextGone))
		}
		if met() {
			return "Waited", nil
		}
		// Nothing changes a stub page while it waits, so it waits out its own
		// bound, as the real server does, unless the call is cancelled. Other
		// calls (a close) are served meanwhile.
		b.mu.Unlock()
		tm := time.NewTimer(WaitLimit)
		select {
		case <-ctx.Done():
		case <-tm.C:
		}
		tm.Stop()
		b.mu.Lock()
		if met() {
			return "Waited", nil
		}
		//lint:ignore ST1005 the text of Playwright MCP's own error, which this stub copies (BrowserTools)
		return "", fmt.Errorf("Timed out after %v waiting for the text", WaitLimit)
	})
	tool("browser_evaluate", func(_ context.Context, a browserArgs) (string, error) {
		// The stub runs no script: on an element it answers whether the element
		// is a password field, as the credential check asks; elsewhere undefined.
		if a.Ref == "" {
			return "### Result\nundefined", nil
		}
		el, err := b.element(a.Ref)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("### Result\n%t", el.typ == "password"), nil
	})
	tool("browser_close", func(context.Context, browserArgs) (string, error) {
		b.tabs, b.cur = []*pageState{blank()}, 0
		return "Browser closed", nil
	})
}

type browserArgs struct {
	URL      string `json:"url"`
	Ref      string `json:"ref"`
	Element  string `json:"element"`
	Text     string `json:"text"`
	TextGone string `json:"textGone"`
	Submit   bool   `json:"submit"`
	Key      string `json:"key"`
	Action   string `json:"action"`
	Index    int    `json:"index"`
	Function string `json:"function"`
}

func errResult(msg string) conn.Result {
	return conn.Result{IsError: true, Blocks: []conn.Block{{Type: "text", Text: "### Error\n" + msg}}}
}

func (b *stubBrowser) element(ref string) (element, error) {
	for _, el := range b.tabs[b.cur].els {
		if el.ref == ref {
			return el, nil
		}
	}
	//lint:ignore ST1005 the text of Playwright MCP's own error, which this stub copies (BrowserTools)
	return element{}, fmt.Errorf("Ref %s not found in the current page snapshot. Try capturing new snapshot.", ref)
}

func (b *stubBrowser) follow(ctx context.Context, href string) (string, error) {
	base, err := url.Parse(b.tabs[b.cur].url)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(href)
	if err != nil {
		return "", err
	}
	return b.load(ctx, http.MethodGet, base.ResolveReference(ref).String(), nil, base)
}

// submit sends the page's form with what was typed, from the page: a POST
// form in its body, a GET form as the action's query, as a browser does.
func (b *stubBrowser) submit(ctx context.Context) (string, error) {
	p := b.tabs[b.cur]
	if p.form == "" {
		return b.snapshot(), nil
	}
	form := url.Values{}
	for k, v := range p.values {
		form.Set(k, v)
	}
	base, _ := url.Parse(p.url)
	if p.post {
		return b.load(ctx, http.MethodPost, p.form, form, base)
	}
	act, err := url.Parse(p.form)
	if err != nil {
		return "", err
	}
	act.RawQuery = form.Encode()
	return b.load(ctx, http.MethodGet, act.String(), nil, base)
}

func origin(u *url.URL) string { return u.Scheme + "://" + u.Host }

// load fetches target into the current tab. A 204 answer aborts the navigation
// and the tab keeps its page, as a browser does; so does a download. from is
// the page that sent the request, none for a navigation the tool asked for:
// its origin is the Referer (Chrome's default policy across origins) and, for
// a form body, the Origin.
func (b *stubBrowser) load(ctx context.Context, method, target string, form url.Values, from *url.URL) (string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	if from != nil && from.Scheme != "about" {
		req.Header.Set("Referer", origin(from)+"/")
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if from != nil {
			req.Header.Set("Origin", origin(from))
		}
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("net::ERR_FAILED at %s: %v", target, err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent {
		return "", fmt.Errorf("net::ERR_ABORTED at %s", target)
	}
	if d, _, _ := mime.ParseMediaType(res.Header.Get("Content-Disposition")); d == "attachment" {
		return "### Downloads\n- Downloaded " + res.Request.URL.String(), nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	b.tabs[b.cur] = parsePage(res.Request.URL, string(raw))
	return b.snapshot(), nil
}

var (
	titleRe = regexp.MustCompile(`(?is)<title>(.*?)</title>`)
	formRe  = regexp.MustCompile(`(?is)<form\b([^>]*)>`)
	elRe    = regexp.MustCompile(`(?is)<(a|input|button)\b([^>]*)>([^<]*)`)
	attrRe  = regexp.MustCompile(`([\w-]+)="([^"]*)"`)
)

func attrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range attrRe.FindAllStringSubmatch(s, -1) {
		m[strings.ToLower(a[1])] = html.UnescapeString(a[2])
	}
	return m
}

func parsePage(u *url.URL, doc string) *pageState {
	p := &pageState{url: u.String(), values: map[string]string{}}
	if m := titleRe.FindStringSubmatch(doc); m != nil {
		p.title = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	if m := formRe.FindStringSubmatch(doc); m != nil {
		fa := attrs(m[1])
		if act, err := url.Parse(fa["action"]); err == nil {
			p.form = u.ResolveReference(act).String()
		}
		p.post = strings.EqualFold(fa["method"], "post")
	}
	for i, m := range elRe.FindAllStringSubmatch(doc, -1) {
		a := attrs(m[2])
		label := strings.TrimSpace(html.UnescapeString(m[3]))
		if label == "" {
			label = a["name"]
		}
		if label == "" {
			label = a["id"]
		}
		p.els = append(p.els, element{ref: fmt.Sprintf("e%d", i+1), kind: strings.ToLower(m[1]), href: a["href"], typ: a["type"], label: label})
	}
	return p
}

// snapshot renders the current tab as Playwright MCP's page state.
func (b *stubBrowser) snapshot() string {
	p := b.tabs[b.cur]
	var s strings.Builder
	fmt.Fprintf(&s, "### Page state\n- Page URL: %s\n- Page Title: %s\n- Page Snapshot:\n```yaml\n", p.url, p.title)
	if p.title != "" {
		fmt.Fprintf(&s, "- heading %q [level=1]\n", p.title)
	}
	for _, el := range p.els {
		role := map[string]string{"a": "link", "input": "textbox", "button": "button"}[el.kind]
		fmt.Fprintf(&s, "- %s %q [ref=%s]\n", role, el.label, el.ref)
	}
	s.WriteString("```\n")
	return s.String()
}

func (b *stubBrowser) screenshot() (conn.Result, error) {
	img := image.NewGray(image.Rect(0, 0, ShotWidth, ShotHeight))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return errResult(err.Error()), nil
	}
	return conn.Result{Blocks: []conn.Block{{Type: "image", MIMEType: "image/png", Data: base64.StdEncoding.EncodeToString(buf.Bytes())}}}, nil
}
