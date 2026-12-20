package codexstandin

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// server is one app-server session: one thread, one turn.
type server struct {
	s         Script
	mu        sync.Mutex // guards w, rec and answers
	w         io.Writer
	rec       Record
	answers   map[string]chan json.RawMessage // the client's answers, by request id
	interrupt chan struct{}
	once      sync.Once
	turns     sync.WaitGroup
}

func newServer(s Script, w io.Writer) *server {
	return &server{s: s, w: w, answers: map[string]chan json.RawMessage{}, interrupt: make(chan struct{})}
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
		// The client's answer to one of the stand-in's requests.
		s.mu.Lock()
		ch := s.answers[string(m.ID)]
		delete(s.answers, string(m.ID))
		s.mu.Unlock()
		if ch != nil {
			ch <- m.Result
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

// turn plays the one turn: the stray requests, the approval, the permissions
// request, the usage, the answer, the stray notifications, the end.
func (s *server) turn() {
	defer s.turns.Done()
	if s.s.Stray && !s.strayRequests() {
		s.complete("interrupted")
		return
	}
	if s.s.Break == "unknown" {
		s.send(obj{"id": "unknown-1", "method": "item/future/request", "params": obj{"threadId": Thread, "turnId": Turn}})
	}
	if s.s.Command != "" {
		ch := s.request("approval-1", "item/commandExecution/requestApproval", obj{
			"threadId": Thread, "turnId": Turn, "itemId": "cmd-1", "command": s.s.Command, "cwd": s.rec.Cwd, "reason": "the task runs it"})
		if s.s.Break == "ask" {
			if !s.until(s.s.BreakAfter) {
				s.complete("interrupted")
				return
			}
			s.send(obj{"id": "unknown-1", "method": "item/future/request", "params": obj{"threadId": Thread, "turnId": Turn}})
		}
		res, ok := s.await(ch)
		if !ok {
			s.complete("interrupted")
			return
		}
		var d struct{ Decision string }
		_ = json.Unmarshal(res, &d)
		s.mu.Lock()
		s.rec.Decision = d.Decision
		if d.Decision == "accept" || d.Decision == "acceptForSession" {
			s.rec.Ran = append(s.rec.Ran, s.s.Command)
		}
		s.mu.Unlock()
		s.save()
	}
	if s.s.Permissions != "" {
		res, ok := s.await(s.request("permissions-1", "item/permissions/requestApproval", permissionsParams(Thread, Turn, s.rec.Cwd, s.s.Permissions)))
		if !ok {
			s.complete("interrupted")
			return
		}
		s.granted(res)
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
	if s.s.Stray {
		s.strayNotifications()
	}
	status := s.s.Status
	if status == "" {
		status = "completed"
	}
	s.complete(status)
}

// request sends one request of the stand-in's and returns where its answer
// arrives.
func (s *server) request(id, method string, params obj) chan json.RawMessage {
	key, _ := json.Marshal(id)
	ch := make(chan json.RawMessage, 1)
	s.mu.Lock()
	s.answers[string(key)] = ch
	s.mu.Unlock()
	s.send(obj{"id": id, "method": method, "params": params})
	return ch
}

// until waits for the file path to exist ("" exists at once) for at most
// BreakWait; false is the turn interrupted or the client gone first.
func (s *server) until(path string) bool {
	if path == "" {
		return true
	}
	limit := time.After(BreakWait)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-s.interrupt:
			return false
		case <-limit:
			return true
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// await is the answer on ch, or false once the turn is interrupted or the
// client is gone.
func (s *server) await(ch chan json.RawMessage) (json.RawMessage, bool) {
	select {
	case res := <-ch:
		return res, true
	case <-s.interrupt:
		return nil, false
	}
}

// permissionsParams is item/permissions/requestApproval's params in Codex
// 0.153.4's shape, asking to write path; thread or turn "" leaves it out.
func permissionsParams(thread, turn, cwd, path string) obj {
	p := obj{"itemId": "perm-1", "environmentId": nil, "startedAtMs": 0, "cwd": cwd, "reason": "the task writes there",
		"permissions": obj{"network": nil, "fileSystem": obj{"read": nil, "write": []string{path}}}}
	if thread != "" {
		p["threadId"] = thread
	}
	if turn != "" {
		p["turnId"] = turn
	}
	return p
}

// granted records the answer to the permissions request as Codex 0.153.4
// reads a PermissionsRequestApprovalResponse: permissions, a profile, and
// scope, turn or session, are required; anything else is Malformed.
func (s *server) granted(res json.RawMessage) {
	var r struct {
		Permissions *struct {
			FileSystem *struct {
				Write []string `json:"write"`
			} `json:"fileSystem"`
		} `json:"permissions"`
		Scope string `json:"scope"`
	}
	s.mu.Lock()
	if json.Unmarshal(res, &r) != nil || r.Permissions == nil || (r.Scope != "turn" && r.Scope != "session") {
		s.rec.Malformed = true
	} else {
		s.rec.Scope = r.Scope
		if r.Permissions.FileSystem != nil {
			s.rec.Granted = r.Permissions.FileSystem.Write
		}
	}
	s.mu.Unlock()
	s.save()
}

// strayRequests sends approval and permissions requests that are not this
// turn's (another thread, another turn, no thread or turn) and records each
// answer in Stray; false once the turn is interrupted.
func (s *server) strayRequests() bool {
	cmd := func(thread, turn string) obj {
		p := obj{"itemId": "stray", "command": "stray-command", "cwd": s.rec.Cwd}
		if thread != "" {
			p["threadId"] = thread
		}
		if turn != "" {
			p["turnId"] = turn
		}
		return p
	}
	var chans []chan json.RawMessage
	for i, p := range []obj{cmd(OtherThread, Turn), cmd(Thread, OtherTurn), cmd("", "")} {
		chans = append(chans, s.request("stray-"+strconv.Itoa(i), "item/commandExecution/requestApproval", p))
	}
	chans = append(chans, s.request("stray-permissions", "item/permissions/requestApproval", permissionsParams(Thread, OtherTurn, s.rec.Cwd, "stray")))
	for _, ch := range chans {
		res, ok := s.await(ch)
		if !ok {
			return false
		}
		s.mu.Lock()
		s.rec.Stray = append(s.rec.Stray, string(res))
		s.mu.Unlock()
	}
	s.save()
	return true
}

// strayNotifications sends, after the turn's answer, notifications that are
// not this turn's: each would replace the answer, add usage or fail the turn
// if it were taken for this turn's.
func (s *server) strayNotifications() {
	for _, ids := range []obj{{"threadId": OtherThread, "turnId": Turn}, {"threadId": Thread, "turnId": OtherTurn}, {}} {
		with := func(p obj) obj {
			for k, v := range ids {
				p[k] = v
			}
			return p
		}
		total := obj{"inputTokens": 1000, "cachedInputTokens": 0, "outputTokens": 1000, "totalTokens": 2000}
		s.send(obj{"method": "thread/tokenUsage/updated", "params": with(obj{"tokenUsage": obj{"total": total, "last": total}})})
		s.send(obj{"method": "item/completed", "params": with(obj{"item": obj{"type": "agentMessage", "id": "stray", "text": StrayAnswer, "phase": "final_answer"}})})
		t := obj{"status": "failed", "error": obj{"message": "stray", "codexErrorInfo": "unauthorized"}}
		p := obj{"turn": t}
		if id, ok := ids["turnId"]; ok {
			t["id"] = id
		}
		if id, ok := ids["threadId"]; ok {
			p["threadId"] = id
		}
		s.send(obj{"method": "turn/completed", "params": p})
	}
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
