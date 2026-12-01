package openaichat

import (
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/jsontext"
)

// ErrorClassifier turns an error body (a non-2xx response, or an in-stream error
// object, whose status is 0) into a failure; nil falls back to ErrorFailure.
type ErrorClassifier func(status int, h http.Header, body []byte) *vocab.Failure

// ErrorBody is the protocol's error envelope, {"error":{"message","type","code"}}.
type ErrorBody struct {
	Error struct {
		Message string          `json:"message"`
		Type    string          `json:"type"`
		Code    json.RawMessage `json:"code"`
	} `json:"error"`
}

// CodeString is the error's code as text: a JSON string unquoted, a number as
// written, null as "".
func (e ErrorBody) CodeString() string {
	var s string
	if json.Unmarshal(e.Error.Code, &s) == nil {
		return s
	}
	if raw := strings.TrimSpace(string(e.Error.Code)); raw != "null" {
		return raw
	}
	return ""
}

// ParseError reads an error envelope; ok is false when body is not one.
func ParseError(body []byte) (ErrorBody, bool) {
	var e ErrorBody
	if json.Unmarshal(body, &e) != nil || (e.Error.Type == "" && e.Error.Message == "" && len(e.Error.Code) == 0) {
		return ErrorBody{}, false
	}
	return e, true
}

// ErrorCodes maps the protocol's error codes and types onto the closed failure
// table; the code is consulted before the type.
var ErrorCodes = map[string]vocab.Code{
	"invalid_api_key":         vocab.CodeAuth,
	"authentication_error":    vocab.CodeAuth,
	"permission_error":        vocab.CodeAuth,
	"insufficient_quota":      vocab.CodeQuota,
	"rate_limit_exceeded":     vocab.CodeRateLimit,
	"rate_limit_error":        vocab.CodeRateLimit,
	"context_length_exceeded": vocab.CodeContextWindowExceeded,
	"model_not_found":         vocab.CodeUnknownModel,
	"invalid_request_error":   vocab.CodeInvalidRequest,
	"server_error":            vocab.CodeServer,
	"api_error":               vocab.CodeServer,
}

// ErrorFailure classifies by the error's code, then its type, then the status
// (transport.StatusFailure); an in-stream error it cannot classify is llm/server.
func ErrorFailure(status int, h http.Header, body []byte) *vocab.Failure {
	e, ok := ParseError(body)
	if ok {
		for _, k := range []string{e.CodeString(), e.Error.Type} {
			if code, known := ErrorCodes[k]; known && k != "" {
				return transport.Fail(code, "%s: %s", k, clip(e.Error.Message))
			}
		}
	}
	if status == 0 {
		f := transport.Fail(vocab.CodeServer, "the stream reported an error")
		if ok {
			f.Message = "the stream reported error type " + strconv.Quote(e.Error.Type)
		}
		return f
	}
	return transport.StatusFailure(status, h, body)
}

func clip(s string) string {
	const max = 512
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}

