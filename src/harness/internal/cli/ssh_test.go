package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
)

// Scenario: Install receipt persisted, through the command line. `dsh ssh
// install` against the fake ssh uploads the helper and records a receipt that a
// later command, on a reopened home, lists.
func TestSSHInstallRecordsAReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the fake ssh")
	}
	fake, err := fakessh.BuildTo(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	remote := t.TempDir()
	t.Setenv("FAKE_SSH_ROOT", remote)
	build := filepath.Join(t.TempDir(), "dsh-linux-amd64")
	body := []byte("a linux helper build")
	if err := os.WriteFile(build, body, 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()

	r := adminRun(t, "", "--home", root, "ssh", "install", "--ssh", fake, "--path", "/opt/dsh/bin/dsh", "--binary", build, "scratch")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if r.status != output.OK || !strings.HasPrefix(r.stdout, "installed scratch:/opt/dsh/bin/dsh linux/amd64 sha256:"+digest+" at ") {
		t.Fatalf("ssh install: %+v", r)
	}
	if got, err := os.ReadFile(filepath.Join(remote, "opt", "dsh", "bin", "dsh")); err != nil || string(got) != string(body) {
		t.Fatalf("remote helper %q, %v", got, err)
	}

	r = adminRun(t, "", "--home", root, "ssh", "receipts", "--json")
	var rs []install.Receipt
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &rs) != nil {
		t.Fatalf("ssh receipts: %+v", r)
	}
	if len(rs) != 1 || rs[0].Host != "scratch" || rs[0].Digest != digest || rs[0].InstalledAt.IsZero() {
		t.Fatalf("receipts %+v: want one for scratch with digest %s", rs, digest)
	}

	if r := adminRun(t, "", "--home", root, "ssh", "install", "--ssh", fake, "scratch"); r.status == output.OK {
		t.Fatalf("install without --path succeeded: %+v", r)
	}
}
