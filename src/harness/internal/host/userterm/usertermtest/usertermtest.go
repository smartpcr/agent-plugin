// Package usertermtest is an echo terminal backend for tests of user terminals:
// what is typed comes back as output, and Close ends the program. With a
// prompt it prints the controlled prompt (OSC 133;D, then the text) on start,
// and typing that sequence brings the prompt back.
package usertermtest

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

var errCloseFailed = errors.New("usertermtest: close failed")

// Echo is a backend whose programs echo their input.
type Echo struct {
	// PromptText is the prompt; empty is a program with no observable prompt.
	PromptText string
	// FailCloses is how many closes fail, leaving the program running, before
	// one succeeds.
	FailCloses atomic.Int32

	started atomic.Int32
	closed  atomic.Int32
}

var _ terminal.Backend = (*Echo)(nil)

// PromptMarker is what a prompt prints before its text.
const PromptMarker = "\x1b]133;D\x07"

// Prompt is PromptText.
func (e *Echo) Prompt() string { return e.PromptText }

// Start runs one echo program.
func (e *Echo) Start(context.Context, terminal.StartRequest) (terminal.Conn, error) {
	e.started.Add(1)
	r, w := io.Pipe()
	if e.PromptText != "" {
		go func() { _, _ = w.Write([]byte(PromptMarker + e.PromptText)) }()
	}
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
	if c.e.FailCloses.Add(-1) >= 0 {
		return errCloseFailed
	}
	c.e.FailCloses.Store(0)
	c.once.Do(func() {
		c.e.closed.Add(1)
		close(c.exited)
		_ = c.w.Close()
	})
	return nil
}
