//go:build scenario

package scenarios

import (
	"encoding/json"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// jobs2Log numbers raw (type, payload) pairs as a session's events from seq 0.
func jobs2Log(t *testing.T, raw ...any) []protocol.Event {
	t.Helper()
	var evs []protocol.Event
	for i := 0; i < len(raw); i += 2 {
		data, err := json.Marshal(raw[i+1])
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, protocol.Event{Seq: int64(len(evs)), Type: raw[i].(string), Data: data})
	}
	return evs
}

func jobs2User(id string) map[string]any {
	return map[string]any{"message": map[string]any{"id": id, "role": "user"}}
}

func jobs2Send(id string) map[string]any {
	return map[string]any{"list": "next-turn", "position": 0, "inserted": []map[string]any{{"id": id, "source": "schedule"}}}
}

func jobs2Claim(turn int) map[string]any {
	return map[string]any{"list": "next-turn", "position": 0, "removed": 1, "outcome": map[string]any{"kind": "claimed", "turn": turn}}
}

var jobs2Answer = map[string]any{"message": map[string]any{"id": "a", "role": "assistant"}}

// DH-E-JOBS-2's reply is the one of the turn that took the scheduled message:
// the creating turn's own answer, logged after the message arrived, is not it,
// nor is an answer of a turn that did not claim it.
func TestScheduledReplyIsTheTurnThatTookTheMessage(t *testing.T) {
	const id = "sch:1"
	unrelated := jobs2Log(t,
		"turn/start", map[string]any{"turn": 1},
		"user/message", jobs2User("in:1"),
		"agent/inbox/spliced", jobs2Send(id),
		"assistant/message", jobs2Answer,
		"turn/end", map[string]any{"turn": 1, "reason": map[string]any{"kind": "completed"}},
	)
	if turn, reply := scheduledReply(t, unrelated, id); reply >= 0 {
		t.Errorf("an assistant message of an unrelated turn counted as the reply (turn %d, seq %d)", turn, reply)
	}

	answered := append(unrelated, jobs2Log(t,
		"turn/start", map[string]any{"turn": 2},
		"agent/inbox/spliced", jobs2Claim(2),
		"user/message", jobs2User(id),
		"assistant/message", jobs2Answer,
		"turn/end", map[string]any{"turn": 2, "reason": map[string]any{"kind": "completed"}},
	)...)
	for i := range answered {
		answered[i].Seq = int64(i)
	}
	if turn, reply := scheduledReply(t, answered, id); turn != 2 || reply != 8 {
		t.Errorf("scheduledReply = turn %d, seq %d; want turn 2's answer at seq 8", turn, reply)
	}

	cut := answered[:len(answered)-2]
	cut = append(cut, jobs2Log(t,
		"turn/end", map[string]any{"turn": 2, "reason": map[string]any{"kind": "cancelled"}},
		"turn/start", map[string]any{"turn": 3},
		"assistant/message", jobs2Answer,
	)...)
	for i := range cut {
		cut[i].Seq = int64(i)
	}
	if turn, reply := scheduledReply(t, cut, id); reply >= 0 {
		t.Errorf("a later turn's answer counted as the reply to turn %d's message (seq %d)", turn, reply)
	}
}

// A layer selecting the keyless replay provider is refused; a signed-in one is
// not.
func TestJobs2LayerRefusesReplay(t *testing.T) {
	for layer, want := range map[string]string{
		"items:\n  - llm.replay\n":                     "llm.replay",
		"serve: [dsh, --replay, cassette.jsonl]\n":     "--replay",
		"items:\n  - llm.client\nroute: claude-code\n": "",
	} {
		if got := replayMark(layer); got != want {
			t.Errorf("replayMark(%q) = %q, want %q", layer, got, want)
		}
	}
}