type chunkJSON struct {
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content          json.RawMessage `json:"content"`
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        *int `json:"prompt_tokens"`
		CompletionTokens    *int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens *int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// open is one block between its first delta and its end.
type open struct {
	kind     vocab.BlockKind
	text     strings.Builder
	id, name string
	args     strings.Builder
	join     jsontext.Joiner
}

// Decode reads a Chat Completions stream and yields the attempt's chunks. Blocks
// are numbered in first-seen order: reasoning (reasoning_content, the field
// compatible servers use), text, and one block per tool-call index. Reasoning or
// text ends when the other kind or a tool call starts; tool calls end at [DONE],
// in index order, before the usage and the Finish. Only choice 0 is read. An
// in-stream error object ends the stream with its classified failure; a chunk
// that is not JSON, or a tool call opened without its id and name, is
// llm/malformed-response; a stream that ends before [DONE] is llm/stream-closed.
// Usage already reported is yielded before every ending.
func Decode(body io.Reader, classify ErrorClassifier) iter.Seq2[vocab.Chunk, error] {
	if classify == nil {
		classify = ErrorFailure
	}
	return func(yield func(vocab.Chunk, error) bool) {
		blocks := map[int]*open{}
		tools := map[int]int{} // tool-call index -> block index
		next, textAt, reasonAt := 0, -1, -1
		var usage vocab.Usage
		haveUsage, usageSent := false, false
		reason := ""
		emitUsage := func() bool {
			if !haveUsage || usageSent {
				return true
			}
			usageSent = true
			u := usage
			u.Total = u.Input + u.CacheRead + u.CacheWrite + u.Output
			return yield(vocab.UsageChunk{Usage: u}, nil)
		}
		fault := func(err error) {
			if emitUsage() {
				yield(nil, err)
			}
		}
		malformed := func(format string, args ...any) {
			fault(transport.Fail(vocab.CodeMalformedResponse, format, args...))
		}
		// end yields the BlockEnd of block i; false stops the stream.
		end := func(i int) bool {
			b := blocks[i]
			delete(blocks, i)
			blk, ok := b.block()
			if !ok {
				malformed("openai-chat: tool call %q has arguments that are not a JSON object", b.id)
				return false
			}
			return yield(vocab.BlockEnd{Index: i, Block: blk}, nil)
		}
		endAt := func(at *int) bool {
			if *at < 0 {
				return true
			}
			i := *at
			*at = -1
			return end(i)
		}
		start := func(kind vocab.BlockKind, b *open) (int, bool) {
			i := next
			next++
			b.kind = kind
			blocks[i] = b
			return i, yield(vocab.BlockStart{Index: i, Kind: kind}, nil)
		}
		// delta joins one raw string delta into block i and yields it.
		delta := func(i int, raw json.RawMessage, field string) bool {
			b := blocks[i]
			s, ok := b.join.Join(raw)
			if !ok {
				malformed("openai-chat: %s is not a string", field)
				return false
			}
			if s == "" {
				return true
			}
			switch b.kind {
			case vocab.KindText:
				b.text.WriteString(s)
				return yield(vocab.TextDelta{Index: i, Text: s}, nil)
			case vocab.KindReasoning:
				b.text.WriteString(s)
				return yield(vocab.ReasoningDelta{Index: i, Text: s}, nil)
			}
			b.args.WriteString(s)
			return yield(vocab.ToolCallDelta{Index: i, ArgsDelta: s}, nil)
		}
		for ev, err := range transport.Events(body) {
			if err != nil {
				if errors.Is(err, transport.ErrTooLarge) {
					malformed("openai-chat: %v", err)
				} else {
					fault(err)
				}
				return
			}
			data := strings.TrimSpace(ev.Data)
			if data == "" {
				continue
			}
			if data == "[DONE]" {
				if !endAt(&reasonAt) || !endAt(&textAt) {
					return
				}
				// An output-cap finish leaves its tool calls open: their
				// arguments may be cut short, and the runtime drops every
				// tool call of a max-tokens finish anyway.
				if reason != "length" {
					for _, i := range slices.Sorted(maps.Keys(blocks)) {
						if !end(i) {
							return
						}
					}
				}
				if emitUsage() {
					yield(finish(reason), nil)
				}
				return
			}
			var c chunkJSON
			if err := json.Unmarshal([]byte(data), &c); err != nil {
				malformed("openai-chat: a chunk is not JSON: %v", err)
				return
			}
			if len(c.Error) > 0 && string(c.Error) != "null" {
				if emitUsage() {
					yield(vocab.Finish{Reason: vocab.FinishError, Failure: classify(0, nil, []byte(data))}, nil)
				}
				return
			}
			if u := c.Usage; u != nil {
				haveUsage = true
				cached := 0
				if d := u.PromptTokensDetails; d != nil && d.CachedTokens != nil && *d.CachedTokens > 0 {
					cached = *d.CachedTokens
				}
				if u.PromptTokens != nil && *u.PromptTokens >= 0 {
					usage.Input = max(*u.PromptTokens-cached, 0)
					usage.CacheRead = min(cached, *u.PromptTokens)
				}
				if u.CompletionTokens != nil && *u.CompletionTokens >= 0 {
					usage.Output = *u.CompletionTokens
				}
			}
			for _, ch := range c.Choices {
				if ch.Index != 0 {
					continue
				}
				d := ch.Delta
				if r := d.ReasoningContent; present(r) {
					if !endAt(&textAt) {
						return
					}
					if reasonAt < 0 {
						i, ok := start(vocab.KindReasoning, &open{})
						if !ok {
							return
						}
						reasonAt = i
					}
					if !delta(reasonAt, r, "reasoning_content") {
						return
					}
				}
				if t := d.Content; present(t) {
					if !endAt(&reasonAt) {
						return
					}
					if textAt < 0 {
						i, ok := start(vocab.KindText, &open{})
						if !ok {
							return
						}
						textAt = i
					}
					if !delta(textAt, t, "content") {
						return
					}
				}
				for _, tc := range d.ToolCalls {
					i, seen := tools[tc.Index]
					if !seen {
						if tc.ID == "" || tc.Function.Name == "" {
							malformed("openai-chat: tool call %d starts without its id and name", tc.Index)
							return
						}
						if !endAt(&reasonAt) || !endAt(&textAt) {
							return
						}
						var ok bool
						if i, ok = start(vocab.KindToolUse, &open{id: tc.ID, name: tc.Function.Name}); !ok {
							return
						}
						tools[tc.Index] = i
						if !yield(vocab.ToolCallDelta{Index: i, ID: tc.ID, Name: tc.Function.Name}, nil) {
							return
						}
					}
					b := blocks[i]
					if b == nil {
						malformed("openai-chat: tool call %d continues after it ended", tc.Index)
						return
					}
					if a := tc.Function.Arguments; present(a) && !delta(i, a, "arguments") {
						return
					}
				}
				if ch.FinishReason != nil && *ch.FinishReason != "" {
					reason = *ch.FinishReason
				}
			}
		}
		fault(transport.Fail(vocab.CodeStreamClosed, "openai-chat: the stream ended before [DONE]"))
	}
}

func finish(reason string) vocab.Finish {
	switch reason {
	case "stop", "":
		return vocab.Finish{Reason: vocab.FinishStop}
	case "tool_calls", "function_call":
		return vocab.Finish{Reason: vocab.FinishToolCalls}
	case "length":
		return vocab.Finish{Reason: vocab.FinishMaxTokens}
	case "content_filter":
		return vocab.Finish{Reason: vocab.FinishError, Failure: transport.Fail(vocab.CodeContentRefused, "the model refused")}
	}
	return vocab.Finish{Reason: vocab.FinishError,
		Failure: transport.Fail(vocab.CodeMalformedResponse, "openai-chat: unknown finish_reason %q", clip(reason))}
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
