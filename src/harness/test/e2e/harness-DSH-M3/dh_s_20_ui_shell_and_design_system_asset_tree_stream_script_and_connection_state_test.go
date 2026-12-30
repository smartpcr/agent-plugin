//go:build e2e

package e2e

// Step definitions of
// dh_s_20_ui_shell_and_design_system_asset_tree_stream_script_and_connection_state.feature:
// Stage 3.3, ui.assets (C68, DH-D-UICORE-3). The manifest walk, the reconnect
// plan and the #ui-state goldens (the committed internal/ui/assets/testdata
// files) run in-process. The stream script runs in a real headless Chromium
// against the real shell page, host/assets and host/stream hub served by an
// in-test httptest server behind atsFaults, which counts the stream requests
// and ends each at once. A missing browser fails the scenario; nothing skips.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// atsGoldens is internal/ui/assets/testdata, from this package's directory.
var atsGoldens = filepath.Join("..", "..", "..", "internal", "ui", "assets", "testdata")

// atsSpy records, before the page's scripts run, the ids of the session events
// the page receives.
const atsSpy = `(() => {
  const ES = window.EventSource;
  const d = window.__dsh = { ids: [] };
  window.EventSource = function (u) {
    const s = new ES(u);
    s.addEventListener('session', (e) => d.ids.push(e.lastEventId));
    return s;
  };
  window.EventSource.prototype = ES.prototype;
})();`

// atsFaults stands in front of the route table: it counts every stream request
// and, in mode "end", answers each with an event stream that ends at once; in
// mode "pass" the hub serves it.
type atsFaults struct {
	next http.Handler
	mu   sync.Mutex
	n    int
	mode string
}

func (f *atsFaults) set(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

func (f *atsFaults) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

func (f *atsFaults) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/live") || r.URL.Path == "/events" {
		f.mu.Lock()
		f.n++
		mode := f.mode
		f.mu.Unlock()
		if mode == "end" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			return
		}
	}
	f.next.ServeHTTP(w, r)
}

type atsOwner struct{}

func (atsOwner) ID() string                  { return "p1" }
func (atsOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (atsOwner) Context() context.Context    { return context.Background() }
func (atsOwner) FormToken() string           { return "form-p1" }

type atsState struct {
	cleanups []func()

	// Manifest covers the tree
	tree  fs.FS
	rows  []assets.Row
	files []string

	// Reconnect gives up after the limit
	giveUp int
	plan   []time.Duration
	page   string

	// Exhausted retries reach stalled in a browser
	srv     *httptest.Server
	faults  *atsFaults
	handle  session.Handle
	browser *browser.Browser

	// Connection states rendered without script
	state    assets.State
	rendered map[string]string
}

func (s *atsState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// setenv sets k to v (unsets it for v == "") until the scenario ends.
func (s *atsState) setenv(k, v string) error {
	old, had := os.LookupEnv(k)
	s.cleanups = append(s.cleanups, func() {
		if had {
			_ = os.Setenv(k, old)
		} else {
			_ = os.Unsetenv(k)
		}
	})
	if v == "" {
		return os.Unsetenv(k)
	}
	return os.Setenv(k, v)
}

func (s *atsState) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dsh-e2e-ats-")
	if err != nil {
		return "", err
	}
	s.cleanups = append(s.cleanups, func() { _ = os.RemoveAll(d) })
	return d, nil
}

// --- Scenario: Manifest covers the tree ---

func (s *atsState) theEmbeddedTree() error {
	s.tree = assets.Files()
	if s.tree == nil {
		return errors.New("assets.Files returned no tree")
	}
	return nil
}

func (s *atsState) walkManifest() error {
	s.rows = assets.Manifest()
	s.files = nil
	return fs.WalkDir(s.tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			s.files = append(s.files, p)
		}
		return err
	})
}

