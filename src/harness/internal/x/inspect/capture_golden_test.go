package inspect_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

// TestMaskedCaptureGolden stores three fixed requests, answered without a network,
// and compares what the ring holds with the reviewed golden.
func TestMaskedCaptureGolden(t *testing.T) {
	rec := inspect.NewRecorder(inspect.Options{})
	for _, r := range []struct {
		method, url string
		header      http.Header
	}{
		{http.MethodGet, "https://api.example.com/v1/models?api_key=cred-query-94&limit=20",
			http.Header{"Authorization": {"Bearer cred-auth-91"}, "Accept": {"application/json"}}},
		{http.MethodPost, "https://api.example.com/v1/messages?beta=true",
			http.Header{"X-Api-Key": {"cred-key-93"}, "Content-Type": {"application/json"}}},
		{http.MethodGet, "https://files.example.com/download?name=a%20b&token=cred-token-95",
			http.Header{"Cookie": {"s=cred-cookie-92"}}},
	} {
		req, err := http.NewRequestWithContext(t.Context(), r.method, r.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = r.header
		rec.Observe("model-request", req)(&http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil)
	}
	got := rec.Recent(10)
	for i := range got {
		got[i].Start, got[i].FirstByte, got[i].Total = time.Time{}, 0, 0
	}
	golden.Assert(t, "masked_capture", []byte(encoded(t, got)))
}
