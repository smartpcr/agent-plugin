package browsermcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// call is one server tool call.
type call struct {
	tool string
	args map[string]any
}

// dialect maps the browser.Browser methods to one server's tools and reads its
// answers. A nil func or an empty tool is a method the server has no tool for.
type dialect struct {
	navigate   func(url string) call
	snapshot   call
	click      func(ref string) call
	typeText   func(ref, text string, submit bool) []call
	pressKey   func(key string) call
	screenshot func(full bool) call
	listTabs   call
	newTab     call
	selectTab  func(i int) call
	closeTab   func(i int) call
	waitFor    func(c browser.Condition) (call, error)
	scroll     func(ref string, dx, dy int) call
	// credential asks whether ref is a password or one-time-code field; the
	// answer's value is true when it is.
	credential func(ref string) call
	// closeAll closes the server's browser; empty when stopping the server does.
	closeAll call
	// parse reads a snapshot; tabs reads a tab listing, in the server's order.
	parse func(text string) parsed
	tabs  func(text string) []browser.Tab
	// value is a script's result in an evaluate answer.
	value func(text string) string
}

// parsed is a snapshot as the adapter reads it.
type parsed struct {
	url, title string
	nodes      []node
}

// node is one line of a snapshot; field says it is a text field, which may be
// a credential field.
type node struct {
	line, ref string
	field     bool
}

// tools are the tools the adapter maps to, for the start-up check.
func (d dialect) tools() []string {
	cs := []call{d.navigate(""), d.snapshot, d.click(""), d.pressKey(""), d.screenshot(false), d.listTabs, d.newTab,
		d.selectTab(0), d.closeTab(0), d.scroll("", 0, 0), d.credential(""), d.closeAll}
	cs = append(cs, d.typeText("", "", true)...)
	if w, err := d.waitFor(browser.Condition{Text: "x"}); err == nil {
		cs = append(cs, w)
	}
	var names []string
	for _, c := range cs {
		if c.tool != "" && !slices.Contains(names, c.tool) {
			names = append(names, c.tool)
		}
	}
	slices.Sort(names)
	return names
}

// missing are the mapped tools have does not list.
func (d dialect) missing(have []conn.Tool) []string {
	var miss []string
	for _, n := range d.tools() {
		if !slices.ContainsFunc(have, func(t conn.Tool) bool { return t.Name == n }) {
			miss = append(miss, n)
		}
	}
	return miss
}

// session is one session's browser: its server, its proxy and its tabs. The
// adapter names the tabs; the server knows them by position.
type session struct {
	p       *Provider
	d       dialect
	name    string
	px      *proxy
	version string

	mu     sync.Mutex
	tabs   []string
	active string
	next   int
	// urls is each tab's URL as last read, to recognise the tabs that remain
	// when the server closes some itself.
	urls   map[string]string
	closed bool
	lost   bool
	// stopped says the server and the proxy are confirmed stopped; pxClosed,
	// the proxy alone.
	stopped, pxClosed bool
}

var _ browser.Versioned = (*session)(nil)

// Version is the server's version from its handshake, which the seam records
// as the version the session's browser ran under.
func (s *session) Version() string { return s.version }

func (s *session) lostErr() error {
	return herr.New(browser.ReasonLost, "the "+s.p.r.name+" browser was closed or lost; the next call opens a fresh one, without earlier pages or logins")
}

// do makes one tool call. A document request the proxy refused during it
// fails it with the guard's reason, whatever the server answered; a server that
// ended loses the browser.
func (s *session) do(ctx context.Context, c call) (conn.Result, error) {
	if s.closed || s.lost {
		return conn.Result{}, s.lostErr()
	}
	args, err := json.Marshal(c.args)
	if err != nil {
		return conn.Result{}, err
	}
	if c.args == nil {
		args = []byte("{}")
	}
	s.px.reset()
	res, err := s.p.fleet.Call(ctx, s.name, c.tool, args)
	if r := s.px.take(); r != nil {
		return res, r
	}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	switch conn.KindOf(err) {
	case conn.ConnectionClosed, conn.ServerUnavailable, conn.ServerRestarted:
		s.lost = true
		return res, herr.Wrap(browser.ReasonLost, err, "the "+s.p.r.name+" server ended; the next call opens a fresh browser, without earlier pages or logins")
	}
	msg := text(res)
	if msg == "" {
		msg = err.Error()
	}
	return res, fmt.Errorf("%s %s: %s", s.p.r.name, c.tool, msg)
}

