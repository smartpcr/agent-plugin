package browser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Config is browser.service's configuration (document-browser-computer.md
// §6.2). Zero values take the defaults.
type Config struct {
	// Mode is launch (the default) or attach.
	Mode Mode `json:"mode,omitempty"`
	// AttachEndpoint is the user's browser's debugging endpoint, loopback only;
	// the provider connects to it in attach mode.
	AttachEndpoint string `json:"attachEndpoint,omitempty"`
	// MaxBrowsers bounds the browsers open at once (4); one more is browser/busy.
	MaxBrowsers int `json:"maxBrowsers,omitempty"`
	// AllowPrivateAddresses lets navigation reach loopback, link-local, private
	// and metadata addresses (DH-ADR-SECURITY-10). Off by default.
	AllowPrivateAddresses bool `json:"allowPrivateAddresses,omitempty"`
	// PreGrantedOrigins are origins that never ask in launch mode.
	PreGrantedOrigins []string `json:"preGrantedOrigins,omitempty"`
	// SnapshotMaxNodes bounds a snapshot (1500).
	SnapshotMaxNodes int `json:"snapshotMaxNodes,omitempty"`
	// IdleTimeout closes a session's browser no call has used for this long;
	// 0 is off, the default.
	IdleTimeout time.Duration `json:"idleTimeout,omitempty"`
	// Downloads is what the browser does with a download: deny, the default
	// and only mode, refuses it.
	Downloads Downloads `json:"downloads,omitempty"`
}

type configJSON Config

// MarshalJSON writes the fields as schema.Marshal does.
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON decodes strictly.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

// Validate refuses a mode the seam does not know and an origin that is not one.
func (c Config) Validate() error {
	if c.Mode != "" && c.Mode != ModeLaunch && c.Mode != ModeAttach {
		return fmt.Errorf("browser.service: mode %q is not launch or attach", c.Mode)
	}
	if c.Downloads != "" && c.Downloads != DownloadsDeny {
		return fmt.Errorf("browser.service: downloads %q is not deny, the only download mode", c.Downloads)
	}
	if c.IdleTimeout < 0 {
		return fmt.Errorf("browser.service: idleTimeout %v is negative", c.IdleTimeout)
	}
	if c.Mode == ModeAttach && c.AttachEndpoint == "" {
		return errors.New("browser.service: attach mode needs attachEndpoint")
	}
	if c.AttachEndpoint != "" {
		if err := loopbackEndpoint(c.AttachEndpoint); err != nil {
			return err
		}
	}
	for _, o := range c.PreGrantedOrigins {
		if canon, err := origin(o); err != nil || canon != o {
			return fmt.Errorf("browser.service: preGrantedOrigins entry %q is not one canonical origin", o)
		}
	}
	return nil
}

// loopbackEndpoint refuses an attach endpoint that is not an http, https, ws or
// wss URL with a port on localhost or a loopback address: the user's own
// browser is reached on this machine only.
func loopbackEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Port() == "" || u.User != nil || !slices.Contains([]string{"http", "https", "ws", "wss"}, u.Scheme) {
		return fmt.Errorf("browser.service: attachEndpoint %q is not an http, https, ws or wss URL with a host and a port", raw)
	}
	if h := strings.ToLower(u.Hostname()); h == "localhost" {
		return nil
	} else if ip, err := netip.ParseAddr(h); err == nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("browser.service: attachEndpoint %q is not on a loopback address; only a browser on this machine can be attached", raw)
}

func (c Config) withDefaults() Config {
	if c.Mode == "" {
		c.Mode = ModeLaunch
	}
	if c.MaxBrowsers <= 0 {
		c.MaxBrowsers = 4
	}
	if c.SnapshotMaxNodes <= 0 {
		c.SnapshotMaxNodes = 1500
	}
	if c.Downloads == "" {
		c.Downloads = DownloadsDeny
	}
	return c
}

