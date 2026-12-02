//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"

	//lint:ignore scenarioimport written before testkit/scenario; its body is kept (architecture.md I-2), so it uses internal/session until it moves to the helper (DH-ADR-TOOLCHAIN-8)
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	//lint:ignore scenarioimport written before testkit/scenario; its body is kept (architecture.md I-2), so it uses internal/session/event until it moves to the helper (DH-ADR-TOOLCHAIN-8)
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	//lint:ignore scenarioimport written before testkit/scenario; its body is kept (architecture.md I-2), so it uses internal/session/store/sqlite until it moves to the helper (DH-ADR-TOOLCHAIN-8)
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	//lint:ignore scenarioimport written before testkit/scenario; its body is kept (architecture.md I-2), so it uses internal/storage/home until it moves to the helper (DH-ADR-TOOLCHAIN-8)
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	//lint:ignore scenarioimport written before testkit/scenario; its body is kept (architecture.md I-2), so it uses internal/storage/workspace until it moves to the helper (DH-ADR-TOOLCHAIN-8)
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

var (
	storageWorkspaceLine = regexp.MustCompile(`(?m)^workspace=(\S+)\s*$`)
	// storageSessionLine is one session of B's listing: its workspace (empty
	// when ungrouped) and its archive state ("none" when unarchived).
	storageSessionLine = regexp.MustCompile(`(?m)^session=(\S+) workspace=(\S*) archive=(\S+)\s*$`)
	// storageTokenParam is a token query parameter: the launch link's one-time
	// credential, which no log line or failure message may carry.
	storageTokenParam = regexp.MustCompile(`([?&])token=[^&#\s"'<>]*`)
	// storageLeaseActivity is the lease provider's activity in the 409 problem's
	// detail (routes/workspaces: msg.WorkspacesSessionWorking over ActiveError's
	// activity; storage/workspace.LeaseProvider), naming the holder's pid.
	storageLeaseActivity = regexp.MustCompile(`\blease: held by process (\d+) \(`)
	// storageRunLine is dsh headless's first diagnostic line, naming its session.
	storageRunLine = regexp.MustCompile(`(?m)^dsh headless: run (\S+) on route `)
	// storageFormToken is the form token the signed-in page carries in its
	// hx-headers (ui/shell), once the page's HTML escapes are undone.
	storageFormToken = regexp.MustCompile(`"X-DSH-Token":"([^"]+)"`)
)

// storageListWithin bounds how soon a second process sees a workspace another
// added; storageRefresh is the activity refresh after which a stopped session
// sends no model request.
const (
	storageListWithin = 2 * time.Second
	storageRefresh    = 2 * time.Second
)

// storageFlags reads session id's archive flags straight from the home's
// database.
func storageFlags(t *testing.T, root, id string) workspace.Flags {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), storeStepTimeout)
	defer cancel()
	s, err := sqlite.OpenHome(ctx, home.New(root), sqlite.WithKind("scenario"))
	if err != nil {
		t.Fatalf("opening the home's database: %v", err)
	}
	defer func() { _ = s.Close(ctx) }()
	reg, err := workspace.Open(ctx, s)
	if err != nil {
		t.Fatalf("opening the workspace registry: %v", err)
	}
	f, err := reg.Flags(ctx, session.ID(id))
	if err != nil {
		t.Fatalf("flags of %s: %v", id, err)
	}
	return f
}

// storageHomeListing is every path under root, relative and sorted: the scratch
// home as the evidence lists it.
func storageHomeListing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel, _ := filepath.Rel(root, p); rel != "." {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("listing the home %s: %v", root, err)
	}
	slices.Sort(out)
	return out
}

// storageRedact is s with every token query parameter and every known value
// (the form token) removed: the guarded run's evidence artifact keeps every
// line the scenario logs, so no credential may reach one.
func storageRedact(s string, known ...string) string {
	s = storageTokenParam.ReplaceAllString(s, "${1}[launch token redacted]")
	for _, k := range known {
		if k != "" {
			s = strings.ReplaceAll(s, k, "[form token redacted]")
		}
	}
	return s
}

// storageClient is a plain HTTP client signed in to web host A as its owner: the
// launch link's token exchanged for the session cookie, and the page's form
// token sent on every state-changing request. Neither credential is passed to a
// logger: only storageSignIn holds the launch token and builds the exchange
// itself, send refuses a path carrying a token, every line names a request by
// its method and token-free path, and a transport error is reported without the
// URL its *url.Error quotes.
type storageClient struct {
	t      testing.TB
	ctx    context.Context
	http   *http.Client
	origin string
	token  string
}

