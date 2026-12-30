package shell_test

import (
	"context"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// changing is a Shell whose changes the test sends: a send returns once the
// source has taken it, so it has finished with the change before.
type changing struct {
	shell.Shell
	ch chan struct{}
}

func (c changing) Changed() <-chan struct{} { return c.ch }

// queue is a subscription that keeps what is replaced on it, unwritten.
type queue struct {
	stream.Subscription
	ctx   context.Context
	drawn []func() (ui.SafeHTML, error)
}

func (q *queue) Context() context.Context { return q.ctx }
func (q *queue) Key() string              { return "" }
func (q *queue) Session() session.ID      { return "" }
func (q *queue) Env() ui.Req              { return ui.Req{Lang: "en"} }
func (q *queue) Replace(_ string, draw func() (ui.SafeHTML, error)) {
	q.drawn = append(q.drawn, draw)
}

// Once the app is stopping the shell draws nothing on a page: not on a stream
// that opens then, not on a change, and not in a redraw that was queued before
// the stop and is written after it, which calls no contribution. A redraw that
// was drawing when the stop came writes nothing either.
func TestAStoppingHostDrawsNothing(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	rendered, whileDrawing := 0, func() {}
	f, err := root.Apply("shell", func(ctx *cordis.Context) error {
		if err := s.Declare(ctx, shell.Region{Name: shell.RegionNotices, Kind: shell.List}); err != nil {
			return err
		}
		return s.Contribute(ctx, shell.Contribution{Region: shell.RegionNotices, ID: "counted",
			Render: func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
				rendered++
				whileDrawing()
				return mark("<p>counted</p>"), nil
			}})
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	stopping := make(chan struct{})
	sh := changing{Shell: s, ch: make(chan struct{})}
	src := shell.Source(sh, stopping)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func() *queue {
		t.Helper()
		q := &queue{ctx: ctx}
		if err := src.Open(q); err != nil {
			t.Fatal(err)
		}
		return q
	}
	q := open()
	opened := q.drawn
	regions := len(opened)
	if regions == 0 {
		t.Fatal("a stream that opens on a running host is not drawn")
	}
	for i, draw := range q.drawn {
		if h, err := draw(); err != nil || h.String() == "" {
			t.Fatalf("region %d on a running host: %q, %v", i, h, err)
		}
	}
	sh.ch <- struct{}{}
	sh.ch <- struct{}{} // taken once the first change is queued
	whileDrawing = sync.OnceFunc(func() { close(stopping) })
	rendered = 0
	for i, draw := range opened {
		if h, err := draw(); err != nil || (rendered > 0 && h.String() != "") {
			t.Errorf("region %d, drawing when the stop came, writes %q (%v)", i, h, err)
		}
	}
	if rendered != 1 {
		t.Fatalf("the contribution was drawn %d times up to the stop, want once", rendered)
	}
	sh.ch <- struct{}{} // taken once the second one is handled, on either side of the stop
	queued := len(q.drawn)
	if queued < 2*regions {
		t.Fatalf("a change on a running host drew %d regions, want at least %d", queued-regions, regions)
	}
	for i, draw := range q.drawn {
		if h, err := draw(); err != nil || h.String() != "" {
			t.Errorf("redraw %d, queued before the stop, writes %q (%v) after it", i, h, err)
		}
	}
	if rendered != 1 {
		t.Errorf("redraws after the stop drew the contribution %d times", rendered-1)
	}
	sh.ch <- struct{}{}
	if n := len(q.drawn) - queued; n != 0 {
		t.Errorf("a change after the stop queued %d redraws", n)
	}
	if late := open(); len(late.drawn) != 0 {
		t.Errorf("a stream that opens after the stop is drawn %d regions", len(late.drawn))
	}
}
