package computer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Config is computer.service's configuration (document-browser-computer.md
// §6.2). Entries are application identities (a bundle identifier, or an
// executable path or file name).
type Config struct {
	// AllowedSensitiveTargets are terminals and password managers the operator
	// lets the guard admit; the harness's own interface and the operating
	// system's credential and privacy prompts are refused regardless.
	AllowedSensitiveTargets []string `json:"allowedSensitiveTargets,omitempty"`
	// PreGrantedApps are applications an automation profile grants in
	// configuration: their calls follow the session's ordinary policy.
	PreGrantedApps []string `json:"preGrantedApps,omitempty"`
}

type configJSON Config

// MarshalJSON writes the fields as schema.Marshal does.
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON decodes strictly.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

// Validate refuses a blank identity and a pre-grant of the whole desktop.
func (c Config) Validate() error {
	for _, l := range [][]string{c.AllowedSensitiveTargets, c.PreGrantedApps} {
		for _, id := range l {
			if strings.TrimSpace(id) == "" || strings.TrimSpace(id) != id {
				return fmt.Errorf("computer.service: identity %q is blank or padded", id)
			}
		}
	}
	for _, id := range c.PreGrantedApps {
		if id == DesktopID {
			return errors.New("computer.service: preGrantedApps cannot grant the entire desktop")
		}
	}
	return nil
}

// Options builds a Seam.
type Options struct {
	Config Config
	// Self are the identities of the harness's own interface, refused as
	// targets (the dsh executable; its browser UI cannot be recognised).
	Self []string
}

// Seam is the Service: the slot, the desktop lease, each session's latest
// listing, the policy listener (Policy) and the guard (Guard).
type Seam struct {
	cfg  Config
	self []string

	mu      sync.Mutex
	idle    *sync.Cond // signalled when a call ends
	slot    *slot
	lease   agent.Ref // zero when free
	running int
	seen    map[agent.Ref]*listing
}

type slot struct {
	p       Provider
	info    Info
	closing bool
}

// listing is what one session last listed and snapshotted.
type listing struct {
	apps    map[AppID]App
	windows map[AppID]map[string]bool
	refs    map[WindowRef]map[string]bool
}

// New is a Seam with an empty slot.
func New(o Options) (*Seam, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	s := &Seam{cfg: o.Config, self: o.Self, seen: map[agent.Ref]*listing{}}
	s.idle = sync.NewCond(&s.mu)
	return s, nil
}

var _ Service = (*Seam)(nil)

// Register fills the slot; see Service.
func (s *Seam) Register(p Provider) (func(), error) {
	if p == nil {
		return nil, errors.New("computer: a nil provider cannot register")
	}
	info := p.Info()
	if info.Name == "" || strings.Contains(info.Name, ":") {
		return nil, fmt.Errorf("computer: provider name %q is empty or has a colon", info.Name)
	}
	if info.Targeting == "" {
		info.Targeting = TargetingWindow
	}
	if info.Targeting != TargetingWindow && info.Targeting != TargetingNone {
		return nil, herr.Newf(ReasonUnsupported, "computer: provider %q targets %q, not window or none", info.Name, info.Targeting)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slot != nil {
		return nil, fmt.Errorf("computer: the provider slot is held by %q; %q cannot register", s.slot.info.Name, info.Name)
	}
	sl := &slot{p: p, info: info}
	s.slot = sl
	var once sync.Once
	return func() { once.Do(func() { s.release(sl) }) }, nil
}

// release waits for every running call, closes the provider, then empties the
// slot, the lease and every listing: identifiers of the old provider mean
// nothing to the next.
func (s *Seam) release(sl *slot) {
	s.mu.Lock()
	sl.closing = true
	for s.running > 0 {
		s.idle.Wait()
	}
	s.mu.Unlock()
	_ = sl.p.Close(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slot == sl {
		s.slot, s.lease, s.seen = nil, agent.Ref{}, map[agent.Ref]*listing{}
	}
}

// Status reports the slot and the lease.
func (s *Seam) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{State: StateUnavailable}
	if !s.lease.IsZero() {
		st.LeaseHolder = s.lease.String()
	}
	switch {
	case s.slot == nil:
		st.Reason = NoProvider
	case s.slot.closing:
		st.Reason = fmt.Sprintf("the provider %q is closing", s.slot.info.Name)
	default:
		st.State, st.Unconfined = StateAvailable, true
	}
	if s.slot != nil {
		st.Provider, st.Version, st.Targeting = s.slot.info.Name, s.slot.info.Version, s.slot.info.Targeting
	}
	return st
}

// For checks the slot and takes the lease for session; see Service.
func (s *Seam) For(_ context.Context, session agent.Ref) (Desktop, error) {
	if session.IsZero() {
		return nil, errors.New("computer: the desktop is leased to one session, and none was named")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.acquire(session); err != nil {
		return nil, err
	}
	return desk{s, session}, nil
}

// acquire is the live slot with session holding the lease; s.mu is held.
func (s *Seam) acquire(session agent.Ref) (*slot, error) {
	if s.slot == nil || s.slot.closing {
		return nil, Unavailable(NoProvider)
	}
	if !s.lease.IsZero() && s.lease != session {
		return nil, herr.Newf(ReasonBusy, "the desktop is in use by session %s for its turn; try again after that turn ends", s.lease)
	}
	s.lease = session
	if s.seen[session] == nil {
		s.seen[session] = &listing{apps: map[AppID]App{}, windows: map[AppID]map[string]bool{}, refs: map[WindowRef]map[string]bool{}}
	}
	return s.slot, nil
}

// EndTurn releases session's lease, once its turn has ended.
func (s *Seam) EndTurn(session agent.Ref) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lease == session {
		s.lease = agent.Ref{}
	}
}

// Close releases session's lease and forgets its listing.
func (s *Seam) Close(session agent.Ref) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lease == session {
		s.lease = agent.Ref{}
	}
	delete(s.seen, session)
}

