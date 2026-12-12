//go:build e2e

package e2e

// Step definitions of
// dh_s_20_ui_shell_and_design_system_dh_s_20_gallery_walk_and_stage_record.feature:
// Stage 3.14, DH-S-20's gallery walk and stage record.
//
// "Gallery walk recorded per browser" (TC-26m, M3-C-7; proof: service:chromium)
// preflights the browser (DSH_BROWSER, else the runner's Chrome; a missing one
// fails the scenario, nothing skips), serves the real /gallery (ui.shell,
// ui.theme, ui.menu and ui.gallery on an in-process host/web route table) and
// walks it by keyboard alone in en and zh, light and dark, in headless Chromium.
// It then reads the per-browser rows of the DH-S-20 record: the committed
// docs/stories/harness-DSH-M3/evidence/DH-S-20.md, else (while the repository
// holds no M3 record) the stage's committed fixture record.
//
// "Built check over the live record" (proof: golden, state-relative) runs the
// built harness-gate binary over the repository and checks its exit code against
// the files it reads, then over the stage fixture entered after a closed M2 (the
// committed golden is the oracle of its output) and over copies with one
// condition broken.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

var gwsOuterT *testing.T

const (
	gwsStory   = "harness:DSH-M3"
	gwsEvDir   = "docs/stories/harness-DSH-M3/evidence"
	gwsIndex   = "test/harness/acceptance-index.yaml"
	gwsFixture = "tools/harness-gate/testdata/closure/m3/ready_s20"
	gwsM2Close = "tools/harness-gate/testdata/entry/m3/m2_closed"
	gwsM2Open  = "tools/harness-gate/testdata/entry/m3/m2_open"
	gwsRemoved = "(the line removed)"
)

var gwsSHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// gwsWalk is what one keyboard walk of /gallery saw.
type gwsWalk struct {
	lang, scheme string
	want         []string // the gallery's tabbable controls, by data-gws key
	reached      map[string]bool
	missed       []string // each unreached control, with its markup
	left         string   // where focus went when it left the gallery
	htmlLang     string
	appearance   string
	colorScheme  string
	title        string
}

type gwsState struct {
	root        string
	info        browser.Info
	browser     *browser.Browser
	walks       []*gwsWalk
	overlay     error
	fixture     string // the stage fixture record's text, once the check accepts it
	livePresent bool   // the live record is committed at HEAD
	recordKnown bool   // livePresent was established
	gate        string // built harness-gate binary
	code        int
	out         string
	cleanups    []func()
}

func gwsIsFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func gwsRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if gwsIsFile(filepath.Join(dir, "go.work")) && gwsIsFile(filepath.Join(dir, filepath.FromSlash(gwsIndex))) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no repository root (go.work + test/harness/acceptance-index.yaml) above the working directory")
		}
		dir = parent
	}
}

func (s *gwsState) ensureRoot() error {
	if s.root != "" {
		return nil
	}
	r, err := gwsRepoRoot()
	s.root = r
	return err
}

func gwsNorm(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// ---- Scenario: Gallery walk recorded per browser ----

func (s *gwsState) preflight(fn, env string) error {
	if fn != "browser.Preflight" || env != browser.EnvBrowser {
		return fmt.Errorf("unexpected preflight %q / %q", fn, env)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("browser preflight (set %s): %w", browser.EnvBrowser, err)
	}
	if info.Version == "" || info.Major < browser.MinMajor {
		return fmt.Errorf("preflight passed with %+v: no version at or above major %d", info, browser.MinMajor)
	}
	s.info = info
	gwsOuterT.Logf("browser: %s %s (%s, from %s)", info.Product, info.Version, info.Path, info.Source)
	return nil
}

type gwsOwner struct{}

func (gwsOwner) ID() string                  { return "p1" }
func (gwsOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (gwsOwner) Context() context.Context    { return context.Background() }
func (gwsOwner) FormToken() string           { return "form-p1" }

func gwsProvided[T any](_ T, err error) error { return err }

// gallery serves the composed page the operator walks: the shell, ui.theme with
// scheme as the principal's appearance, the kit's islands (ui.menu) and
// ui.gallery on a host/web route table, with the embedded assets.
func (s *gwsState) gallery(scheme theme.Appearance) (*httptest.Server, error) {
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return gwsOwner{}, true }})
	root := testkit.Tree(gwsOuterT)
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		return errors.Join(
			gwsProvided(web.Key.Provide(ctx, routes)),
			gwsProvided(access.Key.Provide(ctx, access.NewService(ctx))),
			gwsProvided(stream.Key.Provide(ctx, stream.New())),
			gwsProvided(prefs.Key.Provide(ctx, prefs.NewMemory())),
		)
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return nil, err
	}
	for _, u := range []struct {
		c   *cordis.Component
		cfg any
	}{{shell.Component, cordis.None{}}, {theme.Component, theme.Config{Default: scheme}}, {menu.Component, cordis.None{}}, {gallery.Component, cordis.None{}}} {
		f, err := root.Use(u.c, u.cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return nil, fmt.Errorf("use %T: %w", u.c, err)
		}
	}
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	// As internal/ui/gallery's browser test: the shell's stream script opens
	// /events, which host/stream serves in the product; here it stays open and
	// quiet. The browser asks for /favicon.ico.
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("/", routes)
	srv := httptest.NewServer(mux)
	s.cleanups = append(s.cleanups, func() { srv.CloseClientConnections(); srv.Close() })
	return srv, nil
}