// storageSignIn exchanges link's one-time token and reads the form token from
// the page the exchange redirects to.
func storageSignIn(t testing.TB, ctx context.Context, link string) *storageClient {
	t.Helper()
	origin, launch := originOf(link), tokenOf(link)
	if origin == "" || launch == "" || origin == link {
		t.Fatal("A's launch link names no origin or no token")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &storageClient{t: t, ctx: ctx, http: &http.Client{Jar: jar, Timeout: storeStepTimeout}, origin: origin}
	t.Cleanup(c.http.CloseIdleConnections)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/"+tokenMark+launch, nil)
	if err != nil {
		t.Fatal("building the launch-link exchange failed") // err quotes the URL
	}
	code, body := c.do(req, "GET / (launch-link exchange)", "text/html")
	if code != http.StatusOK {
		t.Fatalf("exchanging A's launch link answered %d, want the signed-in page:\n%s", code, storageRedact(string(body), launch))
	}
	m := storageFormToken.FindStringSubmatch(html.UnescapeString(string(body)))
	if m == nil {
		t.Fatal("A's signed-in page carries no form token")
	}
	c.token = m[1]
	return c
}

// send is one request to path on A; a form, when given, is sent url-encoded
// with the form token and A's own Origin. A path carrying a token is refused
// unsent and unquoted.
func (c *storageClient) send(method, path string, form url.Values, accept string) (int, []byte) {
	c.t.Helper()
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "token=") || (c.token != "" && strings.Contains(path, c.token)) {
		c.t.Fatalf("%s: a request path to A must be a token-free path; refused unsent", method)
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(c.ctx, method, c.origin+path, body)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return c.do(req, method+" "+path, accept)
}

// do sends req, named shown in every line it logs or fails with.
func (c *storageClient) do(req *http.Request, shown, accept string) (int, []byte) {
	c.t.Helper()
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // ue.Error() quotes the URL, the launch token included
		}
		c.t.Fatalf("%s: %v", shown, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("%s: reading the answer: %v", shown, err)
	}
	c.t.Logf("A: %s -> %d", shown, resp.StatusCode)
	return resp.StatusCode, data
}

// storageLaunchLink waits up to within for the launch link A prints; a failure
// shows A's output with every token redacted (dshHost.waitFor would print it
// whole).
func storageLaunchLink(t testing.TB, a *dshHost, within time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if l := launchLink.FindString(plainText(a.output())); l != "" {
			return l
		}
		select {
		case <-a.Process.Exited():
			if l := launchLink.FindString(plainText(a.output())); l != "" {
				return l
			}
			t.Fatalf("A ended with exit %d before printing its launch link:\n%s", a.code(), storageRedact(a.output()))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("A printed no launch link within %s:\n%s", within, storageRedact(a.output()))
		}
	}
}

// storageVisibleWithin lists until ok holds of a listing, for at most within of
// its call, paced by the kit's poller (scenario.Poll) under a context whose
// deadline is the bound. Each listing is given only the time left before that
// deadline (list stops a command still running then), and a listing that
// completes after the deadline is refused even when ok holds of it, so a slow
// listing cannot pass the bound.
func storageVisibleWithin(within time.Duration, list func(left time.Duration) (storageListing, error), ok func(storageListing) bool) (storageListing, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var last storageListing
	var stop error
	err := scenario.Poll(ctx, func() bool {
		left := time.Until(deadline)
		if left <= 0 {
			return false
		}
		got, err := list(left)
		last = got
		if late := time.Since(deadline); late > 0 {
			stop = fmt.Errorf("the listing completed %s past the %s bound (%v)", late.Round(time.Millisecond), within, err)
			return true
		}
		if err != nil {
			stop = err
			return true
		}
		return ok(got)
	})
	if stop != nil {
		return last, stop
	}
	if err != nil {
		return last, fmt.Errorf("not listed within %s: %w", within, err)
	}
	return last, nil
}

