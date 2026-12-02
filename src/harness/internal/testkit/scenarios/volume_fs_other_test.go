//go:build scenario && !windows

package scenarios

import "errors"

// volumeFileSystem reads a Windows volume's file system; DH-E-SANDBOX-4, its
// only caller, runs on Windows alone.
func volumeFileSystem(string) (string, error) {
	return "", errors.New("volume file systems are read on Windows only")
}
