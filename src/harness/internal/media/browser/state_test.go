package browser_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// memJournal keeps browser/state per session in memory.
type memJournal struct {
	mu   sync.Mutex
	logs map[session.ID][]browser.StateRecord
}

func (j *memJournal) Record(_ context.Context, r agent.Ref, s browser.StateRecord) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.logs == nil {
		j.logs = map[session.ID][]browser.StateRecord{}
	}
	j.logs[r.Session] = append(j.logs[r.Session], s)
	return nil
}

func (j *memJournal) Recorded(_ context.Context, r agent.Ref) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.logs[r.Session]) > 0, nil
}

func (j *memJournal) states(id session.ID) []browser.Lifecycle {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []browser.Lifecycle
	for _, r := range j.logs[id] {
		out = append(out, r.State)
	}
	return out
}

// Each opened, lost and closed browser is recorded with its provider, mode and
// version, and every Status change is published. A fresh browser in a session
// whose log holds an earlier one (a lost browser, a resumed incarnation) gives
// the reset notice once; a new session's first browser gives none.
func TestStateIsRecordedAndFreshBrowserSaysSo(t *testing.T) {
	j := &memJournal{}
	var mu sync.Mutex
	var seen []browser.Status
	p := &fake.Provider{Sites: sites}
	s := formSeam(t, browser.Options{Journal: j, Publish: func(st browser.Status) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, st)
	}}, p)
	last := func() browser.Status {
		mu.Lock()
		defer mu.Unlock()
		return seen[len(seen)-1]
	}
	if st := last(); st.State != browser.StateAvailable || st.Open != 0 {
		t.Fatalf("published on Register: %+v", st)
	}

	b, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if n := browser.TakeNotice(b); n != "" {
		t.Fatalf("a new session's first browser says %q", n)
	}
	if st := last(); st.Open != 1 {
		t.Fatalf("published after open: %+v", st)
	}
	b.Navigate(ctx, "", "https://a.example/")
	p.Crash()
	if _, err := b.Page(ctx, ""); herr.Kind(err) != browser.ReasonLost {
		t.Fatalf("page of a lost browser: %v", err)
	}
	fresh, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if n := browser.TakeNotice(fresh); n != browser.ResetNotice {
		t.Fatalf("the browser after a lost one says %q", n)
	}
	if n := browser.TakeNotice(fresh); n != "" {
		t.Fatalf("the notice came twice: %q", n)
	}
	if err := s.Close(ctx, one); err != nil {
		t.Fatal(err)
	}
	if st := last(); st.Open != 0 {
		t.Fatalf("published after close: %+v", st)
	}
	if got, want := j.states(one.Session), []browser.Lifecycle{browser.Opened, browser.Lost, browser.Opened, browser.Closed}; !slices.Equal(got, want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	if r := j.logs[one.Session][0]; r.Provider != p.Info().Name || r.Version != "1" || r.Mode != browser.ModeLaunch {
		t.Fatalf("record %+v", r)
	}

	resumed, err := s.For(ctx, agent.Ref{Session: one.Session, Incarnation: 2})
	if err != nil || browser.TakeNotice(resumed) != browser.ResetNotice {
		t.Fatalf("a resumed session's browser: %v, no notice", err)
	}
	other, err := s.For(ctx, two)
	if err != nil || browser.TakeNotice(other) != "" {
		t.Fatalf("another session's browser: %v, or a notice", err)
	}
}

// browser.state is folded from the log: a fork and a resume, by another
// process's registry, see the browser/state of the session they came from.
func TestStateFoldSurvivesForkAndResume(t *testing.T) {
	db := filepath.Join(t.TempDir(), "dsh.db")
	h, err := sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	ss := session.NewService(root, h, session.Config{})
	sessions := func() (session.Service, bool) { return ss, true }
	j, err := browser.NewLogJournal(views.New(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	sh, err := ss.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sh.Close(context.Background()) })
	ref := agent.Ref{Session: sh.ID(), Incarnation: 1}
	if ok, err := j.Recorded(ctx, ref); ok || err != nil {
		t.Fatalf("a new session: recorded %v, %v", ok, err)
	}
	s := formSeam(t, browser.Options{Journal: j}, &fake.Provider{Sites: sites})
	if _, err := s.For(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if ok, err := j.Recorded(ctx, ref); !ok || err != nil {
		t.Fatalf("after a browser: recorded %v, %v", ok, err)
	}

	src, _ := ss.Get(sh.ID())
	fork, _, err := ss.Fork(ctx, nil, session.ForkOptions{Source: sh.ID(), Through: event.Seq(src.Len()) - 1, Header: session.Header{ID: "fork"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fork.Close(context.Background()) })
	forked := agent.Ref{Session: fork.ID(), Incarnation: 1}
	b, err := s.For(ctx, forked)
	if err != nil || browser.TakeNotice(b) != browser.ResetNotice {
		t.Fatalf("a fork's browser: %v, no notice", err)
	}

	id := sh.ID()
	if err := sh.Close(ctx); err != nil {
		t.Fatal(err)
	}
	rh, _, err := ss.Open(ctx, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rh.Close(context.Background()) })
	again, err := browser.NewLogJournal(views.New(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := again.Recorded(ctx, agent.Ref{Session: id, Incarnation: 2}); !ok || err != nil {
		t.Fatalf("resumed: recorded %v, %v", ok, err)
	}
	if _, err := again.Recorded(ctx, agent.Ref{Session: "gone", Incarnation: 1}); err == nil {
		t.Fatal("a session not live here read as an empty log")
	}
}

// failingJournal fails every write and every read.
type failingJournal struct{}

func (failingJournal) Record(context.Context, agent.Ref, browser.StateRecord) error {
	return errors.New("disk full")
}

func (failingJournal) Recorded(context.Context, agent.Ref) (bool, error) {
	return false, errors.New("fold broken")
}

// A journal that cannot be written or read fails no browser call, but each
// failure is reported, and an unreadable log is not taken for an empty one:
// the fresh browser says its earlier state is unknown.
func TestJournalFailuresAreReported(t *testing.T) {
	var mu sync.Mutex
	var reported []string
	s := formSeam(t, browser.Options{Journal: failingJournal{}, Report: func(err error) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, err.Error())
	}}, &fake.Provider{Sites: sites})
	b, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if n := browser.TakeNotice(b); n != browser.UnknownNotice {
		t.Fatalf("a browser over an unreadable log says %q", n)
	}
	if err := s.Close(ctx, one); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"fold broken", "opened", "closed"}
	if len(reported) != len(want) {
		t.Fatalf("reported %q, want one each for %q", reported, want)
	}
	for i, w := range want {
		if !strings.Contains(reported[i], w) || !strings.Contains(reported[i], string(one.Session)) {
			t.Fatalf("report %d = %q, want it to name %q and the session", i, reported[i], w)
		}
	}
}

