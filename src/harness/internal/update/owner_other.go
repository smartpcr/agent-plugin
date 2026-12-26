//go:build !unix && !windows

package update

import "os"

// ownedByUser has no owner to compare on this system: there the directory
// write probe in Owned is the check.
func ownedByUser(string, os.FileInfo) error { return nil }
