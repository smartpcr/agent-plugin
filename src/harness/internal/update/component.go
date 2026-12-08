package update

import (
	"context"
	"os"
	"reflect"
	"runtime/debug"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the web host's optional release check (C180, DH-D-CLI-8).
const Name = "update.check"

// StatusKey provides the host's Checker: its Status is the verified result
// and RestartPending, and its Check is "check now" (manifest only).
var StatusKey = cordis.NewServiceKey[*Checker]("update.Status")

// Config is update.check's configuration. The feed's root is the sharing
// gate's update-check endpoint (host.sharing.kinds.update-check), so turning
// the kind off, or the sharing off-switch, stops every request.
type Config struct {
	// Check turns the automatic schedule on; off (the default) makes no
	// request unless the person asks with "check now".
	Check bool `json:"check"`
	// Channel is the feed's channel directory; empty is "stable".
	Channel string `json:"channel,omitempty"`
}

// Host is what the component needs from its process, so a test supplies a
// fake clock and program file.
type Host struct {
	Clock Clock
	// Executable is this process's program file; RestartPending compares it
	// with the image recorded at start.
	Executable func() (string, error)
	// Running is this build's version.
	Running string
	Root    TrustRoot
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// running is this build's module version, as launch's build identity reads it;
// a development build's "(devel)" counts as older than every release.
func running() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// Component is update.check in the dsh binary: the wall clock, the running
// program file and the compiled trust root.
var Component = NewComponent(func() Host {
	return Host{Clock: wallClock{}, Executable: os.Executable, Running: running(), Root: Compiled()}
})

// CatalogItem is update.check's catalogue item.
func CatalogItem() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{StatusKey.Name()}}
}

// NewComponent is update.check over host. It records the program file's
// image at start, provides the Checker under StatusKey and, when cfg.Check is
// on, runs the automatic schedule for the fiber's lifetime.
func NewComponent(host func() Host) *cordis.Component {
	return cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
		svc, err := egress.Key.Get(ctx)
		if err != nil {
			return err
		}
		gate, err := sharing.ConfiguredKey.Get(ctx)
		if err != nil {
			return err
		}
		h := host()
		var img *Image
		if h.Executable != nil {
			if exe, err := h.Executable(); err == nil {
				img, _ = OpenImage(exe)
			}
		}
		c := &Checker{Dial: GateDial(gate, svc, cfg.Channel, h.Root), Verifier: Verifier{Root: h.Root},
			Running: h.Running, Image: img, Now: h.Clock.Now}
		if _, err := StatusKey.Provide(ctx, c); err != nil {
			return err
		}
		if !cfg.Check {
			return nil
		}
		_, err = ctx.Effect(Name+".schedule", func() (cordis.Disposer, error) {
			run, stop := context.WithCancel(ctx.Lifetime())
			done := make(chan struct{})
			go func() { defer close(done); c.Run(run, h.Clock) }()
			return func() error { stop(); <-done; return nil }, nil
		})
		return err
	}, cordis.WithInject(egress.Key.Name(), sharing.ConfiguredKey.Name()))
}

// GateDial dials the feed under a sharing-gate update-check permit: the
// permit's destination (the kind's endpoint setting) is the feed's root and
// the egress client reaches only it. A gate that refuses, a build with no
// trust root, or a withdrawn permit makes no request. The permit and client
// end with the check.
func GateDial(gate *sharing.Gate, svc *egress.Service, channel string, root TrustRoot) Dial {
	if channel == "" {
		channel = "stable"
	}
	return func(ctx context.Context, _ bool) (Source, func(), error) {
		if root.Empty() {
			return Source{}, nil, herr.New(ReasonNoSource, "no update source: this build trusts no update key")
		}
		permit, err := gate.PermitFor(ctx, sharing.UpdateCheck)
		if err != nil {
			return Source{}, nil, herr.Wrap(ReasonNoSource, err, "update-check is not permitted")
		}
		client, err := svc.Client(PermitKind, permit, egress.Options{Label: Name, Owner: ctx, HeaderWait: 30 * time.Second})
		if err != nil {
			permit.Release()
			return Source{}, nil, herr.Wrap(ReasonNoSource, err, "update-check is not permitted")
		}
		src := Source{Base: strings.TrimSuffix(permit.Destination(), "/") + "/" + channel, Client: client}
		return src, func() { svc.Release(client); permit.Release() }, nil
	}
}
