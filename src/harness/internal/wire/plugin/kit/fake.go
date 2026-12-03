package kit

import (
	"context"
	"encoding/json"
	"io"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// EchoSchema is the input schema of the fake plugin's echo tool.
const EchoSchema = `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`

// Plugin is a scriptable fake plugin: a conforming protocol v1 peer whose answers
// and misbehaviour a test chooses. The zero value with a Name and Version answers
// the handshake, lists the echo tool and echoes.
type Plugin struct {
	Name    plugin.ID
	Version string
	// Choose, when non-zero, is the version answered regardless of the offer.
	Choose int
	// Tools replaces the listed tools; nil lists echo.
	Tools []proto.Tool
	// Skills are the listed skills (skills.provide), their texts by name in
	// SkillText for skills/read.
	Skills    []proto.Skill
	SkillText map[string]string
	// Call answers tools/call; nil echoes the "text" argument.
	Call func(ctx context.Context, c *jsonrpc.Conn, p proto.ToolsCallParams) (proto.CallResult, error)
	// BeforeAnswer runs inside initialize, before the answer is sent.
	BeforeAnswer func(ctx context.Context, c *jsonrpc.Conn)
	// AfterInit runs once initialized arrives, on its own goroutine.
	AfterInit func(ctx context.Context, c *jsonrpc.Conn)
	// Init receives the initialize parameters.
	Init func(proto.InitializeParams)
	// Ping runs before ping is answered; an error answers it with that error.
	Ping func(ctx context.Context) error
	// ListTools and ListSkills, when set, answer tools/list and skills/list in
	// place of Tools and Skills, so a listing can change while serving.
	ListTools  func() []proto.Tool
	ListSkills func() []proto.Skill
	// Notified receives every host notification but initialized (events/notify,
	// events/gap), on the connection's reader: it must not wait on a call.
	Notified func(c *jsonrpc.Conn, method string, params json.RawMessage)
}

// Serve speaks the protocol on r and w until the connection ends.
func (p Plugin) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ready := make(chan struct{})
	var c *jsonrpc.Conn
	h := func(f func(ctx context.Context, raw json.RawMessage) (any, error)) jsonrpc.Handler {
		return func(ctx context.Context, raw json.RawMessage) (any, error) {
			<-ready
			return f(ctx, raw)
		}
	}
	tools := p.Tools
	if tools == nil {
		tools = []proto.Tool{{Name: "echo", Description: "Repeats text.", InputSchema: json.RawMessage(EchoSchema)}}
	}
	c = jsonrpc.Serve(ctx, r, w, jsonrpc.Options{
		Methods: map[string]jsonrpc.Handler{
			plugin.MethodInitialize: h(func(ctx context.Context, raw json.RawMessage) (any, error) {
				var in proto.InitializeParams
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, err
				}
				if p.Init != nil {
					p.Init(in)
				}
				if p.BeforeAnswer != nil {
					p.BeforeAnswer(ctx, c)
				}
				v := p.Choose
				if v == 0 {
					v, _ = proto.Choose(in.ProtocolVersions, proto.Versions)
				}
				return proto.InitializeResult{ProtocolVersion: v, Name: p.Name, Version: p.Version}, nil
			}),
			plugin.MethodPing: h(func(ctx context.Context, _ json.RawMessage) (any, error) {
				if p.Ping != nil {
					if err := p.Ping(ctx); err != nil {
						return nil, err
					}
				}
				return proto.Empty{}, nil
			}),
			plugin.MethodShutdown: h(func(context.Context, json.RawMessage) (any, error) { return proto.Empty{}, nil }),
			plugin.MethodToolsList: h(func(context.Context, json.RawMessage) (any, error) {
				if p.ListTools != nil {
					return proto.ToolsListResult{Tools: p.ListTools()}, nil
				}
				return proto.ToolsListResult{Tools: tools}, nil
			}),
			plugin.MethodToolsCall: h(func(ctx context.Context, raw json.RawMessage) (any, error) {
				var in proto.ToolsCallParams
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, err
				}
				listed := tools
				if p.ListTools != nil {
					listed = p.ListTools()
				}
				if !slices.ContainsFunc(listed, func(t proto.Tool) bool { return t.Name == in.Name }) {
					return nil, plugin.Errorf(plugin.ReasonToolError, "no tool "+in.Name)
				}
				if p.Call != nil {
					return p.Call(ctx, c, in)
				}
				var a struct{ Text string }
				_ = json.Unmarshal(in.Arguments, &a)
				return proto.CallResult{Content: []proto.Content{{Type: "text", Text: a.Text}}}, nil
			}),
			plugin.MethodSkillsList: h(func(context.Context, json.RawMessage) (any, error) {
				if p.ListSkills != nil {
					return proto.SkillsListResult{Skills: p.ListSkills()}, nil
				}
				return proto.SkillsListResult{Skills: append([]proto.Skill{}, p.Skills...)}, nil
			}),
			plugin.MethodSkillsRead: h(func(_ context.Context, raw json.RawMessage) (any, error) {
				var in proto.SkillsReadParams
				_ = json.Unmarshal(raw, &in)
				text, ok := p.SkillText[in.Name]
				if !ok {
					return nil, plugin.Errorf(plugin.ReasonToolError, "no skill "+in.Name)
				}
				return proto.SkillsReadResult{Name: in.Name, Text: text}, nil
			}),
		},
		OnNotify: func(method string, raw json.RawMessage) {
			if method == plugin.MethodInitialized {
				if p.AfterInit != nil {
					go func() { <-ready; p.AfterInit(ctx, c) }()
				}
				return
			}
			if p.Notified != nil {
				<-ready
				p.Notified(c, method, raw)
			}
		},
	})
	close(ready)
	<-c.Done()
	return nil
}

// Logf sends one log notification to the host.
func Logf(c *jsonrpc.Conn, level, msg string) error {
	return c.Notify(plugin.MethodLog, proto.LogParams{Level: level, Message: msg})
}
