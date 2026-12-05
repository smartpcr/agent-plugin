package subprocess_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// A registry that adopts holds every tree Start creates while it adopts, though
// no owner added it, so a host's work summary, forced stop and owner record see
// the trees its components start. A tree is held once even when its owner also
// adds it, a gone tree drops out of Live, and once the adoption is released a
// new tree is not held.
//
//dsh:test DH-T-EXEC-17
func TestRegistryAdoptsTheTreesStartCreates(t *testing.T) {
	reg := subprocess.NewRegistry()
	release := reg.Adopt()
	t.Cleanup(release)

	p := subprocesstest.Start(t, subprocesstest.Spec(t, subprocesstest.RoleStubborn))
	if !slices.Contains(reg.Live(), p) {
		t.Fatalf("Live = %v; want the started tree %d adopted", reg.Live(), p.Pid())
	}
	reg.Add(p)
	if n := count(reg.Live(), p); n != 1 {
		t.Fatalf("the tree is held %d times after its owner added it too; want once", n)
	}

	if err := p.StopTree(context.Background(), time.Second); err != nil {
		t.Fatalf("StopTree: %v", err)
	}
	if err := p.TreeGone(context.Background()); err != nil {
		t.Fatalf("TreeGone: %v", err)
	}
	if slices.Contains(reg.Live(), p) {
		t.Fatal("a gone tree is still in Live")
	}

	release()
	release()
	q := subprocesstest.Start(t, subprocesstest.Spec(t, subprocesstest.RoleStubborn))
	t.Cleanup(func() { _ = q.StopTree(context.Background(), 0) })
	if slices.Contains(reg.Live(), q) {
		t.Fatal("a tree started after the adoption was released is held")
	}
}

func count(ps []*subprocess.Process, p *subprocess.Process) int {
	n := 0
	for _, x := range ps {
		if x == p {
			n++
		}
	}
	return n
}
