package inspect_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

// capturing is a client of egress for dest with rec attached: the recorder's
// capturing transport.
func capturing(t *testing.T, rec *inspect.Recorder, dest string) *http.Client {
	t.Helper()
	svc := egress.New(egress.Config{})
	t.Cleanup(svc.CloseIdleConnections)
	t.Cleanup(svc.Attach(rec.Observe))
	return client(t, svc, dest)
}

func client(t *testing.T, svc *egress.Service, dest string) *http.Client {
	t.Helper()
	c, err := svc.Client("model-request", permit.New(t, "model-request", dest), egress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func send(t *testing.T, c *http.Client, method, url, body string, header http.Header) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body == "" {
		req.Body, req.GetBody = nil, nil
	}
	for name, v := range header {
		req.Header[name] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func encoded(t *testing.T, v any) string {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestRecorderCapturesLoopbackRequestMasked(t *testing.T) {
	received := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
	}))
	t.Cleanup(srv.Close)
	rec := inspect.NewRecorder(inspect.Options{})
	send(t, capturing(t, rec, srv.URL), http.MethodGet, srv.URL+"/v1?api_key=xyz", "", http.Header{"Authorization": {"Bearer abc"}})

	got := rec.Recent(10)
	if len(got) != 1 {
		t.Fatalf("Recent = %d entries, want 1", len(got))
	}
	e := got[0]
	if e.URL != srv.URL+"/v1?api_key=***" || e.Method != http.MethodGet || e.Status != http.StatusOK {
		t.Errorf("entry = %s %s %d", e.Method, e.URL, e.Status)
	}
	if a := e.RequestHeader["Authorization"]; len(a) != 1 || a[0] != "***" {
		t.Errorf("Authorization = %q, want ***", a)
	}
	if one, ok := rec.Get(e.ID); !ok || encoded(t, one) != encoded(t, e) {
		t.Errorf("Get = %+v, %v; want the entry Recent lists", one, ok)
	}
	if s := encoded(t, e); strings.Contains(s, "abc") || strings.Contains(s, "xyz") {
		t.Errorf("a credential is stored: %s", s)
	}
	if a := (<-received).Get("Authorization"); a != "Bearer abc" {
		t.Errorf("the server received Authorization %q, want it unchanged", a)
	}
}