// Options builds a Seam.
type Options struct {
	Config Config
	// Resolve looks a host name up for the navigation guard. Nil judges literal
	// addresses only; the provider's own dialler still applies.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Granted reports whether session holds a website grant of origin; the
	// guard consults it for a cross-origin form submission. Nil holds none.
	Granted func(session agent.Ref, origin string) bool
	// Publish is told the new Status after each change (browser.StatusChanged).
	// Nil tells no one.
	Publish func(Status)
	// Journal keeps browser/state in each session's log. Nil keeps none, and
	// a fresh browser then says nothing of an earlier one.
	Journal Journal
	// Report is told each Journal failure: a browser/state not written, or a
	// log whose earlier browser could not be read. Nil logs it with slog.
	Report func(error)
}

// Seam is the Service: the slot, the session-to-browser table, the policy
// listener (Policy) and the guard (Guard).
type Seam struct {
	cfg     Config
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	granted func(session agent.Ref, origin string) bool
	publish func(Status)
	journal Journal
	report  func(error)

	mu   sync.Mutex
	idle *sync.Cond // signalled when an Open in progress ends
	slot *slot
	// open holds every browser not yet known closed: a retired entry (lost, or
	// closing) stays until its Close succeeds, and still counts.
	open map[agent.Ref]*entry
	// pending is the Open in progress of each session; at most one.
	pending map[agent.Ref]*pendingOpen
	// down says Shutdown ran: no browser opens any more.
	down bool
	// opened counts published browsers; each entry keeps its number (seq) so
	// Status shows the version of the latest one still open.
	opened uint64
}

// slot is the registered provider. info is what the provider said at Register
// and is never written after: the version each browser reports stays on its
// entry, since sessions open concurrently and read info without s.mu.
type slot struct {
	p       Provider
	info    Info
	closing bool
	// err is what release could not close; the slot stays held, closing, until
	// every browser of it is closed.
	err error
}

// pendingOpen is one session's Open in progress. done closes once it is
// published or discarded; cancelled says the session closed meanwhile, so the
// browser must not be published.
type pendingOpen struct {
	done      chan struct{}
	cancelled bool
}

// New is a Seam with an empty slot.
func New(o Options) (*Seam, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	report := o.Report
	if report == nil {
		report = func(err error) { slog.Warn("browser: journal", "err", err) }
	}
	s := &Seam{cfg: o.Config.withDefaults(), resolve: o.Resolve, granted: o.Granted, publish: o.Publish, journal: o.Journal, report: report,
		open: map[agent.Ref]*entry{}, pending: map[agent.Ref]*pendingOpen{}}
	s.idle = sync.NewCond(&s.mu)
	return s, nil
}

// changed tells Publish the Status now; s.mu is not held.
func (s *Seam) changed() {
	if s.publish != nil {
		s.publish(s.Status())
	}
}

// record appends one browser/state step of e's session; the log is a record,
// not a precondition, so a failure to write it fails no call; it is reported.
func (s *Seam) record(ctx context.Context, e *entry, l Lifecycle) {
	if s.journal == nil {
		return
	}
	if err := s.journal.Record(context.WithoutCancel(ctx), e.ref, StateRecord{State: l, Provider: e.info.Name, Mode: s.cfg.Mode, Version: e.info.Version}); err != nil {
		s.report(fmt.Errorf("browser: recording browser/state %s of session %s: %w", l, e.ref.Session, err))
	}
}

// noticeFor is what a fresh browser of session must say first: ResetNotice
// when its log holds an earlier browser, UnknownNotice when the log could not
// be read (reported), and nothing otherwise.
func (s *Seam) noticeFor(ctx context.Context, session agent.Ref) string {
	if s.journal == nil {
		return ""
	}
	earlier, err := s.journal.Recorded(ctx, session)
	switch {
	case err != nil:
		s.report(fmt.Errorf("browser: reading the earlier browser/state of session %s: %w", session.Session, err))
		return UnknownNotice
	case earlier:
		return ResetNotice
	}
	return ""
}

var _ Service = (*Seam)(nil)

