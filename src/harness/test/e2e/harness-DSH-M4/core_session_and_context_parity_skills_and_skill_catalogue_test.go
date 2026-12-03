//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"iter"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/fsprovider"
	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// Stage 2.8 (implementation-plan.md, DH-S-25) end to end: the skill registry
// (context/skill) over the filesystem provider (context/skill/fsprovider) and
// a binary (embedded) provider; completions/skill (host/routes/sessions) on the
// real dsh web; and the skill tool (context/skill/tool) in a driven turn.

var (
	sscOuterT *testing.T
	// sscBin is ./cmd/dsh built from this checkout; sscTermHost is the web
	// kit's terminal host (dsh prints its launch link only on a terminal).
	sscBin, sscTermHost string
)

const (
	sscRoute    vocab.RouteID = "r/ssc-skill"
	sscNoOpen                 = "- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n"
	sscBody                   = "SSC-REVIEW-BODY: read the diff twice."
	sscProjBody               = "SSC-PROJECT-REVIEW"
	sscUserBody               = "SSC-USER-REVIEW"
	sscBinBody                = "SSC-BINARY-REVIEW"
)

var (
	sscLaunchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	sscFormToken  = regexp.MustCompile(`"X-DSH-Token":"([^"]+)"`)
	sscControl    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
	sscItem       = regexp.MustCompile(`<li[^>]*>[^<]*</li>`)
)

func sscPlain(s string) string { return sscControl.ReplaceAllString(s, "") }

func sscRedact(s string) string {
	return regexp.MustCompile(`([?&]token=)[A-Za-z0-9_\-]+`).ReplaceAllString(s, "${1}REDACTED")
}

