package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

type obj = map[string]any

var jsonUnmarshal = json.Unmarshal

// maxLine bounds one line from Codex.
const maxLine = 8 << 20

// message is one app-server line. Codex omits JSON-RPC's "jsonrpc" member,
// so the harness's codec, which requires it, is used for framing only.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// client is the driver's end of one app-server: its calls and the one turn's
// state, which only the reader changes.
type client struct {
	c   external.Conn
	r   *Runner
	req subagent.RunRequest

	wmu  sync.Mutex
	mu   sync.Mutex
	next int64
	wait map[string]chan message
	gone chan struct{} // closed when Codex's output ends
	err  error         // the turn's failure, under mu

	thread, turn string
	early        []message
	answer       [3]string // by rank: final_answer, partial_answer, no phase
	status       string
	failure      failure       // the failed turn's category
	refused      bool          // a request of Codex was refused, under mu
	ended        chan struct{} // closed at turn/completed or a failure
	endOnce      sync.Once
	asks         sync.WaitGroup
	closed       bool // no new question is taken, under mu
	// ctx is the client's: it ends with the turn, so a failure releases the
	// calls and the questions still waiting.
	ctx    context.Context
	cancel context.CancelCauseFunc
}

// errTurnEnded ends the client's context once the turn has ended.
var errTurnEnded = errors.New("codex: the turn ended")

// drive runs the handshake, the thread and the one turn; the answer is the
// best-ranked agent message of the turn.
func (r *Runner) drive(req subagent.RunRequest) external.Drive {
	return func(ctx context.Context, c external.Conn) (string, error) {
		cl := &client{c: c, r: r, req: req, wait: map[string]chan message{}, gone: make(chan struct{}), ended: make(chan struct{})}
		cl.ctx, cl.cancel = context.WithCancelCause(ctx)
		go cl.read()
		// The questions still open are cancelled before they are waited for,
		// and no new one is taken.
		defer func() {
			cl.finish(errTurnEnded)
			cl.mu.Lock()
			cl.closed = true
			cl.mu.Unlock()
			cl.asks.Wait()
		}()
		ctx = cl.ctx
		if _, err := cl.call(ctx, "initialize", obj{"clientInfo": obj{"name": "dsh", "title": "dsh", "version": "1"}}); err != nil {
			return "", fmt.Errorf("%w: initialize: %w", external.ErrProtocol, err)
		}
		if err := cl.send(obj{"method": "initialized"}); err != nil {
			return "", fmt.Errorf("%w: initialized: %w", external.ErrProtocol, err)
		}
		raw, err := cl.call(ctx, "thread/start", r.threadStart(req))
		if err != nil {
			return "", fmt.Errorf("%w: thread/start: %w", external.ErrProtocol, err)
		}
		var ts struct {
			Thread struct {
				ID        string `json:"id"`
				Ephemeral bool   `json:"ephemeral"`
			} `json:"thread"`
		}
		if json.Unmarshal(raw, &ts) != nil || ts.Thread.ID == "" || !ts.Thread.Ephemeral {
			return "", fmt.Errorf("%w: thread/start returned no unsaved thread", external.ErrProtocol)
		}
		cl.mu.Lock()
		cl.thread = ts.Thread.ID
		cl.mu.Unlock()
		// The run is its owner's only now: handshaken, with an unsaved thread
		// (DH-LIB-CODEX-R1); a failure before is Start's.
		c.Ready()
		raw, err = cl.call(ctx, "turn/start", obj{"threadId": ts.Thread.ID, "input": []obj{{"type": "text", "text": req.Prompt}}})
		if err != nil {
			return "", fmt.Errorf("%w: turn/start: %w", external.ErrProtocol, err)
		}
		var tr struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(raw, &tr) != nil || tr.Turn.ID == "" {
			return "", fmt.Errorf("%w: turn/start named no turn", external.ErrProtocol)
		}
		// The interrupt is sent and not waited for (DH-LIB-CODEX-R8), and only
		// to a turn still running.
		c.OnStop(func(context.Context) error {
			cl.mu.Lock()
			completed := cl.status != ""
			cl.mu.Unlock()
			if completed {
				return nil
			}
			return cl.send(obj{"id": "interrupt", "method": "turn/interrupt", "params": obj{"threadId": ts.Thread.ID, "turnId": tr.Turn.ID}})
		})
		cl.mu.Lock()
		cl.turn = tr.Turn.ID
		early := cl.early
		cl.early = nil
		for _, m := range early {
			cl.apply(m)
		}
		cl.mu.Unlock()
		<-ctx.Done()
		select {
		case <-cl.ended:
			return cl.result()
		default:
			return "", context.Cause(ctx)
		}
	}
}

// DeniedLine is the one fixed line added to the result when Codex asked for
// something the mode or the person refused (DH-LIB-CODEX-R7, DH-T-CODEX-4).
const DeniedLine = "[codex: the permission mode declined some requests]"

