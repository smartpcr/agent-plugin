package update_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// dripFeed answers every request at once with a body that sends its bytes one
// per gap, then holds the read until the request ends.
type dripFeed struct {
	data string
	gap  time.Duration
}

func (d dripFeed) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Request: req,
		Body: io.NopCloser(&dripBody{ctx: req.Context(), data: d.data, gap: d.gap})}, nil
}

type dripBody struct {
	ctx  context.Context
	data string
	gap  time.Duration
}

func (b *dripBody) Read(p []byte) (int, error) {
	if b.data == "" {
		<-b.ctx.Done()
		return 0, b.ctx.Err()
	}
	select {
	case <-time.After(b.gap):
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	}
	n := copy(p[:1], b.data)
	b.data = b.data[n:]
	return n, nil
}

// Item 9: a body that keeps arriving within the silence completes however long
// it takes in total; one that stops after its headers and first bytes is
// abandoned, as a failed fetch, once the silence passes with nothing read.
func TestABodyThatStopsSendingIsAbandoned(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		const silence = 10 * time.Second
		slow := update.Source{Base: "https://updates.invalid/stable", Silence: silence,
			Client: &http.Client{Transport: dripFeed{data: "abcdef", gap: 9 * time.Second}}}
		start := time.Now()
		var got strings.Builder
		if _, _, err := slow.Download(context.Background(), "a", 6, &got); err == nil {
			t.Fatal("a body that never ends completed")
		} else if got.String() != "abcdef" {
			t.Fatalf("read %q before the stall, want every byte sent", got.String())
		}
		if took := time.Since(start); took != 6*9*time.Second+silence {
			t.Fatalf("abandoned after %v, want the silence after the last byte", took)
		}

		start = time.Now()
		_, err := slow.Fetch(context.Background(), "a", 1<<10)
		wantReason(t, err, update.ReasonFetch)
		if !strings.Contains(err.Error(), "sent nothing for 10s") || time.Since(start) != 6*9*time.Second+silence {
			t.Fatalf("stalled fetch: %v after %v", err, time.Since(start))
		}
	})
}