// TestStorageVisibleWithinRejectsLateListing: a registry listing seen only after
// the visibility bound fails it -- the slow listing that pollUntil, which
// checks its condition once more after its timer, would pass -- and each
// listing is given no more than the time left. It starts no dsh; each case runs
// on synctest's virtual clock, so the listings' delays take no real time.
func TestStorageVisibleWithinRejectsLateListing(t *testing.T) {
	const within = 300 * time.Millisecond
	want := storageListing{Workspaces: []string{"w1"}}
	ok := func(l storageListing) bool { return slices.Contains(l.Workspaces, "w1") }
	for _, tc := range []struct {
		name  string
		delay []time.Duration // per call; the last repeats
		seen  int             // the call from which the listing shows w1
		pass  bool
	}{
		{"quick", []time.Duration{0}, 1, true},
		{"seen within the bound", []time.Duration{10 * time.Millisecond}, 3, true},
		{"one slow correct listing", []time.Duration{within + 200*time.Millisecond}, 1, false},
		{"correct only once the bound has passed", []time.Duration{0, within + 200*time.Millisecond}, 2, false},
		{"never seen", []time.Duration{10 * time.Millisecond}, 1 << 30, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				start := time.Now()
				_, err := storageVisibleWithin(within, func(left time.Duration) (storageListing, error) {
					if left > within {
						t.Errorf("a listing was given %s, more than the %s bound", left, within)
					}
					d := tc.delay[min(calls, len(tc.delay)-1)]
					calls++
					<-time.After(d)
					if calls >= tc.seen {
						return want, nil
					}
					return storageListing{}, nil
				}, ok)
				if (err == nil) != tc.pass {
					t.Fatalf("pass=%v after %d listings, want %v: %v", err == nil, calls, tc.pass, err)
				}
				if tc.pass && time.Since(start) > within {
					t.Fatalf("passed after %s, past the %s bound", time.Since(start), within)
				}
			})
		})
	}
}

// storageQuiet is a testing.TB whose every log line and failure message goes
// through storageRedact before it reaches the logger: launcher.Spawn logs a
// surviving tree's whole stderr at cleanup, and A's stderr holds its launch
// link, token included.
type storageQuiet struct{ testing.TB }

func (q storageQuiet) Log(a ...any)            { q.TB.Logf("%s", storageRedact(fmt.Sprint(a...))) }
func (q storageQuiet) Logf(f string, a ...any) { q.TB.Logf("%s", storageRedact(fmt.Sprintf(f, a...))) }
func (q storageQuiet) Error(a ...any)          { q.TB.Errorf("%s", storageRedact(fmt.Sprint(a...))) }
func (q storageQuiet) Errorf(f string, a ...any) {
	q.TB.Errorf("%s", storageRedact(fmt.Sprintf(f, a...)))
}
func (q storageQuiet) Fatal(a ...any) { q.TB.Fatalf("%s", storageRedact(fmt.Sprint(a...))) }
func (q storageQuiet) Fatalf(f string, a ...any) {
	q.TB.Fatalf("%s", storageRedact(fmt.Sprintf(f, a...)))
}
func (q storageQuiet) Skip(a ...any) { q.TB.Skipf("%s", storageRedact(fmt.Sprint(a...))) }
func (q storageQuiet) Skipf(f string, a ...any) {
	q.TB.Skipf("%s", storageRedact(fmt.Sprintf(f, a...)))
}

// storageHost is startDsh for A: bin in a process tree of its own that
// terminate can reach, with the launcher's lines -- a surviving tree's stderr at
// cleanup among them -- logged to log through storageQuiet.
func storageHost(t *testing.T, log testing.TB, env []string, bin string, args ...string) *dshHost {
	t.Helper()
	argv, env, pid := hostCommand(t, env, bin, args...)
	h := launcher.Spawn(storageQuiet{log}, launcher.Program{Argv: argv, Env: env})
	return &dshHost{Host: h, pid: func() int { return pid(h) }}
}

// storageSurvivorEnv makes a re-executed test binary print a launch link holding
// the value as its token to stderr and outlive its test, as a hung A would
// (TestStorageHostCleanupLogsNoCredential).
const storageSurvivorEnv = "DSH_SCENARIO_STORAGE1_SURVIVOR"

func init() {
	if tok := os.Getenv(storageSurvivorEnv); tok != "" {
		fmt.Fprintf(os.Stderr, "dsh web: open http://127.0.0.1:1/%s%s to sign in\n", tokenMark, tok)
		// It exists only to be killed by the launcher's cleanup; it never exits on its own.
		select {}
	}
}

