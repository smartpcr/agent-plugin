package upload

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Config is upload.Config (session-views.md §6.2). Whether uploads may happen
// at all, and where to, is the sharing gate's session-upload setting.
type Config struct {
	// MaxBatchRecords is the records in flight, and the most per request.
	MaxBatchRecords int
	// MaxRequestBytes is one request's uncompressed body bound.
	MaxRequestBytes int
	FlushInterval   time.Duration
	RequestTimeout  time.Duration
	// MaxAttempts is the windows in a row that may fail before the upload
	// ends failed; RetryBackoff is the wait between them.
	MaxAttempts  int
	RetryBackoff time.Duration
	// MaxRecords bounds a preview: a larger through is upload/invalid.
	MaxRecords int
	// AppendTimeout bounds each upload event's append.
	AppendTimeout time.Duration
}

// withDefaults fills c's zero fields.
func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	dur := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.MaxBatchRecords, 256)
	def(&c.MaxRequestBytes, otlplog.HardMaxRequestBytes)
	def(&c.MaxAttempts, 5)
	def(&c.MaxRecords, 100_000)
	dur(&c.FlushInterval, 50*time.Millisecond)
	dur(&c.RequestTimeout, 30*time.Second)
	dur(&c.RetryBackoff, time.Second)
	dur(&c.AppendTimeout, 30*time.Second)
	return c
}

// Options wire a Service.
type Options struct {
	Sessions  session.Service
	Folds     *views.Registry
	Gate      *sharing.Gate
	Exporter  *otlplog.Service
	Redactors *Registry
	// Owner bounds every permit and uploader; nil is context.Background.
	Owner  context.Context
	Config Config
	Logger *slog.Logger
	// Identity, when set, is the home's installation identifier: Authorise
	// creates it (Ensure, purpose session-upload) once it holds the permit and
	// before the consent is recorded, and its error refuses the upload.
	// session.upload always sets it; nil (library tests) creates none.
	Identity Identity
	// Leases, when set, is the directory of the per-session upload leases:
	// an operating-system lock on one file per session, held by every
	// reservation (Authorise, Resume, Cancel and the running uploader), so
	// only one process sharing the home decides and sends a session's upload.
	// The kernel drops a dead holder's lock. Every process on the home must
	// use the same directory; session.upload uses <home>/run/upload. ""
	// (library tests) reserves within this process only.
	Leases string
}

// Identity is the installation identifier service (*identity.Service is one).
type Identity interface {
	Current(ctx context.Context) (id string, ok bool, err error)
	Ensure(ctx context.Context, p identity.Purpose) (string, error)
}

// Installation is the home's installation identifier, or "" while it has none
// (authorising an upload creates it) or no identity service is set.
func (s *Service) Installation(ctx context.Context) string {
	if s.o.Identity == nil {
		return ""
	}
	id, ok, err := s.o.Identity.Current(ctx)
	if err != nil || !ok {
		return ""
	}
	return id
}

// Service is session.upload. It is safe for concurrent use.
type Service struct {
	o Options
	c Config
	h views.Handle[State]

	mu      sync.Mutex
	running map[session.ID]*run
	pending map[session.ID]unrecorded
	closed  bool
	cache   *computed
	wg      sync.WaitGroup

	// afterDelivered, when set (tests), runs after each delivered event.
	afterDelivered func(ctx context.Context, through event.Seq)
	// authorising, when set (tests), runs once Authorise holds the slot.
	authorising func()
}

// run is one session's reservation: an Authorise, Resume or Cancel in
// progress, or a running uploader. err is its end's persistence error; lease
// is its cross-process upload lease (nil without Options.Leases).
type run struct {
	ctx   context.Context
	done  chan struct{}
	err   error
	lease *fsx.FileLock

	mu      sync.Mutex
	cancels []context.CancelCauseFunc
}

// stop cancels the reservation and every context bound to it, at once.
func (r *run) stop(cause error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.cancels {
		c(cause)
	}
}

