//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	weblane "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/run"
)

// The e2e suite of Stage 5.9 (M5-TC-22). connections_and_jobs.feature runs the
// stage's own tests by name; this suite drives the code itself. The host in
// Chrome, the step trace and the scenario's testing.TB are woiState, woiTrace
// and pfoTB of the sibling suites.

const (
	cpjFeature = "external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures.feature"
	cpjPages   = "../../../internal/ui/connectionspage/testdata"
	cpjRuns    = "../../../internal/ui/work/run/testdata"
	cpjAccess  = "cpj-canary-access"
	// The replayed model's answers: to the tool's result, and to the job's end.
	cpjStarted = "The members run in the background."
	cpjEnded   = "The background workflow was stopped."
	cpjNode    = `document.querySelector('#transcript details.wr[data-node="workflow-run"]')`
)

// cpjOuterT is the suite's *testing.T, which names the test to the kit.
var cpjOuterT *testing.T

// cpjNoKey is a web search provider without a credential.
type cpjNoKey struct{ id string }

func (p cpjNoKey) Info() connweb.ProviderInfo {
	return connweb.ProviderInfo{ID: p.id, Label: strings.ToUpper(p.id[:1]) + p.id[1:]}
}
func (cpjNoKey) Check(context.Context, string) connweb.Availability {
	return connweb.Availability{Reason: connweb.ReasonProviderUnavailable, Detail: "no credential"}
}
func (cpjNoKey) Search(context.Context, connweb.SearchRequest) (connweb.SearchResult, error) {
	return connweb.SearchResult{}, errors.New("a page render searches nothing")
}

// cpjCLI is the CLI connector the committed golden was drawn with.
type cpjCLI struct{}

func (cpjCLI) Accounts(context.Context) []connector.AccountView {
	return []connector.AccountView{{Connector: "gh", Kind: connector.CLIAccount, Phase: connector.Failed,
		Problem: "connector/tool-missing", Actions: []connector.Action{connector.Link, connector.Unlink}}}
}

type cpjState struct {
	woiState

	iss      *fakeoauth.Issuer
	accounts *oauth.Manager
	web      *connweb.Registry
	page     string

	recorded string // the recorded session's file
	node     string
	job      string // the job id the run node shows
}

// ---- The connections page --------------------------------------------------

func (s *cpjState) servers(a, b string) error {
	return s.tb.run(func() {
		s.iss = fakeoauth.New(s.tb, fakeoauth.Options{ClientID: "dsh", AccessTokens: []string{cpjAccess}})
		dir := filepath.Join(s.tb.TempDir(), "secrets")
		var err error
		s.accounts, err = oauth.New(oauth.Options{
			Secrets: secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})),
			Client:  s.iss.Client(), Origin: func() string { return "http://127.0.0.1:7777" },
		},
			oauth.Server{Name: a, Issuer: s.iss.URL, Resource: "http://127.0.0.1:9/" + a, ClientID: "dsh"},
			oauth.Server{Name: b, Issuer: s.iss.URL, Resource: "http://127.0.0.1:9/" + b, ClientID: "dsh"})
		s.must(err)
	})
}

// links takes one account through the authorization code flow at the issuer.
func (s *cpjState) links(server, _ string) error {
	return s.tb.run(func() {
		ctx := context.Background()
		u, err := s.accounts.Link(ctx, server)
		s.must(err)
		back, err := s.iss.Approve(u)
		s.must(err)
		s.must(s.accounts.Callback(ctx, server, back.Query()))
		if !s.iss.Valid(cpjAccess) {
			s.tb.Fatal("the issuer gave out no token, so the page could not show one")
		}
	})
}

func (s *cpjState) noCredential(provider string) error {
	s.web = connweb.New(connweb.Config{})
	_, err := s.web.RegisterSearch(cpjNoKey{provider})
	return err
}

func (s *cpjState) renderPage() error {
	h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en", FormToken: "form-owner"}, settings.Deps{
		MCP: func() ([]mcp.ServerHealth, bool) {
			return []mcp.ServerHealth{
				{Name: "files", Listed: true, Status: fleet.Status{State: fleet.Connected, Tools: 3}},
				{Name: "tickets", Listed: true, Status: fleet.Status{State: fleet.Connected, Tools: 2}},
				{Name: "wiki", Err: errors.New("mcp/authorization-required")},
			}, true
		},
		Accounts:   func() (connectionspage.Accounts, bool) { return s.accounts, true },
		Hosted:     hosted.Views,
		Connectors: func() []connector.AccountSource { return []connector.AccountSource{cpjCLI{}} },
		Web:        func() (connweb.Service, bool) { return s.web, true },
	})
	s.page = h.String()
	return err
}