// result is the ended turn's answer or failure (DH-LIB-CODEX-R4, -R6, -R7):
// the chosen answer, or a failure line of fixed words, the category and an
// HTTP status; never Codex's own message.
func (cl *client) result() (string, error) {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if cl.err != nil {
		return "", cl.err
	}
	line := ""
	if cl.refused {
		line = "\n\n" + DeniedLine
	}
	switch cl.status {
	case "completed":
		if a := cl.best(); a != "" {
			return a + line, nil
		}
		return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "codex: the turn completed with no answer (invalid-result)" + line}
	case "failed":
		f := cl.failure
		if f.overflow {
			return "", &external.Ended{Stop: subagent.StopMaxTokens, Diagnostic: "codex: the context window was exceeded (max-tokens)" + line, Output: cl.best()}
		}
		cat := f.category
		if f.status != 0 {
			cat += ", HTTP " + strconv.Itoa(f.status)
		}
		return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "codex: the turn failed (" + cat + ")" + line}
	case "interrupted":
		return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "codex: the turn was interrupted (product-error)" + line}
	}
	return "", fmt.Errorf("%w: unknown turn status", external.ErrProtocol)
}

// best is the highest-ranked answer seen, under mu.
func (cl *client) best() string {
	for _, a := range cl.answer {
		if a != "" {
			return a
		}
	}
	return ""
}

func (cl *client) end(err error) {
	cl.mu.Lock()
	if cl.err == nil && cl.status == "" {
		cl.err = err
	}
	cl.mu.Unlock()
	cl.finish(err)
}

// finish ends the turn and the client's context with cause.
func (cl *client) finish(cause error) {
	cl.endOnce.Do(func() { close(cl.ended) })
	cl.cancel(cause)
}

// read owns Codex's output: replies to the calls, its own requests and the
// turn's notifications, in arrival order.
func (cl *client) read() {
	defer close(cl.gone)
	defer cl.end(errors.New("codex: the process ended before the turn completed (process)"))
	rd := jsonrpc.NewReader(cl.c.Out, maxLine)
	for {
		line, err := rd.ReadLine()
		if len(line) > 0 {
			var m message
			if json.Unmarshal(line, &m) != nil {
				cl.end(fmt.Errorf("%w: a line is not one JSON object", external.ErrProtocol))
				continue
			}
			switch {
			case m.Method == "" && len(m.ID) > 0:
				cl.mu.Lock()
				ch := cl.wait[string(m.ID)]
				delete(cl.wait, string(m.ID))
				cl.mu.Unlock()
				if ch != nil {
					ch <- m
				}
			case m.Method != "" && len(m.ID) > 0:
				cl.mu.Lock()
				open := !cl.closed
				if open {
					cl.asks.Add(1)
				}
				cl.mu.Unlock()
				if open {
					go func() { defer cl.asks.Done(); cl.answerRequest(cl.ctx, m) }()
				}
			case m.Method != "":
				cl.mu.Lock()
				cl.apply(m)
				cl.mu.Unlock()
			}
		}
		if err != nil {
			return
		}
	}
}

// apply folds one notification into the turn, under mu. Another thread's or
// turn's notification is ignored; one that arrives before turn/start's reply
// names the turn is kept and replayed then.
func (cl *client) apply(m message) {
	var p struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		Turn     struct {
			ID, Status string
			Error      *turnError
		}
		Item       struct{ Type, Text, Phase string }
		TokenUsage struct {
			Total struct{ InputTokens, CachedInputTokens, OutputTokens int }
		}
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	if p.ThreadID != "" && p.ThreadID != cl.thread {
		return
	}
	id := p.TurnID
	if id == "" {
		id = p.Turn.ID
	}
	if cl.turn == "" {
		cl.early = append(cl.early, m)
		return
	}
	if id != "" && id != cl.turn {
		return
	}
	switch m.Method {
	case "thread/tokenUsage/updated":
		t := p.TokenUsage.Total
		cl.c.Usage(vocab.Usage{Input: t.InputTokens - t.CachedInputTokens, CacheRead: t.CachedInputTokens,
			Output: t.OutputTokens, Total: t.InputTokens + t.OutputTokens})
	case "item/completed":
		if p.Item.Type != "agentMessage" {
			return
		}
		switch p.Item.Phase {
		case "final_answer":
			cl.answer[0] = p.Item.Text
		case "partial_answer":
			cl.answer[1] = p.Item.Text
		case "":
			cl.answer[2] = p.Item.Text
		case "commentary":
		default:
			if cl.err == nil {
				cl.err = fmt.Errorf("%w: unknown message phase", external.ErrProtocol)
			}
			cl.finish(cl.err)
		}
	case "turn/completed":
		if cl.status == "" {
			cl.status = p.Turn.Status
			cl.failure = classify(p.Turn.Error)
		}
		cl.finish(errTurnEnded)
	}
}

