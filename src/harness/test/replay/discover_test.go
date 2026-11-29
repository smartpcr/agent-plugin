//go:build replay

package replay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
)

// driverRootEnv names the testdata root TestDriverProbe runs each over; unset,
// the probe is skipped.
const driverRootEnv = "DSH_REPLAY_DRIVER_ROOT"

// discoverRoot writes a testdata root holding one of each kind of directory
// and returns it with the seed's path.
func discoverRoot(t *testing.T) (root, seedDir string) {
	t.Helper()
	root = t.TempDir()
	if err := fixture.CopyTree("testdata/unregistered-tool", filepath.Join(root, "recorded")); err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("toolchain-1/scenario.json", `{"profile":"headless","input":"hi","recording":"live","route":"claude-code","model":"m"}`)
	write("toolchain-1/workspace/README.md", "seed\n")
	write("layered/layer.yml", "- insert: []\n")
	write("layered/scenario.json", `{"profile":"headless","input":"hi","recording":"authored","route":"replay","model":"replay"}`)
	write("broken/scenario.json", `{"profile":"headless","input":"hi","recording":"authored","route":"replay","model":"replay"}`)
	write("broken/workspace/README.md", "broken\n")
	return root, filepath.Join(root, "toolchain-1")
}

func TestClassifyNamesEachKind(t *testing.T) {
	root, _ := discoverRoot(t)
	for name, want := range map[string]kind{"recorded": recorded, "toolchain-1": seed, "layered": layered} {
		got, err := classify(filepath.Join(root, name))
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}
	if k, err := classify(filepath.Join(root, "broken")); err == nil {
		t.Errorf("broken: got %q, want an error", k)
	}
}

// TestDriverProbe is the child TestSeedIsSkippedNeverPassed runs: each over
// the root in driverRootEnv with a stub play that prints the dir it reached and
// writes an oracle into it, as writeOracle would under DSH_REPLAY_REFRESH=1.
func TestDriverProbe(t *testing.T) {
	root := os.Getenv(driverRootEnv)
	if root == "" {
		t.Skip(driverRootEnv + " unset")
	}
	each(t, discoverIn(t, root), func(t *testing.T, dir string) {
		t.Logf("played %s", filepath.Base(dir))
		if os.Getenv(RefreshEnv) == "1" {
			if err := os.WriteFile(filepath.Join(dir, "log.expected.jsonl"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestSeedIsSkippedNeverPassed(t *testing.T) {
	root, seedDir := discoverRoot(t)
	before, err := fixture.Tree(seedDir)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run", "^TestDriverProbe$", "-test.v")
	cmd.Env = append(os.Environ(), driverRootEnv+"="+root, RefreshEnv+"=1")
	out, _ := cmd.CombinedOutput()
	text := string(out)
	for _, want := range []string{
		"--- PASS: TestDriverProbe/recorded",
		"--- SKIP: TestDriverProbe/toolchain-1",
		"toolchain-1 skipped (unrecorded live seed)",
		"--- SKIP: TestDriverProbe/layered",
		"layered skipped (own layer.yml; driven by its stage test)",
		"--- FAIL: TestDriverProbe/broken",
		"played recorded",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the probe's output lacks %q:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "played "); n != 1 {
		t.Errorf("play reached %d dirs, want only the recorded one:\n%s", n, text)
	}
	after, err := fixture.Tree(seedDir)
	if err != nil {
		t.Fatal(err)
	}
	if !sameKeys(before, after) {
		t.Errorf("the seed's files changed: %v, then %v", keys(before), keys(after))
	}
	for name, b := range before {
		if !bytes.Equal(b, after[name]) {
			t.Errorf("the seed's %s changed", name)
		}
	}
}
