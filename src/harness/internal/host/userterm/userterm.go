// Package userterm is the person's terminals in the browser (DH-D-API-8, C150):
// one record per terminal under a session over the world terminal service. A
// terminal is published only once its backend started it, create is idempotent
// by the client's id, a closed id is remembered and refused, the latest live
// attachment alone types and resizes, and the reclamation clock runs only while
// no socket holds the terminal and it is confirmed idle at its prompt (api.md
// §3 "user terminal, hold", DH-ADR-API-7). A user terminal runs with the person's
// permissions, outside the agent sandbox, and feeds no model input.
//
// A terminal an agent shares (x.terminal.tools) is attached to under AgentID:
// watching it changes nothing, and the first thing a person types makes it
// theirs, a record like any other from then on (DH-ADR-XHOOKS-8).
package userterm

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	hsession "github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Key is the service key host.userterm provides.
var Key = cordis.NewServiceKey[*Service]("host.userterm")

// Reasons the service raises.
const (
	ReasonNotFound herr.Reason = "userterm/not-found"
	ReasonClosed   herr.Reason = "userterm/closed"
	ReasonCap      herr.Reason = "userterm/cap"
	ReasonBadID    herr.Reason = "userterm/bad-id"
	// ReasonSuperseded: a later attachment owns input and resize.
	ReasonSuperseded herr.Reason = "userterm/superseded"
	// ReasonShutdown: the service is closing every terminal.
	ReasonShutdown herr.Reason = "userterm/shutdown"
)

