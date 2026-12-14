package settings_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond(w.raw()) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
		<-tick.C
	}
}

// openForm opens a stream whose tab watches the user layer's form through live.
func openForm(t *testing.T, live *settings.Live) *wire {
	t.Helper()
	hub := stream.New()
	fiber, err := testkit.Tree(t).Apply("settings", func(c *cordis.Context) error { return hub.Register(c, live.Source()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := tab.Watch(settings.Topic, settings.Layer); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the form's baseline", w, func(raw string) bool {
		return strings.Contains(raw, `<form id="settings-form-user"`) && strings.Contains(raw, "info")
	})
	return w
}

// An open settings form is replaced when another page writes a setting: the
// comparison interval is an hour, so only the write's Changed wakes it
// (api.md §5.2, settings.FormChanged).
func TestOpenFormFollowsAnotherPagesWrite(t *testing.T) {
	f := newForm(t)
	lookup := func() (*form.Service, bool) { return f, true }
	live := settings.NewLive(lookup, time.Hour)
	w := openForm(t, live)

	other := newEnv(t, settings.Deps{Form: lookup, Changed: live.Changed}, owner)
	_, body := other.do(t, http.MethodGet, "/api/settings/user", "", nil)
	status, body := other.do(t, http.MethodPut, "/api/settings/user", decode(t, body).Version,
		url.Values{"id": {"probe"}, "path": {"config.level"}, "value": {`"debug"`}})
	if status != http.StatusOK {
		t.Fatalf("the other page's write = %d %s", status, body)
	}
	written := decode(t, body).Version
	eventually(t, "the other page's write", w, func(raw string) bool {
		return strings.Contains(raw, `data-version="`+written+`"`) && strings.Contains(raw, "debug")
	})
}

// A change made outside the routes reaches the open form once a reload settles
// it, through the periodic comparison.
func TestOpenFormFollowsAnExternalReload(t *testing.T) {
	f, cs, layer := newFormConfig(t)
	w := openForm(t, settings.NewLive(func() (*form.Service, bool) { return f, true }, 5*time.Millisecond))

	temphome.Write(t, layer, "- insert:\n    - id: probe\n      name: x.probe\n      config:\n        level: warn\n")
	if err := cs.Reload(); err != nil {
		t.Fatal(err)
	}
	desc, err := f.Describe()
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the external change", w, func(raw string) bool {
		return strings.Contains(raw, `data-version="`+desc.Revision+`"`) && strings.Contains(raw, "warn")
	})
}

// endingSub is a subscription to the user layer's form that ends with ctx; the
// follower of a form that is never found calls nothing else of it.
type endingSub struct {
	stream.Subscription
	ctx context.Context
}

func (s endingSub) Context() context.Context { return s.ctx }
func (endingSub) Key() string                { return settings.Layer }

// A form's follower stops when its subscription ends, also when a comparison is
// due at that moment: each comparison reads the layer files, and one made for a
// stream that is gone would still hold them open after the stream has closed.
func TestFollowerStopsWithItsSubscription(t *testing.T) {
	// The end and a due comparison are both ready to a select, which takes either:
	// a follower that left it to the select would stop half the time, so one round
	// proves nothing.
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			var looks atomic.Int32
			release := make(chan struct{})
			live := settings.NewLive(func() (*form.Service, bool) {
				looks.Add(1)
				<-release
				return nil, false
			}, time.Second)
			ctx, cancel := context.WithCancel(t.Context())
			if err := live.Source().Open(endingSub{ctx: ctx}); err != nil {
				t.Fatal(err)
			}
			// The follower is held in its first comparison while the next falls
			// due; then its subscription ends.
			synctest.Wait()
			<-time.After(2 * time.Second) // on the bubble's clock
			cancel()
			close(release)
			synctest.Wait()
			if n := looks.Load(); n != 1 {
				t.Fatalf("the follower looked the form up %d times, %d of them after its subscription ended", n, n-1)
			}
		})
	}
}
