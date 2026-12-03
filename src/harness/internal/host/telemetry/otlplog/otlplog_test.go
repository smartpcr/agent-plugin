package otlplog_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/otlpsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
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
	p, err := gate.PermitFor(nil, sharing.Telemetry)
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
	ch := r.open(t, o)
	ch.Emit(otlplog.Record{Body: "a"})
	ch.Emit(otlplog.Record{Body: "b"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = ch.Shutdown(ctx)
	if n := len(r.sink.Requests()); n != 0 {
		t.Errorf("%d requests after a cancelled shutdown", n)
	}
	if out := got.get(); len(out) != 1 || out[0].Status != otlplog.Cancelled || out[0].Records != 2 {
		t.Errorf("outcomes %+v, want one cancelled run of 2", out)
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
