// Package authsign signs and verifies test builds of dsh with the operator's
// Authenticode test certificate (P-27), so a Windows real-process test can run
// the signed swap of `dsh update`. The certificate lives in the operator's
// Cert:\CurrentUser\My store with its root trusted on the lane machine and is
// named only by its SHA-1 thumbprint in DSH_TEST_SIGN_THUMBPRINT; no
// certificate, key or thumbprint is in the repository. A missing thumbprint,
// certificate, private key or signtool.exe fails Preflight: a caller fails its
// test, it never skips it.
//
// Signing carries no timestamp (no /tr): a test build is verified while its
// certificate is valid and needs no proof of signing time.
package authsign

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// ThumbprintEnv names the operator's test certificate by its SHA-1 thumbprint.
const ThumbprintEnv = "DSH_TEST_SIGN_THUMBPRINT"

// codeSigning is the code-signing extended key usage.
const codeSigning = "1.3.6.1.5.5.7.3.3"

// psFileEnv and psThumbEnv pass a path and the thumbprint to a PowerShell
// script without quoting them into its command line.
const (
	psFileEnv  = "DSH_AUTHSIGN_FILE"
	psThumbEnv = "DSH_AUTHSIGN_THUMBPRINT"
)

var thumbprint = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)

// Runner runs argv (argv[0] an absolute path) with env added to the process
// environment and returns its standard output; a non-zero exit is an error
// holding what it printed.
type Runner func(ctx context.Context, argv, env []string) (string, error)

// Options are what the operations read; the zero value reads the process
// environment, finds signtool.exe and runs commands through world/subprocess.
type Options struct {
	// Getenv reads ThumbprintEnv; nil is os.Getenv.
	Getenv func(string) string
	// Tool is signtool.exe; empty finds it on PATH or in the Windows SDK.
	Tool string
	// Run runs signtool and PowerShell; nil is Run.
	Run Runner
	// GOOS is the system; empty is runtime.GOOS.
	GOOS string
}

// Cert is the signing certificate as the store or a signature names it.
type Cert struct {
	Subject, Thumbprint string
}

// config is the validated thumbprint, signtool and runner; nothing has run.
type config struct {
	thumb, tool string
	run         Runner
}

func (o Options) config() (config, error) {
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	t := strings.TrimSpace(getenv(ThumbprintEnv))
	switch {
	case t == "":
		return config{}, fmt.Errorf("authsign: %s is unset: name the operator's test code-signing certificate by its SHA-1 thumbprint", ThumbprintEnv)
	case !thumbprint.MatchString(t):
		return config{}, fmt.Errorf("authsign: %s is not a SHA-1 thumbprint (40 hex digits)", ThumbprintEnv)
	}
	goos := o.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "windows" {
		return config{}, fmt.Errorf("authsign: Authenticode signing runs only on Windows, not %s", goos)
	}
	tool := o.Tool
	if tool == "" {
		var err error
		if tool, err = findSignTool(); err != nil {
			return config{}, err
		}
	}
	run := o.Run
	if run == nil {
		run = Run
	}
	return config{thumb: strings.ToUpper(t), tool: tool, run: run}, nil
}

// Preflight checks every input of Sign and Verify: the thumbprint, signtool.exe
// and a code-signing certificate with that thumbprint and its private key in
// Cert:\CurrentUser\My. It returns the certificate.
func Preflight(ctx context.Context, o Options) (Cert, error) {
	c, err := o.config()
	if err != nil {
		return Cert{}, err
	}
	return c.certificate(ctx)
}

// certScript fails when the store itself cannot be read, so "missing" is only ever
// said of a store that was.
const certScript = `$null = Get-Item -LiteralPath 'Cert:\CurrentUser\My' -ErrorAction Stop
$c = Get-Item -LiteralPath ('Cert:\CurrentUser\My\' + $env:` + psThumbEnv + `) -ErrorAction SilentlyContinue
if ($null -eq $c) { 'missing'; exit 0 }
'{0}|{1}|{2}|{3}' -f $c.Thumbprint, $c.HasPrivateKey, (($c.EnhancedKeyUsageList | ForEach-Object { $_.ObjectId }) -join ','), $c.Subject`

func (c config) certificate(ctx context.Context) (Cert, error) {
	out, err := c.run(ctx, powershell(certScript), []string{psThumbEnv + "=" + c.thumb})
	if err != nil {
		return Cert{}, fmt.Errorf("authsign: reading the certificate store: %w", err)
	}
	line := strings.TrimSpace(out)
	if line == "missing" {
		return Cert{}, fmt.Errorf("authsign: no certificate with the %s thumbprint in Cert:\\CurrentUser\\My", ThumbprintEnv)
	}
	f := strings.SplitN(line, "|", 4)
	switch {
	case len(f) != 4 || !strings.EqualFold(f[0], c.thumb):
		return Cert{}, fmt.Errorf("authsign: unexpected certificate store answer (%d fields)", len(f))
	case !strings.EqualFold(f[1], "True"):
		return Cert{}, fmt.Errorf("authsign: the %s certificate has no private key in this user's store", ThumbprintEnv)
	case !slices.Contains(strings.Split(f[2], ","), codeSigning):
		return Cert{}, fmt.Errorf("authsign: the %s certificate is not for code signing (no EKU %s)", ThumbprintEnv, codeSigning)
	}
	return Cert{Subject: f[3], Thumbprint: c.thumb}, nil
}

