//go:build testhook && e2e

package scenariodriver

import (
	"os/exec"
	"testing"
)

func startIn(t *testing.T, dir, arg0 string) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", "sleep 30; :", arg0)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

func TestTools4HostPidsFindsOnlyTheLoopInItsCwd(t *testing.T) {
	cwd, other := t.TempDir(), t.TempDir()
	loop := startIn(t, cwd, "tools4-loop")
	elsewhere := startIn(t, other, "tools4-loop")
	bystander := startIn(t, cwd, "bystander")
	found := map[int]string{}
	tools4HostPids(cwd, found)
	if _, ok := found[loop]; !ok || len(found) != 1 {
		t.Fatalf("found %v, want only the loop %d (not %d in another cwd, nor bystander %d)", found, loop, elsewhere, bystander)
	}
}
