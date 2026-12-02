package stubmcp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
)

func dial(t *testing.T, spec conn.Spec) *conn.Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := conn.Dial(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		s.Close(cctx)
	})
	return s
}

func TestPipeLargeToolSet(t *testing.T) {
	s := dial(t, Pipe(t, Options{Tools: 300}))
	ctx := context.Background()
	tools, err := s.ListTools(ctx)
	if err != nil || len(tools) != 301 {
		t.Fatalf("ListTools = %d tools, %v; want 301", len(tools), err)
	}
	if res, err := s.CallTool(ctx, "tool_299", nil); err != nil || res.Blocks[0].Text != "tool_299" {
		t.Fatalf("tool_299 = %+v, %v", res, err)
	}
	if s.Server().Instructions != Instructions {
		t.Fatalf("instructions = %q", s.Server().Instructions)
	}
	if msgs, err := s.GetPrompt(ctx, "greet", map[string]string{"who": "Ada"}); err != nil || msgs[0].Block.Text != "Hello, Ada." {
		t.Fatalf("greet = %+v, %v", msgs, err)
	}
}

func TestHTTPEchoAndInProcessCrash(t *testing.T) {
	s := dial(t, HTTP(t, Options{}))
	res, err := s.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"over http"}`))
	if err != nil || res.Blocks[0].Text != "over http" {
		t.Fatalf("echo = %+v, %v", res, err)
	}

	crashed := make(chan struct{}, 1)
	p := dial(t, Pipe(t, Options{CrashFrom: 2, Crash: func() { crashed <- struct{}{} }}))
	if _, err := p.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"1"}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := p.CallTool(ctx, "echo", json.RawMessage(`{"text":"2"}`)); err == nil {
		t.Fatal("crashing call answered")
	}
	select {
	case <-crashed:
	default:
		t.Fatal("Crash not called on the second call")
	}
}
