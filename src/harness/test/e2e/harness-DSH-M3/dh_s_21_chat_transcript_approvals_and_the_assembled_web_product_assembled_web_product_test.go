//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product.feature:
// C84, ui/product -- the assembled web product (Stage 4.12; TC-14g, TC-14a,
// TC-14s, DH-T-WEBAPP-1, DH-T-WEBAPP-2).
// Proof, scenario 1: golden. The shipped web profile is composed from its real
// bundle layers and compared with the web section of the committed
// internal/boot/profile/testdata/composed.golden; then the same profile is
// booted in-process by boot.Run on a temp home (port 0, no launch link) with one
// probe component that captures the C69 inventory, which must list exactly the
// composed components.
// Proof, scenario 2: service:dsh-process. This checkout's ./cmd/dsh is built
// into a temp dir (testkit/dshbin, testkit/launcher.Build) and started by
// testkit/launcher as `dsh web --port 0 --no-open` on a testkit/temphome home,
// on the pseudo-terminal this test binary hosts (tchHostTerminal: host.launch
// prints its link only on a character device), and reaped at scenario end; the
// link is awaited with testkit/procwait. Nothing reads DSH_BROWSER or calls
// browser.Require, and nothing is skipped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// awpOuterT is the test running the suite.
var awpOuterT *testing.T

// awpGoldenDir is where the profile package's golden test (TC-14g) writes the
// committed composition of every shipped profile.
var awpGoldenDir = filepath.Join("..", "..", "..", "internal", "boot", "profile", "testdata")

// awpTB is the scenario-scoped testing.TB (dcaTB) whose temp dirs are short:
// dsh web binds its control socket at <home>/run/web-<hash>.sock, and a temp
// dir named after this suite's long test name passes the length limit of a
// Unix socket address.
type awpTB struct{ *dcaTB }

