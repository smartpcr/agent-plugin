//go:build e2e

package e2e

// Stage 8.4 (implementation-plan.md), conversation controls, feedback and long
// sessions (DH-S-42, TC-29, TC-30):
//
//   - Sent text masks credentials (golden): a user message is journaled on an
//     in-memory session and drawn by ui/transcript's page, whose user node goes
//     through ui/usertext and ui/mask; the node must equal the committed
//     testdata/ui/usertext.golden.
//   - Remote image waits for a click (golden): a model message with remote
//     images is drawn by the transcript page, which must equal the committed
//     testdata/ui/remoteimage.golden and draw no <img>; the load route of
//     ui/remoteimage, served by host/web, then answers the click with an image
//     on the host's own origin and serves its bytes.
//   - Live stream and plan review in Chromium (service:chromium): the probe in
//     testdata/ui/plan_review_probe.go.txt is overlaid into
//     internal/testkit/web (go test -overlay; the source tree is untouched) and
//     run as a child go test under the scenario tag. It starts the built dsh
//     web over the replay model, opens the session in headless Chromium,
//     toggles plan mode on from the docks, sends, approves the plan review and
//     reports the page at each phase; the steps assert on that. The browser is
//     DSH_BROWSER, else the machine's Chrome; a failed preflight fails the
//     scenario, never skips it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

var ccfOuterT *testing.T

const (
	ccfProbeWait = 12 * time.Minute

	ccfPlanDir    = "internal/testkit/web"
	ccfPlanName   = "TestE2ECCFPlanReview"
	ccfPlanFile   = "zz_e2e_ccf_plan_test.go"
	ccfPlanSource = "testdata/ui/plan_review_probe.go.txt"

	ccfFormToken = "form-p1"
)

var ccfBG = context.Background()

// ccfPeer admits every request as the owner holding ccfFormToken.
type ccfPeer struct{}

