package translate

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/language"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Service is translate.Service (x-recommendations-misc.md §6.1): the providers,
// saved results and new translations of reasoning paragraphs.
type Service struct {
	cfg       Config
	reg       *views.Registry
	h         views.Handle[Translations]
	providers *Providers
	// life is the service's lifetime: every send runs under it; Close ends it.
	life context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	inflight map[flightKey]*flight
}

// flightKey is one identity in one session: two requests for it share one
// attempt.
type flightKey struct {
	id       session.ID
	identity string
}

type flight struct {
	done chan struct{}
	text string
	err  error
	// seq is the request this flight logged, 0 until it is in the log; s.mu
	// guards it. Recover leaves that request to this flight to settle.
	seq event.Seq
}

// New registers the translations fold in reg and returns the service.
func New(reg *views.Registry, cfg Config) (*Service, error) {
	if reg == nil {
		return nil, errors.New("translate: the service needs the view registry")
	}
	h, err := views.Ensure(reg, Fold())
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg.withDefaults(), reg: reg, h: h, providers: NewProviders(), inflight: map[flightKey]*flight{}}
	s.life, s.stop = context.WithCancel(context.Background())
	return s, nil
}

// Registry is the providers registry components register their providers in.
func (s *Service) Registry() *Providers { return s.providers }

// Close cancels every send and waits until each has settled its outcome.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
}

// Providers lists every registered provider, whether it can be used now and,
// when not, why.
func (s *Service) Providers(ctx context.Context) []Status {
	var out []Status
	for _, p := range s.providers.List() {
		st := Status{ID: p.ID(), Class: p.Class(), Available: true}
		if c, ok := p.(Checker); ok {
			st.Available, st.Reason = c.Available(ctx)
		}
		out = append(out, st)
	}
	return out
}

// Fold is session s's translations fold.
func (s *Service) Fold(ctx context.Context, rs session.ReadSession) (Translations, error) {
	snap, err := s.reg.Read(ctx, rs, FoldKey)
	if err != nil {
		return Translations{}, err
	}
	return s.h.Get(snap)
}

// Lookup is the saved translation of f by sp in rs, ok false when any piece of
// it has none. It sends nothing.
func (s *Service) Lookup(ctx context.Context, rs session.ReadSession, f Fragment, sp Spec) (string, bool, error) {
	p, err := s.providers.Get(sp.Provider)
	if err != nil {
		return "", false, err
	}
	pieces, err := s.pieces(ctx, rs, f)
	if err != nil {
		return "", false, err
	}
	t, err := s.Fold(ctx, rs)
	if err != nil {
		return "", false, err
	}
	return saved(ctx, rs, t, p, pieces, sp)
}

// LookupBlock is Lookup for every paragraph of the reasoning block at seq: the
// saved translation by sp of each paragraph every piece of which has one, by
// paragraph index. Code, math and tables are never there. It reads the
// message and the translations fold once for the whole block, and sends
// nothing.
func (s *Service) LookupBlock(ctx context.Context, rs session.ReadSession, seq event.Seq, block int, sp Spec) (map[int]string, error) {
	p, err := s.providers.Get(sp.Provider)
	if err != nil {
		return nil, err
	}
	ps, err := s.paragraphs(ctx, rs, seq, block)
	if err != nil {
		return nil, err
	}
	t, err := s.Fold(ctx, rs)
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	for i, para := range ps {
		if para.Skip {
			continue
		}
		text, ok, err := saved(ctx, rs, t, p, Pieces(para.Text, s.cfg.MaxTextRunes), sp)
		if err != nil {
			return nil, err
		}
		if ok {
			out[i] = text
		}
	}
	return out, nil
}

// saved is the saved translation of pieces by p and sp in t, ok false when any
// piece has none.
func saved(ctx context.Context, rs session.ReadSession, t Translations, p Provider, pieces []string, sp Spec) (string, bool, error) {
	out := make([]string, len(pieces))
	for i, piece := range pieces {
		seq, ok := t.Done[Identity(piece, tag(sp.Source), tag(sp.Target), p.ID(), p.Recipe())]
		if !ok {
			return "", false, nil
		}
		var err error
		if out[i], err = savedText(ctx, rs, seq); err != nil {
			return "", false, err
		}
	}
	return strings.Join(out, " "), true, nil
}