// bind returns a context under parent that r.stop also cancels: the uploader
// runs under the sharing permit's own context, so a withdrawn permit (the
// off-switch, a setting turned off) is seen by the exporter and egress
// synchronously, and Cancel and Close reach it as directly.
func (r *run) bind(parent context.Context) context.Context {
	ctx, cancel := context.WithCancelCause(parent)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancels = append(r.cancels, cancel)
	if r.ctx.Err() != nil {
		cancel(context.Cause(r.ctx))
	}
	return ctx
}

// unrecorded is an end that could not be recorded. req is the log-only request
// id under which it may still be applied: a retry files the end under the same
// id, so the store settles the same request instead of queuing a second end.
// req is "" when no request filed under it can still be applied.
type unrecorded struct {
	why EndReason
	req string
}

// computed is the last preview's records, so Records pages them without
// redacting the session again.
type computed struct {
	id          session.ID
	through     event.Seq
	fingerprint string
	digest      string
	records     []Record
}

// errClosed stops an uploader without ending its upload: Close, a kill.
var errClosed = errors.New("upload: service closed")

// errCancelled is Cancel's stop cause.
var errCancelled = errors.New("upload: cancelled")

// New returns the service and registers the upload fold in o.Folds.
func New(o Options) (*Service, error) {
	if o.Sessions == nil || o.Folds == nil || o.Gate == nil || o.Exporter == nil || o.Redactors == nil {
		return nil, herr.New(ReasonInvalid, "upload: the service needs sessions, folds, the sharing gate, the exporter and the redactors")
	}
	if o.Owner == nil {
		o.Owner = context.Background()
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Leases != "" {
		if err := os.MkdirAll(o.Leases, 0o700); err != nil {
			return nil, herr.Wrap(ReasonUnavailable, err, "upload: the upload lease directory")
		}
	}
	h, err := views.Ensure(o.Folds, Fold())
	if err != nil {
		return nil, err
	}
	return &Service{o: o, c: o.Config.withDefaults(), h: h, running: map[session.ID]*run{}, pending: map[session.ID]unrecorded{}}, nil
}

// Status is the session's latest upload.
func (s *Service) Status(ctx context.Context, id session.ID) (State, error) {
	var st State
	err := s.reading(ctx, id, func(r session.ReadSession) error {
		var err error
		st, err = s.fold(ctx, r)
		return err
	})
	if err == nil {
		st.Unrecorded, _ = s.pendingEnd(id)
	}
	return st, err
}

// Preview fixes through and returns what Authorise would send: computed from
// events 0..through through the mounted redactors. It sends nothing.
func (s *Service) Preview(ctx context.Context, id session.ID, through event.Seq) (Preview, error) {
	var c *computed
	var masked map[string]int
	err := s.reading(ctx, id, func(r session.ReadSession) error {
		var err error
		c, masked, _, err = s.compute(ctx, r, through)
		return err
	})
	if err != nil {
		return Preview{}, err
	}
	s.mu.Lock()
	s.cache = c
	s.mu.Unlock()
	p := Preview{Session: id, Through: through, Fingerprint: c.fingerprint, Digest: c.digest, Count: len(c.records), Masked: masked}
	for _, r := range c.records {
		p.Bytes += len(r.Canonical())
	}
	if n := len(c.records); n > 0 {
		p.First, p.Last = time.UnixMilli(c.records[0].Time).UTC(), time.UnixMilli(c.records[n-1].Time).UTC()
	}
	for _, st := range s.o.Gate.Senders() {
		if st.Kind == sharing.SessionUpload && st.State == sharing.StateOn {
			p.Destination = st.Endpoint
		}
	}
	return p, nil
}

// Latest is the preview of every event the session holds now: Preview through
// its last event. A session with no event is upload/invalid.
func (s *Service) Latest(ctx context.Context, id session.ID) (Preview, error) {
	var n event.Seq
	if err := s.reading(ctx, id, func(r session.ReadSession) error { n = r.Len(); return nil }); err != nil {
		return Preview{}, err
	}
	if n == 0 {
		return Preview{}, herr.Newf(ReasonInvalid, "upload: %s has no event to preview", id)
	}
	return s.Preview(ctx, id, n-1)
}

// Records returns page of the records p fixes: exactly what Authorise of p
// sends. A p whose fingerprint or digest no longer matches is
// upload/needs-reconfirmation.
func (s *Service) Records(ctx context.Context, p Preview, page Page) ([]Record, error) {
	if page.Offset < 0 || page.Limit < 0 {
		return nil, herr.New(ReasonInvalid, "upload: a negative page")
	}
	if page.Limit == 0 {
		page.Limit = DefaultPage
	}
	c, _, err := s.matching(ctx, p, false)
	if err != nil {
		return nil, err
	}
	if page.Offset >= len(c.records) {
		return nil, nil
	}
	return append([]Record(nil), c.records[page.Offset:min(len(c.records), page.Offset+page.Limit)]...), nil
}

// matching returns p's records, recomputed when fresh is set or the cache
// holds another preview, with the look at the store that masked them (empty for
// cached ones), and refuses when they no longer match p.
func (s *Service) matching(ctx context.Context, p Preview, fresh bool) (*computed, look, error) {
	var at look
	s.mu.Lock()
	c := s.cache
	s.mu.Unlock()
	if fresh || c == nil || c.id != p.Session || c.through != p.Through || c.fingerprint != s.o.Redactors.Fingerprint() {
		err := s.reading(ctx, p.Session, func(r session.ReadSession) error {
			var err error
			c, _, at, err = s.compute(ctx, r, p.Through)
			return err
		})
		if err != nil {
			return nil, at, err
		}
	}
	if c.fingerprint != p.Fingerprint || c.digest != p.Digest {
		return nil, at, herr.Newf(ReasonChanged, "upload: the preview of %s through %d no longer matches its records; preview again", p.Session, p.Through)
	}
	return c, at, nil
}

// compute is one pass: it redacts events 0..through of r with the redactors
// mounted now. It looks the secret store up once, before the first record, and
// masks every record with the snapshot it returns, so nothing that happens to
// the store during the pass changes a record.
func (s *Service) compute(ctx context.Context, r session.ReadSession, through event.Seq) (*computed, map[string]int, look, error) {
	at := s.o.Redactors.look()
	rules := s.o.Redactors.rules(at.known)
	if through >= r.Len() {
		return nil, nil, at, herr.Newf(ReasonInvalid, "upload: through %d is past the session's last event %d", through, int64(r.Len())-1)
	}
	if int(through) >= s.c.MaxRecords {
		return nil, nil, at, herr.Newf(ReasonInvalid, "upload: through %d is over the %d records an upload may hold", through, s.c.MaxRecords)
	}
	c := &computed{id: r.ID(), through: through, fingerprint: fingerprint(rules)}
	masked := map[string]int{}
	if err := eachEvent(ctx, r, through, func(ev event.Event) error {
		rec, by, err := redact(rules, Record{Seq: ev.Seq(), Type: ev.Type(), Time: ev.Time(), Payload: rawPayload(ev.Raw())})
		if err != nil {
			return err
		}
		for _, id := range by {
			masked[id]++
		}
		c.records = append(c.records, rec)
		return nil
	}); err != nil {
		return nil, nil, at, err
	}
	c.digest = Digest(c.records)
	return c, masked, at, nil
}

// eachEvent calls fn with events 0..through of r, in order.
func eachEvent(ctx context.Context, r session.ReadSession, through event.Seq, fn func(event.Event) error) error {
	for from := event.Seq(0); from <= through; {
		evs, err := r.Read(ctx, from, min(512, int(through-from)+1), session.WithCold())
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			return herr.Newf(ReasonInvalid, "upload: the session has no event at %d", from)
		}
		for _, ev := range evs {
			if ev.Seq() > through {
				break
			}
			if err := fn(ev); err != nil {
				return err
			}
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	return nil
}

func rawPayload(raw string) []byte {
	if raw == "" {
		return nil
	}
	return []byte(raw)
}

// reading runs fn over session id: this process's live session, or a
// read-only view of the stored log.
func (s *Service) reading(ctx context.Context, id session.ID, fn func(session.ReadSession) error) error {
	if sess, ok := s.o.Sessions.Get(id); ok {
		return fn(sess)
	}
	rd, done, err := s.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return err
	}
	defer done()
	return fn(rd)
}

func (s *Service) fold(ctx context.Context, r session.ReadSession) (State, error) {
	snap, err := s.o.Folds.Read(ctx, r, FoldKey)
	if err != nil {
		return State{}, err
	}
	return s.h.Get(snap)
}

// Authorise records the user's consent to send exactly p and starts the
// upload. It recomputes the records and refuses (upload/needs-reconfirmation)
// when the redactors' fingerprint or the digest differs from p's, or when the
// released values that stand in the records are others after the pass than the
// ones it masked; it refuses (upload/unavailable) when the sharing gate gives no
// session-upload permit, and (upload/busy) while another upload of the session runs, here or in
// another process holding its upload lease. Nothing is sent
// before session-upload/authorised is appended: a consent only queued for
// another process holding the session is refused upload/busy, one that failed
// to append upload/unavailable. When such a refused consent may still be
// applied later, its end (unavailable) is filed after it, so it never starts
// an upload, here or after a restart.
func (s *Service) Authorise(ctx context.Context, p Preview) (State, error) {
	r, err := s.reserve(p.Session)
	if err != nil {
		return State{}, err
	}
	started := false
	defer func() {
		if !started {
			s.release(p.Session, r, nil)
		}
	}()
	if s.authorising != nil {
		s.authorising()
	}
	if why, ok := s.pendingEnd(p.Session); ok {
		return State{}, herr.Newf(ReasonBusy, "upload: the %s end of %s's last upload is not recorded yet", why, p.Session)
	}
	st, err := s.Status(ctx, p.Session)
	if err != nil {
		return State{}, err
	}
	if st.Active() {
		return st, herr.Newf(ReasonBusy, "upload: an upload of %s is authorised and not ended", p.Session)
	}
	c, at, err := s.matching(ctx, p, true)
	if err != nil {
		return State{}, err
	}
	// The consent's cut-off, and the last look at the store for it: a value
	// released by now is masked in what is sent, or nothing is sent; one released
	// later is released after the consent.
	cut := s.o.Redactors.look()
	m, err := s.marks(ctx, p.Session, p.Through, at.known, cut.known)
	if err != nil {
		return State{}, err
	}
	if m[0].at != m[1].at {
		return State{}, herr.Newf(ReasonChanged, "upload: the secret values known in the records of %s changed while they were redacted; preview again", p.Session)
	}
	var head event.Seq
	if err := s.reading(ctx, p.Session, func(r session.ReadSession) error { head = r.Len(); return nil }); err != nil {
		return State{}, err
	}
	permit, err := s.o.Gate.PermitFor(s.o.Owner, sharing.SessionUpload)
	if err != nil {
		return State{}, herr.Wrap(ReasonUnavailable, err, "upload: the session-upload sender is not on")
	}
	if permit.Destination() != p.Destination {
		permit.Release()
		return State{}, herr.Newf(ReasonChanged, "upload: the destination is now %q, not the %q the preview showed; preview again", permit.Destination(), p.Destination)
	}
	if s.o.Identity != nil {
		if _, err := s.o.Identity.Ensure(ctx, identity.PurposeSessionUpload); err != nil {
			permit.Release()
			return State{}, herr.Wrap(ReasonUnavailable, err, "upload: no installation identifier")
		}
	}
	d, err := AuthorisedType.Draft(Authorised{Through: p.Through, Consent: head, Destination: permit.Destination(),
		Fingerprint: c.fingerprint, Digest: c.digest, Count: len(c.records), MaskedRefs: m[0].refs, MaskedAt: m[0].at})
	if err != nil {
		permit.Release()
		return State{}, err
	}
	if maybe, err := s.append(p.Session, d, newRequest()); err != nil {
		permit.Release()
		if maybe {
			// The refused consent may still be applied: its end, filed after
			// it, ends it before anything is sent.
			if eerr := s.end(p.Session, Unavailable); eerr != nil {
				s.o.Logger.Warn("upload: the end of a refused consent is not recorded yet; it is recorded before anything else for the session",
					"session", string(p.Session), "err", eerr)
			}
		}
		if herr.Has(err, ReasonBusy) {
			return State{}, err
		}
		return State{}, herr.Wrap(ReasonUnavailable, err, "upload: the consent was not recorded")
	}
	if err := s.start(p.Session, r, permit, c.records, 0); err != nil {
		return State{}, err
	}
	started = true
	return s.Status(ctx, p.Session)
}

// Resume continues the session's authorised upload after a restart, from its
// watermark, only when the mounted redactors' fingerprint, the recomputed
// digest, the places of the released secret values and the permit's destination
// still equal the authorised ones (recheck); otherwise it ends
// needs-reconfirmation and sends nothing. With the off-switch set it ends cancelled; with the sender off otherwise, unavailable.
// A session with no upload to resume, or one reserved here or by another
// process holding its upload lease, is returned as is.
func (s *Service) Resume(ctx context.Context, id session.ID) (State, error) {
	r, err := s.reserve(id)
	if herr.Has(err, ReasonBusy) {
		return s.Status(ctx, id)
	}
	if err != nil {
		return State{}, err
	}
	return s.resumeReserved(ctx, id, r)
}

// resumeReserved is Resume under r, session id's reservation, which it
// releases or hands to the uploader.
func (s *Service) resumeReserved(ctx context.Context, id session.ID, r *run) (State, error) {
	started := false
	var endErr error
	defer func() {
		if !started {
			s.release(id, r, endErr)
		}
	}()
	end := func(why EndReason) (State, error) {
		if endErr = s.end(id, why); endErr != nil {
			return State{}, endErr
		}
		return s.Status(ctx, id)
	}
	if why, ok := s.pendingEnd(id); ok {
		return end(why)
	}
	st, err := s.Status(ctx, id)
	if err != nil || !st.Active() {
		return st, err
	}
	c, why, err := s.recheck(ctx, id, st)
	if err != nil {
		return st, err
	}
	if why != "" {
		s.o.Logger.Warn("upload: an authorised upload is not resumed and needs to be confirmed again", "session", string(id), "why", why)
		return end(NeedsReconfirmation)
	}
	permit, err := s.o.Gate.PermitFor(s.o.Owner, sharing.SessionUpload)
	if err != nil {
		if herr.Has(err, sharing.ReasonOff) {
			return end(Cancelled)
		}
		return end(Unavailable)
	}
	if permit.Destination() != st.Destination {
		permit.Release()
		return end(NeedsReconfirmation)
	}
	if err := s.start(id, r, permit, c.records, st.Next); err != nil {
		return st, err
	}
	started = true
	return st, nil
}

// Cancel ends the session's upload cancelled: a running uploader stops and
// sends nothing more; an authorised upload not running here is ended. It
// returns nil only once the end is recorded: when the end cannot be appended
// it is upload/unrecorded, the upload stays authorised in the log, and this
// service records the end at the next Cancel or Resume instead of resuming.
// An upload another process holds the upload lease of is upload/busy: it is
// cancelled in that process.
func (s *Service) Cancel(ctx context.Context, id session.ID) error {
	s.mu.Lock()
	r := s.running[id]
	s.mu.Unlock()
	waited := r != nil
	if r != nil {
		r.stop(errCancelled)
		<-r.done
		if r.err != nil {
			return r.err
		}
	}
	r, err := s.reserve(id)
	if err != nil {
		return err
	}
	var endErr error
	defer func() { s.release(id, r, endErr) }()
	why, ok := s.pendingEnd(id)
	if !ok {
		st, err := s.Status(ctx, id)
		if err != nil {
			return err
		}
		if !st.Active() {
			if waited {
				return nil
			}
			return herr.Newf(ReasonNone, "upload: %s has no upload to cancel", id)
		}
		why = Cancelled
	}
	endErr = s.end(id, why)
	return endErr
}

// Close stops every uploader without ending its upload, as a kill would: the
// next Resume decides. It waits for them.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	for _, r := range s.running {
		r.stop(errClosed)
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// reserve claims session id's one lifecycle slot: Authorise, Resume, Cancel
// and the uploader run one at a time per session, from before their first
// check until their terminal event is recorded. With Options.Leases the slot
// is also the session's upload lease, so a reservation in another process
// sharing the home refuses it too (upload/busy).
func (s *Service) reserve(id session.ID) (*run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, herr.New(ReasonUnavailable, "upload: the service is closed")
	}
	if s.running[id] != nil {
		return nil, herr.Newf(ReasonBusy, "upload: an upload of %s is running", id)
	}
	var lease *fsx.FileLock
	if s.o.Leases != "" {
		var err error
		if lease, err = fsx.TryLock(s.leasePath(id)); errors.Is(err, fsx.ErrLocked) {
			return nil, herr.Newf(ReasonBusy, "upload: another process holds the upload of %s", id)
		} else if err != nil {
			return nil, herr.Wrap(ReasonUnavailable, err, "upload: the upload lease of "+string(id))
		}
	}
	ctx, stop := context.WithCancelCause(s.o.Owner)
	r := &run{ctx: ctx, cancels: []context.CancelCauseFunc{stop}, done: make(chan struct{}), lease: lease}
	s.running[id] = r
	return r, nil
}

