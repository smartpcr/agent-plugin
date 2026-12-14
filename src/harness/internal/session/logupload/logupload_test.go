package logupload_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/logupload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/vendorlog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

var bg = context.Background()

// note is a test's event; blob and secret carry the same payload.
type note struct {
	Text string `json:"text"`
}

var (
	noteType   = event.MustDefine(event.Default(), event.Spec[note]{Name: "lutest/note", Version: 1})
	blobType   = event.MustDefine(event.Default(), event.Spec[note]{Name: "lutest/blob", Version: 1})
	secretType = event.MustDefine(event.Default(), event.Spec[note]{Name: "secret/x", Version: 1})
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// flaky fails RecordLogOnly while fail is above 0.
type flaky struct {
	session.Service
	mu   sync.Mutex
	fail int
}

func (f *flaky) RecordLogOnly(ctx context.Context, id session.ID, d []event.Draft, o session.LogOnlyOptions) (session.LogOnlyOutcome, error) {
	f.mu.Lock()
	if f.fail > 0 {
		f.fail--
		f.mu.Unlock()
		return session.LogOnlyOutcome{}, errors.New("injected: the writer is unavailable")
	}
	f.mu.Unlock()
	return f.Service.RecordLogOnly(ctx, id, d, o)
}

type rig struct {
	svc      *logupload.Service
	sessions *flaky
	store    *sqlite.Store
	vendor   *vendorlog.Vendor
	gate     *sharing.Gate
	contribs *transport.Contributions
	call     llm.Call
	h        session.Handle
	turns    int
	// ctx is the attempts' context; nil is bg.
	ctx context.Context

	mu    sync.Mutex
	warns []string
}

// newRig mounts session.logupload with cfg over a SQLite store on a temp home
// and a gate whose session-log-contribution kind is kindOn, to the fake
// vendor, and prepares a deepseek-official call to the fake vendor over real
// egress whose transport merges the registry's contributions; it creates one
// session.
func newRig(t *testing.T, cfg logupload.Config, kindOn bool) *rig {
	return newRigTo(t, cfg, kindOn, "")
}

// newRigTo is newRig with the kind's endpoint at endpoint; "" is the vendor.
func newRigTo(t *testing.T, cfg logupload.Config, kindOn bool, endpoint string) *rig {
	t.Helper()
	r := &rig{vendor: vendorlog.New(t)}
	if endpoint == "" {
		endpoint = r.vendor.URL()
	}
	st, err := sqlite.OpenHome(bg, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	r.store = st
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	if f, err := root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	}); err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	r.sessions = &flaky{Service: session.NewService(root, st, session.Config{Folder: reg})}
	contribs := transport.NewContributions(func(format string, args ...any) {
		r.mu.Lock()
		r.warns = append(r.warns, fmt.Sprintf(format, args...))
		r.mu.Unlock()
	})
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionLogContribution: {Enabled: kindOn, Endpoint: endpoint},
	}}, nil)
	r.gate, r.contribs = gate, contribs
	for _, p := range []func() error{
		func() error { _, err := session.Key.Provide(root, session.Service(r.sessions)); return err },
		func() error { _, err := sharing.ConfiguredKey.Provide(root, gate); return err },
		func() error { _, err := transport.ContributionsKey.Provide(root, contribs); return err },
	} {
		if err := p(); err != nil {
			t.Fatal(err)
		}
	}
	fiber, err := root.Use(logupload.Component, cfg)
	if err != nil || fiber.Wait() != nil {
		t.Fatalf("session.logupload: %v", err)
	}
	r.svc = must(logupload.Key.Get(root))
	keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return "sk-fake", name == deepseek.KeyRef.EnvName()
	}))
	egr := egress.New(egress.Config{})
	t.Cleanup(egr.CloseIdleConnections)
	tr := must(transport.New(egr, permit.New(t, transport.Kind, r.vendor.URL()), transport.Options{Label: "deepseek", HeaderWait: 10 * time.Second}))
	t.Cleanup(tr.Close)
	route := must(deepseek.Route(deepseek.Config{BaseURL: r.vendor.URL(), Secrets: keys, Transport: tr, Contributions: contribs}))
	r.call = must(route.Adapter.Prepare(bg, deepseek.RouteID, "deepseek-chat", vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 16}}))
	r.h = must(r.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-lu"}, Scope: scope.Key{}}))
	t.Cleanup(func() { _ = r.h.Close(bg) })
	return r
}

