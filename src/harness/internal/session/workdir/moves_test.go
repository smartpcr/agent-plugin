package workdir_test

import (
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A move under way and a removal exclude each other for as long as the host that
// makes them runs: what a stopped one left behind keeps nobody out.
func TestMovesOfAStoppedHostDoNotCount(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	host := func() (*workdir.Moves, func()) {
		st := must(sqlite.OpenHome(bg, l))
		stop := func() { _ = st.Close(bg) }
		t.Cleanup(stop)
		return must(workdir.OpenMoves(bg, st)), stop
	}
	const mover, owner = session.ID("ses_mover"), session.ID("ses_owner")
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")

	a, stopA := host()
	b, stopB := host()
	must(a.Guard(bg, mover, sub))
	if _, busy, err := b.Remove(bg, dir, owner); err != nil || !busy {
		t.Fatalf("remove during a move: busy %v, %v", busy, err)
	}
	stopA()
	if _, busy, err := b.Remove(bg, dir, owner); err != nil || busy {
		t.Fatalf("remove after the mover's host stopped: busy %v, %v", busy, err)
	}
	c, _ := host()
	if _, err := c.Guard(bg, mover, sub); !herr.Has(err, workdir.CodeRemoving) {
		t.Fatalf("move during a removal: %v", err)
	}
	must(c.Guard(bg, mover, filepath.Dir(dir)))
	stopB()
	must(c.Guard(bg, mover, sub))
}