// savedText reads the ok outcome at seq.
func savedText(ctx context.Context, rs session.ReadSession, seq event.Seq) (string, error) {
	evs, err := rs.Read(ctx, seq, 1)
	if err != nil {
		return "", err
	}
	if len(evs) != 1 {
		return "", herr.Newf(CodeFailed, "translate: outcome at seq %d is missing", seq)
	}
	p, err := OutcomeType.As(evs[0])
	if err != nil {
		return "", err
	}
	return p.Text, nil
}

// paragraphs reads the reasoning block at seq from its committed
// assistant/message event and splits it into paragraphs.
func (s *Service) paragraphs(ctx context.Context, rs session.ReadSession, seq event.Seq, block int) ([]Paragraph, error) {
	if seq >= rs.Durable() {
		return nil, herr.Newf(CodeInvalid, "translate: seq %d is not a committed event", seq)
	}
	evs, err := rs.Read(ctx, seq, 1)
	if err != nil {
		return nil, err
	}
	if len(evs) != 1 {
		return nil, herr.Newf(CodeInvalid, "translate: no event at seq %d", seq)
	}
	m, err := event.AssistantMessage.As(evs[0])
	if err != nil {
		return nil, herr.Wrap(CodeInvalid, err, "translate: not an assistant message")
	}
	blocks := m.Message.Blocks()
	if block < 0 || block >= len(blocks) || blocks[block].Kind != vocab.KindReasoning || blocks[block].Reasoning == nil {
		return nil, herr.Newf(CodeInvalid, "translate: block %d of seq %d is not reasoning", block, seq)
	}
	// A redacted block's text is the provider's, not the reader's: it is never
	// looked up or sent, whatever text it carries.
	if blocks[block].Reasoning.Redacted {
		return nil, herr.Newf(CodeNotTranslatable, "translate: block %d of seq %d is redacted reasoning", block, seq)
	}
	return Paragraphs(blocks[block].Reasoning.Text), nil
}

// pieces reads f's paragraph from its committed assistant/message event and
// splits it into the pieces one request each carries.
func (s *Service) pieces(ctx context.Context, rs session.ReadSession, f Fragment) ([]string, error) {
	ps, err := s.paragraphs(ctx, rs, f.Seq, f.Block)
	if err != nil {
		return nil, err
	}
	if f.Para < 0 || f.Para >= len(ps) {
		return nil, herr.Newf(CodeInvalid, "translate: block %d of seq %d has no paragraph %d", f.Block, f.Seq, f.Para)
	}
	if ps[f.Para].Skip {
		return nil, herr.New(CodeNotTranslatable, "translate: code, math and tables are not translated")
	}
	return Pieces(ps[f.Para].Text, s.cfg.MaxTextRunes), nil
}

// Translate is the translation of f by sp in sess, which this host holds for
// writing: a saved result is returned as Lookup does; otherwise, per piece,
// the request is logged and flushed, sent once, and settled by exactly one
// outcome. A failed send is translate/failed (or the provider's error); the
// original stays and nothing else is tried.
func (s *Service) Translate(ctx context.Context, sess session.Session, f Fragment, sp Spec) (string, error) {
	return s.translate(ctx, liveLog{sess}, f, sp)
}

// TranslateIn is Translate for session id whether this process drives it or
// nobody does (U-K2-13): a session live here is written as Translate writes
// it; a session nobody holds is read committed and written by RecordLogOnly's
// maintenance append, which creates no agent and runs no hook, so its request
// is durable before the send and its outcome follows it. A session another
// process holds is refused with session/held-elsewhere before anything is
// logged or sent.
func (s *Service) TranslateIn(ctx context.Context, sessions session.Service, id session.ID, f Fragment, sp Spec) (string, error) {
	if sess, ok := sessions.Get(id); ok {
		return s.Translate(ctx, sess, f, sp)
	}
	rs, done, err := sessions.OpenRead(ctx, id)
	if err != nil {
		return "", err
	}
	lg := &freeLog{ReadSession: rs, done: done, sessions: sessions}
	defer lg.close()
	return s.translate(ctx, lg, f, sp)
}

