package scenariodriver

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// human6-log folds the asking call's pending result, the turn going on after it,
// a late answer that starts its own turn (and an ordinary prompt that names no
// call), and each settlement's client, "" for one with no invocation.
func TestHuman6LogFoldsAPendingQuestionAndItsLateAnswer(t *testing.T) {
	user := func(seq event.Seq, m agent.InboxMessage) event.Record {
		msg, err := m.Message()
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(event.UserMessagePayload{Message: msg})
		if err != nil {
			t.Fatal(err)
		}
		return event.Record{Seq: seq, Type: "user/message", Version: event.UserMessage.Version(), Payload: string(b)}
	}
	raw := func(seq event.Seq, typ, payload string) event.Record {
		return event.Record{Seq: seq, Type: typ, Version: 1, Payload: payload}
	}
	claude := `{"client":{"client":"claude-code"},"message":{"id":"m","role":"assistant","blocks":[]}}`
	recs := []event.Record{
		raw(1, "turn/start", `{"turn":1}`),
		user(2, agent.InboxMessage{ID: "u1", Source: "user", Text: "ask me"}),
		raw(3, "assistant/message", claude),
		raw(4, "tool/call", `{"call_id":"c1","name":"ask_user_question","arguments":"{}"}`),
		raw(5, "tool/result", `{"call_id":"c1","message":{"id":"r","role":"tool","blocks":[{"kind":"tool_result","tool_result":{"call_id":"c1","parts":[{"text":{"text":"{\"id\":\"q1\",\"status\":\"pending\"}"}}]}}]}}`),
		raw(6, "assistant/attempt", `{"request_as_of":5}`),
		raw(7, "turn/end", `{"turn":1,"reason":{"kind":"completed"}}`),
		raw(8, "turn/start", `{"turn":2}`),
		user(9, agent.InboxMessage{ID: "a1", Source: agent.SourceQuestion, By: "owner", Call: "c1", Text: "blue"}),
		raw(10, "assistant/message", claude),
	}
	got, err := human6Fold(recs)
	if err != nil {
		t.Fatal(err)
	}
	if got.Result.Status != "pending" || !got.ContinuedAfterResult {
		t.Fatalf("result %q continued %v, want pending and continued", got.Result.Status, got.ContinuedAfterResult)
	}
	if want := []Human6Answer{{Call: "c1", StartedTurn: "2"}}; !reflect.DeepEqual(got.Answers, want) {
		t.Fatalf("answers %+v, want %+v", got.Answers, want)
	}
	if want := []string{"claude-code", "", "claude-code"}; !reflect.DeepEqual(got.Clients, want) {
		t.Fatalf("clients %q, want %q", got.Clients, want)
	}
	if _, err := human6Fold([]event.Record{raw(3, "tool/call", `{"call_id":`)}); err == nil {
		t.Fatal("a malformed record folded, want an error naming its seq")
	}
}