// gwsMark gives each tabbable control of #gallery a data-gws key (a radio group
// shares one, as Tab enters a group once) and returns the keys in page order.
const gwsMark = `(() => {
  const g = document.getElementById('gallery');
  const sel = 'a[href], button, input:not([type=hidden]), select, textarea, summary, [tabindex]';
  const out = [];
  let n = 0;
  for (const el of g.querySelectorAll(sel)) {
    if (el.tabIndex < 0 || el.matches(':disabled') || el.closest('[inert]') ||
        !el.checkVisibility({ visibilityProperty: true })) continue;
    let key;
    if (el.matches('input[type=radio]') && el.name) {
      key = 'radio:' + el.name;
      for (const r of g.querySelectorAll('input[type=radio]')) if (r.name === el.name) r.dataset.gws = key;
    } else {
      key = el.dataset.gws || ('c' + (n++));
      el.dataset.gws = key;
    }
    if (!out.includes(key)) out.push(key);
  }
  return out;
})()`

type gwsFocus struct {
	Key    string `json:"key"`
	Inside bool   `json:"inside"`
	Where  string `json:"where"`
}

const gwsActive = `(() => {
  const a = document.activeElement;
  const g = document.getElementById('gallery');
  return { key: (a && a.dataset && a.dataset.gws) || '', inside: !!(a && g.contains(a)),
    where: a ? a.outerHTML.slice(0, 120) : '' };
})()`

// gwsSettle lets a key's events, and what they schedule, run.
const gwsSettle = `new Promise((r) => setTimeout(() => requestAnimationFrame(() => r(true)), 30))`

func (s *gwsState) press(k string) error {
	if err := s.browser.Press(k); err != nil {
		return err
	}
	_, err := browser.Eval[bool](s.browser, gwsSettle)
	return err
}

func (s *gwsState) openBrowser() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	s.cleanups = append(s.cleanups, cancel)
	b, err := browser.New(ctx, filepath.Join(gwsOuterT.TempDir(), "profile"))
	if err != nil {
		return err
	}
	s.browser = b
	s.cleanups = append(s.cleanups, func() { _ = b.Close() })
	return nil
}

func (s *gwsState) walkOne(srv *httptest.Server, lang, scheme string) (*gwsWalk, error) {
	if err := s.browser.SetCookie(srv.URL, web.CookieLang, lang); err != nil {
		return nil, err
	}
	if err := s.browser.Navigate(srv.URL + gallery.RoutePattern); err != nil {
		return nil, err
	}
	if err := s.browser.WaitVisible("#gallery-title"); err != nil {
		return nil, err
	}
	// Mark only after every island of the gallery has upgraded: an upgraded
	// combobox hides its no-script filter button and moves among its options by
	// arrow keys, and upgraded tabs keep one tab stop (roving tabindex), so the
	// no-script tab stops are not the page's. The loader imports an island only
	// once it is shown, so each one is scrolled into view first.
	if _, err := browser.Eval[bool](s.browser, `(async () => {
	  for (const el of document.querySelectorAll('#gallery [data-island]')) {
	    el.scrollIntoView({ block: 'center' });
	    await customElements.whenDefined(el.localName);
	  }
	  window.scrollTo(0, 0);
	  return `+gwsSettle+`;
	})()`); err != nil {
		return nil, fmt.Errorf("%s/%s: the gallery's islands did not upgrade: %w", lang, scheme, err)
	}
	w := &gwsWalk{lang: lang, scheme: scheme, reached: map[string]bool{}}
	var err error
	if w.want, err = browser.Eval[[]string](s.browser, gwsMark); err != nil {
		return nil, err
	}
	if len(w.want) == 0 {
		return nil, fmt.Errorf("%s/%s: the gallery has no tabbable control", lang, scheme)
	}
	type look struct {
		Lang, Appearance, ColorScheme, Title string
	}
	l, err := browser.Eval[look](s.browser, `(() => { const h = document.documentElement; return {
	  Lang: h.lang, Appearance: h.dataset.appearance || '', ColorScheme: getComputedStyle(h).colorScheme,
	  Title: document.getElementById('gallery-title').textContent.trim() }; })()`)
	if err != nil {
		return nil, err
	}
	w.htmlLang, w.appearance, w.colorScheme, w.title = l.Lang, l.Appearance, l.ColorScheme, l.Title
	// A headless page has no focus until a real click; the walk starts at the
	// gallery's heading, so Tab next reaches its first control.
	if err := s.browser.Click("#gallery-title"); err != nil {
		return nil, err
	}
	entered := false
	for i := 0; i < 2*len(w.want)+40; i++ {
		if err := s.press(kb.Tab); err != nil {
			return nil, err
		}
		f, err := browser.Eval[gwsFocus](s.browser, gwsActive)
		if err != nil {
			return nil, err
		}
		if !f.Inside {
			if entered {
				w.left = f.Where
				break
			}
			continue
		}
		entered = true
		if f.Key != "" {
			w.reached[f.Key] = true
		}
	}
	for _, k := range w.want {
		if !w.reached[k] {
			d, err := browser.Eval[string](s.browser, `(() => { const e = document.querySelector('[data-gws=`+strconv.Quote(k)+`]'); return e.outerHTML.slice(0, 160); })()`)
			if err != nil {
				return nil, err
			}
			w.missed = append(w.missed, k+" "+d)
		}
	}
	return w, nil
}

