//go:build windows

package local

// Platform is the backend chain of this platform: the restricted token
// (DH-D-SANDBOX-6), always partial.
func Platform() []Backend { return []Backend{RestrictedToken()} }

// runtimeDir is empty: Windows has no backend that hides it.
func runtimeDir() string { return "" }
