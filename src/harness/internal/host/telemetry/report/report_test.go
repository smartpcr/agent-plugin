package report_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/report"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Declared for its side effect: the tests record test.page_view by name.
var _ = report.Declare(report.Product, report.Event("test.page_view", report.EnumField("view", "chat", "settings")))

var bg = context.Background()

type rig struct {
	sink *uploadsink.Sink
	gate *sharing.Gate
	db   *sqlite.Store
	ids  *identity.Service
	svc  *report.Service
}

// newRig is a reporter whose analytics and telemetry kinds point at an
// uploadsink, each on when its flag says so.
func newRig(t *testing.T, analytics, telemetry bool) *rig {
	t.Helper()
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: analytics, Endpoint: sink.Endpoint(string(sharing.Analytics))},
		sharing.Telemetry: {Enabled: telemetry, Endpoint: sink.Endpoint(string(sharing.Telemetry))},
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
	svc := report.New(report.Options{
		Gate: gate, Exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service()), Identity: ids,
		Config: report.Config{FlushInterval: 10 * time.Millisecond}, Version: "1.2.3", OS: "linux", Owner: t.Context(),
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(bg, otlplog.DrainTimeout)
		defer cancel()
		_ = svc.Close(ctx)
	})
	return &rig{sink: sink, gate: gate, db: db, ids: ids, svc: svc}
}

// otlp is the part of an OTLP/HTTP JSON logs request the tests read.
type otlp struct {
	ResourceLogs []struct {
		Resource struct {
			Attributes []struct {
				Key   string
				Value struct{ StringValue string }
			}
		}
		ScopeLogs []struct {
			LogRecords []struct {
				EventName  string
				Attributes []struct {
					Key   string
					Value json.RawMessage
				}
			}
		}
	}
}

func decode(t *testing.T, r uploadsink.Request) otlp {
	t.Helper()
	var o otlp
	if err := json.Unmarshal(r.Body, &o); err != nil {
		t.Fatalf("request to %s is not OTLP JSON: %v", r.Path, err)
	}
	return o
}

func events(t *testing.T, reqs []uploadsink.Request) []string {
	t.Helper()
	var out []string
	for _, r := range reqs {
		for _, rl := range decode(t, r).ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					out = append(out, lr.EventName)
				}
			}
		}
	}
	return out
}

func waitFor(t *testing.T, s *uploadsink.Sink, n int) []uploadsink.Request {
	t.Helper()
	if !s.Wait(5*time.Second, func(r []uploadsink.Request) bool { return len(r) >= n }) {
		t.Fatalf("the collector got %d requests, want %d", s.Count(), n)
	}
	return s.Requests()
}

// DH-T-HOST-21: an event with a free-text field, an identity field or a bad key
// fails its declaration (Declare panics, so start-up fails); the built-in
// operational catalogue is process.start, process.fatal and component.failed.
//
//dsh:test DH-T-HOST-21
func TestDeclarationRefusesFreeTextAndIdentity(t *testing.T) {
	cases := map[string]report.Entry{
		"free string":    report.Event("test.bad_free", report.Field{Name: "note"}),
		"empty enum":     report.Event("test.bad_enum", report.EnumField("view")),
		"free enum":      report.Event("test.bad_value", report.EnumField("view", "Any Text")),
		"identity field": report.Event("test.bad_user", report.EnumField("user_id", "a")),
		"session field":  report.Event("test.bad_session", report.BoolField("session")),
		"twice":          report.Event("test.bad_twice", report.BoolField("on"), report.IntField("on")),
		"bad bucket":     report.Event("test.bad_bucket", report.BucketField("took", time.Second, time.Second)),
		"bad key":        report.Event("Page View"),
		"duplicate key":  report.Event("process.start"),
	}
	for name, e := range cases {
		if _, err := report.TryDeclare(report.Product, e); !herr.Has(err, report.ReasonDeclaration) {
			t.Errorf("%s: declared, err %v", name, err)
		}
		if _, ok := report.Lookup(e.Key); ok && e.Key != "process.start" {
			t.Errorf("%s: a refused declaration was registered", name)
		}
	}
	if _, err := report.TryDeclare("nowhere", report.Event("test.nowhere")); !herr.Has(err, report.ReasonDeclaration) {
		t.Errorf("an unknown channel was accepted: %v", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Declare of a free-text field did not panic")
			}
		}()
		report.Declare(report.Operational, report.Event("test.panics", report.Field{Name: "note"}))
	}()
	if got := report.Builtin.Keys(); !slices.Equal(got, []string{"process.start", "process.fatal", "component.failed"}) || report.Builtin.Channel() != report.Operational {
		t.Errorf("the built-in catalogue is %s %v", report.Builtin.Channel(), got)
	}
}