// overlayRoundTrip opens the first overlay opener's dialog with Enter and closes
// it with Escape, focus returning to the opener.
func (s *gwsState) overlayRoundTrip() error {
	id, err := browser.Eval[string](s.browser, `(() => { const o = document.querySelector('[id^="gallery-open-"]'); if (!o) return ''; o.focus(); return o.id; })()`)
	if err != nil {
		return err
	}
	if id == "" {
		return errors.New("the gallery has no overlay opener")
	}
	if err := s.press(kb.Enter); err != nil {
		return err
	}
	if err := gwsAwait("the dialog open", 10*time.Second, func() (bool, error) {
		return browser.Eval[bool](s.browser, `!!document.querySelector('#dialogs dialog[open]')`)
	}); err != nil {
		return fmt.Errorf("Enter on %s: %w", id, err)
	}
	if err := s.press(kb.Escape); err != nil {
		return err
	}
	return gwsAwait("the dialog closed and focus back on "+id, 10*time.Second, func() (bool, error) {
		return browser.Eval[bool](s.browser, `!document.querySelector('#dialogs dialog[open]') && document.activeElement && document.activeElement.id === `+strconv.Quote(id))
	})
}

func gwsAwait(what string, within time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(within)
	tick := time.NewTicker(25 * time.Millisecond)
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

func (s *gwsState) walk(path, en, zh, light, dark string) error {
	if path != gallery.RoutePattern {
		return fmt.Errorf("the gallery's route is %s, not %s", gallery.RoutePattern, path)
	}
	if err := s.openBrowser(); err != nil {
		return err
	}
	for _, scheme := range []string{light, dark} {
		srv, err := s.gallery(theme.Appearance(scheme))
		if err != nil {
			return err
		}
		for _, lang := range []string{en, zh} {
			w, err := s.walkOne(srv, lang, scheme)
			if err != nil {
				return fmt.Errorf("walk %s/%s: %w", lang, scheme, err)
			}
			s.walks = append(s.walks, w)
			gwsOuterT.Logf("walk %s/%s: %d of %d controls reached by Tab", lang, scheme, len(w.reached), len(w.want))
		}
		if scheme == dark {
			s.overlay = s.overlayRoundTrip()
		}
	}
	return nil
}

func (s *gwsState) everyControlReached() error {
	if len(s.walks) != 4 {
		return fmt.Errorf("%d walks, want en and zh in light and dark", len(s.walks))
	}
	for _, w := range s.walks {
		if len(w.missed) > 0 {
			return fmt.Errorf("walk %s/%s: Tab never reached %d of %d controls (focus left the gallery to %q):\n%s",
				w.lang, w.scheme, len(w.missed), len(w.want), w.left, strings.Join(w.missed, "\n"))
		}
	}
	return nil
}

func (s *gwsState) drawnInLanguageAndScheme() error {
	for _, w := range s.walks {
		want := msg.Table(w.lang)[msg.GalleryTitle]
		if w.htmlLang != w.lang || w.title != want || want == "" {
			return fmt.Errorf("walk %s/%s: <html lang=%q>, title %q; want lang %q, title %q", w.lang, w.scheme, w.htmlLang, w.title, w.lang, want)
		}
		if w.appearance != w.scheme || w.colorScheme != w.scheme {
			return fmt.Errorf("walk %s/%s: data-appearance %q, color-scheme %q; want %q", w.lang, w.scheme, w.appearance, w.colorScheme, w.scheme)
		}
	}
	if s.walks[0].title == s.walks[1].title {
		return fmt.Errorf("en and zh draw the same title %q", s.walks[0].title)
	}
	if errs := s.browser.Evidence().ConsoleErrors; len(errs) != 0 {
		return fmt.Errorf("console errors during the walk: %q", errs)
	}
	return s.browser.Err()
}

func (s *gwsState) overlayOpened() error { return s.overlay }

// gwsReadRepo is the text of the repository file rel.
func (s *gwsState) gwsReadRepo(rel string) (string, error) {
	if err := s.ensureRoot(); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	return gwsNorm(string(b)), nil
}

func (s *gwsState) git(args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = s.root
	return cmd.Run()
}

// recordState is whether rel is committed: true when it is in HEAD and the work
// tree holds it unchanged, false when it is in neither; anything between (an
// uncommitted, modified or deleted copy) is an error, so no step reads a record
// that is not the committed one.
func (s *gwsState) recordState(rel string) (bool, error) {
	if err := s.ensureRoot(); err != nil {
		return false, err
	}
	if err := s.git("rev-parse", "--is-inside-work-tree"); err != nil {
		return false, fmt.Errorf("%s is not a git work tree: %w", s.root, err)
	}
	inHead := s.git("cat-file", "-e", "HEAD:"+rel) == nil
	onDisk := gwsIsFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	switch {
	case inHead && onDisk:
		if err := s.git("diff", "--quiet", "HEAD", "--", rel); err != nil {
			return false, fmt.Errorf("%s differs from its committed copy at HEAD", rel)
		}
		return true, nil
	case !inHead && !onDisk:
		return false, nil
	case onDisk:
		return false, fmt.Errorf("%s is in the work tree but not committed at HEAD", rel)
	default:
		return false, fmt.Errorf("%s is committed at HEAD but missing from the work tree", rel)
	}
}

// gwsTable is the first markdown table under heading in src, its columns keyed by
// lower-cased header, backticks dropped.
func gwsTable(src, heading string) []map[string]string {
	lines := strings.Split(src, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == heading })
	if i < 0 {
		return nil
	}
	cells := func(l string) []string {
		l = strings.TrimSpace(l)
		l = strings.TrimSuffix(strings.TrimPrefix(l, "|"), "|")
		var out []string
		for _, c := range strings.Split(l, "|") {
			out = append(out, strings.TrimSpace(strings.ReplaceAll(c, "`", "")))
		}
		return out
	}
	var head []string
	var rows []map[string]string
	for _, l := range lines[i+1:] {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			break
		}
		if !strings.HasPrefix(t, "|") {
			if head != nil {
				break
			}
			continue
		}
		c := cells(t)
		switch {
		case head == nil:
			for _, h := range c {
				head = append(head, strings.ToLower(h))
			}
		case strings.Trim(strings.Join(c, ""), "-: ") == "":
		default:
			r := map[string]string{}
			for j, h := range head {
				if j < len(c) {
					r[h] = c[j]
				}
			}
			rows = append(rows, r)
		}
	}
	return rows
}

