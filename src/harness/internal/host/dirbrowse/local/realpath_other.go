//go:build !windows

package local

import "path/filepath"

// realPath is path with every link resolved.
func realPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
