// Package plugin is the contract of the plugin protocol host (C133, C134;
// docs/harness/areas/extensions.md §6.1): the manifest a plugin directory carries,
// the closed capability table, the method table every plugin-to-host message is
// checked against, and the error reasons. It is the one package other areas import;
// it holds data and runs nothing (DH-ADR-EXT-1, DH-ADR-EXT-6).
package plugin

import "time"

// ManifestFile is the manifest's name at the root of a plugin directory.
const ManifestFile = "dsh-plugin.json"

// ManifestFormat is the one manifest format this build reads.
const ManifestFormat = 1

// MaxManifestBytes bounds the manifest file.
const MaxManifestBytes = 64 << 10

// ID is a plugin id: the manifest's name.
type ID string

// Protocols a plugin process speaks on its standard input and output.
const (
	ProtocolPlugin = "plugin"
	ProtocolMCP    = "mcp"
)

// Manifest is dsh-plugin.json (extensions.md §6.2, DH-ADR-EXT-2). It is decoded
// strictly: an unknown key or a wrong type is a problem with its position.
type Manifest struct {
	Format           int          `json:"manifest"`
	Name             ID           `json:"name" dsh:"pattern=^[a-z][a-z0-9-]{1,31}$"`
	Version          string       `json:"version"`
	Title            string       `json:"title,omitempty" dsh:"max=80"`
	Description      string       `json:"description,omitempty" dsh:"max=500"`
	Protocol         string       `json:"protocol" dsh:"enum=plugin|mcp"`
	ProtocolVersions []int        `json:"protocolVersions,omitempty"`
	Run              Run          `json:"run"`
	Platforms        []string     `json:"platforms,omitempty"`
	Requires         *Requires    `json:"requires,omitempty"`
	Capabilities     []Capability `json:"capabilities,omitempty"`
	Credentials      []Credential `json:"credentials,omitempty"`
	Limits           *Limits      `json:"limits,omitempty"`
}

// Run is how the process starts: an argument list, never a shell string.
// Command is a program name looked up on the child's PATH, or a path beginning
// "./" inside the directory. Env values are literal text.
type Run struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// Requires states what the plugin needs of the host.
type Requires struct {
	DSH string `json:"dsh,omitempty"` // a version range (internal/util/version)
}

// Capability is one requested or granted capability: a name from the closed table
// (Capabilities), its parameters, and the reason shown beside a request.
type Capability struct {
	Name       string      `json:"name"`
	Parameters *Parameters `json:"parameters,omitempty"`
	Reason     string      `json:"reason,omitempty" dsh:"max=500"`
}

// Parameters narrow a capability; which one applies is the table's Param.
type Parameters struct {
	Tools []string `json:"tools,omitempty"` // tools.call: exact tool names
	Types []string `json:"types,omitempty"` // session.events.read: exact event types
	Name  string   `json:"name,omitempty"`  // credential.use: one entry of Credentials
}

// Credential asks the operator to map a secret into one environment variable.
type Credential struct {
	Name   string `json:"name" dsh:"pattern=^[a-z][a-z0-9-]{0,31}$"`
	Env    string `json:"env" dsh:"pattern=^[A-Z_][A-Z0-9_]{0,63}$"`
	Reason string `json:"reason,omitempty" dsh:"max=500"`
}

// Limits may only lower the host's values.
type Limits struct {
	StartupTimeout time.Duration `json:"startupTimeout,omitempty"`
	CallTimeout    time.Duration `json:"callTimeout,omitempty"`
}

// Platforms a manifest may name.
var Platforms = []string{"linux", "darwin", "windows"}

// Error reasons of the plugin domain (extensions.md §6.2).
const (
	ReasonCapabilityDenied    = "plugin/capability-denied"
	ReasonUnknownMethod       = "plugin/unknown-method"
	ReasonNotInitialized      = "plugin/not-initialized"
	ReasonVersionUnsupported  = "plugin/version-unsupported"
	ReasonIdentityMismatch    = "plugin/identity-mismatch"
	ReasonNoCallContext       = "plugin/no-call-context"
	ReasonLineTooLong         = "plugin/line-too-long"
	ReasonOverloaded          = "plugin/overloaded"
	ReasonConnectionClosed    = "plugin/connection-closed"
	ReasonUnavailable         = "plugin/unavailable"
	ReasonToolError           = "plugin/tool-error"
	ReasonInvalidResult       = "plugin/invalid-result"
	ReasonManifestInvalid     = "plugin/manifest-invalid"
	ReasonUnsupportedPlatform = "plugin/unsupported-platform"
	ReasonTooLarge            = "plugin/too-large"
	ReasonConsentUnavailable  = "plugin/consent-unavailable"
	// ReasonDigestMismatch: an approved copy whose bytes no longer match the
	// recorded digest (failed{stage: verify}).
	ReasonDigestMismatch = "plugin/digest-mismatch"
	// ReasonSafeMode: --safe refuses every attach (extensions.md §8 item 2).
	ReasonSafeMode = "plugin/safe-mode"
	// ReasonConsentRefused: the owner answered no to an attach's consent.
	ReasonConsentRefused = "plugin/consent-refused"
	// ReasonModelAuthoredOff: plugin.host's modelAuthored is off, so an attach
	// is refused after its inspection, before any consent or copy (P-29).
	ReasonModelAuthoredOff = "plugin/model-authored-off"
)

// Error is a failure of the plugin domain. It reaches a JSON-RPC peer with its
// reason (the jsonrpc codec's Reason() convention).
type Error struct {
	Code    string // one of the Reason* constants
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Reason returns the "<domain>/<reason>" code.
func (e *Error) Reason() string { return e.Code }

// Errorf returns an *Error of reason.
func Errorf(reason, msg string) *Error { return &Error{Code: reason, Message: msg} }