// TestStorageHostCleanupLogsNoCredential: when A outlives the scenario, the
// launcher's cleanup line quoting its stderr reaches the log with the launch
// token redacted. A re-executed test binary prints a planted token and stays
// up; the test fails on any recorded line holding it. It starts no dsh.
func TestStorageHostCleanupLogsNoCredential(t *testing.T) {
	const launch = "launchTOKENsurvivor0123456789"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var rec *storageLogRecorder
	t.Run("survivor", func(st *testing.T) {
		rec = &storageLogRecorder{TB: st}
		h := storageHost(st, rec, []string{storageSurvivorEnv + "=" + launch}, self)
		ctx, cancel := context.WithTimeout(st.Context(), time.Minute)
		defer cancel()
		if scenario.Poll(ctx, func() bool { return strings.Contains(h.Stderr.String(), launch) }) != nil {
			st.Fatalf("the survivor printed no launch link: %q", storageRedact(h.Stderr.String(), launch))
		}
		if h.await(0) {
			st.Fatal("the survivor exited before its test ended")
		}
	})
	if !slices.ContainsFunc(rec.lines, func(l string) bool { return strings.Contains(l, "surviving tree") }) {
		t.Fatalf("the launcher logged no surviving tree: %q", rec.lines)
	}
	for _, l := range rec.lines {
		if holdsCredential(l, launch) {
			t.Errorf("a logged line carries the launch token: %q", l)
		}
	}
}

// storageLogRecorder is a testing.TB that keeps every line logged or failed
// through it; a Fatal ends only the goroutine calling it.
type storageLogRecorder struct {
	testing.TB
	mu    sync.Mutex
	lines []string
}

func (r *storageLogRecorder) Helper() {}

func (r *storageLogRecorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, s)
}

func (r *storageLogRecorder) Logf(f string, a ...any)   { r.add(fmt.Sprintf(f, a...)) }
func (r *storageLogRecorder) Errorf(f string, a ...any) { r.add(fmt.Sprintf(f, a...)) }
func (r *storageLogRecorder) Fatal(a ...any)            { r.add(fmt.Sprint(a...)); runtime.Goexit() }
func (r *storageLogRecorder) Fatalf(f string, a ...any) {
	r.add(fmt.Sprintf(f, a...))
	runtime.Goexit()
}

// TestStorageClientLogsNoCredential: the scenario's A client never hands the
// launch token or the form token to a logger -- not on sign-in, not on a
// request, not on a path that carries one, not when the host is gone -- since
// the guarded run's raw evidence artifact keeps every line. Every line goes
// through a recording testing.TB, and the test fails on any line holding either
// token. It starts no dsh.
func TestStorageClientLogsNoCredential(t *testing.T) {
	const launch, form = "launchTOKENsecret0123456789", "formTOKENsecret0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		switch {
		case rq.URL.Query().Get("token") == launch:
			http.SetCookie(w, &http.Cookie{Name: cookieMark + "a", Value: "c", Path: "/"})
			http.Redirect(w, rq, "./", http.StatusSeeOther)
		case rq.URL.Path == "/":
			fmt.Fprintf(w, `<body hx-headers='%s'></body>`, html.EscapeString(`{"X-DSH-Token":"`+form+`"}`))
		case rq.Header.Get("X-DSH-Token") == form:
			w.WriteHeader(http.StatusTeapot)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	link := srv.URL + "/" + tokenMark + launch
	rec := &storageLogRecorder{TB: t}
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	run := func(f func()) {
		done := make(chan struct{})
		running.Add(1)
		go func() { defer running.Done(); defer close(done); f() }()
		<-done
	}
	var c *storageClient
	run(func() { c = storageSignIn(rec, context.Background(), link) })
	if c == nil || c.token != form {
		t.Fatalf("signing in failed: %q", rec.lines)
	}
	code := 0
	run(func() { code, _ = c.send(http.MethodPost, "/x", url.Values{"a": {"b"}}, "application/json") })
	if code != http.StatusTeapot {
		t.Fatalf("a form request answered %d, want the form token sent (418)", code)
	}
	for _, path := range []string{"/x?token=" + launch, "/x?k=" + form, link} {
		run(func() { c.send(http.MethodGet, path, nil, "application/json") })
	}
	srv.Close()
	run(func() { c.send(http.MethodGet, "/", nil, "text/html") })
	run(func() { storageSignIn(rec, context.Background(), link) })
	if len(rec.lines) != 7 {
		t.Fatalf("want two request lines, three refusals and two transport failures, got %q", rec.lines)
	}
	for _, l := range append(rec.lines, storageRedact("A: open "+link+" to sign in")) {
		if holdsCredential(l, launch, form) {
			t.Errorf("a logged line carries a credential: %q", l)
		}
	}
}

