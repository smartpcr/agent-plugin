//go:build e2e

package e2e

// The Stage 5.10 suite's enforced route out (testdata/egress/jail): a Linux
// user and network namespace holding only loopback, whose one way out is the
// jail's gateway outside it, which dials only the model route's allowed hosts
// and logs every dial and refusal. The recorder reaches the model through it
// (egressrecorder -gateway). A sampled TCP table can miss a connection that
// opens and closes between samples, and sees no UDP; the namespace leaves no
// such gap, because any other route out does not exist. The control step
// proves that with negative controls on this host's Linux (native, or WSL from
// Windows): a short-lived direct TCP connection, a UDP datagram and a DNS
// lookup fail inside it, though the same direct connection succeeds outside,
// and through the recorder an allowed host is reached over TLS while another
// is refused.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// s510ErrUnjailed marks a model run that did not go through the jail.
var s510ErrUnjailed = errors.New("the model run went unjailed")

// s510Denied is the host the control asks the recorder for, not an allowed one.
const s510Denied = "example.com:443"

// s510LinuxBuild builds the jail and the recorder for Linux into dir, for this
// host's Linux: native, or WSL's from Windows.
func s510LinuxBuild(dir string) (jail, rec string, err error) {
	src := filepath.Join("testdata", "egress")
	env := []string{"GOWORK=off", "GOFLAGS=", "GOOS=linux", "CGO_ENABLED=0"}
	jail, rec = filepath.Join(dir, "egressjail"), filepath.Join(dir, "egressrecorder-linux")
	if err := s510Go(filepath.Join(src, "jail"), env, "build", "-o", jail, "."); err != nil {
		return "", "", err
	}
	if err := s510Go(filepath.Join(src, "recorder"), env, "build", "-o", rec, "."); err != nil {
		return "", "", err
	}
	return jail, rec, nil
}

