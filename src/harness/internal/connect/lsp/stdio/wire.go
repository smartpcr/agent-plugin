package stdio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// readMessage is one Content-Length framed message body. A header line longer
// than the reader's buffer, a frame without a length, or a body over max ends
// the stream: framing cannot be resynchronised after any of them.
func readMessage(br *bufio.Reader, max int64) ([]byte, error) {
	n := int64(-1)
	for {
		line, err := br.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return nil, herr.New(lsp.ReasonProtocol, "a header line is too long")
			}
			return nil, err
		}
		s := strings.TrimRight(string(line), "\r\n")
		if s == "" {
			break
		}
		name, value, ok := strings.Cut(s, ":")
		if !ok {
			return nil, herr.Newf(lsp.ReasonProtocol, "a header line without a colon: %q", s)
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			if n, err = strconv.ParseInt(strings.TrimSpace(value), 10, 64); err != nil || n < 0 {
				return nil, herr.Newf(lsp.ReasonProtocol, "a bad Content-Length %q", value)
			}
		}
	}
	if n < 0 {
		return nil, herr.New(lsp.ReasonProtocol, "a message without Content-Length")
	}
	if n > max {
		return nil, herr.Newf(lsp.ReasonMessageTooLarge, "a %d-byte message is over the %d-byte cap", n, max)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(br, body); err != nil {
		return nil, err
	}
	return body, nil
}

// frame is v as one Content-Length framed message.
func frame(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append([]byte("Content-Length: "+strconv.Itoa(len(b))+"\r\n\r\n"), b...), nil
}

type wireMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// methodNotFound is JSON-RPC's code for a method the peer does not serve.
const methodNotFound = -32601

// Answerer answers a request the server sends the client.
type Answerer func(method string, params json.RawMessage) (any, *rpcError)

// conn is a server's JSON-RPC connection: requests, notifications, and the
// server's own requests, answered by answer. It implements lsp.Conn once the
// handshake has set openClose.
//
// One goroutine owns the server's input and writes each frame whole. A sender
// waits for that goroutine to take its frame, never for the write itself: a
// server that stops reading blocks the writer, not the senders, whose contexts
// still end their waits. The read loop never waits on the writer: it answers
// the server's requests from their own goroutines, so it keeps draining the
// server's output while the writer is blocked.
type conn struct {
	w      io.Writer
	wq     chan []byte
	wdead  chan struct{} // the writer stopped: a write failed or the conn halted
	quit   chan struct{}
	halted sync.Once
	on     lsp.Notifications
	answer Answerer
	tail   func() string
	stop   func(ctx context.Context) error

	mu      sync.Mutex
	next    int
	pending map[int]chan wireMessage
	done    chan struct{} // the read loop ended
	err     error
	// gone is closed once the conn can carry no call: the stream ended, or a
	// write failed while the server's output stays open (why says so).
	gone     chan struct{}
	goneOnce sync.Once
	why      string

	openClose bool
	closeOnce sync.Once
	closeErr  error
}

func newConn(r io.Reader, w io.Writer, max int64, on lsp.Notifications, answer Answerer) *conn {
	c := &conn{w: w, on: on, answer: answer, tail: func() string { return "" },
		wq: make(chan []byte), wdead: make(chan struct{}), quit: make(chan struct{}),
		pending: map[int]chan wireMessage{}, done: make(chan struct{}), gone: make(chan struct{})}
	go c.read(bufio.NewReader(r), max)
	go c.writeLoop()
	return c
}

// writeLoop writes each frame it takes until a write fails, the stream ends or
// the conn halts. A frame it took is written whole or the write fails, and a
// failed write breaks the conn: every call waiting on a response ends.
func (c *conn) writeLoop() {
	defer close(c.wdead)
	for {
		select {
		case b := <-c.wq:
			if _, err := c.w.Write(b); err != nil {
				c.mu.Lock()
				c.why = "the language server stopped taking its input (" + err.Error() + ")"
				c.mu.Unlock()
				c.broke()
				return
			}
		case <-c.done:
			return
		case <-c.quit:
			return
		}
	}
}

func (c *conn) broke() { c.goneOnce.Do(func() { close(c.gone) }) }

// halt releases every sender still waiting on the writer; later writes fail.
func (c *conn) halt() { c.halted.Do(func() { close(c.quit) }) }