// gwsSection is the text under the first line starting with heading, up to the next
// heading (as m3Section in tools/harness-gate/m3close_test.go).
func gwsSection(src, heading string) string {
	lines := strings.Split(src, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), heading) })
	if i < 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range lines[i+1:] {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			break
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// gwsWalkProblems names what a DH-S-20 record owes beyond the gate (Stage 3.14 steps
// 2 and 3): the "### Manual checks" rows (TC-26m, M3-C-7) and the held-open rows H-9
// and H-22 under "### Open items". It keeps the same conditions as the stage's oracle,
// m3S20RecordOracle in tools/harness-gate/m3close_test.go; change both together.
func gwsWalkProblems(src string) []string {
	rows := gwsTable(src, "### Manual checks")
	row := func(name string) map[string]string {
		for _, r := range rows {
			if strings.Contains(strings.ToLower(r["browser"]), name) {
				return r
			}
		}
		return nil
	}
	var out []string
	if r := row("chrom"); r == nil || r["label"] != "manual" || r["version"] == "" || r["seen"] == "" {
		out = append(out, fmt.Sprintf("Chromium: want a manual row with the browser name, version and what was seen, got %v", r))
	}
	if r := row("firefox"); r == nil || r["label"] != "manual" || r["seen"] == "" {
		out = append(out, fmt.Sprintf("Firefox: want a manual row with what was seen, got %v", r))
	}
	if r := row("safari"); r == nil || r["label"] != "not run" || r["seen"] == "" {
		out = append(out, fmt.Sprintf("Safari: want a not run row with its reason, got %v", r))
	}
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r["label"]+" "+r["seen"]), "passed") {
			out = append(out, fmt.Sprintf("%s: reads passed (M3-C-7)", r["browser"]))
		}
	}
	open := gwsSection(src, "### Open items")
	for _, h := range []string{"H-9", "H-22"} {
		if !regexp.MustCompile(`\|\s*` + h + `\s*\|`).MatchString(open) {
			out = append(out, h+": want a held-open row under ### Open items")
		}
	}
	return out
}

// fixtureAccepted proves the record check over the stage's fixture record; it is
// the fixture's rows, not the live record's, that this step reports on.
func (s *gwsState) fixtureAccepted(rel, chromium, firefox, safari, word string) error {
	if rel != gwsFixture+"/"+gwsEvDir+"/DH-S-20.md" {
		return fmt.Errorf("the stage fixture record is %s/%s/DH-S-20.md, not %s", gwsFixture, gwsEvDir, rel)
	}
	if err := gwsLabels(chromium, firefox, safari, word); err != nil {
		return err
	}
	src, err := s.gwsReadRepo(rel)
	if err != nil {
		return err
	}
	if len(gwsTable(src, "### Manual checks")) == 0 {
		return fmt.Errorf("%s has no ### Manual checks rows", rel)
	}
	if p := gwsWalkProblems(src); len(p) > 0 {
		return fmt.Errorf("the record check refuses the fixture record %s: %v", rel, p)
	}
	s.fixture = src
	gwsOuterT.Logf("record check accepts the fixture record %s (fixture rows, not the operator's)", rel)
	return nil
}

