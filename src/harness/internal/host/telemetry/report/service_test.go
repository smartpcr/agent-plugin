package report_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/report"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var _ = report.Declare(report.Operational, report.Event("test.encode",
	report.BucketField("took", 100*time.Millisecond, time.Second), report.IntField("count"), report.BoolField("cached")))

// Lookup and Catalog hand out copies: changing a returned field's values or
// replacing the field changes neither the next read nor what Record accepts.
func TestLookupAndCatalogCannotChangeTheRegistry(t *testing.T) {
	d, ok := report.Lookup("process.start")
	if !ok {
		t.Fatal("process.start is not declared")
	}
	d.Entry.Fields[0].Values[0] = "anything"
	d.Entry.Fields[0] = report.EnumField("user_id", "someone")
	all := report.Catalog()
	for i := range all {
		for j := range all[i].Entry.Fields {
			all[i].Entry.Fields[j].Values = append(all[i].Entry.Fields[j].Values[:0], "anything")
			all[i].Entry.Fields[j].Bounds = nil
		}
	}
	again, _ := report.Lookup("process.start")
	if f := again.Entry.Fields[0]; f.Name != "os" || !slices.Equal(f.Values, []string{"windows", "linux", "darwin", "other"}) {
		t.Fatalf("process.start's field became %+v", f)
	}
	if _, err := report.Encode("process.start", report.Fields{"os": "anything"}); !herr.Has(err, report.ReasonFieldValue) {
		t.Errorf("a value written into a returned copy was accepted: %v", err)
	}
	if _, err := report.Encode("process.start", report.Fields{"os": "windows"}); err != nil {
		t.Errorf("a declared value was refused after a copy changed: %v", err)
	}
	if _, err := report.Encode("test.encode", report.Fields{"took": 2 * time.Second, "count": 1, "cached": true}); err != nil {
		t.Errorf("a bucket whose returned bounds were cleared no longer encodes: %v", err)
	}

	var keys []string
	for _, d := range report.Catalog() {
		keys = append(keys, string(d.Channel)+" "+d.Entry.Key)
	}
	if !slices.IsSorted(keys) {
		t.Errorf("Catalog is not sorted by channel then key: %v", keys)
	}
	for _, k := range []string{"operational component.failed", "operational process.fatal", "operational process.start", "product test.page_view"} {
		if !slices.Contains(keys, k) {
			t.Errorf("Catalog lacks %s: %v", k, keys)
		}
	}
}

// Each field kind encodes to its attribute: a duration as the label of its
// bucket, an integer of any width up to 32 bits unsigned, a boolean; anything
// else is report/field-value naming the kind it wanted.
func TestFieldsEncodeByKind(t *testing.T) {
	label := func(d time.Duration) string {
		attrs, err := report.Encode("test.encode", report.Fields{"took": d, "count": 0, "cached": false})
		if err != nil {
			t.Fatalf("took %s: %v", d, err)
		}
		return attrs[2].Value.String()
	}
	for d, want := range map[time.Duration]string{0: "le_100ms", 100 * time.Millisecond: "le_100ms", 101 * time.Millisecond: "le_1s", time.Second: "le_1s", time.Minute: "gt_1s"} {
		if got := label(d); got != want {
			t.Errorf("took %s is %q, want %q", d, got, want)
		}
	}
	attrs, err := report.Encode("test.encode", report.Fields{"took": time.Millisecond, "count": int64(7), "cached": true})
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{attrs[0].Key, attrs[1].Key, attrs[2].Key}; !slices.Equal(got, []string{"cached", "count", "took"}) {
		t.Errorf("attributes are not sorted by name: %v", got)
	}
	if attrs[0].Value.Kind() != slog.KindBool || attrs[1].Value.Int64() != 7 {
		t.Errorf("attributes %v", attrs)
	}
	for _, n := range []any{int(1), int8(1), int16(1), int32(1), int64(1), uint8(1), uint16(1), uint32(1)} {
		if _, err := report.Encode("test.encode", report.Fields{"took": time.Millisecond, "count": n, "cached": true}); err != nil {
			t.Errorf("count %T refused: %v", n, err)
		}
	}
	for _, c := range []struct {
		fields report.Fields
		want   string
	}{
		{report.Fields{"took": -time.Second, "count": 1, "cached": true}, "non-negative time.Duration"},
		{report.Fields{"took": "slow", "count": 1, "cached": true}, "non-negative time.Duration"},
		{report.Fields{"took": time.Second, "count": uint64(1), "cached": true}, "integer"},
		{report.Fields{"took": time.Second, "count": 1, "cached": "yes"}, "bool"},
	} {
		_, err := report.Encode("test.encode", c.fields)
		if !herr.Has(err, report.ReasonFieldValue) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want report/field-value naming %s", c.fields, err, c.want)
		}
	}
}

