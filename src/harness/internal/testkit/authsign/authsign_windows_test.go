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

// Started below PowerShell 7, as win.ps1 starts it, a test inherits a
// PSModulePath whose first Microsoft.PowerShell.Security Windows PowerShell
// cannot load. Run still reads the certificate store and signatures, and a store
// that cannot be read is an error, never "no certificate".
func TestPowerShell7ModulePathDoesNotHideTheStore(t *testing.T) {
	dir := t.TempDir()
	mod := filepath.Join(dir, "Microsoft.PowerShell.Security")
	if err := os.Mkdir(mod, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "@{ ModuleVersion = '7.0.0.0'; PowerShellVersion = '7.0'; CmdletsToExport = @('Get-AuthenticodeSignature') }"
	if err := os.WriteFile(filepath.Join(mod, "Microsoft.PowerShell.Security.psd1"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	path := dir + ";" + filepath.Join(os.Getenv("SYSTEMROOT"), "System32", "WindowsPowerShell", "v1.0", "Modules")
	t.Setenv("PSModulePath", path)
	f := filepath.Join(dir, "plain.exe")
	if err := os.WriteFile(f, []byte("MZ not signed"), 0o600); err != nil {
		t.Fatal(err)
	}
	thumb, file := psThumbEnv+"="+strings.Repeat("0", 40), psFileEnv+"="+f

	if out, err := Run(t.Context(), powershell(certScript), []string{thumb}); err != nil || strings.TrimSpace(out) != "missing" {
		t.Errorf("reading the store = %q, %v; want missing", out, err)
	}
	if out, err := Run(t.Context(), powershell(verifyScript), []string{file}); err != nil || strings.HasPrefix(out, "|") {
		t.Errorf("reading an unsigned file = %q, %v; want a status", out, err)
	}
	// With the variable kept, the scripts fail instead of answering.
	for name, c := range map[string][2]string{"store": {certScript, thumb}, "signature": {verifyScript, file}} {
		if out, err := Run(t.Context(), powershell(c[0]), []string{c[1], "PSModulePath=" + path}); err == nil {
			t.Errorf("%s: with modules Windows PowerShell cannot load, the script answered %q", name, out)
		}
	}
}