// turn runs one turn of h with drafts before its model request and returns the
// attempt's error.
func (r *rig) turn(t *testing.T, h session.Handle, drafts ...event.Draft) error {
	t.Helper()
	r.turns++
	n := r.turns
	must(h.AppendGroup(bg, []event.Draft{must(event.TurnStartType.Draft(event.TurnStart{Turn: n})),
		must(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1}))}))
	for _, d := range drafts {
		must(h.Append(bg, d))
	}
	user := must(vocab.RestoreMessage(fmt.Sprintf("u%d", n), vocab.RoleUser, nil, vocab.TextBlock("hello")))
	must(h.AppendGroup(bg, []event.Draft{must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: deepseek.RouteID})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))}))
	err := r.attempt(must(h.NextRequest()))
	must(h.AppendGroup(bg, []event.Draft{must(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})),
		must(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}}))}))
	return err
}

func (r *rig) attempt(req session.Request) error {
	ctx := r.ctx
	if ctx == nil {
		ctx = bg
	}
	for _, err := range r.call.Attempt(ctx, req) {
		if err != nil {
			return err
		}
	}
	return nil
}

// logged returns h's events of type typ.
func logged(t *testing.T, h session.ReadSession, typ string) []event.Event {
	t.Helper()
	var out []event.Event
	for _, e := range must(h.Read(bg, 0, 0)) {
		if e.Type() == typ {
			out = append(out, e)
		}
	}
	return out
}

func (r *rig) warned(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.warns {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func text(s string) event.Draft { return must(noteType.Draft(note{Text: s})) }

func last(q vendorlog.Request) event.Seq { return event.Seq(q.Lines[len(q.Lines)-1].Seq) }

// Scenario: Oversized event elided, upload continues.
func TestOversizedEventIsElidedAndTheUploadContinues(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true, MaxBytes: 1 << 20}, true)
	if err := r.turn(t, r.h, text("before"), must(blobType.Draft(note{Text: strings.Repeat("x", 5<<20)})), text("after")); err != nil {
		t.Fatal(err)
	}
	if err := r.turn(t, r.h, text("next")); err != nil {
		t.Fatal(err)
	}
	cs := r.vendor.Contributions()
	if len(cs) != 2 || cs[0].Status != http.StatusOK || cs[0].Session != "s-lu" {
		t.Fatalf("contributions = %d, want two accepted for s-lu", len(cs))
	}
	if len(cs[0].Field) > 1<<20 {
		t.Errorf("the field is %d bytes, above MaxBytes", len(cs[0].Field))
	}
	blob := logged(t, r.h, blobType.Name())[0].Seq()
	var small []string
	var elided []vendorlog.Line
	for _, l := range cs[0].Lines {
		switch {
		case l.Omitted:
			elided = append(elided, l)
		case l.Type == noteType.Name():
			small = append(small, l.Data)
		case l.Type == blobType.Name():
			t.Errorf("the big event was sent whole")
		}
	}
	if len(small) != 2 || !strings.Contains(small[0], "before") || !strings.Contains(small[1], "after") {
		t.Errorf("small events sent = %q, want before and after", small)
	}
	if len(elided) != 1 || elided[0].Seq != uint64(blob) || elided[0].Type != blobType.Name() ||
		elided[0].Size <= 5<<20 || len(elided[0].SHA256) != 64 || elided[0].Data != "" {
		t.Fatalf("elision records = %+v, want one naming seq %d with its size and SHA-256", elided, blob)
	}
	if got := logged(t, r.h, logupload.ElidedType.Name()); len(got) != 1 || must(logupload.ElidedType.As(got[0])).Seq != blob {
		t.Errorf("logupload/elided events = %v, want one for seq %d", got, blob)
	}
	acc := logged(t, r.h, logupload.AcceptedType.Name())
	if len(acc) != 2 || must(logupload.AcceptedType.As(acc[0])).Seq != last(cs[0]) || must(logupload.AcceptedType.As(acc[1])).Seq != last(cs[1]) {
		t.Errorf("logupload/accepted = %v, want each request's last seq", acc)
	}
	if first := event.Seq(cs[1].Lines[0].Seq); first <= last(cs[0]) {
		t.Errorf("the second request resent from seq %d; the first was accepted through %d", first, last(cs[0]))
	}
}