func text(r conn.Result) string {
	var b strings.Builder
	for _, bl := range r.Blocks {
		if bl.Type == "text" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(bl.Text)
		}
	}
	return b.String()
}

// on runs f with tab selected on the server ("" is the active tab), selecting
// the active tab again afterwards. It reads the server's tabs first, so a tab
// the server closed itself is unknown rather than standing for another page.
func (s *session) on(ctx context.Context, tab string, f func(id string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lost {
		return s.lostErr()
	}
	if err := s.sync(ctx); err != nil {
		return err
	}
	if tab == "" {
		tab = s.active
	}
	i := slices.Index(s.tabs, tab)
	if i < 0 {
		return herr.Newf(browser.ReasonUnknownTab, "no tab %q", tab)
	}
	if tab != s.active {
		if _, err := s.do(ctx, s.d.selectTab(i)); err != nil {
			return err
		}
		defer func() {
			if j := slices.Index(s.tabs, s.active); j >= 0 && !s.lost {
				_, _ = s.do(context.WithoutCancel(ctx), s.d.selectTab(j))
			}
		}()
	}
	return f(tab)
}

// look snapshots the selected tab and reads its page facts and its credential
// fields. Every text field is asked afresh: a script can turn a field into a
// password field with neither its ref nor the URL changing.
func (s *session) look(ctx context.Context, id string) (browser.Page, parsed, []string, error) {
	res, err := s.do(ctx, s.d.snapshot)
	if err != nil {
		return browser.Page{}, parsed{}, nil, err
	}
	ps := s.d.parse(text(res))
	s.seen(id, ps.url)
	p := browser.Page{Tab: id, URL: ps.url, Title: ps.title}
	p.Origin, _ = tools.WebOrigin(ps.url)
	var creds []string
	for _, n := range ps.nodes {
		if !n.field || n.ref == "" {
			continue
		}
		res, err := s.do(ctx, s.d.credential(n.ref))
		if err != nil {
			return browser.Page{}, parsed{}, nil, err
		}
		if s.d.value(text(res)) == "true" {
			creds = append(creds, n.ref)
		}
	}
	p.HasCredentialField = len(creds) > 0
	return p, ps, creds, nil
}

// seen records the URL tab id was last read at.
func (s *session) seen(id, url string) {
	if s.urls == nil {
		s.urls = map[string]string{}
	}
	s.urls[id] = url
}

// sync reads the server's tabs and reconciles the adapter's IDs with them.
func (s *session) sync(ctx context.Context) error {
	res, err := s.do(ctx, s.d.listTabs)
	if err != nil {
		return err
	}
	s.reconcile(s.d.tabs(text(res)))
	return nil
}

// reconcile matches the adapter's tab IDs to the server's listing, in which
// the servers name tabs by position only. The same number of tabs keeps each
// ID at its position (a tab's own navigation changes its URL); more tabs are
// ones the server opened itself (a popup, the blank tab replacing the last one
// closed), appended with fresh IDs. Fewer tabs are ones the server closed
// itself: the tabs left keep their IDs when their last-read URLs place them in
// exactly one way; otherwise every tab gets a fresh ID, so no ID moves onto
// another page, and an old one is an unknown tab. The server's current tab is
// the active one. An empty listing is unreadable and changes nothing.
func (s *session) reconcile(listed []browser.Tab) {
	if len(listed) == 0 {
		return
	}
	fresh := func() string {
		id := "t" + strconv.Itoa(s.next)
		s.next++
		return id
	}
	switch {
	case len(listed) > len(s.tabs):
		for len(s.tabs) < len(listed) {
			s.tabs = append(s.tabs, fresh())
		}
	case len(listed) < len(s.tabs):
		kept := s.survivors(listed)
		if kept == nil {
			kept = make([]string, len(listed))
			for i := range kept {
				kept[i] = fresh()
			}
		}
		s.tabs = kept
	}
	urls := map[string]string{}
	for i, t := range listed {
		urls[s.tabs[i]] = t.URL
	}
	s.urls = urls
	if i := slices.IndexFunc(listed, func(t browser.Tab) bool { return t.Active }); i >= 0 {
		s.active = s.tabs[i]
	} else if !slices.Contains(s.tabs, s.active) {
		s.active = s.tabs[0]
	}
}

// survivors are the IDs of the tabs in listed when the order-kept matching of
// listed URLs to the last-read URLs of s.tabs is unique, else nil.
func (s *session) survivors(listed []browser.Tab) []string {
	n, m := len(listed), len(s.tabs)
	known := func(j int) string { return s.urls[s.tabs[j]] }
	// ways[i][j] counts (up to 2) the matchings of listed[i:] into s.tabs[j:].
	ways := make([][]int, n+1)
	for i := range ways {
		ways[i] = make([]int, m+1)
	}
	for j := 0; j <= m; j++ {
		ways[n][j] = 1
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			w := ways[i][j+1]
			if known(j) != "" && known(j) == listed[i].URL {
				w += ways[i+1][j+1]
			}
			ways[i][j] = min(w, 2)
		}
	}
	if ways[0][0] != 1 {
		return nil
	}
	out := make([]string, 0, n)
	for i, j := 0, 0; i < n; j++ {
		if known(j) != "" && known(j) == listed[i].URL && ways[i+1][j+1] == 1 {
			out = append(out, s.tabs[j])
			i++
		}
	}
	return out
}

