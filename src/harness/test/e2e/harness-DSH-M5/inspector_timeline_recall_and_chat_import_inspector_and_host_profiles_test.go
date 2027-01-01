//go:build e2e

package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect/profile"
)

// The e2e suite of Stage 9.1 (x.inspect and its profile route). The command runner,
// the clean checkout and the step trace are mcrSuite's and mcrTrace's, the
// scenario's testing.TB is pfoTB, the browser is lssHost's.

const (
	ihpFeature = "inspector_timeline_recall_and_chat_import_inspector_and_host_profiles.feature"
	ihpKeyRef  = "secret://dshtest/inspect-e2e"
	ihpMasked  = "***"
)

var (
	ihpSuite *mcrSuite
	// ihpRow is one line of the page of outbound requests: its number, status, time
	// and address.
	ihpRow = regexp.MustCompile(`<tr data-exchange="(\d+)" data-status="(\d+)"><td>(\d\d:\d\d:\d\d\.\d{3}Z)</td>.*?<a href="[^"]*">([^<]*)</a>`)
	ihpArg = regexp.MustCompile(`'[^']*'|\S+`)
)

type ihpPeer struct{ p access.Principal }

func (p ihpPeer) ID() string                  { return p.p.ID }
func (p ihpPeer) Principal() access.Principal { return p.p }
func (ihpPeer) Context() context.Context      { return context.Background() }
func (p ihpPeer) FormToken() string           { return "form-" + p.p.Kind }

// ihpHostTB is the TB of the built host, whose log must show neither its sign-in
// link nor the model key.
type ihpHostTB struct {
	lssHostTB
	key string
}

func (t ihpHostTB) Logf(f string, a ...any) {
	t.lssHostTB.Logf("%s", strings.ReplaceAll(fmt.Sprintf(f, a...), t.key, "<key>"))
}

// ihpApp is the shipped inspector components on a real listener's mode and a route
// table whose requests come from who.
type ihpApp struct {
	*lssHost
	out *egress.Service
	who access.Principal
}

func ihpStart(tb *pfoTB, cfg listen.Config, want listen.Mode) *ihpApp {
	a := &ihpApp{who: access.OwnerPrincipal(), out: egress.New(egress.Config{})}
	tb.Cleanup(a.out.CloseIdleConnections)
	root := cordis.New()
	root.Loggers().ClearExporters()
	tb.Cleanup(root.Dispose)
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return a.origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return ihpPeer{a.who}, true }})
	srv := httptest.NewServer(routes)
	tb.Cleanup(srv.Close)
	a.lssHost = &lssHost{tb: tb, origin: srv.URL, client: lssClient(tb)}

	mount := func(f *cordis.Fiber, err error) {
		lssOK(err)
		lssOK(f.Wait())
	}
	cfg.Port = new(uint16(0))
	mount(root.Use(listen.Component, cfg))
	mount(root.Apply("services", func(ctx *cordis.Context) error {
		_, err := web.Key.Provide(ctx, routes)
		_, err2 := egress.Key.Provide(ctx, a.out)
		_, err3 := secret.Key.Provide(ctx, secret.NewStore())
		return errors.Join(err, err2, err3)
	}))
	mount(root.Use(inspect.TreeComponent, inspect.TreeConfig{}))
	mount(root.Use(inspect.HTTPComponent, inspect.HTTPConfig{}))
	mount(root.Use(profile.Component, profile.Config{Enabled: true}))
	var mode listen.Mode
	mount(root.Apply("mode", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err == nil {
			mode = l.Mode()
		}
		return err
	}, listen.Key.Name()))
	if mode != want {
		tb.Fatalf("the listener's mode is %v, want %v", mode, want)
	}
	return a
}

// as sends one request as who.
func (a *ihpApp) as(who access.Principal, method, path, accept string) (int, string) {
	a.who = who
	return a.ask(web.Page, method, path, accept, lssUser{token: ihpPeer{who}.FormToken()}, nil)
}

// ihpProvider is an HTTP server on 127.0.0.1 that keeps the path and the
// Authorization value of each request it answers.
type ihpProvider struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
	sent  []string
}

