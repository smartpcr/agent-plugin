//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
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
// When dsh, with fs.ssh mounted on that helper (sandbox6KilledWrite), writes a
// large remote file and its ssh child is killed mid-transfer,
// Then the write reports ssh/outcome-unknown and is not retried, the next write
// of the same turn reconnects (a new lease) and lands, the large file is absent
// or whole (never torn), and the killed instance's cleanup receipt is on the
// remote host.
//
//dsh:scenario DH-E-SANDBOX-6
func TestRemoteWorldRefusesAnUntrustedHostOrHelper(t *testing.T) {
	scenario.Run(t, "DH-E-SANDBOX-6", scenario.Needs{
		Bin: true, Deadline: 20 * time.Minute, OS: []string{"linux"},
		Env: []string{"DSH_SSH_HOST_ALIAS"}, Programs: []string{"ssh", "ssh-keygen"},
	}, func(s *scenario.S) {
		alias := need(t, "DSH_SSH_HOST_ALIAS", "the ssh alias of the E3 scratch account")
		scratch := remoteScratch(t, s, alias, "sandbox-6")
		helper := scratch + "/bin/dsh"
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

		sandbox6KilledWrite(t, s, alias, scratch, helper)
	})
}

// sandbox6Payload is the size of the remote write the scenario cuts: large
// enough that the ssh child is killed while it still carries the content.
const sandbox6Payload = 16 << 20

// sandbox6KilledWrite is DH-E-SANDBOX-6's killed write. A headless dsh, with
// fs.ssh mounted on the helper at helper over a workspace and a lock directory
// in scratch (config.locks: the account's default lock directory is left
// alone), runs one scripted turn of two writes: a 16 MiB file, during which
// the first ssh child the host started is killed (sandbox6Cut), then a small
// one. The first must be ssh/outcome-unknown and run once; the second must
// land over a new connection; the large file must be absent or whole; and the
// receipts directory beside the helper must hold the killed instance's
// cleanup receipt.
//
// Inputs: DSH_SCENARIO_SANDBOX6_LAYER a layer template over {scenario},
// {route}, {model}, {host}, {program}, {workspace} and {locks} inserting
// llm.replay with config scenario {scenario}, route {route} and model {model},
// mounting fs.ssh with config host {host}, program {program}, workspace
// {workspace} and locks {locks}, enabling write and running the session
// danger-full-access (this leg is about the lost connection; the confinement
// of remote writes is covered by the provider tests of DH-S-28.2);
// DSH_SCENARIO_SANDBOX6_ROUTE and DSH_SCENARIO_SANDBOX6_MODEL the route and
// model.
func sandbox6KilledWrite(t *testing.T, s *scenario.S, alias, scratch, helper string) {
	t.Helper()
	layerT := need(t, "DSH_SCENARIO_SANDBOX6_LAYER", "a layer inserting llm.replay and fs.ssh over {scenario}, {route}, {model}, {host}, {program}, {workspace} and {locks}")
	route := need(t, "DSH_SCENARIO_SANDBOX6_ROUTE", "the route the replay registers")
	model := need(t, "DSH_SCENARIO_SANDBOX6_MODEL", "a model of that route")
	ws, locks := scratch+"/ws", scratch+"/locks"
	if out, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'mkdir -p \""+ws+"\" \""+locks+"\"'"); err != nil {
		t.Fatalf("make the remote workspace: %s %v", out, err)
	}
	// Every ssh child the host starts appends its pid first, so the first one
	// can be cut.
	dir := s.TempDir()
	pids, cutter := filepath.Join(dir, "pids"), filepath.Join(dir, "ssh-cut")
	writeFile(t, cutter, []byte("#!/bin/sh\necho $$ >> "+pids+"\nexec ssh -o BatchMode=yes \"$@\"\n"))
	if err := os.Chmod(cutter, 0o700); err != nil {
		t.Fatal(err)
	}

	big, after := ws+"/big.txt", ws+"/after.txt"
	r := newFS3Replay("sandbox6")
	r.turn(
		scriptedCall{Name: "write", Tag: "big", Args: map[string]any{"file_path": big, "content": strings.Repeat("0123456789abcde\n", sandbox6Payload/16)}},
		scriptedCall{Name: "write", Tag: "after", Args: map[string]any{"file_path": after, "content": "after the cut\n"}},
	)
	layer := writeLayer(t, expand(layerT, map[string]string{"scenario": filepath.ToSlash(r.write(t)), "route": route, "model": model,
		"host": alias, "program": cutter, "workspace": ws, "locks": locks}))

	cut, done := make(chan string, 1), make(chan struct{})
	go func() { cut <- sandbox6Cut(pids, done) }()
	res := dshIn(t, s, 10*time.Minute, []string{"DSH_HOME=" + s.Home}, "--home", s.Home, "--layer", layer, "headless", "--json", "Run the scripted calls.")
	close(done)
	how := <-cut
	if res.code != 0 {
		t.Fatalf("the headless run exited %d:\n%s%s", res.code, res.stdout, res.stderr)
	}
	if !strings.HasPrefix(how, "killed") {
		t.Fatalf("the ssh child was not cut during the write: %s", how)
	}
	t.Logf("evidence: %s", how)

	seen := map[string]bool{}
	for _, o := range toolOutcomes(t, storedHistory(t, s, s.Home, runResultLine(t, res.stdout).Session)) {
		c, ok := r.call(o.ID)
		if !ok {
			t.Errorf("an unscripted call %s ran", o.ID)
			continue
		}
		seen[c.Tag] = true
		switch {
		case c.Tag == "big" && (!o.IsError || !strings.Contains(string(o.Raw), "outcome-unknown")):
			t.Errorf("the cut write's result is not outcome unknown: %s", o.Raw)
		case c.Tag == "big" && o.calls != 1:
			t.Errorf("the cut write ran %d times, want once (never retried)", o.calls)
		case c.Tag == "after" && o.IsError:
			t.Errorf("the write after the cut failed; the connection was not reacquired: %s", o.Raw)
		}
		t.Logf("evidence: %s %s: error %t: %.300s", c.Tag, o.ID, o.IsError, o.Raw)
	}
	if !seen["big"] || !seen["after"] {
		t.Fatalf("the turn ran %v, want both scripted writes", seen)
	}

	out, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'cat \""+after+"\"; echo; wc -c < \""+big+"\" 2>/dev/null || echo absent'")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || len(lines) < 2 || lines[0] != "after the cut" {
		t.Fatalf("the remote files after the cut: %q, %v", out, err)
	}
	if size := strings.TrimSpace(lines[len(lines)-1]); size != "absent" && size != strconv.Itoa(sandbox6Payload) {
		t.Errorf("the cut file is torn: %s bytes, want absent or %d", size, sandbox6Payload)
	}
	t.Logf("evidence: after the cut, %s holds %q and %s is %s", after, lines[0], big, lines[len(lines)-1])

	receipts := path.Join(path.Dir(helper), "receipts")
	out, err = shell(t, "ssh -o BatchMode=yes "+alias+" 'ls -A \""+receipts+"\" && cat \""+receipts+"\"/*'")
	if err != nil || strings.TrimSpace(out) == "" {
		t.Fatalf("no cleanup receipt under %s after the cut: %q, %v", receipts, out, err)
	}
	t.Logf("evidence: cleanup receipts under %s:\n%s", receipts, out)
}

