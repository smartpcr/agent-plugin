package upload

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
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
}

// Service is session.upload. It is safe for concurrent use.
type Service struct {
	o Options
	c Config
	h views.Handle[State]

	mu      sync.Mutex
	running map[session.ID]*run
	closed  bool
	cache   *computed
	wg      sync.WaitGroup

	// afterDelivered, when set (tests), runs after each delivered event.
	afterDelivered func(ctx context.Context, through event.Seq)
}

// run is one session's running uploader.
type run struct {
	stop context.CancelCauseFunc
	done chan struct{}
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
	h, err := views.Ensure(o.Folds, Fold())
	if err != nil {
		return nil, err
	}
	return &Service{o: o, c: o.Config.withDefaults(), h: h, running: map[session.ID]*run{}}, nil
}

// Status is the session's latest upload.
func (s *Service) Status(ctx context.Context, id session.ID) (State, error) {
	var st State
	err := s.reading(ctx, id, func(r session.ReadSession) error {
		var err error
		st, err = s.fold(ctx, r)
		return err
	})
	return st, err
}

// Preview fixes through and returns what Authorise would send: computed from
// events 0..through through the mounted redactors. It sends nothing.
func (s *Service) Preview(ctx context.Context, id session.ID, through event.Seq) (Preview, error) {
	rules := s.o.Redactors.rules()
	var c *computed
	var masked map[string]int
	err := s.reading(ctx, id, func(r session.ReadSession) error {
		var err error
		c, masked, err = s.compute(ctx, r, through, rules)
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
	c, err := s.matching(ctx, p, false)
	if err != nil {
		return nil, err
	}
	if page.Offset >= len(c.records) {
		return nil, nil
	}
	return append([]Record(nil), c.records[page.Offset:min(len(c.records), page.Offset+page.Limit)]...), nil
}

// matching returns p's records, recomputed when fresh is set or the cache
// holds another preview, and refuses when they no longer match p.
func (s *Service) matching(ctx context.Context, p Preview, fresh bool) (*computed, error) {
	rules := s.o.Redactors.rules()
	s.mu.Lock()
	c := s.cache
	s.mu.Unlock()
	if fresh || c == nil || c.id != p.Session || c.through != p.Through || c.fingerprint != fingerprint(rules) {
		err := s.reading(ctx, p.Session, func(r session.ReadSession) error {
			var err error
			c, _, err = s.compute(ctx, r, p.Through, rules)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	if c.fingerprint != p.Fingerprint || c.digest != p.Digest {
		return nil, herr.Newf(ReasonChanged, "upload: the preview of %s through %d no longer matches its records; preview again", p.Session, p.Through)
	}
	return c, nil
}

// compute redacts events 0..through of r with rules.
func (s *Service) compute(ctx context.Context, r session.ReadSession, through event.Seq, rules []Redactor) (*computed, map[string]int, error) {
	if through >= r.Len() {
		return nil, nil, herr.Newf(ReasonInvalid, "upload: through %d is past the session's last event %d", through, int64(r.Len())-1)
	}
	if int(through) >= s.c.MaxRecords {
		return nil, nil, herr.Newf(ReasonInvalid, "upload: through %d is over the %d records an upload may hold", through, s.c.MaxRecords)
	}
	c := &computed{id: r.ID(), through: through, fingerprint: fingerprint(rules)}
	masked := map[string]int{}
	for from := event.Seq(0); from <= through; {
		evs, err := r.Read(ctx, from, min(512, int(through-from)+1), session.WithCold())
		if err != nil {
			return nil, nil, err
		}
		if len(evs) == 0 {
			return nil, nil, herr.Newf(ReasonInvalid, "upload: the session has no event at %d", from)
		}
		for _, ev := range evs {
			if ev.Seq() > through {
				break
			}
			rec, by, err := redact(rules, Record{Seq: ev.Seq(), Type: ev.Type(), Time: ev.Time(), Payload: rawPayload(ev.Raw())})
			if err != nil {
				return nil, nil, err
			}
			for _, id := range by {
				masked[id]++
			}
			c.records = append(c.records, rec)
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	c.digest = Digest(c.records)
	return c, masked, nil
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
// when the redactors' fingerprint or the digest differs from p's; it refuses
// (upload/unavailable) when the sharing gate gives no session-upload permit,
// and (upload/busy) while another upload of the session runs. Nothing is sent
// before session-upload/authorised is appended.
func (s *Service) Authorise(ctx context.Context, p Preview) (State, error) {
	s.mu.Lock()
	busy := s.running[p.Session] != nil
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return State{}, herr.New(ReasonUnavailable, "upload: the service is closed")
	}
	if busy {
		return State{}, herr.Newf(ReasonBusy, "upload: an upload of %s is running", p.Session)
	}
	st, err := s.Status(ctx, p.Session)
	if err != nil {
		return State{}, err
	}
	if st.Active() {
		return st, herr.Newf(ReasonBusy, "upload: an upload of %s is authorised and not ended", p.Session)
	}
	c, err := s.matching(ctx, p, true)
	if err != nil {
		return State{}, err
	}
	var head event.Seq
	if err := s.reading(ctx, p.Session, func(r session.ReadSession) error { head = r.Len(); return nil }); err != nil {
		return State{}, err
	}
	permit, err := s.o.Gate.PermitFor(s.o.Owner, sharing.SessionUpload)
	if err != nil {
		return State{}, herr.Wrap(ReasonUnavailable, err, "upload: the session-upload sender is not on")
	}
	d, err := AuthorisedType.Draft(Authorised{Through: p.Through, Consent: head, Destination: permit.Destination(),
		Fingerprint: c.fingerprint, Digest: c.digest, Count: len(c.records)})
	if err == nil {
		err = s.append(p.Session, d)
	}
	if err != nil {
		permit.Release()
		return State{}, err
	}
	if err := s.start(p.Session, permit, c.records, 0); err != nil {
		return State{}, err
	}
	return s.Status(ctx, p.Session)
}

// Resume continues the session's authorised upload after a restart, from its
// watermark, only when the mounted redactors' fingerprint, the recomputed
// digest and the permit's destination still equal the authorised ones;
// otherwise it ends needs-reconfirmation and sends nothing. With the
// off-switch set it ends cancelled; with the sender off otherwise, unavailable.
// A session with no upload to resume, or one running here, is returned as is.
func (s *Service) Resume(ctx context.Context, id session.ID) (State, error) {
	s.mu.Lock()
	busy := s.running[id] != nil
	s.mu.Unlock()
	st, err := s.Status(ctx, id)
	if err != nil || busy || !st.Active() {
		return st, err
	}
	end := func(why EndReason) (State, error) {
		if err := s.end(id, why); err != nil {
			return st, err
		}
		return s.Status(ctx, id)
	}
	rules := s.o.Redactors.rules()
	var c *computed
	err = s.reading(ctx, id, func(r session.ReadSession) error {
		var err error
		c, _, err = s.compute(ctx, r, st.Through, rules)
		return err
	})
	if err != nil && herr.Kind(err) != ReasonRedactor {
		return st, err
	}
	if err != nil || c.fingerprint != st.Fingerprint || c.digest != st.Digest {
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
	if err := s.start(id, permit, c.records, st.Next); err != nil {
		return st, err
	}
	return st, nil
}

// Cancel ends the session's upload cancelled: a running uploader stops and
// sends nothing more; an authorised upload not running here is ended.
func (s *Service) Cancel(ctx context.Context, id session.ID) error {
	s.mu.Lock()
	r := s.running[id]
	s.mu.Unlock()
	if r != nil {
		r.stop(errCancelled)
		<-r.done
		return nil
	}
	st, err := s.Status(ctx, id)
	if err != nil {
		return err
	}
	if !st.Active() {
		return herr.Newf(ReasonNone, "upload: %s has no upload to cancel", id)
	}
	return s.end(id, Cancelled)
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

// start runs the uploader of records from the first with a seq of at least
// next.
func (s *Service) start(id session.ID, permit *sharing.Permit, records []Record, next event.Seq) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.running[id] != nil {
		permit.Release()
		return herr.Newf(ReasonBusy, "upload: %s cannot start an uploader now", id)
	}
	ctx, stop := context.WithCancelCause(permit.Context())
	r := &run{stop: stop, done: make(chan struct{})}
	s.running[id] = r
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(r.done)
		defer permit.Release()
		why := s.upload(ctx, id, permit, records, next)
		s.mu.Lock()
		delete(s.running, id)
		s.mu.Unlock()
		if why != "" {
			if err := s.end(id, why); err != nil {
				s.o.Logger.Warn("upload: the end was not recorded", "session", string(id), "reason", string(why), "err", err)
			}
		}
		stop(nil)
	}()
	return nil
}

// upload sends records from the first with a seq of at least next, a window
// of MaxBatchRecords at a time: it waits for the window's outcomes, appends
// session-upload/delivered through the contiguous delivered prefix, and
// retries what was not delivered after RetryBackoff, at most MaxAttempts
// windows in a row. It returns the reason to end with, or "" when Close
// stopped it.
func (s *Service) upload(ctx context.Context, id session.ID, permit *sharing.Permit, records []Record, next event.Seq) EndReason {
	i := 0
	for i < len(records) && records[i].Seq < next {
		i++
	}
	if i == len(records) {
		return Completed
	}
	quit := make(chan struct{})
	defer close(quit)
	outcomes := make(chan otlplog.Outcome, s.c.MaxBatchRecords+1)
	ch, err := s.o.Exporter.Open(permit, otlplog.Options{
		Endpoint: permit.Destination(), Scope: otlplog.Scope{Name: Name},
		Resource: func() []slog.Attr { return []slog.Attr{slog.String("dsh.session.id", string(id))} },
		MaxQueue: s.c.MaxBatchRecords, MaxBatchRecords: s.c.MaxBatchRecords, MaxRequestBytes: s.c.MaxRequestBytes,
		FlushInterval: s.c.FlushInterval, RequestTimeout: s.c.RequestTimeout, Logger: s.o.Logger,
		OnBatch: func(x otlplog.Outcome) {
			select {
			case outcomes <- x:
			case <-quit:
			}
		},
	})
	if err != nil {
		s.o.Logger.Warn("upload: the exporter refused the channel", "session", string(id), "err", herr.Kind(err))
		return s.stopped(ctx, Failed)
	}
	// Whatever is still queued when the uploader stops is discarded, not
	// drained: after a stop nothing more may leave.
	defer func() {
		done, cancel := context.WithCancel(context.Background())
		cancel()
		_ = ch.Shutdown(done)
	}()
	for attempts := 0; i < len(records); {
		end := min(len(records), i+s.c.MaxBatchRecords)
		pos := map[uint64]int{}
		for j := i; j < end; j++ {
			r := records[j]
			seq, ok := ch.Emit(otlplog.Record{EventName: "session-upload/record", Body: string(r.Canonical()), Time: time.UnixMilli(r.Time)})
			if seq == 0 {
				// Refused outright (over the request ceiling, or the channel
				// closed): this record can never be sent.
				s.o.Logger.Warn("upload: a record was refused by the exporter", "session", string(id), "seq", uint64(r.Seq))
				return s.stopped(ctx, Failed)
			}
			pos[seq] = j
			if !ok {
				break
			}
		}
		delivered := make([]bool, len(pos))
		for covered := 0; covered < len(pos); {
			select {
			case <-ctx.Done():
				return s.stopped(ctx, Cancelled)
			case x := <-outcomes:
				if x.Status == otlplog.Cancelled {
					return s.stopped(ctx, Cancelled)
				}
				for q := x.First; q <= x.Last && x.First > 0; q++ {
					if j, ok := pos[q]; ok {
						covered++
						delivered[j-i] = x.Status == otlplog.Delivered && x.Rejected == 0
					}
				}
			}
		}
		k := 0
		for k < len(delivered) && delivered[k] {
			k++
		}
		if k > 0 {
			through := records[i+k-1].Seq
			if err := s.append(id, mustDraft(DeliveredType.Draft(Delivered{Through: through}))); err != nil {
				s.o.Logger.Warn("upload: the watermark was not recorded", "session", string(id), "err", err)
				return s.stopped(ctx, Failed)
			}
			if s.afterDelivered != nil {
				s.afterDelivered(ctx, through)
			}
			i += k
		}
		if k == len(pos) {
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

// end appends session-upload/ended{why}.
func (s *Service) end(id session.ID, why EndReason) error {
	return s.append(id, mustDraft(EndedType.Draft(Ended{Reason: why})))
}

// append records d in session id's log and flushes it: an upload event is
// what a restart decides from.
func (s *Service) append(id session.ID, d event.Draft) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.o.Owner), s.c.AppendTimeout)
	defer cancel()
	if _, err := s.o.Sessions.RecordLogOnly(ctx, id, []event.Draft{d}, session.LogOnlyOptions{}); err != nil {
		return err
	}
	if sess, ok := s.o.Sessions.Get(id); ok {
		if _, err := sess.Flush(ctx); err != nil {
			return err
		}
	}
	return nil
}

// mustDraft unwraps a draft of a value the package built: only a broken
// invariant fails it.
func mustDraft(d event.Draft, err error) event.Draft {
	if err != nil {
		panic("upload: " + err.Error())
	}
	return d
}