// Scenario: Vendor rejection opens the breaker, for a 4xx and for a 413; the
// rejected request is replaced once without the field and the turn succeeds.
func TestVendorRejectionOpensTheBreaker(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := newRig(t, logupload.Config{Enabled: true}, true)
			if status == http.StatusRequestEntityTooLarge {
				r.vendor.SetLimit(16)
			} else {
				r.vendor.Answer(status)
			}
			for n := 1; n <= 3; n++ {
				if err := r.turn(t, r.h, text("turn")); err != nil {
					t.Fatalf("turn %d failed: %v", n, err)
				}
			}
			if cs := r.vendor.Contributions(); len(cs) != 1 || cs[0].Status != status {
				t.Fatalf("contributions = %d, want exactly one, answered %d", len(cs), status)
			}
			if reqs := r.vendor.Requests(); len(reqs) != 4 || reqs[1].Contributed() || reqs[1].Status != http.StatusOK {
				t.Fatalf("%d requests, want the rejected one, its replacement without the field and two more", len(reqs))
			}
			if opened := logged(t, r.h, logupload.BreakerOpenType.Name()); len(opened) != 1 {
				t.Fatalf("logupload/breaker-open = %v, want one", opened)
			}
			if b, ok := r.svc.Breaker(r.h.ID()); !ok || b.OpenedAt.IsZero() || b.Reason == "" {
				t.Errorf("breaker = %+v, %v; want open", b, ok)
			}
			if got := logged(t, r.h, logupload.AcceptedType.Name()); len(got) != 0 {
				t.Errorf("a rejected contribution was recorded accepted: %v", got)
			}
		})
	}
}

// A 5xx is not a rejection: no breaker, nothing recorded, and the next request
// carries the same lines again.
func TestServerFailureResendsTheRange(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	r.vendor.Answer(http.StatusInternalServerError)
	if err := r.turn(t, r.h, text("one")); err == nil {
		t.Fatal("the attempt answered 500 succeeded")
	}
	if err := r.turn(t, r.h, text("two")); err != nil {
		t.Fatal(err)
	}
	cs := r.vendor.Contributions()
	if len(cs) != 2 || cs[1].Lines[0].Seq != cs[0].Lines[0].Seq {
		t.Fatalf("contributions = %d, want the failed range sent again", len(cs))
	}
	if _, open := r.svc.Breaker(r.h.ID()); open {
		t.Error("a 5xx opened the breaker")
	}
	if acc := logged(t, r.h, logupload.AcceptedType.Name()); len(acc) != 1 {
		t.Errorf("logupload/accepted = %v, want only the second request's", acc)
	}
}

// Scenario: Excluded events never leave; nor do logupload's own records, and a
// later turn sends only what follows the accepted seq.
func TestExcludedEventsNeverLeave(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	remove := must(r.svc.RegisterExclusion("secret/*"))
	t.Cleanup(remove)
	if _, err := r.svc.RegisterExclusion("secret/["); err == nil {
		t.Error("a malformed pattern was registered")
	}
	must(0, r.turn(t, r.h, must(secretType.Draft(note{Text: "hunter2"})), text("one")))
	must(0, r.turn(t, r.h, must(secretType.Draft(note{Text: "hunter3"})), text("two")))
	cs := r.vendor.Contributions()
	if len(cs) != 2 {
		t.Fatalf("%d contributions, want 2", len(cs))
	}
	for i, q := range cs {
		if bytes.Contains(q.Field, []byte("hunter")) || bytes.Contains(q.Field, []byte(`"secret/x"`)) {
			t.Errorf("contribution %d carries a secret/x event: %s", i, q.Field)
		}
		if bytes.Contains(q.Field, []byte(`"logupload/`)) {
			t.Errorf("contribution %d carries a logupload record: %s", i, q.Field)
		}
	}
	if event.Seq(cs[1].Lines[0].Seq) <= last(cs[0]) {
		t.Errorf("turn 2 resent from seq %d; turn 1 was accepted through %d", cs[1].Lines[0].Seq, last(cs[0]))
	}
}