// leasePath is session id's upload lease file: named by a digest of the id,
// so any id is one safe file name. The file stays after its lock is released:
// removing it could let two processes lock different files of one session.
func (s *Service) leasePath(id session.ID) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(s.o.Leases, hex.EncodeToString(sum[:16])+".lock")
}

// release frees r's slot and its upload lease; err is its terminal end's
// persistence error.
func (s *Service) release(id session.ID, r *run, err error) {
	s.mu.Lock()
	if s.running[id] == r {
		delete(s.running, id)
	}
	s.mu.Unlock()
	if r.lease != nil {
		if uerr := r.lease.Unlock(); uerr != nil {
			s.o.Logger.Warn("upload: releasing the upload lease", "session", string(id), "err", uerr)
		}
	}
	r.err = err
	r.stop(nil)
	close(r.done)
}

// idle is closed once session id has no reservation (tests wait on it).
func (s *Service) idle(id session.ID) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.running[id]; r != nil {
		return r.done
	}
	done := make(chan struct{})
	close(done)
	return done
}

// pendingEnd is the end an earlier stop of id could not record.
func (s *Service) pendingEnd(id session.ID) (EndReason, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.pending[id]
	return u.why, ok
}

// runPermit is the permit the exporter channel holds: its context ends when
// the sharing permit is withdrawn and when the run is stopped (Cancel,
// Close), so a stopped uploader's queued records are discarded at once.
type runPermit struct {
	*sharing.Permit
	ctx context.Context
}

