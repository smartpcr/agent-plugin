//go:build testhook

package boot

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
)

// TestTestkitControlUnpublishedIsClosed: when the address cannot be published
// the control reports why, closes its server and leaves no token or temp file.
func TestTestkitControlUnpublishedIsClosed(t *testing.T) {
	dir := t.TempDir()
	// A non-empty directory where the address file goes makes the rename fail.
	if err := os.MkdirAll(filepath.Join(dir, "7.addr", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	addr, stop, err := startTestkitControl(dir, 7, &testkitCtl{})
	if err == nil || stop != nil || !strings.Contains(err.Error(), "publish the control") {
		t.Fatalf("startTestkitControl = %v, stop %v; want a publish error", err, stop != nil)
	}
	for _, f := range []string{"7.token", "7.token.tmp", "7.addr.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was left behind", f)
		}
	}
	if c, err := net.DialTimeout("tcp", strings.TrimPrefix(addr, "http://"), time.Second); err == nil {
		_ = c.Close()
		t.Errorf("the unpublished control still accepts connections at %s", addr)
	}
}

// TestTestkitControlRefusesWithoutTheToken: every call without this launch's
// token, missing or wrong, is refused 403 before any edit or lock; the
// published token reaches the handlers.
func TestTestkitControlRefusesWithoutTheToken(t *testing.T) {
	dir := t.TempDir()
	addr, stop, err := startTestkitControl(dir, 7, &testkitCtl{})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	b, err := os.ReadFile(filepath.Join(dir, "7.addr"))
	if err != nil || string(b) != addr {
		t.Fatalf("address file = %q, %v; want %q", b, err, addr)
	}
	token, err := os.ReadFile(filepath.Join(dir, "7.token"))
	if err != nil || len(token) == 0 {
		t.Fatalf("token file: %q, %v", token, err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	call := func(method, path, tok string) int {
		t.Helper()
		form := url.Values{"edit": {"probe1.value=x"}}
		req, _ := http.NewRequest(method, addr+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if tok != "" {
			req.Header.Set(probe.TokenHeader, tok)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct{ method, path string }{{"POST", "/hook"}, {"POST", "/hold"}, {"GET", "/inspect"}, {"GET", "/rejection"}} {
		for _, tok := range []string{"", "wrong", string(token) + "x"} {
			if code := call(c.method, c.path, tok); code != http.StatusForbidden {
				t.Errorf("%s %s with token %q = %d, want 403", c.method, c.path, tok, code)
			}
		}
	}
	// With the token the calls reach the handlers: this control has no config
	// service, so the edit and the lock are refused 409 by the handler itself.
	if code := call("POST", "/hook", string(token)); code != http.StatusConflict {
		t.Errorf("POST /hook with the token = %d, want the handler's 409", code)
	}
	if code := call("POST", "/hold", string(token)); code != http.StatusConflict {
		t.Errorf("POST /hold with the token = %d, want the handler's 409", code)
	}
	if code := call("GET", "/inspect", string(token)); code != http.StatusOK {
		t.Errorf("GET /inspect with the token = %d, want 200", code)
	}
	stop()
	if _, err := os.Stat(filepath.Join(dir, "7.addr")); err == nil {
		t.Error("stop left the address file")
	}
}
