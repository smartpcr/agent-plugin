//go:build !windows

package update

// signer has no Authenticode signature to read off Windows: every file is
// unsigned, and the archive's signed digest is the check.
func signer(string) (string, error) { return "", nil }
