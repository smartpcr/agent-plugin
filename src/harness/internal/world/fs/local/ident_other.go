//go:build !windows

package local

import "os"

// identIn is Windows-only: nothing captures an identity elsewhere.
func identIn(*os.Root, string) (ident, error) { return ident{}, nil }
