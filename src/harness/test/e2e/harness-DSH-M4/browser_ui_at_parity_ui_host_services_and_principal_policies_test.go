//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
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
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Stage 8.1 (implementation-plan.md) on the real dsh web: every scenario runs
// the dsh built from this checkout through the web kit's terminal host (the
// launch link is printed only on a character device), signs a plain loopback
// HTTP client in as the owner and drives the impl's routes: /api/terminals
// (host/routes/terminals, host/userterm, host/wsconn), /api/settings
// (host/routes/settings) and the testhook share's Grants policy (host/access).

var (
	uhpOuterT *testing.T
	// uhpBin is the release build of ./cmd/dsh; uhpHookBin adds the testhook tag,
	// which inserts host.testkit-share (boot/builtin/testhook_share.go).
	uhpBin, uhpHookBin string
	// uhpTermHost is internal/testkit/web/testdata/termhost.
	uhpTermHost string
)

const (
	uhpNoOpen   = "- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n"
	uhpShare    = "- insert:\n    - id: testkit-share\n      name: host.testkit-share\n"
	uhpSettings = "/api/settings/user"
)

var (
	uhpLaunchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	uhpFormToken  = regexp.MustCompile(`"X-DSH-Token":"([^"]+)"`)
	uhpTab        = regexp.MustCompile(`"X-Dsh-Tab":"([^"]+)"`)
	uhpControl    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
	uhpPid        = regexp.MustCompile(`pid=(\d+)`)
)

func uhpPlain(s string) string { return uhpControl.ReplaceAllString(s, "") }

// uhpRedact blanks launch tokens: a host's output is shown in failures.
func uhpRedact(s string) string {
	return regexp.MustCompile(`([?&]token=)[A-Za-z0-9_\-]+`).ReplaceAllString(s, "${1}REDACTED")
}

// --- the host and its owner client ----------------------------------------------

type uhpClient struct {
	ctx    context.Context
	http   *http.Client
	origin string
	token  string
}

