// Package openairesp is the OpenAI Responses wire driver (DH-D-LLM-4): a pure
// encoder from a harness request to request bytes and a decoder from the
// streamed events to vocab chunks. It does no I/O; provider/openairesp posts the
// bytes through the shared model transport.
package openairesp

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
	Body        []byte
	Diagnostics []string
}

type request struct {
	Model           string     `json:"model"`
	Input           []item     `json:"input"`
	Tools           []tool     `json:"tools,omitempty"`
	ToolChoice      any        `json:"tool_choice,omitempty"`
	MaxOutputTokens int        `json:"max_output_tokens,omitempty"`
	Temperature     *float64   `json:"temperature,omitempty"`
	TopP            *float64   `json:"top_p,omitempty"`
	Reasoning       *reasoning `json:"reasoning,omitempty"`
	Store           bool       `json:"store"`
	Stream          bool       `json:"stream"`
}

type reasoning struct {
	Effort string `json:"effort"`
}

// item is one input item: a message, a function call or a call's output.
type item struct {
	Type      string    `json:"type"`
	Role      string    `json:"role,omitempty"`
	Content   []content `json:"content,omitempty"`
	CallID    string    `json:"call_id,omitempty"`
	Name      string    `json:"name,omitempty"`
	Arguments string    `json:"arguments,omitempty"`
	Output    *string   `json:"output,omitempty"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type tool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      bool            `json:"strict"`
}

type namedChoice struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// Encode renders src for model under cfg, deterministically. Messages become
// input items in order: system and developer text are system and developer
// messages, user text is input_text, assistant text is output_text and each tool
// call is a function_call item; a tool result is a function_call_output.
// Requests are not stored (store false), so reasoning is not sent back and is
// named in Diagnostics. Tools are sent with strict false (areas/llm.md tool
// schema table). The protocol has no stop sequences: a Stop control is
// llm/unsupported-option. An image is llm/unsupported-content until image
// admission (DH-D-STORAGE-4) lets a keyed route carry one.
func Encode(src Surface, model string, cfg vocab.CallConfig) (Encoded, error) {
	var out Encoded
	c := cfg.Controls
	if len(c.Stop) > 0 {
		return out, failf(vocab.CodeUnsupportedOption, "openai-responses: the protocol has no stop sequences")
	}
	msgs, err := src.Messages()
	if err != nil {
		return out, err
	}
	req := request{Model: model, Input: []item{}, MaxOutputTokens: c.MaxOutputTokens,
		Temperature: c.Temperature, TopP: c.TopP, Stream: true}
	if c.Effort != "" {
		req.Reasoning = &reasoning{Effort: c.Effort}
	}
	for i, m := range msgs {
		switch m.Role() {
		case vocab.RoleSystem, vocab.RoleDeveloper, vocab.RoleUser:
			text, err := plainText(m)
			if err != nil {
				return out, err
			}
			if text != "" {
				req.Input = append(req.Input, item{Type: "message", Role: string(m.Role()),
					Content: []content{{Type: "input_text", Text: text}}})
			}
		case vocab.RoleAssistant:
			items, diag, err := assistant(m, i)
			if err != nil {
				return out, err
			}
			out.Diagnostics = append(out.Diagnostics, diag...)
			req.Input = append(req.Input, items...)
		default:
			for _, b := range m.Blocks() {
				if b.Kind != vocab.KindToolResult {
					return out, failf(vocab.CodeUnsupportedContent, "openai-responses: a %s message carries a %s block", m.Role(), b.Kind)
				}
				text, err := resultText(b.ToolResult)
				if err != nil {
					return out, err
				}
				req.Input = append(req.Input, item{Type: "function_call_output", CallID: b.ToolResult.CallID, Output: &text})
			}
		}
	}
	for _, t := range src.Tools() {
		req.Tools = append(req.Tools, tool{Type: "function", Name: t.Name, Description: t.Description, Parameters: t.Parameters})
	}
	switch c.ToolChoice.Mode {
	case vocab.ToolChoiceAuto, vocab.ToolChoiceNone, vocab.ToolChoiceRequired:
		req.ToolChoice = string(c.ToolChoice.Mode)
	case vocab.ToolChoiceTool:
		req.ToolChoice = namedChoice{Type: "function", Name: c.ToolChoice.Name}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return out, failf(vocab.CodeInvalidRequest, "openai-responses: the request does not encode: %v", err)
	}
	out.Body = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return out, nil
}

// assistant renders an assistant message as an output_text message (its text
// joined) followed by its function calls in order.
func assistant(m vocab.Message, i int) ([]item, []string, error) {
	var text, diag []string
	var calls []item
	for _, b := range m.Blocks() {
		switch b.Kind {
		case vocab.KindText:
			if b.Text.Text != "" {
				text = append(text, b.Text.Text)
			}
		case vocab.KindReasoning:
			diag = append(diag, fmt.Sprintf("openai-responses: reasoning of message %d is not sent back", i))
		case vocab.KindToolUse:
			args := strings.TrimSpace(string(b.ToolUse.Args))
			if args == "" {
				args = "{}"
			}
			calls = append(calls, item{Type: "function_call", CallID: b.ToolUse.ID, Name: b.ToolUse.Name, Arguments: args})
		default:
			return nil, nil, failf(vocab.CodeUnsupportedContent, "openai-responses: an assistant message carries a %s block", b.Kind)
		}
	}
	var items []item
	if len(text) > 0 {
		items = append(items, item{Type: "message", Role: "assistant",
			Content: []content{{Type: "output_text", Text: strings.Join(text, "")}}})
	}
	return append(items, calls...), diag, nil
}

func plainText(m vocab.Message) (string, error) {
	var parts []string
	for _, b := range m.Blocks() {
		if b.Kind != vocab.KindText {
			return "", failf(vocab.CodeUnsupportedContent, "openai-responses: a %s message carries a %s block", m.Role(), b.Kind)
		}
		if b.Text.Text != "" {
			parts = append(parts, b.Text.Text)
		}
	}
	return strings.Join(parts, "\n"), nil
}

// resultText is a tool result's text; an error result is prefixed, since the
// protocol has no error flag.
func resultText(r *vocab.ToolResult) (string, error) {
	var text []string
	for _, p := range r.Parts {
		if p.Image != nil {
			return "", failf(vocab.CodeUnsupportedContent, "openai-responses: tool result %s carries an image", r.CallID)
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
