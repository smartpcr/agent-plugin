//go:build e2e

package e2e

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// s510Procs is the system's process table from /proc: each pid's parent and
// image path.
func s510Procs() (map[uint32]s510Proc, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	out := map[uint32]s510Proc{}
	for _, d := range dirs {
		pid, err := strconv.ParseUint(d.Name(), 10, 32)
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", d.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(stat)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || end < open {
			continue
		}
		f := strings.Fields(s[end+1:])
		if len(f) < 2 {
			continue
		}
		ppid, _ := strconv.ParseUint(f[1], 10, 32)
		out[uint32(pid)] = s510Proc{parent: uint32(ppid), exe: s510Image(d.Name(), s[open+1:end])}
	}
	return out, nil
}

// s510Image is the image path of pid from /proc/<pid>/exe. The comm name of
// /proc/<pid>/stat is the fallback only: the kernel truncates it to 15
// characters, so a longer recorder name would not match.
func s510Image(pid, comm string) string {
	l, err := os.Readlink(filepath.Join("/proc", pid, "exe"))
	if err != nil || l == "" {
		return comm
	}
	return strings.TrimSuffix(l, " (deleted)")
}

// s510Created is pid's start time (clock ticks since boot, /proc/<pid>/stat
// field 22), false when the process is gone.
func s510Created(pid uint32) (uint64, bool) {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.FormatUint(uint64(pid), 10), "stat"))
	if err != nil {
		return 0, false
	}
	s := string(stat)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(f) < 20 {
		return 0, false
	}
	v, err := strconv.ParseUint(f[19], 10, 64)
	return v, err == nil
}

// s510TCP is every TCP connection in /proc/net/tcp{,6} with the pid holding
// its socket (0 when no readable process does); listeners are left out.
func s510TCP() ([]s510Sock, error) {
	owner := map[string]uint32{}
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, err := strconv.ParseUint(d.Name(), 10, 32)
		if err != nil {
			continue
		}
		fds, err := os.ReadDir(filepath.Join("/proc", d.Name(), "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join("/proc", d.Name(), "fd", fd.Name()))
			if err == nil && strings.HasPrefix(l, "socket:[") {
				owner[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] = uint32(pid)
			}
		}
	}
	var out []s510Sock
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Scan() // the header
		for sc.Scan() {
			x := strings.Fields(sc.Text())
			if len(x) < 10 || x[3] == "0A" { // TCP_LISTEN
				continue
			}
			remote, err := s510ProcAddr(x[2])
			if err != nil {
				f.Close()
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			st, _ := strconv.ParseUint(x[3], 16, 32)
			out = append(out, s510Sock{pid: owner[x[9]], state: uint32(st), remote: remote})
		}
		f.Close()
		if err := sc.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// s510ProcAddr decodes "ADDR:PORT" of /proc/net/tcp: the address in 32-bit
// words of host (little-endian) order, the port in hex.
func s510ProcAddr(v string) (netip.AddrPort, error) {
	a, p, ok := strings.Cut(v, ":")
	b, err := hex.DecodeString(a)
	port, perr := strconv.ParseUint(p, 16, 16)
	if !ok || err != nil || perr != nil || (len(b) != 4 && len(b) != 16) {
		return netip.AddrPort{}, fmt.Errorf("unreadable address %q", v)
	}
	for i := 0; i < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	addr, _ := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), nil
}