// call is send asking for JSON; a 2xx answer with a body is decoded into v.
func (c *storageClient) call(method, path string, form url.Values, v any) (int, []byte) {
	c.t.Helper()
	code, data := c.send(method, path, form, "application/json")
	if v != nil && code/100 == 2 && len(data) > 0 {
		if err := json.Unmarshal(data, v); err != nil {
			c.t.Fatalf("%s %s: decoding %q: %v", method, path, data, err)
		}
	}
	return code, data
}

// storageWorkspaceView is one entry of GET /workspaces.
type storageWorkspaceView struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

// storageSessionView is one entry of GET /sessions.
type storageSessionView struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace"`
}

// storageListing is B's view of the registry: the workspaces, and each
// session's workspace and archive state.
type storageListing struct {
	Workspaces []string
	Sessions   map[string]storageListedSession
}

type storageListedSession struct{ Workspace, Archive string }

func parseStorageListing(out string) storageListing {
	l := storageListing{Sessions: map[string]storageListedSession{}}
	for _, m := range storageWorkspaceLine.FindAllStringSubmatch(out, -1) {
		l.Workspaces = append(l.Workspaces, m[1])
	}
	for _, m := range storageSessionLine.FindAllStringSubmatch(out, -1) {
		l.Sessions[m[1]] = storageListedSession{Workspace: m[2], Archive: m[3]}
	}
	return l
}

// storageSettlement is what the scenario reads of an assistant/message or
// assistant/attempt: the request's timing, a substitute that served it and the
// client invocation.
type storageSettlement struct {
	Timing   *event.Timing `json:"timing"`
	ServedBy string        `json:"served_by"`
}

// storageModelRequests checks every model request settled in recs from seq
// from on: each records an invocation of the signed-in Claude Code client
// (requireInvocation) and none was served by a substitute such as the replay
// provider, since a replay run never counts. It returns how many there were and
// the latest request start (Unix ms).
func storageModelRequests(t *testing.T, recs []event.Record, from int) (n int, lastStart int64) {
	t.Helper()
	for _, rec := range recs[from:] {
		e := event.Of(rec)
		if e.Type() != "assistant/message" && e.Type() != "assistant/attempt" {
			continue
		}
		pe := protocol.Event{Seq: int64(e.Seq()), Type: e.Type(), Data: json.RawMessage(e.Raw())}
		var s storageSettlement
		decode(t, pe, &s)
		if s.ServedBy != "" {
			t.Fatalf("event %d %s was served by %q, not the signed-in route: a replay run never counts", pe.Seq, pe.Type, s.ServedBy)
		}
		requireInvocation(t, pe, claudeCodeRoute)
		if s.Timing == nil || s.Timing.Start == 0 {
			t.Fatalf("event %d %s records no request start", pe.Seq, pe.Type)
		}
		n++
		lastStart = max(lastStart, s.Timing.Start)
	}
	return n, lastStart
}