func (ccfPeer) ID() string                  { return "p1" }
func (ccfPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (ccfPeer) Context() context.Context    { return ccfBG }
func (ccfPeer) FormToken() string           { return ccfFormToken }

type ccfPlanOut struct {
	Reached          []string `json:"reached"`
	PlanBefore       string   `json:"planBefore"`
	PlanAfterToggle  string   `json:"planAfterToggle"`
	ReviewButtons    []string `json:"reviewButtons"`
	ReviewText       string   `json:"reviewText"`
	PlanAfterApprove string   `json:"planAfterApprove"`
	CardOpenAfter    bool     `json:"cardOpenAfter"`
	AnswerShown      bool     `json:"answerShown"`
	SameDocument     bool     `json:"sameDocument"`
	Idle             bool     `json:"idle"`
	Transcript       []string `json:"transcript"`
	Tripwires        string   `json:"tripwires"`
	Finished         bool     `json:"finished"`
}

type ccfState struct {
	// The journaled session the transcript draws.
	store  *memstore.Store
	handle session.Handle
	q      *query.Service

	// Sent text masks credentials.
	userText string
	apiKey   string
	released string

	// Remote image waits for a click.
	fetchAnswers map[string][]byte
	asked        []string
	svc          *transcript.Service
	routes       *web.Routes

	page  string
	pages map[string]string
	click *httptest.ResponseRecorder
	src   string

	// Live stream and plan review in Chromium.
	info    browser.Info
	plan    string
	answer  string
	planOut ccfPlanOut
}

// ccfUnquote turns the step's escaped \n and \" into the characters they name.
func ccfUnquote(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\"`, `"`).Replace(s)
}

func ccfNormalize(s string) string {
	return strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

func ccfGolden(path, got string) error {
	want, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the committed golden: %w", err)
	}
	if ccfNormalize(string(want)) != ccfNormalize(got) {
		return fmt.Errorf("the drawn HTML differs from %s:\n got: %s\nwant: %s", path, got, want)
	}
	return nil
}

// session journals s1 on an in-memory store: a turn start, step 1's start and
// the user message "go" (seq 0 to 2) unless user is set, then user alone.
func (s *ccfState) session(user string) error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.store = memstore.New()
	s.q = query.New(s.store)
	svc := session.NewService(root, s.store, session.Config{})
	h, err := svc.Create(ccfBG, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: ccfOuterT.TempDir()}})
	if err != nil {
		root.Dispose()
		return err
	}
	s.handle = h
	ccfOuterT.Cleanup(func() { _ = h.Close(ccfBG); root.Dispose() })
	if user != "" {
		return s.message(vocab.RoleUser, "u1", user)
	}
	if err := s.append(event.TurnStartType.Draft(event.TurnStart{Turn: 1})); err != nil {
		return err
	}
	if err := s.append(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})); err != nil {
		return err
	}
	return s.message(vocab.RoleUser, "u1", "go")
}

func (s *ccfState) append(d event.Draft, err error) error {
	if err == nil {
		_, err = s.handle.Append(ccfBG, d)
	}
	return err
}

func (s *ccfState) message(role vocab.Role, id, text string) error {
	m, err := vocab.RestoreMessage(id, role, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	if role == vocab.RoleUser {
		return s.append(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
	}
	return s.append(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
}

// --- Sent text masks credentials -------------------------------------------------

func (s *ccfState) userMessage(text string) error {
	s.userText = text
	return nil
}

func (s *ccfState) apiKeyIs(name, prefix, unit string, n int) error {
	if !strings.Contains(s.userText, name) {
		return fmt.Errorf("the message has no %s", name)
	}
	s.apiKey = prefix + strings.Repeat(unit, n)
	s.userText = strings.ReplaceAll(s.userText, name, s.apiKey)
	return nil
}

func (s *ccfState) releasedValue(v string) error {
	if !strings.Contains(s.userText, v) {
		return fmt.Errorf("the message does not carry %q", v)
	}
	s.released = v
	return nil
}

// --- Remote image waits for a click ----------------------------------------------

func (s *ccfState) modelOutput(text string) error {
	if err := s.session(""); err != nil {
		return err
	}
	return s.message(vocab.RoleAssistant, "a1", ccfUnquote(text))
}

func (s *ccfState) fetcherAnswers(addr string) error {
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 64)...)
	s.fetchAnswers = map[string][]byte{addr: png}
	return nil
}

// --- Rendering (both golden scenarios) -------------------------------------------

func (s *ccfState) renders(lang string) error {
	if s.userText != "" {
		if err := s.session(s.userText); err != nil {
			return err
		}
	}
	if s.handle == nil {
		return errors.New("no session was journaled")
	}
	opts := transcript.Options{Query: func() (*query.Service, bool) { return s.q, true }}
	if s.released != "" {
		rel := s.released
		opts.Known = func(t string) string { return strings.ReplaceAll(t, rel, "[redacted]") }
	}
	s.svc = transcript.New(opts)
	s.pages = map[string]string{}
	for _, l := range ui.Langs {
		p, err := s.svc.Page(ccfBG, ui.Req{Lang: l, FormToken: ccfFormToken}, "s1")
		if err != nil {
			return fmt.Errorf("the %s page: %w", l, err)
		}
		s.pages[l] = p.Main.String()
	}
	page, ok := s.pages[lang]
	if !ok {
		return fmt.Errorf("no %q page among %v", lang, ui.Langs)
	}
	s.page = page
	return nil
}

func (s *ccfState) userNodeEquals(golden string) error {
	start := strings.Index(s.page, `<div class="t-user">`)
	if start < 0 {
		return fmt.Errorf("the page draws no user node:\n%s", s.page)
	}
	end := strings.Index(s.page[start:], "</article>")
	if end < 0 {
		return fmt.Errorf("the user node is not closed:\n%s", s.page)
	}
	return ccfGolden(golden, s.page[start:start+end])
}

func (s *ccfState) noCredential(released string) error {
	for _, secret := range []string{s.apiKey, released} {
		if secret == "" || strings.Contains(s.page, secret) {
			return fmt.Errorf("the page draws %q:\n%s", secret, s.page)
		}
	}
	return nil
}

var ccfSecretSpan = regexp.MustCompile(`<span class="ut-secret" data-format="([^"]*)"[^>]*>([^<]*)</span>`)

func (s *ccfState) maskedSpan(format string) error {
	m := ccfSecretSpan.FindAllStringSubmatch(s.page, -1)
	if len(m) != 1 || m[0][1] != format || m[0][2] != "[redacted]" {
		return fmt.Errorf("want one masked %s span reading [redacted], got %q", format, m)
	}
	return nil
}

var ccfChip = regexp.MustCompile(`<span class="composer-chip ut-chip" data-kind="[^"]+" data-chip="[^"]*">([^<]*)</span>`)

func (s *ccfState) chips(a, b, c string) error {
	var got []string
	for _, m := range ccfChip.FindAllStringSubmatch(s.page, -1) {
		got = append(got, m[1])
	}
	if want := []string{a, b, c}; !slices.Equal(got, want) {
		return fmt.Errorf("the chips are %q, want %q", got, want)
	}
	return nil
}

