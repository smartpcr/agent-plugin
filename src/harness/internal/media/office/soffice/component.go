package soffice

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name.
const Name = "office.libreoffice"

// Component is office.libreoffice (document-browser-computer.md §3): the
// operator-installed LibreOffice as the office.Engine under office.EngineKey.
// It starts nothing at boot; the first operation probes. Every status change is
// notified as office.StatusChanged on this fiber. Each soffice start is
// confined as a helper by the policy resolver and the sandbox seam, with the
// configured confinement. Slot profiles live under the launch's run directory
// (a temporary directory without a home); on unload the runs still in flight
// are cancelled and awaited, then the profiles are removed.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	res, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	seam, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	dir, err := runDir(ctx, "libreoffice-")
	if err != nil {
		return err
	}
	e, err := New(Options{
		Config:  cfg,
		Home:    dir,
		Plan:    SandboxPlanner(res, seam, cfg.Confinement),
		Publish: func(s office.Status) { office.StatusChanged.Notify(ctx, s) },
		Log:     slog.Default(),
	})
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	// Runs still in flight are cancelled and awaited before their profiles go.
	if _, err := ctx.Effect(Name+".profiles", func() (cordis.Disposer, error) {
		return func() error { e.Close(); return os.RemoveAll(dir) }, nil
	}); err != nil {
		os.RemoveAll(dir)
		return err
	}
	_, err = office.EngineKey.Provide(ctx, e)
	return err
}, cordis.WithInject(sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()))

// runDir makes a fresh directory for this process under the home's run
// directory, or under the system temporary directory without a home.
func runDir(ctx *cordis.Context, prefix string) (string, error) {
	parent := os.TempDir()
	if l, ok := home.Key.Lookup(ctx); ok {
		parent = filepath.Join(l.Run(), "office")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return "", err
		}
	}
	return os.MkdirTemp(parent, prefix)
}

// Item is the office.libreoffice catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{office.EngineKey.Name()}}
}
