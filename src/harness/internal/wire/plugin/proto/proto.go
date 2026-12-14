// Package proto is the plugin protocol, version 1 (DH-D-EXT-2, C133;
// docs/harness/areas/extensions.md §6.2, DH-ADR-EXT-4): one Go struct per
// message, the version table, and the binding of every method to its parameter
// and result types. Messages travel as newline-delimited JSON-RPC 2.0 through
// sdk/jsonrpc of module src/sdk; no codec code lives here. Durations are whole
// milliseconds, so a plugin in any language reads them without a duration syntax.
package proto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Versions the host speaks, newest last. A change an older peer would misread is a
// new integer; an optional field or a new capability is not.
var Versions = []int{1}

// Choose returns the newest version in both offered and supported.
func Choose(offered, supported []int) (int, bool) {
	best, ok := 0, false
	for _, v := range offered {
		if slices.Contains(supported, v) && (!ok || v > best) {
			best, ok = v, true
		}
	}
	return best, ok
}

// Trust levels a plugin runs at (DH-ADR-SECURITY-4).
const (
	TrustInstalled     = "installed"
	TrustModelAuthored = "model-authored"
)

// HostLimits are the bounds the host enforces on one protocol session.
type HostLimits struct {
	MaxLineBytes  int   `json:"maxLineBytes"`
	MaxPending    int   `json:"maxPending"`
	CallTimeoutMs int64 `json:"callTimeoutMs"`
}

// InitializeParams is the host's first message (H to P, request).
type InitializeParams struct {
	ProtocolVersions []int               `json:"protocolVersions"`
	Plugin           plugin.ID           `json:"plugin"`
	StateDir         string              `json:"stateDir"`
	Trust            string              `json:"trust"`
	Grants           []plugin.Capability `json:"grants"`
	Limits           HostLimits          `json:"limits"`
}

// InitializeResult is the plugin's answer: the one version it chose, its name and
// its version, which must equal the manifest's.
type InitializeResult struct {
	ProtocolVersion int       `json:"protocolVersion"`
	Name            plugin.ID `json:"name"`
	Version         string    `json:"version"`
}

// Empty is the parameters or result of a message that carries nothing.
type Empty struct{}

// CancelParams names the request a $/cancel cancels.
type CancelParams struct {
	ID json.RawMessage `json:"id"`
}

// LogParams is one log line from the plugin (P to H, notification).
type LogParams struct {
	Level   string `json:"level"` // debug, info, warn, error
	Message string `json:"message"`
}

// DescribeResult answers host/describe: the plugin's own grants and limits.
type DescribeResult struct {
	Grants      []plugin.Capability `json:"grants"`
	Limits      HostLimits          `json:"limits"`
	HostVersion string              `json:"hostVersion"`
}

// ListParams pages a listing.
type ListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

// Tool is one tool a plugin offers.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ToolsListResult is one page of tools.
type ToolsListResult struct {
	Tools      []Tool `json:"tools"`
	NextCursor string `json:"nextCursor,omitempty"`
}

