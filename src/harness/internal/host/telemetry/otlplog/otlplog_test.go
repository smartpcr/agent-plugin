package otlplog_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/otlpsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// outcomes collects a channel's OnBatch reports.
type outcomes struct {
	mu  sync.Mutex
	all []otlplog.Outcome
}

func (o *outcomes) add(x otlplog.Outcome) {
	o.mu.Lock()
	o.all = append(o.all, x)
	o.mu.Unlock()
}

func (o *outcomes) get() []otlplog.Outcome {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]otlplog.Outcome(nil), o.all...)
}

func (o *outcomes) records(s otlplog.Status) int {
	n := 0
	for _, x := range o.get() {
		if x.Status == s {
			n += x.Records
		}
	}
	return n
}

// rig is a sink, a sharing gate with telemetry on to it, its permit and the
// exporter over a recording egress that allows only the sink.
type rig struct {
	sink  *otlpsink.Sink
	gate  *sharing.Gate
	p     *sharing.Permit
	svc   *otlplog.Service
	egrec *egresstest.Recorder
}

func newRig(t *testing.T, replies ...otlpsink.Reply) *rig {
	t.Helper()
	sink := otlpsink.New(t, replies...)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Telemetry: {Enabled: true, Endpoint: sink.Origin()},
	}}, nil)
	p, err := gate.PermitFor(t.Context(), sharing.Telemetry)
	if err != nil {
		t.Fatalf("permit: %v", err)
	}
	t.Cleanup(p.Release)
	rec := egresstest.New(t, sink.Origin())
	return &rig{sink: sink, gate: gate, p: p, svc: otlplog.New(rec.Service()), egrec: rec}
}

func (r *rig) open(t *testing.T, o otlplog.Options) *otlplog.Channel {
	t.Helper()
	ch, err := r.svc.Open(r.p, o)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = ch.Shutdown(ctx)
	})
	return ch
}

func drain(t *testing.T, ch *otlplog.Channel) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ch.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

// TC-22: every request is within the byte bound, and after the off-switch no
// request reaches the sink, the in-flight one is cancelled, the queue is
// reported Cancelled and Emit refuses.
//
//dsh:test DH-T-HOST-20
func TestExporterBoundedBySizeAndStoppedByOffSwitch(t *testing.T) {
	r := newRig(t)
	var got outcomes
	o := otlplog.Defaults(r.sink.Endpoint())
	o.MaxRequestBytes = 64 << 10
	o.FlushInterval = 20 * time.Millisecond
	o.Scope = otlplog.Scope{Name: "dsh.test"}
	o.OnBatch = got.add
	ch := r.open(t, o)

	body := strings.Repeat("x", 1000)
	emitted := 0
	for sent := 0; sent < 1<<20; sent += len(body) {
		if _, ok := ch.Emit(otlplog.Record{EventName: "test.record", Body: body, Attrs: []slog.Attr{slog.Int("n", emitted)}}); !ok {
			t.Fatalf("record %d refused", emitted)
		}
		emitted++
	}
	if !r.sink.Wait(10*time.Second, func(reqs []otlpsink.Request) bool {
		n := 0
		for _, q := range reqs {
			n += len(q.Records)
		}
		return n == emitted
	}) {
		t.Fatalf("sink received %d records, want %d", len(r.sink.Records()), emitted)
	}
	total := 0
	for i, q := range r.sink.Requests() {
		if q.Err != "" {
			t.Fatalf("request %d: %s", i, q.Err)
		}
		if q.Bytes > 64<<10 {
			t.Errorf("request %d is %d bytes, over the 64 KiB bound", i, q.Bytes)
		}
		total += q.Bytes
	}
	if total < 1<<20 || len(r.sink.Requests()) < 16 {
		t.Fatalf("%d bytes in %d requests: the batch bound was not exercised", total, len(r.sink.Requests()))
	}

	// One request held in flight, more records queued behind it, then the switch.
	before := len(r.sink.Requests())
	r.sink.Script(otlpsink.Reply{Hang: true})
	for range 600 {
		ch.Emit(otlplog.Record{Body: body})
	}
	if !r.sink.Wait(5*time.Second, func(q []otlpsink.Request) bool { return len(q) > before }) {
		t.Fatal("the held request never arrived")
	}
	r.gate.SetOff(true)
	switched := time.Now()
	select {
	case <-ch.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the channel did not end after the off-switch")
	}
	if _, ok := ch.Emit(otlplog.Record{Body: "after"}); ok {
		t.Error("Emit accepted a record after the off-switch")
	}
	if !r.sink.Wait(5*time.Second, func(q []otlpsink.Request) bool { return q[before].Cancelled }) {
		t.Error("the in-flight request was not cancelled by the off-switch")
	}
	time.Sleep(100 * time.Millisecond)
	for i, q := range r.sink.Requests() {
		if q.At.After(switched) {
			t.Errorf("request %d reached the sink after the off-switch", i)
		}
	}
	if n := got.records(otlplog.Cancelled); n != 600 {
		t.Errorf("%d records reported cancelled, want 600 (held batch and queue)", n)
	}
	if n := got.records(otlplog.Delivered); n != emitted {
		t.Errorf("%d records reported delivered, want %d", n, emitted)
	}
}