func sscWrite(files map[string]string) error {
	for p, text := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func sscSkillFile(desc, body string) string {
	return "---\ndescription: " + desc + "\n---\n" + body + "\n"
}

type sscState struct {
	ctx     context.Context
	cancel  context.CancelFunc
	root    *cordis.Context
	cleanup []func()

	// catalogue
	reg     *skill.Service
	project string
	cat     skill.Catalogue

	// web
	tmp    string
	host   *launcher.Host
	client *http.Client
	origin string
	sid    string
	code   int
	body   string

	// tool
	drv   *driver.Driver
	inbox *agent.Inbox
	sent  *sscRecorder
	reqs  []session.Request
}

func (s *sscState) close() {
	for i := len(s.cleanup) - 1; i >= 0; i-- {
		s.cleanup[i]()
	}
	if s.host != nil {
		if err := s.host.Stop(); err != nil {
			sscOuterT.Logf("stopping dsh web: %v", err)
		}
	}
	if s.root != nil {
		s.root.Dispose()
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.tmp != "" {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for range 40 { // a stopped host's files can stay locked briefly on Windows
			if os.RemoveAll(s.tmp) == nil {
				break
			}
			<-tick.C
		}
	}
}

func (s *sscState) newRoot() *cordis.Context {
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	return s.root
}

// --- Scenario: Project skill overrides user and binary skill -------------------

func (s *sscState) projectUserAndBinary(name, binName string) error {
	if name != binName {
		return fmt.Errorf("the scenario names %q and %q, want one name", name, binName)
	}
	base, err := os.MkdirTemp("", "sscfs")
	if err != nil {
		return err
	}
	s.tmp = base
	s.project = filepath.Join(base, "project")
	userHome := filepath.Join(base, "user-home")
	agentsHome := filepath.Join(base, "agents-home")
	if err := sscWrite(map[string]string{
		filepath.Join(s.project, ".git", "HEAD"):                     "ref: refs/heads/main\n",
		filepath.Join(s.project, ".dsh", "skills", name, "SKILL.md"): sscSkillFile("Project review.", sscProjBody),
		filepath.Join(userHome, "skills", name+".md"):                sscSkillFile("User review.", sscUserBody),
		filepath.Join(agentsHome, "skills", ".keep"):                 "",
		filepath.Join(s.project, "src", "main.go"):                   "package main\n",
	}); err != nil {
		return err
	}
	root := s.newRoot()
	s.reg = skill.New(skill.Default(), nil)
	cfg := fsprovider.Default()
	cfg.HarnessHome, cfg.AgentsHome = userHome, agentsHome
	f, err := fsprovider.New(local.New(), cfg)
	if err != nil {
		return err
	}
	for _, r := range f.Registrations() {
		if _, err := s.reg.RegisterProvider(root, r.Provider, r.Options); err != nil {
			return err
		}
	}
	bin := skill.Definition{
		Entry: skill.Entry{Candidate: skill.Candidate{Name: name, Description: "Binary review.", ModelInvocable: true, UserInvocable: true}},
		Body:  skill.Body{Text: sscBinBody, Digest: "bin", Bytes: len(sscBinBody)},
	}
	_, err = s.reg.RegisterProvider(root, skill.Static(bin), skill.ProviderOptions{Name: "skill.embedded", Class: skill.ClassEmbedded})
	return err
}

func (s *sscState) catalogueBuilt() error {
	// Asked from a directory inside the project: the provider finds its root by the .git marker.
	cat, err := s.reg.Snapshot(s.ctx, skill.View{Dir: filepath.Join(s.project, "src")})
	if err != nil {
		return err
	}
	if cat.Incomplete {
		return fmt.Errorf("the catalogue is incomplete: %+v", cat.Providers)
	}
	s.cat = cat
	return nil
}

func (s *sscState) oneEntryWithSource(name, source string) error {
	var hits []skill.Entry
	for _, e := range s.cat.Entries {
		if e.Name == name {
			hits = append(hits, e)
		}
	}
	if len(hits) != 1 {
		return fmt.Errorf("%d %q entries listed, want 1: %+v", len(hits), name, s.cat.Entries)
	}
	if string(hits[0].Class) != source {
		return fmt.Errorf("%q is listed with source %q, want %q", name, hits[0].Class, source)
	}
	if !strings.HasPrefix(hits[0].Path, s.project) {
		return fmt.Errorf("%q is read from %q, not the project %q", name, hits[0].Path, s.project)
	}
	return nil
}

func (s *sscState) othersShadowed(name, by string) error {
	var classes []string
	for _, e := range s.cat.Shadowed {
		if e.Name != name {
			continue
		}
		if string(e.ShadowedBy) != by {
			return fmt.Errorf("the %s %q is shadowed by %q, want %q", e.Class, name, e.ShadowedBy, by)
		}
		classes = append(classes, string(e.Class))
	}
	slices.Sort(classes)
	if want := []string{string(skill.ClassEmbedded), string(skill.ClassUser)}; !slices.Equal(classes, want) {
		return fmt.Errorf("shadowed %q classes = %q, want %q", name, classes, want)
	}
	return nil
}

func (s *sscState) loadReadsProject(name string) error {
	d, err := s.reg.Load(s.ctx, skill.View{Dir: filepath.Join(s.project, "src")}, name, skill.ByModel)
	if err != nil {
		return err
	}
	if d.Class != skill.ClassProject || !strings.Contains(d.Body.Text, sscProjBody) ||
		strings.Contains(d.Body.Text, sscUserBody) || strings.Contains(d.Body.Text, sscBinBody) {
		return fmt.Errorf("loaded %q from %s: %q, want the project body", name, d.Class, d.Body.Text)
	}
	return nil
}

// --- Scenario: Skill completion served by the web host --------------------------

func (s *sscState) request(method, path string, form url.Values, accept, token string) (int, []byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(s.ctx, method, s.origin+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en")
	if method != http.MethodGet {
		req.Header.Set("Origin", s.origin)
		req.Header.Set("X-DSH-Token", token)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := s.client.Do(req)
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

func (s *sscState) postJSON(path string, form url.Values, token string, out any) error {
	code, body, err := s.request(http.MethodPost, path, form, "application/json", token)
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("POST %s answered %d: %s", path, code, body)
	}
	return json.Unmarshal(body, out)
}

func (s *sscState) webWithProjectSkills(a, b string) error {
	// A short root: the control socket's path must fit a Unix socket address.
	root, err := os.MkdirTemp("", "dshsk")
	if err != nil {
		return err
	}
	s.tmp = root
	homeDir := filepath.Join(root, "home")
	agents := filepath.Join(root, "agents") // an empty ~/.agents: no skill of the machine's user leaks in
	ws := filepath.Join(root, "workspace")
	if err := sscWrite(map[string]string{
		filepath.Join(agents, "skills", ".keep"):           "",
		filepath.Join(ws, ".git", "HEAD"):                  "ref: refs/heads/main\n",
		filepath.Join(ws, ".dsh", "skills", a, "SKILL.md"): sscSkillFile("Review a change.", a),
		filepath.Join(ws, ".dsh", "skills", b+".md"):       sscSkillFile("Lint the tree.", b),
	}); err != nil {
		return err
	}
	layer := filepath.Join(root, "layer.yaml")
	text := sscNoOpen + "- id: skill.filesystem\n  name: skill.filesystem\n  merge:\n    agentsHome: '" + agents + "'\n"
	if err := os.WriteFile(layer, []byte(text), 0o600); err != nil {
		return err
	}
	argv := []string{sscTermHost, sscBin, "--home", homeDir, "--layer", layer, "web", "--port", "0", "--no-open"}
	s.host = launcher.Spawn(sscOuterT, launcher.Program{Argv: argv, Env: []string{"DSH_HOME=" + homeDir}})

	link := ""
	deadline := time.Now().Add(2 * time.Minute)
	for link == "" {
		if link = sscLaunchLink.FindString(sscPlain(s.host.Stderr.String())); link != "" {
			break
		}
		select {
		case <-s.host.Process.Exited():
			return fmt.Errorf("dsh web exited before printing its launch link:\n%s", sscRedact(sscPlain(s.host.Stdout.String()+s.host.Stderr.String())))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("dsh web printed no launch link within 2m:\n%s", sscRedact(sscPlain(s.host.Stderr.String())))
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
	s.origin, s.client = origin, &http.Client{Jar: jar, Timeout: time.Minute}
	code, body, err := s.request(http.MethodGet, link[len(origin):], nil, "text/html", "")
	if err != nil {
		return errors.New("the launch-link exchange failed") // err quotes the token
	}
	m := sscFormToken.FindStringSubmatch(html.UnescapeString(string(body)))
	if code != http.StatusOK || m == nil {
		return fmt.Errorf("the launch-link exchange answered %d with no form token", code)
	}
	token := m[1]
	var w struct {
		ID string `json:"id"`
	}
	if err := s.postJSON("/workspaces", url.Values{"path": {ws}}, token, &w); err != nil {
		return err
	}
	var created struct {
		Session string `json:"session"`
	}
	if err := s.postJSON("/sessions", url.Values{"workspace": {w.ID}, "requestId": {"ssc-completions"}}, token, &created); err != nil {
		return err
	}
	if created.Session == "" {
		return errors.New("creating a session answered no session id")
	}
	s.sid = created.Session
	return nil
}

func (s *sscState) requestsCompletions(path string) error {
	code, body, err := s.request(http.MethodGet, "/sessions/"+url.PathEscape(s.sid)+"/"+path, nil, "text/html", "")
	if err != nil {
		return err
	}
	s.code, s.body = code, string(body)
	return nil
}

func (s *sscState) listsSkillWithSource(name, source string) error {
	items := sscItem.FindAllString(s.body, -1)
	want := []string{`<li data-source="` + source + `">` + name + `</li>`}
	if s.code != http.StatusOK || strings.Contains(s.body, "data-notice") || !slices.Equal(items, want) {
		return fmt.Errorf("completions answered %d %s; items %q, want %q", s.code, s.body, items, want)
	}
	return nil
}

func (s *sscState) doesNotOffer(name string) error {
	if strings.Contains(s.body, ">"+name+"<") {
		return fmt.Errorf("completions offer %q, which does not match the prefix: %s", name, s.body)
	}
	return nil
}

// --- Scenario: Model loads a skill by tool -------------------------------------

// sscRecorder keeps every request the driver streamed.
type sscRecorder struct {
	driver.Models
	mu   sync.Mutex
	sent []session.Request
}

func (r *sscRecorder) Prepare(ctx context.Context, rt vocab.RouteID, model string, c vocab.Controls) (llm.Prepared, error) {
	p, err := r.Models.Prepare(ctx, rt, model, c)
	return sscRecorded{Prepared: p, r: r}, err
}

type sscRecorded struct {
	llm.Prepared
	r *sscRecorder
}

func (p sscRecorded) Stream(ctx context.Context, req session.Request, sink llm.AttemptSink) iter.Seq[vocab.Chunk] {
	p.r.mu.Lock()
	p.r.sent = append(p.r.sent, req)
	p.r.mu.Unlock()
	return p.Prepared.Stream(ctx, req, sink)
}

type sscAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a sscAgent) Ref() agent.Ref      { return a.ref }
func (a sscAgent) ScopeKey() scope.Key { return scope.Key{} }

// sscTexts is every text of a request: text blocks and tool-result parts, with
// the source kind of each ("tool-result" for a tool result's part).
func sscTexts(req session.Request) (all, kinds []string, err error) {
	msgs, err := req.Messages()
	if err != nil {
		return nil, nil, err
	}
	for _, m := range msgs {
		src, _ := m.Source()
		for _, b := range m.Blocks() {
			switch {
			case b.Text != nil:
				all, kinds = append(all, b.Text.Text), append(kinds, src.Kind)
			case b.ToolResult != nil:
				for _, p := range b.ToolResult.Parts {
					if p.Text != nil {
						all, kinds = append(all, p.Text.Text), append(kinds, "tool-result")
					}
				}
			}
		}
	}
	return all, kinds, nil
}

func (s *sscState) scriptedModelCallsSkill(name string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("building the turn rig: %v", p)
		}
	}()
	root := s.newRoot()
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		w, err := root.Use(c, cordis.None{})
		if err != nil {
			return err
		}
		if err := w.Wait(); err != nil {
			return err
		}
	}
	var (
		svc tools.Service
		tab scope.Table
	)
	w, err := root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if svc, err = tools.Key.Get(c); err != nil {
			return err
		}
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err != nil {
		return err
	}
	if err := w.Wait(); err != nil {
		return err
	}

	// The in-memory catalogue: one project skill, a bundle with one resource.
	reg := skill.New(skill.Default(), nil)
	review := skill.Definition{
		Entry: skill.Entry{Candidate: skill.Candidate{Name: name, Description: "Review a change.", ModelInvocable: true, UserInvocable: true,
			Path: "/p/.dsh/skills/" + name + "/SKILL.md", Dir: "/p/.dsh/skills/" + name}},
		Body: skill.Body{Text: sscBody, Digest: "d1", Bytes: len(sscBody), Resources: []string{"checklist.md"}},
	}
	if _, err := reg.RegisterProvider(root, skill.Static(review), skill.ProviderOptions{Name: "ssc.project", Class: skill.ClassProject}); err != nil {
		return err
	}
	sk, err := skilltool.New(reg, func(agent.Ref) (string, error) { return "/p", nil }, skilltool.Default())
	if err != nil {
		return err
	}
	if _, err := svc.Register(root, sk.Declaration()); err != nil {
		return err
	}
	sess, err := session.NewService(root, memstore.New(), session.Config{}).Create(s.ctx, nil, session.CreateOptions{Header: session.Header{ID: "s-ssc"}})
	if err != nil {
		return err
	}
	s.cleanup = append(s.cleanup, func() { _ = sess.Close(context.Background()) })
	pipe, _, err := request.New(root, request.Options{
		Table:    tab,
		Sessions: func(agent.Ref) (request.Log, error) { return sess, nil },
		Scopes:   func(agent.Ref) (scope.Key, error) { return scope.Key{}, nil },
	})
	if err != nil {
		return err
	}
	if _, err := pipe.Register(root, sk); err != nil {
		return err
	}
	rt := llm.New()
	fakemodel.Register(sscOuterT, rt, sscRoute, fakemodel.NewTransport(sscOuterT,
		fakemodel.Calls(fakemodel.Tool("c1", skilltool.ToolName, `{"name":"`+name+`"}`)),
		fakemodel.Reply("done")))
	s.sent = &sscRecorder{Models: rt}
	if s.inbox, err = agent.OpenInbox(s.ctx, sess); err != nil {
		return err
	}
	mod, err := agent.OpenModel(s.ctx, sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: sscRoute}})
	if err != nil {
		return err
	}
	pr, err := prompt.New(root, tab, prompt.Config{})
	if err != nil {
		return err
	}
	s.drv, err = driver.Start(driver.Options{
		Context: root, Agent: sscAgent{ref: agent.Ref{Session: "s-ssc", Incarnation: 1}},
		Session: sess, Inbox: s.inbox, Model: mod, Models: s.sent, Tools: svc, Prompt: pr,
	})
	if err != nil {
		return err
	}
	drv := s.drv
	s.cleanup = append(s.cleanup, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = drv.Close(ctx)
	})
	return nil
}