func (t awpTB) TempDir() string {
	dir, err := os.MkdirTemp("", "awp")
	if err != nil {
		t.Fatalf("short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// awpEntry is one composed component as the inventory names it: the tree id
// and the component.
type awpEntry struct{ id, name string }

type awpState struct {
	t awpTB

	// Scenario 1.
	def      profile.Definition
	layers   []loader.Layer
	listed   string
	section  string
	composed []awpEntry
	app      *launch.Control
	done     chan int
	stderr   *testkit.Buffer
	captured chan *cordis.Context
	inv      inventory.Inventory
	active   []awpEntry

	// Scenario 2.
	bin    string
	root   string
	env    []string
	host   *launcher.Host
	out    string
	link   string
	client *http.Client
	resp   *http.Response
	body   string

	// The answer-feedback control (DH-S-41 step 41.6) of the seeded answer.
	fbSeq, fbVersion, fbToken string
	fbCode                    int
	fbBody                    string
}

// ---- Scenario 1: composition equals inventory ----

func (s *awpState) composeProfile(name string) error {
	def, err := profile.Lookup(name)
	if err != nil {
		return err
	}
	layers, err := profile.BundleLayers(def)
	if err != nil {
		return fmt.Errorf("%s bundle layers: %w", name, err)
	}
	s.def, s.layers = def, layers
	return nil
}

func (s *awpState) listComposition() error {
	tree, issues, err := profile.Compose(s.def, s.layers)
	if err != nil || len(issues) > 0 {
		return fmt.Errorf("%s does not compose: %v %v", s.def.Name, err, issues)
	}
	got, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return err
	}
	s.listed = string(got)
	return nil
}

func (s *awpState) equalsGoldenSection(name, file string) error {
	section, err := awpSection(filepath.Join(awpGoldenDir, file), name)
	if err != nil {
		return err
	}
	s.section = section
	if s.listed != section {
		return fmt.Errorf("%s composes to\n%s\nwant its section of %s\n%s", name, s.listed, file, section)
	}
	return nil
}

func (s *awpState) sectionHoldsComponents(name, file string) error {
	var golden []loader.EntryOptions
	if err := json.Unmarshal([]byte(s.section), &golden); err != nil {
		return fmt.Errorf("the %s section of %s is not a tree: %w", name, file, err)
	}
	s.composed = awpEntriesOf(golden)
	if len(s.composed) == 0 {
		return fmt.Errorf("the %s section of %s holds no enabled component", name, file)
	}
	return nil
}

func (s *awpState) bootWithProbe(name string) error {
	if name != s.def.Name {
		return fmt.Errorf("booting %q but %q was composed", name, s.def.Name)
	}
	homeDir := temphome.Dir(s.t)
	root := filepath.Dir(homeDir)
	overlay := filepath.Join(root, "overlay.yml")
	temphome.Write(s.t, overlay, "- insert:\n    - id: probe\n      name: x.capture\n"+
		"- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n"+
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n")
	s.captured = make(chan *cordis.Context, 1)
	capture := catalog.Item{Name: "x.capture", Component: cordis.Define("x.capture", func(c *cordis.Context, _ struct{}) error {
		select {
		case s.captured <- c:
		default:
		}
		return nil
	}, cordis.WithInject(inventory.Key.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{capture})...)
	if err != nil {
		return err
	}
	s.app = launch.NewApp()
	s.stderr = &testkit.Buffer{}
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", name}, Cwd: root, Home: homeDir, Profile: name, Overlays: []string{overlay}},
		Profile: s.def,
		Catalog: cat,
		App:     s.app,
		Stderr:  s.stderr,
	}
	s.done = make(chan int, 1)
	var wg sync.WaitGroup
	s.t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.done <- boot.Run(context.Background(), opts)
	}()
	app := s.app
	s.t.Cleanup(func() { app.Stop(launch.Requested, output.OK) })
	return nil
}

func (s *awpState) reachesReady() error {
	select {
	case <-s.app.Ready():
	case status := <-s.done:
		return fmt.Errorf("web ended with %d before ready:\n%s", status, s.stderr.String())
	case <-time.After(2 * time.Minute):
		return fmt.Errorf("web never reached ready:\n%s", s.stderr.String())
	}
	var c *cordis.Context
	select {
	case c = <-s.captured:
	case <-time.After(30 * time.Second):
		return fmt.Errorf("the inventory probe never ran:\n%s", s.stderr.String())
	}
	inv, err := inventory.Key.Get(c)
	if err != nil {
		return err
	}
	s.inv = inv
	s.active = nil
	for _, e := range inv.List() {
		if e.Kind == inventory.KindComponent && e.Component != "probe" {
			s.active = append(s.active, awpEntry{e.Component, e.Name})
		}
	}
	awpSort(s.active)
	return nil
}

func (s *awpState) composedAllActive() error {
	var missing []string
	for _, w := range s.composed {
		if !slices.Contains(s.active, w) {
			missing = append(missing, w.id+" ("+w.name+")")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("composed entries not active in the inventory: %s\nhost log:\n%s", strings.Join(missing, ", "), s.stderr.String())
	}
	return nil
}

func (s *awpState) noExtraActive() error {
	var extra []string
	for _, l := range s.active {
		if !slices.Contains(s.composed, l) {
			extra = append(extra, l.id+" ("+l.name+")")
		}
	}
	if len(extra) > 0 {
		return fmt.Errorf("the inventory lists components the composition does not hold: %s", strings.Join(extra, ", "))
	}
	if len(s.active) != len(s.composed) {
		return fmt.Errorf("the inventory lists %d components, the composition %d", len(s.active), len(s.composed))
	}
	return nil
}

func (s *awpState) pluginsNotAvailable(want string) error {
	if s.inv.Plugins().Available {
		return fmt.Errorf("the inventory's plugin part is available before EXT-4 (H-9)")
	}
	// The feature's quoted text anchors the English entry; every language is
	// then checked against its own translation of that same key.
	if en := msg.Table("en")[msg.InventoryPluginsNotAvailableYet]; !strings.Contains(en, want) {
		return fmt.Errorf("the en entry %s reads %q, which does not contain %q", msg.InventoryPluginsNotAvailableYet, en, want)
	}
	for _, lang := range ui.Langs {
		html, err := inventory.PluginsView.HTML(ui.Req{Lang: lang}, s.inv.Plugins())
		if err != nil {
			return err
		}
		text := msg.Table(lang)[msg.InventoryPluginsNotAvailableYet]
		if text == "" || !strings.Contains(html.String(), text) {
			return fmt.Errorf("%s: the plugin part does not read %q:\n%s", lang, text, html)
		}
	}
	return nil
}

// ---- Scenario 2: URL only after readiness ----

func (s *awpState) buildDsh() error {
	mod, err := dshbin.ModuleDir()
	if err != nil {
		return err
	}
	s.bin = launcher.Build(s.t, mod, dshbin.DshPackage)
	if fi, err := os.Stat(s.bin); err != nil || fi.IsDir() {
		return fmt.Errorf("no dsh binary at %s: %v", s.bin, err)
	}
	return nil
}

// seedHomeAnswered seeds sid with the user message text and, unless answer is
// empty, the assistant message answer after it.
func (s *awpState) seedHomeAnswered(sid, text, answer string) error {
	s.root = temphome.New(s.t).Root()
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, home.New(s.root))
	if err != nil {
		return fmt.Errorf("open storage.db: %w", err)
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	defer r.Dispose()
	h, err := session.NewService(r, st, session.Config{}).Create(ctx, nil,
		session.CreateOptions{Header: session.Header{ID: sid, Cwd: s.t.TempDir()}})
	if err != nil {
		_ = st.Close(ctx)
		return fmt.Errorf("create %s: %w", sid, err)
	}
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	draft, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
	if err != nil {
		return err
	}
	if _, err := h.Append(ctx, draft); err != nil {
		return fmt.Errorf("append: %w", err)
	}
	if answer != "" {
		m, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock(answer))
		if err != nil {
			return err
		}
		d, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
		if err != nil {
			return err
		}
		if _, err := h.Append(ctx, d); err != nil {
			return fmt.Errorf("append the answer: %w", err)
		}
	}
	if err := h.Close(ctx); err != nil {
		return fmt.Errorf("close %s: %w", sid, err)
	}
	return st.Close(ctx)
}

// awpProviderLayer is the "web" profile layer a finished first run leaves
// behind: model requests switched on in Data sharing to the provider's
// endpoint (setup refuses a key while they are off, and a keyed route takes no
// permit without them), and one keyed llm.openai-chat route
// (settings.Service.AddFirstProvider) whose id is also its route id, naming its
// key only by reference. The endpoint is the loopback discard port, and the
// scenario sends no turn, so nothing reaches a model.
const awpProviderLayer = `- insert:
    - id: %[1]s
      name: llm.openai-chat
      config:
        route: %[1]s
        baseURL: %[3]q
        key: "secret://%[1]s/api-key"
        models: [%[2]q]
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[3]q
`

// awpProviderEndpoint is the provider's base address: the loopback discard port.
const awpProviderEndpoint = "http://127.0.0.1:9/v1"

// seedProvider makes the home one whose first run is done (DH-D-WEBAPP-3): a
// model can be called, so the root route serves the shell instead of answering
// 303 to /setup. The key reaches the secret store through the launch
// environment snapshot (secret.EnvSource), never through a file of the home.
func (s *awpState) seedProvider(name, id, model string) error {
	if s.root == "" {
		return errors.New("no temp home yet")
	}
	path := profile.LayerPath(s.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(fmt.Sprintf(awpProviderLayer, id, model, awpProviderEndpoint)), 0o600); err != nil {
		return err
	}
	ref, err := secret.Parse("secret://" + id + "/api-key")
	if err != nil {
		return err
	}
	s.env = append(s.env, ref.EnvName()+"=sk-e2e-assembled-web-product")
	return nil
}

func (s *awpState) startDsh(cmdline string) error {
	args := strings.Fields(cmdline)
	if len(args) == 0 || args[0] != "dsh" {
		return fmt.Errorf("not a dsh command line: %q", cmdline)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	argv := append([]string{self, "--home", s.root}, args[1:]...)
	s.host = launcher.Spawn(s.t, launcher.Program{
		Argv: argv,
		Env:  append([]string{tchTerminalEnv + "=" + s.bin, "DSH_HOME=" + s.root}, s.env...),
	})
	h := s.host
	s.t.Cleanup(func() { _ = h.Stop() })
	return nil
}

func (s *awpState) linkPrinted() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	exited := false
	err := procwait.Poll(ctx, func() bool {
		s.out = tchControl.ReplaceAllString(s.host.Stderr.String(), "")
		s.link = tchLaunchLink.FindString(s.out)
		select {
		case <-s.host.Process.Exited():
			exited = true
		default:
		}
		return s.link != "" || exited
	})
	if err != nil || s.link == "" {
		return fmt.Errorf("dsh web printed no launch link (exited=%v, %v):\nstdout:\n%s\nterminal:\n%s", exited, err, s.host.Stdout.String(), s.out)
	}
	return nil
}

func (s *awpState) immediateGet(path string) error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	s.client = &http.Client{Transport: &http.Transport{}, Jar: jar, Timeout: 20 * time.Second}
	s.t.Cleanup(s.client.CloseIdleConnections)
	resp, err := s.client.Get(s.link)
	if err != nil {
		return fmt.Errorf("the first request through the printed link failed: %w", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	s.resp, s.body = resp, string(body)
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != path {
		return fmt.Errorf("the printed link led to %s answering %d, want %s answering 200:\n%s", resp.Request.URL, resp.StatusCode, path, body)
	}
	return nil
}

func (s *awpState) isShellPage() error {
	for _, mark := range []string{`<nav id="nav"`, `<header id="header">`, `<main id="main">`} {
		if !strings.Contains(s.body, mark) {
			return fmt.Errorf("GET / is not the shell page: no %s in\n%s", mark, s.body)
		}
	}
	return nil
}

func (s *awpState) readinessBeforeLink(line string) error {
	ready := strings.Index(s.out, line)
	at := strings.Index(s.out, s.link)
	if ready < 0 || at < 0 || ready > at {
		return fmt.Errorf("the host log does not show readiness (%q) before the URL line:\n%s", line, s.out)
	}
	return nil
}

func awpGeneralMark() string {
	return `href="/settings?section=general">` + msg.Table("en")[msg.ThemeGeneral] + `</a>`
}

// shellMarksGeneral: H-22 is closed (DH-S-43 step 43.2), so the shell page
// links the General settings section and marks nothing held open for it.
func (s *awpState) shellMarksGeneral() error {
	if want := awpGeneralMark(); !strings.Contains(s.body, want) || strings.Contains(s.body, `data-held-open="H-22"`) {
		return fmt.Errorf("GET / does not link General settings (%s):\n%s", want, s.body)
	}
	return nil
}

func (s *awpState) sessionPageChips(sid, text string) error {
	base := strings.TrimSuffix(s.resp.Request.URL.String(), "/")
	resp, err := s.client.Get(base + "/sessions/" + sid)
	if err != nil {
		return err
	}
	page, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /sessions/%s answered %d:\n%s", sid, resp.StatusCode, page)
	}
	// H-8 is closed (DH-S-41 step 41.10): the user node draws its text
	// through the user-text view and no held-open notice is left.
	html := string(page)
	user := `<div class="t-user">` + text + `</div></article>`
	for _, want := range []string{user, awpGeneralMark()} {
		if !strings.Contains(html, want) {
			return fmt.Errorf("the session page does not draw %s:\n%s", want, page)
		}
	}
	if strings.Contains(html, `data-held-open="H-8"`) {
		return fmt.Errorf("the session page still marks H-8 held open:\n%s", page)
	}
	return nil
}

// ---- The answer-feedback control in the shipped product (DH-S-41 step 41.6) ----

// awpControl is an answer's feedback control as the session page draws it: its
// rating and the link to its forms, no form (the forms are fetched on use, so
// a long transcript holds no form per answer).
var awpControl = regexp.MustCompile(`(?s)<div id="fb-(\d+)" class="fb-control">(.*?)</div>`)

// awpFormsLink is the control's link to its forms (feedback.form).
var awpFormsLink = regexp.MustCompile(`<a class="fb-open" href="([^"]+)"`)

// sessionPage is the body of GET /sessions/<sid> through the launched client.
func (s *awpState) sessionPage(sid string) (string, error) {
	return s.getPage("/sessions/"+sid, false)
}

// getPage is the body of GET path through the launched client: as htmx asks
// it when hx is set, else as a navigation without script.
func (s *awpState) getPage(path string, hx bool) (string, error) {
	req, err := http.NewRequest(http.MethodGet, s.base()+path, nil)
	if err != nil {
		return "", err
	}
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	page, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s answered %d:\n%s", path, resp.StatusCode, page)
	}
	return string(page), nil
}

// awpField is the value of the hidden field name in html, or "".
func awpField(html, name string) string {
	f := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(html)
	if f == nil {
		return ""
	}
	return f[1]
}

func (s *awpState) base() string { return strings.TrimSuffix(s.resp.Request.URL.String(), "/") }

func (s *awpState) answerCarriesControl(answer, sid string) error {
	page, err := s.sessionPage(sid)
	if err != nil {
		return err
	}
	at := strings.Index(page, answer)
	m := awpControl.FindStringSubmatchIndex(page)
	if at < 0 || m == nil || m[0] < at {
		return fmt.Errorf("the answer %q is not followed by a feedback control:\n%s", answer, page)
	}
	control := page[m[0]:m[1]]
	s.fbSeq = page[m[2]:m[3]]
	link := awpFormsLink.FindStringSubmatch(control)
	if link == nil || strings.Contains(control, "<form") {
		return fmt.Errorf("the feedback control holds a form or no link to its forms:\n%s", control)
	}
	// The forms open as a page without script (the control's plain link).
	page, err = s.getPage(strings.ReplaceAll(link[1], "&amp;", "&"), false)
	if err != nil {
		return err
	}
	// The forms are the opened control in the page's main region; the shell
	// around them is not the control's.
	open := `<div id="fb-` + s.fbSeq + `" class="fb-control" data-open="true">`
	from, to := strings.Index(page, open), strings.Index(page, `<a class="fb-back"`)
	if from < 0 || to < from {
		return fmt.Errorf("the forms page draws no opened control fb-%s linking back to the session:\n%s", s.fbSeq, page)
	}
	forms := page[from:to]
	for _, exit := range []string{"upload", "export", "/send"} {
		if strings.Contains(control, exit) || strings.Contains(forms, exit) {
			return fmt.Errorf("the feedback control offers a %s exit:\n%s\n%s", exit, control, forms)
		}
	}
	s.fbVersion, s.fbToken = awpField(forms, "version"), awpField(forms, "_token")
	if s.fbToken == "" || s.fbVersion != "0" || awpField(forms, "seq") != s.fbSeq {
		return fmt.Errorf("the rating form has token %q, version %q, seq %q (control fb-%s):\n%s", s.fbToken, s.fbVersion, awpField(forms, "seq"), s.fbSeq, forms)
	}
	return nil
}

func (s *awpState) rateThroughControl(rating, sid string) error {
	form := url.Values{"_token": {s.fbToken}, "seq": {s.fbSeq}, "version": {s.fbVersion}, "rating": {rating}}
	req, err := http.NewRequest(http.MethodPost, s.base()+"/sessions/"+sid+"/feedback/ratings", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.base())
	req.Header.Set("HX-Request", "true")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	s.fbCode, s.fbBody = resp.StatusCode, string(body)
	return err
}

func (s *awpState) ratedOnPage(sid, rating string) error {
	pressed := `value="` + rating + `" aria-pressed="true"`
	if s.fbCode != http.StatusOK || !strings.Contains(s.fbBody, pressed) || !strings.Contains(s.fbBody, msg.Table("en")[msg.FeedbackKept]) {
		return fmt.Errorf("rating %q answered %d:\n%s", rating, s.fbCode, s.fbBody)
	}
	page, err := s.sessionPage(sid)
	if err != nil {
		return err
	}
	m := awpControl.FindStringSubmatch(page)
	if m == nil || m[1] != s.fbSeq || !strings.Contains(m[0], `data-rating="`+rating+`"`) {
		return fmt.Errorf("the reloaded page does not draw the answer rated %q:\n%s", rating, page)
	}
	link := awpFormsLink.FindStringSubmatch(m[0])
	if link == nil {
		return fmt.Errorf("the reloaded control links to no forms:\n%s", m[0])
	}
	// The forms open in place for htmx, at the rating's version.
	forms, err := s.getPage(strings.ReplaceAll(link[1], "&amp;", "&"), true)
	if err != nil {
		return err
	}
	if !strings.Contains(forms, pressed) || awpField(forms, "version") != "1" {
		return fmt.Errorf("the reloaded answer's forms are not rated %q at version 1:\n%s", rating, forms)
	}
	return nil
}

// ---- helpers ----

// awpSection is the named profile's tree as the golden at path holds it: the
// lines under "# <name>" up to the next profile's header, comments dropped.
func awpSection(path, name string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	headers := map[string]bool{}
	for _, d := range profile.Definitions() {
		headers["# "+d.Name] = true
	}
	var out []string
	in, found := false, false
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if headers[line] {
			if in {
				break
			}
			in = line == "# "+name
			found = found || in
			continue
		}
		if in && !strings.HasPrefix(line, "# ") {
			out = append(out, line)
		}
	}
	if !found {
		return "", fmt.Errorf("%s has no %s section", path, name)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n"), nil
}

// awpEntriesOf is every enabled component entry of tree, under enabled groups
// only, sorted.
func awpEntriesOf(tree []loader.EntryOptions) []awpEntry {
	var out []awpEntry
	var walk func([]loader.EntryOptions)
	walk = func(es []loader.EntryOptions) {
		for _, e := range es {
			if e.Disabled {
				continue
			}
			if !e.Group {
				out = append(out, awpEntry{e.ID, e.Name})
			}
			walk(e.Children)
		}
	}
	walk(tree)
	awpSort(out)
	return out
}

func awpSort(es []awpEntry) {
	slices.SortFunc(es, func(a, b awpEntry) int { return strings.Compare(a.id+"\x00"+a.name, b.id+"\x00"+b.name) })
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product(ctx *godog.ScenarioContext) {
	s := &awpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = awpState{t: awpTB{&dcaTB{TB: awpOuterT}}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := s.t.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})
	g0 := func(f func() error) func() error { return func() error { return dcaGuard(f) } }
	g1 := func(f func(string) error) func(string) error {
		return func(a string) error { return dcaGuard(func() error { return f(a) }) }
	}
	g2 := func(f func(string, string) error) func(string, string) error {
		return func(a, b string) error { return dcaGuard(func() error { return f(a, b) }) }
	}
	g3 := func(f func(string, string, string) error) func(string, string, string) error {
		return func(a, b, c string) error { return dcaGuard(func() error { return f(a, b, c) }) }
	}

	ctx.Step(`^the shipped "([^"]+)" profile composed from its bundle layers$`, g1(s.composeProfile))
	ctx.Step(`^the composition is listed$`, g0(s.listComposition))
	ctx.Step(`^it equals the "([^"]+)" section of the committed "([^"]+)"$`, g2(s.equalsGoldenSection))
	ctx.Step(`^the "([^"]+)" section of "([^"]+)" holds at least one enabled component$`, g2(s.sectionHoldsComponents))
	ctx.Step(`^the "([^"]+)" profile is booted on a temp home with a free port, no launch link and an inventory probe$`, g1(s.bootWithProbe))
	ctx.Step(`^the host reaches ready$`, g0(s.reachesReady))
	ctx.Step(`^every composed component is an active component of the C69 inventory$`, g0(s.composedAllActive))
	ctx.Step(`^the C69 inventory lists no component the composition does not hold$`, g0(s.noExtraActive))
	ctx.Step(`^the inventory's plugin part is not available and reads "([^"]+)" in every language$`, g1(s.pluginsNotAvailable))

	ctx.Step(`^the dsh binary built from this checkout into a temp dir$`, g0(s.buildDsh))
	ctx.Step(`^a temp home holding session "([^"]+)" with the user message "([^"]+)" and the answer "([^"]+)"$`,
		func(sid, text, answer string) error {
			return dcaGuard(func() error { return s.seedHomeAnswered(sid, text, answer) })
		})
	ctx.Step(`^that home's "([^"]+)" profile layer holds provider "([^"]+)" serving model "([^"]+)", its key supplied by the launch environment$`, g3(s.seedProvider))
	ctx.Step(`^"([^"]+)" is started by testkit/launcher on that home$`, g1(s.startDsh))
	ctx.Step(`^the launch link is printed$`, g0(s.linkPrinted))
	ctx.Step(`^an immediate GET through the printed link, with no retry, answers 200 at "([^"]+)"$`, g1(s.immediateGet))
	ctx.Step(`^the answer is the shell page with its nav, header and main regions$`, g0(s.isShellPage))
	ctx.Step(`^the host log shows the readiness line "([^"]+)" before the launch link$`, g1(s.readinessBeforeLink))
	ctx.Step(`^the shell page links the General settings section, H-22 closed at DH-S-43$`, g0(s.shellMarksGeneral))
	ctx.Step(`^the page of session "([^"]+)" draws "([^"]+)" as user text with no H-8 held-open notice$`, g2(s.sessionPageChips))
	ctx.Step(`^the answer "([^"]+)" on the page of session "([^"]+)" carries a rating control with no upload, export or send exit$`, g2(s.answerCarriesControl))
	ctx.Step(`^that answer is rated "([^"]+)" through its control on session "([^"]+)"$`, g2(s.rateThroughControl))
	ctx.Step(`^the page of session "([^"]+)" draws the answer rated "([^"]+)" at version 1, kept locally$`, g2(s.ratedOnPage))
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product(t *testing.T) {
	awpOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product",
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("assembled web product scenarios failed")
	}
}
