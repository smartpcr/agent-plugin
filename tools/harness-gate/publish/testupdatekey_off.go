//go:build !dsh_testupdatekey

package publish

// TestUpdateKeyBuild is false: this harness-gate refuses the test update key (D-M5-6).
const TestUpdateKeyBuild = false
