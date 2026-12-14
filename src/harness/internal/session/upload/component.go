package upload

import (
	"context"
	"log/slog"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Key is where the component provides its Service.
var Key = cordis.NewServiceKey[*Service](Name)

// ComponentConfig is session.upload's configuration; a zero field takes
// Config's default.
type ComponentConfig struct {
	MaxBatchRecords int `json:"maxBatchRecords,omitempty"`
	MaxRecords      int `json:"maxRecords,omitempty"`
	MaxAttempts     int `json:"maxAttempts,omitempty"`
}

// Component is session.upload (C176): it provides the Service under Key over
// the session service, the fold registry, the configured sharing gate and the
// otlplog exporter, with the baseline redactor masking what the secret store
// holds. Loading it sends nothing: a session's records leave only after its
// owner authorises a preview, which creates the installation identifier in the
// home's identity namespace (storage.db). At start it resumes, in the background, every
// session whose upload the log still holds authorised (each one re-checked by
// Resume); at unload it stops every uploader without ending its upload.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg ComponentConfig) error {
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := views.Key.Get(ctx)
	if err != nil {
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
	// The home's identity namespace, opened here as host.report opens its own:
	// Ensure creates the identifier only while session-upload is on and the
	// off-switch is not set, and every Service on the database sees one value.
	ids, err := identity.Open(ctx.Lifetime(), db, identity.Options{Gate: identity.SharingGate(gate, nil)})
	if err != nil {
		return err
	}
	owner, stop := context.WithCancel(context.Background())
	svc, err := New(Options{
		Sessions: sessions, Folds: reg, Gate: gate, Exporter: exp, Owner: owner,
		Redactors: NewRegistry(secretMasker{ctx: ctx}),
		Config:    Config{MaxBatchRecords: cfg.MaxBatchRecords, MaxRecords: cfg.MaxRecords, MaxAttempts: cfg.MaxAttempts},
		Logger:    slog.New(logHandler{ctx.Logger()}),
		Identity:  ids,
	})
	if err != nil {
		stop()
		return err
	}
	if _, err := ctx.Effect(Name+" uploaders", func() (cordis.Disposer, error) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			st, ok := session.StoreKey.Lookup(ctx)
			if !ok || st == nil {
				return
			}
			n, err := ResumeAll(owner, svc, st)
			if err != nil && owner.Err() == nil {
				ctx.Logger().Warnf("session.upload: resume after %d session(s): %v", n, err)
			}
		}()
		return func() error {
			stop()
			<-done
			svc.Close()
			return nil
		}, nil
	}); err != nil {
		stop()
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(session.Key.Name(), views.Key.Name(), sharing.ConfiguredKey.Name(), otlplog.Key.Name(), kv.DBKey.Name()))

// Item is the session.upload catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[ComponentConfig](), Provides: []string{Key.Name()}}
}

// ResumeAll pages through st's sessions and calls Resume on each whose upload
// is still authorised or delivering; it returns how many it resumed. Resume
// re-checks the fingerprint, digest and destination, so a session whose
// redactors or secrets changed ends needs-reconfirmation and sends nothing.
func ResumeAll(ctx context.Context, s *Service, st store.Store) (int, error) {
	n := 0
	q := store.Query{Limit: store.MaxPage}
	for {
		page, err := st.List(ctx, q)
		if err != nil {
			return n, err
		}
		for _, sum := range page.Summaries {
			id := session.ID(sum.Header.ID)
			state, err := s.Status(ctx, id)
			if err != nil {
				s.o.Logger.Warn("upload: resume: status", "session", string(id), "error", err)
				continue
			}
			if !state.Active() {
				continue
			}
			if _, err := s.Resume(ctx, id); err != nil {
				s.o.Logger.Warn("upload: resume", "session", string(id), "error", err)
				continue
			}
			n++
		}
		if page.Next == "" || ctx.Err() != nil {
			return n, ctx.Err()
		}
		q.Cursor = page.Next
	}
}

// secretMasker masks what the tree's secret store holds, read on each call; with
// no store mounted it masks nothing (the baseline's patterns still apply).
type secretMasker struct{ ctx *cordis.Context }

func (m secretMasker) MaskString(text string) string {
	if st, ok := secret.Key.Lookup(m.ctx); ok && st != nil {
		return st.MaskString(text)
	}
	return text
}

// logHandler writes the uploader's diagnostics to the fiber's logger.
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
