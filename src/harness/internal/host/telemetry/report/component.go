package report

import (
	"context"
	"log/slog"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Name is the component's catalogue name.
const Name = "host.report"

// Component is host.report: it provides the Reporter under Key over the
// configured sharing gate, the otlplog exporter and the home's identity
// namespace. Loading it opens no channel and sends nothing; at unload every
// open channel drains for at most otlplog.DrainTimeout.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	gate, err := sharing.ConfiguredKey.Get(ctx)
	if err != nil {
		return err
	}
	exp, err := otlplog.Key.Get(ctx)
	if err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	ids, err := identity.Open(ctx.Lifetime(), db, identity.Options{Gate: identity.SharingGate(gate, nil)})
	if err != nil {
		return err
	}
	// No Owner: the fiber's lifetime ends before its disposers run, and a permit
	// it owned would end, discarding the queue, before the drain below. The
	// disposer releases the permits after draining; withdrawn consent still ends
	// them at once.
	o := Options{Gate: gate, Exporter: exp, Identity: ids, Config: cfg, Logger: slog.New(logHandler{ctx.Logger()})}
	if d, ok := bootlaunch.DataKey.Lookup(ctx); ok {
		o.Version, o.OS = d.Version, d.OS
	}
	svc := New(o)
	if _, err := ctx.Effect(Name+" channels", func() (cordis.Disposer, error) {
		return func() error {
			dctx, cancel := context.WithTimeout(context.Background(), otlplog.DrainTimeout)
			defer cancel()
			return svc.Close(dctx)
		}, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, Reporter(svc))
	return err
}, cordis.WithInject(sharing.ConfiguredKey.Name(), otlplog.Key.Name(), kv.DBKey.Name()))

// Item is the host.report catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Provides: []string{Key.Name()}, Config: reflect.TypeFor[Config]()}
}

// logHandler writes the exporter's diagnostics (counts, sizes, statuses, error
// kinds) to the fiber's logger.
type logHandler struct{ l *cordis.Logger }

func (h logHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h logHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h logHandler) WithGroup(string) slog.Handler            { return h }
func (h logHandler) Handle(_ context.Context, r slog.Record) error {
	msg := r.Message
	r.Attrs(func(a slog.Attr) bool { msg += " " + a.String(); return true })
	if r.Level >= slog.LevelWarn {
		h.l.Warnf("%s", msg)
	} else {
		h.l.Infof("%s", msg)
	}
	return nil
}
