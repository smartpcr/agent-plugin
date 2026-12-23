package update

import (
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime/debug"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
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
	// Channel is the feed's channel directory; empty is DefaultChannel.
	Channel string `json:"channel,omitempty"`
}

// Host is what the component needs from its process, so a test supplies a
// fake clock and program file.
type Host struct {
	Clock Clock
	// Executable is this process's program file; RestartPending compares it
	// with the image recorded at start.
	Executable func() (string, error)
	// Running is this build's version; "" reads the launch data's release
	// version, the one the linker stamps and `dsh --version` reports.
	Running string
	Root    TrustRoot
	// Rand is the source of the rollout draw the first time this home runs
	// the check; nil is crypto/rand. Later starts read the stored draw.
	Rand io.Reader
}

// ImagePoll is how often the host looks at its program file, so "restart to
// finish updating" reaches open pages after `dsh update` replaced it.
const ImagePoll = time.Minute

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// running is the release version of this launch: the launch data's, which the
// linker-stamped build version fills; without launch data, the module version.
// A development build's "(devel)" counts as older than every release.
func running(ctx *cordis.Context) string {
	if d, ok := bootlaunch.DataKey.Lookup(ctx); ok && d.Version != "" {
		return d.Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return bootlaunch.DevelVersion
}

// Component is update.check in the dsh binary: the wall clock, the running
// program file and the compiled trust root.
var Component = NewComponent(func() Host {
	return Host{Clock: wallClock{}, Executable: os.Executable, Root: Compiled()}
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
		db, err := kv.DBKey.Get(ctx)
		if err != nil {
			return err
		}
		h := host()
		if h.Running == "" {
			h.Running = running(ctx)
		}
		draw, err := StoredDraw(ctx.Lifetime(), db, h.Rand, h.Clock.Now)
		if err != nil {
			return fmt.Errorf("%s: %w", Name, err)
		}
		img, baseline := openBaseline(h.Executable)
		if baseline != nil {
			ctx.Logger().Warnf("update.check: restart detection is unavailable: %v", baseline)
		}
		c := &Checker{Dial: GateDial(gate, svc, cfg.Channel, h.Root), Verifier: Verifier{Root: h.Root},
			Running: h.Running, Image: img, Baseline: baseline, Now: h.Clock.Now, Draw: draw,
			Automatic: func() bool { return cfg.Check && sender(gate).State == sharing.StateOn }}
		if _, err := StatusKey.Provide(ctx, c); err != nil {
			return err
		}
		background := func(label string, fn func(context.Context)) error {
			_, err := ctx.Effect(label, func() (cordis.Disposer, error) {
				run, stop := context.WithCancel(ctx.Lifetime())
				done := make(chan struct{})
				go func() { defer close(done); fn(run) }()
				return func() error { stop(); <-done; return nil }, nil
			})
			return err
		}
		if img != nil {
			if err := background(Name+".image", func(run context.Context) { watchImage(run, h.Clock, c) }); err != nil {
				return err
			}
		}
		if !cfg.Check {
			return nil
		}
		return background(Name+".schedule", func(run context.Context) { c.Run(run, h.Clock) })
	}, cordis.WithInject(egress.Key.Name(), sharing.ConfiguredKey.Name(), kv.DBKey.Name()))
}

// openBaseline records the program file's image at start, or says why it
// could not: RestartPending is then unknown rather than quietly false.
func openBaseline(exe func() (string, error)) (*Image, error) {
	if exe == nil {
		return nil, herr.New(ReasonSwap, "no program file is known")
	}
	path, err := exe()
	if err != nil {
		return nil, fmt.Errorf("finding the program file: %w", err)
	}
	img, err := OpenImage(path)
	if err != nil {
		return nil, fmt.Errorf("reading the program file: %w", err)
	}
	return img, nil
}

// watchImage looks at the program file every ImagePoll: a cheap stat, and
// the digest only when the stat moved. Once the file differs from the image
// recorded at start it notifies the Checker's readers and stops; the change is
// sticky until a restart. The first stat is compared with that image's own, so
// a swap made before this goroutine ran is seen at the first look.
func watchImage(ctx context.Context, clk Clock, c *Checker) {
	last := c.Image.info
	for {
		select {
		case <-ctx.Done():
			return
		case <-clk.After(ImagePoll):
		}
		now, err := os.Stat(c.Image.Path())
		if err == nil && last != nil && os.SameFile(last, now) && now.Size() == last.Size() && now.ModTime().Equal(last.ModTime()) {
			continue
		}
		last = now
		if c.Image.Changed() {
			c.Notify()
			return
		}
	}
}

// sender is the gate's view of update-check: whether it is on, and its
// configured endpoint, which the off-switch does not clear.
func sender(gate *sharing.Gate) sharing.Status {
	for _, s := range gate.Senders() {
		if s.Kind == sharing.UpdateCheck {
			return s
		}
	}
	return sharing.Status{Kind: sharing.UpdateCheck}
}

// GateDial dials the feed. An automatic check needs the sharing gate's
// update-check permit: its destination (the kind's endpoint setting) is the
// feed's root, and a gate that refuses or withdraws it makes no request. A
// manual check ("check now") is an explicit request, run whatever the
// off-switch says (DH-ADR-27, DH-T-WEBAPP-15), under a permit for the
// configured endpoint's origin alone; with no endpoint there is no source.
// Without a trust root nothing is dialled. The permit and client end with the
// check.
func GateDial(gate *sharing.Gate, svc *egress.Service, channel string, root TrustRoot) Dial {
	return func(ctx context.Context, manual bool) (Source, func(), error) {
		if root.Empty() {
			return Source{}, nil, herr.New(ReasonNoSource, "no update source: this build trusts no update key")
		}
		var (
			permit  egress.Permit
			dest    string
			release = func() {}
		)
		if manual {
			dest = sender(gate).Endpoint
			src := Source{Base: dest}
			if _, err := src.URL(ManifestFile); dest == "" || err != nil {
				return Source{}, nil, herr.Newf(ReasonNoSource, "no update source: %s is not set", "host.sharing.kinds.update-check.endpoint")
			}
			permit = Request{Origin: src.Origin(), Ctx: ctx}
		} else {
			p, err := gate.PermitFor(ctx, sharing.UpdateCheck)
			if err != nil {
				return Source{}, nil, herr.Wrap(ReasonNoSource, err, "update-check is not permitted")
			}
			permit, dest, release = p, p.Destination(), p.Release
		}
		client, err := svc.Client(PermitKind, permit, egress.Options{Label: Name, Owner: ctx, HeaderWait: 30 * time.Second})
		if err != nil {
			release()
			return Source{}, nil, herr.Wrap(ReasonNoSource, err, "update-check is not permitted")
		}
		src := ChannelSource(dest, channel)
		src.Client = client
		return src, func() { svc.Release(client); release() }, nil
	}
}
