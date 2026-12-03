// Package ssh is the remote world's transport (DH-D-SANDBOX-8, C119): one
// Connection is the operator's OpenSSH client started through
// internal/world/subprocess, its standard streams carrying a yamux session
// (DH-ADR-SANDBOX-7) to the hidden `dsh ssh-helper` mode on the remote host
// (DH-ADR-SANDBOX-8). Stream 1 is JSON-RPC 2.0 control; every file body,
// program output and terminal is its own stream, opened by the host and named
// by id in the request that uses it. This package is the only importer of
// yamux (archtest).
//
// Failures are typed: a link that dies under a call is ssh/connection-lost, a
// mutating call caught by it is ssh/outcome-unknown and is not retried, a helper
// of another protocol or digest is ssh/helper-mismatch.
package ssh

import (
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// The reasons this package reports.
const (
	ReasonUnavailable       herr.Reason = "ssh/unavailable"
	ReasonConnectFailed     herr.Reason = "ssh/connect-failed"
	ReasonHelperMismatch    herr.Reason = "ssh/helper-mismatch"
	ReasonConnectionLost    herr.Reason = "ssh/connection-lost"
	ReasonOutcomeUnknown    herr.Reason = "ssh/outcome-unknown"
	ReasonClosed            herr.Reason = "ssh/closed"
	ReasonBadConfig         herr.Reason = "ssh/bad-config"
	ReasonUnsupportedRemote herr.Reason = "ssh/unsupported-remote"
	ReasonProtocol          herr.Reason = "ssh/protocol"
)

// Reasons lists every reason of the package.
var Reasons = []herr.Reason{
	ReasonUnavailable, ReasonConnectFailed, ReasonHelperMismatch, ReasonConnectionLost,
	ReasonOutcomeUnknown, ReasonClosed, ReasonBadConfig, ReasonUnsupportedRemote, ReasonProtocol,
}

// Protocol is the helper protocol this binary speaks; hello must match it.
const Protocol = 1

// HelperMode is the hidden CLI mode that serves the helper.
const HelperMode = "ssh-helper"

// The control methods.
const (
	MethodHello      = "hello"
	MethodHeartbeat  = "heartbeat"
	MethodClose      = "close"
	MethodRead       = "fs.read"
	MethodRun        = "proc.run"
	MethodTermOpen   = "term.open"
	MethodTermResize = "term.resize"
)

// Defaults.
const (
	DefaultRequestTimeout  = 30 * time.Second
	DefaultMaxMessageBytes = 1 << 20
	DefaultMaxPending      = 64
	DefaultLease           = 30 * time.Second
	DefaultReconnect       = 3
	MinLease               = 3 * time.Second
	MaxLease               = 10 * time.Minute
)

// Config names one remote world.
type Config struct {
	// Name is the world's name in messages and receipts; empty is Host.
	Name string
	// Host is the ssh destination: an alias of the operator's ssh config.
	Host string
	// HelperPath is the helper binary on the remote host.
	HelperPath string
	// HelperDigest, when set, is the SHA-256 hello must report.
	HelperDigest string
	// Workspace is the remote directory relative paths resolve against.
	Workspace string
	// RequestTimeout bounds hello and heartbeat.
	RequestTimeout time.Duration
	// MaxMessageBytes bounds one control frame.
	MaxMessageBytes int
	// MaxPending bounds requests in flight and unclaimed streams.
	MaxPending int
	// Lease is how long the helper lives without a request; the host renews it
	// every third of it.
	Lease time.Duration
	// Reconnect is how many dials one call may make.
	Reconnect int
	// Program is the ssh client; empty is "ssh" on PATH.
	Program string
	// Env are KEY=VALUE entries added to the ssh child's environment.
	Env []string
	// OnLost, when set, is told the cleanup receipts of earlier helper
	// instances a new link's hello reports (DH-ADR-SANDBOX-10), to log them.
	OnLost func(world string, lost []CleanupReceipt)
}

func (c Config) withDefaults() (Config, error) {
	if strings.TrimSpace(c.Host) == "" || strings.HasPrefix(c.Host, "-") {
		return c, herr.Newf(ReasonBadConfig, "ssh host %q is not a destination", c.Host)
	}
	if c.HelperPath == "" {
		return c, herr.New(ReasonBadConfig, "no helper path on the remote host")
	}
	if c.Name == "" {
		c.Name = c.Host
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.MaxMessageBytes <= 0 {
		c.MaxMessageBytes = DefaultMaxMessageBytes
	}
	if c.MaxPending <= 0 {
		c.MaxPending = DefaultMaxPending
	}
	if c.Lease == 0 {
		c.Lease = DefaultLease
	}
	if c.Lease < MinLease || c.Lease > MaxLease {
		return c, herr.Newf(ReasonBadConfig, "lease %s is outside %s..%s", c.Lease, MinLease, MaxLease)
	}
	if c.Reconnect <= 0 {
		c.Reconnect = DefaultReconnect
	}
	for _, e := range c.Env {
		if !strings.Contains(e, "=") {
			return c, herr.Newf(ReasonBadConfig, "environment entry %q is not KEY=VALUE", e)
		}
	}
	return c, nil
}

// HelloParams opens a helper session.
type HelloParams struct {
	Protocol    int    `json:"protocol"`
	Digest      string `json:"digest,omitempty"`
	LeaseMillis int64  `json:"leaseMillis,omitempty"`
}

// HelloResult is the helper's identity.
type HelloResult struct {
	Protocol int    `json:"protocol"`
	Digest   string `json:"digest"`
	Instance string `json:"instance"`
	Pid      int    `json:"pid"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	// Lost are the cleanup receipts of earlier instances no host saw end
	// (DH-ADR-SANDBOX-10); each is reported once and then removed.
	Lost []CleanupReceipt `json:"lost,omitempty"`
}

// MaxLostReceipts bounds the receipts one hello reports.
const MaxLostReceipts = 32

// CleanupReceipt is what a helper instance writes when its cleanup ends.
type CleanupReceipt struct {
	Instance string    `json:"instance"`
	Pid      int       `json:"pid"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	// Why is close, channel-ended, lease-lapsed or cancelled.
	Why string `json:"why"`
	// Stopped is how many programs and terminals were live when cleanup began.
	Stopped int `json:"stopped"`
	// Clean is whether every handler finished within the cleanup bound.
	Clean bool `json:"clean"`
}

// ReadParams asks for a file's bytes on Stream.
type ReadParams struct {
	Path   string `json:"path"`
	Stream uint32 `json:"stream"`
}

// ReadResult is what the helper sent.
type ReadResult struct {
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// RunParams starts a program whose output goes to Stream.
type RunParams struct {
	Argv   []string `json:"argv"`
	Dir    string   `json:"dir,omitempty"`
	Env    []string `json:"env,omitempty"`
	Stdin  []byte   `json:"stdin,omitempty"`
	Stream uint32   `json:"stream"`
}

// RunResult is the program's end.
type RunResult struct {
	ExitCode    int                 `json:"exitCode"`
	Confinement sandbox.Confinement `json:"confinement"`
}

// TermParams starts a program in a pseudo-terminal on Stream.
type TermParams struct {
	Argv   []string `json:"argv"`
	Dir    string   `json:"dir,omitempty"`
	Env    []string `json:"env,omitempty"`
	Cols   int      `json:"cols"`
	Rows   int      `json:"rows"`
	Stream uint32   `json:"stream"`
}

// TermResult is the terminal program's end.
type TermResult struct {
	ExitCode int `json:"exitCode"`
}

// ResizeParams resizes the terminal on Stream.
type ResizeParams struct {
	Stream uint32 `json:"stream"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

// String names the world for messages.
func (c Config) String() string { return fmt.Sprintf("ssh world %s (%s)", c.Name, c.Host) }