func (s *sscState) turnRuns() error {
	if _, err := s.inbox.Send(s.ctx, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "review my change"}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	if err := s.drv.WaitIdle(ctx); err != nil {
		return err
	}
	s.sent.mu.Lock()
	s.reqs = append([]session.Request(nil), s.sent.sent...)
	s.sent.mu.Unlock()
	if len(s.reqs) != 2 {
		return fmt.Errorf("the turn streamed %d requests, want 2 (the call, then the reply)", len(s.reqs))
	}
	return nil
}

func (s *sscState) bodyInNextRequestOnce() error {
	all, _, err := sscTexts(s.reqs[1])
	if err != nil {
		return err
	}
	joined := strings.Join(all, "\n")
	if n := strings.Count(joined, sscBody); n != 1 {
		return fmt.Errorf("the body is in the next request %d times, want once:\n%s", n, joined)
	}
	return nil
}

func (s *sscState) bodyNotInFirst() error {
	all, kinds, err := sscTexts(s.reqs[0])
	if err != nil {
		return err
	}
	if strings.Contains(strings.Join(all, "\n"), sscBody) {
		return errors.New("the body reached the model before it was loaded")
	}
	for i, k := range kinds {
		if k == request.KindSkillCatalog && strings.Contains(all[i], "- review (project)") {
			return nil
		}
	}
	return fmt.Errorf("the first request has no catalogue listing review: %q", all)
}

