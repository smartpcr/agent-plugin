//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// xhooksEvents numbers "type payload" lines as a session's log.
func xhooksEvents(lines ...string) []protocol.Event {
	var out []protocol.Event
	for i, l := range lines {
		typ, data, _ := strings.Cut(l, " ")
		out = append(out, protocol.Event{Seq: int64(i), Type: typ, Data: json.RawMessage(data)})
	}
	return out
}

// A call is found by the arguments string the log stores.
func TestXhooksCallReadsTheLoggedArguments(t *testing.T) {
	evs := xhooksEvents(
		`tool/call {"call_id":"a","name":"bash","arguments":"{\"command\": \"echo one\"}"}`,
		`tool/result {"call_id":"a","is_error":false,"content":[{"kind":"text","text":{"text":"one"}}]}`,
		`tool/call {"call_id":"b","name":"bash","arguments":"{\"command\": \"echo two\"}"}`,
		`tool/result {"call_id":"b","is_error":true,"content":[{"kind":"text","text":{"text":"refused"}}]}`)
	args, _, failed := xhooksCall(t, evs, "two")
	if args != `{"command": "echo two"}` || !failed {
		t.Errorf("args %s, failed %v", args, failed)
	}
}

// Each Stop run needs its own denial and continuation, and the cap ends them.
func TestXhooksStopRuns(t *testing.T) {
	var good []string
	for i := range xhooksStops {
		good = append(good,
			fmt.Sprintf(`hook/invoked {"run":"s%d","point":"Stop"}`, i),
			fmt.Sprintf(`hook/result {"run":"s%d","decision":"deny","exitCode":2}`, i),
			`user/message {"message":"`+xhooksAgain+`"}`, `assistant/message {}`)
	}
	other := []string{`hook/invoked {"run":"p","point":"PreToolUse"}`, `hook/result {"run":"p","decision":"none","exitCode":0}`, `assistant/message {}`}
	for name, c := range map[string]struct {
		lines []string
		ok    bool
	}{
		"as specified":         {slices.Concat(other, good), true},
		"one too few":          {good[4:], false},
		"asked after the cap":  {slices.Concat(good, good[:2]), false},
		"a run without result": {slices.Concat(good[:1], good[2:]), false},
		"another run's result": {slices.Concat(good[:1], other[1:2], good[2:]), false},
		"allowed":              {slices.Concat(good[:9], []string{`hook/result {"run":"s2","decision":"none","exitCode":0}`}, good[10:]), false},
		"not continued":        {good[:11], false},
	} {
		if err := xhooksStopRuns(xhooksEvents(c.lines...)); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The hook's line must be in a user message of the request, beside the prompt.
func TestXhooksSent(t *testing.T) {
	user := func(role, text string) string {
		return fmt.Sprintf(`{"role":%q,"blocks":[{"text":{"text":%q}}]}`, role, text)
	}
	for name, c := range map[string]struct {
		request string
		ok      bool
	}{
		"both":           {`{"messages":[` + user("user", xhooksPrompt) + `,` + user("user", xhooksContext) + `]}`, true},
		"no hook line":   {`{"messages":[` + user("user", xhooksPrompt) + `]}`, false},
		"another's line": {`{"messages":[` + user("user", xhooksPrompt) + `,` + user("system", xhooksContext) + `]}`, false},
	} {
		if err := xhooksSent(c.request); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
