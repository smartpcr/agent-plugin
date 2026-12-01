package gemini

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/jsontext"
)

// ErrorClassifier turns an error body (a non-2xx response, or an in-stream error
// object, whose status is 0) into a failure; nil falls back to ErrorFailure.
type ErrorClassifier func(status int, h http.Header, body []byte) *vocab.Failure

// ErrorBody is the API's error envelope, {"error":{"code","message","status","details"}}.
type ErrorBody struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			Reason string `json:"reason"`
		} `json:"details"`
	} `json:"error"`
}

// ParseError reads an error envelope; ok is false when body is not one.
func ParseError(body []byte) (ErrorBody, bool) {
	var e ErrorBody
	if json.Unmarshal(body, &e) != nil || (e.Error.Status == "" && e.Error.Message == "" && e.Error.Code == 0) {
		return ErrorBody{}, false
	}
	return e, true
}

// ErrorCodes maps the API's status names and detail reasons onto the closed
// failure table; a detail reason is consulted before the status name, so a key
// the API rejects as INVALID_ARGUMENT/API_KEY_INVALID is llm/auth.
var ErrorCodes = map[string]vocab.Code{
	"API_KEY_INVALID":     vocab.CodeAuth,
	"UNAUTHENTICATED":     vocab.CodeAuth,
	"PERMISSION_DENIED":   vocab.CodeAuth,
	"RESOURCE_EXHAUSTED":  vocab.CodeRateLimit,
	"NOT_FOUND":           vocab.CodeUnknownModel,
	"INVALID_ARGUMENT":    vocab.CodeInvalidRequest,
	"FAILED_PRECONDITION": vocab.CodeInvalidRequest,
	"INTERNAL":            vocab.CodeServer,
	"UNAVAILABLE":         vocab.CodeServer,
	"DEADLINE_EXCEEDED":   vocab.CodeTimeout,
}

