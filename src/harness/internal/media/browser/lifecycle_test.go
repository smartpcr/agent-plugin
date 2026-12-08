package browser_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var forms = map[string]fake.Site{
	"https://a.example/":       {Title: "A", Refs: []string{"e1", "e2"}, Links: map[string]string{"e2": "https://a.example/login"}, Form: "https://b.example/"},
	"https://a.example/login":  {Title: "Sign in", Refs: []string{"user", "pw"}, Credential: []string{"pw"}, Form: "https://b.example/"},
	"https://a.example/inside": {Title: "Inside", Refs: []string{"q"}, Form: "https://a.example/"},
	"https://b.example/":       {Title: "B", Refs: []string{"e1"}},
}

func formSeam(t *testing.T, o browser.Options, p *fake.Provider) *browser.Seam {
	t.Helper()
	s, err := browser.New(o)
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return s
}

// A click that loads another page is seen before the next decision: the new
// page's origin becomes signed-in, its credential field is refused by point,
// and refs of the old page are stale. An attached browser's first page is known
// without any navigation.
func TestPageFactsFollowThePage(t *testing.T) {
	p := &fake.Provider{Sites: forms}
	s := formSeam(t, browser.Options{}, p)
	b, _ := s.For(ctx, one)
	if _, err := b.Navigate(ctx, "", "https://a.example/"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "", browser.SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: "e2"}); err != nil {
		t.Fatal(err)
	}
	if d := s.Policy(ctx, call(browser.ToolClick, `{"ref":"user"}`, one)); d.Verdict != tools.VerdictAsk || d.Subject == nil || d.Subject.Name != "https://a.example" {
		t.Fatalf("act after a click reached a login page: %+v", d)
	}
	if d := s.Guard(ctx, call(browser.ToolType, `{"text":"x"}`, one)); d == nil || d.Code != tools.Code(browser.ReasonCredentialField) {
		t.Fatalf("type by point on the login page: %+v", d)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: "e1"}); herr.Kind(err) != browser.ReasonStaleReference {
		t.Fatalf("ref of the page before the click: %v", err)
	}

	at := formSeam(t, browser.Options{Config: browser.Config{Mode: browser.ModeAttach, AttachEndpoint: "http://127.0.0.1:9222"}},
		&fake.Provider{Sites: forms, Start: "https://b.example/"})
	if _, err := at.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	if d := at.Policy(ctx, call(browser.ToolSnapshot, `{}`, one)); d.Subject == nil || d.Subject.Name != "https://b.example" {
		t.Fatalf("attached browser's first page: %+v", d)
	}
}

// A form on a signed-in origin (every origin when attached) may submit to its
// own origin or to a granted or pre-granted one; to any other public origin it
// is refused before the request.
//
//dsh:test DH-T-MEDIA-12
func TestCrossOriginSubmission(t *testing.T) {
	granted := map[string]bool{}
	o := browser.Options{Granted: func(_ agent.Ref, origin string) bool { return granted[origin] }}
	submitted := func(p *fake.Provider) bool {
		return slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.HasSuffix(c, "navigate https://b.example/") })
	}

	p := &fake.Provider{Sites: forms}
	s := formSeam(t, o, p)
	b, _ := s.For(ctx, one)
	b.Navigate(ctx, "", "https://a.example/")
	if err := b.Type(ctx, "", browser.Target{}, "q", true); err != nil || !submitted(p) {
		t.Fatalf("form on an origin not signed in: %v", err)
	}
	p = &fake.Provider{Sites: forms}
	s = formSeam(t, o, p)
	b, _ = s.For(ctx, one)
	b.Navigate(ctx, "", "https://a.example/login")
	b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err := b.Type(ctx, "", browser.Target{Ref: "user"}, "me", true); herr.Kind(err) != browser.ReasonNavigationRefused || submitted(p) {
		t.Fatalf("signed-in form to an ungranted origin: %v; %v", err, p.Calls())
	}
	b.Navigate(ctx, "", "https://a.example/inside")
	if err := b.Type(ctx, "", browser.Target{}, "q", true); err != nil {
		t.Fatalf("same-origin submission: %v", err)
	}
	granted["https://b.example"] = true
	b.Navigate(ctx, "", "https://a.example/login")
	b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err := b.Type(ctx, "", browser.Target{Ref: "user"}, "me", true); err != nil || !submitted(p) {
		t.Fatalf("signed-in form to a granted origin: %v", err)
	}

	delete(granted, "https://b.example")
	ap := &fake.Provider{Sites: forms, Start: "https://a.example/"}
	as := formSeam(t, browser.Options{Granted: o.Granted, Config: browser.Config{Mode: browser.ModeAttach, AttachEndpoint: "ws://localhost:9222"}}, ap)
	ab, _ := as.For(ctx, one)
	if err := ab.Type(ctx, "", browser.Target{}, "q", true); herr.Kind(err) != browser.ReasonNavigationRefused || submitted(ap) {
		t.Fatalf("attached form to an ungranted origin: %v", err)
	}
}

