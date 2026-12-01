package gemini

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

type surface struct {
	msgs  []vocab.Message
	tools []vocab.ToolSchema
}

func (s surface) Messages() ([]vocab.Message, error) { return s.msgs, nil }
func (s surface) Tools() []vocab.ToolSchema          { return s.tools }

func msg(t *testing.T, id string, role vocab.Role, blocks ...vocab.Block) vocab.Message {
	t.Helper()
	m, err := vocab.RestoreMessage(id, role, nil, blocks...)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A full conversation renders to the pinned bytes, deterministically: system
// and developer text joins systemInstruction, tool results are functionResponses
// named after their calls, the schema is projected and reasoning is diagnosed.
func TestEncodeGolden(t *testing.T) {
	temp := 0.5
	s := surface{
		msgs: []vocab.Message{
			msg(t, "s", vocab.RoleSystem, vocab.TextBlock("Be brief.")),
			msg(t, "u", vocab.RoleUser, vocab.TextBlock("list <files> & go")),
			msg(t, "a", vocab.RoleAssistant, vocab.ReasoningBlock("think", "", false), vocab.TextBlock("Listing."),
				vocab.ToolUseBlock("c1", "ls", json.RawMessage(`{"dir":"."}`)), vocab.ToolUseBlock("c2", "pwd", json.RawMessage(`{}`))),
			msg(t, "t", vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.TextPart("a.go"), vocab.TextPart("b.go")),
				vocab.ToolResultBlock("c2", true, vocab.TextPart("denied"))),
			msg(t, "d", vocab.RoleDeveloper, vocab.TextBlock("Late rule.")),
			msg(t, "u2", vocab.RoleUser, vocab.TextBlock("thanks")),
		},
		tools: []vocab.ToolSchema{{Name: "ls", Description: "list", Parameters: json.RawMessage(
			`{"type":"object","additionalProperties":false,"title":"Ls","properties":{"title":{"type":"string","const":"x"},` +
				`"dir":{"description":"where","type":"string","pattern":"^/","default":"/"},"n":{"oneOf":[{"type":"integer"},{"type":"string"}]}},"required":["dir"]}`)}},
	}
	cfg := vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 100, Temperature: &temp, Stop: []string{"END"},
		ToolChoice: vocab.ToolChoice{Mode: vocab.ToolChoiceTool, Name: "ls"}}}
	a, err := Encode(s, "gemini-test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Encode(s, "gemini-test", cfg)
	if string(a.Body) != string(b.Body) {
		t.Fatal("encoding is not deterministic")
	}
	if len(a.Diagnostics) != 1 || !strings.Contains(a.Diagnostics[0], "reasoning of message 2") {
		t.Fatalf("diagnostics = %q", a.Diagnostics)
	}
	golden.Assert(t, "encode/conversation", string(a.Body)+"\n")
}

func TestEncodeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		m    vocab.Message
		cfg  vocab.CallConfig
		code vocab.Code
	}{
		"user image":    {msg(t, "u", vocab.RoleUser, vocab.ImageBlock("image/png", "att-1")), vocab.CallConfig{}, vocab.CodeUnsupportedContent},
		"result image":  {msg(t, "t", vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.ImagePart("image/png", "att-1"))), vocab.CallConfig{}, vocab.CodeInvalidRequest},
		"orphan result": {msg(t, "t", vocab.RoleTool, vocab.ToolResultBlock("c9", false, vocab.TextPart("x"))), vocab.CallConfig{}, vocab.CodeInvalidRequest},
		"effort":        {msg(t, "u", vocab.RoleUser, vocab.TextBlock("hi")), vocab.CallConfig{Controls: vocab.Controls{Effort: "low"}}, vocab.CodeUnsupportedReasoningEffort},
	} {
		_, err := Encode(surface{msgs: []vocab.Message{tc.m}}, "m", tc.cfg)
		var f *vocab.Failure
		if !errors.As(err, &f) || f.Code != tc.code {
			t.Errorf("%s: %v; want %s", name, err, tc.code)
		}
	}
	call := msg(t, "a", vocab.RoleAssistant, vocab.ToolUseBlock("c1", "f", json.RawMessage(`{}`)))
	img := msg(t, "t", vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.ImagePart("image/png", "att-1")))
	if _, err := Encode(surface{msgs: []vocab.Message{call, img}}, "m", vocab.CallConfig{}); !strings.Contains(errString(err), "image") {
		t.Errorf("an image result was sent: %v", err)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString("data: " + e + "\n\n")
	}
	return b.String()
}

