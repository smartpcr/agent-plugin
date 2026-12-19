package codexstandin

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
)

// server is one app-server session: one thread, one turn.
type server struct {
	s         Script
	mu        sync.Mutex // guards w and rec
	w         io.Writer
	rec       Record
	approval  chan json.RawMessage
	interrupt chan struct{}
	once      sync.Once
	turns     sync.WaitGroup
}

func newServer(s Script, w io.Writer) *server {
	return &server{s: s, w: w, approval: make(chan json.RawMessage, 1), interrupt: make(chan struct{})}
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

type obj = map[string]any

func (s *server) handle(line []byte) {
	var m message
	if json.Unmarshal(line, &m) != nil {
		return
	}
	if m.Method == "" {
		// The client's answer to the stand-in's one request.
		select {
		case s.approval <- m.Result:
		default:
		}
		return
	}
	s.mu.Lock()
	s.rec.Methods = append(s.rec.Methods, m.Method)
	s.mu.Unlock()
	switch m.Method {
	case "initialized":
	case "initialize":
		if s.s.Break == "initialize" {
			s.raw([]byte("{not json\n"))
			break
		}
		s.send(obj{"id": m.ID, "result": obj{"userAgent": "codex-standin"}})
	case "thread/start":
		s.mu.Lock()
		s.rec.ThreadStart = m.Params
		s.mu.Unlock()
		s.send(obj{"id": m.ID, "result": obj{"thread": obj{"id": Thread, "ephemeral": !s.s.NotEphemeral}}})
	case "turn/start":
		var p struct {
			Input []struct{ Text string } `json:"input"`
		}
		_ = json.Unmarshal(m.Params, &p)
		s.mu.Lock()
		for _, in := range p.Input {
			s.rec.Prompt += in.Text
		}
		s.mu.Unlock()
		// turn/started before the reply that names the turn, as Codex may.
		s.notify("turn/started", obj{"turn": obj{"id": Turn, "status": "inProgress"}})
		s.send(obj{"id": m.ID, "result": obj{"turn": obj{"id": Turn, "status": "inProgress"}}})
		s.turns.Add(1)
		go s.turn()
	case "turn/interrupt":
		s.mu.Lock()
		s.rec.Interrupted = true
		s.mu.Unlock()
		s.send(obj{"id": m.ID, "result": obj{}})
		s.once.Do(func() { close(s.interrupt) })
	default:
		s.send(obj{"id": m.ID, "error": obj{"code": -32601, "message": "method not found"}})
	}
	s.save()
}

// turn plays the one turn: the approval, the usage, the answer, the end.
func (s *server) turn() {
	defer s.turns.Done()
	if s.s.Command != "" {
		s.send(obj{"id": "approval-1", "method": "item/commandExecution/requestApproval", "params": obj{
			"threadId": Thread, "turnId": Turn, "itemId": "cmd-1", "command": s.s.Command, "cwd": s.rec.Cwd, "reason": "the task runs it"}})
		if s.s.Break == "ask" {
			s.send(obj{"id": "unknown-1", "method": "item/future/request", "params": obj{"threadId": Thread, "turnId": Turn}})
		}
		select {
		case res := <-s.approval:
			var d struct{ Decision string }
			_ = json.Unmarshal(res, &d)
			s.mu.Lock()
			s.rec.Decision = d.Decision
			if d.Decision == "accept" || d.Decision == "acceptForSession" {
				s.rec.Ran = append(s.rec.Ran, s.s.Command)
			}
			s.mu.Unlock()
			s.save()
		case <-s.interrupt:
			s.complete("interrupted")
			return
		}
	}
	if s.s.Sleep {
		<-s.interrupt
		s.complete("interrupted")
		return
	}
	if u := s.s.Usage; u != nil {
		total := obj{"inputTokens": u.Input, "cachedInputTokens": u.Cached, "outputTokens": u.Output, "totalTokens": u.Input + u.Output}
		s.notify("thread/tokenUsage/updated", obj{"tokenUsage": obj{"total": total, "last": total}})
	}
	answer := s.s.Answer
	if answer == "" {
		answer = "ok"
	}
	item := obj{"type": "agentMessage", "id": "msg-1", "text": answer}
	switch s.s.Phase {
	case "":
		item["phase"] = "final_answer"
	case "none":
	default:
		item["phase"] = s.s.Phase
	}
	s.notify("item/completed", obj{"item": item})
	status := s.s.Status
	if status == "" {
		status = "completed"
	}
	s.complete(status)
}

func (s *server) complete(status string) {
	turn := obj{"id": Turn, "status": status}
	if status == "failed" && s.s.ErrorInfo != "" {
		var info any = s.s.ErrorInfo
		if strings.HasPrefix(s.s.ErrorInfo, "{") {
			info = json.RawMessage(s.s.ErrorInfo)
		}
		turn["error"] = obj{"message": "the turn failed: " + PlantedSecret, "codexErrorInfo": info}
	}
	s.notify("turn/completed", obj{"turn": turn})
}

// endInput ends a turn still waiting: the client is gone.
func (s *server) endInput() { s.once.Do(func() { close(s.interrupt) }) }

func (s *server) notify(method string, params obj) {
	params["threadId"] = Thread
	params["turnId"] = Turn
	s.send(obj{"method": method, "params": params})
}

func (s *server) send(m obj) {
	m["jsonrpc"] = "2.0"
	b, _ := json.Marshal(m)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.w.Write(append(b, '\n'))
}

func (s *server) raw(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.w.Write(b)
}

func (s *server) save() {
	if s.s.Record == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.rec)
	_ = os.WriteFile(s.s.Record, b, 0o600)
}
