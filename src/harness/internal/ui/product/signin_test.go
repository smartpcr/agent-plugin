package product_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
)

// wire keeps what a stream wrote; changed closes at the next write.
type wire struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{}
}

func newWire() *wire { return &wire{changed: make(chan struct{})} }

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.changed)
	w.changed = make(chan struct{})
	return w.buf.Write(p)
}

func (*wire) Flush() error { return nil }

func (w *wire) notices() int {
	n, _ := w.seen()
	return n
}

// seen is the number of notices written so far and the signal of the next write.
func (w *wire) seen() (int, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Count(w.buf.String(), `data-notice="signin"`), w.changed
}

func (w *wire) await(t *testing.T, n int) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		got, changed := w.seen()
		if got >= n {
			return
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatalf("%d sign-in notices on the stream, want %d", got, n)
		}
	}
}

// Each open stream of the owner gets one notice of a sign-in; a stream closed
// before it, the attention stream and a share viewer's stream get none.
func TestSignInReachesTheOwnersOpenStreams(t *testing.T) {
	hub := stream.New()
	signIns := product.NewSignIns(t.Errorf)
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	// Sources open in topic order on the stream's own goroutine, so a stream that
	// opened "signin.opened" is past "signin".
	public, err := access.Public(access.ClassAnonymous, "the test watches every stream open")
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{}, 8)
	f, err := r.Apply("signin", func(c *cordis.Context) error {
		if err := hub.Register(c, signIns.Source()); err != nil {
			return err
		}
		return hub.Register(c, stream.Source{Topic: "signin.opened", Class: stream.Notice, Access: public,
			Open: func(stream.Subscription) error { opened <- struct{}{}; return nil }})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	connect := func(p access.Principal, kind stream.Kind) (*stream.Connection, *wire) {
		t.Helper()
		w := newWire()
		c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(p).ID(), Kind: kind, Principal: p,
			Env: ui.Req{Lang: "en", FormToken: "form-token"}, Writer: w})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		select {
		case <-opened:
		case <-time.After(5 * time.Second):
			t.Fatalf("the stream of kind %v did not open its sources", kind)
		}
		return c, w
	}
	owner := access.OwnerPrincipal()
	_, first := connect(owner, stream.KindShell)
	_, second := connect(owner, stream.KindShell)
	gone, closed := connect(owner, stream.KindShell)
	_, attention := connect(owner, stream.KindAttention)
	_, viewer := connect(access.Principal{Kind: access.KindShareViewer, ID: "viewer-1"}, stream.KindShell)
	gone.Close()
	<-gone.Done()

	for n := 1; n <= 2; n++ {
		signIns.Announce(auth.SignIn{PeerID: "peer-9", At: time.Now()})
		first.await(t, n)
		second.await(t, n)
	}
	for name, w := range map[string]*wire{"open": first, "second open": second, "closed": closed, "attention": attention, "viewer": viewer} {
		want := 0
		if w == first || w == second {
			want = 2
		}
		if got := w.notices(); got != want {
			t.Errorf("the %s stream got %d notices, want %d", name, got, want)
		}
	}
}

// noticed is watching that keeps the notices it was sent.
type noticed struct {
	watching
	key   string
	token string // "form-token" when empty
	sent  []stream.Event
}

func (n *noticed) Key() string { return n.key }
func (n *noticed) Env() ui.Req {
	return ui.Req{Lang: "en", FormToken: cmp.Or(n.token, "form-token")}
}
func (n *noticed) Notify(e stream.Event) { n.sent = append(n.sent, e) }

// The notice is appended to #notices with the time, the "sign out everything"
// form under the page's own token and a dismiss button, and says nothing that
// names the new session.
func TestSignInNoticeNamesNoSession(t *testing.T) {
	signIns := product.NewSignIns(t.Errorf)
	page := &noticed{watching: watching{ctx: t.Context()}}
	interest := &noticed{watching: watching{ctx: t.Context()}, key: "about"}
	for _, sub := range []*noticed{page, interest} {
		if err := signIns.Source().Open(sub); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 29, 10, 11, 12, 0, time.UTC)
	s := auth.SignIn{PeerID: "peer-secret-9", Label: "Firefox on Haiku", At: at,
		Principal: access.Principal{Kind: access.KindOwner, ID: "principal-7"}}
	signIns.Announce(s)
	signIns.Announce(s)
	if len(interest.sent) != 0 {
		t.Errorf("an interest subscription got %d notices", len(interest.sent))
	}
	if len(page.sent) != 2 {
		t.Fatalf("%d notices for two sign-ins", len(page.sent))
	}
	html := page.sent[0].Data.String()
	for _, want := range []string{`hx-swap-oob="beforeend:#notices"`, `<time datetime="2026-12-29T10:11:12Z">`,
		`hx-post="` + auth.RevokeAllPath + `"`, `name="_token" value="form-token"`, `data-notice-dismiss`} {
		if !strings.Contains(html, want) {
			t.Errorf("the notice has no %s:\n%s", want, html)
		}
	}
	for _, secret := range []string{s.PeerID, s.Label, s.Principal.ID} {
		if strings.Contains(html, secret) {
			t.Errorf("the notice names the new session by %q:\n%s", secret, html)
		}
	}
	if html == page.sent[1].Data.String() {
		t.Error("two notices share one id")
	}
}

// A browser that signs in again is no other browser: no open page is told.
func TestRenewedSignInSendsNoNotice(t *testing.T) {
	signIns := product.NewSignIns(t.Errorf)
	page := &noticed{watching: watching{ctx: t.Context()}}
	if err := signIns.Source().Open(page); err != nil {
		t.Fatal(err)
	}
	signIns.Announce(auth.SignIn{PeerID: "peer-9", At: time.Now(), Renewed: true})
	if len(page.sent) != 0 {
		t.Errorf("%d notices of a renewed sign-in, want none", len(page.sent))
	}
}

// A page whose notice cannot be drawn is reported once, without its form token or
// the new session, and every other page still gets its notice.
func TestSignInNoticeReportsAFailedDraw(t *testing.T) {
	var logged []string
	signIns := product.NewSignIns(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	product.FailSignInFor(signIns, "bad-token", errors.New("template broke at bad-token"))
	bad := &noticed{watching: watching{ctx: t.Context()}, token: "bad-token"}
	pages := []*noticed{{watching: watching{ctx: t.Context()}}, bad, {watching: watching{ctx: t.Context()}}}
	for _, sub := range pages {
		if err := signIns.Source().Open(sub); err != nil {
			t.Fatal(err)
		}
	}
	signIns.Announce(auth.SignIn{PeerID: "peer-secret-9", Label: "Firefox on Haiku", At: time.Now()})
	for i, sub := range pages {
		want := 1
		if sub == bad {
			want = 0
		}
		if len(sub.sent) != want {
			t.Errorf("page %d got %d notices, want %d", i, len(sub.sent), want)
		}
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "template broke") {
		t.Fatalf("logged %q, want the one failure", logged)
	}
	for _, secret := range []string{"bad-token", "peer-secret-9", "Firefox on Haiku"} {
		if strings.Contains(logged[0], secret) {
			t.Errorf("the report names %q: %s", secret, logged[0])
		}
	}
}