// ToolsCallParams calls one of the plugin's tools (H to P).
type ToolsCallParams struct {
	CallID    string          `json:"callId"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Session   string          `json:"session"`
	Agent     string          `json:"agent"`
}

// Content is one piece of a tool result: text, or a file in the state directory
// (no inline binary).
type Content struct {
	Type string `json:"type"` // "text" or "file"
	Text string `json:"text,omitempty"`
	Path string `json:"path,omitempty"`
}

// CallResult is the result of tools/call and host/callTool.
type CallResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// CallToolParams is a nested tool call (P to H, needs tools.call).
type CallToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// SubscribeParams starts or ends delivery of event types (needs
// session.events.read with each type granted).
type SubscribeParams struct {
	Types []string `json:"types"`
}

// EventParams is one committed session event (H to P, events/notify).
type EventParams struct {
	Session string          `json:"session"`
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// GapParams says events from From to To of a session were dropped.
type GapParams struct {
	Session string `json:"session"`
	From    int64  `json:"from"`
	To      int64  `json:"to"`
}

// AppendRecordParams appends one plugin record (needs session.records.write).
type AppendRecordParams struct {
	Session string          `json:"session"`
	Record  string          `json:"record"`
	Payload json.RawMessage `json:"payload"`
}

// Skill is one skill a plugin provides.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SkillsListResult is one page of skills.
type SkillsListResult struct {
	Skills     []Skill `json:"skills"`
	NextCursor string  `json:"nextCursor,omitempty"`
}

// SkillsReadParams names one skill.
type SkillsReadParams struct {
	Name string `json:"name"`
}

// SkillsReadResult is a skill's text.
type SkillsReadResult struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Binding is the parameter and result types of one method; Result is nil for a
// notification.
type Binding struct {
	Params reflect.Type
	Result reflect.Type
}

func of[T any]() reflect.Type { return reflect.TypeFor[T]() }

// Bindings maps every method of plugin.Methods to its types.
var Bindings = map[string]Binding{
	plugin.MethodInitialize:    {of[InitializeParams](), of[InitializeResult]()},
	plugin.MethodInitialized:   {of[Empty](), nil},
	plugin.MethodPing:          {of[Empty](), of[Empty]()},
	plugin.MethodShutdown:      {of[Empty](), of[Empty]()},
	plugin.MethodCancel:        {of[CancelParams](), nil},
	plugin.MethodLog:           {of[LogParams](), nil},
	plugin.MethodDescribe:      {of[Empty](), of[DescribeResult]()},
	plugin.MethodToolsList:     {of[ListParams](), of[ToolsListResult]()},
	plugin.MethodToolsCall:     {of[ToolsCallParams](), of[CallResult]()},
	plugin.MethodToolsChanged:  {of[Empty](), nil},
	plugin.MethodCallTool:      {of[CallToolParams](), of[CallResult]()},
	plugin.MethodSubscribe:     {of[SubscribeParams](), of[Empty]()},
	plugin.MethodUnsubscribe:   {of[SubscribeParams](), of[Empty]()},
	plugin.MethodEventsNotify:  {of[EventParams](), nil},
	plugin.MethodEventsGap:     {of[GapParams](), nil},
	plugin.MethodAppendRecord:  {of[AppendRecordParams](), of[Empty]()},
	plugin.MethodSkillsList:    {of[ListParams](), of[SkillsListResult]()},
	plugin.MethodSkillsRead:    {of[SkillsReadParams](), of[SkillsReadResult]()},
	plugin.MethodSkillsChanged: {of[Empty](), nil},
}

// Descriptor is the PluginProtocol descriptor (DH-D-EXT-8): the versions, the
// manifest's and the messages' JSON Schemas, and copies of the closed tables.
func Descriptor() (plugin.ProtocolDescriptor, error) {
	manifest, err := schema.ForType(of[plugin.Manifest]())
	if err != nil {
		return plugin.ProtocolDescriptor{}, fmt.Errorf("proto: manifest: %w", err)
	}
	messages, err := Schema()
	if err != nil {
		return plugin.ProtocolDescriptor{}, err
	}
	return plugin.ProtocolDescriptor{
		Versions:     slices.Clone(Versions),
		Manifest:     manifest.JSONSchema(),
		Messages:     messages,
		Methods:      slices.Clone(plugin.Methods),
		Capabilities: slices.Clone(plugin.Capabilities),
		Errors:       slices.Clone(plugin.Reasons),
	}, nil
}

// Schema returns the protocol's JSON Schema, derived from the message types: one
// object keyed by method, each with its params and, for a request, its result
// document. A change of any message type changes it, and the committed copy
// (kit's testdata/plugin/v1-schema.golden) is checked for freshness.
func Schema() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{\n")
	for i, m := range plugin.Methods {
		bind, ok := Bindings[m.Method]
		if !ok {
			return nil, fmt.Errorf("proto: method %s has no binding", m.Method)
		}
		params, err := schema.ForType(bind.Params)
		if err != nil {
			return nil, fmt.Errorf("proto: %s params: %w", m.Method, err)
		}
		fmt.Fprintf(&b, "  %q: {\"params\": %s", m.Method, params.JSONSchema())
		if bind.Result != nil {
			result, err := schema.ForType(bind.Result)
			if err != nil {
				return nil, fmt.Errorf("proto: %s result: %w", m.Method, err)
			}
			fmt.Fprintf(&b, ", \"result\": %s", result.JSONSchema())
		}
		b.WriteString("}")
		if i < len(plugin.Methods)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}
