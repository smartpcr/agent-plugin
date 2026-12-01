package attachments

import (
	"context"
	"sync"
)

// DecodePixels is how many pixels the image admissions of one process may hold
// decoded at once (DH-LIB-SHARP-R4): an 8-bit decode needs about 4 bytes a
// pixel and a 16-bit PNG 8, so this bounds decode memory near 512 MB.
const DecodePixels = 64_000_000

// decodeGate admits every decode of AdmitImage by its pixels; tests replace it.
var decodeGate = newPixelGate(DecodePixels)

// pixelGate is a first-come weighted semaphore: a waiter is admitted when its
// weight fits and every earlier waiter has been, so a large image is not
// starved by small ones. A weight over the capacity is taken as the capacity,
// so one image within the admission limits always runs, alone.
type pixelGate struct {
	mu      sync.Mutex
	cap     int64
	used    int64
	waiters []*pixelWaiter
}

type pixelWaiter struct {
	n     int64
	ready chan struct{}
}

func newPixelGate(capacity int64) *pixelGate { return &pixelGate{cap: capacity} }

func (g *pixelGate) clamp(n int64) int64 { return min(max(n, 0), g.cap) }

// acquire waits until n pixels are free, or ctx ends.
func (g *pixelGate) acquire(ctx context.Context, n int64) error {
	n = g.clamp(n)
	g.mu.Lock()
	if len(g.waiters) == 0 && g.used+n <= g.cap {
		g.used += n
		g.mu.Unlock()
		return nil
	}
	w := &pixelWaiter{n: n, ready: make(chan struct{})}
	g.waiters = append(g.waiters, w)
	g.mu.Unlock()
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		defer g.mu.Unlock()
		select {
		case <-w.ready:
			// Admitted while cancelling: hand the pixels back.
			g.used -= n
		default:
			for i, x := range g.waiters {
				if x == w {
					g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
					break
				}
			}
		}
		g.grantLocked()
		return ctx.Err()
	}
}

// release returns n pixels and admits the waiters they let through.
func (g *pixelGate) release(n int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.used -= g.clamp(n)
	g.grantLocked()
}

func (g *pixelGate) grantLocked() {
	for len(g.waiters) > 0 && g.used+g.waiters[0].n <= g.cap {
		w := g.waiters[0]
		g.waiters = g.waiters[1:]
		g.used += w.n
		close(w.ready)
	}
}
