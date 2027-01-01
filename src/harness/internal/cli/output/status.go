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

	"upstream/format-unsupported": Invalid,
	"upstream/unmapped":           Invalid,
	"upstream/missing-blob":       Invalid,
	"upstream/malformed":          Invalid,
	"upstream/unbalanced":         Invalid,
	"upstream/too-large":          Limit,

	"chatimport/bad-archive":         Invalid,
	"chatimport/unsupported-version": Invalid,
	"chatimport/bad-index":           Invalid,
	"chatimport/missing-entry":       Invalid,
	"chatimport/malformed":           Invalid,
	"chatimport/archive-too-large":   Limit,
	"chatimport/entry-too-large":     Limit,
	"chatimport/busy":                Busy,
	"chatimport/not-stored":          Failed,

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

	"inspect/unknown-provider": Invalid,
	"inspect/unknown-method":   Invalid,
	"inspect/unknown-target":   Invalid,
	"inspect/invalid-input":    Invalid,
	"inspect/unavailable":      Unavailable,
	"inspect/local-only":       Denied,
	"inspect/busy":             Busy,
	"inspect/too-large":        Limit,

	"egress/ca-unreadable":             Config,
	"egress/not-permitted":             Denied,
	"egress/refused-proxy-value":       Config,
	"egress/system-bypass-reversed":    Config,
	"egress/system-bypass-unsupported": Config,
	"egress/system-proxy-http-only":    Config,
	"egress/system-proxy-pac":          Config,
	"egress/system-proxy-unread":       Unavailable,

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

	"report/declaration":      Fatal,
	"report/undeclared-event": Invalid,
	"report/undeclared-field": Invalid,
	"report/missing-field":    Invalid,
	"report/field-value":      Invalid,

	"lsp/unavailable":           Unavailable,
	"lsp/unsupported-operation": Invalid,
	"lsp/outside-workspace":     Denied,
	"lsp/workspace-required":    Invalid,
	"lsp/server-exited":         Failed,
	"lsp/spawn-failed":          Unavailable,
	"lsp/protocol":              Failed,
	"lsp/message-too-large":     Limit,
	"lsp/malformed-response":    Failed,
	"lsp/server-error":          Failed,

	"web/undeclared-effect": Invalid,
	"web/route-invalid":     Invalid,
	"web/route-taken":       Busy,

	"web/credential-rejected":    Denied,
	"web/credential-unavailable": Unavailable,
	"web/forbidden-address":      Denied,
	"web/invalid-url":            Invalid,
	"web/not-logged":             Failed,
	"web/provider-ambiguous":     Config,
	"web/provider-duplicate":     Config,
	"web/provider-error":         Failed,
	"web/provider-missing":       Unavailable,
	"web/provider-unavailable":   Unavailable,
	"web/rate-limited":           Limit,
	"web/redirect-blocked":       Denied,
	"web/too-large":              Limit,
	"web/unsupported-content":    Unavailable,

	"mcp/authorization-required": Denied,
	"oauth/bad-callback":         Invalid,
	"oauth/insecure-endpoint":    Config,
	"oauth/issuer-failed":        Unavailable,
	"oauth/unknown-server":       Invalid,
	"oauth/wrong-resource":       Denied,

	"connector/bad-archive":      Invalid,
	"connector/bad-config":       Config,
	"connector/bad-registration": Invalid,
	"connector/bad-skillset":     Invalid,
	"connector/command-failed":   Failed,
	"connector/command-timeout":  Limit,
	"connector/digest-mismatch":  Invalid,
	"connector/output-too-large": Limit,
	"connector/remote-skillset":  Denied,
	"connector/tree-survivors":   Failed,
	"connector/unknown-cli":      Invalid,

	"forge/address-unknown":   Invalid,
	"forge/not-bound":         Invalid,
	"forge/not-found":         Invalid,
	"forge/output-too-large":  Limit,
	"forge/provider-conflict": Config,
	"forge/provider-invalid":  Invalid,
	"forge/rate-limited":      Limit,
	"forge/unauthenticated":   Denied,
	"forge/unavailable":       Unavailable,

	"listen/bind-invalid":     Config,
	"listen/bind-unspecified": Config,
	"listen/insecure-remote":  Config,
	"listen/mount-invalid":    Invalid,
	"listen/mount-taken":      Busy,
	"listen/tls":              Config,
	"listen/compression":      Config,
	"listen/peer-invalid":     Config,
	"listen/starting":         Unavailable,
	"listen/internal":         Failed,

	"auth/config":          Config,
	"auth/denied":          Denied,
	"auth/host":            Denied,
	"auth/origin":          Denied,
	"auth/principal":       Invalid,
	"auth/source":          Denied,
	"auth/token-parameter": Invalid,
	"auth/unauthorized":    Denied,
	"auth/unknown-peer":    Invalid,
	"auth/untrusted-peer":  Denied,

	"secret/bad-env-file":         Invalid,
	"secret/bad-reference":        Invalid,
	"secret/empty":                Invalid,
	"secret/key-lost":             Unavailable,
	"secret/key-missing":          Unavailable,
	"secret/keychain-unavailable": Unavailable,
	"secret/not-configured":       Unavailable,
	"secret/read-only":            Denied,
	"secret/revoked":              Cancelled,
	"secret/source":               Unavailable,
	"secret/stale-revision":       Busy,
	"secret/store-busy":           Busy,
	"secret/store-corrupt":        Failed,
	"secret/use-failed":           Failed,

	"settings/not-live":   Invalid,
	"settings/overridden": Busy,
	"settings/provider":   Invalid,
	"settings/unsaved":    Failed,

	"share/closed":            Invalid,
	"share/config":            Config,
	"share/elsewhere":         Unavailable,
	"share/insecure-listener": Unavailable,
	"share/invalid-lifetime":  Invalid,
	"share/invite":            Denied,
	"share/limit":             Limit,
	"share/no-session":        Invalid,
	"share/not-acknowledged":  Invalid,
	"share/not-owner":         Denied,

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

	// dsh update (app-cli.md sec. 2): 1 verification or swap failed (the old
	// program is in place, or where the error says when putting it back failed
	// too), 4 the release host unreachable, 6 the program not owned.
	"update/declined":    Cancelled,
	"update/digest":      Failed,
	"update/fetch":       Unavailable,
	"update/manifest":    Failed,
	"update/no-platform": Unavailable,
	"update/no-source":   Unavailable,
	"update/not-newer":   Failed,
	"update/not-owned":   Busy,
	"update/signature":   Failed,
	"update/swap":        Failed,

	"workspace/archive-conflict":   Busy,
	"workspace/attached-elsewhere": Busy,
	"workspace/exists":             Busy,
	"workspace/invalid":            Invalid,
	"workspace/no-session":         Invalid,
	"workspace/not-a-directory":    Invalid,
	"workspace/not-found":          Invalid,
	"workspace/outside":            Invalid,
	"workspace/session-active":     Busy,

	"sharing/claimed":            Config,
	"sharing/disabled":           Denied,
	"sharing/no-endpoint":        Unavailable,
	"sharing/off":                Denied,
	"sharing/not-per-origin":     Invalid,
	"sharing/origin-not-allowed": Denied,
	"sharing/released":           Cancelled,
	"sharing/unregistered":       Invalid,
	"sharing/withdrawn":          Cancelled,

	"speech/busy":                 Busy,
	"speech/failed":               Failed,
	"speech/invalid-audio":        Invalid,
	"speech/sharing-off":          Denied,
	"speech/timeout":              Limit,
	"speech/too-large":            Limit,
	"speech/unavailable":          Unavailable,
	"speech/unknown-provider":     Invalid,
	"speech/unsupported-language": Invalid,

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
	"subprocess/terminal":         Invalid,
	"subprocess/tree-owner":       Failed,
	"subprocess/tree-survivors":   Failed,

	"fs/aborted":           Cancelled,
	"fs/already-exists":    Busy,
	"fs/ambiguous-edit":    Invalid,
	"fs/edit-not-found":    Invalid,
	"fs/invalid-path":      Invalid,
	"fs/io":                Failed,
	"fs/match-count":       Invalid,
	"fs/not-directory":     Invalid,
	"fs/not-found":         Invalid,
	"fs/no-image-input":    Unavailable,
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

	"translate/bad-response":       Failed,
	"translate/duplicate-provider": Config,
	"translate/failed":             Failed,
	"translate/invalid":            Invalid,
	"translate/no-route":           Unavailable,
	"translate/not-translatable":   Invalid,
	"translate/unavailable":        Unavailable,
	"translate/unknown-provider":   Config,

	"workdir/invalid":            Invalid,
	"workdir/notice-undelivered": Unavailable,
	"workdir/removing":           Busy,
	"workdir/unavailable":        Unavailable,
	"workdir/undurable":          Unavailable,

	"worktree/already-exists":   Busy,
	"worktree/git-failed":       Failed,
	"worktree/invalid":          Invalid,
	"worktree/not-a-repository": Invalid,
	"worktree/not-found":        Invalid,
	"worktree/outside-roots":    Denied,
	"worktree/uncertain":        Cancelled,

	"account/kind-not-accepted": Config,
	"account/kind-withdrawn":    Config,
	"account/origin-refused":    Denied,
	"account/redirect-refused":  Denied,
	"account/unknown-kind":      Config,

	"browser/busy":               Busy,
	"browser/credential-field":   Denied,
	"browser/download-refused":   Denied,
	"browser/lost":               Unavailable,
	"browser/navigation-refused": Denied,
	"browser/stale-reference":    Invalid,
	"browser/start-timeout":      Limit,
	"browser/too-old":            Unavailable,
	"browser/unavailable":        Unavailable,
	"browser/unknown-tab":        Invalid,
	"computer/busy":              Busy,
	"computer/lost":              Unavailable,
	"computer/stale-reference":   Invalid,
	"computer/target-refused":    Denied,
	"computer/unavailable":       Unavailable,
	"computer/unsupported":       Unavailable,

	"compact/changed":            Busy,
	"compact/invalid-arguments":  Invalid,
	"compact/nothing-to-compact": Invalid,
	"compact/persistence":        Failed,
	"compact/summary-failed":     Failed,

	"recall/invalid-ref":    Invalid,
	"recall/not-found":      Invalid,
	"recall/not-in-session": Denied,

	"timeline/denied":    Denied,
	"timeline/invalid":   Invalid,
	"timeline/limit":     Limit,
	"timeline/not-found": Invalid,

	"dirbrowse/denied":        Denied,
	"dirbrowse/exists":        Busy,
	"dirbrowse/invalid":       Invalid,
	"dirbrowse/not-found":     Invalid,
	"dirbrowse/outside-roots": Denied,

	"feedback/full":      Limit,
	"feedback/invalid":   Invalid,
	"feedback/refused":   Denied,
	"feedback/stale":     Busy,
	"feedback/unknown":   Invalid,
	"feedback/withdrawn": Cancelled,

	"upload/busy":                 Busy,
	"upload/invalid":              Invalid,
	"upload/needs-reconfirmation": Busy,
	"upload/none":                 Invalid,
	"upload/redactor":             Failed,
	"upload/unavailable":          Unavailable,
	"upload/unrecorded":           Failed,

	"goal/completion-rejected": Denied,
	"goal/exists":              Busy,
	"goal/forbidden":           Denied,
	"goal/illegal-transition":  Busy,
	"goal/invalid":             Invalid,
	"goal/none":                Invalid,
	"goal/no-session":          Invalid,
	"goal/stale":               Busy,
	"goal/state-corrupt":       Failed,

	"hooks/trust-refused": Denied,

	"identity/not-enabled": Denied,

	"office/busy":                     Busy,
	"office/failed":                   Failed,
	"office/input-too-large":          Limit,
	"office/invalid-document":         Invalid,
	"office/invalid-output":           Failed,
	"office/invalid-request":          Invalid,
	"office/model-has-no-image-input": Unavailable,
	"office/output-too-large":         Limit,
	"office/range":                    Invalid,
	"office/source-changed":           Busy,
	"office/timeout":                  Limit,
	"office/unavailable":              Unavailable,
	"office/unsupported-format":       Invalid,

	"openpath/owner-local":  Denied,
	"openpath/path-refused": Invalid,
	"openpath/start-failed": Failed,
	"openpath/unknown-app":  Invalid,
	"openpath/unregistered": Invalid,

	"otlplog/closed":    Unavailable,
	"otlplog/no-permit": Denied,
	"otlplog/options":   Config,
	"otlplog/record":    Invalid,

	"plan/inherited":          Invalid,
	"plan/invalid":            Invalid,
	"plan/no-reviewer":        Denied,
	"plan/no-session":         Invalid,
	"plan/not-active":         Invalid,
	"plan/review-interrupted": Cancelled,
	"plan/revision-requested": Denied,
	"plan/state-corrupt":      Failed,

	"preview/invalid-sheet": Invalid,

	"proc/bad-size":        Invalid,
	"proc/program-exited":  Unavailable,
	"proc/pty-closed":      Unavailable,
	"proc/pty-unavailable": Unavailable,
	"proc/unsupported":     Unavailable,

	"sessionref/not-visible": Invalid,

	"shellpty/unknown-dialect": Invalid,

	"skill/invalid-name":        Invalid,
	"skill/not-found":           Invalid,
	"skill/not-model-invocable": Denied,
	"skill/not-user-invocable":  Denied,
	"skill/read-failed":         Failed,
	"skill/too-large":           Limit,

	"terminal/failed":         Failed,
	"terminal/foreign-owner":  Denied,
	"terminal/invalid-input":  Invalid,
	"terminal/job-refused":    Unavailable,
	"terminal/mode-fenced":    Busy,
	"terminal/not-found":      Invalid,
	"terminal/person-control": Denied,
	"terminal/screen-failed":  Failed,
	"terminal/send-busy":      Busy,
	"terminal/service-closed": Unavailable,
	"terminal/setup-failed":   Failed,
	"terminal/unknown-type":   Invalid,
	"terminal/wider-mode":     Denied,

	"userterm/bad-id":     Invalid,
	"userterm/cap":        Limit,
	"userterm/closed":     Unavailable,
	"userterm/not-found":  Invalid,
	"userterm/shutdown":   Unavailable,
	"userterm/superseded": Busy,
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
