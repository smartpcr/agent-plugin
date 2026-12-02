//go:build darwin

package local

// Platform is the macOS backend chain (DH-D-SANDBOX-5): Seatbelt alone. When
// /usr/bin/sandbox-exec is missing or fails its probe, a confined policy is
// refused with sandbox/unavailable, never run unconfined. Its run rows are
// `not run (macos-return-stage)` until a macOS host is in scope (D-2).
func Platform() []Backend { return []Backend{Seatbelt()} }

// runtimeDir is empty: macOS has no per-user runtime directory to hide.
func runtimeDir() string { return "" }