func decodeAll(t *testing.T, stream string) ([]vocab.Chunk, error) {
	t.Helper()
	var chunks []vocab.Chunk
	for c, err := range Decode(strings.NewReader(stream), nil) {
		if err != nil {
			return chunks, err
		}
		chunks = append(chunks, c)
	}
	return chunks, nil
}

func text(s, reason string) string {
	r := ""
	if reason != "" {
		r = `,"finishReason":"` + reason + `"`
	}
	return `{"candidates":[{"index":0,"content":{"parts":[{"text":"` + s + `"}]}` + r + `}]}`
}

func TestDecodeFinishReasons(t *testing.T) {
	for reason, want := range map[string]vocab.FinishReason{
		"STOP": vocab.FinishStop, "MAX_TOKENS": vocab.FinishMaxTokens, "SAFETY": vocab.FinishError,
		"MALFORMED_FUNCTION_CALL": vocab.FinishError, "ODD": vocab.FinishError,
	} {
		got, err := decodeAll(t, sse(text("x", reason)))
		if err != nil {
			t.Fatal(err)
		}
		if f := got[len(got)-1].(vocab.Finish); f.Reason != want {
			t.Errorf("%s: finish %s; want %s", reason, f.Reason, want)
		}
	}
}

func TestDecodeEndings(t *testing.T) {
	for name, tc := range map[string]struct {
		stream string
		code   vocab.Code
		finish bool // the failure arrives as a Finish, not an error
	}{
		"no finish":      {sse(text("x", "")), vocab.CodeStreamClosed, false},
		"not json":       {sse(`{oops`), vocab.CodeMalformedResponse, false},
		"anonymous call": {sse(`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"args":{}}}]}}]}`), vocab.CodeMalformedResponse, false},
		"bad args":       {sse(`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"name":"f","args":[1]}}]}}]}`), vocab.CodeMalformedResponse, false},
		"stream error":   {sse(`{"error":{"code":429,"message":"slow","status":"RESOURCE_EXHAUSTED"}}`), vocab.CodeRateLimit, true},
		"unknown error":  {sse(`{"error":{"code":499,"message":"?","status":"WEIRD"}}`), vocab.CodeServer, true},
	} {
		t.Run(name, func(t *testing.T) {
			chunks, err := decodeAll(t, tc.stream)
			var f *vocab.Failure
			if tc.finish {
				if err != nil {
					t.Fatal(err)
				}
				f = chunks[len(chunks)-1].(vocab.Finish).Failure
			} else if !errors.As(err, &f) {
				t.Fatalf("err = %v; want a failure", err)
			}
			if f == nil || f.Code != tc.code {
				t.Fatalf("failure = %+v; want %s", f, tc.code)
			}
		})
	}
}

// Usage reported before a broken stream is still yielded.
func TestDecodeUsageBeforeFault(t *testing.T) {
	chunks, err := decodeAll(t, sse(`{"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1}}`))
	if err == nil || len(chunks) != 1 {
		t.Fatalf("chunks %v, err %v", chunks, err)
	}
	if u := chunks[0].(vocab.UsageChunk).Usage; u.Input != 4 || u.Output != 1 || u.Total != 5 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestErrorFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		code   vocab.Code
	}{
		"bad key":   {400, `{"error":{"code":400,"message":"API key not valid","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`, vocab.CodeAuth},
		"bad arg":   {400, `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`, vocab.CodeInvalidRequest},
		"no model":  {404, `{"error":{"code":404,"message":"models/x is not found","status":"NOT_FOUND"}}`, vocab.CodeUnknownModel},
		"unavail":   {503, `{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`, vocab.CodeServer},
		"plain 401": {401, `nope`, vocab.CodeAuth},
	} {
		if f := ErrorFailure(tc.status, http.Header{}, []byte(tc.body)); f.Code != tc.code {
			t.Errorf("%s: %s; want %s", name, f.Code, tc.code)
		}
	}
}

// A surrogate pair split across two text parts decodes to its character; a high
// half still held when the block ends is one U+FFFD.
func TestDecodeJoinsSplitSurrogates(t *testing.T) {
	stream := sse(text(`a\ud83d`, ""), text(`\ude00b\ud83d`, "STOP"))
	chunks, err := decodeAll(t, stream)
	if err != nil {
		t.Fatal(err)
	}
	var ends []vocab.Block
	for _, c := range chunks {
		if e, ok := c.(vocab.BlockEnd); ok {
			ends = append(ends, e.Block)
		}
	}
	if len(ends) != 1 || ends[0].Text == nil || ends[0].Text.Text != "a😀b\uFFFD" {
		t.Fatalf("blocks = %+v", ends)
	}
}
