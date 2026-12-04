//go:build e2e

package e2e

// DH-E-UTIL-1's independent observer of outbound connections. The proxy log and
// the origin's counters see only what reached them; a connection that bypassed
// both would go unseen. So the Linux backend repeats the proxied dsh run inside
// a fresh user and network namespace (unshare -rn) whose only devices are
// loopback, where the proxy and its origin listen, and a dummy device d0 that
// carries the default IPv4 and IPv6 routes. Every packet of a connection to any
// non-loopback address, and of any DNS lookup, leaves through d0 (where it is
// dropped) and is counted in d0's tx packets in /proc/net/dev, whatever process
// or library sent it. The run must leave that counter unchanged; a calibration
// dial first proves the counter sees a direct connection.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tjNetnsDevice is the dummy device carrying the namespace's default routes.
const tjNetnsDevice = "d0"

// tjNetnsScript runs in the Linux backend's shell with $1 the directory of the
// Linux s73.test and dsh: it copies both to a local temporary directory (dsh
// refuses a home on a network filesystem), builds the namespace and runs
// TestS73NetnsEgressHelper in it.
const tjNetnsScript = `set -eu
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
cp "$1/s73.test" "$1/dsh" "$t/"
chmod +x "$t/s73.test" "$t/dsh"
cd "$t"
set +e
unshare -rn sh -c '
set -eu
ip link set lo up
ip link add ` + tjNetnsDevice + ` type dummy
ip link set ` + tjNetnsDevice + ` up
ip addr add 10.99.0.1/24 dev ` + tjNetnsDevice + `
ip route add default via 10.99.0.2
ip -6 addr add fd99::1/64 dev ` + tjNetnsDevice + ` nodad
ip -6 route add default via fd99::2 dev ` + tjNetnsDevice + `
TMPDIR="$1" DSH_S73_NETNS=` + tjNetnsDevice + ` DSH_S73_DSH="$1/dsh" "$1/s73.test" -test.run "^TestS73NetnsEgressHelper$" -test.v -test.timeout 6m
' s73-netns "$t"
`

// netnsEgress builds the Linux s73.test and dsh, runs the proxied dsh run in
// the namespace on the Linux backend and checks the helper passed with no
// packet through d0.
func (w *tjWorld) netnsEgress() error {
	var shell []string
	switch runtime.GOOS {
	case "windows":
		shell = append([]string{"wsl.exe"}, tjWSLArgs("--exec", "bash", "-c")...)
	case "linux":
		shell = []string{"bash", "-c"}
	default:
		return fmt.Errorf("the namespace observer needs a Linux backend; %s has none", runtime.GOOS)
	}
	harness, err := tjHarnessDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(w.tmp, "netns")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	env := append(psGoEnv(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0", "GOWORK=off")
	for _, b := range []struct {
		dir, out string
		args     []string
	}{
		{".", "s73.test", []string{"test", "-c", "-tags", "e2e", "-o", filepath.Join(dir, "s73.test"), "."}},
		{harness, "dsh", []string{"build", "-o", filepath.Join(dir, "dsh"), "./cmd/dsh"}},
	} {
		c := exec.CommandContext(ctx, "go", b.args...)
		c.Dir, c.Env = b.dir, env
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("building the Linux %s: %v\n%s", b.out, err, out)
		}
	}
	src := dir
	if runtime.GOOS == "windows" {
		src = psWSLPath(dir)
	}
	cmd := exec.CommandContext(ctx, shell[0], append(shell[1:], tjNetnsScript, "s73-netns", src)...)
	raw, err := cmd.CombinedOutput()
	out := strings.ReplaceAll(string(raw), "\r\n", "\n")
	psLogf("namespace observer run:\n%s", out)
	if err != nil || !strings.Contains(out, "--- PASS: TestS73NetnsEgressHelper ") || !strings.Contains(out, "S73-NETNS "+tjNetnsDevice+" dsh-run-tx=0 ") {
		return fmt.Errorf("in a network namespace whose only route out is the counted device %s, the proxied dsh run did not pass with no packet out (%v):\n%s", tjNetnsDevice, err, out)
	}
	return nil
}

// tjTxPackets is dev's tx packet count in this network namespace.
func tjTxPackets(dev string) (uint64, error) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, stats, ok := strings.Cut(sc.Text(), ":")
		if !ok || strings.TrimSpace(name) != dev {
			continue
		}
		// receive: bytes packets errs drop fifo frame compressed multicast; transmit: bytes packets ...
		f := strings.Fields(stats)
		if len(f) < 10 {
			return 0, fmt.Errorf("/proc/net/dev line for %s: %q", dev, sc.Text())
		}
		return strconv.ParseUint(f[9], 10, 64)
	}
	return 0, fmt.Errorf("no device %s in /proc/net/dev", dev)
}

// tjTxSettled waits until dev's tx count holds still for a second (the
// kernel's own IPv6 link-up reports), at most 15 seconds, and returns it.
func tjTxSettled(dev string) (uint64, error) {
	last, err := tjTxPackets(dev)
	for end := time.Now().Add(15 * time.Second); err == nil && time.Now().Before(end); {
		time.Sleep(time.Second)
		var n uint64
		if n, err = tjTxPackets(dev); err == nil && n == last {
			return n, nil
		}
		last = n
	}
	if err == nil {
		err = fmt.Errorf("%s kept sending for 15s before the run", dev)
	}
	return 0, err
}

// TestS73NetnsEgressHelper is the namespace side of netnsEgress; the UTIL-1
// scenario runs it in its namespace (DSH_S73_NETNS names the counted device).
// It does nothing outside one.
func TestS73NetnsEgressHelper(t *testing.T) {
	dev := os.Getenv("DSH_S73_NETNS")
	if dev == "" {
		t.Log("run only by the DH-E-UTIL-1 scenario, inside its network namespace")
		return
	}
	w := &tjWorld{tmp: t.TempDir()}
	var err error
	if w.proxy, err = tjStartProxy(w.tmp); err != nil {
		t.Fatal(err)
	}
	defer w.proxy.Close()

	before, err := tjTxSettled(dev)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"192.0.2.1:443", "[2001:db8::1]:443"} {
		if c, err := net.DialTimeout("tcp", a, 2*time.Second); err == nil {
			c.Close()
			t.Fatalf("the calibration dial to %s connected: the namespace has a route out", a)
		}
	}
	seen, err := tjTxPackets(dev)
	if err != nil {
		t.Fatal(err)
	}
	if seen <= before {
		t.Fatalf("direct dials to 192.0.2.1 and 2001:db8::1 sent no packet through %s: the counter does not observe connections", dev)
	}

	base, err := tjTxSettled(dev)
	if err != nil {
		t.Fatal(err)
	}
	proxied := []string{"HTTPS_PROXY=" + w.proxy.URL(), "HTTP_PROXY=" + w.proxy.URL(), "NO_PROXY="}
	if w.through, err = w.egress("through", w.proxy.caFile, proxied...); err != nil {
		t.Fatal(err)
	}
	end, err := tjTxPackets(dev)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("S73-NETNS %s dsh-run-tx=%d calibration-tx=%d\n", dev, end-base, seen-before)
	errs := []error{w.everyConnectionLogged("User-Agent: dsh"), w.noneBypassedProxy()}
	if end != base {
		errs = append(errs, fmt.Errorf("the dsh run sent %d packets through %s: a connection or lookup bypassed the proxy", end-base, dev))
	}
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}
