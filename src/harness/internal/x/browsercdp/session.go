package browsercdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto"
	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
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
	// verdictWait bounds the wait for what a requested document came to: a page, a
	// refusal or a download. An answer without a body (204) comes to none of them.
	verdictWait = 3 * time.Second
	// loadWait bounds the wait for a document an action asked for: a page that
	// never finishes loading is still a page.
	loadWait = 10 * time.Second
	// causeWait bounds the wait for the page's own word on why it asked for a
	// document, which comes over another session than the paused request.
	causeWait = 500 * time.Millisecond
	// frameWait bounds one look into a cross-site frame, and the search for the
	// tab a frame is in.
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
	// strays are an attached browser's tabs that name no opener of the session's:
	// true until the first request shows whose one is, then false, the user's own.
	strays map[target.ID]bool
	// refused and download are what the current call's requests came to.
	refused  error
	download string
	moved    time.Time // the last document request
	// undecided is how many paused requests are open: a tab's until the browser
	// takes an answer for it, a stray's until it is known whose it is.
	undecided int
	closed    bool

	// making are the tabs asked for whose answer is still open: one that comes
	// after its caller left is the session's all the same.
	making sync.WaitGroup
	// denied says an attached browser's downloads were set, to be given back.
	denied bool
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
	// ctx is the tab's DevTools session, nil until attached; attaching holds a
	// token while it is made.
	ctx       context.Context
	attaching chan struct{}
	loading   bool
	awaits    time.Time // since when a requested document has come to nothing yet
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

// connect opens a session over alloc, ended by end. On an error it has ended,
// and an attached browser has back what the session had changed, or the error
// says what it has not.
func connect(ctx context.Context, cfg Config, req browser.OpenRequest, alloc context.Context, end func()) (*session, error) {
	root, cancel := chromedp.NewContext(alloc)
	s := &session{cfg: cfg, guard: req.Guard, attach: req.Mode == browser.ModeAttach, root: root, frames: map[target.ID]context.Context{}, strays: map[target.ID]bool{},
		end: sync.OnceFunc(func() { cancel(); end() }), stop: func(context.Context) error { return nil }}
	// The connection lives as long as the context of the call that makes it, so
	// this first one runs on root; it changes nothing.
	answered := make(chan error, 1)
	go func() {
		v, err := version(root)
		s.version = v
		answered <- err
	}()
	select {
	case err := <-answered:
		if err != nil {
			s.end()
			return nil, err
		}
	case <-ctx.Done():
		s.end()
		return nil, ctx.Err()
	}
	s.lost = chromedp.FromContext(root).Browser.LostConnection
	c, stop := bound(root, ctx, cfg.StartTimeout)
	defer stop()
	if err := s.open(c); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if s.attach {
			err = errors.Join(err, s.leave(context.WithoutCancel(ctx)))
		}
		s.end()
		return nil, err
	}
	return s, nil
}

// bound is session, a DevTools context, ended by caller too and after d.
func bound(session, caller context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c, cancel := context.WithTimeout(session, d)
	stop := context.AfterFunc(caller, cancel)
	return c, func() { stop(); cancel() }
}