func (s *session) Tabs(ctx context.Context, op browser.TabOp) ([]browser.Tab, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lost {
		return nil, s.lostErr()
	}
	if err := s.sync(ctx); err != nil {
		return nil, err
	}
	i := slices.Index(s.tabs, op.Tab)
	if (op.Action == browser.TabSelect || op.Action == browser.TabClose) && i < 0 {
		return nil, herr.Newf(browser.ReasonUnknownTab, "no tab %q", op.Tab)
	}
	switch op.Action {
	case browser.TabNew:
		if _, err := s.do(ctx, s.d.newTab); err != nil {
			return nil, err
		}
		id := "t" + strconv.Itoa(s.next)
		s.next++
		s.tabs, s.active = append(s.tabs, id), id
	case browser.TabSelect:
		if _, err := s.do(ctx, s.d.selectTab(i)); err != nil {
			return nil, err
		}
		s.active = op.Tab
	case browser.TabClose:
		if _, err := s.do(ctx, s.d.closeTab(i)); err != nil {
			return nil, err
		}
		s.tabs = slices.Delete(s.tabs, i, i+1)
		if j := slices.Index(s.tabs, s.active); j < 0 && len(s.tabs) > 0 {
			s.active = s.tabs[0]
			if _, err := s.do(ctx, s.d.selectTab(0)); err != nil {
				return nil, err
			}
		}
	}
	res, err := s.do(ctx, s.d.listTabs)
	if err != nil {
		return nil, err
	}
	listed := s.d.tabs(text(res))
	s.reconcile(listed)
	out := make([]browser.Tab, len(s.tabs))
	for k, id := range s.tabs {
		out[k] = browser.Tab{ID: id, Active: id == s.active}
		if k < len(listed) {
			out[k].URL, out[k].Title = listed[k].URL, listed[k].Title
		}
	}
	return out, nil
}

func (s *session) Page(ctx context.Context, tab string) (p browser.Page, err error) {
	err = s.on(ctx, tab, func(id string) error {
		p, _, _, err = s.look(ctx, id)
		return err
	})
	return p, err
}

// Navigate asks the guard before the server receives the call, then loads url;
// the proxy asks again about every hop.
func (s *session) Navigate(ctx context.Context, tab, url string) (p browser.Page, err error) {
	if err := s.px.check(ctx, browser.DocumentRequest{URL: url}); err != nil {
		return browser.Page{}, err
	}
	err = s.on(ctx, tab, func(id string) error {
		done := s.px.expect(url)
		_, err := s.do(ctx, s.d.navigate(url))
		done()
		if err != nil {
			return err
		}
		p, _, _, err = s.look(ctx, id)
		return err
	})
	return p, err
}

func (s *session) Snapshot(ctx context.Context, tab string, o browser.SnapshotOptions) (sn browser.Snapshot, err error) {
	err = s.on(ctx, tab, func(id string) error {
		p, ps, creds, err := s.look(ctx, id)
		if err != nil {
			return err
		}
		nodes := ps.nodes
		if o.MaxNodes > 0 && len(nodes) > o.MaxNodes {
			nodes, sn.Truncated = nodes[:o.MaxNodes], true
		}
		lines := make([]string, 0, len(nodes))
		for _, n := range nodes {
			lines = append(lines, n.line)
			if n.ref == "" {
				continue
			}
			sn.Refs = append(sn.Refs, n.ref)
			if slices.Contains(creds, n.ref) {
				sn.Credential = append(sn.Credential, n.ref)
			}
		}
		sn.Page, sn.Text = p, strings.Join(lines, "\n")
		if sn.Text == "" {
			sn.Text = p.Title
		}
		return nil
	})
	return sn, err
}