// Register fills the slot; see Service.
func (s *Seam) Register(p Provider) (func(), error) {
	if p == nil {
		return nil, errors.New("browser: a nil provider cannot register")
	}
	info := p.Info()
	s.mu.Lock()
	if s.slot != nil {
		defer s.mu.Unlock()
		if s.slot.err != nil {
			return nil, fmt.Errorf("browser: the provider %q was released but %d browser(s) of it could not be closed (%v); %q cannot register until they are",
				s.slot.info.Name, len(s.open), s.slot.err, info.Name)
		}
		return nil, fmt.Errorf("browser: the provider slot is held by %q; %q cannot register", s.slot.info.Name, info.Name)
	}
	sl := &slot{p: p, info: info}
	s.slot = sl
	s.mu.Unlock()
	s.changed()
	var once sync.Once
	return func() { once.Do(func() { s.release(sl) }) }, nil
}

// release waits for every Open in progress (each closes what it opened once it
// sees the slot closing), closes every browser of sl, then empties the slot. A
// browser whose Close fails stays in the table, counted in Status.Unclosed, and
// the slot stays held, closing, with the failure in Status.Reason: no other
// provider registers over a browser still running. The next Close or CloseAll
// retries it, and the last one to succeed empties the slot.
func (s *Seam) release(sl *slot) {
	s.mu.Lock()
	sl.closing = true
	for len(s.pending) > 0 {
		s.idle.Wait()
	}
	s.mu.Unlock()
	s.changed()
	err := s.CloseAll(context.Background())
	s.mu.Lock()
	if s.slot == sl {
		if len(s.open) == 0 {
			s.slot = nil
		} else {
			if err == nil {
				err = errors.New("a browser is still closing")
			}
			sl.err = err
		}
	}
	s.mu.Unlock()
	s.changed()
}

// Status reports the slot. Its Version is that of the latest browser still
// open (Versioned), else the provider's own.
func (s *Seam) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{State: StateUnavailable, Mode: s.cfg.Mode, Open: len(s.open)}
	var latest *entry
	for _, e := range s.open {
		if e.closeErr != nil {
			st.Unclosed++
		}
		if !e.retired && (latest == nil || e.seq > latest.seq) {
			latest = e
		}
	}
	switch {
	case s.slot == nil:
		st.Reason = "no browser-use provider is registered"
	case s.slot.err != nil:
		st.Reason = fmt.Sprintf("the provider %q is closing: %d browser(s) could not be closed (%v)", s.slot.info.Name, len(s.open), s.slot.err)
	case s.slot.closing:
		st.Reason = fmt.Sprintf("the provider %q is closing", s.slot.info.Name)
	default:
		st.State = StateAvailable
	}
	if s.slot != nil {
		st.Provider, st.Version = s.slot.info.Name, s.slot.info.Version
		if latest != nil && latest.info.Version != "" {
			st.Version = latest.info.Version
		}
	}
	return st
}

