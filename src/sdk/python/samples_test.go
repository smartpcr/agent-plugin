package pysuite

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// samplesFile holds the protocol samples Go writes from Go values; the Python
// round-trip suite reads it. DSH_UPDATE_SAMPLES=1 rewrites it.
const samplesFile = "tests/samples/messages.json"

func protocolSamples() map[string][]any {
	scope := protocol.Scope{SessionID: "s-child", RootSessionID: "s-root", ParentSessionID: "s-root"}
	event := protocol.Event{Seq: 7, Time: "2026-01-02T03:04:05Z", Type: "message", Version: 1,
		Sources: []string{"model"}, Data: json.RawMessage(`{"text":"hi","n":[1,2]}`)}
	return map[string][]any{
		"InitializeParams": {
			protocol.InitializeParams{ProtocolVersions: []int{1}, ClientInfo: protocol.Implementation{Name: "dsh-sdk-python", Version: "0.4.0"},
				Capabilities: protocol.ClientCapabilities{Approvals: true}},
			protocol.InitializeParams{ProtocolVersions: []int{1, 2}, ClientInfo: protocol.Implementation{Name: "x", Version: "1"},
				TimeZone: "Europe/Paris", Capabilities: protocol.ClientCapabilities{Questions: true, Stream: true}},
		},
		"InitializeResult": {
			protocol.InitializeResult{ProtocolVersion: 1, ServerInfo: protocol.Implementation{Name: "dsh", Version: "v0.4.0"},
				Capabilities: protocol.HostCapabilities{Commands: []string{"compact", "model"}},
				Limits:       protocol.Limits{MaxFrameBytes: 1 << 20, MaxInlineBytes: 1 << 16}},
		},
		"SessionCreateParams": {protocol.SessionCreateParams{}, protocol.SessionCreateParams{SessionID: "s1", Cwd: "/w", PermissionMode: "ask"}},
		"SessionQueryParams":  {protocol.SessionQueryParams{SessionID: "s1", Content: []protocol.ContentBlock{{Type: "text", Text: "/compact"}}}},
		"SessionQueryResult": {
			protocol.SessionQueryResult{Kind: "prompt", MessageID: "m1", Seq: 3},
			protocol.SessionQueryResult{Kind: "command", CommandID: "c1", Result: json.RawMessage(`{"ok":true}`)},
		},
		"SessionEventNotification": {protocol.SessionEventNotification{Scope: scope, Event: event},
			protocol.SessionEventNotification{Scope: protocol.Scope{SessionID: "s1", RootSessionID: "s1"},
				Event: protocol.Event{Seq: 1, Time: "2026-01-02T03:04:05Z", Type: "status", Version: 2, Ignorable: true, Data: json.RawMessage("null")}}},
		"RunCompletedNotification": {
			protocol.RunCompletedNotification{Scope: scope, Run: protocol.RunRef{Kind: "prompt", MessageID: "m1"}, Turn: 2,
				FinishReason: "stop", FinalResponse: "done", FirstSeq: 3, LastSeq: 9},
			protocol.RunCompletedNotification{Scope: scope, Run: protocol.RunRef{Kind: "command", CommandID: "c1"},
				FinishReason: "stop", FinalResponse: "", FirstSeq: 10, LastSeq: 10},
		},
		"SessionHistoryResult": {protocol.SessionHistoryResult{Events: []protocol.Event{event}, LastSeq: 7, More: true},
			protocol.SessionHistoryResult{Events: []protocol.Event{}, LastSeq: 0}},
		"ApprovalRequest": {protocol.ApprovalRequest{InteractionID: "i1", SessionID: "s1", RootSessionID: "s1", ToolName: "shell",
			CallID: "call-1", Origin: "tool", Reason: "writes a file"}},
		"ApprovalResult": {protocol.ApprovalResult{Outcome: "allowed-once"}, protocol.ApprovalResult{Outcome: "rejected"}},
		"QuestionRequest": {protocol.QuestionRequest{InteractionID: "i2", SessionID: "s1", RootSessionID: "s1",
			Questions: []protocol.Question{{ID: "q1", Text: "which?", Options: []protocol.QuestionOption{{ID: "a", Label: "A"}},
				Multiple: true, AllowCustom: true}}}},
	}
}

func renderSamples(t *testing.T) []byte {
	t.Helper()
	b, err := json.MarshalIndent(protocolSamples(), "", "  ")
	if err != nil {
		t.Fatalf("marshal samples: %v", err)
	}
	return append(b, '\n')
}

// Given protocol messages written by Go from Go values, when Python decodes and
// re-encodes each one, then it equals the Go JSON; a sample folder that no longer
// matches the Go values fails here (rewrite with DSH_UPDATE_SAMPLES=1).
//
//dsh:test DH-T-PYSDK-8
func TestPythonRoundTripsGoSamples(t *testing.T) {
	want := renderSamples(t)
	if os.Getenv("DSH_UPDATE_SAMPLES") == "1" {
		if err := os.MkdirAll(filepath.Dir(samplesFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(samplesFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(samplesFile)
	if err != nil {
		t.Fatalf("%v (write it with DSH_UPDATE_SAMPLES=1)", err)
	}
	if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) {
		t.Fatalf("%s is stale against the Go protocol values; rewrite it with DSH_UPDATE_SAMPLES=1", samplesFile)
	}
	pythonSuite(t, "tests.test_samples")
}
