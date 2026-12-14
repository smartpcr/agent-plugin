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
	// credentials asks credential of every ref in one call, for a server whose
	// script call takes several elements; the answer's value is a JSON array of
	// booleans in refs' order. Nil when the server takes one element per call
	// (see credentialRefs).
	credentials func(refs []string) call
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
	if d.credentials != nil {
		cs = append(cs, d.credentials(nil))
	}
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
	// urls is each tab's URL as last read, to recognise the tabs in the
	// server's listing, which names them by position only; a tab with none
	// was never read.
	urls map[string]string
	// owed is the tab of an action whose tabs were not read after it, back
	// the active tab a call left unselected, both cut off by the call's end;
	// the next call catches up on them (refresh).
	owed, back string
	closed     bool
	lost       bool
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
	return res, toolErr{fmt.Errorf("%s %s: %s", s.p.r.name, c.tool, msg)}
}

// toolErr is a call the server answered with an error: the server refused it,
// the browser and the guard did not.
type toolErr struct{ error }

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
	return s.run(ctx, tab, false, f)
}

// acting is on for a call that may change tab's page (an input): it reads the
// server's tabs again afterwards, with tab as the one the call acted on, so
// its new URL keeps its ID.
func (s *session) acting(ctx context.Context, tab string, f func(id string) error) error {
	return s.run(ctx, tab, true, f)
}

