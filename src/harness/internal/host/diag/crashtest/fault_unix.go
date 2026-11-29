//go:build testhook && unix

package crashtest

import (
	"os"

	"golang.org/x/sys/unix"
)

// unmapped returns a pointer into a private anonymous page mapped with no access
// (PROT_NONE): reading it raises SIGSEGV.
func unmapped() (*byte, error) {
	b, err := unix.Mmap(-1, 0, os.Getpagesize(), unix.PROT_NONE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return nil, err
	}
	return &b[0], nil
}