// M5 scenario "Undeclared event refused": an extra free-text field, an
// undeclared key, a missing field and a value outside the set are refused with
// their codes, and nothing is queued, no permit taken and no identifier made.
//
//dsh:test DH-T-HOST-22
func TestUndeclaredEventAndFieldAreRefusedAndNothingQueued(t *testing.T) {
	r := newRig(t, true, true)
	cases := []struct {
		key    string
		fields report.Fields
		want   herr.Reason
	}{
		{"test.page_view", report.Fields{"view": "chat", "note": "the user typed this"}, report.ReasonUndeclaredField},
		{"test.not_declared", report.Fields{}, report.ReasonUndeclaredEvent},
		{"test.page_view", report.Fields{}, report.ReasonMissingField},
		{"test.page_view", report.Fields{"view": "somewhere else"}, report.ReasonFieldValue},
		{"test.page_view", report.Fields{"view": 3}, report.ReasonFieldValue},
	}
	for _, c := range cases {
		if err := r.svc.Record(bg, c.key, c.fields); !herr.Has(err, c.want) {
			t.Errorf("Record(%s, %v) = %v, want %s", c.key, c.fields, err, c.want)
		}
	}
	if st := r.svc.Stats(); st.Refused != len(cases) || st.Sent != 0 || st.Dropped != 0 {
		t.Errorf("stats %+v", st)
	}
	if r.svc.PermitContext(report.Product) != nil || r.gate.Live() != 0 {
		t.Error("a refused record took a permit")
	}
	if _, ok, _ := r.ids.Current(bg); ok {
		t.Error("a refused record created the installation identifier")
	}
	closeNow(t, r.svc)
	if n := r.sink.Count(); n != 0 {
		t.Errorf("the collector got %d requests", n)
	}
}

// DH-T-HOST-22: analytics on and telemetry off sends only product events, and
// the reverse sends only operational ones, each to its own kind's endpoint.
//
//dsh:test DH-T-HOST-22
func TestOnlyTheChannelWhoseKindIsOnSends(t *testing.T) {
	for _, c := range []struct {
		name                 string
		analytics, telemetry bool
		kind, event          string
	}{
		{"analytics only", true, false, "analytics", "test.page_view"},
		{"telemetry only", false, true, "telemetry", "process.start"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.analytics, c.telemetry)
			if err := r.svc.Record(bg, "test.page_view", report.Fields{"view": "chat"}); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.Record(bg, "process.start", report.Fields{"os": "linux"}); err != nil {
				t.Fatal(err)
			}
			closeNow(t, r.svc)
			reqs := r.sink.Requests()
			if kinds := r.sink.Kinds(); !slices.Equal(kinds, []string{c.kind}) {
				t.Errorf("requests reached %v, want only %s", kinds, c.kind)
			}
			if got := events(t, reqs); !slices.Equal(got, []string{c.event}) {
				t.Errorf("events sent %v, want [%s]", got, c.event)
			}
			if st := r.svc.Stats(); st.Sent != 1 || st.Dropped != 1 {
				t.Errorf("stats %+v", st)
			}
		})
	}
}

// DH-T-HOST-21: no identifier exists before the first accepted record (a
// dropped one makes none), and the sent resource has exactly the five
// attributes, its installation id the one the home now holds.
//
//dsh:test DH-T-HOST-21
func TestResourceHasFiveAttributesAndTheIdentifierIsLazy(t *testing.T) {
	r := newRig(t, false, true)
	if err := r.svc.Record(bg, "test.page_view", report.Fields{"view": "settings"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.ids.Current(bg); ok {
		t.Fatal("a dropped record created the installation identifier")
	}
	if err := r.svc.Record(bg, "component.failed", report.Fields{"phase": "load", "required": true}); err != nil {
		t.Fatal(err)
	}
	id, ok, err := r.ids.Current(bg)
	if err != nil || !ok {
		t.Fatalf("the first accepted record made no identifier: %v", err)
	}
	reqs := waitFor(t, r.sink, 1)
	got := map[string]string{}
	for _, rl := range decode(t, reqs[0]).ResourceLogs {
		for _, a := range rl.Resource.Attributes {
			got[a.Key] = a.Value.StringValue
		}
	}
	want := map[string]string{
		"service.name": report.ServiceName, "service.version": "1.2.3", "os.type": "linux",
		"host.arch": got["host.arch"], "dsh.installation.id": id,
	}
	if len(got) != 5 || got["host.arch"] == "" {
		t.Fatalf("resource %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("resource %s = %q, want %q", k, got[k], v)
		}
	}
}

// M5 scenario "Off-switch silences every automatic sender": with analytics and
// telemetry on, the off-switch ends each permit's context with
// sharing/withdrawn and no later record reaches the collector.
//
//dsh:test DH-T-HOST-22
func TestTheOffSwitchSilencesBothChannels(t *testing.T) {
	r := newRig(t, true, true)
	if err := r.svc.Record(bg, "test.page_view", report.Fields{"view": "chat"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Record(bg, "process.fatal", report.Fields{"status": 70, "source": "panic"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, r.sink, 2)
	ctxs := map[report.Channel]context.Context{}
	for _, c := range []report.Channel{report.Product, report.Operational} {
		if ctxs[c] = r.svc.PermitContext(c); ctxs[c] == nil {
			t.Fatalf("%s has no permit after a sent record", c)
		}
	}
	before := r.sink.Count()
	r.gate.SetOff(true)
	for c, ctx := range ctxs {
		if err := context.Cause(ctx); !herr.Has(err, sharing.ReasonWithdrawn) {
			t.Errorf("%s permit ended with %v, want sharing/withdrawn", c, err)
		}
	}
	for range 5 {
		_ = r.svc.Record(bg, "test.page_view", report.Fields{"view": "settings"})
		_ = r.svc.Record(bg, "process.start", report.Fields{"os": "other"})
	}
	if st := r.svc.Stats(); st.Dropped != 10 || st.Sent != 2 {
		t.Errorf("stats %+v", st)
	}
	closeNow(t, r.svc)
	if n := r.sink.Count(); n != before {
		t.Errorf("the collector got %d requests after the off-switch", n-before)
	}
}

// closeNow drains and closes svc's channels, so the collector has every
// request the reporter will ever send.
func closeNow(t *testing.T, svc *report.Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, otlplog.DrainTimeout)
	defer cancel()
	if err := svc.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
}
