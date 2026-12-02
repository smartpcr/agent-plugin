// Package usertermtest is an echo terminal backend for tests of user terminals:
// what is typed comes back as output, and Close ends the program.
package usertermtest

import (
	"context"
	"io"
	"sync"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Echo is a backend whose programs echo their input.
type Echo struct {
	started atomic.Int32
	closed  atomic.Int32
}

var _ terminal.Backend = (*Echo)(nil)

// Prompt is empty: Open does not wait for one.
func (*Echo) Prompt() string { return "" }

// Start runs one echo program.
func (e *Echo) Start(context.Context, terminal.StartRequest) (terminal.Conn, error) {
	e.started.Add(1)
	r, w := io.Pipe()
	return &conn{e: e, r: r, w: w, exited: make(chan struct{})}, nil
}

// Started is how many programs were started.
func (e *Echo) Started() int { return int(e.started.Load()) }

// Running is how many started programs have not been closed.
func (e *Echo) Running() int { return int(e.started.Load() - e.closed.Load()) }

type conn struct {
	e      *Echo
	r      *io.PipeReader
	w      *io.PipeWriter
	exited chan struct{}
	once   sync.Once
}

func (c *conn) Read(p []byte) (int, error)         { return c.r.Read(p) }
func (c *conn) Write(p []byte) (int, error)        { return c.w.Write(p) }
func (c *conn) Resize(proc.Size) error             { return nil }
func (c *conn) Signal(subprocess.TermSignal) error { return nil }
func (c *conn) Exited() <-chan struct{}            { return c.exited }
func (c *conn) Close(context.Context) error {
	c.once.Do(func() {
		c.e.closed.Add(1)
		close(c.exited)
		_ = c.w.Close()
	})
	return nil
}
