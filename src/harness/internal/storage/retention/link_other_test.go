//go:build !windows

package retention_test

import "os"

// linkDir makes link a symbolic link to the directory target.
func linkDir(target, link string) error { return os.Symlink(target, link) }
