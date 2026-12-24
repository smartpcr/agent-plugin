//go:build !windows

package stubhook

import (
	"os"

	"golang.org/x/sys/unix"
)

// die kills this process as an outside SIGKILL does.
func die() {
	_ = unix.Kill(os.Getpid(), unix.SIGKILL)
	select {}
}
