package product_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
)

// notices is a stream's output; it passes on each #shell-notices it is sent.
type notices chan string

func (n notices) Write(p []byte) (int, error) {
	for _, ev := range strings.Split(string(p), "\n\n") {
		if strings.Contains(ev, `<div id="shell-notices"`) {
			n <- ev
		}
	}
	return len(p), nil
}

func (notices) Flush() error { return nil }

// A page keeps the host-gone notice through a normal stop of the shipped web
// profile, whose unload withdraws ui.product; in a host that keeps running the
// unload of ui.product takes the notice off the page at once.
func TestGoneNoticeOutlivesAStopOnly(t *testing.T) {
	for _, stop := range []bool{true, false} {
		name := "ui.product unloaded in a running host"
		if stop {
			name = "the host stops"
		}
		t.Run(name, func(t *testing.T) {
			hub, app, done := bootHub(t)
			sent := make(notices, 1024)
			c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(access.OwnerPrincipal()).ID(),
				Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "en"}, Writer: sent})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			gone := func(ev string) bool { return strings.Contains(ev, `id="product-gone"`) }
			until := func(what string, want bool) {
				t.Helper()
				limit := time.After(time.Minute)
				for {
					select {
					case ev := <-sent:
						if gone(ev) == want {
							return
						}
					case <-limit:
						t.Fatalf("no #shell-notices %s", what)
					}
				}
			}
			until("with the notice on connect", true)

			if !stop {
				for _, src := range hub.Sources() {
					if src.Topic == product.Topic {
						src.Owner.Dispose()
					}
				}
				until("without the notice after the unload", false)
				return
			}
			app.Stop(launch.Requested, output.OK)
			select {
			case <-done:
			case <-time.After(2 * time.Minute):
				t.Fatal("the host did not stop")
			}
			c.Close()
			for {
				select {
				case ev := <-sent:
					if !gone(ev) {
						t.Fatalf("the stop took the notice off the page: %s", ev)
					}
				default:
					return
				}
			}
		})
	}
}

// bootHub boots the shipped web profile on a home of its own and returns its
// stream hub once the host is ready; done closes when the host has ended.
func bootHub(t *testing.T) (stream.Hub, launch.App, <-chan struct{}) {
	t.Helper()
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	homeDir := temphome.Dir(shortT{t})
	root := filepath.Dir(homeDir)
	overlay := filepath.Join(root, "overlay.yml")
	temphome.Write(t, overlay, "- insert:\n    - id: probe\n      name: x.capture\n"+
		"- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n"+
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n")
	hubs := make(chan stream.Hub, 1)
	capture := catalog.Item{Name: "x.capture", Component: cordis.Define("x.capture", func(c *cordis.Context, _ struct{}) error {
		h, err := stream.Key.Get(c)
		if err == nil {
			hubs <- h
		}
		return err
	}, cordis.WithInject(stream.Key.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{capture})...)
	if err != nil {
		t.Fatal(err)
	}
	app, done := launch.NewApp(), make(chan struct{})
	var stderr testkit.Buffer
	go func() {
		defer close(done)
		boot.Run(context.Background(), boot.Options{
			Request: launch.Request{Args: []string{"dsh", profile.Web}, Cwd: root, Home: homeDir, Profile: profile.Web, Overlays: []string{overlay}},
			Profile: def, Catalog: cat, App: app, Stderr: &stderr,
		})
	}()
	t.Cleanup(func() { app.Stop(launch.Requested, output.OK); <-done })
	select {
	case <-app.Ready():
	case <-done:
		t.Fatalf("web ended before ready:\n%s", stderr.String())
	case <-time.After(2 * time.Minute):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	return <-hubs, app, done
}