func (p runPermit) Context() context.Context { return p.ctx }

// start runs the uploader of records from the first with a seq of at least
// next under r, which it releases once the upload's end is recorded.
func (s *Service) start(id session.ID, r *run, permit *sharing.Permit, records []Record, next event.Seq) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		permit.Release()
		return herr.Newf(ReasonUnavailable, "upload: the service closed before %s's uploader started", id)
	}
	ctx := r.bind(permit.Context())
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		why := s.upload(ctx, id, runPermit{Permit: permit, ctx: ctx}, records, next)
		permit.Release()
		var err error
		if why != "" {
			if err = s.end(id, why); err != nil {
				s.o.Logger.Warn("upload: the end was not recorded; it is recorded before anything else for the session",
					"session", string(id), "reason", string(why), "err", err)
			}
		}
		s.release(id, r, err)
	}()
	return nil
}

// upload sends records from the first with a seq of at least next, a window
// of MaxBatchRecords at a time: it waits for the window's outcomes, appends
// session-upload/delivered through the contiguous delivered prefix, and
// retries what was not delivered after RetryBackoff, at most MaxAttempts
// windows in a row. It returns the reason to end with, or "" when Close
// stopped it.
func (s *Service) upload(ctx context.Context, id session.ID, permit runPermit, records []Record, next event.Seq) EndReason {
	i := 0
	for i < len(records) && records[i].Seq < next {
		i++
	}
	for attempts := 0; i < len(records); {
		k, n, why, stop := s.window(ctx, id, permit, records[i:min(len(records), i+s.c.MaxBatchRecords)])
		if k > 0 {
			through := records[i+k-1].Seq
			if _, err := s.append(id, mustDraft(DeliveredType.Draft(Delivered{Through: through})), newRequest()); err != nil {
				s.o.Logger.Warn("upload: the watermark was not recorded", "session", string(id), "err", err)
				return s.stopped(ctx, Failed)
			}
			if s.afterDelivered != nil {
				s.afterDelivered(ctx, through)
			}
			i += k
		}
		if stop {
			return why
		}
		if k == n {
			attempts = 0
			continue
		}
		if attempts++; attempts >= s.c.MaxAttempts {
			return s.stopped(ctx, Failed)
		}
		select {
		case <-ctx.Done():
			return s.stopped(ctx, Cancelled)
		case <-time.After(s.c.RetryBackoff):
		}
	}
	return Completed
}

