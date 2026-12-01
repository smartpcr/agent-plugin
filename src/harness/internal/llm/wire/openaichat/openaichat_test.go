package openaichat

import (
	"encoding/json"
	"errors"
	"reflect"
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

// A full conversation renders to the pinned bytes, deterministically; dropped
// reasoning is diagnosed.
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
		tools: []vocab.ToolSchema{{Name: "ls", Description: "list", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
	cfg := vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 100, Temperature: &temp, Stop: []string{"END"},
		Effort: "low", ToolChoice: vocab.ToolChoice{Mode: vocab.ToolChoiceTool, Name: "ls"}}}
	a, err := Encode(s, "gpt-test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Encode(s, "gpt-test", cfg)
	if string(a.Body) != string(b.Body) {
		t.Fatal("encoding is not deterministic")
	}
	if len(a.Diagnostics) != 1 || !strings.Contains(a.Diagnostics[0], "reasoning of message 2") {
		t.Fatalf("diagnostics = %q", a.Diagnostics)
	}
	golden.Assert(t, "encode/conversation", string(a.Body)+"\n")
}

func TestEncodeRefusesImages(t *testing.T) {
	for name, m := range map[string]vocab.Message{
		"user image":   msg(t, "u", vocab.RoleUser, vocab.ImageBlock("image/png", "att-1")),
		"result image": msg(t, "t", vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.ImagePart("image/png", "att-1"))),
	} {
		_, err := Encode(surface{msgs: []vocab.Message{m}}, "m", vocab.CallConfig{})
		var f *vocab.Failure
		if !errors.As(err, &f) || f.Code != vocab.CodeUnsupportedContent {
			t.Errorf("%s: %v; want llm/unsupported-content", name, err)
		}
	}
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

// Reasoning, text and two parallel tool calls decode to blocks numbered in
// first-seen order, with usage split into uncached input and cache reads.
func TestDecodeTurnWithToolCalls(t *testing.T) {
	stream := sse(
		`{"choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"plan"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"On it."}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"ls","arguments":"{\"dir\""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"pwd","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\".\"}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":5}}}`,
		`[DONE]`)
	got, err := decodeAll(t, stream)
	if err != nil {
		t.Fatal(err)
	}
	want := []vocab.Chunk{
		vocab.BlockStart{Index: 0, Kind: vocab.KindReasoning},
		vocab.ReasoningDelta{Index: 0, Text: "plan"},
		vocab.BlockEnd{Index: 0, Block: vocab.ReasoningBlock("plan", "", false)},
		vocab.BlockStart{Index: 1, Kind: vocab.KindText},
		vocab.TextDelta{Index: 1, Text: "On it."},
		vocab.BlockEnd{Index: 1, Block: vocab.TextBlock("On it.")},
		vocab.BlockStart{Index: 2, Kind: vocab.KindToolUse},
		vocab.ToolCallDelta{Index: 2, ID: "c1", Name: "ls"},
		vocab.ToolCallDelta{Index: 2, ArgsDelta: `{"dir"`},
		vocab.BlockStart{Index: 3, Kind: vocab.KindToolUse},
		vocab.ToolCallDelta{Index: 3, ID: "c2", Name: "pwd"},
		vocab.ToolCallDelta{Index: 2, ArgsDelta: `:"."}`},
		vocab.BlockEnd{Index: 2, Block: vocab.ToolUseBlock("c1", "ls", json.RawMessage(`{"dir":"."}`))},
		vocab.BlockEnd{Index: 3, Block: vocab.ToolUseBlock("c2", "pwd", json.RawMessage(`{}`))},
		vocab.UsageChunk{Usage: vocab.Usage{Input: 15, CacheRead: 5, Output: 7, Total: 27}},
		vocab.Finish{Reason: vocab.FinishToolCalls},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks:\n got %#v\nwant %#v", got, want)
	}
}

// An output-cap finish whose tool arguments were cut short still ends as
// max-tokens: the truncated call is left open, never closed as malformed.
func TestDecodeLengthKeepsTruncatedToolCallOpen(t *testing.T) {
	got, err := decodeAll(t, sse(
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"f","arguments":"{\"pa"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`, `[DONE]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got {
		if _, ok := c.(vocab.BlockEnd); ok {
			t.Fatalf("a truncated tool call was closed: %+v", c)
		}
	}
	if f := got[len(got)-1].(vocab.Finish); f.Reason != vocab.FinishMaxTokens || f.Failure != nil {
		t.Fatalf("finish = %+v; want max-tokens", f)
	}
}

func TestDecodeFinishReasons(t *testing.T) {
	for reason, want := range map[string]vocab.FinishReason{
		"stop": vocab.FinishStop, "length": vocab.FinishMaxTokens, "content_filter": vocab.FinishError, "odd": vocab.FinishError,
	} {
		got, err := decodeAll(t, sse(`{"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"`+reason+`"}]}`, `[DONE]`))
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
		"no done":        {sse(`{"choices":[{"index":0,"delta":{"content":"x"}}]}`), vocab.CodeStreamClosed, false},
		"not json":       {sse(`{oops`), vocab.CodeMalformedResponse, false},
		"anonymous tool": {sse(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`), vocab.CodeMalformedResponse, false},
		"bad args":       {sse(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"f","arguments":"[1]"}}]}}]}`, `[DONE]`), vocab.CodeMalformedResponse, false},
		"stream error":   {sse(`{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit_exceeded"}}`), vocab.CodeRateLimit, true},
		"unknown error":  {sse(`{"error":{"message":"?","type":"weird"}}`), vocab.CodeServer, true},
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
	chunks, err := decodeAll(t, sse(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	if err == nil || len(chunks) != 1 {
		t.Fatalf("chunks %v, err %v", chunks, err)
	}
	if u := chunks[0].(vocab.UsageChunk).Usage; u.Input != 3 || u.Output != 1 || u.Total != 4 {
		t.Fatalf("usage %+v", u)
	}
}

func TestErrorFailure(t *testing.T) {
	for body, want := range map[string]vocab.Code{
		`{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`:          vocab.CodeAuth,
		`{"error":{"message":"too long","type":"invalid_request_error","code":"context_length_exceeded"}}`: vocab.CodeContextWindowExceeded,
		`{"error":{"message":"no","type":"invalid_request_error","code":null}}`:                            vocab.CodeInvalidRequest,
		`{"error":{"message":"quota","type":"insufficient_quota","code":429}}`:                             vocab.CodeQuota,
	} {
		if f := ErrorFailure(400, nil, []byte(body)); f.Code != want {
			t.Errorf("%s: %s; want %s", body, f.Code, want)
		}
	}
	if f := ErrorFailure(503, nil, []byte("not json")); f.Code != vocab.CodeServer {
		t.Fatalf("503 = %s", f.Code)
	}
	if f := ErrorFailure(401, nil, []byte(`{"error":{"type":"unheard_of"}}`)); f.Code != vocab.CodeAuth {
		t.Fatalf("401 = %s", f.Code)
	}
}

// A surrogate pair split across two content deltas, or two argument deltas,
// decodes to its character rather than two U+FFFD.
func TestDecodeJoinsSplitSurrogates(t *testing.T) {
	stream := sse(
		`{"choices":[{"index":0,"delta":{"content":"a\ud83d"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"\ude00b"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"f","arguments":"{\"s\":\"\ud83d"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\ude00\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	)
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
	if len(ends) != 2 || ends[0].Text == nil || ends[0].Text.Text != "a😀b" ||
		ends[1].ToolUse == nil || string(ends[1].ToolUse.Args) != `{"s":"😀"}` {
		t.Fatalf("blocks = %+v", ends)
	}
}
