//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Stage 8.1 (implementation-plan.md) scenarios run on the real dsh web: a
// browser terminal survives a reload and is cleaned up (TC-27, DH-D-API-8), and a
// settings write made against a version another write already replaced answers
// 409 with the new version (DH-D-API-7). The host's web profile reloads its
// layers (profile.DefaultReload), so the settings form is running.

// uiPid is the line the terminal's shell prints with its own process id.
var uiPid = regexp.MustCompile(`pid=(\d+)`)

// uiHiLine is echo hi's output: hi alone on its line, never the typed command.
var uiHiLine = regexp.MustCompile(`(?m)^hi[ \t\r]*$`)

// uiHost starts dsh web on a scratch home and signs a plain client in as its
// owner, with a workspace and a session in it.
func uiHost(t *testing.T) (c *storageClient, sid string) {
	t.Helper()
	return uiHostWith(t, dshBinary(t), "")
}

// uiHostWith is uiHost on bin, with extra (when given) as a second layer.
func uiHostWith(t *testing.T, bin, extra string) (c *storageClient, sid string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	// A short home: the host's control socket path must fit a Unix socket name.
	root, err := os.MkdirTemp("", "dshui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	args := []string{"--home", home, "--layer", writeLayer(t, s19NoOpen)}
	if extra != "" {
		args = append(args, "--layer", writeLayer(t, extra))
	}
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, bin, append(args, "web")...)
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	c = storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))
	dir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var ws struct {
		ID string `json:"id"`
	}
	s19JSON(t, c, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	s19JSON(t, c, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"ui-host"}}, &created)
	return c, created.Session
}

// TestTerminalSurvivesAReload is the Stage 8.1 terminal scenario (TC-27).
//
// Given dsh web on a scratch home and a Go WebSocket client signed in as the owner,
// When the client opens a terminal, writes echo hi (and the shell's pid),
// disconnects, reattaches and then closes the terminal,
// Then the reattached screen restore holds hi and the pid line, the socket ends
// with 1000 on the close, and the shell process is gone.
// Cleanup: the host stops; the home is removed with the test's directory.
func TestTerminalSurvivesAReload(t *testing.T) {
	c, sid := uiHost(t)
	base := "/api/terminals/" + url.PathEscape(sid)
	if code, body := c.send(http.MethodPost, base, url.Values{"id": {"t1"}, "cols": {"100"}, "rows": {"30"}}, "application/json"); code/100 != 2 {
		t.Fatalf("creating the terminal answered %d: %s", code, body)
	}

	ws := uiDial(t, c, base+"/t1/socket")
	pidCmd := `echo "pid=$$"`
	if runtime.GOOS == "windows" {
		pidCmd = `echo "pid=$PID"`
	}
	ws.send(t, append([]byte{0}, "echo hi\r"+pidCmd+"\r"...))
	first := ws.readUntil(t, time.Minute, func(s string) bool { return uiPid.MatchString(s) })
	pid, _ := strconv.Atoi(uiPid.FindStringSubmatch(first)[1])
	if !pidAlive(t, pid) {
		t.Fatalf("the terminal's shell (pid %d) does not run while attached", pid)
	}
	ws.close()

	again := uiDial(t, c, base+"/t1/socket")
	restored := again.readUntil(t, 30*time.Second, func(s string) bool {
		return uiHiLine.MatchString(s) && strings.Contains(s, "pid="+strconv.Itoa(pid))
	})
	t.Logf("the reattached restore holds hi and pid=%d: %q", pid, restored)

	if code, body := c.send(http.MethodPost, base+"/t1/close", url.Values{}, "application/json"); code/100 != 2 {
		t.Fatalf("closing the terminal answered %d: %s", code, body)
	}
	if code := again.closeCode(t, 30*time.Second); code != 1000 {
		t.Errorf("the attached socket ended with %d on the close, want 1000", code)
	}
	goneWithin(t, pid, "the closed terminal's shell", 30*time.Second)
	var list []json.RawMessage
	code, body := c.send(http.MethodGet, base, nil, "application/json")
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list) != 0 {
		t.Errorf("the roster after the close answered %d: %s, want an empty list", code, body)
	}
}