func (c *uhpClient) request(method, path string, body io.Reader, accept string, hdr map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(c.ctx, method, c.origin+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en")
	if method != http.MethodGet {
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

// send is one owner request; a form, when given, is url-encoded.
func (c *uhpClient) send(method, path string, form url.Values) (int, []byte, error) {
	var body io.Reader
	hdr := map[string]string{}
	if form != nil {
		body = strings.NewReader(form.Encode())
		hdr["Content-Type"] = "application/x-www-form-urlencoded"
	}
	return c.request(method, path, body, "application/json", hdr)
}

// postJSON posts form and decodes the 2xx answer into out.
func (c *uhpClient) postJSON(path string, form url.Values, out any) error {
	code, body, err := c.send(http.MethodPost, path, form)
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("POST %s answered %d: %s", path, code, body)
	}
	return json.Unmarshal(body, out)
}

type uhpState struct {
	ctx    context.Context
	cancel context.CancelFunc
	root   string
	host   *launcher.Host
	c      *uhpClient
	sid    string
	other  string

	// terminal
	tbase  string
	ws     *uhpSocket
	pid    int
	screen string

	// settings
	versions      []string
	first, second uhpSettingsAnswer
	firstCode     int
	secondCode    int

	// policy
	share  string
	cookie http.Cookie
	events chan string
	seen   []string
	stream io.Closer
}

func (s *uhpState) close() {
	if s.ws != nil {
		s.ws.close()
	}
	if s.stream != nil {
		_ = s.stream.Close()
	}
	if s.host != nil {
		if err := s.host.Stop(); err != nil {
			uhpOuterT.Logf("stopping dsh web: %v", err)
		}
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.root != "" {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for range 40 { // a stopped host's files can stay locked briefly on Windows
			if os.RemoveAll(s.root) == nil {
				break
			}
			<-tick.C
		}
	}
}

// startHost runs bin web on a fresh short home (its control socket must fit a
// Unix socket name), signs the owner in and creates a workspace and a session.
func (s *uhpState) startHost(bin string, extra ...string) error {
	root, err := os.MkdirTemp("", "dshui")
	if err != nil {
		return err
	}
	s.root = root
	homeDir := filepath.Join(root, "home")
	var args []string
	for i, text := range append([]string{uhpNoOpen}, extra...) {
		p := filepath.Join(root, "layer"+strconv.Itoa(i)+".yaml")
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			return err
		}
		args = append(args, "--layer", p)
	}
	argv := append([]string{uhpTermHost, bin, "--home", homeDir}, args...)
	argv = append(argv, "web", "--port", "0", "--no-open")
	s.host = launcher.Spawn(uhpOuterT, launcher.Program{Argv: argv, Env: []string{"DSH_HOME=" + homeDir}})

	link := ""
	deadline := time.Now().Add(2 * time.Minute)
	for link == "" {
		link = uhpLaunchLink.FindString(uhpPlain(s.host.Stderr.String()))
		if link != "" {
			break
		}
		select {
		case <-s.host.Process.Exited():
			return fmt.Errorf("dsh web exited before printing its launch link:\n%s", uhpRedact(uhpPlain(s.host.Stdout.String()+s.host.Stderr.String())))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("dsh web printed no launch link within 2m:\n%s", uhpRedact(uhpPlain(s.host.Stderr.String())))
		}
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") {
		return fmt.Errorf("dsh web listens on %s, not IPv4 loopback", origin)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	s.c = &uhpClient{ctx: s.ctx, http: &http.Client{Jar: jar, Timeout: time.Minute}, origin: origin}
	code, body, err := s.c.request(http.MethodGet, link[len(origin):], nil, "text/html", nil)
	if err != nil {
		return errors.New("the launch-link exchange failed") // err quotes the token
	}
	m := uhpFormToken.FindStringSubmatch(html.UnescapeString(string(body)))
	if code != http.StatusOK || m == nil {
		return fmt.Errorf("the launch-link exchange answered %d with no form token", code)
	}
	s.c.token = m[1]

	dir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var ws struct {
		ID string `json:"id"`
	}
	if err := s.c.postJSON("/workspaces", url.Values{"path": {dir}}, &ws); err != nil {
		return err
	}
	s.sid, err = s.newSession(ws.ID, "uhp-1")
	if err != nil {
		return err
	}
	// A second session, in a workspace of its own, the policy never grants.
	dir2 := filepath.Join(root, "workspace2")
	if err := os.MkdirAll(dir2, 0o700); err != nil {
		return err
	}
	var ws2 struct {
		ID string `json:"id"`
	}
	if err := s.c.postJSON("/workspaces", url.Values{"path": {dir2}}, &ws2); err != nil {
		return err
	}
	if s.other, err = s.newSession(ws2.ID, "uhp-2"); err != nil {
		return err
	}
	if s.other == s.sid {
		return fmt.Errorf("the second session is the first (%s)", s.sid)
	}
	return nil
}

func (s *uhpState) newSession(workspace, requestID string) (string, error) {
	var created struct {
		Session string `json:"session"`
	}
	if err := s.c.postJSON("/sessions", url.Values{"workspace": {workspace}, "requestId": {requestID}}, &created); err != nil {
		return "", err
	}
	if created.Session == "" {
		return "", errors.New("creating a session answered no session id")
	}
	return created.Session, nil
}

// --- Scenario: Terminal survives a reload ---------------------------------------

func (s *uhpState) webForTerminals() error { return s.startHost(uhpBin) }

func (s *uhpState) opensTerminalAndWrites(cmd string) error {
	s.tbase = "/api/terminals/" + url.PathEscape(s.sid)
	code, body, err := s.c.send(http.MethodPost, s.tbase, url.Values{"id": {"t1"}, "cols": {"100"}, "rows": {"30"}})
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("creating the terminal answered %d: %s", code, body)
	}
	if s.ws, err = uhpDial(s.c, s.tbase+"/t1/socket"); err != nil {
		return err
	}
	pidCmd := `echo "pid=$$"`
	if runtime.GOOS == "windows" {
		pidCmd = `echo "pid=$PID"`
	}
	if err := s.ws.send(append([]byte{0}, cmd+"\r"+pidCmd+"\r"...)); err != nil {
		return err
	}
	out, err := s.ws.readUntil(time.Minute, func(t string) bool { return uhpPid.MatchString(t) })
	if err != nil {
		return err
	}
	s.pid, _ = strconv.Atoi(uhpPid.FindStringSubmatch(out)[1])
	if !uhpPidAlive(s.pid) {
		return fmt.Errorf("the terminal's shell (pid %d) does not run while attached", s.pid)
	}
	return nil
}

func (s *uhpState) disconnectsAndReattaches() error {
	s.ws.close() // no close handshake, as a reloading tab
	var err error
	if s.ws, err = uhpDial(s.c, s.tbase+"/t1/socket"); err != nil {
		return err
	}
	s.screen, err = s.ws.readUntil(30*time.Second, func(t string) bool {
		return strings.Contains(t, "pid="+strconv.Itoa(s.pid))
	})
	return err
}

func (s *uhpState) restoreContains(text string) error {
	line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(text) + `[ \t\r]*$`)
	if !line.MatchString(s.screen) {
		return fmt.Errorf("the reattached restore has no line %q (the echoed output):\n%s", text, s.screen)
	}
	return nil
}

func (s *uhpState) shellStillRunning() error {
	if !uhpPidAlive(s.pid) {
		return fmt.Errorf("the terminal's shell (pid %d) did not survive the reload", s.pid)
	}
	return nil
}

func (s *uhpState) ownerClosesTerminal() error {
	code, body, err := s.c.send(http.MethodPost, s.tbase+"/t1/close", url.Values{})
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("closing the terminal answered %d: %s", code, body)
	}
	return nil
}