func (s *ccfState) everyLanguageMasked() error {
	for l, h := range s.pages {
		if strings.Contains(h, s.apiKey) || strings.Contains(h, s.released) || strings.Contains(h, "data-held-open") {
			return fmt.Errorf("%s: a credential or the H-8 notice is drawn:\n%s", l, h)
		}
		if len(ccfSecretSpan.FindAllString(h, -1)) != 1 {
			return fmt.Errorf("%s: the key is not drawn as one masked span:\n%s", l, h)
		}
	}
	return nil
}

// --- Remote image: before the click ----------------------------------------------

func (s *ccfState) transcriptEquals(golden string) error {
	return ccfGolden(golden, strings.ReplaceAll(s.page, "</figure>", "</figure>\n"))
}

var ccfImg = regexp.MustCompile(`<img\b[^>]*>`)

func (s *ccfState) noImg() error {
	if imgs := ccfImg.FindAllString(s.page, -1); len(imgs) != 0 {
		return fmt.Errorf("the page draws %q before any click", imgs)
	}
	if regexp.MustCompile(`\ssrc="https?://`).MatchString(s.page) {
		return fmt.Errorf("a remote address is a src:\n%s", s.page)
	}
	return nil
}

func (s *ccfState) loadButtons(n int) error {
	if got := strings.Count(s.page, `class="ri-slot"`); got != n {
		return fmt.Errorf("%d slots, want %d", got, n)
	}
	if got := strings.Count(s.page, "Load image</button>"); got != n {
		return fmt.Errorf("%d load buttons, want %d", got, n)
	}
	if strings.Contains(s.page, `<code class="ri-address">https://img.example/code.png</code>`) || strings.Contains(s.page, `name="n" value="`+fmt.Sprint(n+1)+`"`) {
		return errors.New("the image inside code has a slot")
	}
	return nil
}

func (s *ccfState) nothingFetched() error {
	if err := s.mountRoutes(); err != nil {
		return err
	}
	if len(s.asked) != 0 {
		return fmt.Errorf("fetched %q before any click", s.asked)
	}
	return nil
}

func (s *ccfState) mountRoutes() error {
	if s.routes != nil {
		return nil
	}
	fetch := func(_ context.Context, addr string, _ int64) (int, []byte, error) {
		s.asked = append(s.asked, addr)
		if b, ok := s.fetchAnswers[addr]; ok {
			return http.StatusOK, b, nil
		}
		return http.StatusNotFound, nil, nil
	}
	s.routes = web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return ccfPeer{}, true },
		Resolver: access.Stores{Sessions: s.q}})
	svc := s.svc
	_, err := s.routes.Handle(testkit.Tree(ccfOuterT), remoteimage.Routes(remoteimage.Deps{
		Message: func(ctx context.Context, sid session.ID, seq event.Seq) (string, error) {
			return svc.AssistantText(ctx, sid, seq)
		},
		Fetch: func() (remoteimage.Fetch, bool) { return fetch, true },
	})...)
	return err
}

// --- Remote image: the click -----------------------------------------------------

