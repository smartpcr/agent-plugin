//go:build !windows

package dirbrowse

import (
	"io/fs"
	"strings"
)

// hidden is a dot prefix.
func hidden(name string, _ fs.FileInfo, _ fs.DirEntry) bool { return strings.HasPrefix(name, ".") }
