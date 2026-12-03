// Package kit is the plugin protocol's conformance kit (DH-D-EXT-2, C133): the
// version 1 message fixtures, a typed round trip that proves a frame encodes and
// decodes to the same bytes, and (built on the same definitions) the scriptable
// fake plugin (Plugin) a test drives over pipes. It is test support: no dsh component
// imports it.
package kit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// Fixture is one protocol message: a request, a notification, or the response to
// Method. Value is the typed parameters or result; Error, when set, makes a
// response an error.
type Fixture struct {
	Name   string // the golden is testdata/plugin/v1-<Name>.golden
	Method string
	Kind   Kind
	ID     int64
	Value  any
	Error  *jsonrpc.Error
}

// Kind of a fixture's frame.
type Kind int

const (
	Request Kind = iota
	Notification
	Response
)

// Encode returns the fixture's wire line (without the newline).
func Encode(f Fixture) ([]byte, error) {
	var raw json.RawMessage
	if f.Value != nil {
		b, err := json.Marshal(f.Value)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var fr jsonrpc.Frame
	switch f.Kind {
	case Request:
		fr = &jsonrpc.Request{ID: jsonrpc.Int64ID(f.ID), Method: f.Method, Params: raw}
	case Notification:
		fr = &jsonrpc.Notification{Method: f.Method, Params: raw}
	case Response:
		if f.Error != nil {
			raw = nil
		}
		fr = &jsonrpc.Response{ID: jsonrpc.Int64ID(f.ID), Result: raw, Error: f.Error}
	}
	return jsonrpc.Encode(fr)
}

// RoundTrip decodes line as a message of method (a response names no method, so
// the caller says which request it answers), decodes its parameters or result
// strictly into the protocol type, and encodes it again. A field the type does not
// declare, or a wrong type, is an error, so equal bytes prove the line is exactly
// the protocol's.
func RoundTrip(method string, line []byte) ([]byte, error) {
	b, ok := proto.Bindings[method]
	row, known := plugin.LookupMethod(method)
	if !ok || !known {
		return nil, fmt.Errorf("kit: %s is not a protocol v1 method", method)
	}
	fr, err := jsonrpc.Decode(line)
	if err != nil {
		return nil, err
	}
	switch fr := fr.(type) {
	case *jsonrpc.Request:
		if fr.Method != method {
			return nil, fmt.Errorf("kit: a %s request, not %s", fr.Method, method)
		}
		if row.Notification {
			return nil, fmt.Errorf("kit: %s is a notification, never a request", method)
		}
		if fr.Params, err = retype(b.Params, fr.Params); err != nil {
			return nil, err
		}
	case *jsonrpc.Notification:
		if fr.Method != method {
			return nil, fmt.Errorf("kit: a %s notification, not %s", fr.Method, method)
		}
		if !row.Notification {
			return nil, fmt.Errorf("kit: %s is a request, never a notification", method)
		}
		if fr.Params, err = retype(b.Params, fr.Params); err != nil {
			return nil, err
		}
	case *jsonrpc.Response:
		if row.Notification {
			return nil, fmt.Errorf("kit: %s is a notification and has no response", method)
		}
		if fr.Error == nil {
			if fr.Result, err = retype(b.Result, fr.Result); err != nil {
				return nil, err
			}
		}
	}
	return jsonrpc.Encode(fr)
}

// retype decodes raw strictly into a new value of t and encodes it again.
func retype(t reflect.Type, raw json.RawMessage) (json.RawMessage, error) {
	if raw == nil {
		return nil, nil
	}
	v := reflect.New(t)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v.Interface()); err != nil {
		return nil, fmt.Errorf("kit: %s: %w", t.Name(), err)
	}
	if dec.More() {
		return nil, fmt.Errorf("kit: %s: trailing data", t.Name())
	}
	return json.Marshal(v.Interface())
}

