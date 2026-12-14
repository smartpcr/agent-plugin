package uploadsink_test

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
)

func post(t *testing.T, u, body string, gz bool) *http.Response {
	t.Helper()
	var b bytes.Buffer
	if gz {
		z := gzip.NewWriter(&b)
		_, _ = z.Write([]byte(body))
		_ = z.Close()
	} else {
		b.WriteString(body)
	}
	req, err := http.NewRequest(http.MethodPost, u, &b)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Probe", "1")
	if gz {
		req.Header.Set("Content-Encoding", "gzip")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

func TestSinkRecordsEveryRequestWhole(t *testing.T) {
	s := uploadsink.New(t)
	if s.Count() != 0 {
		t.Fatalf("a fresh sink holds %d requests", s.Count())
	}
	u, err := url.Parse(s.Origin())
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatalf("origin %q is not on the IPv4 loopback", s.Origin())
	}
	post(t, s.Endpoint("analytics")+"/v1/logs", `{"a":1}`, true)
	post(t, s.Endpoint("feedback"), "plain", false)
	s.SetStatus(http.StatusServiceUnavailable)
	if resp := post(t, s.Endpoint("telemetry"), "x", false); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d after SetStatus(503)", resp.StatusCode)
	}

	if !s.Wait(time.Second, func(r []uploadsink.Request) bool { return len(r) == 3 }) {
		t.Fatalf("Wait saw %d requests, want 3", s.Count())
	}
	got := s.Requests()
	a := got[0]
	if a.Kind != "analytics" || a.Path != "/analytics/v1/logs" || a.Method != http.MethodPost || !a.Gzip ||
		string(a.Body) != `{"a":1}` || bytes.Equal(a.Raw, a.Body) || a.Header.Get("X-Probe") != "1" || a.Err != "" {
		t.Errorf("analytics request = %+v", a)
	}
	if f := got[1]; f.Kind != "feedback" || f.Gzip || string(f.Body) != "plain" || string(f.Raw) != "plain" {
		t.Errorf("feedback request = %+v", f)
	}
	if k := strings.Join(s.Kinds(), ","); k != "analytics,feedback,telemetry" {
		t.Errorf("Kinds = %s", k)
	}
	if n := len(s.Of("telemetry")); n != 1 {
		t.Errorf("Of(telemetry) = %d requests, want 1", n)
	}
	if s.Wait(10*time.Millisecond, func(r []uploadsink.Request) bool { return len(r) == 4 }) {
		t.Error("Wait reported a fourth request that never came")
	}
}
