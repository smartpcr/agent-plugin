package local

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
)

// SandboxExec is the one Seatbelt runner, at its fixed system path: it is never
// looked up on PATH, so a planted program cannot stand in for it.
const SandboxExec = "/usr/bin/sandbox-exec"

// SeatbeltArgs is what a Seatbelt profile is built from.
type SeatbeltArgs struct {
	// Host is the harness binary (denied writes), the harness home (denied
	// writes, its secrets/ unreadable, its run/ sockets unreachable).
	Host Host
	// Canary is the start's canary, denied writes so the stage can try it.
	Canary string
	// Temp are the shared temp areas a workspace-write start may write for
	// programs that ignore TMPDIR (DH-ADR-SANDBOX-4); ignored under read-only.
	Temp []string
	// Endpoint is the tool endpoint's directory (tools.Service.EndpointDir); empty
	// when none is mounted. Under network denied it is the one socket path a
	// command may still connect to (DH-ADR-SANDBOX-5 (c)).
	Endpoint string
	// Canon maps a path to the form Seatbelt matches, every symbolic link
	// resolved (/tmp is /private/tmp); nil keeps each path as written.
	Canon  func(string) (string, error)
	Policy sandbox.Policy
}

// SeatbeltProfile is the profile text `sandbox-exec -p` confines one start with
// (DH-D-SANDBOX-5, DH-D-SANDBOX-7). Seatbelt lets a later rule override an
// earlier one, so, in order:
//
//   - (allow default) then (deny file-write*): everything but writes is allowed;
//     reads stay unconfined (sandbox-ssh.md sec. 6.1).
//   - /dev/null, each write root in policy order and, under workspace-write, the
//     shared temp areas are writable again.
//   - the harness home is denied writes, then each write root inside it (the
//     session scratch, a plugin's state) is allowed again, so a root is never
//     narrowed by the home and a root holding the home never widens it.
//   - the canary and the harness binary are denied writes, even below a root.
//   - the tool endpoint's directory is denied writes whatever the network mode,
//     even below a root or a temp area, so a command cannot replace its socket.
//   - <home>/secrets is denied reads.
//   - under network denied, (deny network*) and then the one rule that lets a
//     command connect to the tool endpoint's directory.
//   - connecting to a socket below <home>/run is denied last, so no earlier rule
//     reopens it.
//
// Every path is quoted after Canon. The function is pure: the same arguments
// give the same text on every lane (testdata/sandbox/seatbelt.golden).
func SeatbeltProfile(a SeatbeltArgs) (string, error) {
	if a.Policy.IsZero() || a.Policy.Mode() == sandbox.DangerFullAccess {
		return "", herr.New(sandbox.CodeLaunchFailed, "only a confined policy runs under Seatbelt")
	}
	canon := a.Canon
	if canon == nil {
		canon = func(p string) (string, error) { return p, nil }
	}
	b := &profile{canon: canon}
	b.line("(version 1)")
	b.line("(allow default)")
	b.line("(deny file-write*)")
	b.line(`(allow file-write-data (literal "/dev/null"))`)
	roots := rootPaths(a.Policy)
	b.rule("(allow file-write*", "subpath", roots...)
	if a.Policy.Mode() == sandbox.WorkspaceWrite {
		b.rule("(allow file-write*", "subpath", a.Temp...)
	}
	if h := a.Host.Home; h != "" {
		b.rule("(deny file-write*", "subpath", h)
		// The rules match canonical paths, so which roots lie under the home is
		// decided on canonical forms too: a root named through a link into the
		// home must be reopened, or the home deny overrides its write allowance.
		var inside []string
		ch := b.canonical(h)
		for _, r := range roots {
			if cr := b.canonical(r); ch != "" && cr != "" && within(ch, cr) {
				inside = append(inside, r)
			}
		}
		b.rule("(allow file-write*", "subpath", inside...)
	}
	b.rule("(deny file-write*", "literal", a.Canary, a.Host.Exe)
	// The endpoint directory usually lies under $TMPDIR (writable under
	// workspace-write) or a root; a command able to write there could replace
	// the socket and collect later scripts' tokens, so it is denied last.
	if a.Endpoint != "" {
		b.rule("(deny file-write*", "subpath", a.Endpoint)
	}
	if h := a.Host.Home; h != "" {
		b.rule("(deny file-read*", "subpath", filepath.Join(h, "secrets"))
	}
	if !a.Policy.Network() {
		b.line("(deny network*)")
		if a.Endpoint != "" {
			b.rule("(allow network-outbound", "subpath", a.Endpoint)
		}
	}
	if h := a.Host.Home; h != "" {
		b.rule("(deny network-outbound", "subpath", filepath.Join(h, "run"))
	}
	if b.err != nil {
		return "", b.err
	}
	return b.sb.String(), nil
}