func ihpServe(tb *pfoTB, contentType, answer string) *ihpProvider {
	p := &ihpProvider{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		p.mu.Lock()
		p.paths, p.sent = append(p.paths, r.URL.Path), append(p.sent, r.Header.Get("Authorization"))
		p.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, answer)
	}))
	tb.Cleanup(p.Close)
	if !strings.HasPrefix(p.URL, "http://127.0.0.1:") {
		tb.Fatalf("the test's server is at %s, not on 127.0.0.1", p.URL)
	}
	return p
}

func (p *ihpProvider) received() (paths, sent []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.paths), slices.Clone(p.sent)
}

// ihpSend sends one GET through a client of svc, whose observers see it.
func ihpSend(tb *pfoTB, svc *egress.Service, dest, path, authorization string) {
	c := lssMust(svc.Client("model-request", permit.New(tb, "model-request", dest), egress.Options{}))
	req := lssMust(http.NewRequest(http.MethodGet, dest+path, nil))
	req.Header.Set("Authorization", authorization)
	resp := lssMust(c.Do(req))
	defer resp.Body.Close()
	lssMust(io.Copy(io.Discard, resp.Body))
	if resp.StatusCode != http.StatusOK {
		tb.Fatalf("the server answered %d", resp.StatusCode)
	}
}

// ihpReply is what one request of a principal who is not the owner got.
type ihpReply struct {
	line, body string
	code       int
}

type ihpState struct {
	tb *pfoTB

	rec *inspect.Recorder
	got []inspect.Exchange

	app      *ihpApp
	code     int
	body     string
	provider *ihpProvider
	replies  []ihpReply

	root         string
	key          string
	host         *lssHost
	owner        lssUser
	begun, ended time.Time
	row          []string
	page, detail string

	dir  string
	runs []mcrRun
}

// ---- Credentials masked before storage ----

func (s *ihpState) recorded(header, query string) error {
	return s.tb.run(func() {
		name, value, _ := strings.Cut(header, ": ")
		req := lssMust(http.NewRequest(http.MethodGet, "https://api.example/v1"+query, nil))
		req.Header.Set(name, value)
		s.rec = inspect.NewRecorder(inspect.Options{})
		answered := s.rec.Observe("model-request", req)
		s.get()
		answered(&http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil)
		if req.Header.Get(name) != value || req.URL.RawQuery != query[1:] {
			s.tb.Error("recording changed the request itself")
		}
	})
}

func (s *ihpState) get() {
	recent := s.rec.Recent(1)
	if len(recent) != 1 {
		s.tb.Fatalf("the recorder holds %d requests, want 1", len(recent))
	}
	e, ok := s.rec.Get(recent[0].ID)
	if !ok {
		s.tb.Fatalf("Get(%d) finds nothing", recent[0].ID)
	}
	s.got = append(s.got, e)
}

func (s *ihpState) getReturns(string) error {
	return s.tb.run(func() {
		s.get()
		if s.got[0].Status != 0 || s.got[1].Status != http.StatusOK {
			s.tb.Errorf("statuses %d and %d, want 0 before the answer and 200 after", s.got[0].Status, s.got[1].Status)
		}
	})
}

func (s *ihpState) bothMasked(a, b, masked string) error {
	return s.tb.run(func() {
		for _, e := range s.got {
			s.holdsNeither(e, a, b)
			u := lssMust(url.Parse(e.URL))
			if v := e.RequestHeader["Authorization"]; !slices.Equal(v, []string{masked}) || u.Query().Get("api_key") != masked {
				s.tb.Errorf("stored Authorization %q and URL %s, want both %s", v, e.URL, masked)
			}
		}
	})
}

func (s *ihpState) holdsNeither(e inspect.Exchange, raw ...string) {
	text := string(lssMust(json.Marshal(e)))
	for _, r := range raw {
		if strings.Contains(text, r) {
			s.tb.Errorf("the stored request holds %q: %s", r, text)
		}
	}
}

// ---- Profile refused on a remote host ----

func (s *ihpState) remoteHost(public string) error {
	return s.tb.run(func() { s.app = ihpStart(s.tb, listen.Config{PublicURL: public}, listen.Remote) })
}

