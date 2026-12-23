package sdkchild_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

const hostEnv = "SDKCHILD_FAKE_HOST"

// TestMain serves a fake dsh SDK host when re-executed with hostEnv: it keeps
// each session as a file in its --home, asks its client one approval per
// prompt and answers "<created|resumed>:<prompt>:<approval outcome>".
func TestMain(m *testing.M) {
	if os.Getenv(hostEnv) == "" {
		os.Exit(m.Run())
	}
	home := os.Args[slices.Index(os.Args, "--home")+1]
	ready := make(chan struct{})
	var conn *jsonrpc.Conn
	mode := map[string]string{}
	call := func(f func(ctx context.Context, raw json.RawMessage) (any, error)) jsonrpc.Handler {
		return func(ctx context.Context, raw json.RawMessage) (any, error) { <-ready; return f(ctx, raw) }
	}
	open := func(raw json.RawMessage, fresh bool) (any, error) {
		var p protocol.SessionCreateParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		f := filepath.Join(home, p.SessionID)
		_, err := os.Stat(f)
		switch {
		case fresh && err == nil:
			return nil, errors.New("the session exists")
		case !fresh && err != nil:
			return nil, errors.New("no such session")
		case fresh:
			if err := os.WriteFile(f, nil, 0o600); err != nil {
				return nil, err
			}
			mode[p.SessionID] = "created"
		default:
			mode[p.SessionID] = "resumed"
		}
		return protocol.SessionCreateResult{SessionID: p.SessionID}, nil
	}
	conn = jsonrpc.Serve(context.Background(), os.Stdin, os.Stdout, jsonrpc.Options{Methods: map[string]jsonrpc.Handler{
		protocol.InitializeMethod: call(func(context.Context, json.RawMessage) (any, error) {
			return protocol.InitializeResult{ProtocolVersion: protocol.Version}, nil
		}),
		"session/create": call(func(_ context.Context, raw json.RawMessage) (any, error) { return open(raw, true) }),
		"session/resume": call(func(_ context.Context, raw json.RawMessage) (any, error) { return open(raw, false) }),
		"session/cancel": call(func(context.Context, json.RawMessage) (any, error) { return struct{}{}, nil }),
		"session/prompt": call(func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p protocol.SessionPromptParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			var a protocol.ApprovalResult
			if err := conn.Call(ctx, "approval/request", protocol.ApprovalRequest{SessionID: p.SessionID, ToolName: "edit", CallID: "c1", Origin: "model"}, &a); err != nil {
				return nil, err
			}
			final := mode[p.SessionID] + ":" + p.Content[0].Text + ":" + a.Outcome
			// A prompt "finish:<reason>" ends its run with that reason.
			reason, ok := strings.CutPrefix(p.Content[0].Text, "finish:")
			if !ok {
				reason = "stop"
			}
			err := conn.Notify("session.run.completed", protocol.RunCompletedNotification{Scope: protocol.Scope{SessionID: p.SessionID},
				Run: protocol.RunRef{Kind: "prompt", MessageID: p.MessageID}, FinishReason: reason, FinalResponse: final})
			return protocol.SessionPromptResult{MessageID: p.MessageID}, err
		}),
	}, MaxInFlight: 1})
	close(ready)
	<-conn.Done()
	os.Exit(0)
}

// DH-D-SUBAGENT-7, the dsh-sdk provider: a child's session is created under
// the child's id in the configured home, a later run of the same child resumes
// it there (U-K1-4), a resume of a child that home never held fails, and each
// approval of the child is forwarded once through Ask.
func TestSDKChildResumesItsSessionInTheSameHome(t *testing.T) {
	home := t.TempDir()
	r, err := sdkchild.New(sdkchild.Options{
		Config:   sdkchild.Config{Home: sdkchild.HomeSame, Env: []string{hostEnv + "=1"}, StopGrace: time.Second},
		HostHome: home,
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return subprocesstest.Launch, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := r.Capabilities(); !c.Continuable || !c.CanAsk || r.Provider() != "dsh-sdk" {
		t.Fatalf("capabilities %+v of %s", c, r.Provider())
	}
	var asked atomic.Int32
	ask := func(_ context.Context, q subagent.Question) (human.Answer, error) {
		asked.Add(1)
		if q.Kind != human.KindApproval || q.Call != "c1" {
			t.Errorf("asked %+v", q)
		}
		return human.Answer{Outcome: human.OutcomeAllowedOnce}, nil
	}
	run := func(child string, resume bool, prompt ...string) subagent.Result {
		t.Helper()
		x, err := r.Start(t.Context(), subagent.RunRequest{Run: "run_1", Child: session.ID(child), Cwd: t.TempDir(),
			Prompt: append(prompt, "work")[0], Resume: resume, Ask: ask})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-x.Done():
		case <-time.After(30 * time.Second):
			t.Fatal("the child did not end")
		}
		return x.Result()
	}
	if got := run("k1", false); got.Stop != subagent.StopCompleted || got.Output != "created:work:allowed-once" {
		t.Fatalf("first run %+v", got)
	}
	if got := run("k1", true); got.Stop != subagent.StopCompleted || got.Output != "resumed:work:allowed-once" {
		t.Fatalf("resumed run %+v", got)
	}
	if got := run("k2", true); got.Stop != subagent.StopError || got.Diagnostic != "the external child broke its protocol" {
		t.Fatalf("resume of an unknown child %+v", got)
	}
	if n := asked.Load(); n != 2 {
		t.Fatalf("asked %d times, want once per run", n)
	}
	// A run the child ends without success settles so, with no output.
	for _, tc := range []struct {
		reason string
		stop   subagent.StopReason
		diag   string
	}{
		{"error", subagent.StopError, "the dsh child's run ended error"},
		{"blocked", subagent.StopError, "the dsh child's run ended blocked"},
		{"budget", subagent.StopError, "the dsh child's run ended budget"},
		{"aborted", subagent.StopAborted, "stopped: the dsh child's run ended aborted"},
		{"discarded", subagent.StopAborted, "stopped: the dsh child's run ended discarded"},
		{"no such reason", subagent.StopError, "the dsh child's run ended unknown"},
		{"completed", subagent.StopCompleted, ""},
	} {
		got := run("k1", true, "finish:"+tc.reason)
		want := ""
		if tc.stop == subagent.StopCompleted {
			want = "resumed:finish:completed:allowed-once"
		}
		if got.Stop != tc.stop || got.Diagnostic != tc.diag || got.Output != want {
			t.Errorf("a run ending %s settled %+v", tc.reason, got)
		}
	}
	if _, err := sdkchild.New(sdkchild.Options{Config: sdkchild.Config{Home: "rel"}, Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
		return subprocesstest.Launch, nil
	}}); err == nil {
		t.Fatal("a relative home was accepted")
	}
}