func (s *Service) translate(ctx context.Context, lg sessionLog, f Fragment, sp Spec) (string, error) {
	p, err := s.providers.Get(sp.Provider)
	if err != nil {
		return "", err
	}
	if sp.Target == language.Und {
		return "", herr.New(CodeInvalid, "translate: the target language is required")
	}
	// A saved result needs no send, so neither availability nor permit gates it.
	if text, ok, err := s.Lookup(ctx, lg, f, sp); err != nil || ok {
		return text, err
	}
	if c, ok := p.(Checker); ok {
		if ok, why := c.Available(ctx); !ok {
			return "", herr.Newf(CodeUnavailable, "translate: provider %q is not available: %s", p.ID(), why)
		}
	}
	pieces, err := s.pieces(ctx, lg, f)
	if err != nil {
		return "", err
	}
	out := make([]string, len(pieces))
	for i, piece := range pieces {
		rq := Request{Provider: p.ID(), Recipe: p.Recipe(), Source: tag(sp.Source), Target: tag(sp.Target), Fragment: f, Piece: i, Text: piece}
		if out[i], err = s.once(ctx, lg, p, rq, sp); err != nil {
			return "", err
		}
	}
	return strings.Join(out, " "), nil
}

// sessionLog is where a translation is written.
type sessionLog interface {
	session.ReadSession
	// record appends ds and makes them durable; appended reports whether the
	// first one is in the log (at seq), also when err is a failed flush. A
	// non-nil guard is checked against the session under the ownership the
	// append takes; its error refuses the append.
	record(ctx context.Context, guard func(context.Context, session.ReadSession) error, ds ...event.Draft) (seq event.Seq, appended bool, err error)
	// requestFrom rebuilds the model request the committed event at seq describes.
	requestFrom(seq event.Seq) (session.Request, error)
	// refresh makes what the log reads include everything committed so far.
	refresh(ctx context.Context) error
}

// liveLog is a session this process holds.
type liveLog struct{ session.Session }

// record on a session this process holds: no other process can append to it,
// and in this one only this service settles translation requests.
func (l liveLog) record(ctx context.Context, guard func(context.Context, session.ReadSession) error, ds ...event.Draft) (event.Seq, bool, error) {
	if guard != nil {
		if err := guard(ctx, l.Session); err != nil {
			return 0, false, err
		}
	}
	var first event.Seq
	for i, d := range ds {
		r, err := l.Append(ctx, d)
		if err != nil {
			return first, i > 0, err
		}
		if i == 0 {
			first = r.Seq
		}
	}
	_, err := l.Flush(ctx)
	return first, true, err
}

func (l liveLog) requestFrom(seq event.Seq) (session.Request, error) { return l.RequestFrom(seq) }

// refresh is nothing: a live session reads its own appends.
func (liveLog) refresh(context.Context) error { return nil }

// freeLog is a session nobody held when it was read: each record is one
// maintenance append (DH-D-SESSION-9) and a request is rebuilt from a fresh
// committed read. Its ReadSession is a committed snapshot, which does not see
// what this or an overlapping call has since appended until refresh replaces it.
type freeLog struct {
	session.ReadSession
	done     func()
	sessions session.Service
}

func (l *freeLog) refresh(ctx context.Context) error {
	rs, done, err := l.sessions.OpenRead(ctx, l.ID())
	if err != nil {
		return err
	}
	l.close()
	l.ReadSession, l.done = rs, done
	return nil
}

func (l *freeLog) close() {
	if l.done != nil {
		l.done()
		l.done = nil
	}
}