func ihpCPU(seconds int) string {
	return fmt.Sprintf("%s?kind=cpu&seconds=%d", inspect.ProfilePath, seconds)
}

func (s *ihpState) cpuProfile(seconds int) error {
	return s.tb.run(func() {
		s.code, s.body = s.app.as(access.OwnerPrincipal(), http.MethodGet, ihpCPU(seconds), "application/json")
	})
}

func (s *ihpState) failsWith(reason string) error {
	if s.code != http.StatusForbidden || !strings.Contains(s.body, strconv.Quote(reason)) {
		return fmt.Errorf("the profile request answered %d %.300q, want 403 and %s", s.code, s.body, reason)
	}
	return nil
}

func (s *ihpState) localProfile(seconds int) error {
	return s.tb.run(func() {
		a := ihpStart(s.tb, listen.Config{}, listen.Local)
		begun := time.Now()
		code, body := a.as(access.OwnerPrincipal(), http.MethodGet, ihpCPU(seconds), "application/json")
		if took := time.Since(begun); code != http.StatusOK || took < time.Duration(seconds)*time.Second {
			s.tb.Fatalf("a local host answered %d after %s: %.300q", code, took, body)
		}
		raw := lssMust(io.ReadAll(lssMust(gzip.NewReader(strings.NewReader(body)))))
		// A CPU profile names its sample types in the string table.
		if !bytes.Contains(raw, []byte("samples")) || !bytes.Contains(raw, []byte("nanoseconds")) {
			s.tb.Errorf("%d bytes are no CPU pprof", len(raw))
		}
	})
}

// ---- Non-owner cannot inspect ----

var ihpRoutes = [][2]string{
	{http.MethodGet, inspect.IndexPath}, {http.MethodGet, inspect.TreePath}, {http.MethodGet, inspect.HTTPPath},
	{http.MethodGet, inspect.HTTPPath + "?id=1"}, {http.MethodGet, inspect.ProfilePath + "?kind=heap"}, {http.MethodPost, inspect.ClearPath},
}

func (s *ihpState) everyRoute() error {
	return s.tb.run(func() {
		s.app = ihpStart(s.tb, listen.Config{}, listen.Local)
		s.provider = ihpServe(s.tb, "text/plain", "ok")
		ihpSend(s.tb, s.app.out, s.provider.URL, "/v1", "Bearer abc")
	})
}

func (s *ihpState) nonOwners(table *godog.Table) error {
	return s.tb.run(func() {
		for _, r := range table.Rows[1:] {
			who := access.Principal{Kind: r.Cells[0].Value, ID: "p1"}
			for _, route := range ihpRoutes {
				code, body := s.app.as(who, route[0], route[1], "text/html")
				line := fmt.Sprintf("%s %s as %s answered %d", route[0], route[1], who.Kind, code)
				fmt.Printf("    | %s\n", line)
				s.replies = append(s.replies, ihpReply{line: line, body: body, code: code})
			}
		}
	})
}

func (s *ihpState) allRefused() error {
	if want := 2 * len(ihpRoutes); len(s.replies) != want {
		return fmt.Errorf("%d requests were made, want %d", len(s.replies), want)
	}
	var errs []error
	for _, r := range s.replies {
		if r.code != http.StatusForbidden || strings.Contains(r.body, "data-fiber") || strings.Contains(r.body, s.provider.URL) || strings.HasPrefix(r.body, "\x1f\x8b") {
			errs = append(errs, fmt.Errorf("%s, want 403 and nothing shown: %.300q", r.line, r.body))
		}
	}
	return errors.Join(errs...)
}

func (s *ihpState) ownerServed() error {
	return s.tb.run(func() {
		shows := map[string]string{inspect.TreePath: "data-fiber", inspect.HTTPPath: s.provider.URL, inspect.HTTPPath + "?id=1": s.provider.URL}
		for _, route := range ihpRoutes {
			code, body := s.app.as(access.OwnerPrincipal(), route[0], route[1], "text/html")
			if code >= http.StatusBadRequest || !strings.Contains(body, shows[route[1]]) {
				s.tb.Errorf("%s %s as the owner answered %d: %.300q", route[0], route[1], code, body)
			}
		}
	})
}

// ---- Outbound request to a loopback server is captured masked ----

