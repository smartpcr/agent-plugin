package openairesp

import (
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/jsontext"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/openaichat"
)

// ErrorClassifier turns an error body (a non-2xx response, or an in-stream error
// re-wrapped as {"error":{...}}, whose status is 0) into a failure; nil falls
// back to ErrorFailure.
type ErrorClassifier func(status int, h http.Header, body []byte) *vocab.Failure

// ErrorFailure classifies an error body: the Responses API shares the Chat
// Completions error envelope and code table.
func ErrorFailure(status int, h http.Header, body []byte) *vocab.Failure {
	return openaichat.ErrorFailure(status, h, body)
}

type errJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Type    string `json:"type,omitempty"`
}

type itemJSON struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type usageJSON struct {
	InputTokens        *int `json:"input_tokens"`
	OutputTokens       *int `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

type eventJSON struct {
	Type        string          `json:"type"`
	OutputIndex int             `json:"output_index"`
	Item        *itemJSON       `json:"item"`
	Delta       json.RawMessage `json:"delta"`
	Code        string          `json:"code"`
	Message     string          `json:"message"`
	Response    *struct {
		Status            string     `json:"status"`
		Usage             *usageJSON `json:"usage"`
		Error             *errJSON   `json:"error"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	} `json:"response"`
}

type open struct {
	kind     vocab.BlockKind
	text     strings.Builder
	id, name string
	args     strings.Builder
	join     jsontext.Joiner
	// done marks a function call whose item ended with arguments that are not
	// a JSON object; it is held until the terminal event decides: an output-cap
	// finish drops it, any other ending fails it as malformed.
	done bool
}