// errWindowFailed ends a window's channel at its first outcome that is not a
// full delivery.
var errWindowFailed = errors.New("upload: a request of the window was not delivered")

// window sends recs on an exporter channel of its own and reports how many of
// them, from the first, were delivered (k) and how many it emitted (n); stop
// is true, with the reason to end with, when the upload must end (after the
// watermark through recs[k-1] is recorded, when k > 0). The
// exporter may split the window into several requests. Its first outcome that
// is not a full delivery ends the channel's context inside OnBatch, which the
// channel runs before it takes its next request, so no request after an
// undelivered one leaves and the retry from recs[k] never resends a delivered
// record. A request the collector accepted in part (partialSuccess) is
// ambiguous: the answer counts the rejected records but does not name them,
// so a retry could resend ones it accepted. Such a window stops the upload,
// failed, and that request is never sent again.
func (s *Service) window(ctx context.Context, id session.ID, permit runPermit, recs []Record) (k, n int, why EndReason, stop bool) {
	wctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)
	quit := make(chan struct{})
	defer close(quit)
	outcomes := make(chan otlplog.Outcome, len(recs)+1)
	ch, err := s.o.Exporter.Open(runPermit{Permit: permit.Permit, ctx: wctx}, otlplog.Options{
		Endpoint: permit.Destination(), Scope: otlplog.Scope{Name: Name},
		Resource: func() []slog.Attr { return []slog.Attr{slog.String("dsh.session.id", string(id))} },
		MaxQueue: s.c.MaxBatchRecords, MaxBatchRecords: s.c.MaxBatchRecords, MaxRequestBytes: s.c.MaxRequestBytes,
		FlushInterval: s.c.FlushInterval, RequestTimeout: s.c.RequestTimeout, Logger: s.o.Logger,
		OnBatch: func(x otlplog.Outcome) {
			if x.Status != otlplog.Delivered || x.Rejected > 0 {
				fail(errWindowFailed)
			}
			select {
			case outcomes <- x:
			case <-quit:
			}
		},
	})
	if err != nil {
		s.o.Logger.Warn("upload: the exporter refused the channel", "session", string(id), "err", herr.Kind(err))
		return 0, 0, s.stopped(ctx, Failed), true
	}
	// Whatever is still queued when the window ends is discarded, not
	// drained: after a stop or a failed request nothing more may leave.
	defer func() {
		done, cancel := context.WithCancel(context.Background())
		cancel()
		_ = ch.Shutdown(done)
	}()
	pos := map[uint64]int{}
	for j, r := range recs {
		if ctx.Err() != nil {
			return 0, 0, s.stopped(ctx, Cancelled), true
		}
		if wctx.Err() != nil {
			break
		}
		seq, ok := ch.Emit(otlplog.Record{EventName: "session-upload/record", Body: string(r.Canonical()), Time: time.UnixMilli(r.Time)})
		if seq == 0 {
			if ctx.Err() == nil && wctx.Err() != nil {
				// An earlier request of this window was not delivered.
				break
			}
			// Refused outright (over the request ceiling, or the channel
			// closed): this record can never be sent.
			s.o.Logger.Warn("upload: a record was refused by the exporter", "session", string(id), "seq", uint64(r.Seq))
			return 0, 0, s.stopped(ctx, Failed), true
		}
		pos[seq] = j
		if !ok {
			break
		}
	}
	delivered := make([]bool, len(pos))
	partial := false
	for covered := 0; covered < len(pos); {
		select {
		case <-ctx.Done():
			return 0, 0, s.stopped(ctx, Cancelled), true
		case x := <-outcomes:
			if x.Status == otlplog.Cancelled && ctx.Err() != nil {
				return 0, 0, s.stopped(ctx, Cancelled), true
			}
			partial = partial || (x.Status == otlplog.Delivered && x.Rejected > 0)
			for q := x.First; q <= x.Last && x.First > 0; q++ {
				if j, ok := pos[q]; ok {
					covered++
					delivered[j] = x.Status == otlplog.Delivered && x.Rejected == 0
				}
			}
		}
	}
	for k < len(delivered) && delivered[k] {
		k++
	}
	if partial {
		s.o.Logger.Warn("upload: the collector accepted a request in part; it is not resent", "session", string(id))
		return k, len(pos), s.stopped(ctx, Failed), true
	}
	return k, len(pos), "", false
}