func (s *ihpState) loopbackServer() error {
	return s.tb.run(func() { s.provider = ihpServe(s.tb, "text/plain", "ok") })
}

func (s *ihpState) sentCaptured(authorization, path string) error {
	return s.tb.run(func() {
		svc := egress.New(egress.Config{})
		s.tb.Cleanup(svc.CloseIdleConnections)
		s.rec = inspect.NewRecorder(inspect.Options{})
		s.tb.Cleanup(svc.Attach(s.rec.Observe))
		ihpSend(s.tb, svc, s.provider.URL, path, authorization)
	})
}

func (s *ihpState) oneEntry(path, method string, status int) error {
	s.got = s.rec.Recent(10)
	if len(s.got) != 1 {
		return fmt.Errorf("Recent(10) holds %d entries, want 1", len(s.got))
	}
	if e := s.got[0]; e.URL != s.provider.URL+path || e.Method != method || e.Status != status {
		return fmt.Errorf("the entry is %s %s %d, want %s %s%s %d", e.Method, e.URL, e.Status, method, s.provider.URL, path, status)
	}
	return nil
}

func (s *ihpState) entryMasked(header, masked, a, b string) error {
	return s.tb.run(func() {
		if v := s.got[0].RequestHeader[header]; !slices.Equal(v, []string{masked}) {
			s.tb.Errorf("the entry's %s is %q, want %s", header, v, masked)
		}
		s.holdsNeither(s.got[0], a, b)
	})
}

func (s *ihpState) receivedUnchanged(authorization string) error {
	if _, sent := s.provider.received(); !slices.Equal(sent, []string{authorization}) {
		return fmt.Errorf("the server received Authorization %q, want one %q", sent, authorization)
	}
	return nil
}

// ---- The built host lists its own keyed model request masked ----

func (s *ihpState) inspectHome(string) error {
	return s.tb.run(func() {
		// The home holds the host's control socket, whose path must stay short.
		s.root = temphome.Short(s.tb)
		lssOK(home.Ensure(home.New(s.root)))
	})
}

func (s *ihpState) keyedRoute(string) error {
	return s.tb.run(func() {
		s.provider = ihpServe(s.tb, "text/event-stream", tkmodel.ChatText("noted").Body)
		s.key = "inspect-" + rand.Text()
		store := secret.NewStore(file.New(home.New(s.root).Secrets(), file.Options{}))
		lssMust(store.Set(context.Background(), secret.MustParse(ihpKeyRef), secret.NewValue(s.key), ""))

		bundle := lssMust(os.ReadFile(filepath.Join(ihpSuite.root, "src", "harness", "internal", "boot", "profile", "bundles", "x.inspect.yml")))
		temphome.UserLayer(s.tb, s.root, string(bundle)+"- id: x.inspect\n  disabled: false\n"+
			tkmodel.TwoRouteLayer("sonnet", "local", "m-1", s.provider.URL+"/v1", ihpKeyRef))
	})
}

func (s *ihpState) builtHost(string) error {
	return s.tb.run(func() {
		proc := launcher.Spawn(ihpHostTB{lssHostTB{s.tb}, s.key}, launcher.Program{
			Argv: []string{dshbin.Program(s.tb, webkit.TermHost), dshbin.Path(s.tb), "--home", s.root, "web", "--port", "0", "--no-open"},
			Env:  []string{"DSH_HOME=" + s.root},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		link := ""
		if err := procwait.Poll(ctx, func() bool {
			link = lssLaunchLink.FindString(lssControls.ReplaceAllString(proc.Stderr.String(), ""))
			return link != "" || lssClosed(proc.Process.Exited())
		}); err != nil || link == "" {
			s.tb.Fatalf("dsh web printed no launch link (exited %v): %v", lssClosed(proc.Process.Exited()), err)
		}
		origin, _, _ := strings.Cut(link, "/?token=")
		s.host = &lssHost{tb: s.tb, root: s.root, origin: origin, client: lssClient(s.tb)}

		resp := lssMust(s.host.client.Get(link))
		resp.Body.Close()
		name := auth.CookieName(origin)
		i := slices.IndexFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == name })
		if i < 0 {
			s.tb.Fatalf("the launch link answered %d and set no cookie %s", resp.StatusCode, name)
		}
		s.owner = lssUser{ck: &http.Cookie{Name: name, Value: resp.Cookies()[i].Value}}
		m := lssPageToken.FindStringSubmatch(s.host.page("/", s.owner))
		if m == nil {
			s.tb.Fatal("the owner's page carries no form token")
		}
		s.owner.token = m[1]
	})
}

