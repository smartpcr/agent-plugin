package otlplog

import (
	"context"
	"log/slog"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "host.otlplog"

// Key is the exporter service.
var Key = cordis.NewServiceKey[*Service]("host.otlplog")

// Component is host.otlplog: it provides the service over egress under Key. It
// has no configuration and no destination of its own, so mounting it opens no
// socket, starts no goroutine and sends nothing (NG-M4-8); only a consumer that
// holds a sharing permit opens a channel.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ struct{}) error {
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, New(eg))
	return err
}, cordis.WithInject(egress.Key.Name()))

// NewChannel opens a channel under p owned by ctx's fiber: when the fiber
// unloads, the channel drains for at most DrainTimeout, then closes. The end of
// p's context (the off-switch, or the kind turned off) closes it at once with
// no drain. A nil o.Logger logs through the fiber's logger.
func (s *Service) NewChannel(ctx *cordis.Context, p egress.Permit, o Options) (*Channel, error) {
	if o.Logger == nil {
		o.Logger = slog.New(cordisHandler{ctx.Logger()})
	}
	var ch *Channel
	_, err := ctx.Effect(Name+" channel", func() (cordis.Disposer, error) {
		var err error
		if ch, err = s.Open(p, o); err != nil {
			return nil, err
		}
		return func() error {
			dctx, cancel := context.WithTimeout(context.Background(), DrainTimeout)
			defer cancel()
			return ch.Shutdown(dctx)
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return ch, nil
}

// Item is the host.otlplog catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Provides: []string{Key.Name()}, Config: reflect.TypeFor[struct{}]()}
}

// cordisHandler writes the exporter's diagnostics (counts, sizes, statuses,
// error kinds) to a fiber's logger.
type cordisHandler struct{ l *cordis.Logger }

func (h cordisHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h cordisHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h cordisHandler) WithGroup(string) slog.Handler            { return h }
func (h cordisHandler) Handle(_ context.Context, r slog.Record) error {
	msg := r.Message
	r.Attrs(func(a slog.Attr) bool { msg += " " + a.String(); return true })
	if r.Level >= slog.LevelWarn {
		h.l.Warnf("%s", msg)
	} else {
		h.l.Infof("%s", msg)
	}
	return nil
}