// cpjGolden compares got with a committed golden, which this suite never writes.
func cpjGolden(dir, name, got string) error {
	want, err := os.ReadFile(filepath.Join(filepath.FromSlash(dir), name))
	if err != nil {
		return err
	}
	norm := func(t string) string { return strings.TrimRight(strings.ReplaceAll(t, "\r\n", "\n"), "\n") }
	if norm(got) != norm(string(want)) {
		return fmt.Errorf("the render differs from %s:\n got %s\nwant %s", name, got, want)
	}
	return nil
}

func (s *cpjState) pageGolden(name string) error { return cpjGolden(cpjPages, name, s.page) }

func (s *cpjState) accountPhase(server, phase string) error {
	if want := `id="account-` + server + `" data-phase="` + phase + `"`; !strings.Contains(s.page, want) {
		return fmt.Errorf("the page lacks %s", want)
	}
	return nil
}

func (s *cpjState) providerReason(provider, reason string) error {
	row := regexp.MustCompile(`(?s)<li [^>]*data-provider="` + provider + `".*?</li>`).FindString(s.page)
	if !strings.Contains(row, `data-usable="false"`) || !strings.Contains(row, reason) {
		return fmt.Errorf("the row of %s is %q, want it unusable for %q", provider, row, reason)
	}
	return nil
}

// noTokens matches any refresh token by shape: the issuer numbers codes and
// tokens from one counter, so a fixed number may name a token never issued.
func (s *cpjState) noTokens() error {
	if tok := regexp.MustCompile(regexp.QuoteMeta(cpjAccess) + `|refresh-\d+`).FindString(s.page); tok != "" {
		return fmt.Errorf("the page holds %s", tok)
	}
	return nil
}

// ---- The run node over the recorded session --------------------------------

func (s *cpjState) recordedSession(name string) error {
	s.recorded = filepath.Join(filepath.FromSlash(cpjRuns), name)
	_, err := os.Stat(s.recorded)
	return err
}

// renderNode imports the recording into a fresh home and draws the session's
// transcript, whose one run node it keeps.
func (s *cpjState) renderNode() error {
	return s.tb.run(func() {
		ctx := context.Background()
		h := home.New(filepath.Join(s.tb.TempDir(), "h"))
		s.must(home.Ensure(h))
		st, err := sqlite.OpenHome(ctx, h)
		s.must(err)
		defer func() {
			if err := st.Close(ctx); err != nil {
				s.tb.Error(err)
			}
		}()
		f, err := os.Open(s.recorded)
		s.must(err)
		defer func() { _ = f.Close() }()
		hd, err := st.Import(ctx, f, sqlite.ImportOptions{NewID: "s1"})
		s.must(err)
		q := query.New(st)
		tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
		_, err = tr.Define(run.Def())
		s.must(err)
		p, err := tr.Page(ctx, ui.Req{Lang: "en", FormToken: "form-p1"}, session.ID(hd.ID))
		s.must(err)
		nodes := regexp.MustCompile(`(?s)<details class="wr".*?</details>`).FindAllString(p.Main.String(), -1)
		if len(nodes) != 1 {
			s.tb.Fatalf("%d run nodes in the recorded session, want one", len(nodes))
		}
		s.node = nodes[0]
	})
}

func (s *cpjState) nodeGolden(name string) error { return cpjGolden(cpjRuns, name, s.node) }

// cpjRecorded is the payloads of the recording's events of type typ, read from
// the file's own lines and not through the code that draws them.
func cpjRecorded[T any](s *cpjState, typ string) ([]T, error) {
	b, err := os.ReadFile(s.recorded)
	if err != nil {
		return nil, err
	}
	var out []T
	for l := range strings.Lines(string(b)) {
		var e struct{ Type, Data string }
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			return nil, err
		}
		if e.Type != typ {
			continue
		}
		var p T
		if err := json.Unmarshal([]byte(e.Data), &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the recording holds no %s", typ)
	}
	return out, nil
}

