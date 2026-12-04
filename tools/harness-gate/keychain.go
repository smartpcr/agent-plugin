package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// The os-keychain preflight (service:os-keychain) of a Keychain batch runs the
// product's own keychain backend, not an OS tool: KeychainPreflightTest in
// KeychainPreflightFile stores a random probe item through go-keyring (Windows
// Credential Manager, the Linux Secret Service), reads its value back and
// compares it, deletes it and requires the backend's explicit not-found after.
// It runs only with KeychainPreflightEnv=1, so ordinary package runs never
// touch the user's keychain; here a skip, like a failure, fails the preflight.
const (
	KeychainPreflightFile = "src/harness/internal/human/secret/keychain/preflight_test.go"
	KeychainPreflightTest = "TestSystemKeychainPreflight"
	KeychainPreflightEnv  = "DSH_GUARDED_KEYCHAIN"
)

// keychainPreflight runs KeychainPreflightTest with c's go, its output teed to
// w, and fails unless the test passed.
func (g *guardedRun) keychainPreflight(ctx context.Context, c *Config, w io.Writer) error {
	file := filepath.Join(c.Root, filepath.FromSlash(KeychainPreflightFile))
	mod := c.moduleOf(file)
	if mod == "" {
		return fmt.Errorf("%s is in none of the modules", KeychainPreflightFile)
	}
	pkg := "./" + filepath.ToSlash(mustRel(mod, filepath.Dir(file)))
	run := g.goTest
	if run == nil {
		run = execGoTest
	}
	args := []string{"test", "-count=1", "-v", "-run", "^" + KeychainPreflightTest + "$", pkg}
	fmt.Fprintf(w, "inputs: os-keychain: go %s\n", strings.Join(args, " "))
	out, err := run(ctx, c, mod, c.env(KeychainPreflightEnv+"=1"), args, w)
	return scenarioVerdict(out, []string{KeychainPreflightTest}, err)
}
