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

func writeMessage(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append([]byte("Content-Length: "+strconv.Itoa(len(b))+"\r\n\r\n"), b...))
	return err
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
type conn struct {
	w      io.Writer
	wmu    sync.Mutex
	on     lsp.Notifications
	answer Answerer
	tail   func() string
	stop   func(ctx context.Context) error

	mu      sync.Mutex
	next    int
	pending map[int]chan wireMessage
	done    chan struct{}
	err     error

	openClose bool
	closeOnce sync.Once
	closeErr  error
}

func newConn(r io.Reader, w io.Writer, max int64, on lsp.Notifications, answer Answerer) *conn {
	c := &conn{w: w, on: on, answer: answer, tail: func() string { return "" },
		pending: map[int]chan wireMessage{}, done: make(chan struct{})}
	go c.read(bufio.NewReader(r), max)
	return c
}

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
			_ = c.write(out)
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
}

// write refuses once the stream ended: a server that stopped answering may
// also have stopped reading, and a write to it would block.
func (c *conn) write(v any) error {
	select {
	case <-c.done:
		return io.ErrClosedPipe
	default:
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return writeMessage(c.w, v)
}

// exited is the error of a call the ended stream cut: the stream's own failure
// when it broke (a cap or a protocol fault, which a retry would repeat), else
// the server exited, with the tail of its standard error.
func (c *conn) exited() error {
	c.mu.Lock()
	err := c.err
	c.mu.Unlock()
	if r, ok := herr.ReasonOf(err); ok && r != lsp.ReasonServerExited {
		return err
	}
	msg := "the language server exited"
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
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, c.exited()
	}
	var m wireMessage
	select {
	case m = <-ch:
	case <-c.done:
		select {
		case m = <-ch:
		default:
			return nil, c.exited()
		}
	case <-ctx.Done():
		_ = c.Notify(context.WithoutCancel(ctx), "$/cancelRequest", map[string]int{"id": id})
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

func (c *conn) Notify(_ context.Context, method string, params any) error {
	if err := c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params}); err != nil {
		return c.exited()
	}
	return nil
}

func (c *conn) OpenClose() bool       { return c.openClose }
func (c *conn) Done() <-chan struct{} { return c.done }

// Close runs stop once: shutdown and exit, then the process tree.
func (c *conn) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		if c.stop != nil {
			c.closeErr = c.stop(ctx)
		}
	})
	return c.closeErr
}