func gwsLabels(chromium, firefox, safari, word string) error {
	if chromium != "manual" || firefox != "manual" || safari != "not run" || word != "passed" {
		return fmt.Errorf("the record's labels are Chromium manual, Firefox manual, Safari not run, never passed; got %q %q %q %q", chromium, firefox, safari, word)
	}
	return nil
}

// liveRecord holds the committed live record to the record check; while it is not
// committed it proves only that the built check refuses DH-S-20 for it, and says
// so: the operator's per-browser rows are then not proven.
func (s *gwsState) liveRecord(rel, missing string) error {
	if rel != gwsEvDir+"/DH-S-20.md" {
		return fmt.Errorf("the live record is %s/DH-S-20.md, not %s", gwsEvDir, rel)
	}
	present, err := s.recordState(rel)
	if err != nil {
		return err
	}
	if present {
		src, err := s.gwsReadRepo(rel)
		if err != nil {
			return err
		}
		if len(gwsTable(src, "### Manual checks")) == 0 {
			return fmt.Errorf("%s has no ### Manual checks rows", rel)
		}
		if p := gwsWalkProblems(src); len(p) > 0 {
			return fmt.Errorf("the record check refuses the live record %s: %v", rel, p)
		}
		for _, r := range gwsTable(src, "### Manual checks") {
			gwsOuterT.Logf("%s: %s %q %s, seen %q", rel, r["label"], r["browser"], r["version"], r["seen"])
		}
		return nil
	}
	code, out, err := s.runGate(gwsReadyArgs("DH-S-20", s.root)...)
	if err != nil {
		return err
	}
	if code != 1 || !slices.ContainsFunc(gwsBlockers(out), func(l string) bool { return strings.Contains(l, missing) }) {
		return fmt.Errorf("%s is not committed, yet ready DH-S-20 --built exits %d without a blocker naming %q:\n%s", rel, code, missing, out)
	}
	gwsOuterT.Logf("NOT PROVEN: %s is not committed, so the operator's per-browser rows are not proven; ready DH-S-20 --built refuses the stage naming %q", rel, missing)
	return nil
}

// gwsWalkChanges are the record damages the walk check must refuse.
var gwsWalkChanges = map[string]func(string) string{
	"chromium label reads passed": func(s string) string {
		return gwsRowEdit(s, "chrom", func(c []string) { c[3] = " passed " })
	},
	"chromium version cleared": func(s string) string { return gwsRowEdit(s, "chrom", func(c []string) { c[2] = "  " }) },
	"chromium seen cleared":    func(s string) string { return gwsRowEdit(s, "chrom", func(c []string) { c[4] = "  " }) },
	"firefox row removed":      func(s string) string { return gwsRowEdit(s, "firefox", nil) },
	"firefox seen cleared":     func(s string) string { return gwsRowEdit(s, "firefox", func(c []string) { c[4] = "  " }) },
	"safari reason cleared":    func(s string) string { return gwsRowEdit(s, "safari", func(c []string) { c[4] = "  " }) },
	"safari label reads passed": func(s string) string {
		return gwsRowEdit(s, "safari", func(c []string) { c[3] = " passed " })
	},
	"H-22 row removed": func(s string) string { return gwsOpenRowRemove(s, "H-22") },
	"H-9 row removed":  func(s string) string { return gwsOpenRowRemove(s, "H-9") },
}

// gwsOpenRowRemove removes the "### Open items" row whose first cell is id.
func gwsOpenRowRemove(src, id string) string {
	lines := strings.Split(src, "\n")
	in := false
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			in = strings.HasPrefix(t, "### Open items")
			continue
		}
		if c := strings.Split(t, "|"); in && len(c) > 2 && strings.TrimSpace(c[1]) == id {
			return strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")
		}
	}
	return src
}

// gwsRowEdit edits (or, with a nil edit, removes) the "### Manual checks" row
// naming browser; c holds the row's cells split on "|", the browser cell at 1.
func gwsRowEdit(src, name string, edit func([]string)) string {
	lines := strings.Split(src, "\n")
	in := false
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			in = t == "### Manual checks"
			continue
		}
		c := strings.Split(t, "|")
		if !in || len(c) < 6 || !strings.Contains(strings.ToLower(c[1]), name) {
			continue
		}
		if edit == nil {
			return strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")
		}
		edit(c)
		lines[i] = strings.Join(c, "|")
		return strings.Join(lines, "\n")
	}
	return src
}

func (s *gwsState) walkCheckLive(t *godog.Table) error {
	if s.fixture == "" {
		return errors.New("the fixture record was not read: the record check has not accepted it")
	}
	record := gwsFixture + "/" + gwsEvDir + "/DH-S-20.md"
	for _, row := range t.Rows[1:] {
		change, name := row.Cells[0].Value, row.Cells[1].Value
		f, ok := gwsWalkChanges[change]
		if !ok {
			return fmt.Errorf("no record change %q", change)
		}
		broken := f(s.fixture)
		if broken == s.fixture {
			return fmt.Errorf("%s: change %q leaves the record as it was", record, change)
		}
		if !slices.ContainsFunc(gwsWalkProblems(broken), func(p string) bool { return strings.HasPrefix(p, name+":") }) {
			return fmt.Errorf("%s with %q: the walk check finds %q, want one naming %s", record, change, gwsWalkProblems(broken), name)
		}
	}
	// The held-open rows are part of the same record check (m3S20RecordOracle), so
	// their removal is refused whatever the scenario's table lists.
	for _, h := range []string{"H-9", "H-22"} {
		broken := gwsWalkChanges[h+" row removed"](s.fixture)
		if broken == s.fixture {
			return fmt.Errorf("%s has no ### Open items row %s", record, h)
		}
		if !slices.ContainsFunc(gwsWalkProblems(broken), func(p string) bool { return strings.HasPrefix(p, h+":") }) {
			return fmt.Errorf("%s without %s: the record check finds %q, want one naming %s", record, h, gwsWalkProblems(broken), h)
		}
	}
	return nil
}