// s510LinuxPath is p as this host's Linux names it.
func s510LinuxPath(p string) (string, error) {
	if runtime.GOOS == "linux" {
		return filepath.Abs(p)
	}
	out, err := exec.Command("wsl.exe", "--exec", "wslpath", "-a", p).Output()
	if err != nil {
		return "", fmt.Errorf("the control runs on this host's Linux, WSL here, and wslpath failed: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// s510LinuxShell runs script under sh on this host's Linux.
func s510LinuxShell(script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	if runtime.GOOS != "linux" {
		cmd = exec.CommandContext(ctx, "wsl.exe", "--exec", "sh", "-c", script)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	// An orphan still holding the output pipe must not hang the suite.
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	return strings.ReplaceAll(out.String(), "\r\n", "\n"), err
}

// s510JailWrap is the Linux run's jail (nil elsewhere): the command that
// wraps the bridged go test, the recorder's -gateway flag, and the gateway's
// log.
func s510JailWrap(work string, allowed []string) (wrap []string, flag, gwLog string, err error) {
	if runtime.GOOS != "linux" {
		return nil, "", "", nil
	}
	jail := filepath.Join(work, "egressjail")
	if err := s510Go(filepath.Join("testdata", "egress", "jail"), []string{"GOWORK=off", "GOFLAGS="}, "build", "-o", jail, "."); err != nil {
		return nil, "", "", err
	}
	sock := fmt.Sprintf("/tmp/s510-%d-%d.sock", os.Getpid(), time.Now().UnixNano())
	gwLog = filepath.Join(work, "gateway.log")
	wrap = []string{jail, "run", "-gateway", sock, "-log", gwLog, "-allow", strings.Join(allowed, ","), "--"}
	return wrap, " -gateway " + sock, gwLog, nil
}

// s510Checks reads the probe's "check <name> ok|fail <detail>" lines.
func s510Checks(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.SplitN(strings.TrimSpace(l), " ", 4); len(f) >= 3 && f[0] == "check" {
			m[f[1]] = f[2]
		}
	}
	return m
}

// s510JudgeJail is the control's verdict: outside, the direct connection
// reaches the model host (so its failure inside is the jail's doing); inside,
// every direct route fails and the recorder's route reaches it, the other host
// refused; the gateway and recorder logs say the same.
func s510JudgeJail(outside, inside map[string]string, gw, rec []string, via string) []string {
	var p []string
	want := func(where string, m map[string]string, name, v string) {
		if m[name] != v {
			p = append(p, fmt.Sprintf("%s the jail, %s reads %q, want %q", where, name, m[name], v))
		}
	}
	want("outside", outside, "direct-tcp", "ok")
	for _, n := range []string{"direct-tcp", "direct-udp", "dns", "denied-via-proxy"} {
		want("inside", inside, n, "fail")
	}
	want("inside", inside, "via-proxy", "ok")
	if w := []string{"DIAL " + via, "REFUSED " + s510Denied}; !slices.Equal(gw, w) {
		p = append(p, fmt.Sprintf("the gateway logged %q, want %q", gw, w))
	}
	if w := []string{"CONNECT " + via, "CONNECT " + s510Denied}; !slices.Equal(rec, w) {
		p = append(p, fmt.Sprintf("the recorder logged %q, want %q", rec, w))
	}
	return p
}

func s510Lines(path string) []string {
	data, _ := os.ReadFile(path)
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// jailControls runs the jail's negative controls on this host's Linux.
func (s *s510Scenario) jailControls() error {
	if err := s.bridged(); err != nil {
		return err
	}
	var host string
	for _, h := range s510Run.allowed {
		if !strings.HasPrefix(h, "*.") {
			host = h
			break
		}
	}
	var ip netip.Addr
	for a := range s510Run.addrs {
		if a.Is4() && (!ip.IsValid() || a.Less(ip)) {
			ip = a
		}
	}
	if host == "" || !ip.IsValid() {
		return fmt.Errorf("the control needs a plain allowed host with an IPv4 address; have %v, %v", s510Run.allowed, s510Run.addrs)
	}
	dir, err := os.MkdirTemp("", "s510-jail-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	jail, rec, err := s510LinuxBuild(dir)
	if err != nil {
		return err
	}
	var lj, lr, ld string
	for _, x := range []struct {
		p   string
		out *string
	}{{jail, &lj}, {rec, &lr}, {dir, &ld}} {
		if *x.out, err = s510LinuxPath(x.p); err != nil {
			return err
		}
	}
	port, err := s510FreePort()
	if err != nil {
		return err
	}
	via, direct := host+":443", netip.AddrPortFrom(ip, 443).String()
	sock := fmt.Sprintf("/tmp/s510-ctl-%d-%d.sock", os.Getpid(), time.Now().UnixNano())
	proxy := "127.0.0.1:" + strconv.Itoa(port)
	probe := fmt.Sprintf("'%s' probe -direct %s -udp 1.1.1.1:53 -lookup %s", lj, direct, host)
	inner := fmt.Sprintf("'%s' -listen %s -log '%s/rec.log' -gateway %s & sleep 1; %s -proxy %s -via %s -denied %s; kill \\$!",
		lr, proxy, ld, sock, probe, proxy, via, s510Denied)
	// inner sits in double quotes, so the outer sh must not expand its $!;
	// the run's status is kept so a failed kill is not hidden behind rm.
	script := fmt.Sprintf("%s; echo ---; '%s' run -gateway %s -log '%s/gw.log' -allow %s -- sh -c \"%s\"; rc=$?; rm -f %s; exit $rc",
		probe, lj, sock, ld, strings.Join(s510Run.allowed, ","), inner, sock)
	out, err := s510LinuxShell(script)
	s510T.Logf("the jail's controls:\n%s", out)
	if err != nil {
		return fmt.Errorf("the jail's controls did not run on this host's Linux: %v", err)
	}
	before, after, ok := strings.Cut(out, "\n---\n")
	if !ok {
		return errors.New("the jail's controls printed no separator")
	}
	gw, rl := s510Lines(filepath.Join(dir, "gw.log")), s510Lines(filepath.Join(dir, "rec.log"))
	if p := s510JudgeJail(s510Checks(before), s510Checks(after), gw, rl, via); len(p) > 0 {
		return fmt.Errorf("the jail is not the only route out: %s", strings.Join(p, "; "))
	}
	s510T.Logf("the jail's negative controls held on this host's Linux; they prove the mechanism, not that the model run used it")
	return nil
}

// runJailed is the same-run claim: the model session itself ran inside the
// jail, and its gateway dialed only the allowed hosts. A run that went
// unjailed fails here; the controls above do not stand in for it.
func (s *s510Scenario) runJailed() error {
	if err := s.bridged(); err != nil {
		return err
	}
	if s510Run.gateway == "" {
		why := "the jail is a Linux user and network namespace"
		if runtime.GOOS == "windows" {
			out, err := exec.Command("wsl.exe", "--exec", "sh", "-c", "command -v claude && test -d ~/.claude").CombinedOutput()
			why += fmt.Sprintf(", and this host's WSL has no signed-in model-route-claude-code to run the session in it (%q: %v)", strings.TrimSpace(string(out)), err)
		}
		return fmt.Errorf("%w on %s, so its confinement is unproven: %s; the Linux scratch home with egress capture is the operator-provided dependency of this scenario", s510ErrUnjailed, runtime.GOOS, why)
	}
	lines := s510Lines(s510Run.gateway)
	if len(lines) == 0 {
		return fmt.Errorf("the run's jail gateway %s dialed nothing", s510Run.gateway)
	}
	for _, l := range lines {
		h, _, _ := strings.Cut(strings.TrimPrefix(l, "DIAL "), ":")
		if !strings.HasPrefix(l, "DIAL ") || !s510Allowed(h, s510Run.allowed) {
			return fmt.Errorf("the run's jail gateway logged %q, not a dial of %v", l, s510Run.allowed)
		}
	}
	s510T.Logf("the run went jailed: its gateway dialed only %v, %d times", s510Run.allowed, len(lines))
	return nil
}