// Options tune the service; zero fields take the defaults.
type Options struct {
	// Type is the world terminal backend a terminal starts with.
	Type string
	// PerSession caps a session's open terminals (8).
	PerSession int
	// Reclaim is the confirmed idleness after which a terminal nobody holds is
	// closed (2h, upstream terminal-controller README :47).
	Reclaim time.Duration
	// Dir is a session's starting directory; nil or an error leaves the
	// backend's default.
	Dir func(session string) (string, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.PerSession <= 0 {
		o.PerSession = 8
	}
	if o.Reclaim <= 0 {
		o.Reclaim = 2 * time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Info is one terminal as the roster shows it.
type Info struct {
	ID     string `json:"id"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
	Holds  int    `json:"holds"`
	Exited bool   `json:"exited"`
	// Failed: closing its program failed; the record stays and the close is
	// retried at each sweep (api.md, "A terminal's cleanup fails").
	Failed bool `json:"failed,omitempty"`
	// Activity is the world's reading of what runs: "idle" at a prompt,
	// "busy", or "unknown".
	Activity string `json:"activity,omitempty"`
	// Title and Dir are what the terminal was opened with.
	Title string `json:"title,omitempty"`
	Dir   string `json:"dir,omitempty"`
	// Control is set on a terminal an agent opened: always "person" in List,
	// which has only the ones a person took over.
	Control string `json:"control,omitempty"`
}

// agentPrefix starts the id of an agent's terminal here; no client-chosen id
// holds a colon.
const agentPrefix = "agent:"

// AgentID is the id to attach to the agent terminal with the world id term.
func AgentID(term string) string { return agentPrefix + term }

// idPattern is a client-chosen terminal id.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type key struct{ session, id string }

type record struct {
	term  string          // the world terminal's id
	live  map[uint64]bool // the live attachments by generation; the highest owns input
	gen   uint64          // the last generation handed out
	seq   uint64          // the output seq the clock last saw
	quiet time.Time       // since when nobody held it and it was seen idle, unchanged
	// closing: a Close or Reclaim claimed it; no attach may take a hold. failed:
	// that close failed and the record waits for a retry.
	closing, failed bool
	// agent is the owner of a terminal an agent opened, "" for the person's
	// own; taken: the person typed into it and owns it now. An untaken record
	// exists only while somebody watches it.
	agent terminal.Owner
	taken bool
	// changed closes, and is replaced, when the owner or the size changes.
	changed chan struct{}
}

// bump tells the attachments the owner or the size changed; s.mu is held.
func (r *record) bump() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// watched reports whether r is an agent's terminal nobody took over: it is not
// the person's to list, close or reclaim. s.mu is held.
func (r *record) watched() bool { return r.agent != "" && !r.taken }

// owner is the live attachment generation that owns input; s.mu is held.
func (r *record) owner() uint64 {
	var top uint64
	for g := range r.live {
		top = max(top, g)
	}
	return top
}

// Service is the registry of user terminals.
type Service struct {
	terms *terminal.Service
	opts  Options

	// base ends with CloseAll, cancelling the backend starts still running.
	base context.Context
	stop context.CancelFunc

	mu       sync.Mutex
	recs     map[key]*record
	closed   map[key]time.Time // closed ids, by when; see remember
	opening  map[key]chan struct{}
	shutdown bool

	// claiming, when set, runs in Reclaim between choosing and claiming (tests).
	claiming func()
}

// New returns a service over terms.
func New(terms *terminal.Service, opts Options) *Service {
	base, stop := context.WithCancel(context.Background())
	return &Service{terms: terms, opts: opts.withDefaults(), base: base, stop: stop, recs: map[key]*record{}, closed: map[key]time.Time{}, opening: map[key]chan struct{}{}}
}

// owner is the world terminal owner of a session's user terminals: never an
// agent run's owner, so an agent cannot read or type into them.
func owner(session string) terminal.Owner { return terminal.Owner("user:" + session) }

// Create opens terminal id of session at size, or returns the open one: create
// is idempotent by id. A closed id is refused, as is one past the session's cap.
func (s *Service) Create(ctx context.Context, session, id string, size proc.Size) (Info, error) {
	if !idPattern.MatchString(id) {
		return Info{}, herr.Newf(ReasonBadID, "terminal id %q is not 1 to 64 letters, digits, - or _", id)
	}
	k := key{session, id}
	for {
		s.mu.Lock()
		if s.shutdown {
			s.mu.Unlock()
			return Info{}, herr.New(ReasonShutdown, "terminals are stopping")
		}
		if _, gone := s.closed[k]; gone {
			s.mu.Unlock()
			return Info{}, herr.Newf(ReasonClosed, "terminal %q was closed; open a new id", id)
		}
		if r, ok := s.recs[k]; ok {
			closing := r.closing
			s.mu.Unlock()
			if closing {
				return Info{}, herr.Newf(ReasonClosed, "terminal %q is being closed; open a new id", id)
			}
			return s.info(k, r)
		}
		wait, busy := s.opening[k]
		if !busy {
			if s.count(session) >= s.opts.PerSession {
				s.mu.Unlock()
				return Info{}, herr.Newf(ReasonCap, "session has %d terminals open, the most it may", s.opts.PerSession)
			}
			wait = make(chan struct{})
			s.opening[k] = wait
			s.mu.Unlock()
			return s.open(ctx, k, size, wait)
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return Info{}, context.Cause(ctx)
		}
	}
}

// count is session's terminals, open and opening, but for those an agent
// opened, so a take-over never meets the cap; s.mu is held.
func (s *Service) count(session string) int {
	n := 0
	for k, r := range s.recs {
		if k.session == session && r.agent == "" {
			n++
		}
	}
	for k := range s.opening {
		if k.session == session {
			n++
		}
	}
	return n
}

// open starts the backend and publishes the record only once it runs; a start
// CloseAll overtook is cancelled, and one that finishes anyway is closed.
func (s *Service) open(ctx context.Context, k key, size proc.Size, done chan struct{}) (Info, error) {
	defer func() {
		s.mu.Lock()
		delete(s.opening, k)
		s.mu.Unlock()
		close(done)
	}()
	req := terminal.StartRequest{Owner: owner(k.session), Size: size}
	if s.opts.Dir != nil {
		if dir, err := s.opts.Dir(k.session); err == nil {
			req.Dir = dir
		}
	}
	octx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.base, cancel)()
	ti, err := s.terms.Open(octx, s.opts.Type, req)
	if err != nil {
		if s.base.Err() != nil {
			return Info{}, herr.Wrap(ReasonShutdown, err, "terminals are stopping")
		}
		return Info{}, err
	}
	r := &record{term: ti.ID, live: map[uint64]bool{}, seq: ti.Seq, quiet: s.opts.Now(), changed: make(chan struct{})}
	s.mu.Lock()
	if s.shutdown {
		s.mu.Unlock()
		return Info{}, errors.Join(herr.New(ReasonShutdown, "terminals are stopping"), s.terms.Close(context.WithoutCancel(ctx), owner(k.session), ti.ID))
	}
	s.recs[k] = r
	s.mu.Unlock()
	return s.info(k, r)
}

// holder is the world owner r's terminal is used as.
func (s *Service) holder(k key, r *record) terminal.Owner {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.watched() {
		return r.agent
	}
	return owner(k.session)
}

// world is the world terminal behind r, if it is still listed.
func (s *Service) world(k key, r *record) (terminal.Info, bool) {
	for _, ti := range s.terms.List(s.holder(k, r)) {
		if ti.ID == r.term {
			return ti, true
		}
	}
	return terminal.Info{}, false
}

func (s *Service) info(k key, r *record) (Info, error) {
	ti, ok := s.world(k, r)
	if !ok {
		return Info{}, herr.Newf(ReasonNotFound, "terminal %q has ended", k.id)
	}
	s.mu.Lock()
	holds, failed := len(r.live), r.failed
	s.mu.Unlock()
	return Info{ID: k.id, Cols: ti.Size.Cols, Rows: ti.Size.Rows, Holds: holds, Exited: ti.Exited, Failed: failed, Activity: string(ti.Activity),
		Title: ti.Title, Dir: ti.Dir, Control: controlOf(ti)}, nil
}

// controlOf is who types into a shared terminal, "" for any other.
func controlOf(ti terminal.Info) string {
	switch {
	case !ti.Shared:
		return ""
	case ti.Control == terminal.ControlPerson:
		return ControlPerson
	}
	return ControlAgent
}

// Who types into a terminal an agent shares.
const (
	ControlAgent  = "agent"
	ControlPerson = "person"
)

func (s *Service) lookup(session, id string) (key, *record, error) {
	k := key{session, id}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[k]
	if !ok || r.watched() {
		if _, gone := s.closed[k]; gone {
			return k, nil, herr.Newf(ReasonClosed, "terminal %q was closed", id)
		}
		return k, nil, herr.Newf(ReasonNotFound, "no terminal %q", id)
	}
	return k, r, nil
}

// List is session's terminals by id.
func (s *Service) List(session string) []Info {
	s.mu.Lock()
	var ks []key
	for k, r := range s.recs {
		if k.session == session && !r.watched() {
			ks = append(ks, k)
		}
	}
	s.mu.Unlock()
	sort.Slice(ks, func(i, j int) bool { return ks[i].id < ks[j].id })
	out := make([]Info, 0, len(ks))
	for _, k := range ks {
		if _, r, err := s.lookup(k.session, k.id); err == nil {
			if in, err := s.info(k, r); err == nil {
				out = append(out, in)
			}
		}
	}
	return out
}

// Screen is the text of session's terminal id, scrollback included.
func (s *Service) Screen(session, id string) (string, error) {
	k, r, err := s.lookup(session, id)
	if err != nil {
		return "", err
	}
	text, _, err := s.terms.Read(owner(k.session), r.term)
	return text, err
}

// AgentTerm is a terminal an agent of the session opened. The page lists it and
// shows its screen; it types only into a shared one, which takes it over.
type AgentTerm struct {
	ID     string `json:"id"`
	Exited bool   `json:"exited"`
	// Seq is the output seq its screen reflects: it grows as the agent's
	// program writes.
	Seq uint64 `json:"seq"`
	// Control is ControlAgent or ControlPerson for a shared terminal, "" for a
	// view-only one (a shell tool's).
	Control string `json:"control,omitempty"`
	owner   terminal.Owner
}

// Agents is session's agent terminals by id: every terminal the world started
// for the session that is not the user's, and those a person took over.
func (s *Service) Agents(session string) []AgentTerm {
	var out []AgentTerm
	for _, i := range s.terms.OfSession(hsession.ID(session)) {
		if strings.HasPrefix(string(i.Owner), "user:") && !i.Shared {
			continue
		}
		out = append(out, AgentTerm{ID: i.ID, Exited: i.Exited, Seq: i.Seq, Control: controlOf(i), owner: i.Owner})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// AgentScreen is the screen text of session's agent terminal id; false when
// the session has no such agent terminal. Only the requested screen is read.
func (s *Service) AgentScreen(session, id string) (string, bool) {
	for _, i := range s.terms.OfSession(hsession.ID(session)) {
		if i.ID != id || strings.HasPrefix(string(i.Owner), "user:") {
			continue
		}
		text, _, err := s.terms.Read(i.Owner, id)
		return text, err == nil
	}
	return "", false
}

// Attached is one socket's hold on a terminal: its snapshot restores the
// screen, then its chunks follow in order. Only the latest live attachment
// types and resizes (api.md, Terminals); when it goes, the latest remaining one
// takes over.
type Attached struct {
	*terminal.Attachment
	s    *Service
	k    key
	r    *record
	gen  uint64
	once sync.Once
}

// watch is a record for the agent terminal k names, to file when the first
// watcher attaches; nil when k names none the session shares.
func (s *Service) watch(k key) *record {
	term, ok := strings.CutPrefix(k.id, agentPrefix)
	if !ok {
		return nil
	}
	for _, i := range s.terms.OfSession(hsession.ID(k.session)) {
		if i.ID == term && i.Shared && i.Control != terminal.ControlPerson {
			return &record{term: term, agent: i.Owner, live: map[uint64]bool{}, seq: i.Seq, quiet: s.opts.Now(), changed: make(chan struct{})}
		}
	}
	return nil
}

// Attach holds the terminal for one socket and makes it the input owner.
// Release ends the hold; the reclamation clock restarts when the last goes. An
// AgentID that names no shared terminal is ReasonClosed: its agent ended it.
func (s *Service) Attach(session, id string, limit int) (*Attached, error) {
	k := key{session, id}
	fresh := s.watch(k)
	// The hold is taken under mu while the record is still published, so a
	// Reclaim either claimed the terminal first (and this attach fails) or
	// sees the hold and leaves it.
	s.mu.Lock()
	if s.shutdown {
		s.mu.Unlock()
		return nil, herr.New(ReasonShutdown, "terminals are stopping")
	}
	r, ok := s.recs[k]
	_, gone := s.closed[k]
	if !ok && !gone && fresh != nil {
		r, ok = fresh, true
		s.recs[k] = r
	}
	switch {
	case ok && !r.closing:
	case ok || gone || strings.HasPrefix(id, agentPrefix):
		s.mu.Unlock()
		return nil, herr.Newf(ReasonClosed, "terminal %q was closed", id)
	default:
		s.mu.Unlock()
		return nil, herr.Newf(ReasonNotFound, "no terminal %q", id)
	}
	r.gen++
	gen := r.gen
	r.live[gen] = true
	r.bump()
	s.mu.Unlock()
	a, err := s.terms.Attach(s.holder(k, r), r.term, limit)
	if err != nil {
		s.drop(k, r, gen)
		if r.agent != "" && herr.Has(err, terminal.ReasonNotFound) {
			return nil, herr.Newf(ReasonClosed, "terminal %q was closed", id)
		}
		return nil, err
	}
	return &Attached{Attachment: a, s: s, k: k, r: r, gen: gen}, nil
}

// drop ends hold gen of r; the last watcher of an agent's terminal takes its
// record along.
func (s *Service) drop(k key, r *record, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(r.live, gen)
	if len(r.live) == 0 {
		r.quiet = s.opts.Now()
		if r.watched() && s.recs[k] == r {
			delete(s.recs, k)
		}
	}
	r.bump()
}

// Owns reports whether this attachment owns input and resize.
func (a *Attached) Owns() bool {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	return a.r.live[a.gen] && a.r.owner() == a.gen
}

func (a *Attached) owning() error {
	if a.gone() {
		return herr.Newf(ReasonClosed, "terminal %q was closed", a.k.id)
	}
	if !a.Owns() {
		return herr.Newf(ReasonSuperseded, "a later attachment of terminal %q owns its input", a.k.id)
	}
	return nil
}

// gone reports whether the terminal is being closed or was closed.
func (a *Attached) gone() bool {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	return a.s.recs[a.k] != a.r || a.r.closing
}

// ended is err, or ReasonClosed when a close ended the terminal under it: a
// keystroke or resize that races the close is told so, not the backend's
// error about a program that is no longer there.
func (a *Attached) ended(err error) error {
	if err != nil && (a.gone() || a.r.agent != "" && herr.Has(err, terminal.ReasonNotFound)) {
		return herr.Newf(ReasonClosed, "terminal %q was closed", a.k.id)
	}
	return err
}

// Input types p into the terminal, if this attachment owns input; once the
// terminal is closing, ReasonClosed. p is what a person typed: into an agent's
// terminal, it takes control first.
func (a *Attached) Input(p []byte) error {
	if err := a.owning(); err != nil || len(p) == 0 {
		return err
	}
	if err := a.takeControl(); err != nil {
		return a.ended(err)
	}
	return a.ended(a.s.terms.Input(owner(a.k.session), a.r.term, p))
}

// takeControl makes a terminal the agent controls the person's. The transfer
// and the record of it are one step under mu: CloseAll either finds the
// terminal among the person's or has refused the takeover, and no Release
// drops the record in between.
func (a *Attached) takeControl() error {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !a.r.watched():
		return nil
	case s.shutdown:
		return herr.New(ReasonShutdown, "terminals are stopping")
	case s.recs[a.k] != a.r || a.r.closing:
		return herr.Newf(ReasonClosed, "terminal %q was closed", a.k.id)
	}
	if err := s.terms.TakeOver(owner(a.k.session), a.r.term); err != nil {
		return err
	}
	a.r.taken = true
	a.r.bump()
	return nil
}

func (a *Attached) watching() bool {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	return a.r.watched()
}

// Report sends p, what the page's terminal reports of the pointer and the
// focus, as Input does; nobody typed it, so a terminal an agent controls does
// not get it and stays the agent's.
func (a *Attached) Report(p []byte) error {
	if a.watching() {
		return nil
	}
	return a.Input(p)
}

// Resize resizes the terminal, if this attachment owns input; once the
// terminal is closing, ReasonClosed. A terminal an agent controls keeps the
// agent's size.
func (a *Attached) Resize(size proc.Size) error {
	if err := a.owning(); err != nil || a.watching() {
		return err
	}
	if err := a.ended(a.s.terms.Resize(owner(a.k.session), a.r.term, size)); err != nil {
		return err
	}
	a.s.mu.Lock()
	a.r.bump()
	a.s.mu.Unlock()
	return nil
}

// Changed is closed when the owner or the size next changes; ask again for
// the change after.
func (a *Attached) Changed() <-chan struct{} {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	return a.r.changed
}

// View is whether this attachment owns input now, and the terminal's size.
func (a *Attached) View() (owner bool, size proc.Size) {
	if ti, ok := a.s.world(a.k, a.r); ok {
		size = ti.Size
	}
	return a.Owns(), size
}

// Control is ControlAgent or ControlPerson for a terminal an agent opened, ""
// for the person's own.
func (a *Attached) Control() string {
	switch {
	case a.r.agent == "":
		return ""
	case a.watching():
		return ControlAgent
	}
	return ControlPerson
}

// Release ends the hold and the attachment; it is safe to call twice.
func (a *Attached) Release() {
	a.once.Do(func() {
		a.Attachment.Close()
		a.s.drop(a.k, a.r, a.gen)
	})
}

// Close ends the terminal's program, awaits it and remembers the id as closed.
func (s *Service) Close(ctx context.Context, session, id string) error {
	k, r, err := s.lookup(session, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.recs[k] == r {
		r.closing = true
	}
	s.mu.Unlock()
	return s.finish(ctx, k, r)
}

// finish closes the claimed r's program. Only a close that succeeded forgets
// the record and remembers the id as closed; a failed one keeps it listed,
// marked failed, for the next sweep or Close to retry.
func (s *Service) finish(ctx context.Context, k key, r *record) error {
	err := s.terms.Close(ctx, owner(k.session), r.term)
	if err != nil && !herr.Has(err, terminal.ReasonNotFound) {
		s.mu.Lock()
		r.failed = true
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	if s.recs[k] == r {
		delete(s.recs, k)
		s.remember(k)
	}
	s.mu.Unlock()
	return nil
}

// maxClosed caps how many closed ids a session remembers.
const maxClosed = 256

// remember records k as closed; s.mu is held. A closed id is remembered for
// Options.Reclaim (Reclaim forgets older ones) and a session keeps at most
// maxClosed, the oldest forgotten first, so client-chosen ids cannot grow the
// set without bound.
func (s *Service) remember(k key) {
	s.closed[k] = s.opts.Now()
	var n int
	var oldest key
	var at time.Time
	for c, t := range s.closed {
		if c.session != k.session {
			continue
		}
		n++
		if n == 1 || t.Before(at) {
			oldest, at = c, t
		}
	}
	if n > maxClosed {
		delete(s.closed, oldest)
	}
}

// Forget drops what the service remembers of session's closed ids, for when
// the session is deleted.
func (s *Service) Forget(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.closed {
		if k.session == session {
			delete(s.closed, k)
		}
	}
}

// Reclaim closes every terminal nobody holds that has been confirmed idle at
// its prompt, its output unchanged, for Options.Reclaim, and every exited one
// nobody holds. Output the clock has not seen, a busy program, unknown activity
// (a shell with no observable prompt is never reclaimed) and a hold restart the
// clock. A terminal whose close failed is closed again. It returns what it
// closed, as session/id. It forgets ids closed longer than Options.Reclaim ago.
func (s *Service) Reclaim(ctx context.Context) ([]string, error) {
	now := s.opts.Now()
	s.mu.Lock()
	for k, t := range s.closed {
		if now.Sub(t) >= s.opts.Reclaim {
			delete(s.closed, k)
		}
	}
	recs := make(map[key]*record, len(s.recs))
	for k, r := range s.recs {
		if !r.watched() {
			recs[k] = r
		}
	}
	s.mu.Unlock()
	var due []key
	for k, r := range recs {
		ti, listed := s.world(k, r)
		s.mu.Lock()
		if listed && (ti.Seq != r.seq || ti.Activity != terminal.Idle) {
			r.seq, r.quiet = ti.Seq, now
		}
		free := len(r.live) == 0
		idle := free && now.Sub(r.quiet) >= s.opts.Reclaim
		retry := r.failed
		s.mu.Unlock()
		if retry || idle || (free && (!listed || ti.Exited)) {
			due = append(due, k)
		}
	}
	if s.claiming != nil {
		s.claiming()
	}
	var done []string
	var errs []error
	for _, k := range due {
		r := recs[k]
		// Claim under mu: a hold taken since the scan keeps the terminal, and
		// once claimed no attach can take one. A failed close is retried; one
		// still running elsewhere is left to it.
		s.mu.Lock()
		claimed := s.recs[k] == r && (r.failed || (!r.closing && len(r.live) == 0))
		if claimed {
			r.closing = true
		}
		s.mu.Unlock()
		if !claimed {
			continue
		}
		if err := s.finish(ctx, k, r); err != nil {
			errs = append(errs, err)
			continue
		}
		done = append(done, k.session+"/"+k.id)
	}
	sort.Strings(done)
	return done, errors.Join(errs...)
}

// CloseAll closes every terminal (the host stops): it refuses new ones,
// attachments and takeovers, cancels and awaits the starts still running, then
// closes what is open.
func (s *Service) CloseAll(ctx context.Context) error {
	s.mu.Lock()
	s.shutdown = true
	waits := make([]chan struct{}, 0, len(s.opening))
	for _, w := range s.opening {
		waits = append(waits, w)
	}
	s.mu.Unlock()
	s.stop()
	for _, w := range waits {
		select {
		case <-w:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	s.mu.Lock()
	var ks []key
	for k, r := range s.recs {
		if !r.watched() {
			ks = append(ks, k)
		}
	}
	s.mu.Unlock()
	var errs []error
	for _, k := range ks {
		errs = append(errs, s.Close(ctx, k.session, k.id))
	}
	return errors.Join(errs...)
}
