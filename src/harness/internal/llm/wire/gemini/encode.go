// Package gemini is the Gemini API wire driver (DH-D-LLM-4): a pure encoder from
// a harness request to a streamGenerateContent body and a decoder from the
// streamed GenerateContentResponse events to vocab chunks. It does no I/O;
// provider/gemini posts the bytes through the shared model transport.
package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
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
	SystemInstruction *content    `json:"systemInstruction,omitempty"`
	Contents          []content   `json:"contents"`
	Tools             []toolSet   `json:"tools,omitempty"`
	ToolConfig        *toolConfig `json:"toolConfig,omitempty"`
	GenerationConfig  *genConfig  `json:"generationConfig,omitempty"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

type part struct {
	Text             string        `json:"text,omitempty"`
	Thought          bool          `json:"thought,omitempty"`
	FunctionCall     *functionCall `json:"functionCall,omitempty"`
	FunctionResponse *functionResp `json:"functionResponse,omitempty"`
}

type functionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type functionResp struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type toolSet struct {
	FunctionDeclarations []funcDecl `json:"functionDeclarations"`
}

type funcDecl struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

type toolConfig struct {
	FunctionCallingConfig fcConfig `json:"functionCallingConfig"`
}

type fcConfig struct {
	Mode    string   `json:"mode"`
	Allowed []string `json:"allowedFunctionNames,omitempty"`
}

type genConfig struct {
	MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"topP,omitempty"`
	StopSequences   []string `json:"stopSequences,omitempty"`
}

// Encode renders src for model under cfg, deterministically. System and
// developer messages join into systemInstruction; user and tool messages are
// "user" contents, assistant messages "model" contents. A tool result is a
// functionResponse named after the call it answers, found in an earlier
// assistant message. Reasoning is not sent back and is named in Diagnostics;
// an image is llm/unsupported-content until image admission (DH-D-STORAGE-4).
// The model is in the endpoint, not the body; an effort is refused, since the
// level spellings are catalogue data the route does not yet carry.
func Encode(src Surface, model string, cfg vocab.CallConfig) (Encoded, error) {
	var out Encoded
	c := cfg.Controls
	if c.Effort != "" {
		return out, failf(vocab.CodeUnsupportedReasoningEffort, "gemini: %s takes no effort on this route", model)
	}
	msgs, err := src.Messages()
	if err != nil {
		return out, err
	}
	req := request{Contents: []content{}}
	var system []string
	names := map[string]string{} // call id -> tool name
	for i, m := range msgs {
		var parts []part
		role := "user"
		for _, b := range m.Blocks() {
			switch {
			case b.Kind == vocab.KindText:
				if b.Text.Text != "" {
					parts = append(parts, part{Text: b.Text.Text})
				}
			case b.Kind == vocab.KindReasoning && m.Role() == vocab.RoleAssistant:
				out.Diagnostics = append(out.Diagnostics, fmt.Sprintf("gemini: reasoning of message %d is not sent back", i))
			case b.Kind == vocab.KindToolUse && m.Role() == vocab.RoleAssistant:
				args := json.RawMessage(strings.TrimSpace(string(b.ToolUse.Args)))
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				names[b.ToolUse.ID] = b.ToolUse.Name
				parts = append(parts, part{FunctionCall: &functionCall{ID: b.ToolUse.ID, Name: b.ToolUse.Name, Args: args}})
			case b.Kind == vocab.KindToolResult:
				p, err := result(b.ToolResult, names)
				if err != nil {
					return out, err
				}
				parts = append(parts, p)
			default:
				return out, failf(vocab.CodeUnsupportedContent, "gemini: a %s message carries a %s block", m.Role(), b.Kind)
			}
		}
		switch m.Role() {
		case vocab.RoleSystem, vocab.RoleDeveloper:
			for _, p := range parts {
				system = append(system, p.Text)
			}
			continue
		case vocab.RoleAssistant:
			role = "model"
		}
		if len(parts) > 0 {
			req.Contents = append(req.Contents, content{Role: role, Parts: parts})
		}
	}
	if len(system) > 0 {
		req.SystemInstruction = &content{Parts: []part{{Text: strings.Join(system, "\n")}}}
	}
	if tools := src.Tools(); len(tools) > 0 {
		set := toolSet{}
		for _, t := range tools {
			params, err := Project(t.Parameters)
			if err != nil {
				return out, failf(vocab.CodeInvalidRequest, "gemini: tool %s: %v", t.Name, err)
			}
			set.FunctionDeclarations = append(set.FunctionDeclarations, funcDecl{Name: t.Name, Description: t.Description, Parameters: params})
		}
		req.Tools = []toolSet{set}
	}
	switch c.ToolChoice.Mode {
	case vocab.ToolChoiceAuto:
		req.ToolConfig = &toolConfig{fcConfig{Mode: "AUTO"}}
	case vocab.ToolChoiceNone:
		req.ToolConfig = &toolConfig{fcConfig{Mode: "NONE"}}
	case vocab.ToolChoiceRequired:
		req.ToolConfig = &toolConfig{fcConfig{Mode: "ANY"}}
	case vocab.ToolChoiceTool:
		req.ToolConfig = &toolConfig{fcConfig{Mode: "ANY", Allowed: []string{c.ToolChoice.Name}}}
	}
	if c.MaxOutputTokens > 0 || c.Temperature != nil || c.TopP != nil || len(c.Stop) > 0 {
		req.GenerationConfig = &genConfig{MaxOutputTokens: c.MaxOutputTokens, Temperature: c.Temperature, TopP: c.TopP, StopSequences: c.Stop}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return out, failf(vocab.CodeInvalidRequest, "gemini: the request does not encode: %v", err)
	}
	out.Body = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return out, nil
}