func (s *uhpState) socketEndsWith(want int) error {
	got, err := s.ws.closeCode(30 * time.Second)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the attached socket ended with %d on the close, want %d", got, want)
	}
	return nil
}

func (s *uhpState) noChildLeft() error {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); <-tick.C {
		if !uhpPidAlive(s.pid) {
			return nil
		}
	}
	return fmt.Errorf("the closed terminal's shell (pid %d) still runs 30s later", s.pid)
}

func (s *uhpState) rosterEmpty() error {
	code, body, err := s.c.send(http.MethodGet, s.tbase, nil)
	if err != nil {
		return err
	}
	var list []json.RawMessage
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list) != 0 {
		return fmt.Errorf("the roster after the close answered %d: %s, want an empty list", code, body)
	}
	return nil
}

// --- Scenario: Settings write needs the current version -------------------------

type uhpSettingsAnswer struct {
	Code    string `json:"code"`
	Version string `json:"version"`
}

func (s *uhpState) webWithSQLite() error {
	if err := s.startHost(uhpBin); err != nil {
		return err
	}
	// The host's store is modernc SQLite: its database file carries the format header.
	db := home.New(filepath.Join(s.root, "home")).DB()
	head := make([]byte, 16)
	f, err := os.Open(db)
	if err != nil {
		return fmt.Errorf("the host's SQLite database: %w", err)
	}
	defer f.Close()
	if _, err := io.ReadFull(f, head); err != nil || !bytes.Equal(head, []byte("SQLite format 3\x00")) {
		return fmt.Errorf("%s is not a SQLite database (%v)", db, err)
	}
	return nil
}

// put writes tools.prompt's persona suffix, a live setting, on version.
func (s *uhpState) put(version, text string) (int, uhpSettingsAnswer, error) {
	form := url.Values{"id": {"tools.prompt"}, "path": {"config.personaSuffix"}, "value": {strconv.Quote(text)}}
	code, body, err := s.c.request(http.MethodPut, uhpSettings, strings.NewReader(form.Encode()), "application/json",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "If-Match": `"` + version + `"`})
	var a uhpSettingsAnswer
	if err == nil {
		if jerr := json.Unmarshal(body, &a); jerr != nil {
			err = fmt.Errorf("PUT %s answered %d: %s", uhpSettings, code, body)
		}
	}
	return code, a, err
}

