package authsign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The real runner, signtool lookup and certificate-store script name a
// thumbprint no store holds as missing, and Get-AuthenticodeSignature reads an
// unsigned file as not Valid.
func TestTheRealToolsReadTheStoreAndSignatures(t *testing.T) {
	o := Options{Getenv: func(string) string { return strings.Repeat("0", 40) }}
	if _, err := Preflight(t.Context(), o); err == nil || !strings.Contains(err.Error(), "no certificate") {
		t.Fatalf("Preflight with an absent certificate = %v", err)
	}
	f := filepath.Join(t.TempDir(), "plain.exe")
	if err := os.WriteFile(f, []byte("MZ not signed"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := o.config()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.run(t.Context(), powershell(verifyScript), []string{psFileEnv + "=" + f})
	if err != nil || strings.HasPrefix(out, "Valid|") {
		t.Fatalf("Get-AuthenticodeSignature on an unsigned file = %q, %v", out, err)
	}
	if _, err := Verify(t.Context(), o, f); err == nil {
		t.Fatal("Verify accepted an unsigned file")
	}
}