// For opens session's browser on first use and returns the handle whose calls
// never overlap. A retired browser (lost, or closing) is closed first; one whose
// Close fails keeps its place and For reports it.
func (s *Seam) For(ctx context.Context, session agent.Ref) (Browser, error) {
	if session.IsZero() {
		return nil, errors.New("browser: a browser belongs to one session, and none was named")
	}
	for {
		s.mu.Lock()
		if po := s.pending[session]; po != nil {
			s.mu.Unlock()
			select {
			case <-po.done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		e := s.open[session]
		if e == nil {
			break
		}
		if !e.retired {
			s.mu.Unlock()
			return handle{s, e}, nil
		}
		s.mu.Unlock()
		err := s.closeEntry(ctx, session, e)
		s.mu.Lock()
		stuck := s.open[session] == e
		s.mu.Unlock()
		if stuck {
			return nil, Unavailable(fmt.Sprintf("the session's previous browser could not be closed (%v); it is retried on the next call", err))
		}
	}
	// s.mu is held.
	sl := s.slot
	if s.down {
		s.mu.Unlock()
		return nil, Unavailable("browser.service is unloading")
	}
	if sl == nil || sl.closing {
		s.mu.Unlock()
		return nil, Unavailable("no browser-use provider is registered")
	}
	if len(s.open)+len(s.pending) >= s.cfg.MaxBrowsers {
		s.mu.Unlock()
		return nil, herr.Newf(ReasonBusy, "%d browsers are open, the most maxBrowsers allows; try again when a session ends", s.cfg.MaxBrowsers)
	}
	po := &pendingOpen{done: make(chan struct{})}
	s.pending[session] = po
	s.mu.Unlock()

	notice := s.noticeFor(ctx, session)
	b, err := sl.p.Open(ctx, OpenRequest{Session: session, Mode: s.cfg.Mode, AttachEndpoint: s.cfg.AttachEndpoint, Downloads: s.cfg.Downloads, Guard: s.guardFor(session)})
	// finish ends the pending Open, publishing e if it is not nil; s.mu is held.
	finish := func(e *entry) {
		if e != nil {
			s.open[session] = e
		}
		delete(s.pending, session)
		close(po.done)
		s.idle.Broadcast()
	}
	if err != nil {
		s.mu.Lock()
		finish(nil)
		s.mu.Unlock()
		if _, ok := herr.ReasonOf(err); ok {
			return nil, err
		}
		return nil, Unavailable(fmt.Sprintf("the provider %q could not open a browser (%v)", sl.info.Name, err))
	}
	s.mu.Lock()
	released := s.slot != sl || sl.closing
	if released || po.cancelled {
		s.mu.Unlock()
		// The pending Open still holds the session's place, so a Close of the
		// session or release waits for this Close; a failed one is kept,
		// retired, for them to retry.
		cerr := b.Close(context.WithoutCancel(ctx))
		var kept *entry
		if cerr != nil {
			kept = newEntry(session, sl.info, b)
			kept.retired, kept.closeErr = true, cerr
		}
		s.mu.Lock()
		finish(kept)
		s.mu.Unlock()
		why := "the session was closed while its browser opened"
		if released {
			why = "the provider was released while the browser opened"
		}
		if cerr != nil {
			why += fmt.Sprintf(", and closing that browser failed (%v)", cerr)
		}
		return nil, Unavailable(why)
	}
	e := newEntry(session, versioned(sl.info, b), b)
	s.opened++
	e.seq = s.opened
	e.notice = notice
	finish(e)
	s.mu.Unlock()
	s.record(ctx, e, Opened)
	s.changed()
	h := handle{s, e}
	// The first page facts: an attached browser already shows one. The call
	// also starts the idle timer.
	_ = h.do(func(b Browser) error { return h.look(ctx, b, "") })
	return h, nil
}

// Close closes session's browser, after its running call, if one is open. An
// Open of the session in progress is waited for, and what it opens is closed,
// never published. The next For opens a fresh one. A failed Close leaves the
// browser in the table.
func (s *Seam) Close(ctx context.Context, session agent.Ref) error {
	s.mu.Lock()
	if po := s.pending[session]; po != nil {
		po.cancelled = true
		s.mu.Unlock()
		select {
		case <-po.done:
		case <-ctx.Done():
			return fmt.Errorf("browser: closing the browser of %s: %w", session, ctx.Err())
		}
		s.mu.Lock()
	}
	e := s.open[session]
	s.mu.Unlock()
	if e == nil {
		return nil
	}
	return s.closeEntry(ctx, session, e)
}

// closeEntry retires e, closes it after its running call and, once it is
// closed, drops it from the table. A browser the provider lost is closed too:
// losing control of it does not say its process and profile are gone.
func (s *Seam) closeEntry(ctx context.Context, ref agent.Ref, e *entry) error {
	s.mu.Lock()
	e.retired = true
	e.stopIdle()
	s.mu.Unlock()
	e.call.Lock()
	var err error
	closedNow := false
	if !e.closed {
		err = e.b.Close(ctx)
		e.closed = err == nil
		closedNow = e.closed && !e.lost
	}
	closed := e.closed
	e.call.Unlock()
	if closedNow {
		s.record(ctx, e, Closed)
	}
	defer s.changed()
	s.mu.Lock()
	if err != nil {
		e.closeErr = err
	} else {
		e.closeErr = nil
	}
	if closed && s.open[ref] == e {
		delete(s.open, ref)
	}
	// The last browser of a released provider closed: the slot is free.
	if sl := s.slot; sl != nil && sl.err != nil && len(s.open) == 0 && len(s.pending) == 0 {
		s.slot = nil
	}
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("browser: closing the browser of %s: %w", ref, err)
	}
	return nil
}

// Shutdown is the component's unload: no browser opens after it, every Open in
// progress is cancelled and waited for, and every browser is closed.
func (s *Seam) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.down = true
	s.mu.Unlock()
	return s.CloseAll(ctx)
}