func (s *ccfState) clickLoad(n string) error {
	if err := s.mountRoutes(); err != nil {
		return err
	}
	m := regexp.MustCompile(`<figure id="ri-(\d+)-` + regexp.QuoteMeta(n) + `" class="ri-slot">`).FindStringSubmatch(s.page)
	if m == nil {
		return fmt.Errorf("the page has no slot for image %s", n)
	}
	form := url.Values{web.TokenField: {ccfFormToken}, "seq": {m[1]}, "n": {n}}
	req := httptest.NewRequest(http.MethodPost, "/sessions/s1/images", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	s.click = httptest.NewRecorder()
	s.routes.ServeHTTP(s.click, req)
	return nil
}

func (s *ccfState) ownOriginImg() error {
	body := s.click.Body.String()
	if s.click.Code != http.StatusOK {
		return fmt.Errorf("the click answered %d: %s", s.click.Code, body)
	}
	imgs := ccfImg.FindAllString(body, -1)
	if len(imgs) != 1 {
		return fmt.Errorf("the slot draws %d img elements: %s", len(imgs), body)
	}
	m := regexp.MustCompile(`\ssrc="(/sessions/s1/images/[0-9a-f]{32})"`).FindStringSubmatch(imgs[0])
	if m == nil {
		return fmt.Errorf("the img's src is not on the host's own origin: %s", imgs[0])
	}
	s.src = m[1]
	return nil
}

func (s *ccfState) fetchedOnce(addr string) error {
	if want := []string{addr}; !slices.Equal(s.asked, want) {
		return fmt.Errorf("fetched %q, want %q", s.asked, want)
	}
	return nil
}

func (s *ccfState) servesPNG() error {
	get := httptest.NewRecorder()
	s.routes.ServeHTTP(get, httptest.NewRequest(http.MethodGet, s.src, nil))
	var want []byte
	for _, b := range s.fetchAnswers {
		want = b
	}
	if get.Code != http.StatusOK || get.Header().Get("Content-Type") != "image/png" || get.Body.String() != string(want) {
		return fmt.Errorf("GET %s: %d %q (%d bytes)", s.src, get.Code, get.Header().Get("Content-Type"), get.Body.Len())
	}
	return nil
}

// --- Live stream and plan review in Chromium --------------------------------------

func (s *ccfState) preflight() error {
	ctx, cancel := context.WithTimeout(ccfBG, 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the plan review scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *ccfState) planSession(plan, answer string) error {
	s.plan, s.answer = ccfUnquote(plan), answer
	return nil
}

func (s *ccfState) approvePlan(prompt string) error {
	if s.info.Path == "" || s.plan == "" {
		return errors.New("no browser or no recorded plan-mode session")
	}
	err := ccfProbe(ccfPlanSource, ccfPlanDir, ccfPlanFile, ccfPlanName,
		[]string{"CCF_PLAN=" + s.plan, "CCF_ANSWER=" + s.answer, "CCF_PROMPT=" + prompt, browser.EnvBrowser + "=" + s.info.Path}, &s.planOut)
	if err != nil {
		return fmt.Errorf("the probe stopped after %v: %w", s.planOut.Reached, err)
	}
	return nil
}

func (s *ccfState) planToggled() error {
	o := s.planOut
	if o.PlanBefore != "false" || o.PlanAfterToggle != "true" {
		return fmt.Errorf("plan mode was %q before and %q after the toggle", o.PlanBefore, o.PlanAfterToggle)
	}
	return nil
}

func (s *ccfState) reviewCard(text string) error {
	o := s.planOut
	if want := []string{"approve", "changes", "dismiss"}; !slices.Equal(o.ReviewButtons, want) {
		return fmt.Errorf("the review card offered %q, want %q", o.ReviewButtons, want)
	}
	if !strings.Contains(o.ReviewText, text) {
		return fmt.Errorf("the review card reads %q, want it to show %q", o.ReviewText, text)
	}
	return nil
}

func (s *ccfState) planOff() error {
	if s.planOut.PlanAfterApprove != "false" {
		return fmt.Errorf("after the approval plan mode is %q", s.planOut.PlanAfterApprove)
	}
	return nil
}

func (s *ccfState) cardClosed() error {
	if s.planOut.CardOpenAfter {
		return errors.New("the review card is still open after the approval")
	}
	return nil
}

func (s *ccfState) answerLive(answer string) error {
	o := s.planOut
	if !o.AnswerShown || !o.SameDocument {
		return fmt.Errorf("answer shown %v, same document %v", o.AnswerShown, o.SameDocument)
	}
	for _, n := range o.Transcript {
		if strings.Contains(n, answer) {
			return nil
		}
	}
	return fmt.Errorf("no transcript node shows %q: %q", answer, o.Transcript)
}

func (s *ccfState) turnEnded() error {
	if !s.planOut.Idle {
		return errors.New("the turn did not end")
	}
	return nil
}

func (s *ccfState) noTripwire() error {
	if !s.planOut.Finished {
		return fmt.Errorf("the probe stopped after %v", s.planOut.Reached)
	}
	if s.planOut.Tripwires != "" {
		return fmt.Errorf("tripwires %s", s.planOut.Tripwires)
	}
	return nil
}

// --- child probe -------------------------------------------------------------------

// ccfProbe overlays source as file into the package dir and runs name there
// as a child go test under the scenario tag; the probe writes its JSON report
// to CCF_OUT, decoded into out.
func ccfProbe(source, dir, file, name string, extra []string, out any) error {
	h, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return err
	}
	src, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	tmp := ccfOuterT.TempDir()
	probe := filepath.Join(tmp, file)
	if err := os.WriteFile(probe, src, 0o644); err != nil {
		return err
	}
	ov, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(h, filepath.FromSlash(dir), file): probe,
	}})
	if err != nil {
		return err
	}
	overlay := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlay, ov, 0o644); err != nil {
		return err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	outFile := filepath.Join(tmp, "out.json")
	ctx, cancel := context.WithTimeout(ccfBG, ccfProbeWait+2*time.Minute)
	defer cancel()
	// -count=1: the probe drives a built dsh and a browser, which the test cache does not track.
	cmd := exec.CommandContext(ctx, tool, "test", "-overlay", overlay, "-count=1", "-v", "-tags", "scenario",
		"-timeout", ccfProbeWait.String(), "-run", "^"+name+"$", "./"+dir+"/")
	cmd.Dir = h
	drop := []string{"GOWORK", "GOFLAGS", "CCF_OUT"}
	for _, kv := range extra {
		k, _, _ := strings.Cut(kv, "=")
		drop = append(drop, k)
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, append([]string{"GOWORK=off", "CCF_OUT=" + outFile}, extra...)...)
	log, runErr := cmd.CombinedOutput()
	data, err := os.ReadFile(outFile)
	if err != nil {
		return fmt.Errorf("the probe %s wrote no result (%v): %v\n%s", name, runErr, err, log)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the probe %s's result %s: %w", name, data, err)
	}
	if runErr != nil {
		return fmt.Errorf("the probe %s failed (%s): %v\n%s", name, data, runErr, log)
	}
	fmt.Printf("    [probe %s: %s]\n", name, data)
	return nil
}

