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
	"syscall"
	"testing"
	"time"
)

// queryWithin bounds one listing of processes or listeners.
const queryWithin = time.Minute

// Proc is one process of the machine.
type Proc struct {
	PID, Parent int
	// Started orders processes by their start. It is set only on Windows, where a
	// process keeps its parent's pid after the parent ended and another took it.
	Started int64
	// Args is the command line.
	Args string
}

// Processes lists the machine's processes; it fails t when it cannot.
func Processes(t testing.TB) []Proc {
	t.Helper()
	argv := []string{"/bin/ps", "-Aww", "-o", "pid=,ppid=,args="}
	if runtime.GOOS == "windows" {
		argv = powershell(`Get-CimInstance Win32_Process | ForEach-Object { "$($_.ProcessId) $($_.ParentProcessId)@$(if ($_.CreationDate) { $_.CreationDate.ToUniversalTime().Ticks } else { 0 }) $($_.CommandLine -replace '\s+', ' ')" }`)
	}
	out, err := parseProcesses(query(t, argv))
	if err != nil {
		t.Fatalf("launcher: the process list: %v", err)
	}
	if !slices.ContainsFunc(out, func(p Proc) bool { return p.PID == os.Getpid() }) {
		t.Fatalf("launcher: the process list of %d entries lacks this process", len(out))
	}
	return out
}

// parseProcesses reads "pid parent args" lines, or "pid parent@started args". ps may print a command line of
// several lines, whose later ones start with no two numbers; they belong to the
// process before them.
func parseProcesses(list string) ([]Proc, error) {
	var out []Proc
	for line := range strings.Lines(list) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) >= 2 {
			pid, err := strconv.Atoi(f[0])
			by, at, dated := strings.Cut(f[1], "@")
			parent, perr := strconv.Atoi(by)
			var started int64
			if dated && perr == nil {
				started, perr = strconv.ParseInt(at, 10, 64)
			}
			if err == nil && perr == nil {
				out = append(out, Proc{PID: pid, Parent: parent, Started: started, Args: strings.Join(f[2:], " ")})
				continue
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("unreadable line %q", line)
		}
		out[len(out)-1].Args += " " + strings.Join(f, " ")
	}
	return out, nil
}

// Tree is root and every process of ps below it. A process older than the one
// that has its parent's pid is not its child: the pid was another's before.
func Tree(ps []Proc, root int) []int {
	started := map[int]int64{}
	for _, p := range ps {
		started[p.PID] = p.Started
	}
	pids := []int{root}
	for i := 0; i < len(pids); i++ {
		for _, p := range ps {
			if p.Parent == pids[i] && p.Started >= started[pids[i]] && !slices.Contains(pids, p.PID) {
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
	var out []string
	var err error
	switch runtime.GOOS {
	case "linux":
		out, err = procListeners("/proc", os.Readlink, pids)
	case "windows":
		out, err = ownedLines(query(t, powershell(`Get-NetTCPConnection -State Listen | ForEach-Object { "$($_.OwningProcess) $($_.LocalAddress):$($_.LocalPort)" }`)), pids)
	default:
		out, err = lsofListeners(query(t, []string{"/usr/sbin/lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpn"}), pids)
	}
	if err != nil {
		t.Fatalf("launcher: the listening ports of %v: %v", pids, err)
	}
	return out
}

// ownedLines are the "pid addr:port" lines of list whose pid is one of pids. A
// list with no line at all is an error: a machine listens on some port.
func ownedLines(list string, pids []int) ([]string, error) {
	var out []string
	n := 0
	for line := range strings.Lines(list) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		owner, addr, _ := strings.Cut(line, " ")
		pid, err := strconv.Atoi(owner)
		if err != nil || addr == "" {
			return nil, fmt.Errorf("unreadable line %q", line)
		}
		if n++; slices.Contains(pids, pid) {
			out = append(out, line)
		}
	}
	if n == 0 {
		return nil, errors.New("the machine's list of listeners is empty")
	}
	return out, nil
}

// lsofListeners reads lsof -F, which names a process on a p line and each of its
// sockets on an n line.
func lsofListeners(list string, pids []int) ([]string, error) {
	var out []string
	pid := 0
	for line := range strings.Lines(list) {
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "p"):
			var err error
			if pid, err = strconv.Atoi(line[1:]); err != nil {
				return nil, fmt.Errorf("unreadable line %q", line)
			}
		case strings.HasPrefix(line, "n") && slices.Contains(pids, pid):
			out = append(out, strconv.Itoa(pid)+" "+line[1:])
		}
	}
	return out, nil
}

// powershell runs script, whose every error, of a single object too, ends it
// with a non-zero exit.
func powershell(script string) []string {
	return []string{filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference = 'Stop'; " + script}
}

func query(t testing.TB, argv []string) string {
	t.Helper()
	h, err := Run(t, queryWithin, Program{Argv: argv})
	if err != nil {
		t.Fatalf("launcher: %s: %v", argv[0], err)
	}
	if code := h.Process.ExitCode(); code != 0 {
		t.Fatalf("launcher: %s exited %d:\n%s", argv[0], code, h.Stderr.String())
	}
	return h.Stdout.String()
}

// procListeners matches the sockets the processes hold with the listening rows
// (state 0A) of proc/net. A process or a descriptor that has gone holds none;
// anything else that cannot be read is an error, never "no listener".
func procListeners(proc string, readlink func(string) (string, error), pids []int) ([]string, error) {
	holder := map[string]int{}
	for _, pid := range pids {
		dir := filepath.Join(proc, strconv.Itoa(pid))
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			if procEnded(dir, err) {
				continue
			}
			return nil, err
		}
		for _, fd := range fds {
			link, err := readlink(filepath.Join(dir, "fd", fd.Name()))
			if err != nil {
				if procEnded(dir, err) {
					continue
				}
				return nil, err
			}
			if inode, ok := strings.CutPrefix(link, "socket:["); ok {
				holder[strings.TrimSuffix(inode, "]")] = pid
			}
		}
	}
	var out []string
	for _, table := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(filepath.Join(proc, "net", table))
		if table == "tcp6" && errors.Is(err, fs.ErrNotExist) {
			continue // no IPv6
		}
		if err != nil {
			return nil, err
		}
		for i, line := range slices.Collect(strings.Lines(string(b))) {
			f := strings.Fields(line)
			if i == 0 {
				continue // the headings
			}
			if len(f) < 10 {
				return nil, fmt.Errorf("unreadable line %q of net/%s", line, table)
			}
			if pid, ok := holder[f[9]]; ok && f[3] == "0A" {
				out = append(out, fmt.Sprintf("%d %s", pid, procAddr(f[1])))
			}
		}
	}
	return out, nil
}

// procEnded reports whether err, met below the process directory dir, says that
// what it names has gone. The descriptors of a process that has ended and waits
// for its parent may not be read, and it holds none.
func procEnded(dir string, err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, serr := os.ReadFile(filepath.Join(dir, "stat"))
	if serr != nil {
		return errors.Is(serr, fs.ErrNotExist)
	}
	// "pid (name) state ...", where the name may hold anything.
	_, state, _ := strings.Cut(string(stat[max(0, strings.LastIndex(string(stat), ")")):]), " ")
	return errors.Is(err, fs.ErrPermission) && (strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X"))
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
