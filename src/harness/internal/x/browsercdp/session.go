package browsercdp

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	// quiet is how long an action's effects are watched for a request it causes.
	quiet = 200 * time.Millisecond
	// loadWait bounds the wait for a document an action asked for: a page that
	// never finishes loading is still a page.
	loadWait = 10 * time.Second
	// causeWait bounds the wait for the page's own word on why it asked for a
	// document, which comes over another session than the paused request.
	causeWait = 500 * time.Millisecond
	// frameWait bounds one look into a cross-site frame.
	frameWait = 2 * time.Second
	// maxAsks is how many unexplained navigation requests are remembered.
	maxAsks = 32
)

// session is one session's browser. The seam never overlaps its calls; mu
// guards what the browser's events change besides.
type session struct {
	cfg     Config
	guard   browser.NavigationGuard
	attach  bool
	root    context.Context
	end     func()
	stop    func(context.Context) error
	lost    <-chan struct{}
	version string

	mu     sync.Mutex
	tabs   []*tab
	frames map[target.ID]context.Context // cross-site iframes, nil until looked into
	active target.ID
	minted int
	// asks are what the tabs' pages said they ask for, until a request takes it.
	asks []ask
	// strays are an attached browser's new tabs that name no opener.
	strays map[target.ID]bool
	// refused and download are what the current call's requests came to.
	refused  error
	download string
	moved    time.Time // the last document request
	closed   bool
}

// ask is a page's own report of a document it asks for: in its tab, or in a new
// window.
type ask struct {
	from   *tab
	url    string
	window bool
	form   bool
}

// tab is one page of the browser.
type tab struct {
	id target.ID
	// own says the session opened it, not a page.
	own    bool
	opener target.ID
	url    string
	// ctx is the tab's DevTools session, nil until attached; attaching is held
	// while it is made.
	ctx       context.Context
	attaching sync.Mutex
	loading   bool
	// model is the URL the model asked for, until its request is seen; asked
	// says the request chain now under way is the model's.
	model string
	asked bool
	last  *snapshot
	shot  shot
}

var (
	_ browser.Browser   = (*session)(nil)
	_ browser.Versioned = (*session)(nil)
)

// connect opens a session over alloc, ended by end. On an error it has ended.
func connect(ctx context.Context, cfg Config, req browser.OpenRequest, alloc context.Context, end func()) (*session, error) {
	root, cancel := chromedp.NewContext(alloc)
	s := &session{cfg: cfg, guard: req.Guard, attach: req.Mode == browser.ModeAttach, root: root, frames: map[target.ID]context.Context{}, strays: map[target.ID]bool{},
		end: func() { cancel(); end() }, stop: func(context.Context) error { return nil }}
	done := make(chan error, 1)
	go func() { done <- s.open() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		s.end()
		return nil, err
	}
	return s, nil
}

// open installs the guard and the download refusal before the first tab.
func (s *session) open() error {
	v, err := version(s.root)
	if err != nil {
		return err
	}
	s.version = v
	s.lost = chromedp.FromContext(s.root).Browser.LostConnection
	if err := chromedp.ListenBrowser(s.root, s.onBrowser); err != nil {
		return err
	}
	document := []*fetch.RequestPattern{{URLPattern: "*", ResourceType: network.ResourceTypeDocument}}
	if _, err := chromedp.CallBrowser(s.root, fetch.Enable, fetch.EnableParams{Patterns: document}); err != nil {
		return err
	}
	if _, err := chromedp.CallBrowser(s.root, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{
		Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDeny, EventsEnabled: new(true)}); err != nil {
		return err
	}
	if _, err := chromedp.CallBrowser(s.root, target.SetDiscoverTargets, target.SetDiscoverTargetsParams{Discover: true}); err != nil {
		return err
	}
	if !s.attach {
		infos, err := chromedp.Targets(s.root)
		if err != nil {
			return err
		}
		for _, i := range infos {
			if i.Type == "page" {
				s.ownTab(i.TargetID, i.URL)
			}
		}
	}
	if len(s.pages()) == 0 {
		if _, err := s.newTab(s.root); err != nil {
			return err
		}
	}
	t := s.pages()[0]
	s.mu.Lock()
	s.active = t.id
	s.mu.Unlock()
	_, err = s.attachTab(t)
	return err
}

// Version is the browser's product and version.
func (s *session) Version() string { return s.version }

func (s *session) pages() []*tab {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tabs)
}

// addTab records a page once.
func (s *session) addTab(id, opener target.ID, url string) *tab {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.find(id); t != nil {
		return t
	}
	t := &tab{id: id, opener: opener, url: url}
	s.tabs = append(s.tabs, t)
	return t
}

