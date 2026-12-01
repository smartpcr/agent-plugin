//go:build linux

package egress

import (
	"context"
	"os"
)

// ReadSystemProxy reads the desktop's proxy setting on Linux. The environment
// names are the launch's own and Resolve reads them; the desktop setting read here
// is KDE's kioslaverc in the user's configuration directory (readKDEProxy). GNOME
// keeps its setting in the dconf database, which only a child process reads, so it
// is not read.
func ReadSystemProxy(context.Context) (SystemProxy, error) {
	return readKDEProxy(os.UserConfigDir, os.ReadFile)
}
