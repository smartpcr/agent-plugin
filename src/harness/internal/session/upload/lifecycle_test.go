package upload

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A second Authorise while the first holds the session's slot is refused
// busy, and only the first preview's prefix is authorised and sent.
func TestConcurrentAuthoriseOneWins(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 30)
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 8})
	first, err := svc.Preview(bg, r.sess.ID(), 20)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Preview(bg, r.sess.ID(), 10)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	svc.authorising = func() {
		close(entered)
		<-release
	}
	result := make(chan error, 1)
	go func() {
		_, err := svc.Authorise(bg, first)
		result <- err
	}()
	<-entered
	if _, err := svc.Authorise(bg, second); !herr.Has(err, ReasonBusy) {
		t.Fatalf("the concurrent Authorise: %v, want busy", err)
	}
	if st, err := svc.Resume(bg, r.sess.ID()); err != nil || st.Active() {
		t.Fatalf("Resume during the reservation: %+v %v", st, err)
	}
	unblock()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	st := waitEnded(t, svc, r.sess.ID())
	got := received(t, r.sink)
	if st.Reason != Completed || st.Through != 20 || st.Digest != first.Digest || Digest(got) != first.Digest {
		t.Fatalf("state %+v; received %d records", st, len(got))
	}
}

// Cancel between acknowledged windows: the window already delivered stays
// delivered, nothing more is queued or sent, and the end is recorded before
// Cancel returns.
func TestCancelBetweenWindowsSendsNothingMore(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 40)
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 10})
	acked := make(chan struct{})
	svc.afterDelivered = func(ctx context.Context, _ event.Seq) {
		close(acked)
		<-ctx.Done()
	}
	p, err := svc.Preview(bg, r.sess.ID(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	<-acked
	if err := svc.Cancel(bg, r.sess.ID()); err != nil {
		t.Fatal(err)
	}
	st, err := svc.Status(bg, r.sess.ID())
	if err != nil || st.Reason != Cancelled || st.Next != 10 || r.sink.Count() != 1 {
		t.Fatalf("state %+v %v, %d requests", st, err, r.sink.Count())
	}
}

// Cancel of a window still queued in the exporter discards it: the run's
// cancellation reaches the channel, so nothing leaves.
func TestCancelDiscardsTheQueuedWindow(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 20)
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 64, FlushInterval: time.Hour})
	p, err := svc.Preview(bg, r.sess.ID(), 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	if err := svc.Cancel(bg, r.sess.ID()); err != nil {
		t.Fatal(err)
	}
	if st, _ := svc.Status(bg, r.sess.ID()); st.Reason != Cancelled || r.sink.Count() != 0 {
		t.Fatalf("state %+v, %d requests", st, r.sink.Count())
	}
}

// An endpoint changed after Preview is not the destination the user
// confirmed: Authorise refuses needs-reconfirmation and neither sink gets a
// request.
func TestAuthoriseBindsThePreviewDestination(t *testing.T) {
	r := newRig(t)
	other := uploadsink.New(t)
	r.exporter = otlplog.New(egresstest.New(t, r.sink.Origin(), other.Origin()).Service())
	r.appendNotes(t, 0, 10)
	svc := r.service(t, NewRegistry(nil), Config{})
	p, err := svc.Preview(bg, r.sess.ID(), 5)
	if err != nil {
		t.Fatal(err)
	}
	r.gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: other.Endpoint(string(sharing.SessionUpload))},
	}})
	if _, err := svc.Authorise(bg, p); !herr.Has(err, ReasonChanged) {
		t.Fatalf("Authorise after the endpoint changed: %v", err)
	}
	if st, _ := svc.Status(bg, r.sess.ID()); st.Phase != PhaseNone || r.sink.Count() != 0 || other.Count() != 0 {
		t.Fatalf("state %+v, %d and %d requests", st, r.sink.Count(), other.Count())
	}
}

// flakySessions fails every log-only append while fail is set.
type flakySessions struct {
	session.Service
	fail atomic.Bool
}

func (f *flakySessions) RecordLogOnly(ctx context.Context, id session.ID, drafts []event.Draft, o session.LogOnlyOptions) (session.LogOnlyOutcome, error) {
	if f.fail.Load() {
		return session.LogOnlyOutcome{}, errors.New("injected append failure")
	}
	return f.Service.RecordLogOnly(ctx, id, drafts, o)
}