// desk is one session's Desktop.
type desk struct {
	s       *Seam
	session agent.Ref
}

// do runs f under the lease, with check (stale references, refused targets)
// first, against the provider registered now.
func (d desk) do(check func(l *listing, info Info) error, f func(p Provider, l *listing, info Info) error) error {
	s := d.s
	s.mu.Lock()
	sl, err := s.acquire(d.session)
	if err == nil && check != nil {
		err = check(s.seen[d.session], sl.info)
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	l := s.seen[d.session]
	s.running++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running--
		s.idle.Broadcast()
		s.mu.Unlock()
	}()
	return f(sl.p, l, sl.info)
}

// window is the check of a call on w: listed under its app, not refused, and
// (when t has one) a ref of the window's last snapshot. s.mu is held.
func (d desk) window(w WindowRef, t *Target) func(*listing, Info) error {
	return func(l *listing, _ Info) error {
		if err := d.s.listed(l, w); err != nil {
			return err
		}
		if t != nil && t.Ref != "" && !l.refs[w][t.Ref] {
			return herr.Newf(ReasonStaleReference, "ref %q is not in the window's last snapshot; take a snapshot and use a ref from it", t.Ref)
		}
		return nil
	}
}

func (d desk) Apps(ctx context.Context) (apps []App, err error) {
	err = d.do(nil, func(p Provider, l *listing, info Info) error {
		if info.Targeting == TargetingNone {
			apps = []App{{ID: DesktopID, Name: "the entire desktop, every application", Identity: DesktopID}}
		} else if apps, err = p.Apps(ctx); err != nil {
			return err
		}
		d.s.mu.Lock()
		defer d.s.mu.Unlock()
		l.apps, l.windows, l.refs = map[AppID]App{}, map[AppID]map[string]bool{}, map[WindowRef]map[string]bool{}
		for i, a := range apps {
			apps[i].Kind = d.s.kind(a)
			l.apps[a.ID] = apps[i]
		}
		return nil
	})
	return apps, err
}

func (d desk) Windows(ctx context.Context, app AppID) (ws []Window, err error) {
	err = d.do(func(l *listing, _ Info) error { return d.s.appListed(l, app) },
		func(p Provider, l *listing, info Info) error {
			if info.Targeting == TargetingNone {
				ws = []Window{{ID: DesktopID, Title: "the entire desktop"}}
			} else if ws, err = p.Windows(ctx, app); err != nil {
				return err
			}
			d.s.mu.Lock()
			defer d.s.mu.Unlock()
			set := map[string]bool{}
			for _, w := range ws {
				set[w.ID] = true
			}
			l.windows[app] = set
			return nil
		})
	return ws, err
}

func (d desk) Snapshot(ctx context.Context, w WindowRef, o SnapshotOptions) (t Tree, err error) {
	err = d.do(d.window(w, nil), func(p Provider, l *listing, _ Info) error {
		if t, err = p.Snapshot(ctx, w, o); err != nil {
			return err
		}
		d.s.mu.Lock()
		defer d.s.mu.Unlock()
		refs := map[string]bool{}
		for _, r := range t.Refs {
			refs[r] = true
		}
		l.refs[w] = refs
		return nil
	})
	return t, err
}

func (d desk) Screenshot(ctx context.Context, w WindowRef) (img Image, err error) {
	err = d.do(d.window(w, nil), func(p Provider, _ *listing, _ Info) error { img, err = p.Screenshot(ctx, w); return err })
	return img, err
}

func (d desk) Click(ctx context.Context, w WindowRef, t Target) error {
	return d.do(d.window(w, &t), func(p Provider, _ *listing, _ Info) error { return p.Click(ctx, w, t) })
}

func (d desk) Type(ctx context.Context, w WindowRef, t Target, text string) error {
	return d.do(d.window(w, &t), func(p Provider, _ *listing, _ Info) error { return p.Type(ctx, w, t, text) })
}

func (d desk) Key(ctx context.Context, w WindowRef, chord string) error {
	return d.do(d.window(w, nil), func(p Provider, _ *listing, _ Info) error { return p.Key(ctx, w, chord) })
}

func (d desk) Scroll(ctx context.Context, w WindowRef, t Target, dx, dy int) error {
	return d.do(d.window(w, &t), func(p Provider, _ *listing, _ Info) error { return p.Scroll(ctx, w, t, dx, dy) })
}
