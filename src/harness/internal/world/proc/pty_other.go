//go:build !unix && !windows

package proc

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// PTY is never allocated on this system.
type PTY struct {
	mu     sync.Mutex
	size   Size
	closed bool
	hungUp atomic.Bool
}

func open(Size) (*PTY, error) {
	return nil, herr.New(ReasonUnavailable, "this system has no pseudo-terminal")
}

func (p *PTY) ReleaseChild()                 {}
func (p *PTY) Read([]byte) (int, error)      { return 0, herr.New(ReasonClosed, "no terminal") }
func (p *PTY) Write([]byte) (int, error)     { return 0, herr.New(ReasonClosed, "no terminal") }
func (p *PTY) resize(Size) error             { return herr.New(ReasonClosed, "no terminal") }
func (p *PTY) ForegroundGroup() (int, error) { return 0, herr.New(ReasonUnsupported, "no terminal") }
func (p *PTY) Hangup(context.Context) error  { return nil }
func (p *PTY) Close(context.Context) error   { return nil }