func (s *session) Screenshot(ctx context.Context, tab string, o browser.ShotOptions) (img browser.Image, err error) {
	err = s.on(ctx, tab, func(string) error {
		res, err := s.do(ctx, s.d.screenshot(o.FullPage))
		if err != nil {
			return err
		}
		for _, b := range res.Blocks {
			if b.Type != "image" {
				continue
			}
			data, err := base64.StdEncoding.DecodeString(b.Data)
			if err != nil {
				return fmt.Errorf("%s screenshot: %w", s.p.r.name, err)
			}
			// The attachments package is the one decoder of untrusted images; its
			// admission reads the size the stored image will be reported at.
			a, err := attachments.AdmitImage(ctx, data, attachments.DefaultImageLimits)
			if err != nil {
				return fmt.Errorf("%s screenshot: %w", s.p.r.name, err)
			}
			w, h := a.Width, a.Height
			if a.DownscaledFrom != (image.Point{}) {
				w, h = a.DownscaledFrom.X, a.DownscaledFrom.Y
			}
			img = browser.Image{MIME: http.DetectContentType(data), Data: data, Width: w, Height: h}
			return nil
		}
		return fmt.Errorf("%s screenshot: the server answered with no image", s.p.r.name)
	})
	return img, err
}

// input runs the calls of one input on tab.
func (s *session) input(ctx context.Context, tab string, cs ...call) error {
	return s.on(ctx, tab, func(string) error {
		for _, c := range cs {
			if _, err := s.do(ctx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *session) Click(ctx context.Context, tab string, t browser.Target) error {
	if t.Ref == "" {
		if err := s.on(ctx, tab, func(string) error { return nil }); err != nil {
			return err
		}
		return fmt.Errorf("the %s provider clicks an element by its ref only; take a snapshot and use a ref from it", s.p.r.name)
	}
	return s.input(ctx, tab, s.d.click(t.Ref))
}

// Type asks the server whether the target is a credential field now, just
// before typing: a script can turn it into one after the service's last
// snapshot under the same ref and URL, which the service's checks cannot see.
// A check that fails refuses the typing.
func (s *session) Type(ctx context.Context, tab string, t browser.Target, txt string, submit bool) error {
	return s.on(ctx, tab, func(string) error {
		if t.Ref != "" {
			res, err := s.do(ctx, s.d.credential(t.Ref))
			if err != nil {
				return err
			}
			if s.d.value(text(res)) == "true" {
				return herr.New(browser.ReasonCredentialField, "typing into a password or one-time-code field is refused; ask the user to sign in by hand in the browser window")
			}
		}
		for _, c := range s.d.typeText(t.Ref, txt, submit) {
			if _, err := s.do(ctx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *session) PressKey(ctx context.Context, tab, key string) error {
	return s.input(ctx, tab, s.d.pressKey(key))
}

func (s *session) Scroll(ctx context.Context, tab string, t browser.Target, dx, dy int) error {
	return s.input(ctx, tab, s.d.scroll(t.Ref, dx, dy))
}

// WaitFor waits within c.Timeout, whatever the server's own wait bound: the
// call is cancelled at the deadline and fails naming it.
func (s *session) WaitFor(ctx context.Context, tab string, c browser.Condition) error {
	w, err := s.d.waitFor(c)
	if err != nil {
		return err
	}
	if c.Timeout <= 0 {
		return s.input(ctx, tab, w)
	}
	wctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	err = s.input(wctx, tab, w)
	if err != nil && ctx.Err() == nil && errors.Is(wctx.Err(), context.DeadlineExceeded) {
		what := "appear"
		if c.Gone {
			what = "disappear"
		}
		return fmt.Errorf("the text %q did not %s within %v", c.Text, what, c.Timeout)
	}
	return err
}

// Close closes the browser and stops the session's server and proxy. A stop
// the fleet cannot confirm is returned, and a later Close retries it.
func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && !s.lost && s.d.closeAll.tool != "" {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = s.do(cctx, s.d.closeAll)
		cancel()
	}
	s.closed = true
	return s.stop(ctx)
}

func (s *session) stop(ctx context.Context) error {
	if s.stopped {
		return nil
	}
	var err error
	if _, ok := s.p.fleet.Status(s.name); ok {
		err = s.p.remove(ctx, s.name)
	}
	if !s.pxClosed {
		perr := s.px.close()
		s.pxClosed = perr == nil
		err = errors.Join(err, perr)
	}
	s.stopped = err == nil
	return err
}
