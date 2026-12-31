// Package profile takes one runtime profile of the running host at a time, for the
// owner of a host only this machine can reach (area X3, DH-D-XINSPECT-2, C222).
// It uses runtime/pprof and runtime/trace itself: net/http/pprof, which registers
// its own routes and shows the command line, is not linked, and no heap dump is
// offered. It has its own switch, apart from the rest of the inspector.
package profile

import (
	"bytes"
	"context"
	"io"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons a capture is refused with.
const (
	// ReasonLocalOnly refuses every profile of a host other machines can reach.
	ReasonLocalOnly herr.Reason = "inspect/local-only"
	// ReasonBusy refuses a second profile while one is taken.
	ReasonBusy herr.Reason = "inspect/busy"
	// ReasonTooLarge fails a profile past maxBytes.
	ReasonTooLarge herr.Reason = "inspect/too-large"

	reasonInvalid herr.Reason = "inspect/invalid-input"
)

const (
	// MaxSeconds is the longest profile.
	MaxSeconds     = 60
	defaultSeconds = 5
	maxBytes       = 64 << 20
)

// Kinds are the profiles offered.
var Kinds = []string{"cpu", "heap", "allocs", "goroutine", "block", "mutex", "trace"}

// Profiler takes profiles of this process.
type Profiler struct {
	// Local reports whether only this machine can reach the host now; nil is no.
	Local func() bool
	// MaxSeconds bounds one profile, itself at most the package's MaxSeconds;
	// below 1 it is that.
	MaxSeconds int

	slot sync.Mutex
}

func (p *Profiler) max() int {
	if p.MaxSeconds < 1 {
		return MaxSeconds
	}
	return min(p.MaxSeconds, MaxSeconds)
}

// Capture takes one profile of kind. seconds is how long cpu, block, mutex and
// trace collect, brought into range; below 1 it is 5. The other kinds are read at
// once. It ends early, with ctx's cause, when ctx does.
func (p *Profiler) Capture(ctx context.Context, kind string, seconds int) ([]byte, error) {
	if p.Local == nil || !p.Local() {
		return nil, herr.New(ReasonLocalOnly, "a profile is taken only on a host this machine alone can reach")
	}
	if !slices.Contains(Kinds, kind) {
		return nil, herr.Newf(reasonInvalid, "no profile %.40q; there are %s", kind, strings.Join(Kinds, ", "))
	}
	if !p.slot.TryLock() {
		return nil, herr.New(ReasonBusy, "another profile is being taken")
	}
	defer p.slot.Unlock()
	if seconds < 1 {
		seconds = defaultSeconds
	}
	out := &capped{limit: maxBytes, full: make(chan struct{})}
	collect := func() error {
		t := time.NewTimer(time.Duration(min(seconds, p.max())) * time.Second)
		defer t.Stop()
		select {
		case <-t.C:
		case <-out.full:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		return nil
	}
	if err := capture(kind, out, collect); err != nil {
		return nil, err
	}
	return out.bytes()
}

func capture(kind string, w io.Writer, collect func() error) error {
	switch kind {
	case "cpu":
		if err := pprof.StartCPUProfile(w); err != nil {
			return herr.Newf(ReasonBusy, "%v", err)
		}
		defer pprof.StopCPUProfile()
		return collect()
	case "trace":
		if err := trace.Start(w); err != nil {
			return herr.Newf(ReasonBusy, "%v", err)
		}
		defer trace.Stop()
		return collect()
	case "block":
		// The rate cannot be read back; nothing else in the host sets it.
		runtime.SetBlockProfileRate(int(10 * time.Microsecond))
		defer runtime.SetBlockProfileRate(0)
		if err := collect(); err != nil {
			return err
		}
	case "mutex":
		defer runtime.SetMutexProfileFraction(runtime.SetMutexProfileFraction(5))
		if err := collect(); err != nil {
			return err
		}
	case "heap":
		runtime.GC()
	}
	return pprof.Lookup(kind).WriteTo(w, 0)
}

// capped keeps what is written up to limit and closes full past it.
type capped struct {
	limit int
	full  chan struct{}

	mu   sync.Mutex
	buf  bytes.Buffer
	over bool
}

func (c *capped) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.over && c.buf.Len()+len(b) > c.limit {
		c.over = true
		close(c.full)
	}
	if c.over {
		return 0, io.ErrShortWrite
	}
	return c.buf.Write(b)
}

func (c *capped) bytes() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over {
		return nil, herr.Newf(ReasonTooLarge, "the profile passed %d bytes; take a shorter one", c.limit)
	}
	return c.buf.Bytes(), nil
}