func (s *ihpState) oneTurn(pagePath string) error {
	return s.tb.run(func() {
		s.begun = time.Now().UTC().Truncate(time.Millisecond)
		code, body := s.host.change(http.MethodPost, "/sessions", s.owner,
			url.Values{"workspace": {s.host.workspace(s.owner)}, "route": {"local"}, "model": {"m-1"}, "requestId": {"ihp-session"}})
		var created struct{ Session string }
		if err := json.Unmarshal([]byte(body), &created); code/100 != 2 || err != nil || created.Session == "" {
			s.tb.Fatalf("creating the session: %d %s", code, body)
		}
		if code, body := s.host.change(http.MethodPost, "/sessions/"+url.PathEscape(created.Session)+"/prompt", s.owner,
			url.Values{"text": {"Say noted."}, "requestId": {"ihp-turn"}}); code/100 != 2 {
			s.tb.Fatalf("the prompt: %d %s", code, body)
		}
		var rows [][]string
		if !lssSoon(func() bool {
			s.page = s.host.page(pagePath, s.owner)
			// Only this server's answered requests; the host may ask others.
			rows = slices.DeleteFunc(ihpRow.FindAllStringSubmatch(s.page, -1), func(m []string) bool {
				return !strings.HasPrefix(m[4], s.provider.URL+"/") || m[2] == "0"
			})
			return len(rows) > 0
		}) {
			s.tb.Fatalf("%s lists no answered request to %s", pagePath, s.provider.URL)
		}
		s.ended = time.Now().UTC()
		if len(rows) != 1 {
			s.tb.Fatalf("%s lists %d requests to %s, want 1", pagePath, len(rows), s.provider.URL)
		}
		s.row = rows[0]
		s.detail = s.host.page(pagePath+"?id="+s.row[1], s.owner)
	})
}

// keyReceived never prints what the server received: it holds the key.
func (s *ihpState) keyReceived() error {
	paths, sent := s.provider.received()
	if !slices.Equal(paths, []string{"/v1/chat/completions"}) {
		return fmt.Errorf("the server received %q, want one model request", paths)
	}
	if sent[0] != "Bearer "+s.key {
		return errors.New("the server received the request without the key unchanged")
	}
	return nil
}

func (s *ihpState) pageLists(status int) error {
	if s.row[2] != strconv.Itoa(status) || s.row[4] != s.provider.URL+"/v1/chat/completions" {
		return fmt.Errorf("the page lists %q, want %s/v1/chat/completions with status %d", s.row[1:], s.provider.URL, status)
	}
	at, err := time.Parse("15:04:05.000Z", s.row[3])
	if err != nil {
		return err
	}
	day := s.begun.Truncate(24 * time.Hour)
	at = day.Add(at.Sub(at.Truncate(24 * time.Hour)))
	if at.Before(s.begun) {
		at = at.Add(24 * time.Hour) // the turn ran over midnight
	}
	if at.After(s.ended) {
		return fmt.Errorf("the page lists the request at %s, outside the turn (%s to %s)", s.row[3], s.begun, s.ended)
	}
	return nil
}

func (s *ihpState) detailShows(masked string) error {
	if !strings.Contains(s.detail, `id="debug-exchange"`) || !strings.Contains(s.detail, masked) {
		return fmt.Errorf("the detail page lacks the request or its %s", masked)
	}
	return nil
}

func (s *ihpState) keyInNeither() error {
	for name, body := range map[string]string{"page": s.page, "detail": s.detail} {
		if strings.Contains(body, s.key) {
			return fmt.Errorf("the %s holds the key", name)
		}
	}
	return nil
}

// ---- Commands ----

