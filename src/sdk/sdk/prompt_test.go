package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// Prompt sends session/prompt with the text as one text block and returns the
// host's receipt without waiting for the run; an empty input is refused before
// anything is sent, and a host error names the method. A session's Close sends
// session/close, a subscription's Close ends it with ErrSubscriptionClosed, and a
// harness without a child has no pid and no error while its connection runs.
//
//dsh:test DH-T-SDK-16
func TestPromptAndCloseReachTheHost(t *testing.T) {
	var mu sync.Mutex
	got := map[string][]string{}
	record := func(method string, result any, err error) jsonrpc.Handler {
		return func(_ context.Context, raw json.RawMessage) (any, error) {
			mu.Lock()
			got[method] = append(got[method], string(raw))
			mu.Unlock()
			return result, err
		}
	}
	h, _, _ := pipeHost(t, Options{}, map[string]jsonrpc.Handler{
		"session/create": record("session/create", protocol.SessionCreateResult{SessionID: "s1"}, nil),
		"session/prompt": record("session/prompt", Receipt{MessageID: "m1"}, nil),
		"session/close":  record("session/close", protocol.LastSeqResult{LastSeq: 7}, nil),
	})
	if h.Pid() != 0 || h.Err() != nil {
		t.Fatalf("a pipe harness has pid %d and err %v; want 0 and nil", h.Pid(), h.Err())
	}
	s, err := h.Create(t.Context(), CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(t.Context(), Input{}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty prompt = %v, want refused", err)
	}
	r, err := s.Prompt(t.Context(), Input{Text: "hi", MessageID: "m1"})
	if err != nil || r.MessageID != "m1" {
		t.Fatalf("Prompt = %+v, %v", r, err)
	}
	sub := s.Events(1)
	sub.Close()
	if _, open := <-sub.C(); open || !errors.Is(sub.Err(), ErrSubscriptionClosed) {
		t.Errorf("a closed subscription is open %v with err %v; want ended with ErrSubscriptionClosed", open, sub.Err())
	}
	sub.Close() // a second Close keeps the first ending
	if !errors.Is(sub.Err(), ErrSubscriptionClosed) {
		t.Errorf("a second Close changed the ending to %v", sub.Err())
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	prompts, closes := got["session/prompt"], got["session/close"]
	mu.Unlock()
	if want := `{"sessionId":"s1","content":[{"type":"text","text":"hi"}],"messageId":"m1"}`; len(prompts) != 1 || prompts[0] != want {
		t.Errorf("session/prompt params %q, want one %s", prompts, want)
	}
	if want := `{"sessionId":"s1"}`; len(closes) != 1 || closes[0] != want {
		t.Errorf("session/close params %q, want one %s", closes, want)
	}

	failing, _, _ := pipeHost(t, Options{}, map[string]jsonrpc.Handler{
		"session/prompt": record("failing/prompt", nil, errors.New("refused")),
	})
	fs := &Session{h: failing, ID: "s2"}
	if _, err := fs.Prompt(t.Context(), Input{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "session/prompt") {
		t.Errorf("a refused prompt = %v, want an error naming session/prompt", err)
	}
}
