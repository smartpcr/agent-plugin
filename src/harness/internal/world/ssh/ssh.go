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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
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
	MethodRunStop    = "proc.stop"
	MethodTermOpen   = "term.open"
	MethodTermResize = "term.resize"
	MethodTermSignal = "term.signal"
	MethodAckLost    = "receipts.ack"
	MethodStat       = "fs.stat"
	MethodList       = "fs.list"
	MethodWrite      = "fs.write"
	MethodDelete     = "fs.delete"
	MethodMove       = "fs.move"
	MethodWatch      = "fs.watch"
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

// The helper's end budget. A helper that is asked to close, or whose channel
// ends, stops every program it started and only then writes its cleanup
// receipt and leaves (DH-ADR-SANDBOX-10). The helper's waits and the host's
// wait for a closing helper (closeWait) are both stated with these, so the
// host cannot give up on a helper that is still inside its own bounds.
const (
	// HelperCloseLinger bounds how long a closed helper waits for the host to
	// hang up before it starts its cleanup.
	HelperCloseLinger = time.Second
	// HelperFlushBound bounds the flush of the replies a closed helper still
	// has queued for the host.
	HelperFlushBound = 2 * time.Second
	// HelperCleanupBound bounds the wait for an ending instance's handlers,
	// each of which runs the stop ladder of its program; past it the receipt is
	// written anyway and says the cleanup was not clean.
	HelperCleanupBound = 30 * time.Second
	// HelperEndBudget is the longest a closed helper takes to reach the write
	// of its receipt.
	HelperEndBudget = HelperCloseLinger + HelperFlushBound + HelperCleanupBound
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
	// Locks, when set, is the remote directory of the per-file mutation locks;
	// empty is the account's per-user default (world/fs/local's DefaultLockDir),
	// shared by every helper of every install and by a dsh running there, so all
	// of them coordinate on the same files. A guarded run names its own scratch.
	Locks string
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
	// Owner names this host to the helper: receipts are kept per owner, so a
	// connection reads only the receipts of instances it (or an earlier run
	// with the same owner) started. Empty is Name.
	Owner string
	// Former are owners this host used before Owner (at most MaxFormerOwners):
	// each hello has the helper re-file their receipts under Owner, so a
	// change of owner never strands a lost instance's receipt.
	Former []string
	// OnLost, when set, is told the cleanup receipts of earlier helper
	// instances a new link's hello reports (DH-ADR-SANDBOX-10), and the
	// problems the helper met keeping them, to log them. The receipts are
	// acknowledged, and only then removed, after OnLost returns.
	OnLost func(world string, lost []CleanupReceipt, problems []string)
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
	if c.Owner == "" {
		c.Owner = ownerOf(c.Name)
	}
	if !ValidOwner(c.Owner) {
		return c, herr.Newf(ReasonBadConfig, "receipt owner %q is not 1..64 of [A-Za-z0-9._-]", c.Owner)
	}
	if err := ValidFormer(c.Owner, c.Former); err != nil {
		return c, herr.Wrap(ReasonBadConfig, err, "former receipt owners")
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
	// Owner selects the receipts hello reports and names this instance's own.
	Owner string `json:"owner,omitempty"`
	// Former are owners whose receipts the helper re-files under Owner
	// before it reports the lost ones.
	Former []string `json:"former,omitempty"`
	// Workspace is the canonical workspace the connection's first helper pinned
	// (HelloResult.Workspace); a helper whose workspace resolves elsewhere now
	// (a link swapped in since) refuses every mutation.
	Workspace string `json:"workspace,omitempty"`
}

// MaxFormerOwners bounds HelloParams.Former.
const MaxFormerOwners = 4

// ValidFormer checks the former owners of owner: at most MaxFormerOwners,
// each a valid owner other than owner itself.
func ValidFormer(owner string, former []string) error {
	if len(former) > MaxFormerOwners {
		return fmt.Errorf("%d former owners, at most %d", len(former), MaxFormerOwners)
	}
	for _, f := range former {
		if !ValidOwner(f) || f == owner {
			return fmt.Errorf("former owner %q is not a valid owner other than %q", f, owner)
		}
	}
	return nil
}

// AckParams acknowledges reported receipts: the helper removes them.
type AckParams struct {
	Instances []string `json:"instances"`
}

// ValidOwner reports whether s may name a receipt owner: it becomes part of a
// file name on the remote host.
func ValidOwner(s string) bool {
	if s == "" || len(s) > 64 || s == "." || s == ".." {
		return false
	}
	for i := range len(s) {
		if !ownerByte(s[i]) {
			return false
		}
	}
	return true
}

func ownerByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// ownerOf maps a world name to a valid owner: other characters become '_'.
func ownerOf(name string) string {
	b := []byte(name)
	if len(b) > 64 {
		b = b[:64]
	}
	for i, c := range b {
		if !ownerByte(c) {
			b[i] = '_'
		}
	}
	if s := string(b); ValidOwner(s) {
		return s
	}
	return "_"
}

// HelloResult is the helper's identity.
type HelloResult struct {
	Protocol int    `json:"protocol"`
	Digest   string `json:"digest"`
	Instance string `json:"instance"`
	Pid      int    `json:"pid"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	// Lost are the cleanup receipts of the owner's earlier instances
	// (DH-ADR-SANDBOX-10); they stay on the remote host until acknowledged.
	Lost []CleanupReceipt `json:"lost,omitempty"`
	// ReceiptProblems are what went wrong keeping or reading receipts.
	ReceiptProblems []string `json:"receiptProblems,omitempty"`
	// Workspace is the canonical workspace the helper confines its changes to;
	// empty when it changes nothing.
	Workspace string `json:"workspace,omitempty"`
}

// MaxLostReceipts bounds the receipts one hello reports.
const MaxLostReceipts = 32

// MaxRetainedReceipts bounds the receipt files the remote host keeps, across
// owners; writing one more evicts the oldest and counts it in Evicted.
const MaxRetainedReceipts = 128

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
	// Evicted is how many older receipts writing this one removed to stay
	// within MaxRetainedReceipts.
	Evicted int `json:"evicted,omitempty"`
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

// StatParams asks for one remote file. Path is absolute on the remote host.
type StatParams struct {
	Path     string `json:"path"`
	NoFollow bool   `json:"noFollow,omitempty"`
}

// StatResult describes it: Path is canonical (symlinks resolved but a
// final one under NoFollow); a missing file has Exists false.
type StatResult struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Type   string `json:"type,omitempty"`
	Size   int64  `json:"size,omitempty"`
	// Meta is the version token: size, modification time and inode.
	Meta string `json:"meta,omitempty"`
}

// ListParams lists at most Limit entries of a remote directory.
type ListParams struct {
	Path  string `json:"path"`
	Limit int    `json:"limit"`
}

// ListEntry is one entry, Type as in StatResult.
type ListEntry struct {
	Name    string    `json:"name"`
	Type    string    `json:"type"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// ListResult is the listing, in name order.
type ListResult struct {
	Entries   []ListEntry `json:"entries"`
	Truncated bool        `json:"truncated,omitempty"`
}

// WatchParams watches a remote directory's entries (DH-D-SANDBOX-10): the
// helper writes one WatchListing line of JSON to Stream at once and again after
// every change, until the host closes the stream. A helper that cannot watch
// answers ssh/unsupported-remote and the host polls with fs.list instead.
type WatchParams struct {
	Path   string `json:"path"`
	Stream uint32 `json:"stream"`
	Limit  int    `json:"limit"`
}

// WatchListing is one line of a watch stream: the directory's entries now and
// how the helper learns of changes ("notify" or "poll").
type WatchListing struct {
	Mode      string      `json:"mode"`
	Entries   []ListEntry `json:"entries"`
	Truncated bool        `json:"truncated,omitempty"`
}

// The kinds of a WatchEvent.
const (
	WatchMode   = "mode"
	WatchCreate = "create"
	WatchChange = "change"
	WatchRemove = "remove"
	// WatchResync follows a reconnect: changes made while the connection was
	// down are reported after it, each once, and nothing before it is replayed.
	WatchResync = "resync"
)

// WatchEvent is one change Connection.Watch reports: Name the entry of a
// create, change or remove; Mode ("notify" or "poll") of a mode event.
type WatchEvent struct {
	Kind string
	Name string
	Mode string
}

// RunParams starts a program whose output goes to Stream.
type RunParams struct {
	Argv   []string `json:"argv"`
	Dir    string   `json:"dir,omitempty"`
	Env    []string `json:"env,omitempty"`
	Stdin  []byte   `json:"stdin,omitempty"`
	Stream uint32   `json:"stream"`
	// Unbounded says the call's policy is danger-full-access: the program runs
	// unconfined, reported as such.
	Unbounded bool `json:"unbounded,omitempty"`
	// Bounds is the call's confined policy when not Unbounded.
	Bounds
}

// Bounds is the confined policy of a remote program: the helper confines it
// with its own host's backend (sandbox.local's Linux chain) under that policy,
// its write roots narrowed to the workspace and resolved on the remote host,
// or refuses the start with sandbox/unavailable; it never runs one wider.
type Bounds struct {
	// Mode is read-only or workspace-write.
	Mode string `json:"mode,omitempty"`
	// Roots are the workspace-write roots, remote absolute paths.
	Roots []string `json:"roots,omitempty"`
	// Network is whether the call allows outbound network.
	Network bool `json:"network,omitempty"`
	// Require is the policy's enforcement requirement, "full" or "any" (empty
	// is "any"); a start that cannot give "full" is refused with
	// sandbox/enforcement-insufficient. It is sent for unbounded calls too.
	Require string `json:"require,omitempty"`
}

// RunStopParams asks the helper to stop the proc.run on Stream. The helper
// answers only once that run has ended: success means its tree stopped (or it
// had already ended), an error means the stop failed.
type RunStopParams struct {
	Stream uint32 `json:"stream"`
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
	// Unbounded and Bounds are RunParams'.
	Unbounded bool `json:"unbounded,omitempty"`
	Bounds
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

// SignalParams sends a signal to the program in the terminal on Stream:
// "interrupt", "terminate" or "hangup" (subprocess.TermSignal).
type SignalParams struct {
	Stream uint32 `json:"stream"`
	Signal string `json:"signal"`
}

// The signals of SignalParams, by subprocess.TermSignal.
var termSignals = map[subprocess.TermSignal]string{subprocess.Interrupt: "interrupt", subprocess.Terminate: "terminate", subprocess.Hangup: "hangup"}

// SignalName is sig's name on the wire; ok is false for a signal it has none for.
func SignalName(sig subprocess.TermSignal) (name string, ok bool) {
	name, ok = termSignals[sig]
	return name, ok
}

// ParseSignal is the subprocess.TermSignal a wire name names.
func ParseSignal(name string) (subprocess.TermSignal, bool) {
	for sig, n := range termSignals {
		if n == name {
			return sig, true
		}
	}
	return 0, false
}

// String names the world for messages.
func (c Config) String() string { return fmt.Sprintf("ssh world %s (%s)", c.Name, c.Host) }

// The kinds of a Guard on the wire.
const (
	// GuardAbsent holds only when the file does not exist.
	GuardAbsent = "absent"
	// GuardVersion holds only when the file exists with the Guard's version.
	GuardVersion = "version"
)

// Guard is a mutation's precondition on the wire (fs.Guard): Kind "" always
// holds; GuardVersion compares Digest (hex SHA-256) when set, else Meta. The
// helper checks it under its mutation lock, just before the change.
type Guard struct {
	Kind   string `json:"kind,omitempty"`
	Meta   string `json:"meta,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// WriteParams replaces, or creates with missing parents, the file Path with
// Data. Every mutation is confined by the helper to its workspace: a path
// outside it, or reached through a link leaving it, is fs/sandbox-denied.
type WriteParams struct {
	Path  string `json:"path"`
	Data  []byte `json:"data"`
	Guard Guard  `json:"guard"`
	// Roots are the call's write roots as the host resolved them on this host
	// (canonical, or the canonical path it would have when missing); the helper
	// narrows its workspace to them and refuses the change when none is left.
	Roots []string `json:"roots,omitempty"`
	// Unbounded says the call's policy names no roots (danger-full-access): the
	// workspace alone bounds it. Without it, empty Roots refuse the change.
	Unbounded bool `json:"unbounded,omitempty"`
}

// WriteResult is the written file: its canonical path and new version.
type WriteResult struct {
	Path    string `json:"path"`
	Created bool   `json:"created"`
	Meta    string `json:"meta"`
	Digest  string `json:"digest"`
	// DurabilityUnknown, when set, says the content is in place but the sync
	// after it failed (fs.WriteOutcome.DurabilityUnknown).
	DurabilityUnknown string `json:"durabilityUnknown,omitempty"`
}

// DeleteParams removes the file Path (never a directory; a final link is
// removed, not followed).
type DeleteParams struct {
	Path      string   `json:"path"`
	Guard     Guard    `json:"guard"`
	Roots     []string `json:"roots,omitempty"`
	Unbounded bool     `json:"unbounded,omitempty"`
}

// DeleteResult reports whether the file existed.
type DeleteResult struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
}

// MoveParams renames From to To inside the workspace.
type MoveParams struct {
	From      string   `json:"from"`
	To        string   `json:"to"`
	Overwrite bool     `json:"overwrite,omitempty"`
	FromGuard Guard    `json:"fromGuard"`
	ToGuard   Guard    `json:"toGuard"`
	Roots     []string `json:"roots,omitempty"`
	Unbounded bool     `json:"unbounded,omitempty"`
}

// MoveResult reports whether an existing destination was replaced.
type MoveResult struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Replaced bool   `json:"replaced"`
}
