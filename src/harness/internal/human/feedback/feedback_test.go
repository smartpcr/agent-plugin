package feedback_test

import (
	"context"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

type rig struct {
	svc  *feedback.Service
	sess session.Session
}

// newRig opens a SQLite store on a temp home, a session service over it, and
// the feedback service provided by its component.
func newRig(t *testing.T, cfg feedback.Config) rig {
	t.Helper()
	store, err := sqlite.OpenHome(bg, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(bg) })
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	f, err := root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	fiber, err := root.Use(feedback.Component, cfg)
	if err != nil || fiber.Wait() != nil {
		t.Fatalf("human.feedback: %v", err)
	}
	svc, err := feedback.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	h, err := session.NewService(root, store, session.Config{Folder: reg}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s-fb"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	return rig{svc: svc, sess: h}
}

var alice = feedback.By{Principal: "alice", Channel: "tui"}

// Feedback saved locally with versions: recorded, edited and withdrawn, the
// remark keeps three versions, lists as withdrawn, and nothing dialled.
func TestRecordEditWithdrawKeepsThreeVersionsLocally(t *testing.T) {
	rec := egresstest.New(t)
	r := newRig(t, feedback.Config{})
	it, err := r.svc.Record(bg, r.sess, alice, feedback.Remark{Category: "bug", Text: "the diff view wraps badly"})
	if err != nil || it.Current.Version != 1 || it.State() != feedback.Active {
		t.Fatalf("record = %+v, %v", it, err)
	}
	bob := feedback.By{Principal: "bob"}
	if it, err = r.svc.Record(bg, r.sess, bob, feedback.Remark{ID: it.ID, Category: "bug", Text: "wraps at 80 columns", Version: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Record(bg, r.sess, alice, feedback.Remark{ID: it.ID, Text: "late", Version: 1}); herr.Kind(err) != feedback.ReasonStale {
		t.Errorf("edit at an old version: %v, want stale", err)
	}
	if it, err = r.svc.Withdraw(bg, r.sess, alice, it.ID, 2); err != nil {
		t.Fatal(err)
	}
	items, err := r.svc.List(bg, r.sess)
	if err != nil || len(items) != 1 {
		t.Fatalf("list = %+v, %v", items, err)
	}
	got := items[0]
	if got.State() != feedback.StateWithdrawn || len(got.Versions) != 3 {
		t.Fatalf("item = %+v, want withdrawn with 3 versions", got)
	}
	want := []struct {
		state feedback.State
		text  string
		by    string
	}{{feedback.Active, "the diff view wraps badly", "alice"}, {feedback.Active, "wraps at 80 columns", "bob"}, {feedback.StateWithdrawn, "wraps at 80 columns", "alice"}}
	for i, v := range got.Versions {
		if v.Version != i+1 || v.State != want[i].state || v.Text != want[i].text || v.By.Principal != want[i].by || i > 0 && v.Seq <= got.Versions[i-1].Seq {
			t.Errorf("version %d = %+v", i+1, v)
		}
	}
	if _, err := r.svc.Record(bg, r.sess, alice, feedback.Remark{ID: it.ID, Text: "again", Version: 3}); herr.Kind(err) != feedback.ReasonWithdrawn {
		t.Errorf("edit of a withdrawn remark: %v", err)
	}
	if _, err := r.svc.Withdraw(bg, r.sess, alice, "nope", 1); herr.Kind(err) != feedback.ReasonUnknown {
		t.Errorf("withdraw of an unknown remark: %v", err)
	}
	if n := len(rec.Requests()) + len(rec.Lookups()); n != 0 {
		t.Errorf("%d network attempts, want none", n)
	}
}

func TestRatingsPutAndRemove(t *testing.T) {
	r := newRig(t, feedback.Config{MaxNoteBytes: 8})
	if _, err := r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1, Rating: feedback.Up, Note: "123456789"}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("over-long note: %v", err)
	}
	if _, err := r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1}); herr.Kind(err) != feedback.ReasonUnknown {
		t.Errorf("removing no rating: %v", err)
	}
	if _, err := r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1, Rating: "meh"}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("rating meh: %v", err)
	}
	it, err := r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1, Rating: feedback.Up, Note: "good"})
	if err != nil || it.Kind != feedback.KindRating || it.Ref != 1 || it.Current.Rating != feedback.Up {
		t.Fatalf("rate = %+v, %v", it, err)
	}
	if _, err := r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1, Rating: feedback.Down}); herr.Kind(err) != feedback.ReasonStale {
		t.Errorf("re-rate at version 0: %v", err)
	}
	if it, err = r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1, Rating: feedback.Down, Version: 1}); err != nil || it.Current.Rating != feedback.Down {
		t.Fatalf("re-rate = %+v, %v", it, err)
	}
	if it, err = r.svc.RateMessage(bg, r.sess, alice, feedback.Rate{Seq: 1, Version: 2}); err != nil || it.State() != feedback.StateWithdrawn || len(it.Versions) != 3 {
		t.Fatalf("remove = %+v, %v", it, err)
	}
	if _, err := r.svc.Withdraw(bg, r.sess, alice, it.ID, 3); herr.Kind(err) != feedback.ReasonUnknown {
		t.Errorf("withdrawing a rating as a remark: %v", err)
	}
}

func TestCapsRefuse(t *testing.T) {
	r := newRig(t, feedback.Config{MaxTextBytes: 4, MaxEventsPerSession: 2})
	for _, rm := range []feedback.Remark{{Text: ""}, {Text: "12345"}, {Text: "ok", Category: "rant"}, {Text: "ok", Version: 1}} {
		if _, err := r.svc.Record(bg, r.sess, alice, rm); herr.Kind(err) != feedback.ReasonInvalid {
			t.Errorf("record %+v: %v, want invalid", rm, err)
		}
	}
	if _, err := r.svc.Record(bg, r.sess, feedback.By{}, feedback.Remark{Text: "ok"}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("record with no principal: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := r.svc.Record(bg, r.sess, alice, feedback.Remark{Text: "n" + strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.svc.Record(bg, r.sess, alice, feedback.Remark{Text: "more"}); herr.Kind(err) != feedback.ReasonFull {
		t.Errorf("third event: %v, want full", err)
	}
	if _, err := feedback.New(nil, feedback.Config{}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("New(nil): %v", err)
	}
}

// INV-14: no upload control is reachable from the package; it imports nothing
// that could dial.
func TestPackageImportsNothingThatDials(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			if p == "net" || strings.HasPrefix(p, "net/") || strings.HasSuffix(p, "/util/egress") || strings.Contains(p, "/telemetry") {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}
