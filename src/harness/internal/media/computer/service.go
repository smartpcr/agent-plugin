package computer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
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
	// LeaseFile is the desktop lease's lock file in the user's runtime
	// directory (DH-ADR-MEDIA-6 (d)): the holder keeps a kernel lock on it, so
	// the lease also holds between dsh processes, and a dead holder's lock
	// goes with its process. Empty keeps the lease within this process.
	LeaseFile string
	// Publish, when set, is called with the new Status after the slot or the
	// lease changes, outside the seam's lock.
	Publish func(Status)
}

// Seam is the Service: the slot, the desktop lease, each session's latest
// listing, the policy listener (Policy) and the guard (Guard).
type Seam struct {
	cfg       Config
	self      []string
	leaseFile string
	publish   func(Status)

	mu      sync.Mutex
	idle    *sync.Cond // signalled when a call ends
	slot    *slot
	lease   agent.Ref     // zero when free
	lock    *fsx.FileLock // the lease file's lock while lease is held
	changed bool          // the slot or the lease changed since the last publish
	running int
	seen    map[agent.Ref]*listing
}

type slot struct {
	p       Provider
	info    Info
	closing bool
	err     error      // the last Close's failure; the slot stays held
	closeMu sync.Mutex // one Close at a time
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
	s := &Seam{cfg: o.Config, self: o.Self, leaseFile: o.LeaseFile, publish: o.Publish, seen: map[agent.Ref]*listing{}}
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
	defer s.unlock()
	if s.slot != nil {
		if s.slot.err != nil {
			return nil, fmt.Errorf("computer: the provider %q was released but could not be closed (%v); %q cannot register until a retried release closes it",
				s.slot.info.Name, s.slot.err, info.Name)
		}
		return nil, fmt.Errorf("computer: the provider slot is held by %q; %q cannot register", s.slot.info.Name, info.Name)
	}
	sl := &slot{p: p, info: info}
	s.slot, s.changed = sl, true
	return func() { s.release(sl) }, nil
}

// release waits for every running call, closes the provider, then empties the
// slot, the lease and every listing: identifiers of the old provider mean
// nothing to the next. A failed Close keeps the slot held, closing, with the
// failure in Status: the provider may still be running, so no other registers
// over it. Calling release again retries the Close; after one succeeds it does
// nothing.
func (s *Seam) release(sl *slot) {
	sl.closeMu.Lock()
	defer sl.closeMu.Unlock()
	s.mu.Lock()
	if s.slot != sl {
		s.mu.Unlock()
		return
	}
	if !sl.closing {
		sl.closing, s.changed = true, true
	}
	for s.running > 0 {
		s.idle.Wait()
	}
	s.unlock()
	err := sl.p.Close(context.Background())
	s.mu.Lock()
	defer s.unlock()
	s.changed = true
	if sl.err = err; err != nil {
		return
	}
	s.slot, s.seen = nil, map[agent.Ref]*listing{}
	s.dropLease()
}

// unlock releases s.mu and then, when the slot or the lease changed while it
// was held, publishes the status.
func (s *Seam) unlock() {
	pub := s.changed && s.publish != nil
	var st Status
	if pub {
		st = s.status()
	}
	s.changed = false
	s.mu.Unlock()
	if pub {
		s.publish(st)
	}
}

// Status reports the slot and the lease.
func (s *Seam) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status()
}

// status is Status; s.mu is held.
func (s *Seam) status() Status {
	st := Status{State: StateUnavailable}
	if !s.lease.IsZero() {
		st.LeaseHolder = s.lease.String()
	}
	switch {
	case s.slot == nil:
		st.Reason = NoProvider
	case s.slot.err != nil:
		st.Reason = fmt.Sprintf("the provider %q could not be closed: %v; whether it still runs is uncertain, and releasing it again retries", s.slot.info.Name, s.slot.err)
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
	defer s.unlock()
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
	if err := s.take(session); err != nil {
		return nil, err
	}
	if s.seen[session] == nil {
		s.seen[session] = &listing{apps: map[AppID]App{}, windows: map[AppID]map[string]bool{}, refs: map[WindowRef]map[string]bool{}}
	}
	return s.slot, nil
}

// take gives session the lease: refused while another session of this process
// holds it, or another process holds the lease file's lock; s.mu is held.
func (s *Seam) take(session agent.Ref) error {
	if s.lease == session {
		return nil
	}
	if !s.lease.IsZero() {
		return busy("session " + s.lease.String())
	}
	if s.leaseFile != "" {
		l, err := fsx.TryLock(s.leaseFile)
		if errors.Is(err, fsx.ErrLocked) {
			return busy(s.otherProcess())
		}
		if err != nil {
			return herr.Wrap(ReasonUnavailable, err, "computer: the desktop lease cannot be taken")
		}
		// Only for the message of a contender; the lock alone is the lease.
		_ = os.WriteFile(s.leaseFile+holderSuffix, fmt.Appendf(nil, "pid %d, session %s", os.Getpid(), session), 0o600)
		s.lock = l
	}
	s.lease, s.changed = session, true
	return nil
}

// holderSuffix names the file beside the lease file in which the holder
// writes who it is.
const holderSuffix = ".holder"

// otherProcess names the other process holding the lease file's lock, as far
// as its holder file says.
func (s *Seam) otherProcess() string {
	b, err := os.ReadFile(s.leaseFile + holderSuffix)
	if h := strings.TrimSpace(string(b)); err == nil && h != "" && len(h) < 200 {
		return "another dsh process (" + h + ")"
	}
	return "another dsh process"
}

func busy(holder string) error {
	return herr.Newf(ReasonBusy, "the desktop is in use by %s for its turn; try again after that turn ends", holder)
}

// dropLease frees the lease and the lease file's lock; s.mu is held.
func (s *Seam) dropLease() {
	if s.lock != nil {
		_ = s.lock.Unlock()
		s.lock = nil
	}
	if !s.lease.IsZero() {
		s.lease, s.changed = agent.Ref{}, true
	}
}

// EndTurn releases the lease when id's session holds it: its turn/end has
// committed.
func (s *Seam) EndTurn(id session.ID) {
	s.mu.Lock()
	defer s.unlock()
	if s.lease.Session == id {
		s.dropLease()
	}
}

// Close releases the lease when id's session holds it, and forgets the
// session's listings: the session has closed.
func (s *Seam) Close(id session.ID) {
	s.mu.Lock()
	defer s.unlock()
	if s.lease.Session == id {
		s.dropLease()
	}
	for r := range s.seen {
		if r.Session == id {
			delete(s.seen, r)
		}
	}
}

// dispose releases the lease whoever holds it, unpublished: the seam is
// unloading with its fiber.
func (s *Seam) dispose() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropLease()
	s.changed = false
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
		s.unlock()
		return err
	}
	l := s.seen[d.session]
	s.running++
	s.unlock()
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
