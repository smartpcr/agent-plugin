package worktree_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// The mounted component cleans up after a deleted and an archived session, and
// when it loads after a session that was deleted without it.
func TestComponentCleansUp(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	second := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	made := func(name string) (session.Handle, string) {
		h := r.session(t)
		p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: name}))
		must(r.Exit(bg, h.ID()))
		return h, p.Path
	}
	gone := func(what, path string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
		defer cancel()
		if err := procwait.Poll(ctx, func() bool { return !exists(path) }); err != nil {
			t.Fatalf("%s: %s is still there: %v", what, filepath.Base(path), err)
		}
	}
	del := func(h session.Handle) {
		t.Helper()
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
		r.wd.Detach(h.ID())
		if err := r.svc.Delete(bg, h.ID()); err != nil {
			t.Fatal(err)
		}
	}
	before, beforePath := made("before")
	del(before)
	if !exists(beforePath) {
		t.Fatal("a delete without the component removed the worktree")
	}

	// A session that starts in a checkout as it is being removed is refused.
	refused := make(chan error, 1)
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if path := argv[len(argv)-1]; slices.Contains(argv, "remove") && filepath.Base(path) == "archived" {
			_, err := r.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{Cwd: path}})
			refused <- err
		}
		return nil
	}

	second(session.Key.Provide(r.root, r.svc))
	second(session.StoreKey.Provide(r.root, r.st))
	second(workdir.ServiceKey.Provide(r.root, r.wd))
	second(sandbox.ResolverKey.Provide(r.root, sandbox.Resolver(r.res)))
	second(sandbox.ServiceKey.Provide(r.root, sandbox.Service(r.box)))
	second(views.Key.Provide(r.root, r.views))
	f, err := r.root.Use(worktree.Component, worktree.Config{ReapInterval: 100 * time.Millisecond})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	gone("the start-up sweep", beforePath)

	deleted, deletedPath := made("deleted")
	del(deleted)
	gone("a delete", deletedPath)

	// `dsh session delete` is another process: it deletes in the store, and this
	// host hears no event.
	elsewhere, elsewherePath := made("elsewhere")
	if err := elsewhere.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.wd.Detach(elsewhere.ID())
	if err := r.st.Delete(bg, string(elsewhere.ID()), store.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	gone("a delete by another process", elsewherePath)

	archived, archivedPath := made("archived")
	marks := must(workspace.Open(bg, r.st))
	if err := marks.SetArchive(bg, archived.ID(), workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	workspace.Archived.Notify(r.root, archived.ID())
	gone("an archive", archivedPath)
	wantReason(t, <-refused, worktree.CodeUncertain)
}
