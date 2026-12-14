//go:build dsh_testupdatekey

package publish

// TestUpdateKeyBuild is true: built with dsh_testupdatekey, this harness-gate accepts
// the test update key for a test-key release, never for a public one (D-M5-6).
const TestUpdateKeyBuild = true