// result is the functionResponse of r: {"output": text} or {"error": text}.
func result(r *vocab.ToolResult, names map[string]string) (part, error) {
	name, ok := names[r.CallID]
	if !ok {
		return part{}, failf(vocab.CodeInvalidRequest, "gemini: tool result %s answers no earlier call", r.CallID)
	}
	var text []string
	for _, p := range r.Parts {
		if p.Image != nil {
			return part{}, failf(vocab.CodeUnsupportedContent, "gemini: tool result %s carries an image", r.CallID)
		}
		if p.Text != nil {
			text = append(text, p.Text.Text)
		}
	}
	key := "output"
	if r.IsError {
		key = "error"
	}
	return part{FunctionResponse: &functionResp{ID: r.CallID, Name: name, Response: map[string]any{key: strings.Join(text, "\n")}}}, nil
}

// Project is the Gemini projection of a canonical tool schema (areas/llm.md,
// "Tool schemas sent to the model"): additionalProperties, title and examples
// are removed; const is a one-value enum; oneOf is anyOf; pattern and default
// are removed and restated in the description. An empty schema is nil.
func Project(schema json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(schema, &v); err != nil {
		return nil, err
	}
	return project(v), nil
}

func project(v any) any {
	switch t := v.(type) {
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = project(x)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		var notes []string
		for k, x := range t {
			switch k {
			case "additionalProperties", "title", "examples":
			case "const":
				out["enum"] = []any{x}
			case "oneOf":
				out["anyOf"] = project(x)
			case "pattern", "default":
				b, _ := json.Marshal(x)
				notes = append(notes, k+": "+string(b))
			case "properties":
				props := map[string]any{}
				if m, ok := x.(map[string]any); ok {
					for name, s := range m {
						props[name] = project(s)
					}
				}
				out[k] = props
			default:
				out[k] = project(x)
			}
		}
		if len(notes) > 0 {
			slices.Sort(notes)
			d, _ := out["description"].(string)
			if d != "" {
				d += " "
			}
			out["description"] = d + "(" + strings.Join(notes, "; ") + ")"
		}
		return out
	}
	return v
}

func failf(code vocab.Code, format string, args ...any) *vocab.Failure {
	f, err := vocab.NewFailure(code, fmt.Sprintf(format, args...))
	if err != nil {
		panic(err)
	}
	return f
}
