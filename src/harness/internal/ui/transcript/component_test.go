package transcript_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// TestComponentLoadedBeforeTheShellStillDrawsInIt is the composition order the
// web bundle does not fix: ui.transcript loaded before ui.shell still puts the
// session feedback button in the header and declares its reasoning region.
func TestComponentLoadedBeforeTheShellStillDrawsInIt(t *testing.T) {
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	loaded := func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	loaded(r.Use(access.Component, cordis.None{}))
	loaded(r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := web.Key.Provide(ctx, web.New(web.Config{}, web.Options{
			Peer:     func(*http.Request) (listen.Peer, bool) { return tailPeer{}, true },
			Resolver: access.Stores{Sessions: query.New(memstore.New())},
		}))
		return err
	}))
	loaded(r.Use(stream.Component, stream.Config{}))
	loaded(r.Use(transcript.Component, transcript.Config{}))
	sh := shell.New()
	loaded(r.Apply("shell", func(ctx *cordis.Context) error {
		if err := sh.Declare(ctx, shell.Region{Name: shell.RegionHeader, Kind: shell.List}); err != nil {
			return err
		}
		_, err := shell.Key.Provide(ctx, sh)
		return err
	}))

	button := func() bool {
		return slices.ContainsFunc(sh.Contributions(), func(c shell.Placed) bool {
			return c.Region == shell.RegionHeader && c.ID == "feedback.session"
		})
	}
	late := time.After(10 * time.Second)
	for changed := sh.Changed(); !button(); changed = sh.Changed() {
		if button() {
			break // it came between the look and the subscription
		}
		select {
		case <-changed:
		case <-late:
			t.Fatal("the header has no session feedback button")
		}
	}
	if !slices.ContainsFunc(sh.Regions(), func(d shell.Declared) bool { return d.Name == transcript.RegionReasoningBody }) {
		t.Errorf("the shell has no region %s", transcript.RegionReasoningBody)
	}
}
