package browser

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"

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
	if c.Mode == ModeAttach && c.AttachEndpoint == "" {
		return errors.New("browser.service: attach mode needs attachEndpoint")
	}
	for _, o := range c.PreGrantedOrigins {
		if canon, err := origin(o); err != nil || canon != o {
			return fmt.Errorf("browser.service: preGrantedOrigins entry %q is not one canonical origin", o)
		}
	}
	return nil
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
	return c
}

// Options builds a Seam.
type Options struct {
	Config Config
	// Resolve looks a host name up for the navigation guard. Nil judges literal
	// addresses only; the provider's own dialler still applies.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Seam is the Service: the slot, the session-to-browser table, the policy
// listener (Policy) and the guard (Guard).
type Seam struct {
	cfg     Config
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)

	mu      sync.Mutex
	slot    *slot
	open    map[agent.Ref]*entry
	opening int
}

type slot struct {
	p       Provider
	info    Info
	closing bool
}

// New is a Seam with an empty slot.
func New(o Options) (*Seam, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	return &Seam{cfg: o.Config.withDefaults(), resolve: o.Resolve, open: map[agent.Ref]*entry{}}, nil
}

var _ Service = (*Seam)(nil)

// Register fills the slot; see Service.
func (s *Seam) Register(p Provider) (func(), error) {
	if p == nil {
		return nil, errors.New("browser: a nil provider cannot register")
	}
	info := p.Info()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slot != nil {
		return nil, fmt.Errorf("browser: the provider slot is held by %q; %q cannot register", s.slot.info.Name, info.Name)
	}
	sl := &slot{p: p, info: info}
	s.slot = sl
	var once sync.Once
	return func() { once.Do(func() { s.release(sl) }) }, nil
}

// release closes every browser of sl, then empties the slot.
func (s *Seam) release(sl *slot) {
	s.mu.Lock()
	sl.closing = true
	s.mu.Unlock()
	s.CloseAll(context.Background())
	s.mu.Lock()
	if s.slot == sl {
		s.slot = nil
	}
	s.mu.Unlock()
}

// Status reports the slot.
func (s *Seam) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{State: StateUnavailable, Mode: s.cfg.Mode, Open: len(s.open)}
	switch {
	case s.slot == nil:
		st.Reason = "no browser-use provider is registered"
	case s.slot.closing:
		st.Reason = fmt.Sprintf("the provider %q is closing", s.slot.info.Name)
	default:
		st.State = StateAvailable
	}
	if s.slot != nil {
		st.Provider, st.Version = s.slot.info.Name, s.slot.info.Version
	}
	return st
}

// For opens session's browser on first use and returns the handle whose calls
// never overlap.
func (s *Seam) For(ctx context.Context, session agent.Ref) (Browser, error) {
	if session.IsZero() {
		return nil, errors.New("browser: a browser belongs to one session, and none was named")
	}
	s.mu.Lock()
	if e := s.open[session]; e != nil {
		s.mu.Unlock()
		return handle{s, e}, nil
	}
	sl := s.slot
	if sl == nil || sl.closing {
		s.mu.Unlock()
		return nil, Unavailable("no browser-use provider is registered")
	}
	if len(s.open)+s.opening >= s.cfg.MaxBrowsers {
		s.mu.Unlock()
		return nil, herr.Newf(ReasonBusy, "%d browsers are open, the most maxBrowsers allows; try again when a session ends", s.cfg.MaxBrowsers)
	}
	s.opening++
	s.mu.Unlock()

	b, err := sl.p.Open(ctx, OpenRequest{Session: session, Mode: s.cfg.Mode, Guard: s.CheckURL})
	s.mu.Lock()
	s.opening--
	if err != nil {
		s.mu.Unlock()
		if _, ok := herr.ReasonOf(err); ok {
			return nil, err
		}
		return nil, Unavailable(fmt.Sprintf("the provider %q could not open a browser (%v)", sl.info.Name, err))
	}
	if s.slot != sl || sl.closing || s.open[session] != nil {
		e := s.open[session]
		s.mu.Unlock()
		b.Close(context.WithoutCancel(ctx))
		if e == nil {
			return nil, Unavailable("the provider was released while the browser opened")
		}
		return handle{s, e}, nil
	}
	e := newEntry(b)
	s.open[session] = e
	s.mu.Unlock()
	return handle{s, e}, nil
}