func (s *uhpState) layerAtVersion(n int) error {
	code, body, err := s.c.send(http.MethodGet, uhpSettings, nil)
	if err != nil {
		return err
	}
	var read uhpSettingsAnswer
	if code != http.StatusOK || json.Unmarshal(body, &read) != nil || read.Version == "" {
		return fmt.Errorf("reading the user layer answered %d: %s", code, body)
	}
	s.versions = []string{read.Version}
	for i := 1; len(s.versions) < n; i++ {
		code, a, err := s.put(s.versions[len(s.versions)-1], "uhp-"+strconv.Itoa(i))
		if err != nil {
			return err
		}
		if code != http.StatusOK || a.Version == "" || a.Version == s.versions[len(s.versions)-1] {
			return fmt.Errorf("write %d answered %d %+v, want 200 with a new version", i, code, a)
		}
		s.versions = append(s.versions, a.Version)
	}
	return nil
}

func (s *uhpState) twoPutsCarry(n int) error {
	v := s.versions[n-1]
	var err error
	if s.firstCode, s.first, err = s.put(v, "uhp-first"); err != nil {
		return err
	}
	s.secondCode, s.second, err = s.put(v, "uhp-second")
	return err
}

func (s *uhpState) firstSucceeds() error {
	stale := s.versions[len(s.versions)-1]
	if s.firstCode != http.StatusOK || s.first.Version == "" || s.first.Version == stale {
		return fmt.Errorf("the first PUT on %q answered %d %+v, want 200 with a new version", stale, s.firstCode, s.first)
	}
	return nil
}

func (s *uhpState) secondConflicts(status int, code string) error {
	if s.secondCode != status || s.second.Code != code || s.second.Version != s.first.Version {
		return fmt.Errorf("the second PUT answered %d %+v, want %d %s carrying %q", s.secondCode, s.second, status, code, s.first.Version)
	}
	return nil
}

func (s *uhpState) layerHoldsFirst() error {
	code, body, err := s.c.send(http.MethodGet, uhpSettings, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK || !strings.Contains(string(body), "uhp-first") || strings.Contains(string(body), "uhp-second") {
		return fmt.Errorf("the layer after the race answered %d: %s, want the first PUT's value only", code, body)
	}
	return nil
}

// --- Scenario: Revocation reaches an open page ----------------------------------

func (s *uhpState) webWithShare() error { return s.startHost(uhpHookBin, uhpShare) }

func (s *uhpState) principalWithPolicy() error {
	s.share = "/testkit/share/" + url.PathEscape(s.sid)
	var code int
	var body []byte
	var err error
	// The share's routes mount once the tree loads the inserted item.
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(time.Minute); ; <-tick.C {
		if code, body, err = s.c.send(http.MethodPost, s.share, url.Values{}); err != nil {
			return err
		}
		if code != http.StatusNotFound || time.Now().After(end) {
			break
		}
	}
	var ck struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &ck) != nil || ck.Value == "" {
		return fmt.Errorf("granting the policy answered %d: %s", code, body)
	}
	s.cookie = http.Cookie{Name: ck.Name, Value: ck.Value}
	return nil
}

// guest is one request as the principal: its cookie only, no owner jar.
func (s *uhpState) guest(path, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, s.c.origin+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.AddCookie(&s.cookie)
	return (&http.Client{}).Do(req)
}

func (s *uhpState) page(sid string) (int, string, error) {
	resp, err := s.guest("/sessions/"+url.PathEscape(sid), "text/html")
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func (s *uhpState) refusedOther() error {
	code, _, err := s.page(s.other)
	if err != nil {
		return err
	}
	if code != http.StatusForbidden {
		return fmt.Errorf("the principal's page for an ungranted session answered %d, want 403", code)
	}
	return nil
}

func (s *uhpState) pageAndStreamOpen() error {
	code, doc, err := s.page(s.sid)
	if err != nil {
		return err
	}
	m := uhpTab.FindStringSubmatch(html.UnescapeString(doc))
	if code != http.StatusOK || m == nil {
		return fmt.Errorf("the principal's session page answered %d with no tab id: %.600s", code, doc)
	}
	resp, err := s.guest("/sessions/"+url.PathEscape(s.sid)+"/live?tab="+url.QueryEscape(m[1]), "text/event-stream")
	if err != nil {
		return err
	}
	s.stream = resp.Body
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the principal's live stream answered %d", resp.StatusCode)
	}
	s.events = make(chan string, 64)
	go func() {
		defer close(s.events)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if e, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				s.events <- e
			}
		}
	}()
	select {
	case e, ok := <-s.events:
		if !ok {
			return errors.New("the principal's stream ended before its first event")
		}
		s.seen = append(s.seen, e)
		return nil
	case <-time.After(30 * time.Second):
		return errors.New("the principal's stream sent nothing within 30s")
	}
}