func (s *atsState) everyFileHasOneRow() error {
	if len(s.files) == 0 {
		return errors.New("the embedded tree holds no files")
	}
	count := map[string]int{}
	byPath := map[string]assets.Row{}
	for _, r := range s.rows {
		count[r.Path]++
		byPath[r.Path] = r
	}
	var errs []error
	for _, p := range s.files {
		if base := path.Base(p); base == "package.json" || strings.HasSuffix(base, ".map") {
			errs = append(errs, fmt.Errorf("%s: the tree holds a package manifest or generated output", p))
		}
		if count[p] != 1 {
			errs = append(errs, fmt.Errorf("%s has %d manifest rows, want 1", p, count[p]))
			continue
		}
		b, err := fs.ReadFile(s.tree, p)
		if err != nil {
			return err
		}
		r := byPath[p]
		if r.Hash != assets.Sum(b) || r.Bytes != int64(len(b)) {
			errs = append(errs, fmt.Errorf("%s: row hash %s, %d bytes; file hash %s, %d bytes", p, r.Hash, r.Bytes, assets.Sum(b), len(b)))
		}
		if r.Licence == "" || r.Source == "" || r.Version == "" {
			errs = append(errs, fmt.Errorf("%s: row %+v names no licence, source or version", p, r))
		}
	}
	if len(s.rows) != len(s.files) {
		errs = append(errs, fmt.Errorf("%d manifest rows for %d files: a row names no file", len(s.rows), len(s.files)))
	}
	if err := assets.Check(); err != nil {
		errs = append(errs, fmt.Errorf("assets.Check: %w", err))
	}
	return errors.Join(errs...)
}

func (s *atsState) htmxRowVersion(want string) error {
	for _, r := range s.rows {
		if r.Path == assets.HTMX {
			if r.Version != want {
				return fmt.Errorf("htmx row version %q, want %q", r.Version, want)
			}
			b, err := fs.ReadFile(s.tree, r.Path)
			if err != nil {
				return err
			}
			if !strings.Contains(string(b), `version:"`+want+`"`) {
				return fmt.Errorf("%s does not carry version %s", r.Path, want)
			}
			return nil
		}
	}
	return fmt.Errorf("no manifest row for %s", assets.HTMX)
}

// --- Scenario: Reconnect gives up after the limit ---

func (s *atsState) configGiveUp(n int) error {
	routes := web.New(web.Config{ReconnectGiveUp: n}, web.Options{})
	s.giveUp = routes.Config().ReconnectGiveUp
	if s.giveUp != n {
		return fmt.Errorf("web.Config.ReconnectGiveUp reads %d, want %d", s.giveUp, n)
	}
	return nil
}

func (s *atsState) computePlanAndRender(n int) error {
	// The plan drawn is the release plan: no test scale applies here.
	if err := s.setenv(assets.EnvReconnectScale, ""); err != nil {
		return err
	}
	s.plan = assets.ReconnectPlan(n)
	var b strings.Builder
	if err := shell.New(shell.WithReconnectGiveUp(s.giveUp)).Render(context.Background(), &b, ui.Req{Lang: "en"}, shell.Page{}); err != nil {
		return err
	}
	s.page = b.String()
	return nil
}

func (s *atsState) planIs(want string) error {
	parts := make([]string, len(s.plan))
	for i, d := range s.plan {
		parts[i] = d.String()
	}
	if got := strings.Join(parts, " "); got != want {
		return fmt.Errorf("assets.ReconnectPlan = %q, want %q", got, want)
	}
	return nil
}

var atsAttr = regexp.MustCompile(`<div id="ui-state"[^>]*\sdata-reconnect-delays="([^"]*)"[^>]*\sdata-reconnect-give-up="([^"]*)"`)

func (s *atsState) delaysAttrInOrder() error {
	m := atsAttr.FindAllStringSubmatch(s.page, -1)
	if len(m) != 1 {
		return fmt.Errorf("the shell has %d #ui-state elements with a reconnect plan:\n%s", len(m), s.page)
	}
	want := make([]string, len(s.plan))
	for i, d := range s.plan {
		want[i] = fmt.Sprint(d.Milliseconds())
	}
	if got := m[0][1]; got != strings.Join(want, " ") {
		return fmt.Errorf("data-reconnect-delays=%q, want %q", got, strings.Join(want, " "))
	}
	return nil
}

func (s *atsState) giveUpAttr(want string) error {
	m := atsAttr.FindStringSubmatch(s.page)
	if m == nil || m[2] != want {
		return fmt.Errorf("data-reconnect-give-up: %v, want %q", m, want)
	}
	return nil
}

// --- Scenario: Exhausted retries reach stalled in a browser ---

func (s *atsState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := browser.Preflight(ctx); err != nil {
		return fmt.Errorf("browser preflight (set %s): %w", browser.EnvBrowser, err)
	}
	return nil
}

