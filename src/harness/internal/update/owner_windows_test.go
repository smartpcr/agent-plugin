//go:build windows

package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file this user made is theirs; a system file TrustedInstaller owns is not,
// even to an elevated administrator.
func TestWindowsOwnerIsThisUser(t *testing.T) {
	mine := filepath.Join(t.TempDir(), "dsh.exe")
	if err := os.WriteFile(mine, []byte("program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ownedByUser(mine, nil); err != nil {
		t.Fatalf("own file refused: %v", err)
	}
	system := filepath.Join(os.Getenv("SystemRoot"), "System32", "ntdll.dll")
	if err := ownedByUser(system, nil); err == nil {
		t.Fatalf("%s accepted as this user's", system)
	}
	if err := ownedByUser(filepath.Join(t.TempDir(), "missing.exe"), nil); err == nil {
		t.Fatal("an unreadable owner was accepted")
	}
}

// An unsigned program has no publisher; a file WinVerifyTrust cannot judge, and
// a signed program altered after signing, are errors; a signed program names
// its signer.
func TestWindowsSigner(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := signer(self); err != nil || got != "" {
		t.Fatalf("unsigned test binary: %q, %v", got, err)
	}
	text := filepath.Join(t.TempDir(), "dsh.exe")
	if err := os.WriteFile(text, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := signer(text); err == nil {
		t.Fatal("a file that is not a program has a publisher")
	}
	signed := filepath.Join(os.Getenv("SystemRoot"), "System32", "ntoskrnl.exe")
	got, err := signer(signed)
	if err != nil || !strings.Contains(got, "Microsoft") {
		t.Fatalf("%s: %q, %v", signed, got, err)
	}
	b, err := os.ReadFile(signed)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2-1]++
	altered := filepath.Join(t.TempDir(), "altered.exe")
	if err := os.WriteFile(altered, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := signer(altered); err == nil {
		t.Fatalf("altered signed program verified as %q", got)
	}
}