// Fixtures returns the version 1 fixtures: one of every message shape a conforming
// peer sends or receives, including a capability refusal.
func Fixtures() []Fixture {
	grants := []plugin.Capability{{Name: plugin.CapToolsOffer}, {Name: plugin.CapToolsCall, Parameters: &plugin.Parameters{Tools: []string{"read_file"}}}}
	limits := proto.HostLimits{MaxLineBytes: 1 << 20, MaxPending: 64, CallTimeoutMs: 60000}
	echo := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)
	return []Fixture{
		{Name: "initialize", Method: plugin.MethodInitialize, Kind: Request, ID: 1, Value: proto.InitializeParams{
			ProtocolVersions: proto.Versions, Plugin: "hello", StateDir: "/home/u/.dsh/plugins/hello/state",
			Trust: proto.TrustInstalled, Grants: grants, Limits: limits}},
		{Name: "initialize-result", Method: plugin.MethodInitialize, Kind: Response, ID: 1, Value: proto.InitializeResult{ProtocolVersion: 1, Name: "hello", Version: "1.0.0"}},
		{Name: "initialized", Method: plugin.MethodInitialized, Kind: Notification, Value: proto.Empty{}},
		{Name: "ping", Method: plugin.MethodPing, Kind: Request, ID: 2, Value: proto.Empty{}},
		{Name: "log", Method: plugin.MethodLog, Kind: Notification, Value: proto.LogParams{Level: "info", Message: "ready"}},
		{Name: "describe-result", Method: plugin.MethodDescribe, Kind: Response, ID: 3, Value: proto.DescribeResult{Grants: grants, Limits: limits, HostVersion: "0.4.0"}},
		{Name: "tools-list", Method: plugin.MethodToolsList, Kind: Request, ID: 4, Value: proto.ListParams{}},
		{Name: "tools-list-result", Method: plugin.MethodToolsList, Kind: Response, ID: 4, Value: proto.ToolsListResult{Tools: []proto.Tool{{Name: "echo", Description: "Repeats text.", InputSchema: echo}}}},
		{Name: "tools-call", Method: plugin.MethodToolsCall, Kind: Request, ID: 5, Value: proto.ToolsCallParams{CallID: "call-1", Name: "echo", Arguments: json.RawMessage(`{"text":"hi"}`), Session: "s-1", Agent: "main"}},
		{Name: "tools-call-result", Method: plugin.MethodToolsCall, Kind: Response, ID: 5, Value: proto.CallResult{Content: []proto.Content{{Type: "text", Text: "hi"}}}},
		{Name: "tools-changed", Method: plugin.MethodToolsChanged, Kind: Notification, Value: proto.Empty{}},
		{Name: "call-tool", Method: plugin.MethodCallTool, Kind: Request, ID: 6, Value: proto.CallToolParams{Name: "read_file", Arguments: json.RawMessage(`{"path":"README.md"}`)}},
		{Name: "subscribe", Method: plugin.MethodSubscribe, Kind: Request, ID: 7, Value: proto.SubscribeParams{Types: []string{"message"}}},
		// The refusal is the gate's own answer to a plugin granted tools.offer only.
		{Name: "capability-denied", Method: plugin.MethodSubscribe, Kind: Response, ID: 7, Error: plugin.NewGate(grants[:1]).Check(
			plugin.MethodSubscribe, json.RawMessage(`{"types":["message"]}`))},
		{Name: "events-notify", Method: plugin.MethodEventsNotify, Kind: Notification, Value: proto.EventParams{Session: "s-1", Seq: 42, Type: "message", Payload: json.RawMessage(`{"role":"user"}`)}},
		{Name: "events-gap", Method: plugin.MethodEventsGap, Kind: Notification, Value: proto.GapParams{Session: "s-1", From: 43, To: 50}},
		{Name: "append-record", Method: plugin.MethodAppendRecord, Kind: Request, ID: 8, Value: proto.AppendRecordParams{Session: "s-1", Record: "note", Payload: json.RawMessage(`{"n":1}`)}},
		{Name: "skills-list-result", Method: plugin.MethodSkillsList, Kind: Response, ID: 9, Value: proto.SkillsListResult{Skills: []proto.Skill{{Name: "deploy", Description: "Deploys the site."}}}},
		{Name: "skills-read-result", Method: plugin.MethodSkillsRead, Kind: Response, ID: 10, Value: proto.SkillsReadResult{Name: "deploy", Text: "# Deploy\n"}},
		{Name: "shutdown", Method: plugin.MethodShutdown, Kind: Request, ID: 11, Value: proto.Empty{}},
		{Name: "cancel", Method: plugin.MethodCancel, Kind: Notification, Value: proto.CancelParams{ID: json.RawMessage(`5`)}},
	}
}