func (s *atsState) appendMessage(text string) error {
	m, err := vocab.RestoreMessage(text, vocab.RoleUser, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	if err != nil {
		return err
	}
	_, err = s.handle.Append(context.Background(), d)
	return err
}

func atsApply(root *cordis.Context, name string, fn func(*cordis.Context) error) error {
	f, err := root.Apply(name, fn)
	if err != nil {
		return err
	}
	return f.Wait()
}

// serveBehindFaults is session s1 (two records, so its page's cursor is 2) on
// the real route table, host/assets, host/stream hub and shell, behind atsFaults.
func (s *atsState) serveBehindFaults() error {
	bg := context.Background()
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	root := cordis.New(cordis.WithExporters())
	s.cleanups = append(s.cleanups, root.Dispose)
	st, err := sqlite.Open(bg, filepath.Join(dir, "dsh.db"))
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, func() { _ = st.Close(bg) })
	cwd := filepath.Join(dir, "cwd")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		return err
	}
	s.handle, err = session.NewService(root, st, session.Config{}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s1", Cwd: cwd}})
	if err != nil {
		return err
	}
	h := s.handle
	s.cleanups = append(s.cleanups, func() { _ = h.Close(bg) })
	for i := 0; i < 2; i++ {
		if err := s.appendMessage(fmt.Sprint("m", i)); err != nil {
			return err
		}
	}
	q := query.New(st)
	var origin string
	routes := web.New(web.Config{ReconnectGiveUp: 8, ReconnectBurst: 1000},
		web.Options{Resolver: access.Stores{Sessions: q}, Origin: func() string { return origin },
			Peer: func(*http.Request) (listen.Peer, bool) { return atsOwner{}, true }})
	if err := atsApply(root, "deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := session.StoreKey.Provide(ctx, st); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	}); err != nil {
		return err
	}
	for _, c := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(hostassets.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(stream.Component, stream.Config{}) },
	} {
		cf, err := c()
		if err != nil {
			return err
		}
		if err := cf.Wait(); err != nil {
			return err
		}
	}
	hub, ok := stream.Key.Lookup(root)
	if !ok {
		return errors.New("no stream hub")
	}
	s.giveUp = routes.Config().ReconnectGiveUp
	sh := shell.New(shell.WithReconnectGiveUp(s.giveUp))
	if err := atsApply(root, "shell", func(ctx *cordis.Context) error {
		for _, name := range []string{shell.RegionNotices, shell.RegionNav, shell.RegionHeader} {
			if err := sh.Declare(ctx, shell.Region{Name: name, Kind: shell.List}); err != nil {
				return err
			}
		}
		return hub.Register(ctx, shell.Source(sh, nil))
	}); err != nil {
		return err
	}
	routes.SetLayout(sh.Render)
	s.faults = &atsFaults{next: routes, mode: "end"}
	s.srv = httptest.NewServer(s.faults)
	s.cleanups = append(s.cleanups, s.srv.Close)
	origin = s.srv.URL
	return nil
}

func (s *atsState) scaledPlan(n int, scale string) error {
	if s.giveUp != n {
		return fmt.Errorf("the route table's ReconnectGiveUp is %d, want %d", s.giveUp, n)
	}
	if err := s.setenv(assets.EnvReconnectScale, scale); err != nil {
		return err
	}
	if got := assets.Delays(assets.ReconnectPlan(n)); got != "10 20 40 80 160 300 300 300" {
		return fmt.Errorf("the test build draws delays %q at scale %s, want the plan scaled", got, scale)
	}
	return nil
}

func (s *atsState) chromiumLoads() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	s.cleanups = append(s.cleanups, cancel)
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	b, err := browser.New(ctx, filepath.Join(dir, "profile"))
	if err != nil {
		return err
	}
	s.browser = b
	s.cleanups = append(s.cleanups, func() { _ = b.Close() })
	if err := b.BeforeEachDocument(atsSpy); err != nil {
		return err
	}
	return b.Navigate(s.srv.URL + "/sessions/s1")
}

func (s *atsState) uiState() (string, error) {
	return browser.Eval[string](s.browser, `document.getElementById('ui-state').dataset.state`)
}

func atsAwait(what string, within time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(within)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		ok, err := cond()
		if err != nil {
			return fmt.Errorf("waiting for %s: %w", what, err)
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %v waiting for %s", within, what)
		}
		<-tick.C
	}
}

// atsHold holds a window of d, checking seen on a 20 ms tick, and returns when
// the window passes or, earlier, once seen holds; the caller then judges.
func atsHold(d time.Duration, seen func() bool) {
	window := time.NewTimer(d)
	defer window.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !seen() {
		select {
		case <-window.C:
			return
		case <-tick.C:
		}
	}
}

