package proto_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

var manifest = &plugin.Manifest{Name: "hello", Version: "1.0.0"}

// start runs fake on pipes and starts a host session on the other ends.
func start(t *testing.T, fake kit.Plugin, cfg proto.Config) (*proto.Session, *testkit.Buffer, error) {
	t.Helper()
	hostR, pluginW := io.Pipe()
	pluginR, hostW := io.Pipe()
	t.Cleanup(func() { hostR.Close(); pluginW.Close(); pluginR.Close(); hostW.Close() })
	if fake.Name == "" {
		fake.Name, fake.Version = manifest.Name, manifest.Version
	}
	go fake.Serve(context.Background(), pluginR, pluginW)
	logs := &testkit.Buffer{}
	cfg.Manifest, cfg.Log = manifest, slog.New(slog.NewTextHandler(logs, nil))
	cfg.StartupTimeout = 5 * time.Second
	s, err := proto.Start(context.Background(), hostR, hostW, cfg)
	if s != nil {
		t.Cleanup(s.Close)
	}
	return s, logs, err
}

func reason(err error) string {
	var j *jsonrpc.Error
	if errors.As(err, &j) {
		return j.Reason
	}
	var p *plugin.Error
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func TestHandshakeThenReadyWithTheFirstListing(t *testing.T) {
	var got proto.InitializeParams
	grants := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	s, _, err := start(t, kit.Plugin{Init: func(p proto.InitializeParams) { got = p }}, proto.Config{Grants: grants, Trust: proto.TrustInstalled})
	if err != nil {
		t.Fatal(err)
	}
	if s.Version() != 1 || len(s.Tools()) != 1 || s.Tools()[0].Name != "echo" {
		t.Fatalf("version %d, tools %+v", s.Version(), s.Tools())
	}
	if got.Plugin != "hello" || len(got.Grants) != 1 || got.Limits.MaxLineBytes != proto.DefaultMaxLineBytes {
		t.Fatalf("initialize carried %+v", got)
	}
	var res proto.CallResult
	if err := s.Call(context.Background(), plugin.MethodToolsCall, proto.ToolsCallParams{CallID: "c1", Name: "echo", Arguments: json.RawMessage(`{"text":"hi"}`)}, &res); err != nil || res.Content[0].Text != "hi" {
		t.Fatalf("echo = %+v, %v", res, err)
	}
	if err := s.Notify(plugin.MethodEventsNotify, proto.EventParams{}); reason(err) != plugin.ReasonCapabilityDenied {
		t.Fatalf("events/notify without the grant: %v", err)
	}
	if err := s.Call(context.Background(), plugin.MethodSubscribe, nil, nil); reason(err) != plugin.ReasonUnknownMethod {
		t.Fatalf("host sending a plugin method: %v", err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHandshakeRefusesAWrongAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		fake kit.Plugin
		want string
	}{
		"version not offered": {kit.Plugin{Choose: 2}, plugin.ReasonVersionUnsupported},
		"other version":       {kit.Plugin{Name: "hello", Version: "2.0.0"}, plugin.ReasonIdentityMismatch},
		"other name":          {kit.Plugin{Name: "other", Version: "1.0.0"}, plugin.ReasonIdentityMismatch},
	} {
		if _, _, err := start(t, c.fake, proto.Config{}); reason(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
}

func TestRequestBeforeTheAnswerIsNotInitialized(t *testing.T) {
	early := make(chan error, 1)
	fake := kit.Plugin{BeforeAnswer: func(ctx context.Context, c *jsonrpc.Conn) {
		early <- c.Call(ctx, plugin.MethodDescribe, proto.Empty{}, nil)
	}}
	s, _, err := start(t, fake, proto.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-early; reason(err) != plugin.ReasonNotInitialized {
		t.Fatalf("early describe: %v", err)
	}
	if s.Denials() != 1 {
		t.Fatalf("denials = %d", s.Denials())
	}
}

func TestGateRefusesAndLogsOverPipes(t *testing.T) {
	results := make(chan error, 4)
	fake := kit.Plugin{
		AfterInit: func(ctx context.Context, c *jsonrpc.Conn) {
			results <- c.Call(ctx, plugin.MethodSubscribe, proto.SubscribeParams{Types: []string{"message"}}, nil)
			results <- c.Call(ctx, plugin.MethodCallTool, proto.CallToolParams{Name: "read_file"}, nil)
			results <- c.Call(ctx, "host/runProgram", proto.Empty{}, nil)
		},
		Call: func(ctx context.Context, c *jsonrpc.Conn, p proto.ToolsCallParams) (proto.CallResult, error) {
			var r proto.CallResult
			err := c.Call(ctx, plugin.MethodCallTool, proto.CallToolParams{Name: "write_file"}, &r)
			results <- err
			err = c.Call(ctx, plugin.MethodCallTool, proto.CallToolParams{Name: "read_file"}, &r)
			return r, err
		},
	}
	nested := func(ctx context.Context, raw json.RawMessage) (any, error) {
		return proto.CallResult{Content: []proto.Content{{Type: "text", Text: "nested ok"}}}, nil
	}
	s, logs, err := start(t, fake, proto.Config{
		Grants:   []plugin.Capability{{Name: plugin.CapToolsOffer}, {Name: plugin.CapToolsCall, Parameters: &plugin.Parameters{Tools: []string{"read_file"}}}},
		Handlers: map[string]jsonrpc.Handler{plugin.MethodCallTool: nested},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{plugin.ReasonCapabilityDenied, plugin.ReasonNoCallContext, jsonrpc.ReasonMethodNotFound} {
		if err := <-results; reason(err) != want {
			t.Fatalf("got %v, want %s", err, want)
		}
	}
	var res proto.CallResult
	if err := s.Call(context.Background(), plugin.MethodToolsCall, proto.ToolsCallParams{Name: "echo"}, &res); err != nil || res.Content[0].Text != "nested ok" {
		t.Fatalf("nested read_file = %+v, %v", res, err)
	}
	if err := <-results; reason(err) != plugin.ReasonCapabilityDenied {
		t.Fatalf("nested write_file: %v", err)
	}
	out := logs.String()
	for _, want := range []string{"plugin message refused", "method=host/subscribe", "capability-not-granted", "parameter-not-granted"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	if s.Denials() != 2 {
		t.Fatalf("denials = %d, want 2 (the gate's two refusals)", s.Denials())
	}
}

func TestCancelAndBoundedPending(t *testing.T) {
	cancelled := make(chan struct{})
	release := make(chan struct{})
	arrived := make(chan struct{}, 1)
	fake := kit.Plugin{Call: func(ctx context.Context, _ *jsonrpc.Conn, p proto.ToolsCallParams) (proto.CallResult, error) {
		if p.CallID == "cancel-me" {
			<-ctx.Done()
			close(cancelled)
			return proto.CallResult{}, ctx.Err()
		}
		arrived <- struct{}{}
		<-release
		return proto.CallResult{Content: []proto.Content{}}, nil
	}}
	s, _, err := start(t, fake, proto.Config{Grants: []plugin.Capability{{Name: plugin.CapToolsOffer}}, Limits: proto.HostLimits{MaxPending: 1}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if err := s.Call(ctx, plugin.MethodToolsCall, proto.ToolsCallParams{CallID: "cancel-me", Name: "echo"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call: %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the plugin never saw $/cancel")
	}

	held := make(chan error, 1)
	go func() {
		held <- s.Call(context.Background(), plugin.MethodToolsCall, proto.ToolsCallParams{CallID: "hold", Name: "echo"}, nil)
	}()
	<-arrived
	if err := s.Call(context.Background(), plugin.MethodToolsCall, proto.ToolsCallParams{CallID: "over", Name: "echo"}, nil); reason(err) != jsonrpc.ReasonTooManyPending {
		t.Fatalf("call over maxPending: %v", err)
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
}
