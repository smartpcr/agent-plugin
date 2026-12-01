// Package openaichat is the OpenAI Chat Completions wire driver (DH-D-LLM-4):
// a pure encoder from a harness request to request bytes and a decoder from the
// streamed chunks to vocab chunks. It does no I/O; provider/openaichat posts the
// bytes through the shared model transport.
package openaichat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// Surface is what Encode reads: a session.Request, or the surface.Built that
// surface.Rebuild reconstructs at the same position.
type Surface interface {
	Messages() ([]vocab.Message, error)
	Tools() []vocab.ToolSchema
}

// Encoded is a request body and what the encoder noticed rendering it.
type Encoded struct {
	Body []byte
	// Diagnostics name lossy renderings, e.g. reasoning the protocol cannot
	// send back.
	Diagnostics []string
}

type request struct {
	Model           string         `json:"model"`
	Messages        []message      `json:"messages"`
	Tools           []tool         `json:"tools,omitempty"`
	ToolChoice      any            `json:"tool_choice,omitempty"`
	MaxTokens       int            `json:"max_tokens,omitempty"`
	Temperature     *float64       `json:"temperature,omitempty"`
	TopP            *float64       `json:"top_p,omitempty"`
	Stop            []string       `json:"stop,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Stream          bool           `json:"stream"`
	StreamOptions   *streamOptions `json:"stream_options,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type message struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type toolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type tool struct {
	Type     string      `json:"type"`
	Function toolFuncDef `json:"function"`
}

type toolFuncDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type namedFunc struct {
	Name string `json:"name"`
}

type namedChoice struct {
	Type     string    `json:"type"`
	Function namedFunc `json:"function"`
}

func str(s string) *string { return &s }

// Encode renders src for model under cfg, deterministically: the same surface,
// model and config give the same bytes. System and developer messages are
// system messages in place; a tool result is one tool message per call; an
// assistant message's text is joined and its tool calls keep their order.
// Reasoning is not sent back (the protocol has no field for it) and is named in
// Diagnostics. An image is llm/unsupported-content until image admission
// (DH-D-STORAGE-4) lets a keyed route carry one.
func Encode(src Surface, model string, cfg vocab.CallConfig) (Encoded, error) {
	var out Encoded
	c := cfg.Controls
	msgs, err := src.Messages()
	if err != nil {
		return out, err
	}
	req := request{Model: model, Messages: []message{}, MaxTokens: c.MaxOutputTokens,
		Temperature: c.Temperature, TopP: c.TopP, Stop: c.Stop, ReasoningEffort: c.Effort,
		Stream: true, StreamOptions: &streamOptions{IncludeUsage: true}}
	for i, m := range msgs {
		switch m.Role() {
		case vocab.RoleSystem, vocab.RoleDeveloper, vocab.RoleUser:
			text, err := plainText(m)
			if err != nil {
				return out, err
			}
			role := "system"
			if m.Role() == vocab.RoleUser {
				role = "user"
			}
			if text != "" {
				req.Messages = append(req.Messages, message{Role: role, Content: str(text)})
			}
		case vocab.RoleAssistant:
			am, diag, err := assistant(m, i)
			if err != nil {
				return out, err
			}
			out.Diagnostics = append(out.Diagnostics, diag...)
			if am.Content != nil || len(am.ToolCalls) > 0 {
				req.Messages = append(req.Messages, am)
			}
		default:
			for _, b := range m.Blocks() {
				if b.Kind != vocab.KindToolResult {
					return out, failf(vocab.CodeUnsupportedContent, "openai-chat: a %s message carries a %s block", m.Role(), b.Kind)
				}
				text, err := resultText(b.ToolResult)
				if err != nil {
					return out, err
				}
				req.Messages = append(req.Messages, message{Role: "tool", Content: str(text), ToolCallID: b.ToolResult.CallID})
			}
		}
	}
	for _, t := range src.Tools() {
		req.Tools = append(req.Tools, tool{Type: "function", Function: toolFuncDef{Name: t.Name, Description: t.Description, Parameters: t.Parameters}})
	}
	switch c.ToolChoice.Mode {
	case vocab.ToolChoiceAuto, vocab.ToolChoiceNone, vocab.ToolChoiceRequired:
		req.ToolChoice = string(c.ToolChoice.Mode)
	case vocab.ToolChoiceTool:
		req.ToolChoice = namedChoice{Type: "function", Function: namedFunc{Name: c.ToolChoice.Name}}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return out, failf(vocab.CodeInvalidRequest, "openai-chat: the request does not encode: %v", err)
	}
	out.Body = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return out, nil
}

func assistant(m vocab.Message, i int) (message, []string, error) {
	am := message{Role: "assistant"}
	var text, diag []string
	for _, b := range m.Blocks() {
		switch b.Kind {
		case vocab.KindText:
			if b.Text.Text != "" {
				text = append(text, b.Text.Text)
			}
		case vocab.KindReasoning:
			diag = append(diag, fmt.Sprintf("openai-chat: reasoning of message %d is not sent back", i))
		case vocab.KindToolUse:
			args := strings.TrimSpace(string(b.ToolUse.Args))
			if args == "" {
				args = "{}"
			}
			am.ToolCalls = append(am.ToolCalls, toolCall{ID: b.ToolUse.ID, Type: "function",
				Function: function{Name: b.ToolUse.Name, Arguments: args}})
		default:
			return am, nil, failf(vocab.CodeUnsupportedContent, "openai-chat: an assistant message carries a %s block", b.Kind)
		}
	}
	if len(text) > 0 {
		am.Content = str(strings.Join(text, ""))
	}
	return am, diag, nil
}

// plainText joins the text blocks of a system, developer or user message; any
// other block is llm/unsupported-content.
func plainText(m vocab.Message) (string, error) {
	var parts []string
	for _, b := range m.Blocks() {
		if b.Kind != vocab.KindText {
			return "", failf(vocab.CodeUnsupportedContent, "openai-chat: a %s message carries a %s block", m.Role(), b.Kind)
		}
		if b.Text.Text != "" {
			parts = append(parts, b.Text.Text)
		}
	}
	return strings.Join(parts, "\n"), nil
}

// resultText is a tool result's text; an error result is prefixed so the model
// can tell it from output, since the protocol has no error flag.
func resultText(r *vocab.ToolResult) (string, error) {
	var text []string
	for _, p := range r.Parts {
		if p.Image != nil {
			return "", failf(vocab.CodeUnsupportedContent, "openai-chat: tool result %s carries an image", r.CallID)
		}
		if p.Text != nil {
			text = append(text, p.Text.Text)
		}
	}
	s := strings.Join(text, "\n")
	if r.IsError {
		s = "error: " + s
	}
	return s, nil
}

func failf(code vocab.Code, format string, args ...any) *vocab.Failure {
	f, err := vocab.NewFailure(code, fmt.Sprintf(format, args...))
	if err != nil {
		panic(err)
	}
	return f
}
