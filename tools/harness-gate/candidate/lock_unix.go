//go:build unix

package candidate

import (
	"os"

	"golang.org/x/sys/unix"
)

// lockFile blocks until f holds an exclusive flock; closing f releases it.
func lockFile(f *os.File) error {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if err != unix.EINTR {
			return err
		}
	}
}