// TestWorkspaceSharedAndArchiveStopsWork: two real processes on one home share
// the workspace registry, an archive is refused while another process works the
// session unless asked to stop it, and an archived session resumes once
// unarchived (areas/storage.md DH-E-STORAGE-1; DH-D-STORAGE-1, DH-D-STORAGE-7;
// TC-07b). Runs in DH-S-19 step 19.7, guarded on the WSL lane; authored in DH-S-8.
//
// Given a scratch home, web host A (dsh web) and command-line run B (dsh
// headless, testkit/launcher) on it, both on the signed-in Claude Code route,
// and a plain HTTP client signed in to A through its launch link, when (1) B
// starts a session in the folder w1 with a short prompt, (2) A adds w1 with
// POST /workspaces adopt=1 and B lists the registry, B resumes the session with
// a long turn, (3) A archives B's session without stop (POST
// /sessions/{sid}/archive), (4) A archives it with stop=1, and (5) A unarchives
// it (DELETE /sessions/{sid}/archive) and B resumes it with a new prompt, then
// (1) every model request is an invocation of the Claude Code client, none
// served by a substitute (a replay run never counts); (2) the workspace's path
// is w1's, A lists B's session in it and B lists w1 and the session in it
// within 2 seconds, a listing completed past the bound not counting
// (storageVisibleWithin); (3) answers 409 naming B's activity and hides nothing; (4)
// answers 204, B's turn ends cancelled, no model request and no step starts
// after the archive plus one refresh, and the session is hidden; (5) answers
// 204, the prompt is answered and the session's log is contiguous; A's GET
// /workspaces and GET /sessions and B's listing all show w1 with the session in
// it unarchived, and the home is gone after cleanup. The run logs "evidence:"
// lines: the home before and after, and both processes' views of the registry.
// The launch and form tokens never reach a logger (TestStorageClientLogsNoCredential).
// The order (1) then (2) is operator-approved (storage1-step-order).
//
// Inputs: DSH_SCENARIO_STORAGE1_LAYER, a layer template over {workspace},
// {route} and {model} (DSH_SCENARIO_CLAUDE_CODE_MODEL) putting both processes on
// the signed-in route; DSH_SCENARIO_WEB_ARGS, the arguments starting A (no
// browser is opened: the scenario exchanges the launch link itself);
// DSH_SCENARIO_STORAGE1_LONG_PROMPT, a task whose turn runs for minutes (a long
// shell command); DSH_SCENARIO_STORAGE1_LIST, a command over {home} and {bin}
// listing the registry from a command-line process: one "workspace=<id>" line
// per workspace and one "session=<id> workspace=<id> archive=<state>" line per
// session ("archive=none" when unarchived; no dsh command lists workspaces).
// The guarded batch runs the signed-in route preflight
// (TestSignedInRoutePreflight) on claude-code before this scenario starts.
//
//dsh:scenario DH-E-STORAGE-1
func TestWorkspaceSharedAndArchiveStopsWork(t *testing.T) {
	scenario.Run(t, "DH-E-STORAGE-1", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_STORAGE1_LAYER", "DSH_SCENARIO_STORAGE1_LONG_PROMPT", "DSH_SCENARIO_STORAGE1_LIST", webArgsEnv},
	}, func(s *scenario.S) {
		root, w1 := s.Home, s.Workspace
		// need is called here, not through layerInput or operatorStep, so the
		// guarded preflight (guarded.Inputs) sees every input this body reads.
		layerT, err := os.ReadFile(need(t, "DSH_SCENARIO_STORAGE1_LAYER", "a layer template on the signed-in route"))
		if err != nil {
			t.Fatalf("DSH_SCENARIO_STORAGE1_LAYER: %v", err)
		}
		layer := expand(string(layerT), map[string]string{"workspace": w1, "route": claudeCodeRoute.ID, "model": claudeCodeRoute.model(t)})
		if err := os.MkdirAll(filepath.Join(root, "config"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "config", "layer.yml"), []byte(layer), 0o600); err != nil {
			t.Fatal(err)
		}
		profileLayer(t, root, "headless", layer)
		longPrompt := need(t, "DSH_SCENARIO_STORAGE1_LONG_PROMPT", "a task whose turn runs for minutes")
		listT := need(t, "DSH_SCENARIO_STORAGE1_LIST", "a command listing the workspaces from a command-line process")
		// listB runs B's listing as a process tree of its own, stopped whole when
		// it outlives within.
		listB := func(within time.Duration) (storageListing, error) {
			line := expand(listT, map[string]string{"home": root, "bin": s.Bin})
			h, err := shellTree(t, line, within)
			if err != nil {
				return storageListing{}, fmt.Errorf("%s: %w\n%s%s", line, err, h.Stdout.String(), h.Stderr.String())
			}
			return parseStorageListing(h.Stdout.String()), nil
		}
		t.Logf("evidence: home before: %s", strings.Join(storageHomeListing(t, root), " "))
		// The home's own cleanup (temphome) runs after every s.Cleanup, so its
		// absence is checked once the scenario has ended.
		t.Cleanup(func() {
			if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the scratch home %s is still there after cleanup: %v", root, err)
				return
			}
			t.Logf("evidence: home after cleanup: %s is gone", root)
		})

		// The listening host's arguments (startWebHost's DSH_SCENARIO_WEB_ARGS, e.g.
		// "web;--port;0;--no-open"), read through need so the preflight sees them.
		webArgs := []string{"--home", root}
		for _, arg := range strings.Split(need(t, "DSH_SCENARIO_WEB_ARGS", "arguments starting a listening host, ';'-separated"), ";") {
			if arg = strings.TrimSpace(arg); arg != "" {
				webArgs = append(webArgs, arg)
			}
		}
		// A runs as startDshOnTerminal would start it, with the launcher's
		// cleanup lines redacted (storageHost): its output holds the launch token.
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		a := storageHost(t, t, []string{"DSH_HOME=" + root, terminalHostEnv + "=" + s.Bin}, self, webArgs...)
		s.Cleanup(func() {
			if err := terminate(t, a); err != nil {
				t.Logf("terminating A: %v", err)
			}
			if !a.await(time.Minute) {
				t.Log("A did not exit within a minute of termination; the launcher stops its tree")
			}
		})
		c := storageSignIn(t, s.Context(), storageLaunchLink(t, a, 2*time.Minute))

		// (1) B's session starts in w1's folder; A's add adopts it, as no route
		// attaches a session another process created. The operator approved this
		// order for DH-E-STORAGE-1 (storage1-step-order).
		first := dshIn(t, s, 10*time.Minute, nil, "headless", "Answer with the single word ready.")
		m := storageRunLine.FindStringSubmatch(first.stderr)
		if first.code != 0 || m == nil {
			t.Fatalf("(1) B's first run exited %d without naming its session:\n%s", first.code, first.stderr)
		}
		sid := m[1]
		started, _ := storeLog(t, root, sid)
		if n, _ := storageModelRequests(t, started, 0); n == 0 {
			t.Fatal("(1) B's first run settled no model request")
		}

		// (2)
		realW1, err := filepath.EvalSymlinks(w1)
		if err != nil {
			t.Fatal(err)
		}
		var added storageWorkspaceView
		addCode, addBody := c.call(http.MethodPost, "/workspaces", url.Values{"path": {w1}, "adopt": {"1"}}, &added)
		// The visibility bound runs from A's answer, so A's own checks below
		// spend B's budget rather than extending it.
		addedAt := time.Now()
		if addCode != http.StatusOK || added.ID == "" {
			t.Fatalf("(2) POST /workspaces answered %d: %s", addCode, addBody)
		}
		if filepath.Clean(added.Path) != filepath.Clean(realW1) {
			t.Fatalf("(2) workspace %s has path %q, want w1 %q", added.ID, added.Path, realW1)
		}
		var page struct {
			Sessions []storageSessionView `json:"sessions"`
		}
		inW1 := func(v storageSessionView) bool { return v.ID == sid && v.Workspace == added.ID }
		if code, body := c.call(http.MethodGet, "/sessions", nil, &page); code != http.StatusOK || !slices.ContainsFunc(page.Sessions, inW1) {
			t.Fatalf("(2) A's GET /sessions answered %d without session %s in workspace %s: %s", code, sid, added.ID, body)
		}
		listed, err := storageVisibleWithin(storageListWithin-time.Since(addedAt), listB, func(l storageListing) bool {
			return slices.Contains(l.Workspaces, added.ID) && l.Sessions[sid].Workspace == added.ID
		})
		if err != nil {
			t.Fatalf("(2) B did not list workspace %s with session %s in it within %s of A's answer: %v; last listing %+v", added.ID, sid, storageListWithin, err, listed)
		}

		b := &dshHost{Host: s.Spawn(nil, "--home", root, "headless", "--session", sid, longPrompt)}
		b.waitFor(t, 5*time.Minute, "the long turn's first step", func(string) string {
			if strings.Contains(b.Stderr.String(), "dsh headless: turn ") {
				return "step"
			}
			return ""
		})
		archive := "/sessions/" + url.PathEscape(sid) + "/archive"

		// (3)
		code, body := c.call(http.MethodPost, archive, url.Values{"stop": {"0"}}, nil)
		var problem struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(body, &problem)
		if code != http.StatusConflict {
			t.Fatalf("(3) archiving the session B works answered %d, want 409: %s", code, body)
		}
		// B's turn runs in B, so all A can see of it is B's lease on the session:
		// the refusal must name that lease and B as its holder, not merely be a 409.
		want, named := fmt.Sprint(b.Process.Pid()), false
		for _, m := range storageLeaseActivity.FindAllStringSubmatch(problem.Detail, -1) {
			named = named || m[1] == want
		}
		if !named {
			t.Fatalf("(3) the refusal does not name B's lease (held by process %s): %s", want, body)
		}
		if f := storageFlags(t, root, sid); f.Archive.Hidden() {
			t.Fatalf("(3) a refused archive left the session hidden: %+v", f)
		}

		// (4)
		archivedAt := time.Now()
		if code, body := c.call(http.MethodPost, archive, url.Values{"stop": {"1"}}, nil); code != http.StatusNoContent {
			t.Fatalf("(4) archiving with stop=1 answered %d, want 204: %s", code, body)
		}
		if !b.await(storeStepTimeout) {
			t.Fatalf("(4) B's run did not end within %s of an archive with stop:\n%s", storeStepTimeout, b.output())
		}
		t.Logf("(4) B exited %d", b.code())
		if f := storageFlags(t, root, sid); f.Archive != workspace.ArchiveArchived {
			t.Fatalf("(4) the session is not hidden after an archive with stop: %+v", f)
		}
		<-time.After(storageRefresh)
		recs, _ := storeLog(t, root, sid)
		cancelled := false
		cutoff := archivedAt.Add(storageRefresh).UnixMilli()
		for _, rec := range recs {
			e := event.Of(rec)
			if end, err := event.TurnEndType.As(e); err == nil {
				cancelled = end.Reason.Kind == event.ReasonAborted || end.Reason.Kind == event.ReasonInterrupted
			}
			if _, err := event.StepStartType.As(e); err == nil && e.Time() > cutoff {
				t.Errorf("(4) a step started at %d, after the archive at %d plus one refresh", e.Time(), archivedAt.UnixMilli())
			}
		}
		if !cancelled {
			t.Fatal("(4) B's turn did not end cancelled")
		}
		// A request or retry inside a running step starts no step, so the request
		// starts themselves are checked against the cutoff.
		n, lastStart := storageModelRequests(t, recs, len(started))
		if n == 0 {
			t.Fatal("(4) the long turn settled no model request")
		}
		if lastStart > cutoff {
			t.Errorf("(4) a model request started at %d, after the archive at %d plus one refresh", lastStart, archivedAt.UnixMilli())
		}

		// (5)
		if code, body := c.call(http.MethodDelete, archive, nil, nil); code != http.StatusNoContent {
			t.Fatalf("(5) unarchiving answered %d, want 204: %s", code, body)
		}
		if f := storageFlags(t, root, sid); f.Archive.Hidden() {
			t.Fatalf("(5) the session is hidden after unarchive: %+v", f)
		}
		if r := dshIn(t, s, 10*time.Minute, nil, "headless", "--session", sid, "Answer with the single word resumed."); r.code != 0 {
			t.Fatalf("(5) B's resumed run exited %d:\n%s", r.code, r.stderr)
		}
		after, _ := storeLog(t, root, sid) // storeLog fails on a gap or a duplicate
		if len(after) <= len(recs) {
			t.Fatalf("(5) the new prompt added nothing to the log: %d records, then %d", len(recs), len(after))
		}
		if n, _ := storageModelRequests(t, after, len(recs)); n == 0 {
			t.Fatal("(5) the resumed run settled no model request")
		}

		// Both processes' views of the registry.
		var ws []storageWorkspaceView
		if code, body := c.call(http.MethodGet, "/workspaces", nil, &ws); code != http.StatusOK || !slices.ContainsFunc(ws, func(w storageWorkspaceView) bool { return w.ID == added.ID && w.Path == added.Path }) {
			t.Errorf("A's GET /workspaces answered %d without %s at %s: %s", code, added.ID, added.Path, body)
		}
		page.Sessions = nil
		if code, body := c.call(http.MethodGet, "/sessions", nil, &page); code != http.StatusOK || !slices.ContainsFunc(page.Sessions, inW1) {
			t.Errorf("A's GET /sessions answered %d without the unarchived session %s in %s: %s", code, sid, added.ID, body)
		}
		if listed, err = listB(storeStepTimeout); err != nil {
			t.Fatalf("B's final listing: %v", err)
		}
		if !slices.Contains(listed.Workspaces, added.ID) {
			t.Errorf("B's listing %+v lacks workspace %s", listed, added.ID)
		}
		if got := listed.Sessions[sid]; got != (storageListedSession{Workspace: added.ID, Archive: "none"}) {
			t.Errorf("B lists session %s as %+v, want it in %s and unarchived", sid, got, added.ID)
		}
		t.Logf("evidence: A's registry (GET /workspaces): %+v; sessions: %+v", ws, page.Sessions)
		t.Logf("evidence: B's registry (DSH_SCENARIO_STORAGE1_LIST): %+v; session %s flags %+v", listed, sid, storageFlags(t, root, sid))
		t.Logf("evidence: home after the run: %s", strings.Join(storageHomeListing(t, root), " "))
	})
}
