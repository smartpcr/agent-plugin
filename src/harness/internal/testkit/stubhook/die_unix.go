//go:build !windows

package stubhook

import (
	"os"
	"os/signal"

	"golang.org/x/sys/unix"
)

// die kills this process as an outside SIGKILL does.
func die() {
	_ = unix.Kill(os.Getpid(), unix.SIGKILL)
	select {}
}

// interrupt ends this process with SIGINT, which nothing here handles.
func interrupt() {
	signal.Reset(unix.SIGINT)
	_ = unix.Kill(os.Getpid(), unix.SIGINT)
	select {}
}
