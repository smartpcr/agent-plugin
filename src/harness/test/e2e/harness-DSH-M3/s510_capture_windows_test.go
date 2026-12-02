//go:build e2e

package e2e

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	//lint:ignore typeassert CreateToolhelp32Snapshot's PROCESSENTRY32 needs its Size set from unsafe.Sizeof, and iphlpapi GetExtendedTcpTable is called through LazyProc.Call with unsafe.Pointer buffer and size arguments
	"unsafe"

	"golang.org/x/sys/windows"
)

var s510GetTCP = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// s510Procs is the system's process table: each pid's parent and image name.
func s510Procs() (map[uint32]s510Proc, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	out := map[uint32]s510Proc{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		out[e.ProcessID] = s510Proc{parent: e.ParentProcessID, exe: windows.UTF16ToString(e.ExeFile[:])}
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return nil, err
	}
	return out, nil
}

// s510Created is pid's creation time (FILETIME ticks), false when it cannot
// be read (the process is gone, or not this user's to query).
func s510Created(pid uint32) (uint64, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(h)
	var c, x, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &x, &k, &u) != nil {
		return 0, false
	}
	return uint64(c.HighDateTime)<<32 | uint64(c.LowDateTime), true
}

// s510TCP is every TCP connection of the system with its owning pid
// (TCP_TABLE_OWNER_PID_ALL, IPv4 and IPv6); listeners are left out.
func s510TCP() ([]s510Sock, error) {
	var out []s510Sock
	for _, af := range []uintptr{windows.AF_INET, windows.AF_INET6} {
		buf, err := s510Table(af)
		if err != nil {
			return nil, err
		}
		n := int(binary.LittleEndian.Uint32(buf))
		size, off := 24, 4
		if af == windows.AF_INET6 {
			size = 56
		}
		for i := 0; i < n && off+size <= len(buf); i, off = i+1, off+size {
			r := buf[off : off+size]
			var s s510Sock
			if af == windows.AF_INET {
				s.state = binary.LittleEndian.Uint32(r[0:])
				s.remote = netip.AddrPortFrom(netip.AddrFrom4([4]byte(r[12:16])), binary.BigEndian.Uint16(r[16:]))
				s.pid = binary.LittleEndian.Uint32(r[20:])
			} else {
				s.remote = netip.AddrPortFrom(netip.AddrFrom16([16]byte(r[24:40])).Unmap(), binary.BigEndian.Uint16(r[44:]))
				s.state = binary.LittleEndian.Uint32(r[48:])
				s.pid = binary.LittleEndian.Uint32(r[52:])
			}
			if s.state != 2 { // MIB_TCP_STATE_LISTEN
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func s510Table(af uintptr) ([]byte, error) {
	size := uint32(64 << 10)
	for range 8 {
		buf := make([]byte, size)
		r, _, _ := s510GetTCP.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, af, 5, 0)
		switch r {
		case 0:
			return buf, nil
		case uintptr(windows.ERROR_INSUFFICIENT_BUFFER):
			size += 16 << 10
			continue
		default:
			return nil, fmt.Errorf("GetExtendedTcpTable(af %d): error %d", af, r)
		}
	}
	return nil, fmt.Errorf("GetExtendedTcpTable(af %d): the table kept growing", af)
}
