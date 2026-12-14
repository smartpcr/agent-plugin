// Package lsp is the language-server seam (DH-D-CONNECT-5, C193,
// docs/harness/areas/mcp-lsp-web-connector.md §6.1, DH-ADR-CONNECT-7): the
// Provider and Service interfaces, the query and result types, the router that
// picks a provider by a file's final extension, and the client core every
// provider shares (Client: the open-document table, the restart-once rule and
// the idle timer). lsp/stdio runs the servers; lsp/tool is the model's tool.
//
// The surface is read-only navigation: no operation edits a file, and a server's
// workspace/applyEdit is refused.
package lsp

import (
	"context"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Outcome codes owned here (§6.2).
const (
	ReasonUnavailable          herr.Reason = "lsp/unavailable"
	ReasonUnsupportedOperation herr.Reason = "lsp/unsupported-operation"
	ReasonOutsideWorkspace     herr.Reason = "lsp/outside-workspace"
	ReasonWorkspaceRequired    herr.Reason = "lsp/workspace-required"
	ReasonServerExited         herr.Reason = "lsp/server-exited"
	ReasonSpawnFailed          herr.Reason = "lsp/spawn-failed"
	ReasonProtocol             herr.Reason = "lsp/protocol"
	ReasonMessageTooLarge      herr.Reason = "lsp/message-too-large"
	ReasonMalformedResponse    herr.Reason = "lsp/malformed-response"
	ReasonServerError          herr.Reason = "lsp/server-error"
)

// Reasons is every code the package declares.
var Reasons = []herr.Reason{
	ReasonUnavailable, ReasonUnsupportedOperation, ReasonOutsideWorkspace, ReasonWorkspaceRequired,
	ReasonServerExited, ReasonSpawnFailed, ReasonProtocol, ReasonMessageTooLarge,
	ReasonMalformedResponse, ReasonServerError,
}

// Operation is one read-only navigation request.
type Operation string

const (
	OpDefinition       Operation = "definition"
	OpReferences       Operation = "references"
	OpImplementation   Operation = "implementation"
	OpHover            Operation = "hover"
	OpDocumentSymbols  Operation = "document_symbols"
	OpWorkspaceSymbols Operation = "workspace_symbols"
	OpDiagnostics      Operation = "diagnostics"
)

// Operations is every operation, in the order the tool documents them.
var Operations = []Operation{
	OpDefinition, OpReferences, OpImplementation, OpHover,
	OpDocumentSymbols, OpWorkspaceSymbols, OpDiagnostics,
}

// Valid reports whether op is one of Operations.
func (op Operation) Valid() bool { return slices.Contains(Operations, op) }

// Positional reports whether op needs a position in a file.
func (op Operation) Positional() bool {
	switch op {
	case OpDefinition, OpReferences, OpImplementation, OpHover:
		return true
	}
	return false
}

// Position is a zero-based line and a zero-based character offset counted in
// UTF-16 code units, as the protocol counts it. The tool converts the model's
// one-based character column to and from it.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is a half-open span of a document.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location is a span of a file, by absolute path.
type Location struct {
	Path  string `json:"path"`
	Range Range  `json:"range"`
}

// Symbol is one document or workspace symbol.
type Symbol struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Container string   `json:"container,omitempty"`
	Location  Location `json:"location"`
}

// Diagnostic is one problem a server reported for a document.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity string `json:"severity,omitempty"`
	Code     string `json:"code,omitempty"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

// Query is one request. Root is the workspace root (the session's working
// directory); Path is the absolute file the operation is about, and Text its
// content as the caller read it through its rooted handle, which the provider
// opens in the server. Symbol is the workspace_symbols search text.
type Query struct {
	Operation Operation
	Root      string
	Path      string
	Text      string
	Position  Position
	Symbol    string
	// Wait bounds how long diagnostics waits for the server's next report; the
	// service sets it from its configuration.
	Wait time.Duration
}

// Result is a query's answer. Truncated says a cap cut it; Indexing says the
// server was still indexing, so the answer may be incomplete; Stale says the
// diagnostics are the last report and no newer one came within the wait.
type Result struct {
	Provider    string       `json:"provider"`
	Locations   []Location   `json:"locations,omitempty"`
	Hover       string       `json:"hover,omitempty"`
	Symbols     []Symbol     `json:"symbols,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
	Truncated   bool         `json:"truncated,omitempty"`
	Indexing    bool         `json:"indexing,omitempty"`
	Stale       bool         `json:"stale,omitempty"`
}

// ProviderStatus is a provider's state for status surfaces.
type ProviderStatus struct {
	ID         string   `json:"id"`
	Extensions []string `json:"extensions"`
	// Running counts the server processes the provider has live.
	Running int    `json:"running"`
	Error   string `json:"error,omitempty"`
}

// Provider answers queries for the files whose final extension it reserves.
// Extensions maps each extension (with its dot, lower case) to the language id
// the server is told.
type Provider interface {
	ID() string
	Extensions() map[string]string
	Query(ctx context.Context, q Query) (Result, error)
	Status() ProviderStatus
}

// Service is the seam: the registered providers and the router.
type Service interface {
	// Register adds p atomically: an extension another provider reserves fails
	// the whole registration unless the routes configuration settles it.
	Register(p Provider) error
	// Unregister removes the provider with id, if registered.
	Unregister(id string)
	Query(ctx context.Context, q Query) (Result, error)
	Status() []ProviderStatus
}

// Changed is the event a registration change publishes: the provider that came
// or went. The lsp tool re-checks whether it is offered.
type Changed struct {
	Provider string
}
