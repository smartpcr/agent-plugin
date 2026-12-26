//go:build unix

package update

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// changeTime is f's inode change time, which no caller can set; zero when it
// cannot be read.
func changeTime(f *os.File) time.Time {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return time.Time{}
	}
	return time.Unix(st.Ctim.Unix())
}
