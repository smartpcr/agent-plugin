package upload

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

type note struct {
	Text string `json:"text"`
}

var noteType = event.MustDefine(event.Default(), event.Spec[note]{Name: "uploadtest/note", Version: 1})

// fakeSecret has a well-known credential shape the baseline masks.
const fakeSecret = "sk-uploadtestABCDEFGHIJKLMNOP"

// maskSet is a secret store that has released its values: each is masked.
type maskSet []string

func (m maskSet) Snapshot() (secret.Snapshot, *secret.Store) {
	var list []secret.Released
	for _, v := range m {
		list = append(list, secret.Released{Ref: secret.MustParse("secret://uploadtest/mask-set"), Value: secret.NewValue(v)})
	}
	return secret.NewSnapshot(list...), nil
}

// rig is one temp home: a modernc store, a live session, the sharing gate on
// for session-upload to the sink, and the exporter over a recording egress.
type rig struct {
	home     home.Layout
	db       *sqlite.Store
	sessions session.Service
	folds    *views.Registry
	sess     session.Handle
	gate     *sharing.Gate
	sink     *uploadsink.Sink
	exporter *otlplog.Service
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigOf(t, Fold())
}

// newRigOf is newRig with fold as the upload fold.
func newRigOf(t *testing.T, fold views.Definition[State]) *rig {
	t.Helper()
	l := temphome.New(t)
	st, err := sqlite.OpenHome(bg, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	root := cordis.New()
	t.Cleanup(root.Dispose)
	folds := views.New()
	sessions := session.NewService(root, st, session.Config{Folder: folds})
	if _, err := views.Ensure(folds, fold); err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-up"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: sink.Endpoint(string(sharing.SessionUpload))},
	}}, nil)
	return &rig{home: l, db: st, sessions: sessions, folds: folds, sess: h, gate: gate, sink: sink,
		exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service())}
}

