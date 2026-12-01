//go:build linux

package egress

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// ReadSystemProxy reads the desktop's proxy setting on Linux. The environment
// names are the launch's own and Resolve reads them; the desktop setting read here
// is KDE's kioslaverc in the user's configuration directory (ParseKDE). GNOME
// keeps its setting in the dconf database, which only a child process reads, so it
// is not read. No file is no proxy.
func ReadSystemProxy(context.Context) (SystemProxy, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return SystemProxy{}, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "kioslaverc"))
	if errors.Is(err, fs.ErrNotExist) {
		return SystemProxy{}, nil
	}
	if err != nil {
		return SystemProxy{}, err
	}
	return ParseKDE(string(data)), nil
}
