package plugin

import "encoding/json"

// Reasons are the error reasons of the plugin domain, in documentation order.
// It must list every Reason* constant exactly once;
// TestReasonsListsEveryReasonConstant enforces that.
var Reasons = []string{
	ReasonCapabilityDenied, ReasonUnknownMethod, ReasonNotInitialized, ReasonVersionUnsupported,
	ReasonIdentityMismatch, ReasonNoCallContext, ReasonLineTooLong, ReasonOverloaded,
	ReasonConnectionClosed, ReasonUnavailable, ReasonToolError, ReasonInvalidResult,
	ReasonManifestInvalid, ReasonUnsupportedPlatform, ReasonTooLarge, ReasonConsentUnavailable,
	ReasonDigestMismatch, ReasonSafeMode, ReasonConsentRefused, ReasonModelAuthoredOff,
}

// ProtocolDescriptor is the PluginProtocol schema descriptor (DH-D-EXT-8): what an
// author needs to write a plugin, as host.inspect serves it. Versions are the
// protocol versions the host speaks, Manifest the JSON Schema of dsh-plugin.json,
// Messages the JSON Schema of every method's params and result, and Methods,
// Capabilities and Errors the closed tables. It is data; wire/plugin/proto fills
// the schemas.
type ProtocolDescriptor struct {
	Versions     []int            `json:"versions"`
	Manifest     json.RawMessage  `json:"manifest"`
	Messages     json.RawMessage  `json:"messages"`
	Methods      []MethodInfo     `json:"methods"`
	Capabilities []CapabilityInfo `json:"capabilities"`
	Errors       []string         `json:"errors"`
}