func (l *freeLog) record(ctx context.Context, guard func(context.Context, session.ReadSession) error, ds ...event.Draft) (event.Seq, bool, error) {
	out, err := l.sessions.RecordLogOnly(ctx, l.ID(), ds, session.LogOnlyOptions{Guard: guard})
	if err != nil {
		return 0, false, err
	}
	if out.Route != session.LogOnlyApplied || len(out.Receipts) == 0 {
		return 0, false, herr.Newf(CodeFailed, "translate: session %s took the change as %q, not applied", l.ID(), out.Route)
	}
	return out.Receipts[0].Seq, true, nil
}

func (l *freeLog) requestFrom(seq event.Seq) (session.Request, error) {
	rs, done, err := l.sessions.OpenRead(context.Background(), l.ID())
	if err != nil {
		return session.Request{}, err
	}
	defer done()
	rb, ok := rs.(session.RequestRebuilder)
	if !ok {
		return session.Request{}, herr.Newf(CodeFailed, "translate: session %s cannot rebuild a request from its log", l.ID())
	}
	return rb.RequestFrom(seq)
}

// once is one piece: the saved result, a send in flight for the same identity,
// or a new send.
func (s *Service) once(ctx context.Context, sess sessionLog, p Provider, rq Request, sp Spec) (string, error) {
	key := flightKey{id: sess.ID(), identity: rq.identity()}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", herr.New(CodeUnavailable, "translate: the service is closed")
	}
	if fl, ok := s.inflight[key]; ok {
		s.mu.Unlock()
		select {
		case <-fl.done:
			return fl.text, fl.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	fl := &flight{done: make(chan struct{})}
	s.inflight[key] = fl
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.inflight, key)
		s.mu.Unlock()
		close(fl.done)
		s.wg.Done()
	}()
	// A flight for this identity that settled before this one began is in the
	// log; a snapshot read earlier would miss it and send the identity again.
	if err := sess.refresh(ctx); err != nil {
		fl.err = err
		return "", err
	}
	t, err := s.Fold(ctx, sess)
	if err != nil {
		fl.err = err
		return "", err
	}
	if seq, ok := t.Done[key.identity]; ok {
		fl.text, fl.err = savedText(ctx, sess, seq)
		return fl.text, fl.err
	}
	fl.text, fl.err = s.send(ctx, sess, p, rq, sp, fl)
	return fl.text, fl.err
}

// send logs rq, flushes it, sends it and settles it; fl learns the request's seq.
func (s *Service) send(ctx context.Context, sess sessionLog, p Provider, base Request, sp Spec, fl *flight) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.life, cancel)()
	in := Input{Text: base.Text, Source: sp.Source, Target: sp.Target}
	if h, ok := sess.RequestHeader(); ok {
		in.Route = h.Route
	}
	rq, err := p.Prepare(in)
	if err != nil {
		return "", err
	}
	rq.Provider, rq.Recipe, rq.Source, rq.Target = base.Provider, base.Recipe, base.Source, base.Target
	rq.Fragment, rq.Piece, rq.Text = base.Fragment, base.Piece, base.Text
	d, err := RequestType.Draft(rq)
	if err != nil {
		return "", err
	}
	seq, appended, err := sess.record(ctx, nil, d)
	if !appended {
		return "", err
	}
	s.mu.Lock()
	fl.seq = seq
	s.mu.Unlock()
	start := time.Now()
	o := OutcomePayload{RequestSeq: seq}
	rq.Seq = seq
	if err == nil && rq.Route != "" {
		rq.Committed, err = sess.requestFrom(seq)
	}
	var text string
	var u Usage
	if err == nil {
		timeout := s.cfg.Timeout
		if tp, ok := p.(Timed); ok && tp.Timeout() > 0 {
			timeout = tp.Timeout()
		}
		sctx, scancel := context.WithTimeout(ctx, timeout)
		text, u, err = p.Send(sctx, rq)
		if err == nil && sctx.Err() != nil {
			err = sctx.Err()
		}
		scancel()
	}
	o.DurationMs, o.Usage, o.ServedBy = time.Since(start).Milliseconds(), u.Tokens, u.ServedBy
	text = strings.TrimSpace(text)
	var out error
	switch {
	case ctx.Err() != nil:
		o.Outcome, out = OutcomeCancelled, ctx.Err()
	case errors.Is(err, context.Canceled):
		// The provider's own consent ended in flight (a web sender's off-switch).
		o.Outcome, out = OutcomeCancelled, err
	case err != nil:
		o.Outcome, o.ErrorClass = OutcomeFailed, errorClass(err)
		out = herr.Wrap(CodeFailed, err, "translate: provider "+p.ID())
	case text == "":
		o.Outcome, o.ErrorClass = OutcomeFailed, "empty"
		out = herr.New(CodeFailed, "translate: provider "+p.ID()+" returned no text")
	default:
		o.Outcome, o.Text = OutcomeOK, text
	}
	// A host that took the session while this send was in flight may have
	// settled the request interrupted (Recover); settle then writes nothing and
	// the result is not reported as saved.
	if err := s.settle(context.WithoutCancel(ctx), sess, o); err != nil {
		return "", errors.Join(out, err)
	}
	return text, out
}