// ErrorFailure classifies by a detail reason, then the status name, then the
// HTTP status (transport.StatusFailure); an in-stream error it cannot classify
// is llm/server.
func ErrorFailure(status int, h http.Header, body []byte) *vocab.Failure {
	e, ok := ParseError(body)
	if ok {
		keys := []string{}
		for _, d := range e.Error.Details {
			keys = append(keys, d.Reason)
		}
		for _, k := range append(keys, e.Error.Status) {
			if code, known := ErrorCodes[k]; known {
				return transport.Fail(code, "%s: %s", k, clip(e.Error.Message))
			}
		}
	}
	if status == 0 {
		return transport.Fail(vocab.CodeServer, "the stream reported an error")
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
	Candidates []struct {
		Index   int `json:"index"`
		Content struct {
			Parts []struct {
				Text         json.RawMessage `json:"text"`
				Thought      bool            `json:"thought"`
				FunctionCall *struct {
					ID   string          `json:"id"`
					Name string          `json:"name"`
					Args json.RawMessage `json:"args"`
				} `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		Prompt   *int `json:"promptTokenCount"`
		Output   *int `json:"candidatesTokenCount"`
		Cached   *int `json:"cachedContentTokenCount"`
		Thoughts *int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	ResponseID string          `json:"responseId"`
	Error      json.RawMessage `json:"error"`
}

// Decode reads a streamGenerateContent (alt=sse) stream and yields the attempt's
// chunks. Only candidate 0 is read. Reasoning (thought parts) and text are one
// block per run; a functionCall part arrives whole and is one tool block,
// started and ended at once, its id the part's or, when the API sends none,
// responseId-n. The stream has no terminal event: it is finished when a
// finishReason arrived and the body ended; a body that ends without one is
// llm/stream-closed. Usage is the last usageMetadata (the API reports running
// totals), yielded before every ending.
func Decode(body io.Reader, classify ErrorClassifier) iter.Seq2[vocab.Chunk, error] {
	if classify == nil {
		classify = ErrorFailure
	}
	return func(yield func(vocab.Chunk, error) bool) {
		next, open := 0, -1
		openKind := vocab.BlockKind("")
		var text strings.Builder
		var join jsontext.Joiner
		var usage vocab.Usage
		haveUsage, usageSent, calls := false, false, 0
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
		closeOpen := func() bool {
			if open < 0 {
				return true
			}
			text.WriteString(join.Flush())
			blk := vocab.TextBlock(text.String())
			if openKind == vocab.KindReasoning {
				blk = vocab.ReasoningBlock(text.String(), "", false)
			}
			i := open
			open = -1
			text.Reset()
			return yield(vocab.BlockEnd{Index: i, Block: blk}, nil)
		}
		appendText := func(kind vocab.BlockKind, raw json.RawMessage) bool {
			if open >= 0 && openKind != kind && !closeOpen() {
				return false
			}
			if open < 0 {
				open, openKind = next, kind
				next++
				if !yield(vocab.BlockStart{Index: open, Kind: kind}, nil) {
					return false
				}
			}
			s, ok := join.Join(raw)
			if !ok {
				fault(transport.Fail(vocab.CodeMalformedResponse, "gemini: part text is not a string"))
				return false
			}
			if s == "" {
				return true
			}
			text.WriteString(s)
			if kind == vocab.KindReasoning {
				return yield(vocab.ReasoningDelta{Index: open, Text: s}, nil)
			}
			return yield(vocab.TextDelta{Index: open, Text: s}, nil)
		}
		for ev, err := range transport.Events(body) {
			if err != nil {
				if errors.Is(err, transport.ErrTooLarge) {
					fault(transport.Fail(vocab.CodeMalformedResponse, "gemini: %v", err))
				} else {
					fault(err)
				}
				return
			}
			data := strings.TrimSpace(ev.Data)
			if data == "" {
				continue
			}
			var c chunkJSON
			if err := json.Unmarshal([]byte(data), &c); err != nil {
				fault(transport.Fail(vocab.CodeMalformedResponse, "gemini: an event is not JSON: %v", err))
				return
			}
			if len(c.Error) > 0 && string(c.Error) != "null" {
				if emitUsage() {
					yield(vocab.Finish{Reason: vocab.FinishError, Failure: classify(0, nil, []byte(data))}, nil)
				}
				return
			}
			if u := c.UsageMetadata; u != nil {
				haveUsage = true
				cached := 0
				if u.Cached != nil && *u.Cached > 0 {
					cached = *u.Cached
				}
				if u.Prompt != nil && *u.Prompt >= 0 {
					usage.Input = max(*u.Prompt-cached, 0)
					usage.CacheRead = min(cached, *u.Prompt)
				}
				usage.Output = 0
				for _, n := range []*int{u.Output, u.Thoughts} {
					if n != nil && *n > 0 {
						usage.Output += *n
					}
				}
			}
			for _, cand := range c.Candidates {
				if cand.Index != 0 {
					continue
				}
				for _, p := range cand.Content.Parts {
					switch {
					case p.FunctionCall != nil:
						fc := p.FunctionCall
						calls++
						id := fc.ID
						if id == "" {
							id = fmt.Sprintf("%s-%d", c.ResponseID, calls)
						}
						args := strings.TrimSpace(string(fc.Args))
						if args == "" || args == "null" {
							args = "{}"
						}
						var obj map[string]json.RawMessage
						if fc.Name == "" || json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
							fault(transport.Fail(vocab.CodeMalformedResponse, "gemini: function call %d has no name or arguments that are not an object", calls))
							return
						}
						if !closeOpen() {
							return
						}
						i := next
						next++
						if !yield(vocab.BlockStart{Index: i, Kind: vocab.KindToolUse}, nil) ||
							!yield(vocab.ToolCallDelta{Index: i, ID: id, Name: fc.Name}, nil) ||
							!yield(vocab.ToolCallDelta{Index: i, ArgsDelta: args}, nil) ||
							!yield(vocab.BlockEnd{Index: i, Block: vocab.ToolUseBlock(id, fc.Name, json.RawMessage(args))}, nil) {
							return
						}
					case len(p.Text) > 0 && string(p.Text) != `""` && string(p.Text) != "null":
						kind := vocab.KindText
						if p.Thought {
							kind = vocab.KindReasoning
						}
						if !appendText(kind, p.Text) {
							return
						}
					}
				}
				if cand.FinishReason != "" {
					reason = cand.FinishReason
				}
			}
		}
		if reason == "" {
			fault(transport.Fail(vocab.CodeStreamClosed, "gemini: the stream ended without a finishReason"))
			return
		}
		if closeOpen() && emitUsage() {
			yield(finish(reason, calls > 0), nil)
		}
	}
}

func finish(reason string, calls bool) vocab.Finish {
	switch reason {
	case "STOP":
		if calls {
			return vocab.Finish{Reason: vocab.FinishToolCalls}
		}
		return vocab.Finish{Reason: vocab.FinishStop}
	case "MAX_TOKENS":
		return vocab.Finish{Reason: vocab.FinishMaxTokens}
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return vocab.Finish{Reason: vocab.FinishError, Failure: transport.Fail(vocab.CodeContentRefused, "gemini: the model refused (%s)", reason)}
	case "MALFORMED_FUNCTION_CALL":
		return vocab.Finish{Reason: vocab.FinishError, Failure: transport.Fail(vocab.CodeMalformedResponse, "gemini: the model produced a malformed function call")}
	}
	return vocab.Finish{Reason: vocab.FinishError,
		Failure: transport.Fail(vocab.CodeMalformedResponse, "gemini: unknown finishReason %q", clip(reason))}
}
