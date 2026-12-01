package openairesp

import (
	"encoding/json"
	"errors"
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

// A full conversation renders to the pinned bytes, deterministically: input
// items in order, function calls and outputs paired by call id, tools strict
// false, effort as reasoning.effort, store false; reasoning is diagnosed.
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
		},
		tools: []vocab.ToolSchema{{Name: "ls", Description: "list", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
	cfg := vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 100, Temperature: &temp, Effort: "low",
		ToolChoice: vocab.ToolChoice{Mode: vocab.ToolChoiceTool, Name: "ls"}}}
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

func TestEncodeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		m    vocab.Message
		cfg  vocab.CallConfig
		code vocab.Code
	}{
		"user image":   {msg(t, "u", vocab.RoleUser, vocab.ImageBlock("image/png", "att-1")), vocab.CallConfig{}, vocab.CodeUnsupportedContent},
		"result image": {msg(t, "t", vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.ImagePart("image/png", "att-1"))), vocab.CallConfig{}, vocab.CodeUnsupportedContent},
		"stop":         {msg(t, "u", vocab.RoleUser, vocab.TextBlock("hi")), vocab.CallConfig{Controls: vocab.Controls{Stop: []string{"x"}}}, vocab.CodeUnsupportedOption},
	} {
		_, err := Encode(surface{msgs: []vocab.Message{tc.m}}, "m", tc.cfg)
		var f *vocab.Failure
		if !errors.As(err, &f) || f.Code != tc.code {
			t.Errorf("%s: %v; want %s", name, err, tc.code)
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

const (
	textDelta = `{"type":"response.output_text.delta","output_index":0,"delta":"x"}`
	callAdded = `{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"c1","name":"f"}}`
	callArgs  = `{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"a\":"}`
)

func incomplete(reason string) string {
	return `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"` + reason + `"},"usage":{"input_tokens":4,"output_tokens":1}}}`
}

// An output-cap finish ends text but leaves a cut-short function call open, so
// the runtime drops it rather than failing it as malformed.
func TestDecodeMaxTokensLeavesCallOpen(t *testing.T) {
	chunks, err := decodeAll(t, sse(textDelta, callAdded, callArgs, incomplete("max_output_tokens")))
	if err != nil {
		t.Fatal(err)
	}
	ends := 0
	for _, c := range chunks {
		if e, ok := c.(vocab.BlockEnd); ok {
			ends++
			if e.Block.Kind != vocab.KindText {
				t.Fatalf("ended %s", e.Block.Kind)
			}
		}
	}
	fin := chunks[len(chunks)-1].(vocab.Finish)
	if ends != 1 || fin.Reason != vocab.FinishMaxTokens {
		t.Fatalf("ends %d, finish %+v", ends, fin)
	}
	if u := chunks[len(chunks)-2].(vocab.UsageChunk).Usage; u.Input != 4 || u.Total != 5 {
		t.Fatalf("usage = %+v", u)
	}
}

// A cut-short function call whose item ends before response.incomplete is held,
// not failed: the output-cap finish drops it like one still streaming.
func TestDecodeMaxTokensDropsEndedCutCall(t *testing.T) {
	chunks, err := decodeAll(t, sse(callAdded, callArgs, `{"type":"response.output_item.done","output_index":1}`, incomplete("max_output_tokens")))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chunks {
		if _, ok := c.(vocab.BlockEnd); ok {
			t.Fatalf("a cut call ended: %+v", c)
		}
	}
	if fin := chunks[len(chunks)-1].(vocab.Finish); fin.Reason != vocab.FinishMaxTokens {
		t.Fatalf("finish = %+v", fin)
	}
}

// A refusal keeps reading to the terminal event, so its usage is reported before
// the content-refused Finish.
func TestDecodeRefusalKeepsTerminalUsage(t *testing.T) {
	chunks, err := decodeAll(t, sse(
		`{"type":"response.refusal.delta","output_index":0,"delta":"no"}`,
		`{"type":"response.refusal.done","output_index":0}`,
		`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":7,"output_tokens":2}}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) < 2 {
		t.Fatalf("chunks = %+v", chunks)
	}
	u, ok := chunks[len(chunks)-2].(vocab.UsageChunk)
	if !ok || u.Usage.Input != 7 || u.Usage.Output != 2 {
		t.Fatalf("usage = %+v", chunks[len(chunks)-2])
	}
	fin := chunks[len(chunks)-1].(vocab.Finish)
	if fin.Reason != vocab.FinishError || fin.Failure == nil || fin.Failure.Code != vocab.CodeContentRefused {
		t.Fatalf("finish = %+v", fin)
	}
}

func TestDecodeEndings(t *testing.T) {
	for name, tc := range map[string]struct {
		stream string
		code   vocab.Code
		finish bool // the failure arrives as a Finish, not an error
	}{
		"no terminal":          {sse(textDelta), vocab.CodeStreamClosed, false},
		"not json":             {sse(`{oops`), vocab.CodeMalformedResponse, false},
		"anonymous call":       {sse(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call"}}`), vocab.CodeMalformedResponse, false},
		"stray args":           {sse(`{"type":"response.function_call_arguments.delta","output_index":3,"delta":"{"}`), vocab.CodeMalformedResponse, false},
		"bad args":             {sse(callAdded, callArgs, `{"type":"response.output_item.done","output_index":1}`, `{"type":"response.completed","response":{"status":"completed"}}`), vocab.CodeMalformedResponse, false},
		"kind change":          {sse(textDelta, `{"type":"response.reasoning_text.delta","output_index":0,"delta":"y"}`), vocab.CodeMalformedResponse, false},
		"error event":          {sse(`{"type":"error","code":"rate_limit_exceeded","message":"slow"}`), vocab.CodeRateLimit, true},
		"failed":               {sse(`{"type":"response.failed","response":{"error":{"code":"server_error","message":"x"}}}`), vocab.CodeServer, true},
		"refusal, no terminal": {sse(`{"type":"response.refusal.delta","output_index":0,"delta":"no"}`), vocab.CodeStreamClosed, false},
		"content filter":       {sse(incomplete("content_filter")), vocab.CodeContentRefused, true},
		"odd incomplete":       {sse(incomplete("weird")), vocab.CodeMalformedResponse, true},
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
			if strings.HasPrefix(name, "refusal") && !strings.Contains(f.Error(), "refused") {
				t.Fatalf("failure = %v; want the refusal kept in its message", f)
			}
		})
	}
}

// A completed text-only response finishes stop.
func TestDecodeCompletedStop(t *testing.T) {
	chunks, err := decodeAll(t, sse(textDelta, `{"type":"response.completed","response":{"status":"completed"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if f := chunks[len(chunks)-1].(vocab.Finish); f.Reason != vocab.FinishStop {
		t.Fatalf("finish = %+v", f)
	}
}

// A surrogate pair split across two text deltas, or two argument deltas,
// decodes to its character rather than two U+FFFD.
func TestDecodeJoinsSplitSurrogates(t *testing.T) {
	stream := sse(
		`{"type":"response.output_text.delta","output_index":0,"delta":"a\ud83d"}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"\ude00b"}`,
		`{"type":"response.output_item.done","output_index":0}`,
		callAdded,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"s\":\"\ud83d"}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"\ude00\"}"}`,
		`{"type":"response.output_item.done","output_index":1}`,
		`{"type":"response.completed","response":{"status":"completed"}}`,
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