func TestOpenRefusesBadOptionsAndPermits(t *testing.T) {
	r := newRig(t)
	ok := otlplog.Defaults(r.sink.Endpoint())
	cases := map[string]func(*otlplog.Options){
		"no endpoint":           func(o *otlplog.Options) { o.Endpoint = "" },
		"not http":              func(o *otlplog.Options) { o.Endpoint = "ftp://127.0.0.1/v1/logs" },
		"plain http off host":   func(o *otlplog.Options) { o.Endpoint = "http://collector.example.test/v1/logs" },
		"over the hard ceiling": func(o *otlplog.Options) { o.MaxRequestBytes = otlplog.HardMaxRequestBytes + 1 },
		"batch over queue":      func(o *otlplog.Options) { o.MaxBatchRecords = o.MaxQueue + 1 },
		"no flush interval":     func(o *otlplog.Options) { o.FlushInterval = 0 },
		"protocol header":       func(o *otlplog.Options) { o.Headers = map[string]string{"content-length": "1"} },
	}
	for name, edit := range cases {
		o := ok
		edit(&o)
		if _, err := r.svc.Open(r.p, o); herr.Kind(err) != otlplog.ReasonOptions {
			t.Errorf("%s: got %v, want %s", name, err, otlplog.ReasonOptions)
		}
	}
	other := permit.New(t, string(sharing.Telemetry), "https://collector.example.test")
	if _, err := r.svc.Open(other, ok); herr.Kind(err) != otlplog.ReasonNoPermit {
		t.Errorf("permit for another origin: got %v, want %s", err, otlplog.ReasonNoPermit)
	}
	gone := permit.New(t, string(sharing.Telemetry), r.sink.Origin())
	gone.Withdraw()
	if _, err := r.svc.Open(gone, ok); herr.Kind(err) != otlplog.ReasonNoPermit {
		t.Errorf("withdrawn permit: got %v, want %s", err, otlplog.ReasonNoPermit)
	}
	if n := len(r.sink.Requests()); n != 0 {
		t.Errorf("%d requests sent by refused opens", n)
	}
}

func TestRetriesBusyCollectorButNotABadRequest(t *testing.T) {
	r := newRig(t,
		otlpsink.Reply{Status: 503, RetryAfter: "0"}, otlpsink.Reply{},
		otlpsink.Reply{Status: 400})
	var got outcomes
	o := otlplog.Defaults(r.sink.Endpoint())
	o.MaxBatchRecords, o.OnBatch = 1, got.add
	ch := r.open(t, o)
	ch.Emit(otlplog.Record{Body: "one"})
	ch.Emit(otlplog.Record{Body: "two"})
	drain(t, ch)
	if n := len(r.sink.Requests()); n != 3 {
		t.Fatalf("%d requests, want 3 (503, retry, 400)", n)
	}
	out := got.get()
	if len(out) != 2 || out[0].Status != otlplog.Delivered || out[1].Status != otlplog.Failed {
		t.Fatalf("outcomes %+v, want delivered then failed", out)
	}
}

