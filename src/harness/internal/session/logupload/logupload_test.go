package logupload_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/logupload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/vendorlog"
)

var bg = context.Background()

// note is a test's log-only event; blob and secret carry the same payload.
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

type rig struct {
	svc    *logupload.Service
	vendor *vendorlog.Vendor
	h      session.Handle
	ended  chan struct{}
}

// newRig mounts session.logupload with cfg over a SQLite store on a temp home,
// a gate whose session-log-contribution kind is kindOn toward the fake vendor,
// and a recording egress that allows only the vendor; it creates one session.
func newRig(t *testing.T, cfg logupload.Config, kindOn bool) *rig {
	t.Helper()
	vendor := vendorlog.New(t)
	st, err := sqlite.OpenHome(bg, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	if f, err := root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	}); err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	sessions := session.NewService(root, st, session.Config{Folder: reg})
	if _, err := session.Key.Provide(root, sessions); err != nil {
		t.Fatal(err)
	}
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionLogContribution: {Enabled: kindOn, Endpoint: vendor.URL()},
	}}, nil)
	if _, err := sharing.ConfiguredKey.Provide(root, gate); err != nil {
		t.Fatal(err)
	}
	if err := egresstest.New(t, vendor.Origin()).Provide(root); err != nil {
		t.Fatal(err)
	}
	fiber, err := root.Use(logupload.Component, cfg)
	if err != nil || fiber.Wait() != nil {
		t.Fatalf("session.logupload: %v", err)
	}
	svc, err := logupload.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the component's listener, so a turn/end seen here has
	// already started its contribution.
	ended := make(chan struct{}, 16)
	if _, err := session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnEndType.Name() {
			ended <- struct{}{}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-lu"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	return &rig{svc: svc, vendor: vendor, h: h, ended: ended}
}

// turn runs turn n with drafts in its middle and waits until the contribution
// its turn/end started has ended.
func (r *rig) turn(t *testing.T, n int, drafts ...event.Draft) {
	t.Helper()
	must(r.h.AppendGroup(bg, []event.Draft{must(event.TurnStartType.Draft(event.TurnStart{Turn: n})),
		must(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1}))}))
	for _, d := range drafts {
		must(r.h.Append(bg, d))
	}
	must(r.h.AppendGroup(bg, []event.Draft{must(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})),
		must(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}}))}))
	must(r.h.Flush(bg))
	select {
	case <-r.ended:
	case <-time.After(10 * time.Second):
		t.Fatalf("turn %d: turn/end was not delivered", n)
	}
	r.svc.Wait()
}

// logged returns the session's events of type typ.
func (r *rig) logged(t *testing.T, typ string) []event.Event {
	t.Helper()
	var out []event.Event
	for _, e := range must(r.h.Read(bg, 0, 0)) {
		if e.Type() == typ {
			out = append(out, e)
		}
	}
	return out
}

func text(t note) event.Draft { return must(noteType.Draft(t)) }

// Scenario: Oversized event elided, upload continues.
func TestOversizedEventIsElidedAndTheUploadContinues(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true, MaxBytes: 1 << 20}, true)
	big := strings.Repeat("x", 5<<20)
	r.turn(t, 1, text(note{Text: "before"}), must(blobType.Draft(note{Text: big})), text(note{Text: "after"}))

	reqs := r.vendor.Requests()
	if len(reqs) != 1 || reqs[0].Status/100 != 2 || reqs[0].Session != "s-lu" {
		t.Fatalf("requests = %+v, want one accepted request for s-lu", reqs)
	}
	if len(reqs[0].Body) > 1<<20 {
		t.Errorf("body is %d bytes, above MaxBytes", len(reqs[0].Body))
	}
	blob := r.logged(t, blobType.Name())[0].Seq()
	var small []string
	var elided []vendorlog.Line
	for _, l := range reqs[0].Lines {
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
	if got := r.logged(t, logupload.ElidedType.Name()); len(got) != 1 || must(logupload.ElidedType.As(got[0])).Seq != blob {
		t.Errorf("logupload/elided events = %v, want one for seq %d", got, blob)
	}
	acc := r.logged(t, logupload.AcceptedType.Name())
	if len(acc) != 1 || uint64(must(logupload.AcceptedType.As(acc[0])).Seq) != reqs[0].Lines[len(reqs[0].Lines)-1].Seq {
		t.Errorf("logupload/accepted = %v, want the last line's seq", acc)
	}
}

// Scenario: Vendor rejection opens the breaker, for a 4xx and for a 413.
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
				r.turn(t, n, text(note{Text: "turn"}))
			}
			if reqs := r.vendor.Requests(); len(reqs) != 1 || reqs[0].Status != status {
				t.Fatalf("requests = %+v, want exactly one, answered %d", reqs, status)
			}
			opened := r.logged(t, logupload.BreakerOpenType.Name())
			if len(opened) != 1 || must(logupload.BreakerOpenType.As(opened[0])).Status != status {
				t.Fatalf("logupload/breaker-open = %v, want one for %d", opened, status)
			}
			if b, ok := r.svc.Breaker(r.h.ID()); !ok || b.Status != status || b.OpenedAt.IsZero() {
				t.Errorf("breaker = %+v, %v; want open", b, ok)
			}
			if got := r.logged(t, logupload.AcceptedType.Name()); len(got) != 0 {
				t.Errorf("a rejected contribution was recorded accepted: %v", got)
			}
		})
	}
}

// Scenario: Excluded events never leave; nor do logupload's own records, and a
// later turn sends only what follows the accepted seq.
func TestExcludedEventsNeverLeave(t *testing.T) {
	r := newRig(t, logupload.Config{Enabled: true}, true)
	remove, err := r.svc.RegisterExclusion("secret/*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(remove)
	if _, err := r.svc.RegisterExclusion("secret/["); err == nil {
		t.Error("a malformed pattern was registered")
	}
	r.turn(t, 1, must(secretType.Draft(note{Text: "hunter2"})), text(note{Text: "one"}))
	r.turn(t, 2, must(secretType.Draft(note{Text: "hunter3"})), text(note{Text: "two"}))

	reqs := r.vendor.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	for i, q := range reqs {
		if bytes.Contains(q.Body, []byte("hunter")) || bytes.Contains(q.Body, []byte(`"secret/x"`)) {
			t.Errorf("request %d carries a secret/x event: %s", i, q.Body)
		}
		if bytes.Contains(q.Body, []byte(`"logupload/`)) {
			t.Errorf("request %d carries a logupload record: %s", i, q.Body)
		}
	}
	if first, second := reqs[0].Lines, reqs[1].Lines; second[0].Seq <= first[len(first)-1].Seq {
		t.Errorf("turn 2 resent from seq %d; turn 1 was accepted through %d", second[0].Seq, first[len(first)-1].Seq)
	}
}

// Contribution is off unless both the setting and the sharing kind are on.
func TestOffByDefault(t *testing.T) {
	if (logupload.Config{}).Enabled {
		t.Fatal("the zero Config is enabled")
	}
	if err := (logupload.Config{MaxBytes: -1}).Validate(); err == nil {
		t.Error("a negative maxBytes was accepted")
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
			r.turn(t, 1, text(note{Text: "private"}))
			res, err := r.svc.Contribute(bg, r.h.ID())
			if err != nil || res.Outcome != logupload.Off {
				t.Errorf("Contribute = %+v, %v; want off", res, err)
			}
			if n := r.vendor.Count(); n != 0 {
				t.Errorf("%d requests reached the vendor", n)
			}
		})
	}
}