// appendNotes appends n notes; note 3 carries a credential.
func (r *rig) appendNotes(t *testing.T, from, n int) {
	t.Helper()
	for i := from; i < from+n; i++ {
		text := "note " + strconv.Itoa(i)
		if i == 3 {
			text += " key=" + fakeSecret
		}
		d, err := noteType.Draft(note{Text: text})
		if err == nil {
			_, err = r.sess.Append(bg, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.sess.Flush(bg); err != nil {
		t.Fatal(err)
	}
}

// service is a Service over the rig's home, holding its upload leases where
// session.upload does.
func (r *rig) service(t *testing.T, reds *Registry, c Config) *Service {
	t.Helper()
	svc, err := New(Options{Sessions: r.sessions, Folds: r.folds, Gate: r.gate, Exporter: r.exporter, Redactors: reds, Config: c,
		Leases: filepath.Join(r.home.Run(), LeaseDir)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return svc
}

// waitEnded waits until session id's reservation is released (the uploader
// recorded its end), then reads the fold.
func waitEnded(t *testing.T, svc *Service, id session.ID) State {
	t.Helper()
	select {
	case <-svc.idle(id):
	case <-time.After(10 * time.Second):
		t.Fatal("the uploader did not stop")
	}
	st, err := svc.Status(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// received is every record body the sink got, in arrival order.
func received(t *testing.T, sink *uploadsink.Sink) []Record {
	t.Helper()
	var out []Record
	for _, req := range sink.Of(string(sharing.SessionUpload)) {
		var env struct {
			ResourceLogs []struct {
				ScopeLogs []struct {
					LogRecords []struct {
						Body struct {
							StringValue string `json:"stringValue"`
						} `json:"body"`
					} `json:"logRecords"`
				} `json:"scopeLogs"`
			} `json:"resourceLogs"`
		}
		if err := json.Unmarshal(req.Body, &env); err != nil {
			t.Fatalf("request body: %v", err)
		}
		for _, rl := range env.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					var rec Record
					if err := json.Unmarshal([]byte(lr.Body.StringValue), &rec); err != nil {
						t.Fatalf("record body: %v", err)
					}
					out = append(out, rec)
				}
			}
		}
	}
	return out
}

// Scenario: Nothing before Authorise, exactly the preview after -- Given a
// temp home session with 40 events and uploadsink, When Preview(30) runs, 10
// more events are appended and Authorise is called, Then zero requests precede
// Authorise and the digest of what uploadsink received equals the preview
// digest of events 0..30.
func TestNothingBeforeAuthoriseExactlyThePreviewAfter(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 40)
	svc := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 8})
	p, err := svc.Preview(bg, r.sess.ID(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if p.Count != 31 || p.Masked[BaselineID] != 1 || p.Destination == "" {
		t.Fatalf("preview count %d, masked %v, destination %q", p.Count, p.Masked, p.Destination)
	}
	page, err := svc.Records(bg, p, Page{Offset: 30})
	if err != nil || len(page) != 1 || page[0].Seq != 30 {
		t.Fatalf("records page: %v %v", page, err)
	}
	r.appendNotes(t, 40, 10)
	if n := r.sink.Count(); n != 0 {
		t.Fatalf("%d requests before Authorise", n)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	if st := waitEnded(t, svc, r.sess.ID()); st.Reason != Completed || st.Next != 31 {
		t.Fatalf("state %+v, want completed through 30", st)
	}
	got := received(t, r.sink)
	if d := Digest(got); d != p.Digest {
		t.Fatalf("received digest %s (%d records), preview %s", d, len(got), p.Digest)
	}
	for _, req := range r.sink.Requests() {
		if strings.Contains(string(req.Body), fakeSecret) {
			t.Fatal("the credential left the machine")
		}
	}
}

// The installation identifier (in the home database, as session.upload opens
// it) does not exist while the user previews or after a refused Authorise; the
// confirmed Authorise creates it, and the sent records follow.
func TestAuthoriseCreatesTheInstallationIdentifier(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 6)
	ids, err := identity.Open(bg, r.db, identity.Options{Gate: identity.SharingGate(r.gate, nil)})
	if err != nil {
		t.Fatal(err)
	}
	reds := NewRegistry(nil)
	svc, err := New(Options{Sessions: r.sessions, Folds: r.folds, Gate: r.gate, Exporter: r.exporter, Redactors: reds, Identity: ids})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	none := func(when string) {
		t.Helper()
		if id, ok, err := ids.Current(bg); ok || err != nil || svc.Installation(bg) != "" {
			t.Fatalf("%s: identifier %q (%v, %v)", when, id, ok, err)
		}
	}
	p, err := svc.Preview(bg, r.sess.ID(), 3)
	if err != nil {
		t.Fatal(err)
	}
	none("after Preview")
	stale := p
	stale.Digest = "sha256:other"
	if _, err := svc.Authorise(bg, stale); !herr.Has(err, ReasonChanged) {
		t.Fatalf("Authorise of a stale preview: %v", err)
	}
	none("after a refused Authorise")
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	id, ok, err := ids.Current(bg)
	if !ok || err != nil || id == "" || svc.Installation(bg) != id {
		t.Fatalf("after Authorise: identifier %q (%v, %v), Installation %q", id, ok, err, svc.Installation(bg))
	}
	if st := waitEnded(t, svc, r.sess.ID()); st.Reason != Completed || Digest(received(t, r.sink)) != p.Digest {
		t.Fatalf("state %+v", st)
	}
}

// A preview whose redactors changed before Authorise is refused, and nothing
// is sent.
func TestAuthoriseRefusesAStalePreview(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 10)
	reds := NewRegistry(nil)
	svc := r.service(t, reds, Config{})
	p, err := svc.Preview(bg, r.sess.ID(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := reds.Add(Redactor{ID: "drop-notes", Version: 1, Apply: func(rec Record) (Record, error) { rec.Withheld = true; return rec, nil }}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); !herr.Has(err, ReasonChanged) {
		t.Fatalf("Authorise of a stale preview: %v", err)
	}
	if _, err := svc.Records(bg, p, Page{}); !herr.Has(err, ReasonChanged) {
		t.Fatalf("Records of a stale preview: %v", err)
	}
	if st, _ := svc.Status(bg, r.sess.ID()); st.Phase != PhaseNone || r.sink.Count() != 0 {
		t.Fatalf("state %+v, %d requests", st, r.sink.Count())
	}
}

// Scenario: Restart resumes only on unchanged fingerprint -- an authorised
// upload stopped after its first batch, as a kill would, resumes after the
// watermark when the host restarts unchanged; with a redactor added before the
// restart it ends needs-reconfirmation and the sink gets nothing more.
//
// A changed baseline secret set (M5-TC-09) keeps the fingerprint but changes
// the redacted digest: it too ends needs-reconfirmation with nothing more sent.
func TestRestartResumesOnlyOnUnchangedFingerprint(t *testing.T) {
	for _, change := range []string{"unchanged", "redactor added", "secret set changed"} {
		t.Run(change, func(t *testing.T) {
			r := newRig(t)
			r.appendNotes(t, 0, 40)
			cfg := Config{MaxBatchRecords: 10}
			first := r.service(t, NewRegistry(nil), cfg)
			stopped := make(chan struct{})
			first.afterDelivered = func(ctx context.Context, _ event.Seq) {
				close(stopped)
				<-ctx.Done()
			}
			p, err := first.Preview(bg, r.sess.ID(), 30)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := first.Authorise(bg, p); err != nil {
				t.Fatal(err)
			}
			<-stopped
			first.Close()
			st, err := first.Status(bg, r.sess.ID())
			if err != nil || st.Phase != PhaseDelivering || st.Next != 10 || r.sink.Count() != 1 {
				t.Fatalf("after the kill: %+v %v, %d requests", st, err, r.sink.Count())
			}

			reds := NewRegistry(nil)
			switch change {
			case "redactor added":
				if err := reds.Add(Redactor{ID: "extra", Version: 1, Apply: func(rec Record) (Record, error) { return rec, nil }}); err != nil {
					t.Fatal(err)
				}
			case "secret set changed":
				// The secret store now holds a value note 25 carries.
				reds = NewRegistry(maskSet{"note 25"})
				if reds.Fingerprint() != p.Fingerprint {
					t.Fatal("a changed secret set changed the fingerprint")
				}
			}
			second := r.service(t, reds, cfg)
			if _, err := second.Resume(bg, r.sess.ID()); err != nil {
				t.Fatal(err)
			}
			st = waitEnded(t, second, r.sess.ID())
			if change != "unchanged" {
				if st.Reason != NeedsReconfirmation || r.sink.Count() != 1 {
					t.Fatalf("state %+v, %d requests; want needs-reconfirmation after 1", st, r.sink.Count())
				}
				return
			}
			got := received(t, r.sink)
			if st.Reason != Completed || Digest(got) != p.Digest {
				t.Fatalf("state %+v; received %d records, digest match %v", st, len(got), Digest(got) == p.Digest)
			}
		})
	}
}

// The off-switch ends a running upload cancelled with nothing sent, and a
// restart with the switch cleared does not resume it (INV-M5-2).
func TestOffSwitchEndsCancelledNotResumed(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 20)
	// The batch never fills and never times out, so it is still queued when
	// the switch is set.
	cfg := Config{MaxBatchRecords: 64, FlushInterval: time.Hour}
	svc := r.service(t, NewRegistry(nil), cfg)
	p, err := svc.Preview(bg, r.sess.ID(), 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	r.gate.SetOff(true)
	if st := waitEnded(t, svc, r.sess.ID()); st.Reason != Cancelled {
		t.Fatalf("state %+v, want cancelled", st)
	}
	r.gate.SetOff(false)
	svc.Close()
	again := r.service(t, NewRegistry(nil), cfg)
	st, err := again.Resume(bg, r.sess.ID())
	if err != nil || st.Phase != PhaseEnded || st.Reason != Cancelled {
		t.Fatalf("resume after the switch: %+v %v", st, err)
	}
	if n := r.sink.Count(); n != 0 {
		t.Fatalf("%d requests", n)
	}
	if _, err := again.Authorise(bg, Preview{}); err == nil {
		t.Fatal("Authorise of an empty preview succeeded")
	}
}

// The registry refuses a redactor without an id, version or Apply, one whose
// id holds @ or a newline, the baseline's id and a mounted id, and its
// fingerprint stays that of the rule set it holds.
func TestRegistryRefusesAnInvalidOrDuplicateRedactor(t *testing.T) {
	keep := func(rec Record) (Record, error) { return rec, nil }
	reds := NewRegistry(nil)
	base := reds.Fingerprint()
	for _, bad := range []Redactor{
		{Version: 1, Apply: keep},
		{ID: "x", Apply: keep},
		{ID: "x", Version: 1},
		{ID: "x@1", Version: 1, Apply: keep},
		{ID: "x\ny", Version: 1, Apply: keep},
		{ID: BaselineID, Version: 1, Apply: keep},
	} {
		if err := reds.Add(bad); !herr.Has(err, ReasonInvalid) {
			t.Fatalf("Add(%q v%d): %v", bad.ID, bad.Version, err)
		}
	}
	if reds.Fingerprint() != base {
		t.Fatal("a refused redactor changed the fingerprint")
	}
	if err := reds.Add(Redactor{ID: "x", Version: 1, Apply: keep}); err != nil {
		t.Fatal(err)
	}
	mounted := reds.Fingerprint()
	if mounted == base {
		t.Fatal("a mounted redactor kept the fingerprint")
	}
	if err := reds.Add(Redactor{ID: "x", Version: 2, Apply: keep}); !herr.Has(err, ReasonInvalid) || reds.Fingerprint() != mounted {
		t.Fatalf("Add of a mounted id: %v", err)
	}
}

// A redactor that fails, moves a record or leaves its payload invalid makes
// the preview upload/redactor, so nothing unredacted is shown or sent; one that
// withholds a record empties its payload.
func TestAFaultyRedactorFailsThePreview(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 4)
	for name, apply := range map[string]func(Record) (Record, error){
		"error":   func(Record) (Record, error) { return Record{}, herr.New(ReasonInvalid, "no") },
		"moved":   func(rec Record) (Record, error) { rec.Seq++; return rec, nil },
		"invalid": func(rec Record) (Record, error) { rec.Payload = []byte("{"); return rec, nil },
	} {
		reds := NewRegistry(nil)
		if err := reds.Add(Redactor{ID: name, Version: 1, Apply: apply}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.service(t, reds, Config{}).Preview(bg, r.sess.ID(), 3); !herr.Has(err, ReasonRedactor) {
			t.Fatalf("%s: Preview: %v", name, err)
		}
	}
	reds := NewRegistry(nil)
	if err := reds.Add(Redactor{ID: "withhold", Version: 1, Apply: func(rec Record) (Record, error) {
		rec.Withheld = rec.Seq == 2
		return rec, nil
	}}); err != nil {
		t.Fatal(err)
	}
	svc := r.service(t, reds, Config{})
	p, err := svc.Preview(bg, r.sess.ID(), 3)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := svc.Records(bg, p, Page{})
	if err != nil || len(recs) != 4 || !recs[2].Withheld || recs[2].Payload != nil || recs[1].Payload == nil {
		t.Fatalf("records %+v: %v", recs, err)
	}
	if p.Masked["withhold"] != 1 {
		t.Fatalf("masked %v", p.Masked)
	}
}

// Latest previews through the session's last event, and Records pages only
// what the preview fixes: a negative page is upload/invalid, a page past the
// end is empty.
func TestLatestPreviewsEveryEvent(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 5)
	svc := r.service(t, NewRegistry(nil), Config{})
	latest, err := svc.Latest(bg, r.sess.ID())
	if err != nil {
		t.Fatal(err)
	}
	through, err := svc.Preview(bg, r.sess.ID(), latest.Through)
	if err != nil || latest.Digest != through.Digest || latest.Count != int(latest.Through)+1 {
		t.Fatalf("latest %+v, preview %+v: %v", latest, through, err)
	}
	for _, page := range []Page{{Offset: -1}, {Limit: -1}} {
		if _, err := svc.Records(bg, latest, page); !herr.Has(err, ReasonInvalid) {
			t.Fatalf("Records(%+v): %v", page, err)
		}
	}
	if recs, err := svc.Records(bg, latest, Page{Offset: latest.Count}); err != nil || recs != nil {
		t.Fatalf("a page past the end: %v %v", recs, err)
	}
	if n := r.sink.Count(); n != 0 {
		t.Fatalf("%d requests", n)
	}
}