func TestOverflowAndOversizeAreReportedNotSent(t *testing.T) {
	hold := make(chan struct{})
	r := newRig(t, otlpsink.Reply{Hold: hold}, otlpsink.Partial(1))
	var got outcomes
	o := otlplog.Defaults(r.sink.Endpoint())
	o.MaxQueue, o.MaxBatchRecords, o.MaxRequestBytes = 2, 2, 2048
	o.FlushInterval, o.OnBatch = time.Hour, got.add
	ch := r.open(t, o)
	if _, ok := ch.Emit(otlplog.Record{Body: strings.Repeat("y", 4096)}); ok {
		t.Error("a record over the request ceiling was accepted")
	}
	if _, ok := ch.Emit(otlplog.Record{Body: "bad", Attrs: []slog.Attr{slog.Any("v", struct{}{})}}); ok {
		t.Error("a record with an Any attribute was accepted")
	}
	// A full batch goes out at once and is held at the sink, so the goroutine
	// is busy and the queue behind it fills.
	ch.Emit(otlplog.Record{Body: "a"})
	ch.Emit(otlplog.Record{Body: "b"})
	if !r.sink.Wait(5*time.Second, func(q []otlpsink.Request) bool { return len(q) == 1 }) {
		t.Fatal("the first batch never arrived")
	}
	var oks []bool
	for _, b := range []string{"c", "d", "e", "f"} {
		_, ok := ch.Emit(otlplog.Record{Body: b})
		oks = append(oks, ok)
	}
	if want := []bool{true, true, false, false}; !equal(oks, want) {
		t.Fatalf("emit results %v, want %v", oks, want)
	}
	close(hold)
	drain(t, ch)
	out := got.get()
	if len(out) != 3 || out[0].Status != otlplog.Delivered || out[0].First != 1 || out[0].Last != 2 ||
		out[1] != (otlplog.Outcome{First: 5, Last: 6, Records: 2, Bytes: out[1].Bytes, Status: otlplog.Dropped}) ||
		out[2].Status != otlplog.Delivered || out[2].First != 3 || out[2].Last != 4 || out[2].Rejected != 1 {
		t.Fatalf("outcomes %+v", out)
	}
	var bodies []string
	for _, rec := range r.sink.Records() {
		bodies = append(bodies, rec.Body)
	}
	if strings.Join(bodies, "") != "abcd" {
		t.Fatalf("sink got %v, want a b c d", bodies)
	}
	if s := ch.Stats(); s.Refused != 2 || s.Dropped != 2 || s.Delivered != 3 || s.Rejected != 1 {
		t.Fatalf("stats %+v", s)
	}
}

func TestCancelledShutdownSendsNothing(t *testing.T) {
	r := newRig(t)
	var got outcomes
	o := otlplog.Defaults(r.sink.Endpoint())
	o.FlushInterval, o.OnBatch = time.Hour, got.add
	// Many rounds so the goroutine, woken by each Emit, races the shutdown.
	for range 200 {
		ch, err := r.svc.Open(r.p, o)
		if err != nil {
			t.Fatal(err)
		}
		ch.Emit(otlplog.Record{Body: "a"})
		ch.Emit(otlplog.Record{Body: "b"})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = ch.Shutdown(ctx)
	}
	if n := len(r.sink.Requests()); n != 0 {
		t.Errorf("%d requests after cancelled shutdowns", n)
	}
	if n := got.records(otlplog.Cancelled); n != 400 {
		t.Errorf("%d records reported cancelled, want 400", n)
	}
}

func TestStalledOrTruncatedAcknowledgementIsNotDelivered(t *testing.T) {
	r := newRig(t, otlpsink.Reply{StallBody: true, Body: `{"partialSuccess":{`},
		otlpsink.Reply{Short: 50, Body: `{}`}, otlpsink.Reply{})
	var got outcomes
	o := otlplog.Defaults(r.sink.Endpoint())
	o.MaxBatchRecords, o.RequestTimeout, o.OnBatch = 1, 300*time.Millisecond, got.add
	ch := r.open(t, o)
	ch.Emit(otlplog.Record{Body: "stalled"})
	ch.Emit(otlplog.Record{Body: "truncated then retried"})
	drain(t, ch)
	out := got.get()
	if len(out) != 2 || out[0].Status != otlplog.Failed || out[1].Status != otlplog.Delivered {
		t.Fatalf("outcomes %+v, want failed (stalled body past the deadline) then delivered", out)
	}
	if n := len(r.sink.Requests()); n != 3 {
		t.Fatalf("%d requests, want 3 (stalled, truncated, retry)", n)
	}
	if s := ch.Stats(); s.Delivered != 1 || s.Failed != 1 {
		t.Fatalf("stats %+v", s)
	}
}