func (s *cpjState) nodeJob() error {
	reg, err := cpjRecorded[jobs.Registered](s, jobs.RegisteredType.Name())
	if err != nil {
		return err
	}
	s.job = string(reg[0].JobID)
	if want := `<code>` + s.job + `</code>`; len(reg) != 1 || !strings.Contains(s.node, want) {
		return fmt.Errorf("the recording registered %d jobs, the first %s; the node lacks %s", len(reg), s.job, want)
	}
	return nil
}

func (s *cpjState) nodeMembers() error {
	starts, err := cpjRecorded[workflow.MemberStart](s, workflow.MemberStartType.Name())
	if err != nil {
		return err
	}
	var want, got []string
	for _, m := range starts {
		want = append(want, m.Member.Label+" /sessions/"+m.Member.Child)
	}
	for _, m := range regexp.MustCompile(`<li class="wr-member"[^>]*><a href="([^"]+)">([^<]+)</a>`).FindAllStringSubmatch(s.node, -1) {
		got = append(got, m[2]+" "+m[1])
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the node links %q, the recording started %q", got, want)
	}
	return nil
}

func (s *cpjState) nodeStop() error {
	if want := `action="/sessions/s1/jobs/` + s.job + `/stop"`; !strings.Contains(s.node, want) || strings.Contains(s.node, "/cancel") {
		return fmt.Errorf("want only %s on the node:\n%s", want, s.node)
	}
	return nil
}

// ---- dsh web in Chrome -----------------------------------------------------

// say is one replayed answer of the model.
func (s *cpjState) say(id string, b vocab.Block) vocab.Message {
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, b)
	s.must(err)
	return m
}

// workflowCall is the model starting a background workflow: its script starts
// the members api and ui with dsh itself and then runs until it is stopped.
func (s *cpjState) workflowCall() vocab.Message {
	member := "'" + dshbin.Path(s.tb) + "' tool call workflow_agent --arg prompt=check-%[1]s --arg label=%[1]s\n"
	interpreter, sleep := "bash", "sleep 600\n"
	if runtime.GOOS == "windows" {
		member, interpreter, sleep = "& "+member, "pwsh", "Start-Sleep -Seconds 600\n"
	}
	args, err := json.Marshal(map[string]any{
		"meta":              map[string]string{"name": "e2e-members", "description": "checks two parts in the background"},
		"script":            fmt.Sprintf(member, "api") + fmt.Sprintf(member, "ui") + sleep,
		"interpreter":       interpreter,
		"run_in_background": true,
	})
	s.must(err)
	return s.say("m1", vocab.ToolUseBlock("call_members", "workflow", args))
}