// open installs the guard and the download refusal before the first tab.
func (s *session) open(ctx context.Context) error {
	// On root: the listener lives as long as its context.
	if err := chromedp.ListenBrowser(s.root, s.onBrowser); err != nil {
		return err
	}
	document := []*fetch.RequestPattern{{URLPattern: "*", ResourceType: network.ResourceTypeDocument}}
	if _, err := chromedp.CallBrowser(ctx, fetch.Enable, fetch.EnableParams{Patterns: document}); err != nil {
		return err
	}
	s.denied = true // even with no answer: the browser may have done it
	if _, err := chromedp.CallBrowser(ctx, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{
		Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDeny, EventsEnabled: new(true)}); err != nil {
		return err
	}
	if _, err := chromedp.CallBrowser(ctx, target.SetDiscoverTargets, target.SetDiscoverTargetsParams{Discover: true}); err != nil {
		return err
	}
	if !s.attach {
		infos, err := chromedp.Targets(ctx)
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
		if _, err := s.newTab(ctx); err != nil {
			return err
		}
	}
	t := s.pages()[0]
	s.mu.Lock()
	s.active = t.id
	s.mu.Unlock()
	_, err := s.attachTab(ctx, t)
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
	t := &tab{id: id, opener: opener, url: url, attaching: make(chan struct{}, 1)}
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

// newTab opens an empty tab of the session's own. ctx ends the wait, not the
// request: a tab that is made after all is the session's, and is closed with it.
func (s *session) newTab(ctx context.Context) (*tab, error) {
	var t *tab
	made := make(chan error, 1)
	s.making.Go(func() {
		c, cancel := context.WithTimeout(s.root, s.cfg.CallTimeout)
		defer cancel()
		r, err := chromedp.CallBrowser(c, target.CreateTarget, target.CreateTargetParams{URL: "about:blank"})
		if err == nil {
			t = s.ownTab(r.TargetID, "about:blank")
		}
		made <- err
	})
	select {
	case err := <-made:
		return t, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *session) ownTab(id target.ID, url string) *tab {
	t := s.addTab(id, "", url)
	s.mu.Lock()
	defer s.mu.Unlock()
	t.own = true
	delete(s.strays, id)
	return t
}

// attachTab opens the tab's DevTools session, once, within ctx and callTimeout.
func (s *session) attachTab(ctx context.Context, t *tab) (context.Context, error) {
	select {
	case t.attaching <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-t.attaching }()
	if t.ctx != nil {
		return t.ctx, nil
	}
	tctx, err := s.listen(ctx, t.id, s.cfg.CallTimeout, func(ev any) { s.onTab(t, ev) })
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	t.ctx = tctx
	s.mu.Unlock()
	// A document that finished before the session was there says so only now.
	c, cancel := bound(tctx, ctx, s.cfg.CallTimeout)
	defer cancel()
	var state string
	if err := evaluate(c, "document.readyState", &state); err == nil && state == "complete" {
		s.mu.Lock()
		t.loading = false
		s.mu.Unlock()
	}
	return tctx, nil
}

// listen attaches to a target. The session lives as long as the context of the
// call that made it, so that context has no deadline: a timer, or the end of
// ctx, cancels it while it is made. Its end detaches and leaves the target open.
func (s *session) listen(ctx context.Context, id target.ID, limit time.Duration, fn func(ev any)) (context.Context, error) {
	tctx, cancel := chromedp.NewContext(s.root, chromedp.WithTargetID(id), chromedp.WithDetachOnCancel())
	timer, stop := time.AfterFunc(limit, cancel), context.AfterFunc(ctx, cancel)
	err := chromedp.Listen(tctx, fn)
	if late := !timer.Stop(); late {
		err = context.DeadlineExceeded
	}
	if left := !stop(); left {
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	return tctx, nil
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
			t.loading, t.awaits = false, time.Time{}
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
			go s.attachTab(s.root, t)
		}
	}
}

// paused decides one paused document request. A request of a frame that is not
// a tab's top one is held to the address rules alone, and its refusal does not
// fail the call; a request the browser takes no answer for does, since it stays
// held. The user's own tabs of an attached browser, and the frames in them, are
// left alone.
func (s *session) paused(e *fetch.EventRequestPaused) {
	id := target.ID(e.FrameID)
	s.mu.Lock()
	t := s.find(id)
	if t != nil {
		if e.RedirectedRequestID == "" {
			t.asked = t.model != "" && sameURL(t.model, e.Request.URL)
			t.model = ""
		}
		t.loading, t.awaits, s.moved = true, time.Now(), time.Now()
	}
	stray, others := s.strays[id]
	if stray {
		s.strays[id] = false
	}
	if t != nil || stray {
		s.undecided++ // before the call that caused it can look
	}
	s.mu.Unlock()
	go func() {
		var why *ask
		if stray {
			if why = s.cause(nil, e.Request.URL); why != nil {
				t = s.addTab(id, why.from.id, "")
				s.mu.Lock()
				t.loading, t.awaits, s.moved = true, time.Now(), time.Now()
				s.mu.Unlock()
				go s.attachTab(s.root, t)
			} else {
				s.mu.Lock()
				s.undecided-- // the user's own tab
				s.mu.Unlock()
			}
		}
		web := strings.HasPrefix(e.Request.URL, "http")
		ours := t != nil || !s.attach || web && !others && s.framed(e.FrameID)
		var err error
		asking, asked := context.WithTimeout(s.root, s.cfg.CallTimeout)
		switch {
		case t != nil:
			err = s.guard(asking, s.request(t, e, why))
		case ours && web:
			err = s.guard(asking, browser.DocumentRequest{URL: e.Request.URL})
		}
		asked()
		c, cancel := context.WithTimeout(s.root, s.cfg.CallTimeout)
		defer cancel()
		var unanswered error
		if err == nil {
			_, unanswered = chromedp.CallBrowser(c, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
		} else {
			// Aborted, unlike a block, leaves the tab on the page it shows.
			_, unanswered = chromedp.CallBrowser(c, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonAborted})
		}
		if t == nil {
			err = nil
		}
		if unanswered != nil && !superseded(unanswered) && ours {
			err = errors.Join(err, fmt.Errorf("browser: Chrome did not take the answer for %s, which stays held: %w", e.Request.URL, unanswered))
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if t != nil {
			s.undecided--
		}
		if err != nil {
			s.refused = err
			if t != nil {
				t.loading, t.awaits = false, time.Time{}
			}
		}
	}()
}

// framed reports whether a frame of an attached browser is in one of the
// session's tabs. A tab's renderer knows every frame of its page, a cross-site
// one too, and says so of one it does not. A tab that gives no such answer within
// frameWait may hold the frame, so it counts as holding it.
func (s *session) framed(id cdp.FrameID) bool {
	ctx, cancel := context.WithTimeout(s.root, frameWait)
	defer cancel()
	for _, t := range s.pages() {
		tctx, err := s.attachTab(ctx, t)
		if err == nil {
			c, stop := bound(tctx, ctx, frameWait)
			_, err = chromedp.Call(c, dom.GetFrameOwner, dom.GetFrameOwnerParams{FrameID: id})
			stop()
		}
		var e *cdproto.Error
		if errors.As(err, &e) && strings.Contains(e.Message, "Frame with the given id was not found") {
			continue
		}
		s.mu.Lock()
		open := s.find(t.id) != nil
		s.mu.Unlock()
		if open {
			return true
		}
	}
	return false
}

// superseded reports whether err is Chrome's word that the paused request is
// gone: its page went elsewhere meanwhile, so nothing is held.
func superseded(err error) bool {
	var e *cdproto.Error
	return errors.As(err, &e) && strings.Contains(e.Message, "Invalid InterceptionId")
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
			if e.Disposition == page.ClientNavigationDispositionCurrentTab {
				t.awaits = time.Now() // its request may be paused much later
			}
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
			t.url, t.awaits = e.Frame.URL, time.Time{}
			s.mu.Unlock()
		}
	case *page.EventFrameStoppedLoading:
		if target.ID(e.FrameID) == t.id {
			s.mu.Lock()
			if t.loading {
				// The browser's word that it was a download comes after this one.
				t.loading, s.moved = false, time.Now()
				if !t.awaits.IsZero() {
					t.awaits = time.Now()
				}
			}
			s.mu.Unlock()
		}
	case *page.EventJavascriptDialogOpening:
		// A dialog stops the page and every command to it. Only the question
		// whether to leave the page is agreed to.
		go func() {
			ctx, err := s.attachTab(s.root, t)
			if err != nil {
				return
			}
			c, cancel := context.WithTimeout(ctx, s.cfg.CallTimeout)
			defer cancel()
			_, _ = chromedp.Call(c, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: e.Type == page.DialogTypeBeforeunload})
		}()
	}
}

