package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// keychainService is the service name of the os-keychain preflight's probe item.
const keychainService = "dsh-guarded-preflight"

// execKeychain is the os-keychain preflight (service:os-keychain): it writes a
// probe item with a fresh random value, reads it back, deletes it and checks it
// is gone, through the OS's own tool: cmdkey (Windows Credential Manager) or
// secret-tool (the Secret Service, Linux). The value is a random probe, never a
// credential. A probe left behind by a failed step is deleted before returning.
func execKeychain(ctx context.Context) error {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	value := hex.EncodeToString(b[:16])
	account := "probe-" + hex.EncodeToString(b[16:])
	run := func(stdin, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	switch runtime.GOOS {
	case "windows":
		target := keychainService + "/" + account
		if _, err := run("", "cmdkey", "/generic:"+target, "/user:"+account, "/pass:"+value); err != nil {
			return err
		}
		defer run("", "cmdkey", "/delete:"+target) //nolint:errcheck // cleanup of a probe already checked below
		if out, err := run("", "cmdkey", "/list:"+target); err != nil || !strings.Contains(out, target) {
			return fmt.Errorf("cmdkey /list does not return the probe item %s (%v)", target, err)
		}
		if _, err := run("", "cmdkey", "/delete:"+target); err != nil {
			return err
		}
		if out, _ := run("", "cmdkey", "/list:"+target); strings.Contains(out, target) {
			return fmt.Errorf("the probe item %s is still listed after cmdkey /delete", target)
		}
		return nil
	case "linux":
		attrs := []string{"service", keychainService, "account", account}
		if _, err := run(value, "secret-tool", append([]string{"store", "--label=" + keychainService}, attrs...)...); err != nil {
			return err
		}
		defer run("", "secret-tool", append([]string{"clear"}, attrs...)...) //nolint:errcheck // cleanup of a probe already checked below
		if out, err := run("", "secret-tool", append([]string{"lookup"}, attrs...)...); err != nil || strings.TrimSpace(out) != value {
			return fmt.Errorf("secret-tool lookup does not return the stored probe value (%v)", err)
		}
		if _, err := run("", "secret-tool", append([]string{"clear"}, attrs...)...); err != nil {
			return err
		}
		if _, err := run("", "secret-tool", append([]string{"lookup"}, attrs...)...); err == nil {
			return fmt.Errorf("secret-tool lookup still returns the probe item after clear")
		}
		return nil
	}
	return fmt.Errorf("no OS keychain probe on %s", runtime.GOOS)
}