func TestOffSwitchCancelsARetryWait(t *testing.T) {
	r := newRig(t, otlpsink.Reply{Status: 503, RetryAfter: "5"})
	var got outcomes
	o := otlplog.Defaults(r.sink.Endpoint())
	o.MaxBatchRecords, o.OnBatch = 1, got.add
	ch := r.open(t, o)
	ch.Emit(otlplog.Record{Body: "busy"})
	if !r.sink.Wait(5*time.Second, func(q []otlpsink.Request) bool { return len(q) == 1 }) {
		t.Fatal("no request")
	}
	start := time.Now()
	r.gate.SetOff(true)
	select {
	case <-ch.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the retry wait outlived the off-switch")
	}
	if time.Since(start) > 3*time.Second || len(r.sink.Requests()) != 1 {
		t.Fatalf("retried after the switch: %d requests", len(r.sink.Requests()))
	}
	if out := got.get(); len(out) != 1 || out[0].Status != otlplog.Cancelled {
		t.Fatalf("outcomes %+v, want one cancelled", out)
	}
}

func TestResourceIsEvaluatedOnceAtTheFirstRecord(t *testing.T) {
	r := newRig(t)
	calls := 0
	o := otlplog.Defaults(r.sink.Endpoint())
	o.Resource = func() []slog.Attr { calls++; return []slog.Attr{slog.String("service.name", "dsh")} }
	ch := r.open(t, o)
	if calls != 0 {
		t.Fatalf("resource evaluated %d times at open", calls)
	}
	ch.Emit(otlplog.Record{Body: "1"})
	ch.Emit(otlplog.Record{Body: "2"})
	drain(t, ch)
	if calls != 1 {
		t.Fatalf("resource evaluated %d times, want 1", calls)
	}
	bad := otlplog.Defaults(r.sink.Endpoint())
	bad.Resource = func() []slog.Attr { return []slog.Attr{slog.Any("x", struct{}{})} }
	ch2 := r.open(t, bad)
	if _, ok := ch2.Emit(otlplog.Record{Body: "x"}); ok || ch2.Stats().Refused != 1 {
		t.Fatal("a record under an unencodable resource was accepted")
	}
}