// Sign signs path in place with the test certificate, `signtool sign /sha1
// <thumbprint> /fd sha256 <path>`, without a timestamp. It checks the
// certificate first.
func Sign(ctx context.Context, o Options, path string) error {
	c, err := o.config()
	if err != nil {
		return err
	}
	if _, err := c.certificate(ctx); err != nil {
		return err
	}
	if _, err := c.run(ctx, []string{c.tool, "sign", "/sha1", c.thumb, "/fd", "sha256", path}, nil); err != nil {
		return fmt.Errorf("authsign: signing %s: %w", filepath.Base(path), err)
	}
	return nil
}

const verifyScript = `$ErrorActionPreference = 'Stop'
$s = Get-AuthenticodeSignature -LiteralPath $env:` + psFileEnv + `
'{0}|{1}|{2}' -f $s.Status, $s.SignerCertificate.Thumbprint, $s.SignerCertificate.Subject`

// Verify checks path's signature twice: `signtool verify /pa` accepts it, and
// Get-AuthenticodeSignature reads it Valid and signed by the test certificate.
// It returns the signer.
func Verify(ctx context.Context, o Options, path string) (Cert, error) {
	c, err := o.config()
	if err != nil {
		return Cert{}, err
	}
	if _, err := c.run(ctx, []string{c.tool, "verify", "/pa", path}, nil); err != nil {
		return Cert{}, fmt.Errorf("authsign: signtool verify /pa %s: %w", filepath.Base(path), err)
	}
	out, err := c.run(ctx, powershell(verifyScript), []string{psFileEnv + "=" + path})
	if err != nil {
		return Cert{}, fmt.Errorf("authsign: Get-AuthenticodeSignature %s: %w", filepath.Base(path), err)
	}
	f := strings.SplitN(strings.TrimSpace(out), "|", 3)
	switch {
	case len(f) != 3:
		return Cert{}, fmt.Errorf("authsign: unexpected Get-AuthenticodeSignature answer (%d fields)", len(f))
	case f[0] != "Valid":
		return Cert{}, fmt.Errorf("authsign: %s's signature is %s, not Valid", filepath.Base(path), f[0])
	case !strings.EqualFold(f[1], c.thumb):
		return Cert{}, fmt.Errorf("authsign: %s is signed by another certificate, not the %s certificate", filepath.Base(path), ThumbprintEnv)
	}
	return Cert{Subject: f[2], Thumbprint: c.thumb}, nil
}

// powershell is the argv running script in Windows PowerShell, which has
// Get-AuthenticodeSignature and the Cert: drive.
func powershell(script string) []string {
	root := os.Getenv("SYSTEMROOT")
	if root == "" {
		root = `C:\Windows`
	}
	return []string{filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoProfile", "-NonInteractive", "-Command", script}
}

// findSignTool is signtool.exe on PATH, else the newest Windows 10 SDK's for
// this architecture.
func findSignTool() (string, error) {
	if p, err := subprocess.Lookup("signtool", subprocess.Env(os.Environ())); err == nil {
		return p, nil
	}
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "x86"}[runtime.GOARCH]
	pf := os.Getenv("ProgramFiles(x86)")
	if pf == "" {
		pf = `C:\Program Files (x86)`
	}
	found, _ := filepath.Glob(filepath.Join(pf, "Windows Kits", "10", "bin", "*", arch, "signtool.exe"))
	if len(found) == 0 {
		return "", errors.New("authsign: signtool.exe is neither on PATH nor in the Windows 10 SDK: install the SDK's signing tools")
	}
	slices.Sort(found)
	return found[len(found)-1], nil
}

// runTimeout bounds one signtool or PowerShell run.
const runTimeout = 2 * time.Minute

var thumbprints = regexp.MustCompile(`[0-9A-Fa-f]{40}`)

// Run is the Runner of world/subprocess: argv in a tree of its own with the
// host's environment and env, its output captured, bounded by runTimeout. It
// drops the host's PSModulePath: below PowerShell 7 (the lane's pwsh) that lists
// PowerShell 7's modules first, which Windows PowerShell cannot load, and it then
// has neither the Cert: drive nor Get-AuthenticodeSignature. Without the variable
// Windows PowerShell uses its own. A failure quotes the output without any
// thumbprint in it: no error of this package names one.
func Run(ctx context.Context, argv, env []string) (string, error) {
	res, err := subprocess.Run(ctx, subprocess.Spec{
		Argv:   argv,
		Env:    subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Deny: []string{"PSMODULEPATH"}, Entries: env}),
		Launch: sandbox.Trusted("authsign: signtool and PowerShell on a test build, given only its path and the certificate thumbprint"),
	}, subprocess.RunOptions{Timeout: runTimeout})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%s exited %d: %s", filepath.Base(argv[0]), res.ExitCode,
			thumbprints.ReplaceAllString(strings.TrimSpace(string(res.Stdout.Bytes)+" "+string(res.Stderr.Bytes)), "[thumbprint]"))
	}
	return string(res.Stdout.Bytes), nil
}