func (s *uhpState) ownerRevokes() error {
	code, body, err := s.c.send(http.MethodDelete, s.share, url.Values{})
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("revoking the policy answered %d: %s", code, body)
	}
	return nil
}

func (s *uhpState) streamReceives(event string) error {
	timeout := time.After(30 * time.Second)
	for {
		select {
		case e, ok := <-s.events:
			if !ok {
				return fmt.Errorf("the stream ended without a %q event; it sent %q", event, s.seen)
			}
			s.seen = append(s.seen, e)
			if e == event {
				return nil
			}
		case <-timeout:
			return fmt.Errorf("no %q event within 30s; the stream sent %q", event, s.seen)
		}
	}
}

func (s *uhpState) nextRequestReturns(want int) error {
	code, _, err := s.page(s.sid)
	if err != nil {
		return err
	}
	if code != want {
		return fmt.Errorf("the principal's session page after the revocation answered %d, want %d", code, want)
	}
	return nil
}

// --- helpers -------------------------------------------------------------------

// uhpPidAlive reports whether pid runs, through the platform's own listing.
func uhpPidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	id := strconv.Itoa(pid)
	if runtime.GOOS == "windows" {
		out, _ := exec.Command("tasklist", "/FI", "PID eq "+id, "/NH").Output()
		return strings.Contains(string(out), " "+id+" ")
	}
	return exec.Command("kill", "-0", id).Run() == nil
}

// uhpSocket is a minimal RFC 6455 client over loopback: the suite drives the
// host's WebSocket exactly as a browser tab does, with the owner's cookie.
type uhpSocket struct {
	conn net.Conn
	r    *bufio.Reader
	buf  strings.Builder
	code int
}

func uhpDial(c *uhpClient, path string) (*uhpSocket, error) {
	u, err := url.Parse(c.origin)
	if err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(c.ctx, "tcp", u.Host)
	if err != nil {
		return nil, fmt.Errorf("dialing the host: %w", err)
	}
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	key := base64.StdEncoding.EncodeToString(raw)
	var cookies []string
	for _, ck := range c.http.Jar.Cookies(u) {
		cookies = append(cookies, ck.Name+"="+ck.Value)
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\nCookie: %s\r\n\r\n",
		path, u.Host, key, c.origin, strings.Join(cookies, "; "))
	s := &uhpSocket{conn: conn, r: bufio.NewReader(conn)}
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	resp, err := http.ReadResponse(s.r, nil)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("GET %s (upgrade): %w", path, err)
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		conn.Close()
		return nil, fmt.Errorf("GET %s (upgrade) answered %d: %s", path, resp.StatusCode, body)
	}
	return s, nil
}

func (s *uhpSocket) send(p []byte) error { return s.write(0x2, p) }

func (s *uhpSocket) write(op byte, p []byte) error {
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
	_, err := s.conn.Write(frame)
	return err
}