// turnError is a failed turn's error.
type turnError struct {
	Message        string          `json:"message"`
	CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

// failure is a failed turn's category (DH-LIB-CODEX-R6), the HTTP status
// Codex reported with it, and whether the context window was exceeded.
type failure struct {
	category string
	status   int
	overflow bool
}

// categories maps Codex's codexErrorInfo names to the failure categories.
var categories = map[string]string{
	"contextWindowExceeded":          "limit",
	"usageLimitExceeded":             "limit",
	"unauthorized":                   "access-policy",
	"sandboxError":                   "access-policy",
	"serverOverloaded":               "service",
	"internalServerError":            "service",
	"responseTooManyFailedAttempts":  "service",
	"httpConnectionFailed":           "transport",
	"responseStreamConnectionFailed": "transport",
	"responseStreamDisconnected":     "transport",
	"badRequest":                     "product-error",
	"threadRollbackFailed":           "product-error",
	"other":                          "product-error",
}

// classify reads a failed turn's codexErrorInfo, a bare name or an object
// keyed by it whose value may carry httpStatusCode. A turn with no error is a
// product-error; a name not in the table is unknown. The message is never
// read: it is the vendor's text.
func classify(e *turnError) failure {
	if e == nil || len(e.CodexErrorInfo) == 0 || string(e.CodexErrorInfo) == "null" {
		return failure{category: "product-error"}
	}
	var name string
	var detail struct {
		HTTPStatusCode int `json:"httpStatusCode"`
	}
	if json.Unmarshal(e.CodexErrorInfo, &name) != nil {
		var keyed map[string]json.RawMessage
		if json.Unmarshal(e.CodexErrorInfo, &keyed) != nil || len(keyed) != 1 {
			return failure{category: "unknown"}
		}
		for k, v := range keyed {
			name = k
			_ = json.Unmarshal(v, &detail)
		}
	}
	cat, ok := categories[name]
	if !ok {
		return failure{category: "unknown"}
	}
	status := detail.HTTPStatusCode
	if status < 100 || status > 599 {
		status = 0
	}
	return failure{category: cat, status: status, overflow: name == "contextWindowExceeded"}
}

// call sends one request and waits for its reply.
func (cl *client) call(ctx context.Context, method string, params obj) (json.RawMessage, error) {
	cl.mu.Lock()
	cl.next++
	id := cl.next
	ch := make(chan message, 1)
	cl.wait[strconv.FormatInt(id, 10)] = ch
	cl.mu.Unlock()
	if err := cl.send(obj{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("codex answered error %d", m.Error.Code)
		}
		return m.Result, nil
	case <-cl.gone:
		return nil, errors.New("codex's output ended")
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (cl *client) send(m obj) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	cl.wmu.Lock()
	defer cl.wmu.Unlock()
	_, err = cl.c.In.Write(append(b, '\n'))
	return err
}

// answerRequest answers one of Codex's own requests from the closed table
// (DH-LIB-CODEX-R5); any other fails the run. Nothing is granted unless the
// ask mode's person allowed it.
func (cl *client) answerRequest(ctx context.Context, m message) {
	var result any
	refused := true
	switch m.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		d := cl.approve(ctx, m)
		refused = d == "decline"
		result = obj{"decision": d}
	case "item/permissions/requestApproval":
		result = obj{"decision": "decline"}
	case "item/tool/requestUserInput":
		result = obj{"answers": obj{}}
	case "mcpServer/elicitation/request":
		result = obj{"action": "decline"}
	default:
		_ = cl.send(obj{"id": m.ID, "error": obj{"code": -32601, "message": "method not found"}})
		cl.end(fmt.Errorf("%w: unknown server request", external.ErrProtocol))
		return
	}
	if refused {
		cl.mu.Lock()
		cl.refused = true
		cl.mu.Unlock()
	}
	_ = cl.send(obj{"id": m.ID, "result": result})
}

// approve is the decision for an approval request: decline unless the ask
// mode reached a person who allowed it. It fails closed.
func (cl *client) approve(ctx context.Context, m message) string {
	if cl.r.o.Config.Mode != ModeAsk || cl.req.Ask == nil {
		return "decline"
	}
	var p struct {
		ItemID  string          `json:"itemId"`
		Command json.RawMessage `json:"command"`
		Reason  string          `json:"reason"`
	}
	_ = json.Unmarshal(m.Params, &p)
	what := "change files"
	if m.Method == "item/commandExecution/requestApproval" {
		what = "run a command"
	}
	text := display(p.Command)
	if text == "" {
		text = p.Reason
	}
	ans, err := cl.req.Ask(ctx, subagent.Question{Kind: human.KindApproval, Call: p.ItemID,
		Payload: approval.Prompt{Tool: cl.r.Provider(), Call: p.ItemID, Origin: "codex",
			Reason: "the Codex child " + string(cl.req.Child) + " asks to " + what, Display: text}})
	if err != nil {
		return "decline"
	}
	switch ans.Outcome {
	case human.OutcomeAllowedOnce:
		return "accept"
	case human.OutcomeAllowedSession:
		return "acceptForSession"
	}
	return "decline"
}
