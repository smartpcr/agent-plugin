//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestBridgeBoot1LegRow (Stage 5.4, impl.md 22.3): the row: line a DH-E-BOOT-1
// run prints is the Stage 1.2 obligation of the machine's leg -- variant
// Windows 11 on Windows, Linux on Linux, venue acceptance, leg required, the
// index's no-model evidence, this build's commit -- and names a run file of its
// own leg, so the Windows 11 and Linux legs taken at one commit keep two files
// and two Artifacts cells. The probe's passing test stands in for the scenario.
func TestBridgeBoot1LegRow(t *testing.T) {
	const id = "DH-E-BOOT-1"
	leg, ok := brgOSVariants[id][runtime.GOOS]
	if !ok {
		t.Skipf("%s has no leg on %s; its legs are Windows 11 and Linux", id, runtime.GOOS)
	}
	t.Setenv(brgVariantEnv, "")
	repo, err := brgRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	index := filepath.Join(root, filepath.FromSlash(brgIndex))
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	const entry = "built-through: DH-S-11\nstages:\n  DH-S-22:\n    - id: DH-E-BOOT-1\n      authored: DH-S-6\n      credential: none\n      evidence: no-model\n"
	if err := os.WriteFile(index, []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: bafProbe, root: root, out: &out}
	r, err := b.run(t, id, "TestPass")
	if err != nil {
		t.Fatalf("the bridged probe run: %v", err)
	}

	name := fmt.Sprintf("DH-S-22-DH-E-BOOT-1-%s-%s.txt", strings.ReplaceAll(leg, " ", "-"), r.Commit)
	want := fmt.Sprintf("| DH-E-BOOT-1 | %s | acceptance | required | no-model | %s/%s | %s | passed | evidence/runs/%s |",
		leg, runtime.GOOS, runtime.GOARCH, r.Commit, name)
	if got := strings.TrimSpace(out.String()); got != "row: "+want {
		t.Errorf("printed %q, want %q", got, "row: "+want)
	}
	text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(brgRuns), name))
	if err != nil {
		t.Fatalf("the leg's run file: %v", err)
	}
	if !strings.Contains(string(text), "\nrow: "+want+"\n") {
		t.Errorf("the run file does not carry the printed row:\n%s", text)
	}

	other := map[string]string{"Windows 11": "Linux", "Linux": "Windows 11"}[leg]
	if theirs := brgRunName(id, other, r.Commit); theirs == name || !strings.Contains(theirs, strings.ReplaceAll(other, " ", "-")) {
		t.Errorf("the %s leg at the same commit would write %s, beside this leg's %s", other, theirs, name)
	}
	if got, want := brgRunName("DH-E-PROBE-1", "chromium", "0a1b2c3"), "DH-S-22-DH-E-PROBE-1-0a1b2c3.txt"; got != want {
		t.Errorf("a browser-legged row's run file is %s, want %s", got, want)
	}
}