// gateTests runs the named harness-gate unit tests of the impl.
func (s *gwsState) gateTests(names ...string) error {
	if err := s.ensureRoot(); err != nil {
		return err
	}
	cmd := exec.Command("go", "test", "-run", "^("+strings.Join(names, "|")+")$", "-v", ".")
	cmd.Dir = filepath.Join(s.root, "tools", "harness-gate")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("harness-gate %v did not pass: %v\n%s", names, err, out)
	}
	for _, n := range names {
		if !strings.Contains(string(out), "--- PASS: "+n+" ") || strings.Contains(string(out), "--- SKIP: "+n+" ") {
			return fmt.Errorf("harness-gate %s did not pass without skipping:\n%s", n, out)
		}
	}
	return nil
}

func (s *gwsState) gateTest(name string) error { return s.gateTests(name) }

func (s *gwsState) gateTests3(a, b, c string) error { return s.gateTests(a, b, c) }

// ---- Scenario: Built check over the live record ----

func (s *gwsState) committed(record, index string) error {
	if record != gwsEvDir+"/DH-S-20.md" || index != gwsIndex {
		return fmt.Errorf("unexpected record %q / index %q", record, index)
	}
	in, err := s.recordState(index)
	if err != nil {
		return err
	}
	if !in {
		return fmt.Errorf("no committed %s", index)
	}
	if s.livePresent, err = s.recordState(record); err != nil {
		return err
	}
	if s.livePresent {
		gwsOuterT.Logf("%s is committed at HEAD: the built check judges it", record)
	} else {
		gwsOuterT.Logf("%s is not committed: the built check must refuse DH-S-20 for it", record)
	}
	s.recordKnown = true
	return nil
}

func (s *gwsState) buildGate() error {
	if s.gate != "" {
		return nil
	}
	if err := s.ensureRoot(); err != nil {
		return err
	}
	bin := filepath.Join(gwsOuterT.TempDir(), "harness-gate")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = filepath.Join(s.root, "tools", "harness-gate")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build harness-gate: %v\n%s", err, out)
	}
	s.gate = bin
	return nil
}

// runGate runs the built gate; exit 2 (a usage or input error) fails the step.
func (s *gwsState) runGate(args ...string) (int, string, error) {
	if err := s.buildGate(); err != nil {
		return 0, "", err
	}
	out, err := exec.Command(s.gate, args...).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, gwsNorm(string(out)), nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return 1, gwsNorm(string(out)), nil
	default:
		return 0, "", fmt.Errorf("harness-gate %v: %v\n%s", args, err, out)
	}
}

func gwsReadyArgs(stage, root string) []string {
	return []string{"ready", "--story", gwsStory, "--stage", stage, "--built", "--root", root}
}

func (s *gwsState) readyRuns(cmd string) error {
	if cmd != "harness-gate ready --story "+gwsStory+" --stage DH-S-20 --built" {
		return fmt.Errorf("unexpected command %q", cmd)
	}
	var err error
	s.code, s.out, err = s.runGate(gwsReadyArgs("DH-S-20", s.root)...)
	gwsOuterT.Logf("live ready DH-S-20 --built (exit %d):\n%s", s.code, s.out)
	return err
}

// gwsBlockers are the "  - " lines of a gate report.
func gwsBlockers(out string) []string {
	var b []string
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "  - "); ok {
			b = append(b, v)
		}
	}
	return b
}

// liveConditions are the unmet conditions of the repository's DH-S-20 record as
// this file reads it, each with the text a ready blocker naming it holds.
func (s *gwsState) liveConditions(cite string) ([][2]string, error) {
	if !s.recordKnown {
		return nil, errors.New("the live record's committed state was not established")
	}
	ev := filepath.Join(s.root, filepath.FromSlash(gwsEvDir))
	if !s.livePresent {
		return [][2]string{{"the DH-S-20 record", "no evidence record " + gwsEvDir + "/DH-S-20.md"}}, nil
	}
	if code, _, err := s.runGate("entry", "--story", gwsStory, "--root", s.root); err != nil {
		return nil, err
	} else if code != 0 {
		return [][2]string{{"the M3 entry", "records may not precede entry (M3-DEC-1)"}}, nil
	}
	b, err := os.ReadFile(filepath.Join(ev, "DH-S-20.md"))
	if err != nil {
		return nil, err
	}
	out := gwsRecordConditions(gwsNorm(string(b)), cite)
	if code, _, err := s.runGate(gwsReadyArgs("DH-S-19", s.root)...); err != nil {
		return nil, err
	} else if code != 0 {
		out = append(out, [2]string{"DH-S-19 built", "DH-S-19 is not built"})
	}
	return out, nil
}

