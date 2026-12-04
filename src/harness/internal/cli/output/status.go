package output

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The exit statuses: one closed table for every command (app-cli.md §6.2.4,
// tech-spec §5.5). Statuses 1 to 8 are result classes that mean the same in every
// command; the others are process-level.
//
// Usage is 64 (EX_USAGE), as app-cli.md §6.2.4 and decision M1-D-BOOT-3 (A) fix
// it, so that 2 stays with the Go runtime's exit after an unrecovered panic: no
// command returns 2 (DH-T-CLI-6).
const (
	OK          = 0
	Failed      = 1
	Denied      = 3
	Unavailable = 4
	Invalid     = 5
	Busy        = 6
	Limit       = 7
	Cancelled   = 8
	Usage       = 64
	Fatal       = 70
	Config      = 78
	Forced      = 124
	Stalled     = 125
	Interrupted = 130
)

// StatusInfo describes one exit status for the command reference.
type StatusInfo struct {
	Code    int    `json:"code"`
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

// Statuses is the closed exit table, in code order.
func Statuses() []StatusInfo {
	return []StatusInfo{
		{OK, "ok", "Success; also help and version"},
		{Failed, "failed", "The thing asked for ran and failed"},
		{Denied, "denied", "Denied by policy, a guard or a person"},
		{Unavailable, "unavailable", "Unavailable: no host, no endpoint, a capability that is missing"},
		{Invalid, "invalid", "Invalid input or not found: an unknown session, tool or profile"},
		{Busy, "busy", "Busy or conflict"},
		{Limit, "limit", "A limit or a timeout ended the work"},
		{Cancelled, "cancelled", "Cancelled, or the outcome is unknown"},
		{Usage, "usage", "Usage error: unknown command or flag, a broken rule between flags, a missing argument"},
		{Fatal, "fatal", "Fatal error with a report written"},
		{Config, "config", "The configuration cannot be composed, or a required entry failed to load"},
		{Forced, "forced", "Forced exit: the exit deadline passed during shutdown"},
		{Stalled, "stalled", "A stdio client stopped reading"},
		{Interrupted, "interrupted", "Interrupted by Ctrl-C"},
	}
}

// codes maps every error code the harness declares to its status. A code missing
// here is status Failed; TestEveryReasonHasAStatus keeps the table complete.
var codes = map[herr.Reason]int{
	ReasonUsage:        Usage,
	"cli/interrupted":  Interrupted,
	ReasonFailed:       Failed,
	ReasonUnavailable:  Unavailable,
	ReasonClosed:       Failed,
	ReasonTwoDocuments: Fatal,

	"profile/unknown":          Invalid,
	"profile/bad-layer":        Config,
	"profile/bad-bundle":       Config,
	"profile/missing-required": Config,
	"profile/uncovered":        Config,
	"profile/bad-optional":     Config,
	"profile/bad-sharing":      Config,
	"profile/disabled":         Unavailable,

	"acp/turn-failed":   Failed,
	"acp/mcp-failed":    Unavailable,
	"acp/preset-failed": Config,

	"attachment/corrupt":          Failed,
	"attachment/invalid-image":    Invalid,
	"attachment/not-found":        Invalid,
	"attachment/read-failed":      Failed,
	"attachment/too-large":        Limit,
	"attachment/unsupported-type": Invalid,

	"llm/unknown-route": Config,

	"session/owned":          Busy,
	"session/not-found":      Invalid,
	"session/exists":         Busy,
	"session/seq-conflict":   Busy,
	"store/damaged":          Failed,
	"store/busy":             Busy,
	"store/invalid-export":   Invalid,
	"store/export-too-large": Limit,

	"boot/required":         Config,
	"boot/host-preparation": Fatal,
	"boot/panic":            Fatal,

	"config/busy":         Busy,
	"config/computed":     Invalid,
	"config/not-writable": Config,
	"config/rejected":     Config,
	"config/shadowed":     Busy,
	"config/stale":        Busy,
	"config/stopping":     Busy,
	"config/protected":    Denied,

	"plugins/invalid":   Invalid,
	"plugins/not-found": Invalid,
	"plugins/exists":    Busy,
	"plugins/closed":    Unavailable,
	"plugins/in-use":    Busy,

	"egress/ca-unreadable":       Config,
	"egress/not-permitted":       Denied,
	"egress/refused-proxy-value": Config,

	"home/io":            Failed,
	"home/not-directory": Invalid,
	"home/not-private":   Denied,
	"home/remote":        Denied,

	"homedir/no-user-home": Unavailable,

	"launch/bad-env-file":   Config,
	"launch/facts":          Failed,
	"launch/forbidden-name": Invalid,
	"launch/read":           Failed,
	"launch/config":         Config,
	"launch/taken":          Busy,
	"launch/session-busy":   Busy,
	"launch/io":             Failed,
	"launch/no-channel":     Unavailable,
	"launch/no-stop":        Unavailable,
	"launch/print-failed":   Failed,
	"launch/not-ready":      Unavailable,

	"host/not-running":     Unavailable,
	"host/unreachable":     Unavailable,
	"host/already-running": Busy,
	"host/no-report":       Invalid,
	"host/record":          Failed,
	"host/bad-record":      Invalid,
	"listen/flag":          Usage,

	"web/undeclared-effect": Invalid,
	"web/route-invalid":     Invalid,
	"web/route-taken":       Busy,

	"listen/bind-invalid":     Config,
	"listen/bind-unspecified": Config,
	"listen/insecure-remote":  Config,
	"listen/mount-invalid":    Invalid,
	"listen/mount-taken":      Busy,
	"listen/tls":              Config,
	"listen/compression":      Config,
	"listen/peer-invalid":     Config,

	"auth/config":          Config,
	"auth/host":            Denied,
	"auth/origin":          Denied,
	"auth/principal":       Invalid,
	"auth/source":          Denied,
	"auth/token-parameter": Invalid,
	"auth/unauthorized":    Denied,
	"auth/unknown-peer":    Invalid,
	"auth/untrusted-peer":  Denied,

	"secret/bad-env-file":   Invalid,
	"secret/bad-reference":  Invalid,
	"secret/empty":          Invalid,
	"secret/key-lost":       Unavailable,
	"secret/not-configured": Unavailable,
	"secret/read-only":      Denied,
	"secret/revoked":        Cancelled,
	"secret/source":         Unavailable,
	"secret/stale-revision": Busy,
	"secret/store-busy":     Busy,
	"secret/store-corrupt":  Failed,
	"secret/use-failed":     Failed,

	"settings/not-live":   Invalid,
	"settings/overridden": Busy,
	"settings/unsaved":    Failed,

	"spill/not-found":   Invalid,
	"spill/not-owner":   Denied,
	"spill/not-private": Denied,
	"spill/too-large":   Limit,

	"storage/authority":      Config,
	"storage/busy":           Busy,
	"storage/invalid":        Invalid,
	"storage/record-version": Config,
	"storage/undecodable":    Failed,

	"ui/keys-conflict": Invalid,
	"ui/keys-invalid":  Invalid,
	"ui/keys-unknown":  Invalid,
	"ui/pref-invalid":  Invalid,
	"ui/pref-unknown":  Invalid,

	"workspace/archive-conflict":   Busy,
	"workspace/attached-elsewhere": Busy,
	"workspace/exists":             Busy,
	"workspace/invalid":            Invalid,
	"workspace/no-session":         Invalid,
	"workspace/not-a-directory":    Invalid,
	"workspace/not-found":          Invalid,
	"workspace/outside":            Invalid,
	"workspace/session-active":     Busy,

	"sharing/claimed":      Config,
	"sharing/disabled":     Denied,
	"sharing/no-endpoint":  Unavailable,
	"sharing/off":          Denied,
	"sharing/released":     Cancelled,
	"sharing/unregistered": Invalid,
	"sharing/withdrawn":    Cancelled,

	"subprocess/bad-argument":     Invalid,
	"subprocess/batch-refused":    Denied,
	"subprocess/canceled":         Cancelled,
	"subprocess/deadline":         Limit,
	"subprocess/detached":         Invalid,
	"subprocess/empty-argv":       Invalid,
	"subprocess/hard-limit":       Limit,
	"subprocess/line-too-long":    Limit,
	"subprocess/no-launch":        Invalid,
	"subprocess/not-found":        Unavailable,
	"subprocess/output-limit":     Limit,
	"subprocess/peer-unknown":     Unavailable,
	"subprocess/relative-program": Invalid,
	"subprocess/spill-dropped":    Limit,
	"subprocess/start-failed":     Failed,
	"subprocess/tree-owner":       Failed,
	"subprocess/tree-survivors":   Failed,

	"fs/aborted":           Cancelled,
	"fs/already-exists":    Busy,
	"fs/ambiguous-edit":    Invalid,
	"fs/edit-not-found":    Invalid,
	"fs/invalid-path":      Invalid,
	"fs/io":                Failed,
	"fs/not-directory":     Invalid,
	"fs/not-found":         Invalid,
	"fs/not-observed":      Invalid,
	"fs/not-regular-file":  Invalid,
	"fs/not-text":          Invalid,
	"fs/patch-mismatch":    Invalid,
	"fs/permission-denied": Denied,
	"fs/same-target":       Invalid,
	"fs/sandbox-denied":    Denied,
	"fs/stale-version":     Busy,
	"fs/timeout":           Limit,
	"fs/too-large":         Limit,

	"sandbox/ceiling":                  Denied,
	"sandbox/enforcement-insufficient": Denied,
	"sandbox/consent-denied":           Denied,
	"sandbox/escalation-rejected":      Denied,
	"sandbox/exec-failed":              Failed,
	"sandbox/home-writable":            Denied,
	"sandbox/invalid-mode":             Invalid,
	"sandbox/invalid-root":             Invalid,
	"sandbox/launch-failed":            Failed,
	"sandbox/network-unenforceable":    Denied,
	"sandbox/preparation-failed":       Failed,
	"sandbox/unavailable":              Unavailable,

	"ssh/bad-config":         Config,
	"ssh/closed":             Cancelled,
	"ssh/connect-failed":     Unavailable,
	"ssh/connection-lost":    Unavailable,
	"ssh/helper-mismatch":    Denied,
	"ssh/outcome-unknown":    Cancelled,
	"ssh/protocol":           Failed,
	"ssh/unavailable":        Unavailable,
	"ssh/unsupported-remote": Unavailable,

	"shellexec/bad-config":    Config,
	"shellexec/bad-limits":    Config,
	"shellexec/bad-request":   Invalid,
	"shellexec/not-found":     Unavailable,
	"shellexec/script-failed": Failed,
	"shellexec/stopped":       Cancelled,
	"shellexec/timed-out":     Limit,

	"shellenv/bad-key":            Invalid,
	"shellenv/contributor-failed": Failed,
	"shellenv/secrets-unknown":    Unavailable,
	"shellenv/undeclared":         Invalid,

	"stdio/claimed":        Invalid,
	"stdio/client-stalled": Stalled,
	"stdio/output-failed":  Unavailable,

	"replay/request-mismatch": Invalid,
	"replay/unconsumed":       Failed,
	"replay/unscripted":       Invalid,

	"title/invalid":          Invalid,
	"title/no-input":         Invalid,
	"title/no-route":         Unavailable,
	"title/pinned":           Busy,
	"title/rejected":         Failed,
	"title/superseded":       Busy,
	"title/unavailable":      Unavailable,
	"title/unknown-provider": Config,

	"workdir/invalid":            Invalid,
	"workdir/notice-undelivered": Unavailable,
	"workdir/unavailable":        Unavailable,
	"workdir/undurable":          Unavailable,
}

// Status maps err to its exit status: nil is OK, a cancelled context Cancelled, an
// expired deadline Limit, and a coded error the status of its innermost code.
func Status(err error) int {
	if err == nil {
		return OK
	}
	var exit exitError
	if errors.As(err, &exit) {
		return int(exit)
	}
	if r, ok := herr.ReasonOf(err); ok {
		if status, ok := codes[r]; ok {
			return status
		}
		return Failed
	}
	switch {
	case errors.Is(err, context.Canceled):
		return Cancelled
	case errors.Is(err, context.DeadlineExceeded):
		return Limit
	}
	return Failed
}

// Known reports whether the table lists the code.
func Known(r herr.Reason) bool {
	_, ok := codes[r]
	return ok
}

// exitError is a status whose diagnostics were already printed.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Exit returns status as an error that Status maps back to it and Result.Fail
// does not print: the run that returned it (a profile launch) already printed its
// own diagnostics. Status 0 is nil.
func Exit(status int) error {
	if status == OK {
		return nil
	}
	return exitError(status)
}

// reported reports whether err is an Exit status.
func reported(err error) bool {
	var exit exitError
	return errors.As(err, &exit)
}