// command runs one of the plan's command lines in dir: NAME=value words before the
// program, and arguments that may be in single quotes.
func (s *ihpState) command(dir, line string) (mcrRun, error) {
	words := ihpArg.FindAllString(line, -1)
	for i, w := range words {
		words[i] = strings.Trim(w, "'")
	}
	i := slices.IndexFunc(words, func(w string) bool { return !strings.Contains(w, "=") })
	if i < 0 {
		return mcrRun{}, fmt.Errorf("%q names no program", line)
	}
	r, err := ihpSuite.run(dir, words[:i], words[i], words[i+1:]...)
	r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
	if err == nil {
		fmt.Printf("    | exit %d\n", r.code)
	}
	return r, err
}

func (s *ihpState) commands(table *godog.Table) error {
	if len(table.Rows) != 4 {
		return fmt.Errorf("the table names %d commands, want 3", len(table.Rows)-1)
	}
	for _, row := range table.Rows[1:] {
		r, err := s.command(s.dir, row.Cells[0].Value)
		if err != nil {
			return err
		}
		s.runs = append(s.runs, r)
	}
	return nil
}

func ihpWant(r mcrRun, code int, parts ...string) error {
	if r.code != code {
		return fmt.Errorf("%s exits %d, want %d:\n%s", r.line, r.code, code, r.out)
	}
	for _, p := range parts {
		if !strings.Contains(r.out, p) {
			return fmt.Errorf("%s does not print %q:\n%s", r.line, p, r.out)
		}
	}
	return nil
}

func (s *ihpState) namedTestPasses(name, pkg string) error {
	r, err := s.command(ihpSuite.root, "GOWORK=off go -C src/harness test -count=1 -v -run ^"+name+"$ "+pkg)
	if err != nil {
		return err
	}
	return ihpWant(r, 0, "--- PASS: "+name+" (")
}

// ihpCommitted fails unless path is tracked in dir and equal to its commit: git
// grep exits 1 for a path that is not there as it does for no match.
func ihpCommitted(dir, path string) error {
	if _, err := ihpSuite.must(dir, "git", "ls-files", "--error-unmatch", "--", path); err != nil {
		return err
	}
	_, err := ihpSuite.must(dir, "git", "diff", "--exit-code", "--stat", "HEAD", "--", path)
	return err
}

func (s *ihpState) cleanCheckout() error {
	head, err := ihpSuite.git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	s.dir, err = ihpSuite.checkout(strings.TrimSpace(head))
	return err
}

func (s *ihpState) firstTwoPass() error {
	return errors.Join(ihpWant(s.runs[0], 0), ihpWant(s.runs[1], 0))
}

func (s *ihpState) secondPrints(line string) error { return ihpWant(s.runs[1], 0, line) }

func (s *ihpState) scenarioFileClean() error {
	if err := ihpCommitted(s.dir, "src/harness/internal/testkit/scenarios/xinspect_browser_scenario_test.go"); err != nil {
		return err
	}
	return ihpNothing(s.runs[2])
}

func ihpNothing(r mcrRun) error {
	if r.out != "" {
		return fmt.Errorf("%s prints:\n%s", r.line, r.out)
	}
	return ihpWant(r, 1)
}

// ---- Masked capture matches its golden ----

func (s *ihpState) committedGolden(path string) error {
	s.dir = ihpSuite.root
	return ihpCommitted(s.dir, path)
}

func (s *ihpState) goldenRan(flag string) error {
	r := s.runs[0]
	if strings.Contains(r.line, flag) || strings.Contains(r.out, "no tests to run") {
		return fmt.Errorf("%s compared nothing with the golden:\n%s", r.line, r.out)
	}
	return ihpWant(r, 0, "ok  \t")
}

func (s *ihpState) noRawCredential() error { return ihpNothing(s.runs[1]) }

