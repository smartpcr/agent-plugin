//go:build e2e

package e2e

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The iteration-5 false accusation: Windows keeps a dead parent's pid in its
// children, so an editor started long before the run, whose parent pid the
// run's tree later reused, looked like a child of the tree.
func TestS510GrowIgnoresOlderProcessesOfAReusedParentPid(t *testing.T) {
	born := map[uint32]uint64{100: 50, 200: 60, 23832: 10, 97340: 12, 300: 0}
	created := func(pid uint32) (uint64, bool) { v, ok := born[pid]; return v, ok && v != 0 }
	tree := map[uint32]s510Member{100: {created: 50}}
	procs := map[uint32]s510Proc{
		100:   {parent: 1, exe: "e2e.test.exe"},
		200:   {parent: 100, exe: "go.exe"},      // a real child
		23832: {parent: 200, exe: "Code.exe"},    // stale parent pid, older than 200
		97340: {parent: 23832, exe: "codex.exe"}, // its child, older still
	}
	if unread := s510Grow(tree, procs, created); len(unread) != 0 {
		t.Fatalf("unread %v", unread)
	}
	if _, in := tree[200]; !in {
		t.Fatalf("the real child 200 was not adopted: %v", tree)
	}
	for _, pid := range []uint32{23832, 97340} {
		if _, in := tree[pid]; in {
			t.Fatalf("pid %d, created before its parent pid's tree process, was adopted: %v", pid, tree)
		}
	}

	// 200 exits and its pid is reused by an unrelated, newer process: the
	// new process is not the member, and its children do not join.
	born[200] = 90
	procs[200] = s510Proc{parent: 4, exe: "go.exe"}
	procs[201] = s510Proc{parent: 200, exe: "chrome.exe"}
	born[201] = 95
	s510Grow(tree, procs, created)
	if _, in := tree[200]; in {
		t.Fatalf("the reused pid 200 kept its membership: %v", tree)
	}
	if _, in := tree[201]; in {
		t.Fatalf("a child of the reused pid 200 was adopted: %v", tree)
	}

	// A child whose creation time cannot be read is not adopted but reported.
	procs[300] = s510Proc{parent: 100, exe: "node.exe"}
	if unread := s510Grow(tree, procs, created); len(unread) != 1 || unread[0] != 300 {
		t.Fatalf("unread %v, want [300]", unread)
	}
}

func TestS510JudgeOnlyTheRecorderReachesTheAllowedHosts(t *testing.T) {
	model := netip.MustParseAddrPort("160.79.104.10:443")
	addrs := map[netip.Addr]bool{model.Addr(): true}
	hosts := []string{"api.anthropic.com"}
	rec := s510Conn{pid: 7, exe: "egressrecorder.exe", remote: model}
	for _, tc := range []struct {
		name  string
		conns []s510Conn
		want  string
	}{
		{"recorder only", []s510Conn{rec}, ""},
		{"nothing seen", nil, "saw no connection of the recorder"},
		{"direct claude", []s510Conn{rec, {pid: 9, exe: "node.exe", remote: model}}, "node.exe (pid 9) connected to 160.79.104.10:443 directly"},
		{"recorder elsewhere", []s510Conn{rec, {pid: 7, exe: "egressrecorder.exe", remote: netip.MustParseAddrPort("142.250.1.1:443")}}, "an address of none of"},
	} {
		got := strings.Join(s510Judge(tc.conns, "EgressRecorder", hosts, addrs), "; ")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: problems %q, want %q", tc.name, got, tc.want)
		}
	}
	// A wildcard host names no address, so only the process is judged.
	if p := s510Judge([]s510Conn{{exe: "egressrecorder", remote: netip.MustParseAddrPort("1.2.3.4:443")}}, "egressrecorder", []string{"*.anthropic.com"}, nil); len(p) != 0 {
		t.Errorf("wildcard: %v", p)
	}
}

func TestS510RecorderNameIsTheCommandsImage(t *testing.T) {
	for cmd, want := range map[string]string{
		`"C:\a b\egressrecorder.exe" -listen 127.0.0.1:1`: "egressrecorder.exe",
		`/usr/bin/mitmdump -p 8080`:                       "mitmdump",
	} {
		if got := s510RecorderName(cmd); got != want {
			t.Errorf("%q: %q, want %q", cmd, got, want)
		}
	}
}

func TestS510JudgeJailNeedsEveryControl(t *testing.T) {
	via := "api.anthropic.com:443"
	out := s510Checks("check direct-tcp ok 1.2.3.4:443\n")
	in := s510Checks("check direct-tcp fail unreachable\ncheck direct-udp fail x\ncheck dns fail x\ncheck via-proxy ok TLS with api.anthropic.com\ncheck denied-via-proxy fail 502\n")
	gw := []string{"DIAL " + via, "REFUSED " + s510Denied}
	rec := []string{"CONNECT " + via, "CONNECT " + s510Denied}
	if p := s510JudgeJail(out, in, gw, rec, via); len(p) != 0 {
		t.Fatalf("a sound jail: %v", p)
	}
	leaky := s510Checks("check direct-tcp ok 1.2.3.4:443\ncheck direct-udp fail x\ncheck dns fail x\ncheck via-proxy ok\ncheck denied-via-proxy fail 502\n")
	for name, p := range map[string][]string{
		"a direct connection inside":    s510JudgeJail(out, leaky, gw, rec, via),
		"no network outside":            s510JudgeJail(s510Checks("check direct-tcp fail x\n"), in, gw, rec, via),
		"the gateway let it through":    s510JudgeJail(out, in, []string{"DIAL " + via, "DIAL " + s510Denied}, rec, via),
		"the recorder missed a CONNECT": s510JudgeJail(out, in, gw, rec[:1], via),
	} {
		if len(p) != 1 {
			t.Errorf("%s: problems %v, want one", name, p)
		}
	}
}

func TestS510HeldRowReadsPassedOnlyOnTheSuitesVerdict(t *testing.T) {
	dir := t.TempDir()
	var out strings.Builder
	b := &brgBridge{out: &out, hold: true}
	r := &brgRun{ID: s510Row, Test: s510Test, Variant: "chromium", Bridged: "passed", Result: brgPending,
		File: filepath.Join(dir, "run.txt"), head: "DH-S-22\n", body: "evidence:\n", exit: "0"}
	read := func() string { b, _ := os.ReadFile(r.File); return string(b) }
	if err := b.record(t, r, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(), "passed") || out.Len() != 0 {
		t.Fatalf("a held run was recorded or printed before the verdict: %q / %q", read(), out.String())
	}
	for _, tc := range []struct {
		bridged, verdict, want string
	}{
		{"passed", s510Verdict(1, "the model run itself went through the jail: x", true), "result: not run (Stage 5.10 confinement unproven: the model run itself went through the jail: x)"},
		{"passed", s510Verdict(1, "every asset URL is loopback: y", false), "result: failed (Stage 5.10 assertion: every asset URL is loopback: y)"},
		{"failed", s510Verdict(0, "", false), "result: failed\n"},
		{"passed", s510Verdict(0, "", false), "result: passed\n"},
	} {
		out.Reset()
		r.Bridged = tc.bridged
		if err := b.finalize(t, r, tc.verdict); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(read(), tc.want) || !strings.HasPrefix(out.String(), "row: ") || !strings.Contains(out.String(), "| "+r.Result+" |") {
			t.Fatalf("finalize(%s, %q): file %q, row %q; want %q", tc.bridged, tc.verdict, read(), out.String(), tc.want)
		}
	}
}
