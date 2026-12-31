package guarded

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// Step 50.9 is two runner batches that together run the IDs the closure gate asks
// of it; the lanes that must each have a counted row are 50.9u's, and a 50.9u
// record's file name names the batch and lane the closure reads from it.
func TestBatchesOfDHS50(t *testing.T) {
	b, u, want := Batches["50.9"], Batches["50.9u"], closure.M5GuardedBatches["50.9"]
	ids := slices.Sorted(slices.Values(slices.Concat(b.IDs, u.IDs)))
	if !slices.Equal(ids, slices.Sorted(slices.Values(want.Scenarios))) {
		t.Errorf("50.9 and 50.9u run %v, the closure gate asks for %v", ids, want.Scenarios)
	}
	if b.Step != want.Step || u.Step != want.Step || b.Name() != "50.9" || u.Name() != want.LaneBatch {
		t.Errorf("steps %s and %s, names %s and %s; want step %s and names 50.9 and %s", b.Step, u.Step, b.Name(), u.Name(), want.Step, want.LaneBatch)
	}
	var lanes []string
	for _, l := range u.Lanes {
		lanes = append(lanes, string(l))
	}
	if len(want.Lanes) != 1 || !slices.Equal(lanes, want.Lanes[u.IDs[0]]) || !u.MacOS || b.RunsOn(Windows) {
		t.Errorf("50.9u runs on %v (macOS row %v), the closure gate asks for %v", lanes, u.MacOS, want.Lanes)
	}
	root := t.TempDir()
	for name, ok := range map[string]bool{
		closure.M5RunsDir + "/DH-S-50-guarded-50.9u-windows-0123abc.txt": true,
		closure.M5RunsDir + "/DH-S-50-guarded-50.9u-wsl-0123abc.txt":     false,
		closure.M5RunsDir + "/DH-S-50-guarded-windows-0123abc.txt":       false,
		closure.M5RunsDir + "/DH-S-50-guarded-50.9u-windows-latest.txt":  false,
		closure.M5RunsDir + "/DH-S-50-guarded-50.9u-windows-0123abc.log": false,
		"artifacts/runs/DH-S-50-guarded-50.9u-windows-0123abc.txt":       false,
	} {
		if err := u.RecordName(root, filepath.Join(root, filepath.FromSlash(name)), Windows); (err == nil) != ok {
			t.Errorf("50.9u on windows writing %s: %v, want accepted=%v", name, err, ok)
		}
	}
	if err := b.RecordName(root, "any.txt", WSL); err != nil {
		t.Errorf("50.9 has no key: %v", err)
	}
	if got := b.AccountClass("DH-E-VIEW-4"); got != "opted-in vendor test account" {
		t.Errorf("DH-E-VIEW-4 runs on %q", got)
	}
	// A bare "none" is a placeholder to the evidence lint, which then refuses the row.
	if got := u.AccountClass("DH-E-ELECTRONUPDATER-2"); got != "none (keyless)" {
		t.Errorf("DH-E-ELECTRONUPDATER-2 runs on %q", got)
	}
}
