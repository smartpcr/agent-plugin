//go:build e2e

package e2e

import (
	"net/netip"
	"strings"
	"testing"
)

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
