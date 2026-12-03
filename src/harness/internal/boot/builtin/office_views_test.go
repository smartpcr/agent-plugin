package builtin

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	toolscore "github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// office.tools is a preset child, so a session's attach can read a view, and
// seal session.views, before it mounts: office.active must already be
// registered, or the preset mount fails with view/sealed.
func TestOfficeToolsMountAfterTheViewsSeal(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	use := func(c *cordis.Component, cfg any) {
		t.Helper()
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	use(sessionViews, cordis.None{})
	reg, err := views.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}

	svc := session.NewService(root, memstore.New(), session.Config{Folder: reg})
	h, err := svc.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	if _, err := reg.Read(ctx, h); err != nil {
		t.Fatal(err)
	}
	late := views.Definition[int]{Key: "test/late", Version: 1,
		Init: func(session.Header) int { return 0 }, Apply: func(s int, _ event.Event) (int, bool) { return s, false }}
	if _, err := views.Ensure(reg, late); !errors.Is(err, views.ErrSealed) {
		t.Fatalf("a new fold after the read = %v, want the registry sealed", err)
	}

	tab := scope.NewTable(root)
	wd := workdirtest.New()
	ps, err := prompt.New(root, tab, prompt.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, provide := range []func() error{
		func() error { _, err := session.Key.Provide(root, svc); return err },
		func() error { _, err := htools.Key.Provide(root, toolscore.New(root, tab)); return err },
		func() error {
			_, err := ops.Key.Provide(root, ops.New(root, local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd}))
			return err
		},
		func() error { _, err := prompt.Key.Provide(root, ps); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	use(officetools.Component, officetools.Config{})
	if _, err := reg.Read(ctx, h, officetools.ActiveKey); err != nil {
		t.Fatalf("reading office.active: %v", err)
	}
}