// read dispatches every message until the stream ends or breaks.
func (c *conn) read(br *bufio.Reader, max int64) {
	var err error
	for {
		var body []byte
		if body, err = readMessage(br, max); err != nil {
			break
		}
		var m wireMessage
		if json.Unmarshal(body, &m) != nil {
			err = herr.New(lsp.ReasonMalformedResponse, "a message that is not JSON-RPC")
			break
		}
		switch {
		case m.Method != "" && m.ID != nil:
			result, rerr := c.answer(m.Method, m.Params)
			out := map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}
			if rerr != nil {
				out = map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": rerr}
			}
			// Off the read loop: the writer may be blocked on a server that is
			// itself blocked writing its output, which only this loop drains.
			// write returns once the stream ends, the writer stops or the conn
			// halts, so no reply outlives the conn.
			go func() { _ = c.write(context.Background(), out) }()
		case m.Method != "":
			if c.on != nil {
				c.on(m.Method, m.Params)
			}
		default:
			id, perr := strconv.Atoi(string(m.ID))
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if perr == nil && ch != nil {
				ch <- m
			}
		}
	}
	c.mu.Lock()
	c.err = err
	close(c.done)
	c.mu.Unlock()
	c.broke()
}

// write hands v's frame to the writer. nil means the writer took it and will
// write it whole; ctx's error means nothing was sent; io.ErrClosedPipe means the
// stream ended, the writer failed or the conn halted, and nothing was sent.
func (c *conn) write(ctx context.Context, v any) error {
	b, err := frame(v)
	if err != nil {
		return err
	}
	select {
	case <-c.done:
		return io.ErrClosedPipe
	case <-c.quit:
		return io.ErrClosedPipe
	default:
	}
	select {
	case c.wq <- b:
		return nil
	case <-c.done:
	case <-c.wdead:
	case <-c.quit:
	case <-ctx.Done():
		return ctx.Err()
	}
	return io.ErrClosedPipe
}

// sendErr maps a failed write: ctx's error as is, else the exit.
func (c *conn) sendErr(err error) error {
	if errors.Is(err, io.ErrClosedPipe) {
		return c.exited()
	}
	return err
}

// exited is the error of a call the broken conn cut: the stream's own failure
// when it broke (a cap or a protocol fault, which a retry would repeat), else
// the server exited or stopped taking input, with the tail of its standard
// error.
func (c *conn) exited() error {
	c.mu.Lock()
	err, why := c.err, c.why
	c.mu.Unlock()
	if r, ok := herr.ReasonOf(err); ok && r != lsp.ReasonServerExited {
		return err
	}
	msg := "the language server exited"
	if why != "" {
		msg = why
	}
	if t := strings.TrimSpace(c.tail()); t != "" {
		msg += "; stderr: " + t
	}
	return herr.New(lsp.ReasonServerExited, msg)
}

func (c *conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan wireMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := c.write(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, c.sendErr(err)
	}
	var m wireMessage
	select {
	case m = <-ch:
	case <-c.gone:
		select {
		case m = <-ch:
		default:
			return nil, c.exited()
		}
	case <-ctx.Done():
		// Best effort, off the caller's path: the writer may be blocked.
		go func() { _ = c.write(context.Background(), cancelRequest(id)) }()
		return nil, ctx.Err()
	}
	switch {
	case m.Error != nil && m.Error.Code == methodNotFound:
		return nil, herr.Newf(lsp.ReasonUnsupportedOperation, "the language server does not serve %s", method)
	case m.Error != nil:
		return nil, herr.Newf(lsp.ReasonServerError, "%s: %s (%d)", method, m.Error.Message, m.Error.Code)
	case m.Result == nil:
		return json.RawMessage("null"), nil
	}
	return m.Result, nil
}

func cancelRequest(id int) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "method": "$/cancelRequest", "params": map[string]int{"id": id}}
}

// Notify returns once the writer took the notification: nil then means it is
// sent whole unless the stream breaks, so a document the client records as
// opened is opened once.
func (c *conn) Notify(ctx context.Context, method string, params any) error {
	if err := c.write(ctx, map[string]any{"jsonrpc": "2.0", "method": method, "params": params}); err != nil {
		return c.sendErr(err)
	}
	return nil
}

func (c *conn) OpenClose() bool { return c.openClose }

// Done is closed when the server can carry no call: its output ended or its
// input broke. The client then drops it, stopping the process.
func (c *conn) Done() <-chan struct{} { return c.gone }

// Close runs stop once (shutdown and exit, then the process tree) and halts
// the conn.
func (c *conn) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		if c.stop != nil {
			c.closeErr = c.stop(ctx)
		}
		c.halt()
	})
	return c.closeErr
}