// find is the tab id, or nil; mu is held.
func (s *session) find(id target.ID) *tab {
	if i := slices.IndexFunc(s.tabs, func(t *tab) bool { return t.id == id }); i >= 0 {
		return s.tabs[i]
	}
	return nil
}

func (s *session) newTab(ctx context.Context) (*tab, error) {
	r, err := chromedp.CallBrowser(ctx, target.CreateTarget, target.CreateTargetParams{URL: "about:blank"})
	if err != nil {
		return nil, err
	}
	return s.ownTab(r.TargetID, "about:blank"), nil
}

func (s *session) ownTab(id target.ID, url string) *tab {
	t := s.addTab(id, "", url)
	s.mu.Lock()
	defer s.mu.Unlock()
	t.own = true
	delete(s.strays, id)
	return t
}

// attachTab opens the tab's DevTools session, once.
func (s *session) attachTab(t *tab) (context.Context, error) {
	t.attaching.Lock()
	defer t.attaching.Unlock()
	if t.ctx != nil {
		return t.ctx, nil
	}
	ctx, err := s.listen(t.id, s.cfg.CallTimeout, func(ev any) { s.onTab(t, ev) })
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	t.ctx = ctx
	s.mu.Unlock()
	// A document that finished before the session was there says so only now.
	var state string
	if err := evaluate(ctx, "document.readyState", &state); err == nil && state == "complete" {
		s.mu.Lock()
		t.loading = false
		s.mu.Unlock()
	}
	return ctx, nil
}

// listen attaches to a target. The session lives as long as the context of the
// call that made it, so the call itself has no deadline: a timer ends it.
func (s *session) listen(id target.ID, limit time.Duration, fn func(ev any)) (context.Context, error) {
	ctx, cancel := chromedp.NewContext(s.root, chromedp.WithTargetID(id))
	timer := time.AfterFunc(limit, cancel)
	err := chromedp.Listen(ctx, fn)
	if !timer.Stop() && err == nil {
		err = context.DeadlineExceeded
	}
	if err != nil {
		cancel()
		return nil, err
	}
	return ctx, nil
}

// onBrowser follows the browser's own events. It runs in the order the browser
// sent them, so it only records and hands commands to other goroutines.
func (s *session) onBrowser(ev any) {
	switch e := ev.(type) {
	case *target.EventTargetCreated:
		s.created(e.TargetInfo)
	case *target.EventTargetInfoChanged:
		s.mu.Lock()
		if t := s.find(e.TargetInfo.TargetID); t != nil {
			t.url = e.TargetInfo.URL
		}
		s.mu.Unlock()
	case *target.EventTargetDestroyed:
		s.mu.Lock()
		s.tabs = slices.DeleteFunc(s.tabs, func(t *tab) bool { return t.id == e.TargetID })
		delete(s.frames, e.TargetID)
		delete(s.strays, e.TargetID)
		s.mu.Unlock()
	case *cdpbrowser.EventDownloadWillBegin:
		s.mu.Lock()
		if !s.attach || s.find(target.ID(e.FrameID)) != nil {
			s.download = e.URL
		}
		if t := s.find(target.ID(e.FrameID)); t != nil {
			t.loading = false
		}
		s.mu.Unlock()
	case *fetch.EventRequestPaused:
		s.paused(e)
	}
}

func (s *session) created(i *target.Info) {
	switch i.Type {
	case "iframe":
		s.mu.Lock()
		if _, ok := s.frames[i.TargetID]; !ok {
			s.frames[i.TargetID] = nil
		}
		s.mu.Unlock()
	case "page":
		s.mu.Lock()
		ours := !s.attach || s.find(i.OpenerID) != nil
		if !ours && s.find(i.TargetID) == nil {
			s.strays[i.TargetID] = true
		}
		s.mu.Unlock()
		if ours {
			t := s.addTab(i.TargetID, i.OpenerID, i.URL)
			go s.attachTab(t)
		}
	}
}