// A cancel whose end cannot be recorded is not acknowledged: Cancel fails,
// the upload stays authorised and cannot be re-authorised, and the next
// Cancel records the end.
func TestCancelIsNotAcknowledgedUntilTheEndIsRecorded(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 20)
	flaky := &flakySessions{Service: r.sessions}
	svc, err := New(Options{Sessions: flaky, Folds: r.folds, Gate: r.gate, Exporter: r.exporter,
		Redactors: NewRegistry(nil), Config: Config{MaxBatchRecords: 64, FlushInterval: time.Hour}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	p, err := svc.Preview(bg, r.sess.ID(), 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	flaky.fail.Store(true)
	if err := svc.Cancel(bg, r.sess.ID()); !herr.Has(err, ReasonUnrecorded) {
		t.Fatalf("Cancel with the end unrecorded: %v", err)
	}
	if st, _ := svc.Status(bg, r.sess.ID()); !st.Active() {
		t.Fatalf("state %+v, want still authorised in the log", st)
	}
	if _, err := svc.Authorise(bg, p); !herr.Has(err, ReasonBusy) {
		t.Fatalf("Authorise with an end pending: %v", err)
	}
	flaky.fail.Store(false)
	if err := svc.Cancel(bg, r.sess.ID()); err != nil {
		t.Fatal(err)
	}
	if st, _ := svc.Status(bg, r.sess.ID()); st.Reason != Cancelled || r.sink.Count() != 0 {
		t.Fatalf("state %+v, %d requests", st, r.sink.Count())
	}
}

// heldSessions stands in for a session another process holds: while held,
// each log-only change is filed once per request id for the holder and
// reported queued (with failed set, as a filing whose append then failed);
// release has the holder apply the filed changes in filing order.
type heldSessions struct {
	session.Service
	mu        sync.Mutex
	held      bool
	failed    bool
	filed     []heldChange
	ids       map[string]bool
	anonymous int
}

type heldChange struct {
	id     session.ID
	drafts []event.Draft
	req    string
}

func (h *heldSessions) RecordLogOnly(ctx context.Context, id session.ID, drafts []event.Draft, o session.LogOnlyOptions) (session.LogOnlyOutcome, error) {
	h.mu.Lock()
	if !h.held {
		h.mu.Unlock()
		return h.Service.RecordLogOnly(ctx, id, drafts, o)
	}
	defer h.mu.Unlock()
	if o.Request == "" {
		h.anonymous++
	}
	if !h.ids[o.Request] {
		h.ids[o.Request] = true
		h.filed = append(h.filed, heldChange{id: id, drafts: drafts, req: o.Request})
	}
	out := session.LogOnlyOutcome{Route: session.LogOnlyQueued, Request: o.Request}
	if h.failed {
		return out, errors.New("injected: filed, then the append failed")
	}
	return out, nil
}

// release ends the hold: the holder applies every filed change, in order.
func (h *heldSessions) release(t *testing.T) (types []string) {
	t.Helper()
	h.mu.Lock()
	h.held = false
	filed := h.filed
	h.mu.Unlock()
	for _, c := range filed {
		out, err := h.Service.RecordLogOnly(bg, c.id, c.drafts, session.LogOnlyOptions{Request: c.req})
		if err != nil || out.Route != session.LogOnlyApplied {
			t.Fatalf("the holder applying %s: %+v %v", c.drafts[0].Type(), out, err)
		}
		types = append(types, c.drafts[0].Type())
	}
	return types
}

// A consent that is only queued for another process holding the session, or
// filed before its append failed, is not recorded: Authorise refuses it,
// starts nothing, and files its end after it. A retry of that end settles
// the same request, and once the holder applies both, the log reads the
// upload authorised and ended unavailable, and Resume sends nothing.
func TestAQueuedConsentSendsNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		failed bool
		want   herr.Reason
	}{
		{"queued", false, ReasonBusy},
		{"filed then failed", true, ReasonUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.appendNotes(t, 0, 10)
			held := &heldSessions{Service: r.sessions, held: true, failed: c.failed, ids: map[string]bool{}}
			svc, err := New(Options{Sessions: held, Folds: r.folds, Gate: r.gate, Exporter: r.exporter,
				Redactors: NewRegistry(nil), Config: Config{MaxBatchRecords: 64}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)
			id := r.sess.ID()
			p, err := svc.Preview(bg, id, 5)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Authorise(bg, p); !herr.Has(err, c.want) {
				t.Fatalf("Authorise with the consent queued: %v, want %s", err, c.want)
			}
			if st, _ := svc.Status(bg, id); st.Active() || st.Unrecorded != Unavailable {
				t.Fatalf("state %+v, want no upload in the log and its end unrecorded", st)
			}
			if _, err := svc.Resume(bg, id); !herr.Has(err, ReasonUnrecorded) {
				t.Fatalf("Resume while the end is queued: %v", err)
			}
			if _, err := svc.Authorise(bg, p); !herr.Has(err, ReasonBusy) {
				t.Fatalf("Authorise with the end pending: %v", err)
			}
			if got := held.release(t); len(got) != 2 || got[0] != AuthorisedType.Name() || got[1] != EndedType.Name() || held.anonymous != 0 {
				t.Fatalf("filed %v (%d without a request id), want the consent then its end, each once", got, held.anonymous)
			}
			st, err := svc.Resume(bg, id)
			if err != nil || st.Phase != PhaseEnded || st.Reason != Unavailable || st.Unrecorded != "" {
				t.Fatalf("Resume after the holder applied them: %+v %v", st, err)
			}
			<-svc.idle(id)
			if n := r.sink.Count(); n != 0 {
				t.Fatalf("the sink received %d requests, want 0", n)
			}
		})
	}
}

