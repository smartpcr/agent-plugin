package upload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// These tests stop an upload inside the process and resume it with a second
// service. They are no proof of a restart.

const (
	refA = "secret://uploadtest/a"
	refB = "secret://uploadtest/b"
	refC = "secret://uploadtest/c"

	// unreadable in place of a secret's value makes the source fail for it.
	unreadable = "\x00"
	// lastRecord is the last of the 8 records of texts; the first window has 4.
	lastRecord = 7
)

// What a host's root has for the secret store.
const (
	withStore  = "a store"
	noStore    = "no store mounted"
	noRegistry = "NewRegistry(nil)"
)

// host is one run of the host on a rig's home: a store over the home's secret
// files that has released nothing and lists what it looks up, the component's
// own masker, an identity, a redactor that changes no record, and the service.
type host struct {
	*storeMount
	r        *rig
	st       *secret.Store
	asked    []string
	atLookup func()          // run after each lookup in the source, when set
	atRecord func(event.Seq) // run by the redactor, when set
	atEnsure func()          // run by Identity.Ensure, when set
	ensured  int
	log      testkit.Buffer
	svc      *Service
}

type listing struct {
	secret.Source
	h *host
}

func (l listing) Lookup(ctx context.Context, r secret.Ref) (secret.Value, bool, error) {
	l.h.asked = append(l.h.asked, r.String())
	if l.h.atLookup != nil {
		defer l.h.atLookup()
	}
	return l.Source.Lookup(ctx, r)
}

func (h *host) Current(context.Context) (string, bool, error) { return "", false, nil }

func (h *host) Ensure(context.Context, identity.Purpose) (string, error) {
	h.ensured++
	if h.atEnsure != nil {
		h.atEnsure()
	}
	return "installation", nil
}

func (r *rig) host(t *testing.T, has string) *host {
	t.Helper()
	h := &host{r: r}
	h.st = secret.NewStore(listing{secret.FileSource(r.home.Secrets()), h})
	reds := NewRegistry(nil)
	if h.storeMount = newStoreMount(t, nil); has != noRegistry {
		reds = NewRegistry(h.masker())
	}
	if has == withStore {
		h.mount(h.st)
	}
	if err := reds.Add(atRecords(func(seq event.Seq) {
		if h.atRecord != nil {
			h.atRecord(seq)
		}
	})); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Sessions: r.sessions, Folds: r.folds, Gate: r.gate, Exporter: r.exporter, Redactors: reds, Identity: h,
		Config: Config{MaxBatchRecords: 4}, Logger: slog.New(slog.NewTextHandler(&h.log, nil)), Leases: filepath.Join(r.home.Run(), LeaseDir)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	h.svc = svc
	return h
}

// use uses refs once each, in order, as anything else in the process does.
func (h *host) use(refs ...string) {
	h.t.Helper()
	for _, ref := range refs {
		if _, _, err := h.st.Resolve(bg, secret.MustParse(ref)); err != nil {
			h.t.Fatal(err)
		}
	}
	h.asked = nil
}