// profile accumulates profile lines; the first bad path sticks in err.
type profile struct {
	sb    strings.Builder
	canon func(string) (string, error)
	err   error
}

func (b *profile) line(s string) { b.sb.WriteString(s + "\n") }

// rule writes `<head> (<filter> "path")...)` for paths; nothing when there are
// none.
func (b *profile) rule(head, filter string, paths ...string) {
	if len(paths) == 0 || b.err != nil {
		return
	}
	b.sb.WriteString(head)
	for _, p := range paths {
		q, err := b.quote(p)
		if err != nil {
			b.err = err
			return
		}
		b.sb.WriteString(" (" + filter + " " + q + ")")
	}
	b.sb.WriteString(")\n")
}

// canonical is p after the same checks and Canon as quote, unquoted; "" once
// any path failed (the failure sticks in err).
func (b *profile) canonical(p string) string {
	if b.err != nil {
		return ""
	}
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		b.err = herr.Newf(sandbox.CodeLaunchFailed, "Seatbelt path %q is not an absolute, clean path", p)
		return ""
	}
	c, err := b.canon(p)
	if err != nil {
		b.err = herr.Wrap(sandbox.CodeLaunchFailed, err, "resolve the Seatbelt path "+p)
		return ""
	}
	return c
}

// quote is p canonical and as a Seatbelt string literal. A relative path, or one
// holding a control character, is refused: no quoting makes it a safe filter.
func (b *profile) quote(p string) (string, error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", herr.Newf(sandbox.CodeLaunchFailed, "Seatbelt path %q is not an absolute, clean path", p)
	}
	c, err := b.canon(p)
	if err != nil {
		return "", herr.Wrap(sandbox.CodeLaunchFailed, err, "resolve the Seatbelt path "+p)
	}
	if strings.ContainsFunc(c, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", herr.Newf(sandbox.CodeLaunchFailed, "Seatbelt path %q holds a control character", c)
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(c) + `"`, nil
}

// seatbeltBackend is Seatbelt (DH-D-SANDBOX-5): the stage runs as the command
// of `sandbox-exec -p <profile>`.
type seatbeltBackend struct {
	exec  string
	stat  func(string) (os.FileInfo, error)
	temp  func() []string
	stage stageRunner
}

// Seatbelt is the Seatbelt backend. A missing sandbox-exec fails every probe, so
// Apple removing it shows as unavailable before the first command
// (sandbox-local.4).
func Seatbelt() Backend { return newSeatbelt(SandboxExec, os.Stat, sharedTemp, runStage) }

func newSeatbelt(exec string, stat func(string) (os.FileInfo, error), temp func() []string, stage stageRunner) *seatbeltBackend {
	return &seatbeltBackend{exec: exec, stat: stat, temp: temp, stage: stage}
}

// sharedTemp is upstream's shared temp areas: /tmp and the per-user temp
// directory, each once.
func sharedTemp() []string {
	out := []string{"/tmp"}
	if d := filepath.Clean(os.TempDir()); filepath.IsAbs(d) && d != "/tmp" {
		out = append(out, d)
	}
	return out
}

func (b *seatbeltBackend) Name() sandbox.Backend { return sandbox.BackendSeatbelt }

func (b *seatbeltBackend) Custom() bool { return false }

func (b *seatbeltBackend) Probe(context.Context, string) (Probe, error) {
	return Probe{}, herr.New(sandbox.CodeUnavailable, "the Seatbelt probe needs the host (ProbeOn)")
}

// ProbeOn runs a probe stage under sandbox-exec with a read-only,
// network-denied policy.
func (b *seatbeltBackend) ProbeOn(ctx context.Context, h Host, canary string) (Probe, error) {
	p, err := probePolicy()
	if err != nil {
		return Probe{}, err
	}
	prefix, err := b.Prefix(h, p, canary)
	if err != nil {
		return Probe{}, err
	}
	return b.stage(ctx, h, launch.Plan{Kind: launch.Confined, Backend: sandbox.BackendSeatbelt, Canary: canary, Home: h.Home}, p, prefix)
}

// Prefix is `sandbox-exec -p <SeatbeltProfile>` for one start, every path
// resolved to the form Seatbelt matches.
func (b *seatbeltBackend) Prefix(h Host, p sandbox.Policy, canary string) ([]string, error) {
	if _, err := b.stat(b.exec); err != nil {
		return nil, herr.Wrap(sandbox.CodeUnavailable, err, "sandbox-exec not found")
	}
	text, err := SeatbeltProfile(SeatbeltArgs{Host: h, Canary: canary, Temp: b.temp(), Endpoint: p.Endpoint(), Canon: resolve, Policy: p})
	if err != nil {
		return nil, err
	}
	return []string{b.exec, "-p", text, "--"}, nil
}
