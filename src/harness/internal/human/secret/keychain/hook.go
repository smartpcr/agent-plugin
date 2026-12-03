//go:build !testhook

package keychain

// testRing is nil in a release build: Default is always System.
func testRing() Ring { return nil }