// Contribution is off unless both the setting and the sharing kind are on.
func TestOffByDefault(t *testing.T) {
	if (logupload.Config{}).Enabled {
		t.Fatal("the zero Config is enabled")
	}
	for name, c := range map[string]struct {
		cfg    logupload.Config
		kindOn bool
	}{
		"setting off": {logupload.Config{}, true},
		"kind off":    {logupload.Config{Enabled: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, c.cfg, c.kindOn)
			must(0, r.turn(t, r.h, text("private")))
			if n := len(r.vendor.Requests()); n != 1 || len(r.vendor.Contributions()) != 0 {
				t.Errorf("%d requests, %d with the field; want one without", n, len(r.vendor.Contributions()))
			}
			if got := logged(t, r.h, logupload.AcceptedType.Name()); len(got) != 0 {
				t.Errorf("records = %v, want none", got)
			}
		})
	}
}

// A request not attributed to a session this process holds carries no field
// and records nothing: a closed session, and one another process holds.
func TestOnlySessionsHeldHereContribute(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	closed := must(r.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-closed"}, Scope: scope.Key{}}))
	must(closed.AppendGroup(bg, []event.Draft{must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: deepseek.RouteID})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: must(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hi")))}))}))
	req := must(closed.NextRequest())
	must(0, closed.Close(bg))
	if err := r.attempt(req); err != nil {
		t.Fatal(err)
	}

	other := cordis.New()
	t.Cleanup(other.Dispose)
	elsewhere := must(session.NewService(other, r.store, session.Config{}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s-elsewhere"}, Scope: scope.Key{}}))
	t.Cleanup(func() { _ = elsewhere.Close(bg) })
	if err := r.turn(t, elsewhere, text("not ours")); err != nil {
		t.Fatal(err)
	}

	if n := len(r.vendor.Requests()); n != 2 || len(r.vendor.Contributions()) != 0 {
		t.Fatalf("%d requests, %d with the field; want two without", n, len(r.vendor.Contributions()))
	}
	for _, id := range []session.ID{"s-closed", "s-elsewhere"} {
		rs, release := must2(r.sessions.OpenRead(bg, id))
		for _, e := range must(rs.Read(bg, 0, 0)) {
			if strings.HasPrefix(e.Type(), "logupload/") {
				t.Errorf("%s records %s", id, e.Type())
			}
		}
		release()
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// The field is at most MaxBytes, envelope included: a run that fills it
// exactly is sent whole, one byte less drops its last line, and an event that
// cannot fit even alone is elided. A MaxBytes below MinMaxBytes is refused.
func TestMaxBytesBoundaryIsExact(t *testing.T) {
	for _, n := range []int{-1, 1, logupload.MinMaxBytes - 1} {
		if err := (logupload.Config{MaxBytes: n}).Validate(); err == nil {
			t.Errorf("maxBytes %d was accepted", n)
		}
	}
	r := newRig(t, logupload.Config{Enabled: true}, true)
	a := must(r.h.Append(bg, text(strings.Repeat("a", 6000)))).Seq
	b := must(r.h.Append(bg, text(strings.Repeat("b", 6000)))).Seq
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionLogContribution: {Enabled: true, Endpoint: r.vendor.URL()},
	}}, nil)
	field := func(max int) (string, []json.RawMessage) {
		t.Helper()
		s := must(logupload.New(logupload.Config{Enabled: true, MaxBytes: max}, gate, r.sessions))
		x, err := s.Prepare(bg, nil, transport.Meta{Session: string(r.h.ID()), URL: deepseek.Endpoint(r.vendor.URL())})
		raw := x.Field
		if err != nil || raw == nil {
			t.Fatalf("maxBytes %d: field %s, %v", max, raw, err)
		}
		x.Release()
		var f struct{ Lines []json.RawMessage }
		must(0, json.Unmarshal(raw, &f))
		return string(raw), f.Lines
	}
	whole, lines := field(0)
	if got, _ := field(len(whole)); got != whole {
		t.Errorf("maxBytes = its size: the field changed")
	}
	short, kept := field(len(whole) - 1)
	if len(short) > len(whole)-1 || len(kept) != len(lines)-1 {
		t.Errorf("one byte less: %d lines in %d bytes, want %d", len(kept), len(short), len(lines)-1)
	}
	var lineA []byte
	for _, l := range lines {
		var v struct{ Seq event.Seq }
		must(0, json.Unmarshal(l, &v))
		if v.Seq == a {
			lineA = l
		}
	}
	envelope := len(whole) - len(bytes.Join(func() [][]byte {
		out := make([][]byte, len(lines))
		for i, l := range lines {
			out[i] = l
		}
		return out
	}(), []byte(",")))
	got, els := field(envelope + len(lineA) - 1)
	if len(got) > envelope+len(lineA)-1 {
		t.Errorf("the field is %d bytes, above maxBytes", len(got))
	}
	var omitted []vendorlog.Line
	for _, l := range els {
		var v vendorlog.Line
		must(0, json.Unmarshal(l, &v))
		if v.Omitted {
			omitted = append(omitted, v)
		}
	}
	if len(omitted) != 2 || omitted[0].Seq != uint64(a) || omitted[0].Size != int64(len(lineA)) || omitted[1].Seq != uint64(b) {
		t.Errorf("elisions = %+v, want seqs %d and %d, the first %d bytes", omitted, a, b, len(lineA))
	}
}

// An acceptance that cannot be recorded is logged, kept, and recorded before
// the next contribution, which starts after the accepted range.
func TestFailedRecordingIsRetried(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	r.sessions.fail = 1
	must(0, r.turn(t, r.h, text("one")))
	if got := logged(t, r.h, logupload.AcceptedType.Name()); len(got) != 0 {
		t.Fatalf("recorded %v through an injected failure", got)
	}
	if !r.warned("not recorded yet") {
		t.Errorf("the failed recording was not logged: %q", r.warns)
	}
	must(0, r.turn(t, r.h, text("two")))
	cs := r.vendor.Contributions()
	acc := logged(t, r.h, logupload.AcceptedType.Name())
	if len(cs) != 2 || len(acc) != 2 {
		t.Fatalf("%d contributions, %d acceptances; want 2 and 2", len(cs), len(acc))
	}
	if must(logupload.AcceptedType.As(acc[0])).Seq != last(cs[0]) || event.Seq(cs[1].Lines[0].Seq) <= last(cs[0]) {
		t.Errorf("the retried acceptance or the next range is wrong: %v", acc)
	}
}

// held fails when the gate still holds a permit: every exit released it.
func (r *rig) held(t *testing.T) {
	t.Helper()
	if n := r.gate.Live(); n != 0 {
		t.Errorf("the gate holds %d permits after the request", n)
	}
}

// nothingRecorded fails on any logupload record of h.
func nothingRecorded(t *testing.T, h session.ReadSession) {
	t.Helper()
	for _, e := range must(h.Read(bg, 0, 0)) {
		if strings.HasPrefix(e.Type(), "logupload/") {
			t.Errorf("%s recorded", e.Type())
		}
	}
}

// Consent to one origin is not consent to another: with the kind's endpoint
// elsewhere, model requests to the vendor carry no field, and nothing reaches
// the other origin.
func TestContributionKeepsToItsDestination(t *testing.T) {
	elsewhere := vendorlog.New(t)
	r := newRigTo(t, logupload.Config{Enabled: true}, true, elsewhere.URL())
	must(0, r.turn(t, r.h, text("private")))
	must(0, r.turn(t, r.h, text("still private")))
	if n := len(r.vendor.Requests()); n != 2 || len(r.vendor.Contributions()) != 0 {
		t.Fatalf("%d requests, %d with the field; want two without", n, len(r.vendor.Contributions()))
	}
	if n := len(elsewhere.Requests()); n != 0 {
		t.Errorf("the kind's endpoint received %d requests", n)
	}
	nothingRecorded(t, r.h)
	r.held(t)
}

// withdraw turns the kind off when a later contribution is prepared: after
// session_log's field is prepared, before the request is sent.
type withdraw struct{ gate *sharing.Gate }

func (w withdraw) Prepare(context.Context, []byte, transport.Meta) (transport.Contribution, error) {
	w.gate.Configure(sharing.Config{})
	return transport.Contribution{}, nil
}

// Consent withdrawn after the field is prepared drops it: before sending,
// the request goes without it; in flight, the request is cut and sent again
// without it. Neither is settled, and the permit is released.
func TestWithdrawnConsentDropsTheField(t *testing.T) {
	t.Run("before sending", func(t *testing.T) {
		r := newRig(t, logupload.Config{Enabled: true}, true)
		release := must(r.contribs.Register("zz_withdraw", withdraw{r.gate}))
		t.Cleanup(release)
		must(0, r.turn(t, r.h, text("private")))
		if n := len(r.vendor.Requests()); n != 1 || len(r.vendor.Contributions()) != 0 {
			t.Fatalf("%d requests, %d with the field; want one without", n, len(r.vendor.Contributions()))
		}
		nothingRecorded(t, r.h)
		r.held(t)
	})
	t.Run("in flight", func(t *testing.T) {
		r := newRig(t, logupload.Config{Enabled: true}, true)
		r.vendor.OnField(func() { r.gate.Configure(sharing.Config{}) })
		must(0, r.turn(t, r.h, text("private")))
		reqs := r.vendor.Requests()
		if len(reqs) != 2 || !reqs[0].Contributed() || reqs[1].Contributed() {
			t.Fatalf("%d requests, want the cut one with the field and its replacement without", len(reqs))
		}
		nothingRecorded(t, r.h)
		if _, open := r.svc.Breaker(r.h.ID()); open {
			t.Error("a withdrawal opened the breaker")
		}
		r.held(t)
	})
}

// Consent withdrawn once the vendor's response has begun cannot take back the
// field it already holds: the response is kept and settled accepted, and the
// model request is not sent a second time.
func TestConsentWithdrawnAfterTheResponseBeganKeepsIt(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	r.ctx = httptrace.WithClientTrace(bg, &httptrace.ClientTrace{
		GotFirstResponseByte: func() { r.gate.Configure(sharing.Config{}) },
	})
	if err := r.turn(t, r.h, text("private")); err != nil {
		t.Fatalf("the kept response failed: %v", err)
	}
	if reqs := r.vendor.Requests(); len(reqs) != 1 || !reqs[0].Contributed() {
		t.Fatalf("%d requests, want the one that carried the field, not resent", len(reqs))
	}
	if cs := r.vendor.Contributions(); len(cs) != 1 || cs[0].Status != http.StatusOK {
		t.Fatalf("contributions = %d, want one, accepted", len(cs))
	}
	if acc := logged(t, r.h, logupload.AcceptedType.Name()); len(acc) != 1 {
		t.Errorf("logupload/accepted = %v, want one for the field the vendor holds", acc)
	}
	r.held(t)
}

// An in-band invalid_request_error (HTTP 200, JSON) is a rejection: the
// request is replaced once without the field, the breaker opens, and later
// turns carry no field.
func TestInBandRejectionOpensTheBreaker(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	r.vendor.AnswerInBand()
	for n := 1; n <= 3; n++ {
		if err := r.turn(t, r.h, text("turn")); err != nil {
			t.Fatalf("turn %d failed: %v", n, err)
		}
	}
	if cs := r.vendor.Contributions(); len(cs) != 1 || cs[0].Status != vendorlog.InBand {
		t.Fatalf("contributions = %d, want exactly one, refused in-band", len(cs))
	}
	if reqs := r.vendor.Requests(); len(reqs) != 4 || reqs[1].Contributed() || reqs[1].Status != http.StatusOK {
		t.Fatalf("%d requests, want the refused one, its replacement without the field and two more", len(reqs))
	}
	if opened := logged(t, r.h, logupload.BreakerOpenType.Name()); len(opened) != 1 {
		t.Fatalf("logupload/breaker-open = %v, want one", opened)
	}
	if got := logged(t, r.h, logupload.AcceptedType.Name()); len(got) != 0 {
		t.Errorf("a refused contribution was recorded accepted: %v", got)
	}
	r.held(t)
}