func (s *atsState) awaitState(want string, within time.Duration) error {
	return atsAwait("#ui-state "+want, within, func() (bool, error) {
		st, err := s.uiState()
		return st == want, err
	})
}

func (s *atsState) stalledAfter(want string, n int) error {
	if err := s.awaitState(want, 15*time.Second); err != nil {
		return fmt.Errorf("%w (%d stream requests so far)", err, s.faults.requests())
	}
	if got := s.faults.requests(); got != n {
		return fmt.Errorf("%d stream requests before %s, want 1 + 8 = %d", got, want, n)
	}
	return nil
}

func (s *atsState) stalledLabel(want string) error {
	got, err := s.browser.Text(`#ui-state [data-ui-state="stalled"]`)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("stalled label %q, want %q", got, want)
	}
	return nil
}

func (s *atsState) quietFor(secs int) error {
	before := s.faults.requests()
	// Hold the window, ending it early once a stream request arrives.
	atsHold(time.Duration(secs)*time.Second, func() bool { return s.faults.requests() != before })
	if got := s.faults.requests(); got != before {
		return fmt.Errorf("%d stream requests in the %d s after stalled, want none", got-before, secs)
	}
	if st, err := s.uiState(); err != nil || st != "stalled" {
		return fmt.Errorf("#ui-state %q (%v) after %d s, want stalled", st, err, secs)
	}
	return nil
}

func (s *atsState) clickTryAgain() error {
	return s.browser.Click("[data-ui-retry]")
}

func (s *atsState) stillStalledAfter(n int, want string) error {
	if err := atsAwait("the retry's stream request", 5*time.Second, func() (bool, error) {
		return s.faults.requests() >= n, nil
	}); err != nil {
		return err
	}
	// Hold 1 s for a further request, ending it early once one arrives.
	atsHold(time.Second, func() bool { return s.faults.requests() != n })
	got := s.faults.requests()
	st, err := s.uiState()
	if err != nil {
		return err
	}
	if got != n || st != want {
		return fmt.Errorf("after one try again: %d stream requests, #ui-state %s; want %d, %s", got, st, n, want)
	}
	return nil
}

func (s *atsState) removeFaultAndRetry() error {
	s.faults.set("pass")
	return s.clickTryAgain()
}

func (s *atsState) readsLive(want string) error {
	return s.awaitState(want, 5*time.Second)
}

func (s *atsState) noGapInIDs() error {
	for _, m := range []string{"m2", "m3"} {
		if err := s.appendMessage(m); err != nil {
			return err
		}
	}
	var ids []string
	if err := atsAwait("the new session events", 5*time.Second, func() (bool, error) {
		var err error
		ids, err = browser.Eval[[]string](s.browser, `window.__dsh.ids`)
		return len(ids) >= 2, err
	}); err != nil {
		return err
	}
	if got := strings.Join(ids, " "); got != "s1:2 s1:3" {
		return fmt.Errorf("event ids %q, want s1:2 s1:3 straight after the page's cursor 2", got)
	}
	if n := s.faults.requests(); n != 11 {
		return fmt.Errorf("%d stream requests, want 11 (1 + 8 + two tries)", n)
	}
	if st, err := s.uiState(); err != nil || st != "live" {
		return fmt.Errorf("#ui-state %q (%v) after the events, want live", st, err)
	}
	return nil
}

// --- Scenario Outline: Connection states rendered without script ---

func (s *atsState) indicatorIn(state string) error {
	for _, st := range assets.States() {
		if string(st) == state {
			s.state = st
			return ui.Check()
		}
	}
	return fmt.Errorf("%q is not one of the eight states %v", state, assets.States())
}

func (s *atsState) renderBoth() error {
	// The goldens hold the release plan: no test scale applies here.
	if err := s.setenv(assets.EnvReconnectScale, ""); err != nil {
		return err
	}
	s.rendered = map[string]string{}
	for _, lang := range ui.Langs {
		h, err := assets.NewIndicator(s.state, 3, 8).HTML(ui.Req{Lang: lang})
		if err != nil {
			return err
		}
		s.rendered[lang] = h.String()
	}
	return nil
}

