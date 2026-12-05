//go:build linux

package terminal

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const canProbeStdin = true

// readingTerminal reports whether process group pgid is provably blocked
// reading its terminal (execution.md sec. 6.1, stdin_wait): every live member
// is asleep, and one sleeps reading (readCalls) a descriptor that is its
// controlling terminal. Anything /proc does not show (another user's process, a ptrace
// restriction) is not proof.
func readingTerminal(pgid int) bool {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	want, reading := strconv.Itoa(pgid), false
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		i := bytes.LastIndexByte(st, ')')
		if i < 0 {
			continue
		}
		// state ppid pgrp session tty_nr ...
		f := strings.Fields(string(st[i+1:]))
		if len(f) < 5 || f[2] != want || f[0] == "Z" {
			continue
		}
		if f[0] != "S" {
			return false
		}
		if !reading {
			tty, _ := strconv.ParseUint(f[4], 10, 64)
			reading = readsTTY(pid, tty)
		}
	}
	return reading
}

// readCalls are the system calls whose first argument is the descriptor they
// read from: read(2) and readv(2), and splice(2) and copy_file_range(2), which a
// newer cat(1) blocks in on its terminal (coreutils 9 on Ubuntu 24.04).
var readCalls = map[int64]bool{unix.SYS_READ: true, unix.SYS_READV: true, unix.SYS_SPLICE: true, unix.SYS_COPY_FILE_RANGE: true}

// readsTTY reports whether pid sleeps reading (readCalls) its controlling
// terminal, whose device is tty as /proc/<pid>/stat encodes it.
func readsTTY(pid int, tty uint64) bool {
	if tty == 0 {
		return false
	}
	sc, err := os.ReadFile(fmt.Sprintf("/proc/%d/syscall", pid))
	if err != nil {
		return false
	}
	f := strings.Fields(string(sc))
	if len(f) < 2 {
		return false
	}
	if nr, err := strconv.ParseInt(f[0], 10, 64); err != nil || !readCalls[nr] {
		return false
	}
	fd, err := strconv.ParseUint(strings.TrimPrefix(f[1], "0x"), 16, 64)
	if err != nil {
		return false
	}
	var fs unix.Stat_t
	if err := unix.Stat(fmt.Sprintf("/proc/%d/fd/%d", pid, fd), &fs); err != nil {
		return false
	}
	major, minor := uint32(tty>>8)&0xfff, uint32(tty&0xff)|uint32(tty>>12)&0xfff00
	return fs.Mode&unix.S_IFMT == unix.S_IFCHR && unix.Major(uint64(fs.Rdev)) == major && unix.Minor(uint64(fs.Rdev)) == minor
}
