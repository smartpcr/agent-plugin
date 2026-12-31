package profile

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A profile past the size limit ends its collection and is refused whole.
func TestAProfilePastTheLimitIsRefused(t *testing.T) {
	c := &capped{limit: 4, full: make(chan struct{})}
	if n, err := c.Write([]byte("abcd")); n != 4 || err != nil {
		t.Fatalf("a write up to the limit = %d, %v", n, err)
	}
	for range 2 { // the second write past the limit must not close full again
		if n, err := c.Write([]byte("e")); n != 0 || !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("a write past the limit = %d, %v", n, err)
		}
	}
	select {
	case <-c.full:
	default:
		t.Error("the collection was not told to end")
	}
	if b, err := c.bytes(); b != nil || herr.Kind(err) != ReasonTooLarge {
		t.Errorf("the profile = %d bytes, %v; want %s", len(b), err, ReasonTooLarge)
	}
}

func TestEachFailedCaptureHasItsStatus(t *testing.T) {
	busy := &Profiler{Local: func() bool { return true }}
	busy.slot.Lock()
	_, taken := busy.Capture(t.Context(), "heap", 0)
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for name, c := range map[string]struct {
		ctx    context.Context
		err    error
		status int
		reason string
	}{
		"busy":      {t.Context(), taken, http.StatusConflict, string(ReasonBusy)},
		"too large": {t.Context(), herr.New(ReasonTooLarge, "large"), http.StatusRequestEntityTooLarge, string(ReasonTooLarge)},
		"cut short": {gone, context.Canceled, http.StatusServiceUnavailable, ""},
		"other":     {t.Context(), errors.New("disk path"), http.StatusInternalServerError, ""},
	} {
		p, ok := problem(c.ctx, c.err).(*web.Problem)
		if !ok || p.Status != c.status || p.Reason != c.reason {
			t.Errorf("%s: %+v, want status %d and reason %q", name, p, c.status, c.reason)
		}
		if name == "other" && ok && p.Detail != "" {
			t.Errorf("an unexpected failure shows its text %q", p.Detail)
		}
	}
}