// blocking holds Snapshot until unblock closes.
type blocking struct {
	*fake.Provider
	unblock chan struct{}
}

type blockingBrowser struct {
	browser.Browser
	unblock chan struct{}
}

func (p blocking) Open(c context.Context, r browser.OpenRequest) (browser.Browser, error) {
	b, err := p.Provider.Open(c, r)
	return blockingBrowser{b, p.unblock}, err
}

func (b blockingBrowser) Snapshot(c context.Context, tab string, o browser.SnapshotOptions) (browser.Snapshot, error) {
	<-b.unblock
	return b.Browser.Snapshot(c, tab, o)
}

// idleTimeout decodes from a duration and is off at 0; a browser no call used
// for it is closed, a call restarts it, and a running call is never cut.
func TestIdleTimeoutClosesUnusedBrowser(t *testing.T) {
	var cfg browser.Config
	if err := json.Unmarshal([]byte(`{"idleTimeout":"10m"}`), &cfg); err != nil || cfg.IdleTimeout != 10*time.Minute {
		t.Fatalf("decoded %v, %v", cfg.IdleTimeout, err)
	}
	if err := (browser.Config{IdleTimeout: -time.Second}).Validate(); err == nil {
		t.Fatal("a negative idleTimeout validated")
	}
	synctest.Test(t, func(t *testing.T) {
		p := &fake.Provider{Sites: sites}
		s := formSeam(t, browser.Options{Config: cfg}, p)
		b, _ := s.For(ctx, one)
		<-time.After(9 * time.Minute)
		if _, err := b.Navigate(ctx, "", "https://a.example/"); err != nil {
			t.Fatal(err)
		}
		<-time.After(9 * time.Minute)
		synctest.Wait()
		if st := s.Status(); st.Open != 1 {
			t.Fatalf("closed though used 9 minutes ago: %+v", st)
		}
		<-time.After(2 * time.Minute)
		synctest.Wait()
		if _, closed := p.Counts(); closed != 1 || s.Status().Open != 0 {
			t.Fatalf("idle browser: closed %d, %+v", closed, s.Status())
		}
		if _, err := b.Page(ctx, ""); herr.Kind(err) != browser.ReasonLost {
			t.Fatalf("the expired handle: %v", err)
		}
		if _, err := s.For(ctx, one); err != nil {
			t.Fatalf("For after expiry: %v", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		p := blocking{&fake.Provider{Sites: sites}, make(chan struct{})}
		s := formSeam(t, browser.Options{Config: cfg}, p)
		b, _ := s.For(ctx, one)
		done := goJoined(t, func() { _, _ = b.Snapshot(ctx, "", browser.SnapshotOptions{}) })
		<-time.After(30 * time.Minute)
		synctest.Wait()
		if st := s.Status(); st.Open != 1 {
			t.Fatalf("a running call's browser was closed: %+v", st)
		}
		close(p.unblock)
		<-done
		<-time.After(10*time.Minute + time.Second)
		synctest.Wait()
		if st := s.Status(); st.Open != 0 {
			t.Fatalf("idle after the call: %+v", st)
		}
	})
}

// versionedProvider opens fake browsers that report a version of their own, as
// a browser server does from its handshake.
type versionedProvider struct{ *fake.Provider }

func (p versionedProvider) Open(ctx context.Context, r browser.OpenRequest) (browser.Browser, error) {
	b, err := p.Provider.Open(ctx, r)
	if err != nil {
		return nil, err
	}
	return versionedBrowser{b}, nil
}

type versionedBrowser struct{ browser.Browser }

func (versionedBrowser) Version() string { return "9.1" }

// A browser that reports its version (browser.Versioned) is recorded, and shown
// in Status, with that version rather than the provider's. The provider's own
// Info is not rewritten: once the browser closes, Status shows the provider's
// version again.
func TestBrowserVersionIsRecorded(t *testing.T) {
	j := &memJournal{}
	s := formSeam(t, browser.Options{Journal: j}, versionedProvider{&fake.Provider{Sites: sites}})
	if _, err := s.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	j.mu.Lock()
	r := j.logs[one.Session][0]
	j.mu.Unlock()
	if r.Version != "9.1" {
		t.Fatalf("recorded version %q, want the browser's 9.1", r.Version)
	}
	if st := s.Status(); st.Version != "9.1" {
		t.Fatalf("status version %q, want 9.1", st.Version)
	}
	if err := s.Close(ctx, one); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.Version != "1" {
		t.Fatalf("status version with no browser open %q, want the provider's 1", st.Version)
	}
}