// gwsOwnerDefaultsHeading is closure.OwnerDefaultsHeading
// (tools/harness-gate/closure/record.go).
const gwsOwnerDefaultsHeading = "## Owner defaults (M2-C-4)"

// gwsRecordConditions are the unmet conditions a DH-S-20 record's text owes: steps
// 20.1..20.15 with commits and the owner defaults citing cite.
func gwsRecordConditions(src, cite string) [][2]string {
	var out [][2]string
	steps := gwsTable(src, "## Steps")
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("20.%d", i)
		j := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == id })
		if j < 0 || !gwsSHA.MatchString(steps[j]["commit"]) {
			out = append(out, [2]string{"step " + id + " with a commit", "step " + id})
		}
	}
	defaults := gwsTable(src, gwsOwnerDefaultsHeading)
	for _, d := range []string{"On-screen name dsh with a neutral mark", "Phones best effort", "F-5 import-map hash sources"} {
		j := slices.IndexFunc(defaults, func(r map[string]string) bool { return strings.EqualFold(r["default"], d) })
		if j < 0 {
			out = append(out, [2]string{"owner default " + d, d})
			continue
		}
		if !slices.ContainsFunc(gwsValues(defaults[j]), func(v string) bool { return strings.Contains(v, cite) }) {
			out = append(out, [2]string{"owner default " + d + " citing " + cite, "does not cite " + cite})
		}
	}
	return out
}

func gwsValues(m map[string]string) []string {
	var v []string
	for _, x := range m {
		v = append(v, x)
	}
	return v
}

func (s *gwsState) exitsIff(cite string) error {
	unmet, err := s.liveConditions(cite)
	if err != nil {
		return err
	}
	gwsOuterT.Logf("live conditions unmet: %v", unmet)
	if (s.code == 0) != (len(unmet) == 0) {
		return fmt.Errorf("ready exits %d but %d condition(s) are unmet %v\n%s", s.code, len(unmet), unmet, s.out)
	}
	return nil
}

func (s *gwsState) namesEachBlocker() error {
	unmet, err := s.liveConditions("m3-unconfirmed-defaults")
	if err != nil {
		return err
	}
	b := gwsBlockers(s.out)
	for _, u := range unmet {
		if !slices.ContainsFunc(b, func(l string) bool { return strings.Contains(l, u[1]) }) {
			return fmt.Errorf("%s is unmet; no ready blocker names %q\n%s", u[0], u[1], s.out)
		}
	}
	if s.code == 1 && len(b) == 0 {
		return fmt.Errorf("ready exits 1 naming no blocker\n%s", s.out)
	}
	return nil
}

// enteredTree is the stage fixture laid over the closed M2 tree, the index the
// closed M2's stages and built-through followed by the fixture's stages (as
// tools/harness-gate/m3close_test.go enters it).
func (s *gwsState) enteredTree() (string, error) {
	if err := s.ensureRoot(); err != nil {
		return "", err
	}
	root := gwsOuterT.TempDir()
	if err := os.CopyFS(root, os.DirFS(filepath.Join(s.root, filepath.FromSlash(gwsM2Close)))); err != nil {
		return "", err
	}
	src := filepath.Join(s.root, filepath.FromSlash(gwsFixture))
	if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join(src, "docs"))); err != nil {
		return "", err
	}
	read := func(dir string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(gwsIndex)))
		return gwsNorm(string(b)), err
	}
	m2, err := read(root)
	if err != nil {
		return "", err
	}
	m3, err := read(src)
	if err != nil {
		return "", err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return "", errors.New("cannot merge the closed M2 index with the stage fixture's")
	}
	return root, os.WriteFile(filepath.Join(root, filepath.FromSlash(gwsIndex)), []byte(head+stages), 0o644)
}

func (s *gwsState) fixtureGolden(golden string) error {
	root, err := s.enteredTree()
	if err != nil {
		return err
	}
	code, out, err := s.runGate(gwsReadyArgs("DH-S-20", root)...)
	if err != nil {
		return err
	}
	got := strings.ReplaceAll(out, root, "<root>")
	want, err := os.ReadFile(filepath.FromSlash(golden))
	if err != nil {
		return err
	}
	if code != 0 || got != gwsNorm(string(want)) {
		return fmt.Errorf("ready over the entered stage fixture: exit %d, output differs from %s:\n got: %q\nwant: %q", code, golden, got, gwsNorm(string(want)))
	}
	// The gate passes this record, so the live-record reading must find nothing unmet.
	rec, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(gwsEvDir), "DH-S-20.md"))
	if err != nil {
		return err
	}
	if unmet := gwsRecordConditions(gwsNorm(string(rec)), "m3-unconfirmed-defaults"); len(unmet) != 0 {
		return fmt.Errorf("the gate passes the fixture DH-S-20 record but this file reads it as unmet: %v", unmet)
	}
	return nil
}

