//go:build linux

package main

import (
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"unsafe"
)

const capNetAdmin = 12

// jailed runs args in a new user and network namespace (no privilege needed:
// the user namespace maps this uid and gid to themselves) and returns its
// exit code. The child keeps CAP_NET_ADMIN, in its own namespace only, just
// long enough to bring loopback up, then drops every capability as it execs args.
func jailed(args []string) int {
	cmd := exec.Command("/proc/self/exe", append([]string{innerArg}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	uid, gid := os.Getuid(), os.Getgid()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
		AmbientCaps: []uintptr{capNetAdmin},
		Pdeathsig:   syscall.SIGKILL,
	}
	if err := cmd.Start(); err != nil {
		log.Printf("egressjail: cannot start the namespace: %v", err)
		return 125
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	err := cmd.Wait()
	if x, ok := err.(*exec.ExitError); ok {
		return x.ExitCode()
	}
	if err != nil {
		log.Printf("egressjail: %v", err)
		return 125
	}
	return 0
}

// inner runs inside the namespace: loopback up, a check that it is the only
// interface, no capability left, then exec of args.
func inner(args []string) {
	runtime.LockOSThread() // prctl's ambient set is the calling thread's
	if len(args) == 0 {
		log.Fatal("egressjail: no command")
	}
	if err := loopbackUp(); err != nil {
		log.Fatalf("egressjail: loopback: %v", err)
	}
	ifs, err := net.Interfaces()
	if err != nil {
		log.Fatalf("egressjail: interfaces: %v", err)
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			log.Fatalf("egressjail: the namespace holds %s, not only loopback", i.Name)
		}
	}
	const prCapAmbient, prCapAmbientClearAll = 47, 4
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); e != 0 {
		log.Fatalf("egressjail: clearing ambient capabilities: %v", e)
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		log.Fatalf("egressjail: %v", err)
	}
	log.Fatalf("egressjail: exec %s: %v", path, syscall.Exec(path, args, os.Environ()))
}

func loopbackUp() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var ifr [40]byte // struct ifreq: the name, then the flags
	copy(ifr[:], "lo")
	ioctl := func(req uintptr) error {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(unsafe.Pointer(&ifr[0]))); e != 0 {
			return e
		}
		return nil
	}
	if err := ioctl(syscall.SIOCGIFFLAGS); err != nil {
		return err
	}
	*(*uint16)(unsafe.Pointer(&ifr[16])) |= syscall.IFF_UP
	return ioctl(syscall.SIOCSIFFLAGS)
}
