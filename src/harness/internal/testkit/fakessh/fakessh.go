// Package fakessh is the test kit's service:fake-ssh (TC-14): Build compiles the
// fake OpenSSH client (./cmd/ssh) as `ssh` into a test's temp directory, and
// Options render the FAKE_SSH_* switches that steer it. The fake runs the
// remote helper command in its own process over its standard streams, so the
// host side is exercised end to end without a network.
package fakessh

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Package is the fake's import path.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh/cmd/ssh"

// Build compiles the fake into a temp directory and returns its absolute path;
// the file is named ssh (ssh.exe on Windows).
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}

// BuildTo compiles the fake into dir, for a TestMain that shares one build
// across a package's tests; the caller removes dir.
func BuildTo(dir string) (string, error) {
	env := subprocess.Env(os.Environ())
	gobin, err := subprocess.Lookup("go", env)
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "ssh")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	r, err := subprocess.Run(context.Background(), subprocess.Spec{
		Argv: append(append([]string{gobin, "build", "-o", out}, launcher.CoverFlags()...), Package), Env: env, Grace: launcher.Grace,
		Launch: sandbox.Trusted("fakessh: go build of the test kit's fake ssh"),
	}, subprocess.RunOptions{})
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("go build %s: exit %d\n%s%s", Package, r.ExitCode, r.Stdout.Bytes, r.Stderr.Bytes)
	}
	return out, nil
}

// Options steer one fake.
type Options struct {
	// ExitAfter, when positive, ends the fake abruptly (exit 255) once it has
	// written that many bytes to its standard output: a dropped connection.
	ExitAfter int64
	// Protocol, when not zero, is the protocol the helper announces.
	Protocol int
	// Digest, when set, is the digest the helper announces.
	Digest string
	// Record, when set, is a file the fake appends "start <pid>", "exit <pid>"
	// and "cut <pid>" lines to.
	Record string
	// Refuse, when set, makes the fake print it and exit 255 as a failed ssh.
	Refuse string
	// Root, when set, is a directory standing for the remote's /, where the
	// install lines (uname, mkdir, cat, chmod, mv, sha256sum) run.
	Root string
	// Uname, when set, is what `uname -s -m` prints; "Linux x86_64" otherwise.
	Uname string
	// Truncate, when positive, keeps only that many bytes of what `cat > FILE`
	// receives, as a cut upload that still exited 0.
	Truncate int
	// Stall names the shell commands (cat, rm, ...) that hang instead of running,
	// as a remote that stopped answering.
	Stall []string
	// Receipts is the helper's cleanup receipt directory; empty writes none.
	Receipts string
	// Locks, when set, stands for the account's default mutation lock directory
	// (the helper's when the command names no --locks); otherwise the per-user
	// default. A --locks the command names wins, under Root when that is set.
	Locks string
	// StopFault, when set, makes the helper report every stop of a cancelled
	// run as failed with this message (after stopping it): a tree that would
	// not stop.
	StopFault string
	// NoWatch makes the helper answer fs.watch as unsupported, so the host
	// polls; without it the helper watches (the watch-capable mode).
	NoWatch bool
	// OldHelper makes the helper lack fs.watch altogether, as one of the same
	// protocol built before it (jsonrpc/method-not-found), so the host polls.
	OldHelper bool
	// Drop, when set, is a file whose appearance drops the connection once: the
	// fake that removes it ends abruptly (exit 255), and a redial is served.
	// The fake records "cut" before it ends and serves until then, so the
	// record does not say the connection is gone; the connection's state does.
	Drop string
	// Hold, when set, is a file whose presence keeps a starting fake waiting,
	// before it records "start" or serves anything, until the file is removed
	// (at most a minute): a remote that cannot be reached yet. A fake already
	// running is not affected.
	Hold string
	// ReceiptDelay, when positive, makes an ending helper wait that long
	// between stopping its programs and writing its cleanup receipt: a remote
	// that is slow to finish its cleanup.
	ReceiptDelay time.Duration
}

// Env is the switches as KEY=VALUE entries for the ssh child's environment.
func (o Options) Env() []string {
	var env []string
	if o.ExitAfter > 0 {
		env = append(env, "FAKE_SSH_EXIT_AFTER="+strconv.FormatInt(o.ExitAfter, 10))
	}
	if o.Protocol != 0 {
		env = append(env, "FAKE_SSH_PROTOCOL="+strconv.Itoa(o.Protocol))
	}
	if o.NoWatch {
		env = append(env, "FAKE_SSH_NO_WATCH=1")
	}
	if o.OldHelper {
		env = append(env, "FAKE_SSH_OLD_HELPER=1")
	}
	if o.Drop != "" {
		env = append(env, "FAKE_SSH_DROP="+o.Drop)
	}
	if o.Hold != "" {
		env = append(env, "FAKE_SSH_HOLD="+o.Hold)
	}
	if o.StopFault != "" {
		env = append(env, "FAKE_SSH_STOP_FAULT="+o.StopFault)
	}
	if o.ReceiptDelay > 0 {
		env = append(env, "FAKE_SSH_RECEIPT_DELAY="+o.ReceiptDelay.String())
	}
	if o.Digest != "" {
		env = append(env, "FAKE_SSH_DIGEST="+o.Digest)
	}
	if o.Record != "" {
		env = append(env, "FAKE_SSH_RECORD="+o.Record)
	}
	if o.Root != "" {
		env = append(env, "FAKE_SSH_ROOT="+o.Root)
	}
	if o.Truncate > 0 {
		env = append(env, "FAKE_SSH_TRUNCATE="+strconv.Itoa(o.Truncate))
	}
	if len(o.Stall) > 0 {
		env = append(env, "FAKE_SSH_STALL="+strings.Join(o.Stall, ","))
	}
	if o.Receipts != "" {
		env = append(env, "FAKE_SSH_RECEIPTS="+o.Receipts)
	}
	if o.Locks != "" {
		env = append(env, "FAKE_SSH_LOCKS="+o.Locks)
	}
	if o.Uname != "" {
		env = append(env, "FAKE_SSH_UNAME="+o.Uname)
	}
	if o.Refuse != "" {
		env = append(env, "FAKE_SSH_REFUSE="+o.Refuse)
	}
	return env
}

// Records reads the record file's lines ("start 123", "exit 123", ...).
func Records(t testing.TB, path string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("fakessh: read the record: %v", err)
	}
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