// gated holds Open until unblock closes.
type gated struct {
	*fake.Provider
	started, unblock chan struct{}
}

func (g gated) Open(c context.Context, r browser.OpenRequest) (browser.Browser, error) {
	close(g.started)
	<-g.unblock
	return g.Provider.Open(c, r)
}

// goJoined runs fn on a goroutine that the test's cleanup joins.
func goJoined(t *testing.T, fn func()) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("a test goroutine did not return within 10s")
		}
	})
	go func() {
		defer close(done)
		fn()
	}()
	return done
}

// release does not return, nor free the slot, while an Open is in progress; the
// browser that Open returns is closed, and its For fails. In a synctest bubble,
// synctest.Wait returns once release is blocked waiting for the Open.
func TestReleaseWaitsForOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := browser.New(browser.Options{})
		g := gated{Provider: &fake.Provider{Sites: sites}, started: make(chan struct{}), unblock: make(chan struct{})}
		release, err := s.Register(g)
		if err != nil {
			t.Fatal(err)
		}
		forErr := make(chan error, 1)
		goJoined(t, func() { _, err := s.For(ctx, one); forErr <- err })
		<-g.started
		released := goJoined(t, release)
		synctest.Wait()
		if !strings.Contains(s.Status().Reason, "closing") {
			t.Fatalf("status while releasing: %+v", s.Status())
		}
		if _, err := s.Register(&fake.Provider{}); err == nil {
			t.Fatal("a provider registered while an Open of the released one was in progress")
		}
		select {
		case <-released:
			t.Fatal("release returned while an Open was in progress")
		default:
		}
		close(g.unblock)
		if err := <-forErr; herr.Kind(err) != browser.ReasonUnavailable {
			t.Fatalf("For across release: %v", err)
		}
		<-released
		if opened, closed := g.Counts(); opened != 1 || closed != 1 {
			t.Fatalf("opened %d closed %d", opened, closed)
		}
		if _, err := s.Register(&fake.Provider{}); err != nil {
			t.Fatalf("register after release: %v", err)
		}
	})
}

// A browser whose Close fails stays counted and reported, its session gets no
// second browser, and a later Close retries it.
func TestFailedCloseIsKept(t *testing.T) {
	p := &fake.Provider{Sites: sites}
	s := formSeam(t, browser.Options{}, p)
	old, _ := s.For(ctx, one)
	p.SetCloseErr(errors.New("kill failed"))
	if err := s.CloseAll(ctx); err == nil || !strings.Contains(err.Error(), "kill failed") {
		t.Fatalf("CloseAll: %v", err)
	}
	if st := s.Status(); st.Open != 1 || st.Unclosed != 1 {
		t.Fatalf("status after a failed close: %+v", st)
	}
	if _, err := s.For(ctx, one); herr.Kind(err) != browser.ReasonUnavailable || !strings.Contains(err.Error(), "kill failed") {
		t.Fatalf("For while the old browser is unclosed: %v", err)
	}
	if _, err := old.Page(ctx, ""); herr.Kind(err) != browser.ReasonLost {
		t.Fatalf("call on a browser being closed: %v", err)
	}
	p.SetCloseErr(nil)
	if err := s.Close(ctx, one); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.Open != 0 || st.Unclosed != 0 {
		t.Fatalf("status after the retry: %+v", st)
	}
	if _, err := s.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	if opened, closed := p.Counts(); opened != 2 || closed != 1 {
		t.Fatalf("opened %d closed %d", opened, closed)
	}
}

// A browser the provider lost leaves the table: the next For opens a fresh one.
func TestLostBrowserReopens(t *testing.T) {
	p := &fake.Provider{Sites: sites}
	s := formSeam(t, browser.Options{}, p)
	old, _ := s.For(ctx, one)
	old.Navigate(ctx, "", "https://a.example/")
	p.Crash()
	if _, err := old.Snapshot(ctx, "", browser.SnapshotOptions{}); herr.Kind(err) != browser.ReasonLost {
		t.Fatalf("snapshot of a lost browser: %v", err)
	}
	fresh, err := s.For(ctx, one)
	if err != nil || fresh == old {
		t.Fatalf("For after loss: %v (same handle: %v)", err, fresh == old)
	}
	if _, err := fresh.Navigate(ctx, "", "https://b.example/"); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Page(ctx, ""); herr.Kind(err) != browser.ReasonLost {
		t.Fatalf("old handle after loss: %v", err)
	}
	if opened, _ := p.Counts(); opened != 2 {
		t.Fatalf("opened %d", opened)
	}
}