// stopped is the end reason of an uploader whose ctx may have ended: "" for
// Close, Cancelled for Cancel or a withdrawn permit, else why.
func (s *Service) stopped(ctx context.Context, why EndReason) EndReason {
	if ctx.Err() == nil {
		return why
	}
	if errors.Is(context.Cause(ctx), errClosed) {
		return ""
	}
	return Cancelled
}

// end appends session-upload/ended{why}. When the append fails the end is
// kept pending, so this service records it before anything else for id; a
// retry reuses the request id of an end that may still be applied, so the
// store settles that request rather than queuing another end.
func (s *Service) end(id session.ID, why EndReason) error {
	s.mu.Lock()
	u, ok := s.pending[id]
	s.mu.Unlock()
	reused := ok && u.why == why && u.req != ""
	if !reused {
		u = unrecorded{why: why, req: newRequest()}
	}
	d := mustDraft(EndedType.Draft(Ended{Reason: why}))
	maybe, err := s.append(id, d, u.req)
	if err != nil && !maybe && reused {
		// The earlier filing was settled without being applied: file anew.
		u.req = newRequest()
		maybe, err = s.append(id, d, u.req)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if !maybe {
			u.req = ""
		}
		s.pending[id] = u
		return herr.Wrap(ReasonUnrecorded, err, "upload: the upload's end ("+string(why)+") was not recorded")
	}
	delete(s.pending, id)
	return nil
}

