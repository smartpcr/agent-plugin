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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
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
	if len(rs) != 1 || rs[0].Host != "scratch" || rs[0].Digest != digest || rs[0].InstalledAt.IsZero() || !ssh.ValidOwner(rs[0].Owner) || rs[0].Owner == "scratch" {
		t.Fatalf("receipts %+v: want one for scratch with digest %s and this home's own owner", rs, digest)
	}

	if r := adminRun(t, "", "--home", root, "ssh", "install", "--ssh", fake, "scratch"); r.status == output.OK {
		t.Fatalf("install without --path succeeded: %+v", r)
	}

	// dsh ssh check connects pinned to the persisted receipt, reports the
	// instance this home lost on the host and acknowledges it; another home's
	// receipt under the same alias is neither reported nor removed.
	receipts := t.TempDir()
	t.Setenv("FAKE_SSH_RECEIPTS", receipts)
	lostFile := filepath.Join(receipts, rs[0].Owner+"~old.json")
	otherFile := filepath.Join(receipts, "scratch~other.json")
	if err := os.WriteFile(otherFile, []byte(`{"instance":"other","why":"lease-lapsed","clean":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lostFile, []byte(`{"instance":"old","pid":7,"why":"lease-lapsed","stopped":2,"clean":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SSH_DIGEST", digest)
	r = adminRun(t, "", "--home", root, "ssh", "check", "--ssh", fake, "--json", "scratch")
	if r.status != output.OK {
		t.Fatalf("ssh check: %+v", r)
	}
	var got sshCheck
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("ssh check output %q: %v", r.stdout, err)
	}
	if got.Receipt.Digest != digest || len(got.Lost) != 1 || got.Lost[0].Instance != "old" || got.Lost[0].Stopped != 2 {
		t.Fatalf("ssh check %+v: want the pinned receipt and the lost instance old", got)
	}
	if _, err := os.Stat(lostFile); !os.IsNotExist(err) {
		t.Fatalf("the reported receipt was not acknowledged: %v", err)
	}
	if _, err := os.Stat(otherFile); err != nil {
		t.Fatalf("another home's receipt was touched: %v", err)
	}
	// A helper replaced behind the receipt's back is refused.
	t.Setenv("FAKE_SSH_DIGEST", "d-replaced")
	if r := adminRun(t, "", "--home", root, "ssh", "check", "--ssh", fake, "scratch"); r.status != output.Denied {
		t.Fatalf("ssh check of a replaced helper: %+v, want status %d", r, output.Denied)
	}
	if r := adminRun(t, "", "--home", root, "ssh", "check", "--ssh", fake, "never-installed"); r.status != output.Unavailable {
		t.Fatalf("ssh check of a host never installed: %+v, want status %d", r, output.Unavailable)
	}
}
