package scenariodriver

// The DH-E-HUMAN-6 log contract with no build tag, so its test runs on any
// build: what human6-log prints (testkit/scenarios
// human_question_scenario_test.go human6Log) and how it folds a session's log.

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Human6AskTool is the model's question tool (human/question/tool Name).
const Human6AskTool = "ask_user_question"

// Human6Answer is one user message that names a call: the call, and the turn it
// started ("" when it joined a turn already running).
type Human6Answer struct {
	Call        string `json:"call"`
	StartedTurn string `json:"startedTurn"`
}

// Human6Log is what human6-log prints: the status of the first ask_user_question
// call's result, whether a model settlement followed that result, the late
// answers in log order, and the client each model settlement (assistant/message
// and assistant/attempt) records invoking, "" for one that records none.
type Human6Log struct {
	Result struct {
		Status string `json:"status"`
	} `json:"result"`
	ContinuedAfterResult bool           `json:"continuedAfterResult"`
	Answers              []Human6Answer `json:"answers"`
	Clients              []string       `json:"clients"`
}

// human6Fold is Human6ReadLog over records already read.
func human6Fold(recs []event.Record) (Human6Log, error) {
	l := Human6Log{Answers: []Human6Answer{}, Clients: []string{}}
	var ask string
	resultSeen := false
	openTurn, fresh := 0, false
	for _, r := range recs {
		switch r.Type {
		case "turn/start":
			var p struct {
				Turn int `json:"turn"`
			}
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				return Human6Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			openTurn, fresh = p.Turn, true
		case "tool/call":
			var p struct {
				CallID string `json:"call_id"`
				Name   string `json:"name"`
			}
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				return Human6Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			if ask == "" && p.Name == Human6AskTool {
				ask = p.CallID
			}
		case "tool/result":
			var p struct {
				CallID  string `json:"call_id"`
				Message struct {
					Blocks []struct {
						ToolResult *struct {
							Parts []struct {
								Text *struct {
									Text string `json:"text"`
								} `json:"text"`
							} `json:"parts"`
						} `json:"tool_result"`
					} `json:"blocks"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				return Human6Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			if ask == "" || p.CallID != ask || resultSeen {
				continue
			}
			resultSeen = true
			for _, b := range p.Message.Blocks {
				if b.ToolResult == nil {
					continue
				}
				for _, part := range b.ToolResult.Parts {
					var out struct {
						Status string `json:"status"`
					}
					if part.Text != nil && json.Unmarshal([]byte(part.Text.Text), &out) == nil && out.Status != "" {
						l.Result.Status = out.Status
					}
				}
			}
		case "user/message":
			m, err := event.UserMessage.Decode(r)
			if err != nil {
				return Human6Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			started := fresh
			fresh = false
			src, ok := m.Message.Source()
			if !ok || src.Kind != agent.SourceQuestion {
				continue
			}
			var d struct {
				Call string `json:"call"`
			}
			if len(src.Data) > 0 {
				if err := json.Unmarshal(src.Data, &d); err != nil {
					return Human6Log{}, fmt.Errorf("seq %d %s source: %w", r.Seq, r.Type, err)
				}
			}
			if d.Call == "" {
				continue
			}
			a := Human6Answer{Call: d.Call}
			if started {
				a.StartedTurn = strconv.Itoa(openTurn)
			}
			l.Answers = append(l.Answers, a)
		case "assistant/message", "assistant/attempt":
			fresh = false
			if resultSeen {
				l.ContinuedAfterResult = true
			}
			var p struct {
				Client *struct {
					Client string `json:"client"`
				} `json:"client"`
			}
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				return Human6Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			c := ""
			if p.Client != nil {
				c = p.Client.Client
			}
			l.Clients = append(l.Clients, c)
		}
	}
	return l, nil
}
