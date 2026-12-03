//go:build scenario

package scenarios

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// sshCheckOutput is the part of `dsh ssh check --json` the scenario reads; a
// scenario imports no internal package.
type sshCheckOutput struct {
	Receipt struct {
		Host   string `json:"host"`
		Digest string `json:"digest"`
	} `json:"receipt"`
	Instance string `json:"instance"`
	Protocol int    `json:"protocol"`
}

// remoteScratch makes, with mktemp -d, a directory of the remote home that only
// this run owns (".dsh-scenario-<label>.XXXXXXXX", mode 0700) and returns its
// path. Cleanup lists it as evidence, then removes that directory and nothing
// else: a rerun or a concurrent run gets a directory of its own, and anything
// already in the home is left as it was.
func remoteScratch(t *testing.T, s *scenario.S, alias, label string) string {
	t.Helper()
	out, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'mktemp -d \"$HOME/.dsh-scenario-"+label+".XXXXXXXX\"'")
	dir := strings.TrimSpace(out)
	if err != nil || !strings.HasPrefix(dir, "/") || !strings.Contains(dir, "/.dsh-scenario-"+label+".") || strings.ContainsAny(dir, "'\n") {
		t.Fatalf("make the run's remote directory: %q, %v", out, err)
	}
	s.Cleanup(func() {
		list, _ := shell(t, "ssh -o BatchMode=yes "+alias+" 'find \""+dir+"\" -print'")
		t.Logf("evidence: the run's remote directory before removal:\n%s", list)
		out, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'rm -rf -- \""+dir+"\"'")
		if err != nil {
			t.Errorf("remove the run's remote directory %s: %s %v", dir, out, err)
		}
	})
	return dir
}

// TestRemoteWorldRefusesAnUntrustedHostOrHelper is the DH-E-SANDBOX-6 scenario
// (docs/harness/areas/sandbox.md; DH-D-SANDBOX-8; batch 28.3 of DH-S-28) on the
// E3 scratch account DSH_SSH_HOST_ALIAS names, through the operator's OpenSSH.
//
// Given the built dsh installed as the helper under a directory of the remote
// home this run made (remoteScratch) and checked once (`dsh ssh check`),
// When the host key is unknown (an empty known_hosts) and then mismatched (a
// known_hosts naming another key), each under StrictHostKeyChecking=yes,
// Then each check fails, no helper instance answers, and the installed helper is
// unchanged;
// When the remote helper is replaced by other bytes,
// Then the check fails "ssh/helper-mismatch"; and a reinstall checks again.
// Cleanup: the run's directory, which also holds the helper's cleanup receipts
// (ssh.ReceiptsDir), is removed; the runner lists the remote home before and
// after (batch 28.3).
//
// Not yet reachable, so the scenario fails after the steps above: a connection
// killed during a remote write ("outcome unknown", lease reacquired, receipt
// present) needs the remote mutation providers of DH-S-28.2.
//
//dsh:scenario DH-E-SANDBOX-6
func TestRemoteWorldRefusesAnUntrustedHostOrHelper(t *testing.T) {
	scenario.Run(t, "DH-E-SANDBOX-6", scenario.Needs{
		Bin: true, Deadline: 20 * time.Minute, OS: []string{"linux"},
		Env: []string{"DSH_SSH_HOST_ALIAS"}, Programs: []string{"ssh", "ssh-keygen"},
	}, func(s *scenario.S) {
		alias := need(t, "DSH_SSH_HOST_ALIAS", "the ssh alias of the E3 scratch account")
		helper := remoteScratch(t, s, alias, "sandbox-6") + "/bin/dsh"
		bin := os.Getenv("DSH_BIN")
		install := func() {
			if r := dshIn(t, s, 5*time.Minute, nil, "ssh", "install", "--path", helper, "--binary", bin, alias); r.code != 0 {
				t.Fatalf("dsh ssh install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
			}
		}
		check := func(program string) dshRun {
			args := []string{"ssh", "check", "--json", alias}
			if program != "" {
				args = []string{"ssh", "check", "--json", "--ssh", program, alias}
			}
			return dshIn(t, s, 2*time.Minute, nil, args...)
		}
		install()
		first := check("")
		var ok sshCheckOutput
		if first.code != 0 || json.Unmarshal([]byte(first.stdout), &ok) != nil || ok.Instance == "" || ok.Receipt.Digest == "" {
			t.Fatalf("dsh ssh check after install: exit %d\n%s%s", first.code, first.stdout, first.stderr)
		}
		t.Logf("evidence: installed helper %s digest %s answered as instance %s", helper, ok.Receipt.Digest, ok.Instance)

		// A wrapper pins the host key under its own alias and a known_hosts of
		// the scenario's, so the operator's own known_hosts is never touched.
		dir := s.TempDir()
		known := filepath.Join(dir, "known_hosts")
		wrapper := filepath.Join(dir, "ssh")
		writeFile(t, wrapper, []byte("#!/bin/sh\nexec ssh -o StrictHostKeyChecking=yes -o HostKeyAlias=dsh-scenario-sandbox-6 -o UserKnownHostsFile="+known+" -o GlobalKnownHostsFile=/dev/null \"$@\"\n"))
		if err := os.Chmod(wrapper, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := shell(t, "ssh-keygen -q -t ed25519 -N '' -f "+filepath.Join(dir, "other")); err != nil {
			t.Fatal(err)
		}
		other, err := os.ReadFile(filepath.Join(dir, "other.pub"))
		if err != nil {
			t.Fatal(err)
		}
		for name, hosts := range map[string]string{"unknown": "", "mismatched": "dsh-scenario-sandbox-6 " + string(other)} {
			writeFile(t, known, []byte(hosts))
			r := check(wrapper)
			if r.code == 0 || !strings.Contains(strings.ToLower(r.stderr+r.stdout), "host key") {
				t.Fatalf("check with a %s host key: exit %d, want a host-key failure\n%s%s", name, r.code, r.stdout, r.stderr)
			}
			t.Logf("evidence: %s host key refused: exit %d: %s", name, r.code, strings.TrimSpace(r.stderr))
		}

		if _, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'printf \"\\n# replaced\\n\" >> \""+helper+"\"'"); err != nil {
			t.Fatal(err)
		}
		if r := check(""); r.code == 0 || !strings.Contains(r.stderr+r.stdout, "ssh/helper-mismatch") {
			t.Fatalf("check of a replaced helper: exit %d, want ssh/helper-mismatch\n%s%s", r.code, r.stdout, r.stderr)
		} else {
			t.Logf("evidence: replaced helper refused: %s", strings.TrimSpace(r.stderr))
		}
		install()
		if r := check(""); r.code != 0 {
			t.Fatalf("check after reinstall: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		t.Logf("evidence: reinstalled helper checks again")

		t.Errorf("DH-E-SANDBOX-6 is incomplete: the killed remote write (outcome unknown, lease reacquired, receipt present) waits for the remote mutation providers of DH-S-28.2")
	})
}
