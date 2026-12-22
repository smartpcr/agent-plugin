package vendorlog_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/logupload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/vendorlog"
)

// A request OnField's hook runs on stays in flight until the client cuts it,
// even when the client acts on the hook only later, from another goroutine:
// it is not answered first.
func TestOnFieldHoldsTheRequestUntilItIsCut(t *testing.T) {
	v := vendorlog.New(t)
	ctx, cut := context.WithCancel(context.Background())
	defer cut()
	v.OnField(func() { time.AfterFunc(50*time.Millisecond, cut) })
	body := `{"model":"m","` + logupload.Field + `":{"session":"s","lines":[]}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.URL()+vendorlog.Path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("answered %d before the client cut it", resp.StatusCode)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cut", err)
	}
	if reqs := v.Requests(); len(reqs) != 1 || !reqs[0].Contributed() {
		t.Errorf("%d requests, want the one with the field", len(reqs))
	}
}