// begin forgets what earlier requests came to.
func (s *session) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused, s.download, s.moved = nil, "", time.Now()
	for _, t := range s.tabs {
		t.awaits = time.Time{}
	}
}

// settle waits for what an action caused: a refused request, one the browser
// took no answer for, or a download fails it, and a document it asked for is
// waited for up to loadWait. An undecided request, or one it is not yet known
// whose, is waited for until ctx ends.
func (s *session) settle(ctx context.Context) error {
	start := time.Now()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		s.mu.Lock()
		refused, download, since, undecided := s.refused, s.download, time.Since(s.moved), s.undecided > 0
		loading := slices.ContainsFunc(s.tabs, func(t *tab) bool { return t.loading || time.Since(t.awaits) < verdictWait })
		s.mu.Unlock()
		switch {
		case refused != nil:
			return refused
		case download != "":
			return herr.Newf(browser.ReasonDownloadRefused, "%s is a download, which the browser refuses; no file was saved", download)
		case undecided:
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

// on runs fn on tab id ("" the active one, an empty new one when none is left)
// within callTimeout. A failure after the connection has gone is browser/lost.
func (s *session) on(ctx context.Context, id string, fn func(ctx context.Context, t *tab) error) error {
	select {
	case <-s.lost:
		return errLost()
	default:
	}
	s.mu.Lock()
	unnamed := id == ""
	if unnamed {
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
	if t == nil && !unnamed {
		return herr.Newf(browser.ReasonUnknownTab, "no tab %q", id)
	}
	limit, cancel := context.WithTimeout(ctx, s.cfg.CallTimeout)
	defer cancel()
	var err error
	if t == nil { // the user closed the last tab of an attached browser
		if t, err = s.newTab(limit); err == nil {
			s.mu.Lock()
			s.active = t.id
			s.mu.Unlock()
		}
	}
	var tctx context.Context
	if err == nil {
		tctx, err = s.attachTab(limit, t)
	}
	if err == nil {
		c, cancel := bound(tctx, limit, s.cfg.CallTimeout)
		defer cancel()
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
	// An element is not stale because the browser did not answer about it.
	if reason, _ := herr.ReasonOf(err); limit.Err() != nil && (reason == browser.ReasonStaleReference || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return fmt.Errorf("browser: Chrome did not finish the call within %v: %w", s.cfg.CallTimeout, context.DeadlineExceeded)
	}
	return err
}

// Close stops the launched browser and removes its profile; of an attached one
// it closes the session's own tabs, gives downloads back, and disconnects. After
// an error it is still connected, and a later Close tries what is left again.
func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	if s.attach {
		if err := s.leave(ctx); err != nil {
			return err
		}
	}
	// The process goes first: ending the DevTools session waits for it.
	err := s.stop(ctx)
	s.end()
	return err
}

// leave undoes in an attached browser what the session did there. One whose
// connection has gone is out of reach, and was reported lost.
func (s *session) leave(ctx context.Context) error {
	if s.gone() {
		return nil
	}
	c, cancel := bound(s.root, ctx, s.cfg.CallTimeout)
	defer cancel()
	made := make(chan struct{})
	go func() { s.making.Wait(); close(made) }()
	var errs []error
	select {
	case <-made:
	case <-c.Done():
		errs = append(errs, errors.New("a tab it asked for may still open"))
	}
	for _, t := range s.pages() {
		if _, err := chromedp.CallBrowser(c, target.CloseTarget, target.CloseTargetParams{TargetID: t.id}); err != nil && s.shows(c, t.id) {
			errs = append(errs, fmt.Errorf("its tab %s was not closed: %w", t.id, err))
		}
	}
	if s.denied {
		if _, err := chromedp.CallBrowser(c, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDefault}); err != nil {
			errs = append(errs, fmt.Errorf("its refusal of downloads was not undone: %w", err))
		} else {
			s.denied = false
		}
	}
	if len(errs) == 0 || s.gone() {
		return nil
	}
	return fmt.Errorf("browser: the attached browser was not left as it was: %w", errors.Join(errs...))
}

// gone reports whether the connection to the browser has ended.
func (s *session) gone() bool {
	select {
	case <-s.lost:
		return true
	default:
		return false
	}
}

// shows reports whether the browser still has the target, or cannot say.
func (s *session) shows(ctx context.Context, id target.ID) bool {
	infos, err := chromedp.Targets(ctx)
	return err != nil || slices.ContainsFunc(infos, func(i *target.Info) bool { return i.TargetID == id })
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