// sandbox6Cut waits for the first ssh child's pid in pids, then watches what it
// reads (/proc/<pid>/io rchar: the bytes dsh hands it) and kills it once 4 MiB
// more than at the start have passed, mid-way through the scenario's 16 MiB
// write. It says what it did; it gives up when done is closed.
func sandbox6Cut(pids string, done <-chan struct{}) string {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	pid, base := "", int64(-1)
	for {
		select {
		case <-done:
			return fmt.Sprintf("not cut: pid %q, rchar base %d", pid, base)
		case <-tick.C:
		}
		if pid == "" {
			data, _ := os.ReadFile(pids)
			if first, _, ok := strings.Cut(string(data), "\n"); ok {
				pid = strings.TrimSpace(first)
			}
			continue
		}
		io, err := os.ReadFile("/proc/" + pid + "/io")
		if err != nil {
			return fmt.Sprintf("not cut: ssh pid %s ended first: %v", pid, err)
		}
		var read int64 = -1
		for _, line := range strings.Split(string(io), "\n") {
			if v, ok := strings.CutPrefix(line, "rchar: "); ok {
				read, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			}
		}
		switch {
		case read < 0:
			return "not cut: /proc/" + pid + "/io has no rchar"
		case base < 0:
			base = read
		case read-base > 4<<20:
			if err := exec.Command("kill", "-9", pid).Run(); err != nil {
				return fmt.Sprintf("not cut: kill -9 %s: %v", pid, err)
			}
			return fmt.Sprintf("killed ssh pid %s after it read %d bytes of the write", pid, read-base)
		}
	}
}