// run is on and acting. What follows f, selecting the active tab again and,
// for an action, reading the tabs, runs within ctx, never past its end: a call
// cut off at its deadline (a wait) returns then. What ctx did not leave time
// for is owed, and the next call does it first (refresh).
func (s *session) run(ctx context.Context, tab string, acts bool, f func(id string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lost {
		return s.lostErr()
	}
	if err := s.refresh(ctx); err != nil {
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
	}
	err := f(tab)
	if s.lost || s.closed {
		return err
	}
	if tab != s.active && slices.Contains(s.tabs, s.active) {
		s.back = s.active
		if ctx.Err() == nil {
			if _, serr := s.do(ctx, s.d.selectTab(slices.Index(s.tabs, s.active))); serr == nil {
				s.back = ""
			}
		}
	}
	if acts {
		s.owed = tab
		// A refusal the listing's own call meets is the action's, already taken.
		if ctx.Err() == nil && s.sync(ctx, tab) == nil {
			s.owed = ""
		}
	}
	return err
}

// refresh reads the server's tabs, as the action owed (see run) if one is,
// then selects again the active tab a cut-off call left unselected.
func (s *session) refresh(ctx context.Context) error {
	if err := s.sync(ctx, s.owed); err != nil {
		return err
	}
	s.owed = ""
	back := s.back
	s.back = ""
	if j := slices.Index(s.tabs, back); j >= 0 && back != s.active {
		if _, err := s.do(ctx, s.d.selectTab(j)); err != nil {
			s.back = back
			return err
		}
		s.active = back
	}
	return nil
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
	var fields []string
	for _, n := range ps.nodes {
		if n.field && n.ref != "" {
			fields = append(fields, n.ref)
		}
	}
	creds, unchecked, err := s.credentialRefs(ctx, fields)
	if err != nil {
		return browser.Page{}, parsed{}, nil, err
	}
	p.HasCredentialField = len(creds) > 0 || unchecked
	return p, ps, creds, nil
}

// maxCredentialChecks bounds the credential calls of one look on a server that
// takes one element per script call (Playwright MCP): each is a round trip
// bounded by CallTimeout, and a page, a snapshot and a navigation each look.
const maxCredentialChecks = 16

// credentialRefs are the refs among fields that are credential fields now. A
// server that takes several elements per script call answers for all of them
// in one call; when it refuses that call (Chrome DevTools MCP evaluates no
// script over elements of several frames, as a page with a sign-in iframe
// has), or takes one element per call, the first maxCredentialChecks fields
// are asked one by one and unchecked says fields were left unasked. The page
// is then taken to have a credential field (fail closed), and Type still asks
// about the field it types into before typing.
func (s *session) credentialRefs(ctx context.Context, fields []string) (creds []string, unchecked bool, err error) {
	if len(fields) == 0 {
		return nil, false, nil
	}
	if s.d.credentials != nil {
		res, err := s.do(ctx, s.d.credentials(fields))
		if err == nil {
			flags, err := credentialFlags(s.d.value(text(res)), len(fields))
			if err != nil {
				return nil, false, fmt.Errorf("%s credential check: %w", s.p.r.name, err)
			}
			for i, f := range flags {
				if f {
					creds = append(creds, fields[i])
				}
			}
			return creds, false, nil
		}
		if !errors.As(err, new(toolErr)) {
			return nil, false, err
		}
	}
	asked := fields[:min(len(fields), maxCredentialChecks)]
	for _, ref := range asked {
		res, err := s.do(ctx, s.d.credential(ref))
		if err != nil {
			return nil, false, err
		}
		if s.d.value(text(res)) == "true" {
			creds = append(creds, ref)
		}
	}
	return creds, len(asked) < len(fields), nil
}

// credentialFlags reads a batched credential answer for n fields; an answer
// that is not n booleans is an error, never fields taken as plain.
func credentialFlags(v string, n int) ([]bool, error) {
	var flags []bool
	if err := json.Unmarshal([]byte(v), &flags); err != nil {
		if len(v) > 200 {
			v = v[:200] + "..."
		}
		return nil, fmt.Errorf("unreadable answer %q", v)
	}
	if len(flags) != n {
		return nil, fmt.Errorf("answered for %d of %d fields", len(flags), n)
	}
	return flags, nil
}

// seen records the URL tab id was last read at.
func (s *session) seen(id, url string) {
	if s.urls == nil {
		s.urls = map[string]string{}
	}
	s.urls[id] = url
}

// sync reads the server's tabs and reconciles the adapter's IDs with them, own
// being the tab a call just acted on, if any.
func (s *session) sync(ctx context.Context, own string) error {
	res, err := s.do(ctx, s.d.listTabs)
	if err != nil {
		return err
	}
	s.reconcile(s.d.tabs(text(res)), own)
	return nil
}

// reconcile matches the adapter's tab IDs to the server's listing, in which
// the servers name tabs by position only, so a tab is known by its place and
// its last-read URL. The IDs are aligned to the listing in order, an ID
// standing for a listed tab with the same URL, or with any URL when its URL
// was never read (a tab just opened) or it is own, the tab the call that just
// ended acted on (its own navigation changes its URL). The alignment that
// pairs the most, same URLs before any, keeps its IDs when it is the only one:
// an ID left unpaired was closed by the server itself and is unknown, and a
// listed tab left unpaired was opened by it (a popup, the blank tab replacing
// the last one closed) and gets a fresh ID. When two alignments tie, or a tab
// changed its URL with no call of the adapter on it, the URLs cannot tell
// which tab is which, so those tabs get fresh IDs rather than one moving onto
// another page. The server's current tab is the active one. An empty listing
// is unreadable and changes nothing.
func (s *session) reconcile(listed []browser.Tab, own string) {
	if len(listed) == 0 {
		return
	}
	pair := s.align(listed, own)
	tabs := make([]string, len(listed))
	urls := map[string]string{}
	for i, t := range listed {
		if pair != nil && pair[i] != "" {
			tabs[i] = pair[i]
		} else {
			tabs[i] = "t" + strconv.Itoa(s.next)
			s.next++
		}
		urls[tabs[i]] = t.URL
	}
	s.tabs, s.urls = tabs, urls
	if i := slices.IndexFunc(listed, func(t browser.Tab) bool { return t.Active }); i >= 0 {
		s.active = s.tabs[i]
	} else if !slices.Contains(s.tabs, s.active) {
		s.active = s.tabs[0]
	}
}

// align is the ID each listed tab keeps under the only best order-kept pairing
// of s.tabs with listed, "" for none, or nil when the best pairing is not the
// only one. A pair weighs 2 for the same URL, 1 for an ID that may stand for
// any URL (see reconcile).
func (s *session) align(listed []browser.Tab, own string) []string {
	n, m := len(listed), len(s.tabs)
	weight := func(i, j int) int {
		u, ok := s.urls[s.tabs[j]]
		switch {
		case ok && u != "" && u == listed[i].URL:
			return 2
		case !ok || u == "" || s.tabs[j] == own:
			return 1
		}
		return 0
	}
	// best[i][j] is the weight of the best pairing of listed[i:] with s.tabs[j:]
	// and ways[i][j] the number (up to 2) of pairings reaching it, each counted
	// once by its first pair.
	best := make([][]int, n+1)
	ways := make([][]int, n+1)
	for i := range best {
		best[i], ways[i] = make([]int, m+1), make([]int, m+1)
	}
	for i := n; i >= 0; i-- {
		for j := m; j >= 0; j-- {
			best[i][j], ways[i][j] = 0, 1
			for a := i; a < n; a++ {
				for b := j; b < m; b++ {
					w := weight(a, b)
					if w == 0 {
						continue
					}
					switch v := w + best[a+1][b+1]; {
					case v > best[i][j]:
						best[i][j], ways[i][j] = v, ways[a+1][b+1]
					case v == best[i][j]:
						ways[i][j] = min(ways[i][j]+ways[a+1][b+1], 2)
					}
				}
			}
		}
	}
	if ways[0][0] != 1 {
		return nil
	}
	out := make([]string, n)
	for i, j := 0, 0; i < n && j < m; {
		a, b := -1, -1
		for x := i; x < n && a < 0; x++ {
			for y := j; y < m; y++ {
				if w := weight(x, y); w > 0 && w+best[x+1][y+1] == best[i][j] {
					a, b = x, y
					break
				}
			}
		}
		if a < 0 {
			break
		}
		out[a] = s.tabs[b]
		i, j = a+1, b+1
	}
	return out
}

func (s *session) Tabs(ctx context.Context, op browser.TabOp) ([]browser.Tab, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lost {
		return nil, s.lostErr()
	}
	if err := s.refresh(ctx); err != nil {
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
	s.reconcile(listed, "")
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
	err = s.acting(ctx, tab, func(id string) error {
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
	return s.acting(ctx, tab, func(string) error {
		for _, c := range cs {
			if _, err := s.do(ctx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

// refOnly refuses an action whose target has no ref, before any server call:
// the servers address elements by snapshot ref, not by coordinates.
func (s *session) refOnly(ctx context.Context, tab, verb string) error {
	if err := s.on(ctx, tab, func(string) error { return nil }); err != nil {
		return err
	}
	return fmt.Errorf("the %s provider %s an element by its ref only; take a snapshot and use a ref from it", s.p.r.name, verb)
}

func (s *session) Click(ctx context.Context, tab string, t browser.Target) error {
	if t.Ref == "" {
		return s.refOnly(ctx, tab, "clicks")
	}
	return s.input(ctx, tab, s.d.click(t.Ref))
}

// Type asks the server whether the target is a credential field now, just
// before typing: a script can turn it into one after the service's last
// snapshot under the same ref and URL, which the service's checks cannot see.
// A check that fails refuses the typing.
func (s *session) Type(ctx context.Context, tab string, t browser.Target, txt string, submit bool) error {
	if t.Ref == "" {
		return s.refOnly(ctx, tab, "types into")
	}
	return s.acting(ctx, tab, func(string) error {
		res, err := s.do(ctx, s.d.credential(t.Ref))
		if err != nil {
			return err
		}
		if s.d.value(text(res)) == "true" {
			return herr.New(browser.ReasonCredentialField, "typing into a password or one-time-code field is refused; ask the user to sign in by hand in the browser window")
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

// Scroll scrolls the element at t.Ref, or the window when t is empty; a
// coordinate target is refused rather than silently scrolling the window.
func (s *session) Scroll(ctx context.Context, tab string, t browser.Target, dx, dy int) error {
	if t.Ref == "" && (t.X != 0 || t.Y != 0) {
		return s.refOnly(ctx, tab, "scrolls")
	}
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
