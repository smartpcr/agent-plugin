//go:build !unix

package update

import "os"

// ownedByUser has no owner to compare off Unix: there the directory write
// probe in Owned is the check.
func ownedByUser(os.FileInfo) error { return nil }