// TestSettingsWriteNeedsTheCurrentVersion is the Stage 8.1 settings scenario.
//
// Given dsh web (reload on) on a scratch home and a setting written until the
// user layer is at its third version,
// When two PUTs carry that third version,
// Then the first succeeds with a new version and the second answers 409
// settings/conflict carrying that new version; the layer reads the first value.
// Cleanup: the host stops; the home is removed with the test's directory.
func TestSettingsWriteNeedsTheCurrentVersion(t *testing.T) {
	c, _ := uiHost(t)
	const path = "/api/settings/user"
	type answer struct {
		Code    string `json:"code"`
		Version string `json:"version"`
	}
	code, body := c.send(http.MethodGet, path, nil, "application/json")
	var read answer
	if code != http.StatusOK || json.Unmarshal(body, &read) != nil || read.Version == "" {
		t.Fatalf("reading the user layer answered %d: %s", code, body)
	}
	// tools.prompt's persona text is a live setting (dsh:"live").
	put := func(version, text string) (int, answer) {
		t.Helper()
		form := url.Values{"id": {"tools.prompt"}, "path": {"config.personaSuffix"}, "value": {strconv.Quote(text)}}
		req, err := http.NewRequestWithContext(c.ctx, http.MethodPut, c.origin+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("If-Match", `"`+version+`"`)
		code, body := c.do(req, "PUT "+path, "application/json")
		var a answer
		if err := json.Unmarshal(body, &a); err != nil {
			t.Fatalf("PUT %s answered %d: %s", path, code, body)
		}
		if code != http.StatusOK {
			t.Logf("PUT %s answered %d: %s", path, code, body)
		}
		return code, a
	}
	versions := []string{read.Version}
	for n := 1; len(versions) < 3; n++ {
		code, a := put(versions[len(versions)-1], "ui-scenario-"+strconv.Itoa(n))
		if code != http.StatusOK || a.Version == "" {
			t.Fatalf("write %d answered %d %+v", n, code, a)
		}
		versions = append(versions, a.Version)
	}
	third := versions[2]
	code, first := put(third, "ui-scenario-first")
	if code != http.StatusOK || first.Version == "" || first.Version == third {
		t.Fatalf("the first write on the third version answered %d %+v, want 200 with a new version", code, first)
	}
	code, second := put(third, "ui-scenario-second")
	if code != http.StatusConflict || second.Code != "settings/conflict" || second.Version != first.Version {
		t.Fatalf("the second write on the third version answered %d %+v, want 409 settings/conflict carrying %q", code, second, first.Version)
	}
	t.Logf("versions %q, then %q; the stale write was told %q", versions, first.Version, second.Version)
	if code, body = c.send(http.MethodGet, path, nil, "application/json"); code != http.StatusOK || !strings.Contains(string(body), "ui-scenario-first") || strings.Contains(string(body), "ui-scenario-second") {
		t.Errorf("the layer after the race answered %d: %s, want the first write's value", code, body)
	}
}

// TestRevocationReachesAnOpenPage is the Stage 8.1 policy scenario (DH-T-API-10).
//
// Given the testhook dsh web with host.testkit-share inserted, the owner's
// session and a guest holding the reader role on that session only,
// When the guest opens the session page and its live stream and the owner
// revokes the binding,
// Then the open stream ends with the revoked event and the guest's next request
// for the session page answers 403.
// Cleanup: the host stops; the home is removed.
func TestRevocationReachesAnOpenPage(t *testing.T) {
	c, sid := uiHostWith(t, dshBinary(t, "testhook"), "- insert:\n    - id: testkit-share\n      name: host.testkit-share\n")
	sharePath := "/testkit/share/" + url.PathEscape(sid)
	var cookie struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	var code int
	var body []byte
	// The share's routes mount once the tree loads the inserted item.
	pollUntil(time.Minute, 250*time.Millisecond, func() bool {
		code, body = c.send(http.MethodPost, sharePath, url.Values{}, "application/json")
		return code != http.StatusNotFound
	})
	if code != http.StatusOK || json.Unmarshal(body, &cookie) != nil || cookie.Value == "" {
		t.Fatalf("sharing the session answered %d: %s", code, body)
	}

	guest := &http.Client{}
	page := func() (int, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(c.ctx, http.MethodGet, c.origin+"/sessions/"+url.PathEscape(sid), nil)
		req.Header.Set("Accept", "text/html")
		req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
		resp, err := guest.Do(req)
		if err != nil {
			t.Fatalf("the guest's session page: %v", errors.Unwrap(err))
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, doc := page()
	m := s19Tab.FindStringSubmatch(html.UnescapeString(doc))
	if code != http.StatusOK || m == nil {
		t.Fatalf("the guest's session page answered %d with no tab id", code)
	}
	req, _ := http.NewRequestWithContext(c.ctx, http.MethodGet, c.origin+"/sessions/"+url.PathEscape(sid)+"/live?tab="+url.QueryEscape(m[1]), nil)
	req.Header.Set("Accept", "text/event-stream")
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	resp, err := guest.Do(req)
	if err != nil {
		t.Fatalf("the guest's live stream: %v", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the guest's live stream answered %d", resp.StatusCode)
	}
	events := make(chan string, 64)
	// The reader ends when the deferred Close of the body runs; the cleanup
	// waits for it by draining events until it is closed.
	t.Cleanup(func() {
		for range events {
		}
	})
	go func() {
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if e, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				events <- e
			}
		}
	}()

	var seen []string
	select {
	case e, ok := <-events:
		if !ok {
			t.Fatal("the guest's stream ended before its first event")
		}
		seen = append(seen, e)
	case <-time.After(30 * time.Second):
		t.Fatal("the guest's stream sent nothing within 30s")
	}
	if code, body := c.send(http.MethodDelete, sharePath, url.Values{}, "application/json"); code/100 != 2 {
		t.Fatalf("revoking the share answered %d: %s", code, body)
	}
	timeout := time.After(30 * time.Second)
wait:
	for {
		select {
		case e, ok := <-events:
			if !ok {
				t.Fatalf("the stream ended without the revoked event; it sent %q", seen)
			}
			seen = append(seen, e)
			if e == "revoked" {
				break wait
			}
		case <-timeout:
			t.Fatalf("no revoked event within 30s; the stream sent %q", seen)
		}
	}
	t.Logf("the open stream sent %q", seen)
	if code, _ := page(); code != http.StatusForbidden {
		t.Errorf("the guest's session page after the revocation answered %d, want 403", code)
	}
}

// uiSocket is a minimal RFC 6455 client: the scenarios import no product
// package, and only host/wsconn may import the WebSocket library.
type uiSocket struct {
	conn net.Conn
	r    *bufio.Reader
	buf  strings.Builder
	end  error
	code int
}

// uiDial opens path on c's host as a WebSocket with c's cookie and Origin.
func uiDial(t *testing.T, c *storageClient, path string) *uiSocket {
	t.Helper()
	u, err := url.Parse(c.origin)
	if err != nil || u.Scheme != "http" {
		t.Fatalf("the host's origin is not plain loopback http")
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(c.ctx, "tcp", u.Host)
	if err != nil {
		t.Fatalf("dialing the host: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	key := base64.StdEncoding.EncodeToString(raw)
	var cookies []string
	for _, ck := range c.http.Jar.Cookies(u) {
		cookies = append(cookies, ck.Name+"="+ck.Value)
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\nCookie: %s\r\n\r\n",
		path, u.Host, key, c.origin, strings.Join(cookies, "; "))
	s := &uiSocket{conn: conn, r: bufio.NewReader(conn)}
	resp, err := http.ReadResponse(s.r, nil)
	if err != nil {
		t.Fatalf("GET %s (upgrade): %v", path, err)
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		t.Fatalf("GET %s (upgrade) answered %d: %s", path, resp.StatusCode, body)
	}
	return s
}

// send writes one masked binary message.
func (s *uiSocket) send(t *testing.T, p []byte) {
	t.Helper()
	s.write(t, 0x2, p)
}

func (s *uiSocket) write(t *testing.T, op byte, p []byte) {
	t.Helper()
	hdr := []byte{0x80 | op}
	switch n := len(p); {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n < 1<<16:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	mask := make([]byte, 4)
	_, _ = rand.Read(mask)
	frame := append(hdr, mask...)
	for i, b := range p {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := s.conn.Write(frame); err != nil {
		t.Fatalf("writing to the socket: %v", err)
	}
}

// frame reads one frame, answering pings; it records a close frame's code.
func (s *uiSocket) frame(t *testing.T) ([]byte, error) {
	for {
		var h [2]byte
		if _, err := io.ReadFull(s.r, h[:]); err != nil {
			return nil, err
		}
		op, n := h[0]&0xf, uint64(h[1]&0x7f)
		switch n {
		case 126:
			var e [2]byte
			if _, err := io.ReadFull(s.r, e[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(e[:]))
		case 127:
			var e [8]byte
			if _, err := io.ReadFull(s.r, e[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(e[:])
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(s.r, p); err != nil {
			return nil, err
		}
		switch op {
		case 0x9:
			s.write(t, 0xA, p)
		case 0xA:
		case 0x8:
			s.code = 1005
			if len(p) >= 2 {
				s.code = int(binary.BigEndian.Uint16(p))
			}
			return nil, io.EOF
		default:
			return p, nil
		}
	}
}

// readUntil reads output until done holds for all of it, the escapes removed,
// or within passes.
func (s *uiSocket) readUntil(t *testing.T, within time.Duration, done func(string) bool) string {
	t.Helper()
	_ = s.conn.SetReadDeadline(time.Now().Add(within))
	for !done(plainText(s.buf.String())) {
		p, err := s.frame(t)
		if err != nil {
			t.Fatalf("the socket ended (%v, close %d) before the screen showed what was awaited:\n%s", err, s.code, plainText(s.buf.String()))
		}
		s.buf.Write(p)
	}
	return plainText(s.buf.String())
}

// closeCode reads until the host closes the socket and returns the close code.
func (s *uiSocket) closeCode(t *testing.T, within time.Duration) int {
	t.Helper()
	_ = s.conn.SetReadDeadline(time.Now().Add(within))
	for {
		if _, err := s.frame(t); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				t.Fatalf("the socket stayed open %s after the terminal closed", within)
			}
			return s.code
		}
	}
}

// close ends the client's side without a close handshake, as a reloading tab does.
func (s *uiSocket) close() { _ = s.conn.Close() }