// The component provides the service over egress; a channel opened under a
// fiber drains when the fiber unloads.
func TestComponentChannelDrainsOnUnload(t *testing.T) {
	r := newRig(t)
	root := testkit.Tree(t)
	eg, err := root.Use(r.egrec.Component(), egress.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := eg.Wait(); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(otlplog.Component, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	if n := len(r.sink.Requests()); n != 0 {
		t.Fatalf("mounting sent %d requests", n)
	}
	var ch *otlplog.Channel
	o := otlplog.Defaults(r.sink.Endpoint())
	o.FlushInterval = time.Hour
	g, err := root.Inject([]string{otlplog.Key.Name()}, func(c *cordis.Context) error {
		svc, err := otlplog.Key.Get(c)
		if err != nil {
			return err
		}
		ch, err = svc.NewChannel(c, r.p, o)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	ch.Emit(otlplog.Record{Body: "queued at unload"})
	if _, ok := ch.Emit(otlplog.Record{Body: strings.Repeat("z", 2*otlplog.OrdinaryMaxRequestBytes)}); ok {
		t.Fatal("an oversized record was accepted") // its refusal logs through the fiber's logger
	}
	g.Dispose()
	select {
	case <-ch.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the channel outlived its fiber")
	}
	if recs := r.sink.Records(); len(recs) != 1 || recs[0].Body != "queued at unload" {
		t.Fatalf("sink got %+v, want the queued record drained", recs)
	}
	if _, ok := ch.Emit(otlplog.Record{Body: "late"}); ok {
		t.Fatal("Emit accepted a record after unload")
	}
	if it := otlplog.Item(); it.Name != otlplog.Name || it.Component != otlplog.Component {
		t.Fatalf("item %+v", it)
	}
}

func TestEncodingHeadersAndGzip(t *testing.T) {
	r := newRig(t)
	o := otlplog.Defaults(r.sink.Endpoint())
	o.Gzip, o.Headers = true, map[string]string{"X-Tenant": "t1"}
	o.Resource = func() []slog.Attr { return []slog.Attr{slog.String("service.name", "dsh")} }
	ch := r.open(t, o)
	ch.Emit(otlplog.Record{EventName: "dsh.turn", Body: "hello", Level: slog.LevelWarn, Attrs: []slog.Attr{
		slog.String("s", "v"), slog.Int("i", 7), slog.Bool("b", true), slog.Group("g", slog.Float64("f", 1.5)),
	}})
	drain(t, ch)
	reqs := r.sink.Requests()
	if len(reqs) != 1 || !reqs[0].Gzip || reqs[0].Header.Get("X-Tenant") != "t1" ||
		reqs[0].Header.Get("Content-Type") != "application/json" {
		t.Fatalf("requests %+v", reqs)
	}
	rec := reqs[0].Records[0]
	if rec.EventName != "dsh.turn" || rec.Body != "hello" || rec.Severity != 13 {
		t.Fatalf("record %+v", rec)
	}
	want := map[string]string{
		"s": `{"stringValue":"v"}`, "i": `{"intValue":"7"}`, "b": `{"boolValue":true}`,
		"g": `{"kvlistValue":{"values":[{"key":"f","value":{"doubleValue":1.5}}]}}`,
	}
	for k, v := range want {
		var a, b any
		_ = json.Unmarshal(rec.Attributes[k], &a)
		_ = json.Unmarshal([]byte(v), &b)
		if ja, _ := json.Marshal(a); string(ja) != func() string { jb, _ := json.Marshal(b); return string(jb) }() {
			t.Errorf("attribute %s = %s, want %s", k, rec.Attributes[k], v)
		}
	}
}

func TestValueKindsSeveritiesAndRetryDate(t *testing.T) {
	r := newRig(t, otlpsink.Reply{Status: 429, RetryAfter: time.Now().Add(-time.Second).UTC().Format(http.TimeFormat)})
	o := otlplog.Defaults(r.sink.Endpoint())
	o.FlushInterval = time.Hour
	ch := r.open(t, o)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, l := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelError} {
		ch.Emit(otlplog.Record{Body: l.String(), Level: l, Attrs: []slog.Attr{
			slog.Uint64("u", 3), slog.Duration("d", time.Second), slog.Time("t", at), slog.Float64("f", 2),
		}})
	}
	for name, a := range map[string]slog.Attr{
		"nan": slog.Float64("f", math.NaN()), "huge": slog.Uint64("u", math.MaxUint64),
		"nested": slog.Group("g", slog.Group("h", slog.Int("i", 1))),
	} {
		if _, ok := ch.Emit(otlplog.Record{Body: name, Attrs: []slog.Attr{a}}); ok {
			t.Errorf("%s: accepted", name)
		}
	}
	drain(t, ch)
	reqs := r.sink.Requests()
	if len(reqs) != 2 || len(reqs[1].Records) != 3 {
		t.Fatalf("%d requests: want a 429 retried by its date, carrying 3 records", len(reqs))
	}
	recs := reqs[1].Records
	for i, want := range []int{5, 9, 17} {
		if recs[i].Severity != want {
			t.Errorf("record %d severity %d, want %d", i, recs[i].Severity, want)
		}
	}
	a := recs[0].Attributes
	if string(a["u"]) != `{"intValue":"3"}` || string(a["d"]) != `{"intValue":"1000000000"}` ||
		string(a["t"]) != `{"stringValue":"2026-01-02T03:04:05Z"}` || string(a["f"]) != `{"doubleValue":2}` {
		t.Errorf("attributes %s %s %s %s", a["u"], a["d"], a["t"], a["f"])
	}
	for s, want := range map[otlplog.Status]string{otlplog.Delivered: "delivered", otlplog.Failed: "failed",
		otlplog.Dropped: "dropped", otlplog.Cancelled: "cancelled", 0: "status(0)"} {
		if s.String() != want {
			t.Errorf("%d.String() = %q", s, s.String())
		}
	}
}

func equal(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
