//go:build scenario

package scenarios

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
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

// sandbox6Payload is the size of the remote write the scenario cuts: within
// what one tool call and one remote write carry (base64 in a 1 MiB message),
// so the write is admitted and on the wire when the cut lands.
const sandbox6Payload = 700_000

// sandbox6CutAt is how many bytes of what dsh sends the first ssh child are
// forwarded before it is killed: past the hello and the write's root checks
// (a few KiB), well inside the write's message (about 930 KiB), so the cut
// always lands mid-transfer.
const sandbox6CutAt = 256 << 10

// sandbox6KilledWrite is DH-E-SANDBOX-6's killed write. A headless dsh, with
// fs.ssh mounted on the helper at helper over a workspace and a lock directory
// in scratch (config.locks: the account's default lock directory is left
// alone), runs one scripted turn of two writes: a 700,000-byte file, during
// which the first ssh child the host started is killed after it forwarded
// sandbox6CutAt bytes (sandbox6Cutter), then a small one. The first must be
// ssh/outcome-unknown and run once; the second must land over a new
// connection with a fresh helper instance; the large file must be absent or
// whole; and the killed instance (read from its own hello) must have left a
// clean cleanup receipt: reported to the next connection's hello, or still on
// the host when the cleanup finished after that hello.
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
	dir := s.TempDir()
	cutter := sandbox6Cutter(t, dir)

	big, after := ws+"/big.txt", ws+"/after.txt"
	r := newFS3Replay("sandbox6")
	r.turn(
		scriptedCall{Name: "write", Tag: "big", Args: map[string]any{"file_path": big, "content": strings.Repeat("0123456789abcde\n", sandbox6Payload/16)}},
		scriptedCall{Name: "write", Tag: "after", Args: map[string]any{"file_path": after, "content": "after the cut\n"}},
	)
	layer := writeLayer(t, expand(layerT, map[string]string{"scenario": filepath.ToSlash(r.write(t)), "route": route, "model": model,
		"host": alias, "program": cutter, "workspace": ws, "locks": locks}))

	res := dshIn(t, s, 10*time.Minute, []string{"DSH_HOME=" + s.Home}, "--home", s.Home, "--layer", layer, "headless", "--json", "Run the scripted calls.")
	if res.code != 0 {
		t.Fatalf("the headless run exited %d:\n%s%s", res.code, res.stdout, res.stderr)
	}
	how, err := os.ReadFile(filepath.Join(dir, "cut"))
	if err != nil {
		t.Fatalf("the first ssh child was not cut: %v", err)
	}
	t.Logf("evidence: %s", strings.TrimSpace(string(how)))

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

	sandbox6Receipt(t, alias, path.Join(path.Dir(helper), "receipts"), dir)
}

// sandbox6Cutter writes, in dir, the ssh program the scenario's fs.ssh runs.
// Every child copies what the host receives to dir/out.<n>, so the helpers'
// hellos (their instance and the lost receipts reported) can be read back.
// The first child gets exactly sandbox6CutAt bytes of what dsh sends, is then
// killed with SIGKILL, and records that in dir/cut; dsh sees the transport end
// mid-write. The others run ssh as they are.
func sandbox6Cutter(t *testing.T, dir string) string {
	t.Helper()
	cutter := filepath.Join(dir, "ssh-cut")
	writeFile(t, cutter, []byte(`#!/bin/bash
set -o pipefail
d=`+strconv.Quote(dir)+`
if mkdir "$d/first" 2>/dev/null; then
	mkfifo "$d/in" "$d/o"
	tee "$d/out.1" < "$d/o" &
	tee_pid=$!
	ssh -o BatchMode=yes "$@" < "$d/in" > "$d/o" &
	pid=$!
	head -c `+strconv.Itoa(sandbox6CutAt)+` > "$d/in"
	kill -9 "$pid"
	echo "killed ssh pid $pid after it was handed `+strconv.Itoa(sandbox6CutAt)+` bytes" > "$d/cut"
	wait "$tee_pid"
	exit 255
fi
n=$(ls "$d" | grep -c '^out\.')
ssh -o BatchMode=yes "$@" | tee "$d/out.$((n + 1))"
`))
	if err := os.Chmod(cutter, 0o700); err != nil {
		t.Fatal(err)
	}
	return cutter
}

var (
	helloInstance = regexp.MustCompile(`"instance":"([^"]+)"`)
	helloLost     = regexp.MustCompile(`"lost":(\[[^\]]*\])`)
)

// sandbox6Receipt correlates the killed helper with its cleanup receipt. The
// killed instance is the first in out.1 (its hello); a later child's hello
// must name a different instance, and either report the killed one's receipt
// as lost (it is then acknowledged and removed) or, when that cleanup ended
// after the hello, leave it in receipts. The receipt must say the channel
// ended, that the cleanup was clean, and that no program was running.
func sandbox6Receipt(t *testing.T, alias, receipts, dir string) {
	t.Helper()
	first, _ := os.ReadFile(filepath.Join(dir, "out.1"))
	m := helloInstance.FindSubmatch(first)
	if m == nil {
		t.Fatalf("no hello in what the killed ssh child carried (%d bytes)", len(first))
	}
	killed := string(m[1])
	type receipt struct {
		Instance string `json:"instance"`
		Why      string `json:"why"`
		Stopped  int    `json:"stopped"`
		Clean    bool   `json:"clean"`
	}
	var found *receipt
	fresh := ""
	for n := 2; ; n++ {
		data, err := os.ReadFile(filepath.Join(dir, "out."+strconv.Itoa(n)))
		if err != nil {
			break
		}
		if m := helloInstance.FindSubmatch(data); m != nil && fresh == "" {
			fresh = string(m[1])
		}
		for _, l := range helloLost.FindAllSubmatch(data, -1) {
			var lost []receipt
			if json.Unmarshal(l[1], &lost) != nil {
				continue
			}
			for i := range lost {
				if lost[i].Instance == killed {
					found = &lost[i]
					t.Logf("evidence: the killed instance %s was reported lost to the hello of child %d", killed, n)
				}
			}
		}
	}
	if fresh == "" || fresh == killed {
		t.Fatalf("the write after the cut answered as instance %q, want a fresh instance (killed %s)", fresh, killed)
	}
	for deadline := time.Now().Add(time.Minute); found == nil; time.Sleep(2 * time.Second) {
		out, _ := shell(t, "ssh -o BatchMode=yes "+alias+" 'grep -l \"\\\"instance\\\":\\\""+killed+"\\\"\" \""+receipts+"\"/* 2>/dev/null | head -1 | xargs -r cat'")
		var r receipt
		if json.Unmarshal([]byte(strings.TrimSpace(out)), &r) == nil && r.Instance == killed {
			found = &r
			t.Logf("evidence: the killed instance's receipt is still on the host: %s", strings.TrimSpace(out))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no cleanup receipt of the killed instance %s: not reported to a later hello, not under %s", killed, receipts)
		}
	}
	if found.Why != "channel-ended" || !found.Clean || found.Stopped != 0 {
		t.Errorf("the killed instance's receipt %+v, want why channel-ended, clean, nothing stopped", *found)
	}
	t.Logf("evidence: killed instance %s, receipt %+v; the next write answered as %s", killed, *found, fresh)
}