// settle appends one outcome per request in os, in one group, only when each
// request is still pending as the session stands under the append's ownership:
// a request another holder settled meanwhile gets no second outcome, and a
// session that cannot be read is not settled blind. Either is an error and
// nothing is appended.
func (s *Service) settle(ctx context.Context, sess sessionLog, os ...OutcomePayload) error {
	guard := func(ctx context.Context, rs session.ReadSession) error {
		t, err := s.Fold(ctx, rs)
		if err != nil {
			return herr.Wrap(CodeFailed, err, "translate: reading the session before settling")
		}
		for _, o := range os {
			if _, ok := t.Pending[o.RequestSeq]; !ok {
				return herr.Newf(CodeFailed, "translate: request %d is already settled", o.RequestSeq)
			}
		}
		if testHookBeforeSettle != nil {
			testHookBeforeSettle()
		}
		return nil
	}
	ds := make([]event.Draft, len(os))
	for i, o := range os {
		d, err := OutcomeType.Draft(o)
		if err != nil {
			return err
		}
		ds[i] = d
	}
	_, _, err := sess.record(ctx, guard, ds...)
	return err
}

// testHookBeforeSettle, set only by tests, runs after settle's pending check
// and before its append, under the append's ownership.
var testHookBeforeSettle func()

// errorClass is a failure's class, never its text.
func errorClass(err error) string {
	var f *vocab.Failure
	switch {
	case errors.As(err, &f):
		return string(f.Class)
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	if r, ok := herr.ReasonOf(err); ok {
		return string(r)
	}
	return "provider"
}

// Recover settles as interrupted every request of sess no outcome settled: the
// process that sent it stopped before it settled. It runs when this host takes
// the session, before any translation of its own. A request this service is
// still sending (TranslateIn into the session while nobody held it) is not
// interrupted: its own send settles it, so each request gets one outcome.
func (s *Service) Recover(ctx context.Context, sess session.Session) error {
	// s.mu is held across the fold so no flight ends between it and the check:
	// a flight settles before it leaves s.inflight, so one absent here has its
	// outcome in what the fold read.
	s.mu.Lock()
	t, err := s.Fold(ctx, sess)
	if err != nil || len(t.Pending) == 0 {
		s.mu.Unlock()
		return err
	}
	os := make([]OutcomePayload, 0, len(t.Pending))
	for seq, identity := range t.Pending {
		// A flight that has not logged its request yet may be this one.
		if fl, ok := s.inflight[flightKey{id: sess.ID(), identity: identity}]; ok && (fl.seq == 0 || fl.seq == seq) {
			continue
		}
		os = append(os, OutcomePayload{RequestSeq: seq, Outcome: OutcomeInterrupted})
	}
	s.mu.Unlock()
	if len(os) == 0 {
		return nil
	}
	slices.SortFunc(os, func(a, b OutcomePayload) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
	return s.settle(ctx, liveLog{sess}, os...)
}