// Decode reads a Responses event stream and yields the attempt's chunks. Each
// output item is one block, numbered in first-seen order: a reasoning item's
// summary and reasoning text, a message item's output text, a function_call
// item's arguments. A block ends at its response.output_item.done. The stream's
// terminal event is response.completed, response.incomplete or response.failed;
// an "error" event ends it with its classified failure, and a stream that ends
// before a terminal event is llm/stream-closed, even after a refusal part. A
// refusal part with a terminal event is llm/content-refused. Usage comes from
// the terminal response.
func Decode(body io.Reader, classify ErrorClassifier) iter.Seq2[vocab.Chunk, error] {
	if classify == nil {
		classify = ErrorFailure
	}
	return func(yield func(vocab.Chunk, error) bool) {
		blocks := map[int]*open{} // block index -> open block
		at := map[int]int{}       // output index -> block index
		next, calls := 0, 0
		refused := false
		refusal := vocab.Finish{Reason: vocab.FinishError, Failure: transport.Fail(vocab.CodeContentRefused, "the model refused")}
		malformed := func(format string, args ...any) {
			yield(nil, transport.Fail(vocab.CodeMalformedResponse, format, args...))
		}
		// end ends output item out's block; hold keeps a function call whose
		// arguments are cut short open for the terminal event.
		end := func(out int, hold bool) bool {
			i, ok := at[out]
			if !ok || blocks[i] == nil {
				return true
			}
			b := blocks[i]
			blk, ok := b.block()
			if !ok && hold {
				b.done = true
				return true
			}
			delete(blocks, i)
			if !ok {
				malformed("openai-responses: function call %q has arguments that are not a JSON object", b.id)
				return false
			}
			return yield(vocab.BlockEnd{Index: i, Block: blk}, nil)
		}
		// endAll ends the open blocks in index order; tools false leaves tool
		// calls open (an output-cap finish may have cut their arguments).
		endAll := func(tools bool) bool {
			for _, i := range slices.Sorted(maps.Keys(blocks)) {
				if blocks[i].kind == vocab.KindToolUse && !tools {
					continue
				}
				for out, bi := range at {
					if bi == i && !end(out, false) {
						return false
					}
				}
			}
			return true
		}
		start := func(out int, b *open) (int, bool) {
			i := next
			next++
			blocks[i] = b
			at[out] = i
			return i, yield(vocab.BlockStart{Index: i, Kind: b.kind}, nil)
		}
		// join decodes one raw string delta of block b.
		join := func(b *open, raw json.RawMessage) (string, bool) {
			s, ok := b.join.Join(raw)
			if !ok {
				malformed("openai-responses: a delta is not a string")
			}
			return s, ok
		}
		// delta appends text to output item out, opening its block on first use.
		delta := func(out int, kind vocab.BlockKind, raw json.RawMessage) bool {
			i, seen := at[out]
			if !seen {
				var ok bool
				if i, ok = start(out, &open{kind: kind}); !ok {
					return false
				}
			}
			b := blocks[i]
			if b == nil || b.kind != kind {
				malformed("openai-responses: output %d gets %s text after it ended or as another kind", out, kind)
				return false
			}
			text, ok := join(b, raw)
			if !ok {
				return false
			}
			if text == "" {
				return true
			}
			b.text.WriteString(text)
			if kind == vocab.KindReasoning {
				return yield(vocab.ReasoningDelta{Index: i, Text: text}, nil)
			}
			return yield(vocab.TextDelta{Index: i, Text: text}, nil)
		}
		terminal := func(fin vocab.Finish, u *usageJSON) {
			if refused {
				fin = refusal
			}
			if u != nil {
				if !yield(vocab.UsageChunk{Usage: usage(u)}, nil) {
					return
				}
			}
			yield(fin, nil)
		}
		for ev, err := range transport.Events(body) {
			if err != nil {
				if errors.Is(err, transport.ErrTooLarge) {
					malformed("openai-responses: %v", err)
				} else {
					yield(nil, err)
				}
				return
			}
			data := strings.TrimSpace(ev.Data)
			if data == "" || data == "[DONE]" {
				continue
			}
			var e eventJSON
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				malformed("openai-responses: an event is not JSON: %v", err)
				return
			}
			switch e.Type {
			case "response.output_item.added":
				if e.Item == nil || e.Item.Type != "function_call" {
					continue
				}
				if e.Item.CallID == "" || e.Item.Name == "" {
					malformed("openai-responses: function call %d starts without its call id and name", e.OutputIndex)
					return
				}
				calls++
				i, ok := start(e.OutputIndex, &open{kind: vocab.KindToolUse, id: e.Item.CallID, name: e.Item.Name})
				if !ok || !yield(vocab.ToolCallDelta{Index: i, ID: e.Item.CallID, Name: e.Item.Name}, nil) {
					return
				}
			case "response.output_text.delta":
				if present(e.Delta) && !delta(e.OutputIndex, vocab.KindText, e.Delta) {
					return
				}
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				if present(e.Delta) && !delta(e.OutputIndex, vocab.KindReasoning, e.Delta) {
					return
				}
			case "response.refusal.delta", "response.refusal.done":
				// The terminal event still carries the attempt's usage.
				refused = true
			case "response.function_call_arguments.delta":
				i, seen := at[e.OutputIndex]
				b := blocks[i]
				if !seen || b == nil || b.kind != vocab.KindToolUse || b.done {
					malformed("openai-responses: arguments for output %d, which is not an open function call", e.OutputIndex)
					return
				}
				if present(e.Delta) {
					a, ok := join(b, e.Delta)
					if !ok {
						return
					}
					if a != "" {
						b.args.WriteString(a)
						if !yield(vocab.ToolCallDelta{Index: i, ArgsDelta: a}, nil) {
							return
						}
					}
				}
			case "response.output_item.done":
				if !end(e.OutputIndex, true) {
					return
				}
			case "response.completed":
				if !endAll(true) {
					return
				}
				fin := vocab.Finish{Reason: vocab.FinishStop}
				if calls > 0 {
					fin.Reason = vocab.FinishToolCalls
				}
				terminal(fin, respUsage(e))
				return
			case "response.incomplete":
				reason := ""
				if e.Response != nil && e.Response.IncompleteDetails != nil {
					reason = e.Response.IncompleteDetails.Reason
				}
				fin := vocab.Finish{Reason: vocab.FinishMaxTokens}
				switch reason {
				case "max_output_tokens":
				case "content_filter":
					fin = vocab.Finish{Reason: vocab.FinishError, Failure: transport.Fail(vocab.CodeContentRefused, "the model refused")}
				default:
					fin = vocab.Finish{Reason: vocab.FinishError,
						Failure: transport.Fail(vocab.CodeMalformedResponse, "openai-responses: unknown incomplete reason %q", reason)}
				}
				if !endAll(false) {
					return
				}
				terminal(fin, respUsage(e))
				return
			case "response.failed", "error":
				ej := errJSON{Code: e.Code, Message: e.Message}
				if e.Response != nil && e.Response.Error != nil {
					ej = *e.Response.Error
				}
				body, _ := json.Marshal(map[string]errJSON{"error": ej})
				terminal(vocab.Finish{Reason: vocab.FinishError, Failure: classify(0, nil, body)}, respUsage(e))
				return
			}
		}
		// A refusal seen before the stream closed early is kept in the message,
		// but the stream did not complete, so the failure is still stream-closed.
		if refused {
			yield(nil, transport.Fail(vocab.CodeStreamClosed, "openai-responses: the stream ended before the response completed, after the model refused"))
			return
		}
		yield(nil, transport.Fail(vocab.CodeStreamClosed, "openai-responses: the stream ended before the response completed"))
	}
}

func respUsage(e eventJSON) *usageJSON {
	if e.Response == nil {
		return nil
	}
	return e.Response.Usage
}

func usage(u *usageJSON) vocab.Usage {
	var out vocab.Usage
	cached := 0
	if d := u.InputTokensDetails; d != nil && d.CachedTokens != nil && *d.CachedTokens > 0 {
		cached = *d.CachedTokens
	}
	if u.InputTokens != nil && *u.InputTokens >= 0 {
		out.Input = max(*u.InputTokens-cached, 0)
		out.CacheRead = min(cached, *u.InputTokens)
	}
	if u.OutputTokens != nil && *u.OutputTokens >= 0 {
		out.Output = *u.OutputTokens
	}
	out.Total = out.Input + out.CacheRead + out.Output
	return out
}

func (b *open) block() (vocab.Block, bool) {
	switch b.kind {
	case vocab.KindText:
		return vocab.TextBlock(b.text.String() + b.join.Flush()), true
	case vocab.KindReasoning:
		return vocab.ReasoningBlock(b.text.String()+b.join.Flush(), "", false), true
	}
	b.args.WriteString(b.join.Flush())
	args := strings.TrimSpace(b.args.String())
	if args == "" {
		args = "{}"
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
		return vocab.Block{}, false
	}
	return vocab.ToolUseBlock(b.id, b.name, json.RawMessage(args)), true
}

// present reports whether raw is a JSON value other than null or "".
func present(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""`
}