// The off-switch withdraws the permit, and the uploader's context, the one
// the exporter and egress check, ends in the same call: no later window is
// emitted, and the upload ends cancelled.
func TestWithdrawalIsSeenBeforeTheNextEmission(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 40)
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 10})
	var seen atomic.Bool
	svc.afterDelivered = func(ctx context.Context, _ event.Seq) {
		r.gate.SetOff(true)
		seen.Store(ctx.Err() != nil)
	}
	p, err := svc.Preview(bg, r.sess.ID(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	st := waitEnded(t, svc, r.sess.ID())
	if !seen.Load() {
		t.Fatal("the uploader's context was still live after the off-switch returned")
	}
	if st.Reason != Cancelled || st.Next != 10 || r.sink.Count() != 1 {
		t.Fatalf("state %+v, %d requests", st, r.sink.Count())
	}
}

// An end the uploader reaches on its own (here: completed) that cannot be
// appended is not silent: Status reports it unrecorded, a new Authorise is
// refused, and the next Resume records it instead of resuming.
func TestAnUnrecordedAutomaticEndIsReported(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 10)
	flaky := &flakySessions{Service: r.sessions}
	svc, err := New(Options{Sessions: flaky, Folds: r.folds, Gate: r.gate, Exporter: r.exporter,
		Redactors: NewRegistry(nil), Config: Config{MaxBatchRecords: 64}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	svc.afterDelivered = func(context.Context, event.Seq) { flaky.fail.Store(true) }
	p, err := svc.Preview(bg, r.sess.ID(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	st := waitEnded(t, svc, r.sess.ID())
	if !st.Active() || st.Unrecorded != Completed {
		t.Fatalf("state %+v, want active with the completed end unrecorded", st)
	}
	if _, err := svc.Authorise(bg, p); !herr.Has(err, ReasonBusy) {
		t.Fatalf("Authorise with an end pending: %v", err)
	}
	flaky.fail.Store(false)
	st, err = svc.Resume(bg, r.sess.ID())
	if err != nil || st.Reason != Completed || st.Unrecorded != "" || r.sink.Count() != 1 {
		t.Fatalf("Resume: %+v %v, %d requests", st, err, r.sink.Count())
	}
}

// frontReply is how a front answers one request.
type frontReply int

const (
	// forward passes the request to the sink and returns its answer.
	forward frontReply = iota
	// fail answers 400 (failed, not retried by the exporter) and forwards
	// nothing.
	fail
	// partial forwards the request, then answers that the collector rejected
	// one of its records (partialSuccess).
	partial
)

// front is a front for sink that answers the n-th request (from 1) as reply
// says; sizes holds each request's body length in arrival order.
type front struct {
	srv   *httptest.Server
	mu    sync.Mutex
	sizes []int
}

func newFront(t *testing.T, sink *uploadsink.Sink, reply func(n int) frontReply) *front {
	t.Helper()
	f := &front{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		f.mu.Lock()
		f.sizes = append(f.sizes, len(body))
		how := reply(len(f.sizes))
		f.mu.Unlock()
		if how == fail {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, err := http.NewRequestWithContext(req.Context(), req.Method, sink.Origin()+req.URL.Path, bytes.NewReader(body))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		out.Header = req.Header.Clone()
		resp, err := http.DefaultClient.Do(out)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if how == partial {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"partialSuccess":{"rejectedLogRecords":"1"}}`)
			return
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// via points r's gate and exporter at f.
func (r *rig) via(t *testing.T, f *front) {
	t.Helper()
	r.gate = sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: f.srv.URL + "/" + string(sharing.SessionUpload)},
	}}, nil)
	r.exporter = otlplog.New(egresstest.New(t, f.srv.URL).Service())
}

func (f *front) requests() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.sizes...)
}

// A window the exporter splits into several requests whose first fails and
// whose later ones would succeed: nothing after the failed request leaves, so
// the retry from the first undelivered record resends nothing the collector
// already has, and the collector receives exactly the preview, in order.
func TestASplitWindowWithAFailedRequestIsNotResent(t *testing.T) {
	r := newRig(t)
	front := newFront(t, r.sink, func(n int) frontReply {
		if n == 1 {
			return fail
		}
		return forward
	})
	r.via(t, front)
	r.appendNotes(t, 0, 20)
	// About four records fit one request, so each window of 8 is split in two:
	// unsplit, the upload would be the failed request and one per window.
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 8, MaxRequestBytes: 1400, RetryBackoff: 10 * time.Millisecond})
	p, err := svc.Preview(bg, r.sess.ID(), 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	st := waitEnded(t, svc, r.sess.ID())
	got := received(t, r.sink)
	seqs := make([]event.Seq, len(got))
	for i, rec := range got {
		seqs[i] = rec.Seq
	}
	sizes := front.requests()
	if len(sizes) <= 3 {
		t.Fatalf("request sizes %v: the window was not split", sizes)
	}
	for i, q := range seqs {
		if q != event.Seq(i) {
			t.Fatalf("received seqs %v, want 0..15 once each in order (requests %v)", seqs, sizes)
		}
	}
	if len(seqs) != 16 || Digest(got) != p.Digest || st.Reason != Completed || st.Next != 16 {
		t.Fatalf("state %+v; received seqs %v (requests %v)", st, seqs, sizes)
	}
}

// A request the collector accepts in part names how many records it rejected,
// not which: the upload records the watermark through the requests delivered
// whole before it, then ends failed and never resends that request or sends
// anything after it, so no record the collector accepted is received twice.
func TestAPartlyAcceptedRequestIsNotResent(t *testing.T) {
	r := newRig(t)
	front := newFront(t, r.sink, func(n int) frontReply {
		if n == 2 {
			return partial
		}
		return forward
	})
	r.via(t, front)
	r.appendNotes(t, 0, 20)
	// About four records fit one request: request 1 is records 0..3, the
	// partly accepted request 2 is 4..7.
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 8, MaxRequestBytes: 1400, RetryBackoff: 10 * time.Millisecond})
	p, err := svc.Preview(bg, r.sess.ID(), 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	st := waitEnded(t, svc, r.sess.ID())
	got := received(t, r.sink)
	seqs := make([]event.Seq, len(got))
	for i, rec := range got {
		seqs[i] = rec.Seq
	}
	sizes := front.requests()
	if len(sizes) != 2 || len(seqs) != 8 {
		t.Fatalf("requests %v, received seqs %v: want the two requests of records 0..7, none resent", sizes, seqs)
	}
	for i, q := range seqs {
		if q != event.Seq(i) {
			t.Fatalf("received seqs %v, want 0..7 once each in order", seqs)
		}
	}
	if st.Reason != Failed || st.Next != 4 {
		t.Fatalf("state %+v, want failed with the watermark after record 3", st)
	}
}