func (h *host) preview() Preview {
	h.t.Helper()
	p, err := h.svc.Preview(bg, h.r.sess.ID(), lastRecord)
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// completes confirms p and waits for the end of the upload, which has to be
// completed with exactly the confirmed records received.
func (h *host) completes(p Preview) {
	h.t.Helper()
	if _, err := h.svc.Authorise(bg, p); err != nil {
		h.t.Fatal(err)
	}
	h.completed(p)
}

func (h *host) completed(p Preview) {
	h.t.Helper()
	st, got := waitEnded(h.t, h.svc, h.r.sess.ID()), received(h.t, h.r.sink)
	if st.Reason != Completed || len(got) != lastRecord+1 || Digest(got) != p.Digest {
		h.t.Fatalf("state %+v, %d records received, digest as confirmed %v; host log:\n%s", st, len(got), Digest(got) == p.Digest, h.log.String())
	}
}

// stopped confirms p and stops the service once the first window is recorded.
func (h *host) stopped(p Preview) {
	h.t.Helper()
	at := make(chan struct{})
	h.svc.afterDelivered = func(ctx context.Context, _ event.Seq) {
		close(at)
		<-ctx.Done()
	}
	if _, err := h.svc.Authorise(bg, p); err != nil {
		h.t.Fatal(err)
	}
	select {
	case <-at:
	case <-h.svc.idle(p.Session):
		h.notDelivered(p, "the upload stopped")
	case <-time.After(10 * time.Second):
		h.notDelivered(p, "no window was recorded in 10 s")
	}
	h.svc.Close()
	if n := len(received(h.t, h.r.sink)); n != 4 {
		h.t.Fatalf("%d records received in the first window, want 4", n)
	}
}

// notDelivered fails the test for an upload that recorded no first window.
func (h *host) notDelivered(p Preview, why string) {
	h.t.Helper()
	st, err := h.svc.Status(bg, p.Session)
	h.t.Fatalf("%s before its first window was recorded: state %+v (%v), %d requests; host log:\n%s", why, st, err, h.r.sink.Count(), h.log.String())
}

// wrote leaves the log of another host that confirmed p and sent the first
// window: edit changes the fields of a host that knows no masked_refs and
// masked_at.
func (h *host) wrote(p Preview, edit func(*Authorised)) {
	h.t.Helper()
	a := Authorised{Through: p.Through, Consent: p.Through + 1, Destination: p.Destination, Fingerprint: p.Fingerprint, Digest: p.Digest, Count: p.Count}
	edit(&a)
	d, err := AuthorisedType.Draft(a)
	if err == nil {
		_, err = h.svc.append(p.Session, d, newRequest())
	}
	if err == nil {
		d, err = DeliveredType.Draft(Delivered{Through: 3})
	}
	if err == nil {
		_, err = h.svc.append(p.Session, d, newRequest())
	}
	if err != nil {
		h.t.Fatal(err)
	}
	h.svc.Close()
}

// resume resumes the upload and checks that one that does not go on sends
// nothing.
func (h *host) resume() State {
	h.t.Helper()
	before := h.r.sink.Count()
	if _, err := h.svc.Resume(bg, h.r.sess.ID()); err != nil {
		h.t.Fatal(err)
	}
	st := waitEnded(h.t, h.svc, h.r.sess.ID())
	if n := h.r.sink.Count() - before; st.Reason != Completed && n != 0 {
		h.t.Errorf("%d requests after a resume that ended %s", n, st.Reason)
	}
	return st
}

// refused confirms p, which has to be refused by the cut-off, not by the
// digest, and to leave nothing behind.
func (h *host) refused(p Preview) {
	h.t.Helper()
	_, err := h.svc.Authorise(bg, p)
	if !herr.Has(err, ReasonChanged) || !strings.Contains(err.Error(), "changed while they were redacted") {
		h.t.Fatalf("Authorise: %v, want %s for the values, with the digest the previewed one", err, ReasonChanged)
	}
	if evs := h.r.uploadEvents(h.t); len(evs) != 0 || h.r.sink.Count() != 0 || h.ensured != 0 {
		h.t.Fatalf("a refused consent left events %v, %d requests and asked for an identifier %d times", evs, h.r.sink.Count(), h.ensured)
	}
}

// secrets writes the home's secret files; "" removes one.
func (r *rig) secrets(t *testing.T, values map[string]string) {
	t.Helper()
	for ref, v := range values {
		path := filepath.Join(append([]string{r.home.Secrets()}, secret.MustParse(ref).Segments()...)...)
		err := os.RemoveAll(path)
		switch {
		case err != nil:
		case v == unreadable:
			err = os.MkdirAll(path, 0o700)
		case v != "":
			temphome.Write(t, path, v)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// texts appends 8 notes, with the given text in some of them.
func (r *rig) texts(t *testing.T, with map[int]string) {
	t.Helper()
	list := make([]string, lastRecord+1)
	for i := range list {
		list[i] = fmt.Sprintf("note %d %s", i, with[i])
	}
	r.appendTexts(t, list...)
}

// uploadEvents are the raw payloads of the session's upload events.
func (r *rig) uploadEvents(t *testing.T) []string {
	t.Helper()
	var out []string
	if err := eachEvent(bg, r.sess, r.sess.Len()-1, func(ev event.Event) error {
		if strings.HasPrefix(ev.Type(), "session-upload/") {
			out = append(out, string(rawPayload(ev.Raw())))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// authorised is the session's last authorisation.
func (r *rig) authorised(t *testing.T) Authorised {
	t.Helper()
	var a Authorised
	if err := eachEvent(bg, r.sess, r.sess.Len()-1, func(ev event.Event) (err error) {
		if ev.Type() == AuthorisedType.Name() {
			a, err = AuthorisedType.As(ev)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return a
}

// hides checks that no upload event, request or line of logs holds a value.
func (r *rig) hides(t *testing.T, values map[string]string, hosts ...*host) {
	t.Helper()
	places := map[string]string{"an upload event": strings.Join(r.uploadEvents(t), "\n")}
	for _, req := range r.sink.Requests() {
		places["a request"] += string(req.Body)
	}
	for _, h := range hosts {
		places["the host log"] += h.log.String()
	}
	for ref, v := range values {
		for where, text := range places {
			if v != "" && v != unreadable && strings.Contains(text, v) {
				t.Errorf("%s holds the value of %s", where, ref)
			}
		}
	}
}

// line is masked_at's line for v, which stands in record seq of texts.
func line(ref string, seq int, v string) string {
	return fmt.Sprintf("%s %d %d %d value\n", ref, seq, len(`{"text":"note 0 `), len(v))
}

func hashOf(lines ...string) string {
	h := sha256.Sum256([]byte(strings.Join(lines, "")))
	return "sha256:" + hex.EncodeToString(h[:])
}

// The third scenario of Stage 23.1: an upload goes on only while each released
// value in its records is the one that was there at consent, also where the
// digest would have let it go on.
func TestAResumeNeedsTheSecretsOfTheConsent(t *testing.T) {
	const shared, long = "shared-value-1", "AAAA-bbbb-CCCC"
	a := func(v string) map[string]string { return map[string]string{refA: v} }
	at := func(v string) map[int]string { return map[int]string{1: v, 6: v} }
	older := func(*Authorised) {}
	for _, c := range []struct {
		name    string
		texts   map[int]string
		secrets map[string]string
		release []string // by the first store, in order
		wrote   func(*Authorised)
		use     []string          // through the second store, before change
		change  map[string]string // before the resume
		want    EndReason
		same    bool // the digest, computed again, is the recorded one
	}{
		{"a: one of two references to a value changed", at(shared), map[string]string{refA: shared, refB: shared}, []string{refA, refB}, nil,
			nil, map[string]string{refB: "another-value"}, NeedsReconfirmation, true},
		{"b: two references swap their values", map[int]string{1: "first-value", 5: "other-value"}, map[string]string{refA: "first-value", refB: "other-value"},
			[]string{refA, refB}, nil, nil, map[string]string{refA: "other-value", refB: "first-value"}, NeedsReconfirmation, true},
		{"c: a value inside another one changed", at(long), map[string]string{refA: long, refB: "bbbb"}, []string{refA, refB}, nil,
			nil, map[string]string{refB: "CCCC"}, NeedsReconfirmation, true},
		{"d: the value around another one changed", at(long), map[string]string{refA: long, refB: "bbbb"}, []string{refA, refB}, nil,
			nil, a("XXXX-bbbb-YYYY"), NeedsReconfirmation, false},
		{"e: a value changed", at(shared), a(shared), []string{refA}, nil, nil, a("another-value"), NeedsReconfirmation, false},
		{"f: a credential changed", at(fakeSecret), a(fakeSecret), []string{refA}, nil, nil, a("another-value"), NeedsReconfirmation, true},
		{"g: a credential changed, older host", at(fakeSecret), a(fakeSecret), []string{refA}, older, nil, a("another-value"), NeedsReconfirmation, true},
		{"h: no secret, older host", nil, nil, nil, older, nil, nil, NeedsReconfirmation, true},
		{"i: a third reference to the value used", at(shared), map[string]string{refA: shared, refC: shared}, []string{refA}, nil,
			[]string{refC}, nil, NeedsReconfirmation, true},
		{"j: a credential nobody had released used", at(fakeSecret), map[string]string{refC: fakeSecret}, nil, nil,
			[]string{refC}, nil, NeedsReconfirmation, true},
		{"k: as a, used before it was changed", at(shared), map[string]string{refA: shared, refB: shared}, []string{refA, refB}, nil,
			[]string{refB}, map[string]string{refB: "another-value"}, NeedsReconfirmation, true},
		{"a value removed", at(shared), a(shared), []string{refA}, nil, nil, a(""), NeedsReconfirmation, false},
		{"a source that fails to answer", at(shared), a(shared), []string{refA}, nil, nil, a(unreadable), NeedsReconfirmation, false},
		{"masked_refs without masked_at", at(shared), a(shared), []string{refA}, func(x *Authorised) { x.MaskedRefs = []string{refA} },
			nil, nil, NeedsReconfirmation, false},

		{"a unchanged", at(shared), map[string]string{refA: shared, refB: shared}, []string{refA, refB}, nil, nil, nil, Completed, true},
		{"c unchanged", at(long), map[string]string{refA: long, refB: "bbbb"}, []string{refA, refB}, nil, nil, nil, Completed, true},
		{"i with C not used", at(shared), map[string]string{refA: shared, refC: shared}, []string{refA}, nil, nil, nil, Completed, true},
		{"j with C not used", at(fakeSecret), map[string]string{refC: fakeSecret}, nil, nil, nil, nil, Completed, true},
		{"a value in no record changed", at(shared), map[string]string{refA: shared, refC: "nowhere"}, []string{refA, refC}, nil,
			nil, map[string]string{refC: "nowhere else"}, Completed, true},
		{"a value in no record used", at(shared), map[string]string{refA: shared, refC: "nowhere"}, []string{refA}, nil, []string{refC}, nil, Completed, true},
		{"overlapping values released in the other order", map[int]string{5: "abcXYZdef"}, map[string]string{refA: "abcXYZ", refB: "XYZdef"},
			[]string{refB, refA}, nil, nil, nil, Completed, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.texts(t, c.texts)
			r.secrets(t, c.secrets)
			first := r.host(t, withStore)
			first.use(c.release...)
			p := first.preview()
			if c.wrote != nil {
				first.wrote(p, c.wrote)
			} else {
				first.stopped(p)
			}

			second := r.host(t, withStore)
			second.use(c.use...)
			r.secrets(t, c.change)
			if st := second.resume(); st.Reason != c.want {
				t.Fatalf("state %+v, want %s; host log:\n%s", st, c.want, second.log.String())
			}
			auth := r.authorised(t)
			wantAsked := auth.MaskedRefs
			if auth.MaskedAt == "" {
				wantAsked = nil
			}
			if !slices.Equal(second.asked, wantAsked) {
				t.Errorf("the resume looked up %v, want %v", second.asked, wantAsked)
			}
			if again := second.preview(); again.Fingerprint != p.Fingerprint || (again.Digest == p.Digest) != c.same {
				t.Errorf("computed again: fingerprint equal %v, digest equal %v, want true and %v", again.Fingerprint == p.Fingerprint, again.Digest == p.Digest, c.same)
			}
			r.hides(t, c.secrets, first, second)
			r.hides(t, c.change, first, second)
			if c.want == Completed {
				second.completed(p)
			}
			if got := received(t, r.sink); c.texts[5] == "abcXYZdef" {
				var n note
				if err := json.Unmarshal(got[5].Payload, &n); err != nil || n.Text != "note 5 "+Mask {
					t.Errorf("the overlapping values were sent as %q (%v)", n.Text, err)
				}
			}
			if c.change[refA] == unreadable && !strings.Contains(second.log.String(), refA) {
				t.Errorf("the host log does not name the reference:\n%s", second.log.String())
			}
		})
	}
}

// A resume cancelled while a secret is read decides nothing: the upload stays
// authorised.
func TestACancelledResumeEndsNothing(t *testing.T) {
	r := newRig(t)
	r.texts(t, map[int]string{1: "some-value"})
	r.secrets(t, map[string]string{refA: "some-value"})
	first := r.host(t, withStore)
	first.use(refA)
	first.stopped(first.preview())
	second := r.host(t, withStore)
	ctx, cancel := context.WithCancel(bg)
	second.mount(secret.NewStore(secret.EnvSource(func(string) (string, bool) { cancel(); return "", false })))
	if _, err := second.svc.Resume(ctx, r.sess.ID()); err == nil {
		t.Error("a cancelled resume returned no error")
	}
	if st, err := second.svc.Status(bg, r.sess.ID()); err != nil || !st.Active() {
		t.Fatalf("state %+v (%v), want still active", st, err)
	}
}

// A stored state of fold version 2 has no masked_refs and masked_at: it is
// folded again from the log, and the upload goes on.
func TestAStoredStateOfFoldVersion2IsFoldedAgain(t *testing.T) {
	old := Fold()
	old.Version = 2
	apply := old.Apply
	old.Apply = func(s State, ev event.Event) (State, bool) {
		s, ok := apply(s, ev)
		s.MaskedRefs, s.MaskedAt = nil, ""
		return s, ok
	}
	r := newRigOf(t, old)
	// The session stores its states with the old fold; the services use today's.
	r.folds = views.New()
	r.texts(t, map[int]string{1: "some-value"})
	r.secrets(t, map[string]string{refA: "some-value"})
	first := r.host(t, withStore)
	first.use(refA)
	p := first.preview()
	first.stopped(p)
	if err := r.sess.Close(bg); err != nil {
		t.Fatal(err)
	}
	rs, err := r.db.OpenRead(bg, "s-up")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close(bg)
	cps, err := rs.Checkpoints(bg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(cps, func(cp store.Checkpoint) bool {
		return cp.Key == FoldKey && cp.StateVersion == 2 && strings.Contains(cp.State, p.Digest) && !strings.Contains(cp.State, "masked_at")
	}) {
		t.Fatalf("no stored state of fold version 2 in %+v", cps)
	}

	root := cordis.New()
	t.Cleanup(root.Dispose)
	r.folds = views.New()
	r.sessions = session.NewService(root, r.db, session.Config{Folder: r.folds})
	if _, err := views.Ensure(r.folds, Fold()); err != nil {
		t.Fatal(err)
	}
	second := r.host(t, withStore)
	if st, err := second.svc.Status(bg, "s-up"); err != nil || st.MaskedAt != hashOf(line(refA, 1, "some-value")) || !slices.Equal(st.MaskedRefs, []string{refA}) {
		t.Fatalf("folded again: %+v (%v)", st, err)
	}
	second.resume()
	second.completed(p)
}

// The fourth scenario of Stage 23.1: a value in the records that is released
// between the two looks of a consent refuses it; one released after the second
// look leaves the consent as it was confirmed, and a resume ends it.
func TestAConsentIsRefusedWhenAValueIsReleasedDuringIt(t *testing.T) {
	const value = "released-late"
	for _, c := range []struct {
		name  string
		at    []int // the records that hold the value
		known bool  // refA holds the value too and was used before the preview
		after bool  // released by Identity.Ensure, behind the cut-off
	}{
		{name: "a: in a record redacted already", at: []int{1}},
		{name: "b: in records before and after", at: []int{1, 5}},
		{name: "c: masked already by another reference", at: []int{1}, known: true},
		{name: "d: in no record"},
		{name: "e: after the cut-off", at: []int{1}, after: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			with, wantRefs := map[int]string{}, []string{refB}
			for _, i := range c.at {
				with[i] = value
			}
			r.texts(t, with)
			values := map[string]string{refA: value, refB: value}
			r.secrets(t, values)
			h := r.host(t, withStore)
			if c.known {
				h.use(refA)
				wantRefs = []string{refA, refB}
			}
			p := h.preview()
			none := func() {
				t.Helper()
				if a := r.authorised(t); a.MaskedRefs != nil || a.MaskedAt != hashOf() {
					t.Fatalf("authorised %+v, want no reference and the hash of no lines", a)
				}
			}
			if c.after {
				h.atEnsure = func() { h.use(refB) }
				h.stopped(p)
				none()
				if got := received(t, r.sink); !strings.Contains(string(got[1].Payload), value) {
					t.Fatalf("record 1 was sent as %s, not as it was confirmed", got[1].Payload)
				}
				second := r.host(t, withStore)
				second.mount(h.st)
				if st := second.resume(); st.Reason != NeedsReconfirmation {
					t.Fatalf("state %+v, want %s", st, NeedsReconfirmation)
				}
				return
			}
			h.atRecord = func(seq event.Seq) {
				if seq == 3 {
					h.use(refB)
				}
			}
			if len(c.at) == 0 {
				h.completes(p)
				none()
				return
			}
			h.refused(p)
			h.atRecord = nil
			p = h.preview()
			if p.Masked[BaselineID] != len(c.at) {
				t.Errorf("the new preview masks %d records, want %d", p.Masked[BaselineID], len(c.at))
			}
			h.completes(p)
			if a := r.authorised(t); !slices.Equal(a.MaskedRefs, wantRefs) {
				t.Errorf("masked_refs %v, want %v", a.MaskedRefs, wantRefs)
			}
			r.hides(t, values, h)
		})
	}
}

// The fifth scenario of Stage 23.1: the store changes at record 3 of a pass and
// again at record 5, with a released value in records 1 and 4.
func TestAStoreThatChangesDuringAPassNeverUnmasks(t *testing.T) {
	const value = "store-goes-away"
	type pass string
	const preview, consent, resume = pass("preview"), pass("consent"), pass("resume")
	for _, c := range []struct {
		name   string
		in     []pass
		other  bool // an empty store is mounted at record 3, else none
		back   bool // the store is mounted again at record 5
		refuse bool
		want   EndReason
	}{
		{"a: gone and back in both passes", []pass{preview, consent}, false, true, false, Completed},
		{"b: gone and back in the consent", []pass{consent}, false, true, false, Completed},
		{"c: another store in between", []pass{preview, consent}, true, true, false, Completed},
		{"d: gone in the consent", []pass{consent}, false, false, true, Completed},
		{"e: replaced in the consent", []pass{consent}, true, false, true, Completed},
		{"f: gone and back in the resume", []pass{resume}, false, true, false, Completed},
		{"g: gone in the resume", []pass{resume}, false, false, false, NeedsReconfirmation},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.texts(t, map[int]string{1: value, 4: value})
			values := map[string]string{refA: value}
			r.secrets(t, values)
			// during sets what the host's redactor does in the pass that follows.
			changes := 0
			during := func(h *host, p pass) {
				h.atRecord = nil
				if !slices.Contains(c.in, p) {
					return
				}
				h.atRecord = func(seq event.Seq) {
					switch {
					case seq == 3 && c.other:
						h.mount(secret.NewStore())
					case seq == 3:
						h.mount(nil)
					case seq == 5 && c.back:
						h.mount(h.st)
					default:
						return
					}
					changes++
				}
			}
			h := r.host(t, withStore)
			h.use(refA)
			masked := func(p Preview) {
				t.Helper()
				if p.Masked[BaselineID] != 2 {
					t.Errorf("the preview masks %d records, want 2", p.Masked[BaselineID])
				}
				for _, rec := range h.svc.cache.records {
					if strings.Contains(string(rec.Payload), value) {
						t.Errorf("the preview shows the value in record %d", rec.Seq)
					}
				}
			}
			during(h, preview)
			p := h.preview()
			masked(p)
			during(h, consent)
			hosts := []*host{h}
			switch {
			case c.refuse:
				h.refused(p)
				h.atRecord = nil
				h.mount(h.st)
				p = h.preview()
				masked(p)
				h.completes(p)
			case slices.Contains(c.in, resume):
				h.stopped(p)
				second := r.host(t, withStore)
				hosts = append(hosts, second)
				during(second, resume)
				if st := second.resume(); st.Reason != c.want {
					t.Fatalf("state %+v, want %s", st, c.want)
				}
				if c.want == Completed {
					second.completed(p)
				}
			default:
				h.completes(p)
			}
			if a := r.authorised(t); !slices.Equal(a.MaskedRefs, []string{refA}) || a.MaskedAt != hashOf(line(refA, 1, value), line(refA, 4, value)) {
				t.Errorf("authorised %+v, want %s and the hash of records 1 and 4", a, refA)
			}
			want := len(c.in)
			if c.back {
				want *= 2
			}
			if changes != want {
				t.Errorf("the store changed %d times, want %d", changes, want)
			}
			r.hides(t, values, hosts...)
		})
	}
}

// A store that takes the place of the one the references were resolved in,
// after the last of them and before the pass, ends the upload also when it has
// released the same values: the digest and the occurrences are then equal, and
// only the identity of the store tells the two apart.
func TestAStoreReplacedBeforeThePassEndsTheUpload(t *testing.T) {
	r := newRig(t)
	r.texts(t, map[int]string{1: "first-value", 5: "other-value"})
	values := map[string]string{refA: "first-value", refB: "other-value"}
	r.secrets(t, values)
	first := r.host(t, withStore)
	first.use(refA, refB)
	p := first.preview()
	first.stopped(p)

	second := r.host(t, withStore)
	twin := secret.NewStore(secret.FileSource(r.home.Secrets()))
	for _, ref := range []string{refA, refB} {
		if _, _, err := twin.Resolve(bg, secret.MustParse(ref)); err != nil {
			t.Fatal(err)
		}
	}
	replaced := 0
	second.atLookup = func() {
		if len(second.asked) == 2 {
			second.mount(twin)
			replaced++
		}
	}
	st := second.resume()
	if st.Reason != NeedsReconfirmation || replaced != 1 || !slices.Equal(second.asked, []string{refA, refB}) {
		t.Errorf("state %+v after %d replacements and the lookups %v, want %s after one and each reference once", st, replaced, second.asked, NeedsReconfirmation)
	}
	if !strings.Contains(second.log.String(), "the secret store was replaced") {
		t.Errorf("the host log does not name the replaced store:\n%s", second.log.String())
	}
	r.hides(t, values, first, second)
}

// The sixth scenario of Stage 23.1: a missing store ends an upload only when a
// released value was in its records.
func TestAMissingStoreEndsOnlyAMaskedUpload(t *testing.T) {
	const value, nowhere = "stands-in-a-record", "stands-in-none"
	oneLine := func(a *Authorised) { a.MaskedAt = hashOf(line(refA, 1, value)) }
	for _, c := range []struct {
		name          string
		first         string
		use           []string
		wrote         func(*Authorised)
		second        string
		secondUse     []string
		removed       bool // refA, before the resume
		want          EndReason
		usedInRecords bool
	}{
		{name: "a", first: noRegistry, second: noRegistry, want: Completed},
		{name: "b", first: noStore, second: noStore, want: Completed},
		{name: "c", first: withStore, use: []string{refC}, second: noStore, want: Completed},
		{name: "d", first: noStore, second: withStore, want: Completed},
		{name: "e", first: noStore, second: withStore, secondUse: []string{refA}, want: NeedsReconfirmation},
		{name: "f", first: withStore, use: []string{refA}, second: noStore, want: NeedsReconfirmation, usedInRecords: true},
		{name: "g", first: withStore, use: []string{refA}, second: withStore, removed: true, want: NeedsReconfirmation, usedInRecords: true},
		{name: "h", first: noStore, wrote: oneLine, second: noStore, want: NeedsReconfirmation},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.texts(t, map[int]string{1: value})
			r.secrets(t, map[string]string{refA: value, refC: nowhere})
			first := r.host(t, c.first)
			first.use(c.use...)
			p := first.preview()
			if c.wrote != nil {
				first.wrote(p, c.wrote)
			} else {
				first.stopped(p)
			}
			a := r.authorised(t)
			if c.want == Completed && (a.MaskedRefs != nil || a.MaskedAt != hashOf()) {
				t.Errorf("authorised %+v, want no reference and the hash of no lines", a)
			}

			second := r.host(t, c.second)
			second.use(c.secondUse...)
			if c.removed {
				r.secrets(t, map[string]string{refA: ""})
			}
			if st := second.resume(); st.Reason != c.want {
				t.Fatalf("state %+v, want %s; host log:\n%s", st, c.want, second.log.String())
			}
			if c.want == Completed {
				second.completed(p)
			}
			if !c.removed && len(second.asked) != 0 {
				t.Errorf("the resume looked up %v, want nothing", second.asked)
			}
			if c.usedInRecords {
				r.hides(t, map[string]string{refA: value}, first, second)
			}
			r.hides(t, map[string]string{refC: nowhere}, first, second)
		})
	}
}