// paused decides one paused document request. A request of a frame that is not
// a tab's top one is held to the address rules alone, and does not fail the
// call; the user's own tabs of an attached browser are left alone.
func (s *session) paused(e *fetch.EventRequestPaused) {
	id := target.ID(e.FrameID)
	s.mu.Lock()
	t := s.find(id)
	if t != nil {
		if e.RedirectedRequestID == "" {
			t.asked = t.model != "" && sameURL(t.model, e.Request.URL)
			t.model = ""
		}
		t.loading, s.moved = true, time.Now()
	}
	stray := s.strays[id]
	delete(s.strays, id)
	s.mu.Unlock()
	go func() {
		var why *ask
		if stray {
			if why = s.cause(nil, e.Request.URL); why != nil {
				t = s.addTab(id, why.from.id, "")
				s.mu.Lock()
				t.loading, s.moved = true, time.Now()
				s.mu.Unlock()
				go s.attachTab(t)
			}
		}
		var err error
		switch {
		case t != nil:
			err = s.guard(s.root, s.request(t, e, why))
		case !s.attach && strings.HasPrefix(e.Request.URL, "http"):
			err = s.guard(s.root, browser.DocumentRequest{URL: e.Request.URL})
		}
		if err == nil {
			_, _ = chromedp.CallBrowser(s.root, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
			return
		}
		// Aborted, unlike a block, leaves the tab on the page it shows.
		_, _ = chromedp.CallBrowser(s.root, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonAborted})
		if t != nil {
			s.mu.Lock()
			s.refused, t.loading = err, false
			s.mu.Unlock()
		}
	}()
}

// request describes a tab's paused document request to the guard. why is what
// is known of its cause already. A page's new window belongs to the page that
// opened it: the one that said so, the target's opener, or the tab being acted
// on. A GET to another origin counts as a form unless its page said otherwise,
// so the submission rule applies to one nothing explains (a cross-site frame's).
func (s *session) request(t *tab, e *fetch.EventRequestPaused, why *ask) browser.DocumentRequest {
	r := browser.DocumentRequest{URL: e.Request.URL}
	s.mu.Lock()
	src, asked := t.url, t.asked
	popup := !t.own && (src == "" || src == "about:blank")
	s.mu.Unlock()
	if asked {
		return r
	}
	first := e.RedirectedRequestID == ""
	if popup {
		if why == nil && first {
			why = s.cause(nil, r.URL)
		}
		s.mu.Lock()
		switch from := s.find(t.opener); {
		case why != nil:
			src, t.opener = why.from.url, why.from.id
		case from != nil:
			src = from.url
		default:
			if from = s.find(s.active); from != nil {
				src = from.url
			}
		}
		s.mu.Unlock()
	}
	r.Initiator, _ = tools.WebOrigin(src)
	to, _ := tools.WebOrigin(r.URL)
	switch {
	case e.Request.Method != "GET":
		r.Form = true
	case first && r.Initiator != "" && to != r.Initiator:
		if !popup {
			why = s.cause(t, r.URL)
		}
		r.Form = why == nil || why.form || why.window && !s.links(why.from, r.URL)
	}
	return r
}

// cause takes the report of the request for url from the page of t, or of a new
// window when t is nil; nil when none arrives in causeWait.
func (s *session) cause(t *tab, url string) *ask {
	url, _, _ = strings.Cut(url, "#")
	for end := time.Now().Add(causeWait); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		for i, a := range slices.Backward(s.asks) {
			if a.url == url && (t == nil && a.window || t != nil && !a.window && a.from == t) {
				s.asks = slices.Delete(s.asks, i, i+1)
				s.mu.Unlock()
				return &a
			}
		}
		s.mu.Unlock()
		if time.Now().After(end) {
			return nil
		}
	}
}

// links reports whether the page of t has a link to url: a new window's report
// does not say whether a link or a form asked for it.
func (s *session) links(t *tab, url string) bool {
	s.mu.Lock()
	ctx := t.ctx
	s.mu.Unlock()
	quoted, err := json.Marshal(url)
	if ctx == nil || err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, causeWait)
	defer cancel()
	var found bool
	err = evaluate(ctx, "Array.from(document.links).some(a => a.href.split('#')[0] === "+string(quoted)+")", &found)
	return err == nil && found
}

func (s *session) remember(a ask) {
	a.url, _, _ = strings.Cut(a.url, "#")
	if s.asks = append(s.asks, a); len(s.asks) > maxAsks {
		s.asks = s.asks[1:]
	}
}

