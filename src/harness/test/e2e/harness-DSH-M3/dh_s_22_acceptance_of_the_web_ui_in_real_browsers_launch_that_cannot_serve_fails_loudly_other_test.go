//go:build e2e && !windows

package e2e

import (
	"os/exec"
	"runtime"
	"syscall"
)

func s54Start(bin string, args ...string) (*s54Proc, error) {
	p := &s54Proc{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	return p, nil
}

func s54Terminate(p *s54Proc) error { return p.cmd.Process.Signal(syscall.SIGTERM) }

func s54Windows11() bool { return false }

func s54OSVersion() string { return runtime.GOOS }
