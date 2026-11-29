package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
)

type deliveryKey struct{}

// delivery is what a page's layout asked to run once its response reaches the
// connection.
type delivery struct {
	mu  sync.Mutex
	fns []func()
}

// AfterDelivery queues fn to run once the page response the layout is drawing
// for ctx has been written to the HTTP response and flushed to the connection,
// and never when rendering, writing or flushing it fails (a browser gone before
// the page reached it). It reports false, queueing nothing, when ctx is no
// layout's: the caller is not drawing a page response.
func AfterDelivery(ctx context.Context, fn func()) bool {
	d, _ := ctx.Value(deliveryKey{}).(*delivery)
	if d == nil {
		return false
	}
	d.mu.Lock()
	d.fns = append(d.fns, fn)
	d.mu.Unlock()
	return true
}

func withDelivery(ctx context.Context) (context.Context, *delivery) {
	d := &delivery{}
	return context.WithValue(ctx, deliveryKey{}, d), d
}

func (d *delivery) run() {
	if d == nil {
		return
	}
	d.mu.Lock()
	fns := d.fns
	d.fns = nil
	d.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// deliver writes body to w and flushes it, reporting whether both succeeded; a
// writer that cannot flush is judged by its write alone.
func deliver(w http.ResponseWriter, body string) bool {
	if _, err := io.WriteString(w, body); err != nil {
		return false
	}
	err := http.NewResponseController(w).Flush()
	return err == nil || errors.Is(err, http.ErrNotSupported)
}
