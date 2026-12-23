package launcher

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// queryWithin bounds one listing of processes or listeners.
const queryWithin = time.Minute

// Proc is one process of the machine.
type Proc struct {
	PID, Parent int
	// Args is the command line.
	Args string
}

// Processes lists the machine's processes; it fails t when it cannot.
func Processes(t testing.TB) []Proc {
	t.Helper()
	argv := []string{"/bin/ps", "-Aww", "-o", "pid=,ppid=,args="}
	if runtime.GOOS == "windows" {
		argv = powershell(`Get-CimInstance Win32_Process | ForEach-Object { "$($_.ProcessId) $($_.ParentProcessId) $($_.CommandLine)" }`)
	}
	var out []Proc
	for line := range strings.Lines(query(t, argv)) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		parent, perr := strconv.Atoi(f[1])
		if err == nil && perr == nil {
			out = append(out, Proc{PID: pid, Parent: parent, Args: strings.Join(f[2:], " ")})
		}
	}
	if !slices.ContainsFunc(out, func(p Proc) bool { return p.PID == os.Getpid() }) {
		t.Fatalf("launcher: the process list of %d entries lacks this process", len(out))
	}
	return out
}

// Tree is root and every process of ps below it.
func Tree(ps []Proc, root int) []int {
	pids := []int{root}
	for i := 0; i < len(pids); i++ {
		for _, p := range ps {
			if p.Parent == pids[i] && !slices.Contains(pids, p.PID) {
				pids = append(pids, p.PID)
			}
		}
	}
	return pids
}

// Listening names the TCP ports the processes pids listen on, "pid addr:port";
// it fails t when it cannot tell.
func Listening(t testing.TB, pids []int) []string {
	t.Helper()
	switch runtime.GOOS {
	case "linux":
		out, err := procListeners(pids)
		if err != nil {
			t.Fatalf("launcher: the listening ports of %v: %v", pids, err)
		}
		return out
	case "windows":
		var out []string
		for line := range strings.Lines(query(t, powershell(`Get-NetTCPConnection -State Listen | ForEach-Object { "$($_.OwningProcess) $($_.LocalAddress):$($_.LocalPort)" }`))) {
			pid, _, _ := strings.Cut(line, " ")
			if n, err := strconv.Atoi(pid); err == nil && slices.Contains(pids, n) {
				out = append(out, strings.TrimSpace(line))
			}
		}
		return out
	}
	// lsof -F names a process on a p line and each of its sockets on an n line.
	var out []string
	pid := 0
	for line := range strings.Lines(query(t, []string{"/usr/sbin/lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpn"})) {
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && slices.Contains(pids, pid):
			out = append(out, strconv.Itoa(pid)+" "+line[1:])
		}
	}
	return out
}

func powershell(script string) []string {
	return []string{filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", script}
}

func query(t testing.TB, argv []string) string {
	t.Helper()
	h, err := Run(t, queryWithin, Program{Argv: argv})
	if err != nil || h.Process.ExitCode() != 0 {
		t.Fatalf("launcher: %s: %v (exit %d)\n%s", argv[0], err, h.Process.ExitCode(), h.Stderr.String())
	}
	return h.Stdout.String()
}

// procListeners matches the sockets the processes hold with the listening rows
// (state 0A) of /proc/net. A process that has gone holds none; one whose
// sockets may not be read is an error.
func procListeners(pids []int) ([]string, error) {
	holder := map[string]int{}
	for _, pid := range pids {
		dir := fmt.Sprintf("/proc/%d/fd", pid)
		fds, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, fd := range fds {
			if link, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil {
				if inode, ok := strings.CutPrefix(link, "socket:["); ok {
					holder[strings.TrimSuffix(inode, "]")] = pid
				}
			}
		}
	}
	var out []string
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(table)
		if errors.Is(err, fs.ErrNotExist) {
			continue // no IPv6
		}
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			if pid, ok := holder[f[9]]; ok {
				out = append(out, fmt.Sprintf("%d %s", pid, procAddr(f[1])))
			}
		}
	}
	return out, nil
}

// procAddr reads an address of /proc/net: 32-bit words in the machine's order
// (little-endian on every system dsh runs on), and the port.
func procAddr(s string) string {
	host, port, _ := strings.Cut(s, ":")
	b, err := hex.DecodeString(host)
	n, perr := strconv.ParseUint(port, 16, 16)
	if err != nil || perr != nil || len(b)%4 != 0 {
		return s
	}
	for i := 0; i < len(b); i += 4 {
		slices.Reverse(b[i : i+4])
	}
	ip, ok := netip.AddrFromSlice(b)
	if !ok {
		return s
	}
	return netip.AddrPortFrom(ip, uint16(n)).String()
}