// onTab follows one tab's page events.
func (s *session) onTab(t *tab, ev any) {
	switch e := ev.(type) {
	case *page.EventFrameRequestedNavigation:
		s.mu.Lock()
		if target.ID(e.FrameID) == t.id {
			s.remember(ask{from: t, url: e.URL, form: e.Reason == page.ClientNavigationReasonFormSubmissionGet || e.Reason == page.ClientNavigationReasonFormSubmissionPost})
		}
		if e.Disposition == page.ClientNavigationDispositionDownload {
			s.download = e.URL
		}
		s.mu.Unlock()
	case *page.EventWindowOpen:
		s.mu.Lock()
		s.remember(ask{from: t, url: e.URL, window: true})
		s.mu.Unlock()
	case *page.EventFrameNavigated:
		if target.ID(e.Frame.ID) == t.id {
			s.mu.Lock()
			t.url = e.Frame.URL
			s.mu.Unlock()
		}
	case *page.EventFrameStoppedLoading:
		if target.ID(e.FrameID) == t.id {
			s.mu.Lock()
			t.loading = false
			s.mu.Unlock()
		}
	case *page.EventJavascriptDialogOpening:
		// A dialog stops the page and every command to it. Only the question
		// whether to leave the page is agreed to.
		go func() {
			ctx, err := s.attachTab(t)
			if err != nil {
				return
			}
			_, _ = chromedp.Call(ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: e.Type == page.DialogTypeBeforeunload})
		}()
	}
}

// begin forgets what earlier requests came to.
func (s *session) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused, s.download, s.moved = nil, "", time.Now()
}

// settle waits for what an action caused: a refused request or a download fails
// it, and a document it asked for is waited for up to loadWait.
func (s *session) settle(ctx context.Context) error {
	start := time.Now()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		s.mu.Lock()
		refused, download, since := s.refused, s.download, time.Since(s.moved)
		loading := slices.ContainsFunc(s.tabs, func(t *tab) bool { return t.loading })
		s.mu.Unlock()
		switch {
		case refused != nil:
			return refused
		case download != "":
			return herr.Newf(browser.ReasonDownloadRefused, "%s is a download, which the browser refuses; no file was saved", download)
		case !loading && since > quiet && time.Since(start) > quiet, time.Since(start) > loadWait:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.lost:
			return errLost()
		case <-tick.C:
		}
	}
}

func errLost() error {
	return herr.New(browser.ReasonLost, "Chrome was closed or lost; the next call opens a fresh browser, without earlier pages or logins")
}

// on runs fn on tab id ("" the active one) within callTimeout. A failure after
// the connection has gone is browser/lost.
func (s *session) on(ctx context.Context, id string, fn func(ctx context.Context, t *tab) error) error {
	select {
	case <-s.lost:
		return errLost()
	default:
	}
	s.mu.Lock()
	if id == "" {
		id = string(s.active)
	}
	t, closed := s.find(target.ID(id)), s.closed
	if t == nil && id == string(s.active) && len(s.tabs) > 0 {
		t = s.tabs[len(s.tabs)-1] // the page closed its own tab
		s.active = t.id
	}
	s.mu.Unlock()
	if closed {
		return errLost()
	}
	if t == nil {
		return herr.Newf(browser.ReasonUnknownTab, "no tab %q", id)
	}
	tctx, err := s.attachTab(t)
	if err == nil {
		c, cancel := context.WithTimeout(tctx, s.cfg.CallTimeout)
		defer cancel()
		defer context.AfterFunc(ctx, cancel)()
		err = fn(c, t)
	}
	if err == nil {
		return nil
	}
	select {
	case <-s.lost:
		return errLost()
	default:
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Close stops the launched browser and removes its profile; of an attached one
// it closes the session's own tabs, gives downloads back, and disconnects.
func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	first := !s.closed
	s.closed = true
	s.mu.Unlock()
	if first {
		if s.attach {
			s.leave(ctx)
		}
		// The process goes first: ending the DevTools session waits for it.
		err := s.stop(ctx)
		s.end()
		return err
	}
	return s.stop(ctx)
}

func (s *session) leave(ctx context.Context) {
	c, cancel := context.WithTimeout(s.root, s.cfg.CallTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	for _, t := range s.pages() {
		_, _ = chromedp.CallBrowser(c, target.CloseTarget, target.CloseTargetParams{TargetID: t.id})
	}
	_, _ = chromedp.CallBrowser(c, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDefault})
}

// evaluate runs a constant expression in the page and decodes its value.
func evaluate(ctx context.Context, expr string, out any) error {
	r, err := chromedp.Call(ctx, runtime.Evaluate, runtime.EvaluateParams{Expression: expr, ReturnByValue: new(true)})
	if err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return errors.New("browser: the page raised an exception: " + r.ExceptionDetails.Text)
	}
	return decode(r.Result.Value, out)
}

// sameURL compares two URLs as a browser writes them: no fragment, a path of at
// least "/", the scheme and host in lower case.
func sameURL(a, b string) bool {
	n := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return raw
		}
		u.Fragment, u.RawFragment, u.Host = "", "", strings.ToLower(u.Host)
		if u.Path == "" {
			u.Path = "/"
		}
		return u.String()
	}
	return n(a) == n(b)
}