func (s *atsState) equalsGolden(name string) error {
	file := filepath.Join(atsGoldens, name+".golden")
	b, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("the committed golden %s: %w", file, err)
	}
	var got strings.Builder
	for _, lang := range ui.Langs {
		got.WriteString(lang + ":\n" + s.rendered[lang] + "\n")
	}
	// A checkout may turn the golden's line endings into CRLF.
	if want := strings.ReplaceAll(string(b), "\r\n", "\n"); want != got.String() {
		return fmt.Errorf("#ui-state %s differs from %s:\n%s", s.state, file, golden.Diff(want, got.String()))
	}
	return nil
}

var atsShown = regexp.MustCompile(`<span class="ui-state-label" data-ui-state="([a-z]+)">([^<]*)</span>`)

func (s *atsState) onlyLabelShown(state, en, zh string) error {
	for lang, want := range map[string]string{"en": en, "zh": zh} {
		h, ok := s.rendered[lang]
		if !ok {
			return fmt.Errorf("not rendered in %s", lang)
		}
		m := atsShown.FindAllStringSubmatch(h, -1)
		if len(m) != 1 || m[0][1] != state || m[0][2] != want {
			return fmt.Errorf("%s: shown labels %v, want only %s reading %q", lang, m, state, want)
		}
	}
	return nil
}

func (s *atsState) retryOnlyWhenStalled() error {
	for lang, h := range s.rendered {
		shown := strings.Contains(h, `data-ui-retry>`)
		if shown != (s.state == assets.Stalled) {
			return fmt.Errorf("%s %s: try again shown %v", s.state, lang, shown)
		}
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_asset_tree_stream_script_and_connection_state(ctx *godog.ScenarioContext) {
	s := &atsState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^the embedded asset tree$`, s.theEmbeddedTree)
	ctx.Step(`^the manifest test walks it$`, s.walkManifest)
	ctx.Step(`^every file has exactly one manifest row with matching hash and size and a licence$`, s.everyFileHasOneRow)
	ctx.Step(`^the htmx row reads version "([^"]*)"$`, s.htmxRowVersion)

	ctx.Step(`^web\.Config\.ReconnectGiveUp is (\d+)$`, s.configGiveUp)
	ctx.Step(`^assets\.ReconnectPlan\((\d+)\) is computed and the shell is rendered$`, s.computePlanAndRender)
	ctx.Step(`^the plan is exactly "([^"]*)"$`, s.planIs)
	ctx.Step(`^the shell's data-reconnect-delays attribute lists them in that order$`, s.delaysAttrInOrder)
	ctx.Step(`^data-reconnect-give-up reads "([^"]*)"$`, s.giveUpAttr)

	ctx.Step(`^the Chromium preflight passes$`, s.preflight)
	ctx.Step(`^the session page and the stream hub served behind a fault server that ends every stream at once$`, s.serveBehindFaults)
	ctx.Step(`^ReconnectGiveUp is (\d+) and the delay plan is scaled by DSH_TEST_RECONNECT_SCALE "([^"]*)"$`, s.scaledPlan)
	ctx.Step(`^Chromium loads the session page$`, s.chromiumLoads)
	ctx.Step(`^#ui-state reads "([^"]*)" after exactly (\d+) stream requests$`, s.stalledAfter)
	ctx.Step(`^the stalled label reads "([^"]*)"$`, s.stalledLabel)
	ctx.Step(`^no further stream request arrives in the next (\d+) seconds$`, s.quietFor)
	ctx.Step(`^the user clicks "try again"$`, s.clickTryAgain)
	ctx.Step(`^exactly (\d+) stream requests have been made and #ui-state still reads "([^"]*)"$`, s.stillStalledAfter)
	ctx.Step(`^the fault is removed and the user clicks "try again"$`, s.removeFaultAndRetry)
	ctx.Step(`^#ui-state reads "([^"]*)"$`, s.readsLive)
	ctx.Step(`^new session events arrive with no gap in event ids$`, s.noGapInIDs)

	ctx.Step(`^the #ui-state indicator in state "([^"]*)"$`, s.indicatorIn)
	ctx.Step(`^it is rendered in en and zh$`, s.renderBoth)
	ctx.Step(`^it equals the committed golden "([^"]*)"$`, s.equalsGolden)
	ctx.Step(`^only the "([^"]*)" label is shown, reading "([^"]*)" in en and "([^"]*)" in zh$`, s.onlyLabelShown)
	ctx.Step(`^the "try again" button is shown only when the state is stalled$`, s.retryOnlyWhenStalled)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_asset_tree_stream_script_and_connection_state(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_asset_tree_stream_script_and_connection_state,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_asset_tree_stream_script_and_connection_state.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
