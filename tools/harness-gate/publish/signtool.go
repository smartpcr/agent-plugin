package publish

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// SignTool is the Signer of the release workflow's Windows job, which runs in the
// protected release-signing environment that holds the code-signing certificate
// (46.6, DH-ADR-ELECTRONBUILDER-3). The certificate is in that runner's certificate
// store and is named only by its SHA-1 thumbprint; no key material passes through
// this type. Sign runs signtool with a SHA-256 file digest and an RFC 3161 timestamp.
// Verify runs `signtool verify /pa` and then Get-AuthenticodeSignature, and accepts
// only a Valid signature by the pinned certificate.
type SignTool struct {
	Tool         string // signtool.exe; "signtool" (on PATH) when empty
	Thumbprint   string // SHA-1 thumbprint of the release code-signing certificate
	TimestampURL string // the RFC 3161 timestamp server (https)
	// Run runs name with args and the extra environment env, returning its combined
	// output; nil runs the command. Tests replace it.
	Run func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
}

var thumbprint = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)

// signedFileEnv passes the file to the PowerShell check without quoting it into the
// command line.
const signedFileEnv = "DSH_SIGNED_FILE"

const verifyScript = `$s = Get-AuthenticodeSignature -LiteralPath $env:` + signedFileEnv +
	`; '{0}|{1}|{2}' -f $s.Status, $s.SignerCertificate.Subject, $s.SignerCertificate.Thumbprint`

func (s SignTool) run(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	if s.Run != nil {
		return s.Run(ctx, env, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (s SignTool) tool() string {
	if s.Tool == "" {
		return "signtool"
	}
	return s.Tool
}

func (s SignTool) config() error {
	if !thumbprint.MatchString(s.Thumbprint) {
		return errors.New("no code-signing certificate thumbprint (40 hex digits): the signing job runs only in the release-signing environment")
	}
	if u, err := url.Parse(s.TimestampURL); err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("timestamp server %q is not an https URL", s.TimestampURL)
	}
	return nil
}

// Sign signs path in place with the pinned certificate and a timestamp.
func (s SignTool) Sign(ctx context.Context, path string) error {
	if err := s.config(); err != nil {
		return err
	}
	_, err := s.run(ctx, nil, s.tool(), "sign", "/sha1", s.Thumbprint, "/fd", "sha256", "/tr", s.TimestampURL, "/td", "sha256", path)
	return err
}

// Verify checks path's Authenticode signature and returns "<subject> (thumbprint <t>)".
func (s SignTool) Verify(ctx context.Context, path string) (string, error) {
	if err := s.config(); err != nil {
		return "", err
	}
	if _, err := s.run(ctx, nil, s.tool(), "verify", "/pa", path); err != nil {
		return "", err
	}
	out, err := s.run(ctx, []string{signedFileEnv + "=" + path}, "powershell", "-NoProfile", "-NonInteractive", "-Command", verifyScript)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(out))
	status, rest, ok := strings.Cut(line, "|")
	i := strings.LastIndex(rest, "|")
	if !ok || i < 0 {
		return "", fmt.Errorf("Get-AuthenticodeSignature printed %q", line)
	}
	subject, thumb := rest[:i], rest[i+1:]
	switch {
	case status != "Valid":
		return "", fmt.Errorf("Get-AuthenticodeSignature reports %s, not Valid", status)
	case !strings.EqualFold(thumb, s.Thumbprint):
		return "", fmt.Errorf("signed by %s (thumbprint %s), not the release certificate %s", subject, thumb, s.Thumbprint)
	}
	return fmt.Sprintf("%s (thumbprint %s)", subject, strings.ToUpper(thumb)), nil
}
