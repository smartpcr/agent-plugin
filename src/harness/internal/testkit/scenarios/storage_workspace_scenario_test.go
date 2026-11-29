//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"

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
	// storageActivity is one "provider: detail" of the 409 problem's detail
	// (routes/workspaces: msg.WorkspacesSessionWorking over ActiveError's activity).
	storageActivity = regexp.MustCompile(`([^\s:;()]+): ([^;\n]*\S)`)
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

// storageClient is a plain HTTP client signed in to web host A as its owner: the
// launch link's token exchanged for the session cookie, and the page's form
// token sent on every state-changing request.
type storageClient struct {
	t      *testing.T
	ctx    context.Context
	http   *http.Client
	origin string
	token  string
}

// storageSignIn exchanges link's one-time token and reads the form token from
// the page the exchange redirects to.
func storageSignIn(t *testing.T, ctx context.Context, link string) *storageClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &storageClient{t: t, ctx: ctx, http: &http.Client{Jar: jar, Timeout: storeStepTimeout}, origin: originOf(link)}
	t.Cleanup(c.http.CloseIdleConnections)
	code, body := c.send(http.MethodGet, link, nil, "text/html")
	if code != http.StatusOK {
		t.Fatalf("exchanging A's launch link answered %d, want the signed-in page:\n%s", code, body)
	}
	m := storageFormToken.FindStringSubmatch(html.UnescapeString(string(body)))
	if m == nil {
		t.Fatal("A's signed-in page carries no form token")
	}
	c.token = m[1]
	return c
}

// send is one request to target (a path on A, or an absolute URL); a form, when
// given, is sent url-encoded with the form token and A's own Origin.
func (c *storageClient) send(method, target string, form url.Values, accept string) (int, []byte) {
	c.t.Helper()
	if strings.HasPrefix(target, "/") {
		target = c.origin + target
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(c.ctx, method, target, body)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en")
	if method != http.MethodGet {
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("%s %s: reading the answer: %v", method, target, err)
	}
	c.t.Logf("A: %s %s -> %d", method, strings.TrimPrefix(target, c.origin), resp.StatusCode)
	return resp.StatusCode, data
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

// TestWorkspaceSharedAndArchiveStopsWork: two real processes on one home share
// the workspace registry, an archive is refused while another process works the
// session unless asked to stop it, and an archived session resumes once
// unarchived (areas/storage.md DH-E-STORAGE-1; DH-D-STORAGE-1, DH-D-STORAGE-7;
// TC-07b). Runs in DH-S-19 step 19.7, guarded on the WSL lane; authored in DH-S-8.
//
// Given a scratch home, web host A (dsh web) and command-line run B (dsh
// headless, testkit/launcher) on it, both on the signed-in Claude Code route,
// and a plain HTTP client signed in to A through its launch link, when (1) A
// adds the workspace w1 with POST /workspaces, (2) B lists the workspaces, B
// starts a session in w1 with a long turn, (3) A archives B's session without
// stop (POST /sessions/{sid}/archive), (4) A archives it with stop=1, and (5) A
// unarchives it (DELETE /sessions/{sid}/archive) and B resumes it with a new
// prompt, then (2) lists w1 within 2 seconds; (3) answers 409 naming B's
// activity and hides nothing; (4) answers 204, B's turn ends cancelled, no step
// starts after the archive plus one refresh, and the session is hidden; (5)
// answers 204, the prompt is answered and the session's log is contiguous; A's
// GET /workspaces and B's listing both show w1 with the session unarchived, and
// the home is gone after cleanup. The run logs "evidence:" lines: the home before
// and after, and both processes' views of the registry.
//
// Inputs: DSH_SCENARIO_STORAGE1_LAYER, a layer template over {workspace},
// {route} and {model} (DSH_SCENARIO_CLAUDE_CODE_MODEL) putting both processes on
// the signed-in route; DSH_SCENARIO_WEB_ARGS, the arguments starting A (no
// browser is opened: the scenario exchanges the launch link itself);
// DSH_SCENARIO_STORAGE1_LONG_PROMPT, a task whose turn runs for minutes (a long
// shell command); DSH_SCENARIO_STORAGE1_LIST, a command over {home} and {bin}
// listing the registry from a command-line process, one "workspace=<id>" line
// each (no dsh command lists workspaces).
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
		listB := func() []string {
			out := mustShell(t, expand(listT, map[string]string{"home": root, "bin": s.Bin}))
			var ids []string
			for _, m := range storageWorkspaceLine.FindAllStringSubmatch(out, -1) {
				ids = append(ids, m[1])
			}
			return ids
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
		a := startDshOnTerminal(t, []string{"DSH_HOME=" + root}, s.Bin, webArgs...)
		s.Cleanup(func() {
			_ = terminate(t, a)
			a.await(time.Minute)
		})
		link := a.waitFor(t, 2*time.Minute, "A's launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
		c := storageSignIn(t, s.Context(), link)

		// (1) and (2)
		var added storageWorkspaceView
		if code, body := c.call(http.MethodPost, "/workspaces", url.Values{"path": {w1}}, &added); code != http.StatusOK || added.ID == "" {
			t.Fatalf("(1) POST /workspaces answered %d: %s", code, body)
		}
		if !pollUntil(storageListWithin, 100*time.Millisecond, func() bool { return slices.Contains(listB(), added.ID) }) {
			t.Fatalf("(2) B did not list workspace %s within %s", added.ID, storageListWithin)
		}

		b := &dshHost{Host: s.Spawn(nil, "--home", root, "headless", longPrompt)}
		sid := storageRunLine.FindStringSubmatch(b.waitFor(t, 5*time.Minute, "B's session", func(string) string {
			return storageRunLine.FindString(b.Stderr.String())
		}))[1]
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
		// B's activity is whatever a provider in A sees of another process -- its
		// lease, an agent -- so the refusal names some provider's activity.
		if storageActivity.FindStringSubmatch(problem.Detail) == nil {
			t.Fatalf("(3) the refusal does not name B's activity: %s", body)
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
		if after, _ := storeLog(t, root, sid); len(after) <= len(recs) { // storeLog fails on a gap or a duplicate
			t.Fatalf("(5) the new prompt added nothing to the log: %d records, then %d", len(recs), len(after))
		}

		// Both processes' views of the registry.
		var ws []storageWorkspaceView
		if code, body := c.call(http.MethodGet, "/workspaces", nil, &ws); code != http.StatusOK || !slices.ContainsFunc(ws, func(w storageWorkspaceView) bool { return w.ID == added.ID }) {
			t.Errorf("A's GET /workspaces answered %d without %s: %s", code, added.ID, body)
		}
		var page struct {
			Sessions []storageSessionView `json:"sessions"`
		}
		if code, body := c.call(http.MethodGet, "/sessions", nil, &page); code != http.StatusOK || !slices.ContainsFunc(page.Sessions, func(v storageSessionView) bool { return v.ID == sid }) {
			t.Errorf("A's GET /sessions answered %d without the unarchived session %s: %s", code, sid, body)
		}
		listed := listB()
		if !slices.Contains(listed, added.ID) {
			t.Errorf("B's listing %v lacks workspace %s", listed, added.ID)
		}
		t.Logf("evidence: A's registry (GET /workspaces): %+v; sessions: %+v", ws, page.Sessions)
		t.Logf("evidence: B's registry (DSH_SCENARIO_STORAGE1_LIST): %v; session %s flags %+v", listed, sid, storageFlags(t, root, sid))
		t.Logf("evidence: home after the run: %s", strings.Join(storageHomeListing(t, root), " "))
	})
}
