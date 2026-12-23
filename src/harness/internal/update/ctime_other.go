//go:build !unix && !windows

package update

import (
	"os"
	"time"
)

// changeTime is unknown here, so every look reads the file.
func changeTime(*os.File) time.Time { return time.Time{} }