func (s *ihpState) maskedCount(least int) error {
	if err := ihpWant(s.runs[2], 0); err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(s.runs[2].out))
	if err != nil || n < least {
		return fmt.Errorf("%s prints %q, want a count of at least %d", s.runs[2].line, s.runs[2].out, least)
	}
	return nil
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_inspector_and_host_profiles(ctx *godog.ScenarioContext) {
	s := &ihpState{tb: &pfoTB{TB: ihpSuite.t}}
	lssTB = s.tb
	new(mcrTrace).register(ctx, ihpSuite.kw)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, s.tb.end())
	})

	ctx.Step(`^a recorded request with "([^"]*)" and "([^"]*)"$`, s.recorded)
	ctx.Step(`^"([^"]*)" returns it, before its answer and after$`, s.getReturns)
	ctx.Step(`^neither "([^"]*)" nor "([^"]*)" appears and both are "([^"]*)"$`, s.bothMasked)

	ctx.Step(`^a host reached through the remote seam, a listener published at "([^"]*)"$`, s.remoteHost)
	ctx.Step(`^its owner requests a CPU profile of (\d+) second$`, s.cpuProfile)
	ctx.Step(`^it fails "([^"]*)"$`, s.failsWith)
	ctx.Step(`^on a local host a (\d+) second CPU profile returns a non-empty pprof$`, s.localProfile)

	ctx.Step(`^a local host with every inspector route mounted and one recorded request$`, s.everyRoute)
	ctx.Step(`^a principal who is not the owner requests each inspector route:$`, s.nonOwners)
	ctx.Step(`^every reply is 403 and shows neither the tree, the request nor a profile$`, s.allRefused)
	ctx.Step(`^the recorded request is still there and the owner is served every route$`, s.ownerServed)

	ctx.Step(`^an httptest server on 127\.0\.0\.1 that answers 200 and records the headers it received$`, s.loopbackServer)
	ctx.Step(`^a GET with "Authorization: ([^"]*)" to "([^"]*)" there is sent through the recorder's capturing transport$`, s.sentCaptured)
	ctx.Step(`^"Recorder\.Recent\(10\)" holds exactly one entry: the server's "([^"]*)", method "([^"]*)", status (\d+)$`, s.oneEntry)
	ctx.Step(`^its "([^"]*)" value is "([^"]*)" and its JSON holds neither "([^"]*)" nor "([^"]*)"$`, s.entryMasked)
	ctx.Step(`^the server received "Authorization: ([^"]*)" unchanged$`, s.receivedUnchanged)
	ctx.Step(`^"([^"]*)" of "([^"]*)" passes$`, s.namedTestPasses)

	ctx.Step(`^a temporary home with "([^"]*)" on$`, s.inspectHome)
	ctx.Step(`^an "([^"]*)" route whose baseURL is an httptest server on 127\.0\.0\.1 and whose key is a random value behind a secret reference$`, s.keyedRoute)
	ctx.Step(`^the built "([^"]*)" started on that home, its owner signed in$`, s.builtHost)
	ctx.Step(`^one turn runs on that route and the owner reads "([^"]*)" and the request's detail page$`, s.oneTurn)
	ctx.Step(`^the server received one model request with the key unchanged$`, s.keyReceived)
	ctx.Step(`^the page lists it with the server's address, status (\d+) and a time$`, s.pageLists)
	ctx.Step(`^the detail shows "([^"]*)"$`, s.detailShows)
	ctx.Step(`^the key is in neither page$`, s.keyInNeither)

	ctx.Step(`^a clean checkout of this stage's PR head$`, s.cleanCheckout)
	ctx.Step(`^these commands run in (?:it|the repository):$`, s.commands)
	ctx.Step(`^the first two exit 0$`, s.firstTwoPass)
	ctx.Step(`^the second prints "([^"]*)"$`, s.secondPrints)
	ctx.Step(`^the grep of the committed scenario file prints nothing and exits 1$`, s.scenarioFileClean)

	ctx.Step(`^the committed "([^"]*)"$`, s.committedGolden)
	ctx.Step(`^the test ran without "([^"]*)" and exits 0$`, s.goldenRan)
	ctx.Step(`^the grep for a raw credential prints nothing$`, s.noRawCredential)
	ctx.Step(`^the count of masked values is at least (\d+)$`, s.maskedCount)
}

func TestE2E_inspector_timeline_recall_and_chat_import_inspector_and_host_profiles(t *testing.T) {
	kw, err := mcrKeywords(ihpFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("find the repository: %v", err)
	}
	ihpSuite = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "inspector_timeline_recall_and_chat_import_inspector_and_host_profiles",
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_inspector_and_host_profiles,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ihpFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the inspector and host profiles scenarios failed")
	}
}