func InitializeScenario_browser_ui_at_parity_conversation_controls_feedback_and_long_sessions(ctx *godog.ScenarioContext) {
	s := &ccfState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = ccfState{}
		return c, nil
	})

	ctx.Step(`^a session whose user message reads "(.*)"$`, s.userMessage)
	ctx.Step(`^"([^"]*)" is the API-key-shaped string "([^"]*)" followed by "([^"]*)" (\d+) times$`, s.apiKeyIs)
	ctx.Step(`^the secret store has released the value "([^"]*)"$`, s.releasedValue)
	ctx.Step(`^the transcript renders the session in "([^"]*)"$`, s.renders)
	ctx.Step(`^the user node's HTML equals "([^"]*)"$`, s.userNodeEquals)
	ctx.Step(`^the drawn page contains neither the API key nor "([^"]*)"$`, s.noCredential)
	ctx.Step(`^the key is drawn as one masked span of format "([^"]*)"$`, s.maskedSpan)
	ctx.Step(`^the mentions "([^"]*)", "([^"]*)" and "([^"]*)" are drawn as composer chips$`, s.chips)
	ctx.Step(`^no language draws a credential or the held-open notice$`, s.everyLanguageMasked)

	ctx.Step(`^a session whose model output reads "(.*)"$`, s.modelOutput)
	ctx.Step(`^a fetcher that answers "([^"]*)" with a PNG$`, s.fetcherAnswers)
	ctx.Step(`^the transcript HTML equals "([^"]*)"$`, s.transcriptEquals)
	ctx.Step(`^no img element is drawn and no remote address is a src$`, s.noImg)
	ctx.Step(`^the page offers (\d+) load buttons, none for the image inside code$`, s.loadButtons)
	ctx.Step(`^nothing was fetched before a click$`, s.nothingFetched)
	ctx.Step(`^the load button of image (\d+) is clicked$`, s.clickLoad)
	ctx.Step(`^the slot answers with one img whose src is on the host's own origin$`, s.ownOriginImg)
	ctx.Step(`^only "([^"]*)" was fetched, once$`, s.fetchedOnce)
	ctx.Step(`^the host serves the fetched PNG at that src$`, s.servesPNG)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^the built dsh web replays a plan-mode session whose model calls exit_plan_mode with "(.*)" then answers "([^"]*)"$`, s.planSession)
	ctx.Step(`^the owner enters plan mode from the docks, sends "([^"]*)" and approves the plan review$`, s.approvePlan)
	ctx.Step(`^plan mode was off before and on after the toggle$`, s.planToggled)
	ctx.Step(`^the plan review card offered approve, request changes and dismiss and showed "([^"]*)"$`, s.reviewCard)
	ctx.Step(`^after the approval plan mode is off on the live docks$`, s.planOff)
	ctx.Step(`^the review card is no longer open$`, s.cardClosed)
	ctx.Step(`^the answer "([^"]*)" arrived on the live tail without a reload$`, s.answerLive)
	ctx.Step(`^the turn ended$`, s.turnEnded)
	ctx.Step(`^the run tripped no tripwire$`, s.noTripwire)
}

func TestE2E_browser_ui_at_parity_conversation_controls_feedback_and_long_sessions(t *testing.T) {
	ccfOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_conversation_controls_feedback_and_long_sessions,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_conversation_controls_feedback_and_long_sessions.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the conversation controls, feedback and long sessions scenarios failed")
	}
}