// append records d in session id's log under log-only request req and flushes
// it: an upload event is what a restart decides from. Only an event applied
// and flushed is recorded; any other outcome is an error, upload/busy when the
// event is queued for another process holding the session. maybe reports,
// with an error, that the event may still be applied later (it is queued, or
// filed before the append failed, or applied but not flushed), so a retry must
// reuse req.
func (s *Service) append(id session.ID, d event.Draft, req string) (maybe bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.o.Owner), s.c.AppendTimeout)
	defer cancel()
	out, err := s.o.Sessions.RecordLogOnly(ctx, id, []event.Draft{d}, session.LogOnlyOptions{Request: req})
	switch {
	case out.Route == session.LogOnlyRefused || out.Route == session.LogOnlyExpired:
		if err == nil {
			err = herr.Newf(ReasonUnavailable, "upload: the %s event of %s was %s", d.Type(), id, out.Route)
		}
		return false, err
	case err != nil:
		return out.Request != "", err
	case out.Route != session.LogOnlyApplied:
		return true, herr.Newf(ReasonBusy, "upload: another process holds %s; its %s event is %s, not recorded", id, d.Type(), out.Route)
	}
	if sess, ok := s.o.Sessions.Get(id); ok {
		if _, err := sess.Flush(ctx); err != nil {
			return true, err
		}
	}
	return false, nil
}

// newRequest is a fresh log-only request id for one upload event.
func newRequest() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "upload_" + hex.EncodeToString(b[:])
}

// mustDraft unwraps a draft of a value the package built: only a broken
// invariant fails it.
func mustDraft(d event.Draft, err error) event.Draft {
	if err != nil {
		panic("upload: " + err.Error())
	}
	return d
}