// report.Config: zero fields take the defaults, set ones are carried to the
// exporter, and a negative limit, a batch above the queue or a request above
// otlplog's hard ceiling is refused, also at load.
func TestConfigDefaultsLimitsAndRefusals(t *testing.T) {
	o := report.Config{}.Options("https://collector.example/v1/logs")
	if !o.Gzip || o.MaxQueue != 2048 || o.MaxBatchRecords != 512 || o.MaxRequestBytes != 1_000_000 ||
		o.FlushInterval != 30*time.Second || o.RequestTimeout != 15*time.Second || o.Scope.Name != report.Name {
		t.Errorf("defaults %+v", o)
	}
	off := false
	o = report.Config{Gzip: &off, MaxQueue: 10, MaxBatchRecords: 5, MaxRequestBytes: 4096, FlushInterval: time.Second, RequestTimeout: 2 * time.Second}.Options("e")
	if o.Gzip || o.MaxQueue != 10 || o.MaxBatchRecords != 5 || o.MaxRequestBytes != 4096 || o.FlushInterval != time.Second || o.RequestTimeout != 2*time.Second || o.Endpoint != "e" {
		t.Errorf("set limits %+v", o)
	}
	bad := []report.Config{
		{MaxQueue: -1}, {RequestTimeout: -time.Second},
		{MaxQueue: 4, MaxBatchRecords: 5},
		{MaxRequestBytes: otlplog.HardMaxRequestBytes + 1},
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v validated", c)
		}
	}
	if err := (report.Config{}).Validate(); err != nil {
		t.Errorf("the zero config is refused: %v", err)
	}
	root, _, _ := mountable(t)
	f, err := root.Use(report.Component, bad[2])
	if err == nil {
		err = f.Wait()
	}
	if err == nil {
		t.Errorf("host.report loaded with a batch above its queue: %s", f.State())
	}
}

// A reporter without a gate, an identity service or an exporter, or one that
// is closed, sends nothing: the record is dropped, and only a permitted
// channel with no exporter is an error.
func TestARecordWithNothingToSendItIsDropped(t *testing.T) {
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Telemetry: {Enabled: true, Endpoint: sink.Endpoint("telemetry")},
	}}, nil)
	db, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	ids, err := identity.Open(bg, db, identity.Options{Gate: identity.SharingGate(gate, nil)})
	if err != nil {
		t.Fatal(err)
	}
	ev := report.Fields{"os": "other"}
	for name, o := range map[string]report.Options{"no gate": {}, "no identity": {Gate: gate}} {
		svc := report.New(o)
		if err := svc.Record(bg, "process.start", ev); err != nil || svc.Stats().Dropped != 1 {
			t.Errorf("%s: %v, stats %+v", name, err, svc.Stats())
		}
	}
	svc := report.New(report.Options{Gate: gate, Identity: ids})
	if err := svc.Record(bg, "process.start", ev); err == nil || svc.Stats().Dropped != 1 || gate.Live() != 0 {
		t.Errorf("no exporter: %v, stats %+v, %d live permits", err, svc.Stats(), gate.Live())
	}
	svc = report.New(report.Options{Gate: gate, Identity: ids, Exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service())})
	closeNow(t, svc)
	if err := svc.Record(bg, "process.start", ev); err != nil || svc.Stats().Dropped != 1 || sink.Count() != 0 {
		t.Errorf("closed: %v, stats %+v, %d requests", err, svc.Stats(), sink.Count())
	}
}