// CloseAll cancels and waits for every Open in progress, so that none publishes
// a browser after it, then closes every open browser, after each one's running
// call, and reports every Close that failed.
func (s *Seam) CloseAll(ctx context.Context) error {
	s.mu.Lock()
	var opening []chan struct{}
	for _, po := range s.pending {
		po.cancelled = true
		opening = append(opening, po.done)
	}
	s.mu.Unlock()
	for _, done := range opening {
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("browser: waiting for a browser being opened: %w", ctx.Err())
		}
	}
	s.mu.Lock()
	refs := make([]agent.Ref, 0, len(s.open))
	for r := range s.open {
		refs = append(refs, r)
	}
	s.mu.Unlock()
	var errs []error
	for _, r := range refs {
		errs = append(errs, s.Close(ctx, r))
	}
	return errors.Join(errs...)
}

// entry is one session's browser: call serialises its calls and guards closed
// and lost; s.mu guards seq, retired and closeErr; st guards what the service
// learnt from results, which the policy and guard read.
type entry struct {
	ref  agent.Ref
	info Info
	seq  uint64

	call   sync.Mutex
	b      Browser
	closed bool
	lost   bool

	retired  bool
	closeErr error
	// busy counts calls begun and not ended; timer, armed when busy drops to
	// 0, closes the idle browser unless gen moved on.
	busy  int
	timer *time.Timer
	gen   int

	st       sync.Mutex
	notice   string
	active   string
	pages    map[string]Page
	refs     map[string]map[string]bool
	cred     map[string]map[string]bool
	signedIn map[string]bool
}

// versioned is info with the version b reports, when it reports one (Versioned).
func versioned(info Info, b Browser) Info {
	if v, ok := b.(Versioned); ok && v.Version() != "" {
		info.Version = v.Version()
	}
	return info
}

func newEntry(ref agent.Ref, info Info, b Browser) *entry {
	return &entry{ref: ref, info: info, b: b, pages: map[string]Page{}, refs: map[string]map[string]bool{},
		cred: map[string]map[string]bool{}, signedIn: map[string]bool{}}
}

func (e *entry) tab(t string) string {
	if t == "" {
		return e.active
	}
	return t
}

