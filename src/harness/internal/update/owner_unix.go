//go:build unix

package update

import (
	"fmt"
	"os"
	"syscall"
)

// ownedByUser refuses a program file another user owns.
func ownedByUser(_ string, info os.FileInfo) error {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("owner uid %d is not %d", st.Uid, os.Geteuid())
	}
	return nil
}