// identity contract (interaction-credentials.md: records before and after a
// reset cannot be joined): a reset through another store on the same home,
// while a channel is open, retires that channel; the next record goes out with
// the new identifier and none after the reset carries the old one.
func TestARecordAfterAnIdentityResetCarriesTheNewIdentifier(t *testing.T) {
	r := newRig(t, false, true)
	if err := r.svc.Record(bg, "process.start", report.Fields{"os": "linux"}); err != nil {
		t.Fatal(err)
	}
	first := resourceIDs(t, waitFor(t, r.sink, 1))
	old, _, _ := r.ids.Current(bg)
	if !slices.Equal(first, []string{old}) {
		t.Fatalf("first request carried %v, want [%s]", first, old)
	}
	permit := r.svc.PermitContext(report.Operational)
	if permit == nil {
		t.Fatal("no operational lane is open after the first record")
	}
	other, err := identity.Open(bg, r.db, identity.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Reset(bg); err != nil {
		t.Fatal(err)
	}
	// The background recheck, not Record, notices the reset and retires the
	// lane; retiring it releases its permit, which ends the permit's context.
	select {
	case <-permit.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the lane carrying the old identifier was not retired after the reset")
	}
	if err := r.svc.Record(bg, "process.fatal", report.Fields{"status": 1, "source": "runtime"}); err != nil {
		t.Fatal(err)
	}
	closeNow(t, r.svc)
	now, ok, _ := r.ids.Current(bg)
	if !ok || now == old {
		t.Fatalf("no new identifier after the reset: %q (old %q)", now, old)
	}
	ids := resourceIDs(t, r.sink.Requests())
	if !slices.Equal(ids, []string{old, now}) {
		t.Errorf("requests carried identifiers %v, want [%s %s]", ids, old, now)
	}
	if got := events(t, r.sink.Requests()); !slices.Equal(got, []string{"process.start", "process.fatal"}) {
		t.Errorf("events %v", got)
	}
}

// slowIdentity counts the identity service's calls and, while blocked, holds
// each one until its context ends, as a locked home would.
type slowIdentity struct {
	report.Identity
	calls   atomic.Int32
	blocked atomic.Bool
}

func (s *slowIdentity) wait(ctx context.Context) error {
	s.calls.Add(1)
	if s.blocked.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (s *slowIdentity) Ensure(ctx context.Context, p identity.Purpose) (string, error) {
	if err := s.wait(ctx); err != nil {
		return "", err
	}
	return s.Identity.Ensure(ctx, p)
}

func (s *slowIdentity) Current(ctx context.Context) (string, bool, error) {
	if err := s.wait(ctx); err != nil {
		return "", false, err
	}
	return s.Identity.Current(ctx)
}

// web.Usage must not block: once a channel's lane is open, Record reads
// nothing from the home, so a home that never answers neither delays nor
// drops page views and operational events.
func TestRecordOnAnOpenLaneDoesNoDatabaseWork(t *testing.T) {
	r := newRig(t, true, true)
	ids := &slowIdentity{Identity: r.ids}
	svc := report.New(report.Options{
		Gate: r.gate, Exporter: otlplog.New(egresstest.New(t, r.sink.Origin()).Service()), Identity: ids,
		Config: report.Config{FlushInterval: 10 * time.Millisecond}, IdentityCheck: time.Hour,
	})
	if err := svc.Record(bg, "test.page_view", report.Fields{"view": "chat"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Record(bg, "process.start", report.Fields{"os": "linux"}); err != nil {
		t.Fatal(err)
	}
	ids.blocked.Store(true)
	ids.calls.Store(0)
	for range 100 {
		if err := svc.Record(bg, "test.page_view", report.Fields{"view": "settings"}); err != nil {
			t.Fatal(err)
		}
		if err := svc.Record(bg, "process.start", report.Fields{"os": "other"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := ids.calls.Load(); n != 0 {
		t.Errorf("Record on open lanes called the identity service %d times", n)
	}
	if st := svc.Stats(); st.Sent != 202 || st.Dropped != 0 {
		t.Errorf("stats %+v", st)
	}
	closeNow(t, svc)
	if got := len(events(t, r.sink.Requests())); got != 202 {
		t.Errorf("the collector got %d records, want 202", got)
	}
}

// Opening a lane reads the home for at most report.IdentityTimeout, even under
// a context with no deadline: a home that never answers drops the record.
func TestOpeningALaneOnAStuckHomeIsBounded(t *testing.T) {
	r := newRig(t, false, true)
	ids := &slowIdentity{Identity: r.ids}
	ids.blocked.Store(true)
	svc := report.New(report.Options{Gate: r.gate, Exporter: otlplog.New(egresstest.New(t, r.sink.Origin()).Service()), Identity: ids})
	t.Cleanup(func() { closeNow(t, svc) })
	start := time.Now()
	err := svc.Record(context.WithoutCancel(bg), "process.start", report.Fields{"os": "linux"})
	if took := time.Since(start); took > report.IdentityTimeout+time.Second {
		t.Errorf("Record waited %s on a stuck home", took)
	}
	if !errors.Is(err, context.DeadlineExceeded) || svc.Stats().Dropped != 1 || svc.PermitContext(report.Operational) != nil {
		t.Errorf("Record on a stuck home: %v, stats %+v", err, svc.Stats())
	}
}

// Unloading the mounted host.report drains what its channels hold before their
// permits are released: records queued behind an hour-long flush interval
// reach the collector at unload, and no permit is left live.
func TestUnloadingTheComponentDrainsBeforeReleasingPermits(t *testing.T) {
	root, sink, gate := mountable(t)
	f, err := root.Use(report.Component, report.Config{FlushInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil || f.State() != cordis.Active {
		t.Fatalf("host.report is %s: %v", f.State(), err)
	}
	rep, ok := report.Key.Lookup(root)
	if !ok {
		t.Fatal("host.report provides no reporter")
	}
	for range 3 {
		if err := rep.Record(bg, "test.page_view", report.Fields{"view": "chat"}); err != nil {
			t.Fatal(err)
		}
		if err := rep.Record(bg, "process.start", report.Fields{"os": "darwin"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := sink.Count(); n != 0 || gate.Live() != 2 {
		t.Fatalf("before unload: %d requests, %d live permits", n, gate.Live())
	}
	f.Dispose()
	_ = f.Wait()
	if gate.Live() != 0 {
		t.Errorf("%d permits live after unload", gate.Live())
	}
	if _, ok := report.Key.Lookup(root); ok {
		t.Error("the reporter outlives its unloaded component")
	}
	got := events(t, sink.Requests())
	slices.Sort(got)
	want := []string{"process.start", "process.start", "process.start", "test.page_view", "test.page_view", "test.page_view"}
	if !slices.Equal(got, want) {
		t.Errorf("unload delivered %v, want %v", got, want)
	}
}

// mountable is a tree providing what host.report injects: a gate with both
// kinds on and pointed at an uploadsink, the exporter and a home database.
func mountable(t *testing.T) (*cordis.Context, *uploadsink.Sink, *sharing.Gate) {
	t.Helper()
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: true, Endpoint: sink.Endpoint("analytics")},
		sharing.Telemetry: {Enabled: true, Endpoint: sink.Endpoint("telemetry")},
	}}, nil)
	db, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	root := testkit.Tree(t)
	if _, err := sharing.ConfiguredKey.Provide(root, gate); err != nil {
		t.Fatal(err)
	}
	if _, err := otlplog.Key.Provide(root, otlplog.New(egresstest.New(t, sink.Origin()).Service())); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.DBKey.Provide(root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	return root, sink, gate
}

// host.report's exporter diagnostics go to the fiber's logger at their level.
func TestExporterDiagnosticsReachTheFiberLogger(t *testing.T) {
	l := report.LogTo(testkit.Tree(t).Logger()).With("a", 1).WithGroup("g")
	if !l.Enabled(bg, slog.LevelDebug) {
		t.Error("the handler drops a level")
	}
	l.Info("otlplog: batch sent", "records", 2)
	l.Warn("otlplog: record refused", "why", "too big")
}

func resourceIDs(t *testing.T, reqs []uploadsink.Request) []string {
	t.Helper()
	var out []string
	for _, r := range reqs {
		for _, rl := range decode(t, r).ResourceLogs {
			for _, a := range rl.Resource.Attributes {
				if a.Key == "dsh.installation.id" {
					out = append(out, a.Value.StringValue)
				}
			}
		}
	}
	return out
}
