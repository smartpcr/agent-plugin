package scenario

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func panelGet(t *testing.T, srv *httptest.Server, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept-Language", "en")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// ServeSessionPanel draws the panel of its one session as the owner with the
// folder and workspace-write mode it was given, refuses any other session,
// leaves the open-in address unrouted, and its stop closes the server.
func TestServeSessionPanelDrawsItsOneSession(t *testing.T) {
	srv, stop, err := ServeSessionPanel("s1", "/home/ada/src/<dsh>")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stop()
		}
	})
	code, body := panelGet(t, srv, "/sessions/s1/panel")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	for _, want := range []string{`data-row="folder"`, "/home/ada/src/&lt;dsh&gt;", "Workspace write"} {
		if !strings.Contains(body, want) {
			t.Errorf("the panel lacks %q:\n%s", want, body)
		}
	}
	if code, _ := panelGet(t, srv, "/sessions/nope/panel"); code == http.StatusOK {
		t.Errorf("an unknown session's panel answers 200")
	}
	if code, _ := panelGet(t, srv, "/sessions/s1/panel/open-in"); code != http.StatusNotFound {
		t.Errorf("an open-in address under the panel answers %d, want 404", code)
	}
	stopped = true
	stop()
	if resp, err := srv.Client().Get(srv.URL + "/sessions/s1/panel"); err == nil {
		resp.Body.Close()
		t.Errorf("the server still answers after stop: %d", resp.StatusCode)
	}
}