func (s *sscState) resultNamesSource(source string) error {
	all, kinds, err := sscTexts(s.reqs[1])
	if err != nil {
		return err
	}
	for i, k := range kinds {
		if k != "tool-result" || !strings.Contains(all[i], sscBody) {
			continue
		}
		for _, want := range []string{`<skill_content name="review" class="` + source + `" provider="ssc.project"`, `path="/p/.dsh/skills/review/SKILL.md"`} {
			if !strings.Contains(all[i], want) {
				return fmt.Errorf("the tool result lacks %q:\n%s", want, all[i])
			}
		}
		return nil
	}
	return fmt.Errorf("no tool result carries the body: %q", all)
}

// --- wiring ---------------------------------------------------------------------

func InitializeScenario_core_session_and_context_parity_skills_and_skill_catalogue(ctx *godog.ScenarioContext) {
	s := &sscState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sscState{}
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^a temp project and user directory each holding skill "([^"]*)" and a binary skill "([^"]*)"$`, s.projectUserAndBinary)
	ctx.Step(`^the catalogue is built$`, s.catalogueBuilt)
	ctx.Step(`^one "([^"]*)" entry is listed with source "([^"]*)"$`, s.oneEntryWithSource)
	ctx.Step(`^the user and binary "([^"]*)" skills are reported shadowed by "([^"]*)"$`, s.othersShadowed)
	ctx.Step(`^loading "([^"]*)" for the model reads the project body$`, s.loadReadsProject)

	ctx.Step(`^dsh web on a temp home with two project skills "([^"]*)" and "([^"]*)"$`, s.webWithProjectSkills)
	ctx.Step(`^the browser API requests "([^"]*)"$`, s.requestsCompletions)
	ctx.Step(`^the response lists the matching skill "([^"]*)" with its source "([^"]*)"$`, s.listsSkillWithSource)
	ctx.Step(`^the response does not offer "([^"]*)"$`, s.doesNotOffer)

	ctx.Step(`^a scripted model that calls the skill tool for "([^"]*)"$`, s.scriptedModelCallsSkill)
	ctx.Step(`^the turn runs$`, s.turnRuns)
	ctx.Step(`^the skill body enters the next request once$`, s.bodyInNextRequestOnce)
	ctx.Step(`^the skill body is not in the first request$`, s.bodyNotInFirst)
	ctx.Step(`^the tool result names the source "([^"]*)"$`, s.resultNamesSource)
}

func TestE2E_core_session_and_context_parity_skills_and_skill_catalogue(t *testing.T) {
	sscOuterT = t
	// Build here, on t's own goroutine: launcher.Build fails t directly.
	mod := filepath.Join("..", "..", "..")
	sscBin = launcher.Build(t, mod, "./cmd/dsh")
	sscTermHost = launcher.Build(t, mod, "./internal/testkit/web/testdata/termhost")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_skills_and_skill_catalogue,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_skills_and_skill_catalogue.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("skills and skill catalogue scenarios failed")
	}
}