// frame reads one data frame, answering pings; a close frame records its code
// and ends the read with io.EOF.
func (s *uhpSocket) frame() ([]byte, error) {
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
			if err := s.write(0xA, p); err != nil {
				return nil, err
			}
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

// readUntil reads screen output until done holds of all of it, escapes removed.
func (s *uhpSocket) readUntil(within time.Duration, done func(string) bool) (string, error) {
	_ = s.conn.SetReadDeadline(time.Now().Add(within))
	for !done(uhpPlain(s.buf.String())) {
		p, err := s.frame()
		if err != nil {
			return "", fmt.Errorf("the socket ended (%v, close %d) before the screen showed what was awaited:\n%s", err, s.code, uhpPlain(s.buf.String()))
		}
		s.buf.Write(p)
	}
	return uhpPlain(s.buf.String()), nil
}

// closeCode reads until the host closes the socket and returns the close code.
func (s *uhpSocket) closeCode(within time.Duration) (int, error) {
	_ = s.conn.SetReadDeadline(time.Now().Add(within))
	for {
		if _, err := s.frame(); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return 0, fmt.Errorf("the socket stayed open %s after the terminal closed", within)
			}
			return s.code, nil
		}
	}
}

func (s *uhpSocket) close() { _ = s.conn.Close() }

// --- wiring --------------------------------------------------------------------

func InitializeScenario_browser_ui_at_parity_ui_host_services_and_principal_policies(ctx *godog.ScenarioContext) {
	s := &uhpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = uhpState{}
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if err != nil && s.host != nil {
			uhpOuterT.Logf("dsh web output:\n%s", uhpRedact(uhpPlain(s.host.Stdout.String()+s.host.Stderr.String())))
		}
		s.close()
		return c, nil
	})

	ctx.Step(`^dsh web on a temp home and a Go WebSocket client signed in as the owner$`, s.webForTerminals)
	ctx.Step(`^the client opens a terminal and writes "([^"]+)"$`, s.opensTerminalAndWrites)
	ctx.Step(`^the client disconnects and reattaches to the terminal$`, s.disconnectsAndReattaches)
	ctx.Step(`^the reattached screen restore contains "([^"]+)"$`, s.restoreContains)
	ctx.Step(`^the terminal's shell is still running$`, s.shellStillRunning)
	ctx.Step(`^the owner closes the terminal$`, s.ownerClosesTerminal)
	ctx.Step(`^the attached socket ends with close code (\d+)$`, s.socketEndsWith)
	ctx.Step(`^the terminal leaves no child process$`, s.noChildLeft)
	ctx.Step(`^the session lists no terminal$`, s.rosterEmpty)

	ctx.Step(`^dsh web on a temp home with its modernc SQLite store and a client signed in as the owner$`, s.webWithSQLite)
	ctx.Step(`^the user settings layer is at version (\d+)$`, s.layerAtVersion)
	ctx.Step(`^two PUTs carry version (\d+)$`, s.twoPutsCarry)
	ctx.Step(`^the first PUT succeeds with a new version$`, s.firstSucceeds)
	ctx.Step(`^the second PUT returns (\d+) "([^"]+)" with the new version$`, s.secondConflicts)
	ctx.Step(`^the user settings layer holds the first PUT's value$`, s.layerHoldsFirst)

	ctx.Step(`^dsh web with the testkit share on a temp home and a client signed in as the owner$`, s.webWithShare)
	ctx.Step(`^a non-owner principal with a policy granting one session$`, s.principalWithPolicy)
	ctx.Step(`^the principal is refused a session the policy does not grant$`, s.refusedOther)
	ctx.Step(`^the principal has the granted session's page and its SSE stream open$`, s.pageAndStreamOpen)
	ctx.Step(`^the owner revokes the policy$`, s.ownerRevokes)
	ctx.Step(`^the stream receives a "([^"]+)" event$`, s.streamReceives)
	ctx.Step(`^the principal's next request for the session page returns (\d+)$`, s.nextRequestReturns)
}

func TestE2E_browser_ui_at_parity_ui_host_services_and_principal_policies(t *testing.T) {
	uhpOuterT = t
	// Build here, on t's own goroutine: launcher.Build fails t directly.
	mod := filepath.Join("..", "..", "..")
	uhpBin = launcher.Build(t, mod, "./cmd/dsh")
	uhpHookBin = launcher.Build(t, mod, "./cmd/dsh", "testhook")
	uhpTermHost = launcher.Build(t, mod, "./internal/testkit/web/testdata/termhost")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_ui_host_services_and_principal_policies,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_ui_host_services_and_principal_policies.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("UI host services and principal policies scenarios failed")
	}
}