// replay writes a replay in dir: the session's answers, and those of each child
// it starts, in start order.
func (s *cpjState) replay(dir string, answers []vocab.Message, children ...vocab.Message) string {
	s.must(os.MkdirAll(filepath.Join(dir, "children"), 0o755))
	write := func(name string, started int, answers []vocab.Message) {
		text, seq := "{\"dsh_export\":1}\n", 0
		add := func(typ string, data any) {
			d, err := json.Marshal(data)
			s.must(err)
			l, err := json.Marshal(map[string]any{"seq": seq, "type": typ, "pv": 4, "data": string(d)})
			s.must(err)
			text, seq = text+string(l)+"\n", seq+1
		}
		for i := range started {
			add("subagent/started", map[string]string{"child": fmt.Sprintf("e2e-child-%d", i+1)})
		}
		for _, m := range answers {
			add("assistant/message", map[string]any{"message": m, "request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1, "total": 2}})
		}
		s.must(os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	write("session.jsonl", len(children), answers)
	for i, m := range children {
		write(filepath.Join("children", fmt.Sprintf("child-%d.jsonl", i+1)), 0, []vocab.Message{m})
	}
	return dir
}

// cpjLayer is the operator's configuration: workflows and delegation, which no
// shipped profile turns on, and one OAuth MCP server allowed by the sharing
// gate. PowerShell does not start under the restricted token, so the script
// runs without a sandbox; a start gets a minute, since the 5 s default is short
// on a loaded machine.
const cpjLayer = `- insert:
    - id: workflow.engine
      name: workflow.engine
    - id: workflow.tools
      name: workflow.tools
    - id: subagents
      name: subagent.manager
    - id: workflow.agent
      name: workflow.agent
- id: preset.standard
  merge:
    children:
      tool.jobs: {}
- id: dirbrowse.local
  merge:
    roots: [%q]
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
- id: sandbox.local
  merge:
    probeTimeout: 60000000000
    launchTimeout: 60000000000
- id: sharing
  merge:
    kinds:
      mcp:
        enabled: true
        endpoint: 127.0.0.1
- id: mcp.fleet
  merge:
    servers:
      %s:
        url: %q
        oauth:
          issuer: %q
          clientId: dsh
`

func (s *cpjState) startHost(server string) error {
	return s.tb.run(func() {
		s.iss = fakeoauth.New(s.tb, fakeoauth.Options{ClientID: "dsh", AccessTokens: []string{cpjAccess}})
		url := stubmcp.HTTPOAuth(s.tb, stubmcp.Options{}, s.iss.URL, s.iss.Valid).HTTP.URL
		// Short paths: the home holds a Unix socket.
		base, err := workspace.Resolve(s.tb.TempDir())
		s.must(err)
		s.home, s.work = filepath.Join(base, "h"), filepath.Join(base, "w")
		s.must(home.Ensure(home.New(s.home)))
		s.must(os.MkdirAll(s.work, 0o700))
		s.withSessions(s.seed)
		layer := filepath.Join(base, "operator.yml")
		s.must(os.WriteFile(layer, fmt.Appendf(nil, cpjLayer, base, server, url, s.iss.URL), 0o600))
		rec := s.replay(filepath.Join(base, "rec"),
			[]vocab.Message{s.workflowCall(), s.say("m2", vocab.TextBlock(cpjStarted)), s.say("m3", vocab.TextBlock(cpjEnded))},
			s.say("c1", vocab.TextBlock("api is fine")), s.say("c2", vocab.TextBlock("ui is fine")))
		s.in = weblane.Start(s.tb, weblane.Options{Home: s.home, Replay: rec, Layers: []string{layer}})
		// After a failed step too, Chrome ends before its profile is removed.
		s.tb.Cleanup(func() { s.in.Stop() })
	})
}

func (s *cpjState) signsIn() error {
	return s.tb.run(func() {
		s.must(s.in.Browser.Viewport(1440, 900))
		s.must(s.in.Browser.Navigate(s.in.SignIn))
	})
}

// mark puts a value on the page's window that a reload would lose.
func (s *cpjState) mark() {
	_, err := browser.Eval[bool](s.in.Browser, `window.cpjSamePage = true`)
	s.must(err)
}

// press clicks a button from the page: the live stream can redraw it between a
// pointer's aim and its press.
func (s *cpjState) press(id string) error {
	return s.tb.run(func() {
		s.must(func() error {
			ok, err := browser.Eval[bool](s.in.Browser, `(() => { const b = document.getElementById(`+strconv.Quote(id)+`); b?.click(); return !!b; })()`)
			if err == nil && !ok {
				err = fmt.Errorf("the page has no button %s", id)
			}
			return err
		}())
	})
}

func (s *cpjState) opensConnections() error {
	return s.tb.run(func() {
		s.must(s.in.Browser.Navigate(s.in.URL + settings.Href(settings.Connections)))
		s.waitFor("the live connections page", `document.getElementById('ui-state')?.dataset.state === 'live' && !!window.htmx && !!document.getElementById('account-tickets')`)
		s.mark()
	})
}

func (s *cpjState) goesTo(phase string) error {
	return s.tb.run(func() {
		s.waitFor("the account in phase "+phase+" on the same page", `window.cpjSamePage === true && document.getElementById('account-tickets').dataset.phase === `+strconv.Quote(phase)+
			` && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`)
	})
}

func (s *cpjState) startsLinking() error { return s.press("account-tickets-link") }
func (s *cpjState) unlinks() error       { return s.press("account-tickets-unlink") }

// authorizes clicks the answer's link, which opens the issuer's page in a tab
// of its own; the issuer sends that tab to the host's callback.
func (s *cpjState) authorizes() error {
	return s.tb.run(func() {
		s.waitFor("the authorization link", `document.getElementById('account-tickets-authorize').href.startsWith(`+strconv.Quote(s.iss.URL)+`)`)
		if n := s.iss.Counts().Exchanges; n != 0 {
			s.tb.Fatalf("the issuer gave out %d tokens before the owner authorized", n)
		}
		s.must(s.in.Browser.Click("#account-tickets-authorize"))
	})
}

func (s *cpjState) connects(server string) error {
	return s.tb.run(func() {
		s.waitFor("the server connected", `document.getElementById(`+strconv.Quote("mcp-"+server)+`).dataset.state === 'connected' && !document.getElementById('account-tickets-authorize')`)
		if !s.iss.Valid(cpjAccess) {
			s.tb.Fatal("the server is connected without the issuer's token")
		}
	})
}

func (s *cpjState) revoked() error {
	if n := s.iss.Counts().Revocations; n == 0 || s.iss.Valid(cpjAccess) {
		return fmt.Errorf("the issuer saw %d revocations; its token is valid: %v", n, s.iss.Valid(cpjAccess))
	}
	return nil
}

// opensRun has the owner's message answered by the workflow call, on the page
// the send lands on.
func (s *cpjState) opensRun() error {
	return s.tb.run(func() {
		// The authorization left its own tab in front; a hidden tab draws no composer.
		s.must(s.in.Browser.BringToFront())
		s.openSession()
		s.must(s.in.Browser.SendKeys("#composer-text", "Check both parts in the background."))
		s.mark()
		s.must(s.in.Browser.Click("#composer-send"))
		s.waitFor("the page the send lands on", `!window.cpjSamePage && `+woiComposer)
		s.mark()
		s.waitFor("the running node with both members ended", s.answered(cpjStarted)+` && `+cpjNode+`.dataset.state === 'running' && `+
			cpjNode+`.querySelectorAll('.wr-member[data-outcome="completed"]').length === 2`)
	})
}

// answered holds once the transcript shows text and each of its turns ended.
func (s *cpjState) answered(text string) string {
	return `document.querySelector('#transcript').textContent.includes(` + strconv.Quote(text) + `) && [...document.querySelectorAll('#transcript .t-turn')].every((n) => !!n.dataset.reason)`
}

// showsJob reads the id a person sees on the node, and the host's jobs.
func (s *cpjState) showsJob() error {
	return s.tb.run(func() {
		var err error
		s.job, err = browser.Eval[string](s.in.Browser, `(() => { const j = `+cpjNode+`.querySelector('.wr-job code'); return j.getBoundingClientRect().height > 0 ? j.textContent : ''; })()`)
		s.must(err)
		listed, err := browser.Eval[string](s.in.Browser, `fetch('/api/jobs', {credentials: 'same-origin'}).then((a) => a.json()).then((l) => JSON.stringify(l.map((j) => [j.id, j.kind, j.session, j.status].join(' '))))`)
		s.must(err)
		want, err := json.Marshal([]string{strings.Join([]string{s.job, "workflow", string(woiSession), string(jobs.StatusRunning)}, " ")})
		s.must(err)
		if s.job == "" || listed != string(want) {
			s.tb.Fatalf("the node shows job %q; the host runs %s", s.job, listed)
		}
	})
}

func (s *cpjState) membersOpen() error {
	return s.tb.run(func() {
		got, err := browser.Eval[string](s.in.Browser, `Promise.all([...`+cpjNode+`.querySelectorAll('.wr-member a[href^="/sessions/sub_"]')].map((a) => fetch(a.href, {credentials: 'same-origin', headers: {Accept: 'text/html'}}).then(async (r) => `+
			`[a.textContent, r.status, (await r.text()).includes(a.textContent + ' is fine')].join(' ')))).then((l) => l.join(', '))`)
		s.must(err)
		if want := "api 200 true, ui 200 true"; got != want {
			s.tb.Fatalf("the members' sessions (label, status, shows its answer): %q, want %q", got, want)
		}
	})
}

func (s *cpjState) stopsRun() error {
	return s.tb.run(func() { s.must(s.in.Browser.Click(`#transcript details.wr form.wr-stop button`)) })
}

func (s *cpjState) nodeEnds(state string) error {
	return s.tb.run(func() {
		s.waitFor("the ended run with no Stop left, on the same page", `window.cpjSamePage === true && `+cpjNode+`.dataset.state === `+strconv.Quote(state)+` && !`+cpjNode+`.querySelector('form.wr-stop')`)
		// The model answers the job's end; the host is not stopped under that turn.
		s.waitFor("the answer to the job's end", s.answered(cpjEnded))
	})
}

// storedRun reads the session from the home of the stopped host.
func (s *cpjState) storedRun() error {
	return s.tb.run(func() {
		s.withSessions(func(svc session.Service) error {
			ctx := context.Background()
			r, release, err := svc.OpenRead(ctx, woiSession)
			if err != nil {
				return err
			}
			defer release()
			evs, err := r.Read(ctx, 0, 0)
			if err != nil {
				return err
			}
			var got []string
			for _, ev := range evs {
				switch ev.Type() {
				case workflow.RunStartType.Name():
					p, err := workflow.RunStartType.As(ev)
					if err != nil {
						return err
					}
					got = append(got, fmt.Sprintf("run background=%v job=%s", p.Background, p.JobID))
				case jobs.SettledType.Name():
					p, err := jobs.SettledType.As(ev)
					if err != nil {
						return err
					}
					got = append(got, fmt.Sprintf("settled job=%s cause=%s", p.JobID, p.Cause))
				}
			}
			if want := []string{"run background=true job=" + s.job, "settled job=" + s.job + " cause=" + string(jobs.CauseKilled)}; !slices.Equal(got, want) {
				return fmt.Errorf("the session holds %q, want %q", got, want)
			}
			return nil
		})
	})
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures(ctx *godog.ScenarioContext) {
	s := &cpjState{woiState: woiState{tb: &pfoTB{TB: cpjOuterT}}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)

	ctx.Step(`^OAuth MCP servers "([^"]+)" and "([^"]+)" behind one issuer$`, s.servers)
	ctx.Step(`^the owner has linked "([^"]+)" and not "([^"]+)"$`, s.links)
	ctx.Step(`^a web provider "([^"]+)" without a credential$`, s.noCredential)
	ctx.Step(`^the connections page is server-rendered$`, s.renderPage)
	ctx.Step(`^the page equals its golden "([^"]+)"$`, s.pageGolden)
	ctx.Step(`^the account of "([^"]+)" is in phase "([^"]+)"$`, s.accountPhase)
	ctx.Step(`^the web provider "([^"]+)" gives the reason "([^"]+)"$`, s.providerReason)
	ctx.Step(`^the page holds none of the tokens the issuer gave out$`, s.noTokens)

	ctx.Step(`^the recorded session "([^"]+)" with a background workflow$`, s.recordedSession)
	ctx.Step(`^the run node is rendered$`, s.renderNode)
	ctx.Step(`^the node equals its golden "([^"]+)"$`, s.nodeGolden)
	ctx.Step(`^the node shows the id of the job the recording registered$`, s.nodeJob)
	ctx.Step(`^the node links each recorded member to that member's session$`, s.nodeMembers)
	ctx.Step(`^the node's Stop stops that job and not the turn$`, s.nodeStop)

	ctx.Step(`^a release build of dsh web with a stub OAuth MCP server "([^"]+)"$`, s.startHost)
	ctx.Step(`^the owner signed in with Chrome$`, s.signsIn)
	ctx.Step(`^the owner opens the connections page$`, s.opensConnections)
	ctx.Step(`^the account goes to phase "([^"]+)" without a reload$`, s.goesTo)
	ctx.Step(`^the owner starts linking the account$`, s.startsLinking)
	ctx.Step(`^the owner authorizes on the issuer's page$`, s.authorizes)
	ctx.Step(`^the server "([^"]+)" connects with the issuer's token$`, s.connects)
	ctx.Step(`^the owner unlinks the account$`, s.unlinks)
	ctx.Step(`^the issuer's token is revoked$`, s.revoked)
	ctx.Step(`^the owner opens a background run of two members$`, s.opensRun)
	ctx.Step(`^the run node shows the id of the one job the host runs$`, s.showsJob)
	ctx.Step(`^each member of the run links to a session page that opens$`, s.membersOpen)
	ctx.Step(`^the owner stops the run from its node$`, s.stopsRun)
	ctx.Step(`^the node ends as "([^"]+)" without a reload$`, s.nodeEnds)
	ctx.Step(`^the page raised no error and the host stopped cleanly$`, s.noTripwires)
	ctx.Step(`^the stored session holds the run and its killed job under the shown id$`, s.storedRun)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures(t *testing.T) {
	cpjOuterT = t
	var err error
	if woiKW, err = woiKeywords(cpjFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the connections page and run node scenarios failed")
	}
}