func (s *gwsState) oneBroken(t *godog.Table) error {
	for _, row := range t.Rows[1:] {
		name, stage, old, repl, names := row.Cells[0].Value, row.Cells[1].Value, row.Cells[2].Value, row.Cells[3].Value, row.Cells[4].Value
		root, err := s.enteredTree()
		if err != nil {
			return err
		}
		rec := filepath.Join(root, filepath.FromSlash(gwsEvDir), stage+".md")
		b, err := os.ReadFile(rec)
		if err != nil {
			return err
		}
		src := gwsNorm(string(b))
		if n := strings.Count(src, old); n != 1 {
			return fmt.Errorf("%s: the %s record holds %d %q, want 1", name, stage, n, old)
		}
		if repl == gwsRemoved {
			i := strings.Index(src, old)
			start := strings.LastIndex(src[:i], "\n") + 1
			end := i + strings.Index(src[i:], "\n") + 1
			src = src[:start] + src[end:]
		} else {
			src = strings.Replace(src, old, repl, 1)
		}
		if err := os.WriteFile(rec, []byte(src), 0o644); err != nil {
			return err
		}
		code, out, err := s.runGate(gwsReadyArgs("DH-S-20", root)...)
		if err != nil {
			return err
		}
		if bl := gwsBlockers(out); code != 1 || len(bl) != 1 || !strings.Contains(bl[0], names) {
			return fmt.Errorf("%s: exit %d, want 1 with one blocker naming %q\n%s", name, code, names, out)
		}
	}
	return nil
}

func (s *gwsState) entryUnmet(want string) error {
	if err := s.ensureRoot(); err != nil {
		return err
	}
	root := gwsOuterT.TempDir()
	if err := os.CopyFS(root, os.DirFS(filepath.Join(s.root, filepath.FromSlash(gwsM2Open)))); err != nil {
		return err
	}
	if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join(s.root, filepath.FromSlash(gwsFixture), "docs"))); err != nil {
		return err
	}
	code, out, err := s.runGate(gwsReadyArgs("DH-S-20", root)...)
	if err != nil {
		return err
	}
	if code != 1 || !slices.ContainsFunc(gwsBlockers(out), func(l string) bool { return strings.HasPrefix(l, want) }) {
		return fmt.Errorf("with the M3 entry unmet: exit %d, want 1 naming %q\n%s", code, want, out)
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_dh_s_20_gallery_walk_and_stage_record(ctx *godog.ScenarioContext) {
	s := &gwsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = gwsState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for i := len(s.cleanups) - 1; i >= 0; i-- {
			s.cleanups[i]()
		}
		return c, nil
	})

	ctx.Step(`^"([^"]*)" passed with "([^"]*)" on the lane machine$`, s.preflight)
	ctx.Step(`^the operator walks "([^"]*)" by keyboard in "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.walk)
	ctx.Step(`^every control of the gallery was reached by Tab alone in each language and scheme$`, s.everyControlReached)
	ctx.Step(`^each walk drew the page in its language and scheme with no console error$`, s.drawnInLanguageAndScheme)
	ctx.Step(`^an overlay opener opened its dialog with Enter and Escape closed it back to the opener$`, s.overlayOpened)
	ctx.Step(`^the record check accepts the fixture record "([^"]*)": a Chromium "([^"]*)" row with the browser name and version, a Firefox "([^"]*)" row, a Safari "([^"]*)" row with its reason, and no row reading "([^"]*)"$`, s.fixtureAccepted)
	ctx.Step(`^the record check refuses a copy of the fixture record with this change, naming the browser$`, s.walkCheckLive)
	ctx.Step(`^the live "([^"]*)", once committed, passes the same record check; while it is not committed the built check refuses DH-S-20 naming "([^"]*)"$`, s.liveRecord)
	ctx.Step(`^the harness-gate test "([^"]*)" passes$`, s.gateTest)

	ctx.Step(`^"([^"]*)" as committed at HEAD, or absent from both HEAD and the work tree, and the committed "([^"]*)"$`, s.committed)
	ctx.Step(`^"([^"]*)" runs on the repository$`, s.readyRuns)
	ctx.Step(`^it exits 0 if and only if 20\.1\.\.20\.15 carry commits, the owner defaults cite "([^"]*)", DH-S-19 is built and the M3 entry passes$`, s.exitsIff)
	ctx.Step(`^otherwise it names each blocker$`, s.namesEachBlocker)
	ctx.Step(`^over the stage record entered after a closed M2 it exits 0 with the output of "([^"]*)"$`, s.fixtureGolden)
	ctx.Step(`^with one condition broken it exits 1 with one blocker naming it$`, s.oneBroken)
	ctx.Step(`^with the M3 entry unmet it exits 1 naming "([^"]*)"$`, s.entryUnmet)
	ctx.Step(`^the harness-gate tests "([^"]*)", "([^"]*)" and "([^"]*)" pass$`, s.gateTests3)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_dh_s_20_gallery_walk_and_stage_record(t *testing.T) {
	gwsOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_dh_s_20_gallery_walk_and_stage_record,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_dh_s_20_gallery_walk_and_stage_record.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