// Close closes session's browser, after its running call, if one is open. The
// next For opens a fresh one.
func (s *Seam) Close(ctx context.Context, session agent.Ref) error {
	s.mu.Lock()
	e := s.open[session]
	delete(s.open, session)
	s.mu.Unlock()
	if e == nil {
		return nil
	}
	e.call.Lock()
	defer e.call.Unlock()
	e.closed = true
	return e.b.Close(ctx)
}

// CloseAll closes every open browser, after each one's running call.
func (s *Seam) CloseAll(ctx context.Context) {
	s.mu.Lock()
	refs := make([]agent.Ref, 0, len(s.open))
	for r := range s.open {
		refs = append(refs, r)
	}
	s.mu.Unlock()
	for _, r := range refs {
		s.Close(ctx, r)
	}
}

// entry is one session's browser: call serialises its calls; st guards what the
// service learnt from results, which the policy and guard read.
type entry struct {
	call   sync.Mutex
	b      Browser
	closed bool

	st       sync.Mutex
	active   string
	pages    map[string]Page
	refs     map[string]map[string]bool
	cred     map[string]map[string]bool
	signedIn map[string]bool
}

func newEntry(b Browser) *entry {
	return &entry{b: b, pages: map[string]Page{}, refs: map[string]map[string]bool{},
		cred: map[string]map[string]bool{}, signedIn: map[string]bool{}}
}

func (e *entry) tab(t string) string {
	if t == "" {
		return e.active
	}
	return t
}

// saw records p: the active tab when the call named none, the tab's page, and
// a signed-in origin. A navigation leaves the tab's refs stale.
func (e *entry) saw(asked string, p Page, navigated bool) {
	e.st.Lock()
	defer e.st.Unlock()
	if asked == "" && p.Tab != "" {
		e.active = p.Tab
	}
	e.pages[p.Tab] = p
	if navigated {
		delete(e.refs, p.Tab)
		delete(e.cred, p.Tab)
	}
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

// do runs f as the session's only call.
func (h handle) do(f func(b Browser) error) error {
	h.e.call.Lock()
	defer h.e.call.Unlock()
	if h.e.closed {
		return herr.New(ReasonLost, "the browser was closed; the next call opens a fresh one, without earlier pages or logins")
	}
	return f(h.e.b)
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
	return h.do(func(b Browser) error {
		if err := h.target(tab, t); err != nil {
			return err
		}
		return b.Click(ctx, tab, t)
	})
}

func (h handle) Type(ctx context.Context, tab string, t Target, text string, submit bool) error {
	return h.do(func(b Browser) error {
		if err := h.target(tab, t); err != nil {
			return err
		}
		if err := h.s.credentialField(h.e, tab, t); err != nil {
			return err
		}
		return b.Type(ctx, tab, t, text, submit)
	})
}

func (h handle) PressKey(ctx context.Context, tab, key string) error {
	return h.do(func(b Browser) error { return b.PressKey(ctx, tab, key) })
}

func (h handle) Scroll(ctx context.Context, tab string, t Target, dx, dy int) error {
	return h.do(func(b Browser) error {
		if err := h.target(tab, t); err != nil {
			return err
		}
		return b.Scroll(ctx, tab, t, dx, dy)
	})
}

func (h handle) WaitFor(ctx context.Context, tab string, c Condition) error {
	return h.do(func(b Browser) error { return b.WaitFor(ctx, tab, c) })
}

// Close closes the session's browser; the next For opens a fresh one.
func (h handle) Close(ctx context.Context) error {
	h.s.mu.Lock()
	for r, e := range h.s.open {
		if e == h.e {
			delete(h.s.open, r)
		}
	}
	h.s.mu.Unlock()
	h.e.call.Lock()
	defer h.e.call.Unlock()
	if h.e.closed {
		return nil
	}
	h.e.closed = true
	return h.e.b.Close(ctx)
}