// saw records p: the active tab when the call named none, the tab's page, and
// a signed-in origin. A navigation, or a page whose URL changed since the
// service last looked, leaves the tab's refs stale.
func (e *entry) saw(asked string, p Page, navigated bool) {
	e.st.Lock()
	defer e.st.Unlock()
	if asked == "" && p.Tab != "" {
		e.active = p.Tab
	}
	if old, ok := e.pages[p.Tab]; navigated || (ok && old.URL != p.URL) {
		delete(e.refs, p.Tab)
		delete(e.cred, p.Tab)
	}
	e.pages[p.Tab] = p
	if p.HasCredentialField && p.Origin != "" {
		e.signedIn[p.Origin] = true
	}
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// handle is one session's Browser as the service hands it out.
type handle struct {
	s *Seam
	e *entry
}

// do runs f as the session's only call. A browser/lost result retires the
// entry, so the next For opens a fresh browser.
func (h handle) do(f func(b Browser) error) error {
	h.s.mu.Lock()
	h.e.busy++
	h.e.stopIdle()
	h.s.mu.Unlock()
	lost, err := h.call(f)
	if lost {
		h.s.record(context.Background(), h.e, Lost)
		h.s.changed()
	}
	h.s.idleAfter(h.e)
	return err
}

// call runs f under the entry's call lock and says whether it lost the browser.
func (h handle) call(f func(b Browser) error) (lost bool, err error) {
	h.e.call.Lock()
	defer h.e.call.Unlock()
	h.s.mu.Lock()
	retired := h.e.retired
	h.s.mu.Unlock()
	if h.e.closed || h.e.lost || retired {
		return false, herr.New(ReasonLost, "the browser was closed or lost; the next call opens a fresh one, without earlier pages or logins")
	}
	err = f(h.e.b)
	if herr.Kind(err) == ReasonLost {
		h.e.lost = true
		h.s.mu.Lock()
		h.e.retired = true
		h.s.mu.Unlock()
		return true, err
	}
	return false, err
}

// stopIdle disarms e's idle timer; s.mu is held.
func (e *entry) stopIdle() {
	e.gen++
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
}

// idleAfter ends one call of e and, when it was the last running one, arms the
// idle timeout (Config.IdleTimeout; 0 is off).
func (s *Seam) idleAfter(e *entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.busy--
	if e.busy > 0 || e.retired || s.cfg.IdleTimeout <= 0 || s.open[e.ref] != e {
		return
	}
	e.stopIdle()
	gen := e.gen
	e.timer = time.AfterFunc(s.cfg.IdleTimeout, func() { s.expire(e, gen) })
}

// expire closes e if no call used it since the timer of gen was armed. It is
// retired under the same lock that saw it idle, so a call that starts after
// gets browser/lost and the next For opens a fresh browser.
func (s *Seam) expire(e *entry, gen int) {
	s.mu.Lock()
	if e.gen != gen || e.busy > 0 || e.retired || s.open[e.ref] != e {
		s.mu.Unlock()
		return
	}
	e.retired = true
	s.mu.Unlock()
	_ = s.closeEntry(context.Background(), e.ref, e)
}

// TakeNotice returns, once, what a session's fresh browser must tell the model
// first: ResetNotice when its log holds an earlier browser. Other Browsers have
// none.
func TakeNotice(b Browser) string {
	h, ok := b.(handle)
	if !ok {
		return ""
	}
	h.e.st.Lock()
	defer h.e.st.Unlock()
	n := h.e.notice
	h.e.notice = ""
	return n
}

// look asks the provider what tab shows now, so that the checks that follow see
// the page a click, a key or the site itself may have changed, not the one the
// last call left.
func (h handle) look(ctx context.Context, b Browser, tab string) error {
	p, err := b.Page(ctx, tab)
	if err == nil {
		h.e.saw(tab, p, false)
	}
	return err
}

// act runs one input call: fresh page facts, then check, then the input, then
// fresh page facts again for the next policy decision.
func (h handle) act(ctx context.Context, tab string, check func() error, input func(b Browser) error) error {
	return h.do(func(b Browser) error {
		if err := h.look(ctx, b, tab); err != nil {
			return err
		}
		if check != nil {
			if err := check(); err != nil {
				return err
			}
		}
		if err := input(b); err != nil {
			return err
		}
		_ = h.look(ctx, b, tab)
		return nil
	})
}

// target refuses a ref the tab's last snapshot did not give, before any input.
func (h handle) target(tab string, t Target) error {
	if t.Ref == "" {
		return nil
	}
	h.e.st.Lock()
	defer h.e.st.Unlock()
	if !h.e.refs[h.e.tab(tab)][t.Ref] {
		return herr.Newf(ReasonStaleReference, "ref %q is not in the tab's last snapshot; take a snapshot and use a ref from it", t.Ref)
	}
	return nil
}

func (h handle) Tabs(ctx context.Context, op TabOp) (tabs []Tab, err error) {
	err = h.do(func(b Browser) error {
		tabs, err = b.Tabs(ctx, op)
		if err != nil {
			return err
		}
		h.e.st.Lock()
		defer h.e.st.Unlock()
		open := map[string]bool{}
		for _, t := range tabs {
			open[t.ID] = true
			if t.Active {
				h.e.active = t.ID
			}
		}
		for id := range h.e.pages {
			if !open[id] {
				delete(h.e.pages, id)
				delete(h.e.refs, id)
				delete(h.e.cred, id)
			}
		}
		return nil
	})
	return tabs, err
}

func (h handle) Page(ctx context.Context, tab string) (p Page, err error) {
	err = h.do(func(b Browser) error {
		if p, err = b.Page(ctx, tab); err == nil {
			h.e.saw(tab, p, false)
		}
		return err
	})
	return p, err
}

func (h handle) Navigate(ctx context.Context, tab, url string) (p Page, err error) {
	if err := h.s.CheckURL(ctx, url); err != nil {
		return Page{}, err
	}
	err = h.do(func(b Browser) error {
		if p, err = b.Navigate(ctx, tab, url); err == nil {
			h.e.saw(tab, p, true)
		}
		return err
	})
	return p, err
}

func (h handle) Snapshot(ctx context.Context, tab string, o SnapshotOptions) (sn Snapshot, err error) {
	if o.MaxNodes <= 0 || o.MaxNodes > h.s.cfg.SnapshotMaxNodes {
		o.MaxNodes = h.s.cfg.SnapshotMaxNodes
	}
	err = h.do(func(b Browser) error {
		if sn, err = b.Snapshot(ctx, tab, o); err != nil {
			return err
		}
		h.e.saw(tab, sn.Page, false)
		h.e.st.Lock()
		h.e.refs[sn.Page.Tab], h.e.cred[sn.Page.Tab] = set(sn.Refs), set(sn.Credential)
		h.e.st.Unlock()
		return nil
	})
	return sn, err
}

func (h handle) Screenshot(ctx context.Context, tab string, o ShotOptions) (img Image, err error) {
	err = h.do(func(b Browser) error { img, err = b.Screenshot(ctx, tab, o); return err })
	return img, err
}

func (h handle) Click(ctx context.Context, tab string, t Target) error {
	return h.act(ctx, tab, func() error { return h.target(tab, t) },
		func(b Browser) error { return b.Click(ctx, tab, t) })
}

func (h handle) Type(ctx context.Context, tab string, t Target, text string, submit bool) error {
	return h.act(ctx, tab, func() error {
		if err := h.target(tab, t); err != nil {
			return err
		}
		return h.s.credentialField(h.e, tab, t, text)
	}, func(b Browser) error { return b.Type(ctx, tab, t, text, submit) })
}

func (h handle) PressKey(ctx context.Context, tab, key string) error {
	return h.act(ctx, tab, func() error { return h.s.credentialKey(h.e, tab, key) },
		func(b Browser) error { return b.PressKey(ctx, tab, key) })
}

func (h handle) Scroll(ctx context.Context, tab string, t Target, dx, dy int) error {
	return h.act(ctx, tab, func() error { return h.target(tab, t) },
		func(b Browser) error { return b.Scroll(ctx, tab, t, dx, dy) })
}

func (h handle) WaitFor(ctx context.Context, tab string, c Condition) error {
	return h.do(func(b Browser) error { return b.WaitFor(ctx, tab, c) })
}

// Close closes the session's browser; the next For opens a fresh one.
func (h handle) Close(ctx context.Context) error {
	h.s.mu.Lock()
	var ref agent.Ref
	for r, e := range h.s.open {
		if e == h.e {
			ref = r
		}
	}
	h.s.mu.Unlock()
	return h.s.closeEntry(ctx, ref, h.e)
}
