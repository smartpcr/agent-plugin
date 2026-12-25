//go:build e2e

// Stage 8.3 (Webhook Runtime and GitHub Ingress). The prefix of this file's names
// is wgi. The scenario TB is the mapc suite's, the step trace the mcr one's.
package e2e

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/webhooksender"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
)

const (
	wgiFeature = "hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress.feature"
	wgiBundle  = "../../../internal/boot/profile/bundles/x.webhook.yml"
	// wgiHook and wgiSecretEnv are the bundle's path, and the launch variable its
	// secret://github/webhook is read from.
	wgiHook      = "/x/webhook/github"
	wgiSecretEnv = "GITHUB_WEBHOOK"
	wgiRoute     = "fake"
	wgiPrompt    = "Summarise the push."
	wgiMalformed = `{"ref": `
	wgiPush      = `{"ref":"refs/heads/main"}`
)

// wgiParse matches what a log line about reading a body as JSON says.
var wgiParse = regexp.MustCompile(`(?i)json|pars(e|ing)|unmarshal|unexpected (end|eof)|invalid character`)

// wgiSuite is set by the TestE2E entrypoint.
var wgiSuite struct {
	t  *testing.T
	kw map[string][]string
}

func wgiMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// wgiProbe is what the probe component hands the scenario of the running host.
type wgiProbe struct {
	ctx     *cordis.Context
	runtime webhook.Runtime
	ingress string // the dedicated listener's origin
	web     string // the web UI listener's origin
	db      kv.DB
}

type wgiState struct {
	tb     *mapcTB
	home   string
	folder string
	secret string
	host   wgiProbe
	log    *cordis.MemoryExporter
	stderr *testkit.Buffer
	model  *fakemodel.Transport
	client *http.Client
	send   webhooksender.Sender
	stop   func()

	replies []webhooksender.Reply
	// mark and wrote are the lengths of the log and of stderr at the first post.
	mark, wrote int
	codes       map[string]int
	record      webhook.Record
	session     string
}

// boot starts dsh web in this process: the shipped x.webhook.yml as it is, and above
// it the layer an operator writes to turn it on.
func (s *wgiState) boot(turns ...fakemodel.Turn) {
	tb := s.tb
	root := temphome.Short(tb)
	s.home, s.folder, s.secret = filepath.Join(root, "home"), tb.TempDir(), rand.Text()
	s.log, s.stderr = &cordis.MemoryExporter{}, &testkit.Buffer{}
	s.model = fakemodel.NewTransport(tb, turns...)
	s.client = &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tb.Cleanup(s.client.CloseIdleConnections)

	operator := filepath.Join(root, "operator.yml")
	temphome.Write(tb, operator, `- insert:
    - id: route
      name: x.route
    - id: permissions
      name: permission.presets
    - id: probe
      name: x.webhook-probe
- id: host.listen
  name: host.listen
  merge:
    port: 0
- id: host.launch
  name: host.launch
  merge:
    open: false
    print: false
- id: x.webhook
  disabled: false
- id: x.webhook:runtime
  name: x.webhook
  merge:
    listen:
      addr: 127.0.0.1:0
    rules:
      - id: on-push
        kind: github
        source: github
        events: [push]
        session:
          workspace: `+string(wgiMust(json.Marshal(s.folder)))+`
          prompt: `+wgiPrompt+`
          model:
            route: `+wgiRoute+`
            model: `+fakemodel.ModelName+`
`)

	found := make(chan wgiProbe, 1)
	cat := wgiMust(catalog.Build(append(builtin.Sets(), []catalog.Item{s.routeItem(), s.probeItem(found)})...))
	app := bootlaunch.NewApp()
	environ := slices.DeleteFunc(os.Environ(), func(e string) bool {
		return strings.HasPrefix(strings.ToUpper(e), wgiSecretEnv+"=")
	})
	opts := boot.Options{
		Request: bootlaunch.Request{Args: []string{"dsh", profile.Web}, Cwd: root, Home: s.home, Profile: profile.Web,
			Overlays: []string{wgiMust(filepath.Abs(wgiBundle)), operator}, Environ: append(environ, wgiSecretEnv+"="+s.secret)},
		Profile: mapcWeb(tb), Catalog: cat, App: app, Stderr: s.stderr, UserManager: mapcNoScope{}, SystemProxy: egress.NoSystemProxy,
	}
	done, ended := make(chan int, 1), false
	go func() { done <- boot.Process(context.Background(), opts) }()
	s.stop = func() {
		if ended {
			return
		}
		ended = true
		app.Stop(bootlaunch.Requested, output.OK)
		select {
		case status := <-done:
			if status != output.OK {
				tb.Errorf("web stopped with %d:\n%s", status, s.logged(0))
			}
		case <-time.After(60 * time.Second):
			tb.Fatalf("web did not return after the stop:\n%s", s.logged(0))
		}
	}
	tb.Cleanup(func() { s.stop() })

	timeout := time.After(60 * time.Second)
	for _, step := range []struct {
		what string
		wait func() bool
	}{
		{"ready", func() bool {
			select {
			case <-app.Ready():
				return true
			case status := <-done:
				done <- status
			case <-timeout:
			}
			return false
		}},
		{"the webhook runtime", func() bool {
			select {
			case s.host = <-found:
				return true
			case <-timeout:
			}
			return false
		}},
	} {
		if !step.wait() {
			tb.Fatalf("web has not reached %s:\n%s", step.what, s.logged(0))
		}
	}
	wgiMust(wgiMust(workspace.Open(context.Background(), s.host.db)).Add(context.Background(), s.folder))
	s.send = webhooksender.Sender{URL: s.host.ingress + wgiHook, Secret: s.secret, Client: s.client}
}

// routeItem is the scripted model's route on the host's llm runtime.
func (s *wgiState) routeItem() catalog.Item {
	return catalog.Item{Name: "x.route", Component: cordis.Define("x.route", func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = ctx.Effect("x.route", func() (cordis.Disposer, error) {
			reg, err := rt.Register("x.route", llm.Route{ID: wgiRoute, Models: []llm.Model{{Name: fakemodel.ModelName}},
				Adapter: fakemodel.NewAdapter(s.model)})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name()))}
}

// probeItem hands found the host's webhook services, and has the host log every
// level to s.log.
func (s *wgiState) probeItem(found chan<- wgiProbe) catalog.Item {
	return catalog.Item{Name: "x.webhook-probe", Component: cordis.Define("x.webhook-probe", func(ctx *cordis.Context, _ cordis.None) error {
		p := wgiProbe{ctx: ctx}
		var err error
		if p.runtime, err = webhook.Key.Get(ctx); err != nil {
			return err
		}
		ingress, err := webhook.IngressKey.Get(ctx)
		if err != nil {
			return err
		}
		web, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		if p.db, err = kv.DBKey.Get(ctx); err != nil {
			return err
		}
		p.ingress, p.web = ingress.Origin(), web.Origin()
		ctx.Loggers().SetLevel(cordis.LevelDebug)
		ctx.Loggers().AddExporter(s.log)
		select {
		case found <- p:
		default:
		}
		return nil
	}, cordis.WithInject(webhook.Key.Name(), webhook.IngressKey.Name(), listen.Key.Name(), kv.DBKey.Name()))}
}

// logged is the host's log from message n on, with all it wrote to stderr.
func (s *wgiState) logged(n int) string {
	var b strings.Builder
	for _, m := range s.log.Messages()[n:] {
		fmt.Fprintln(&b, m)
	}
	return b.String() + s.stderr.String()
}

// ephemeral checks that the dedicated listener is on loopback, on a port the
// system chose: neither the bundle's own nor the web UI's.
func (s *wgiState) ephemeral() {
	in, web := wgiMust(url.Parse(s.host.ingress)), wgiMust(url.Parse(s.host.web))
	if in.Hostname() != "127.0.0.1" || in.Port() == "" || in.Port() == "0" || in.Port() == "3081" || in.Port() == web.Port() {
		s.tb.Fatalf("the dedicated listener is at %s, the web UI at %s", s.host.ingress, s.host.web)
	}
}

func (s *wgiState) listener() {
	s.boot()
	s.ephemeral()
}

// ---- Wrong signature refused before parse ----

func (s *wgiState) postMalformed(how string) {
	signature, ok := map[string]webhooksender.Signature{"wrong": webhooksender.Wrong, "missing": webhooksender.Missing}[how]
	if !ok {
		s.tb.Fatalf("no signature is called %q", how)
	}
	if len(s.replies) == 0 {
		// A line of the lowest level shows that the log below would hold any.
		const canary = "wgi: the log is read"
		s.host.ctx.Logger().Debugf(canary)
		if !strings.Contains(s.logged(0), canary) {
			s.tb.Fatal("the host's debug log does not reach the test")
		}
		s.mark, s.wrote = len(s.log.Messages()), len(s.stderr.String())
	}
	s.replies = append(s.replies, wgiMust(s.send.Send(context.Background(),
		webhooksender.Delivery{ID: "d-" + how, Event: "push", Body: []byte(wgiMalformed), Signature: signature})))
}

func (s *wgiState) refusedUnparsed() {
	for i, r := range s.replies {
		if r.Status != http.StatusUnauthorized || wgiParse.MatchString(r.Body) {
			s.tb.Errorf("reply %d is %d %q, want 401 and nothing of the body", i+1, r.Status, r.Body)
		}
	}
	var lines []string
	for _, m := range s.log.Messages()[s.mark:] {
		lines = append(lines, fmt.Sprint(m))
	}
	lines = append(lines, strings.Split(s.stderr.String()[s.wrote:], "\n")...)
	for _, l := range lines {
		if wgiParse.MatchString(l) {
			s.tb.Errorf("a parse error is logged: %s", l)
		}
	}
}

func (s *wgiState) signedMalformed() {
	r := wgiMust(s.send.Send(context.Background(), webhooksender.Delivery{ID: "d-right", Event: "push", Body: []byte(wgiMalformed)}))
	if r.Status != http.StatusBadRequest {
		s.tb.Errorf("the signed malformed body is answered %d %q, want 400", r.Status, r.Body)
	}
}

func (s *wgiState) nothingKept() {
	if sessions, rows := s.stored(); len(sessions) != 0 || len(rows) != 0 {
		s.tb.Errorf("the home holds sessions %+v and deliveries %+v, want none", sessions, rows)
	}
}

// stored stops the host and reads the home's database: every session, and every row
// of webhook.deliveries by its key.
func (s *wgiState) stored() ([]store.Summary, map[string]string) {
	s.stop()
	ctx := context.Background()
	st := wgiMust(sqlite.OpenHome(ctx, home.New(s.home)))
	defer func() { _ = st.Close(ctx) }()
	sessions := wgiMust(st.List(ctx, store.Query{Limit: store.MaxPage})).Summaries
	rows := map[string]string{}
	wgiMust(0, st.ReadTx(ctx, func(tx *sql.Tx) error {
		rs, err := tx.QueryContext(ctx, `SELECT key, value FROM kv WHERE namespace = ?`, webhook.Namespace)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var k, v string
			if err := rs.Scan(&k, &v); err != nil {
				return err
			}
			rows[k] = v
		}
		return rs.Err()
	}))
	return sessions, rows
}

// ---- Duplicate delivery starts one session ----

func (s *wgiState) sendTwice() {
	first, second, err := s.send.SendTwice(context.Background(), webhooksender.Delivery{ID: "d-1", Event: "push", Body: []byte(wgiPush)})
	wgiMust(0, err)
	s.replies = []webhooksender.Reply{first, second}
}

func (s *wgiState) acceptedAskedOnce() {
	for i, r := range s.replies {
		if r.Status != http.StatusAccepted {
			s.tb.Errorf("delivery %d is answered %d %q, want 202", i+1, r.Status, r.Body)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.model.WaitRequests(ctx, 1); err != nil {
		s.tb.Fatalf("no session asked the model: %v; %+v:\n%s", err, wgiMust(s.host.runtime.Records(webhook.Page{})), s.logged(0))
	}
	mapcWaitFor(s.tb, "the delivery to settle", s.stderr, func() bool {
		recs := wgiMust(s.host.runtime.Records(webhook.Page{}))
		return !slices.ContainsFunc(recs, func(r webhook.Record) bool { return r.State == webhook.Received })
	})
	if asked := s.model.Requests(); len(asked) != 1 {
		s.tb.Errorf("the model was asked %d times, want once", len(asked))
	}
}

func (s *wgiState) oneSessionOneRow() {
	sessions, rows := s.stored()
	if len(sessions) != 1 || len(rows) != 1 {
		s.tb.Fatalf("the home holds %d sessions and %d deliveries, want one of each: %+v, %v", len(sessions), len(rows), sessions, rows)
	}
	s.session = sessions[0].Header.ID
	raw, ok := rows["github/d-1"]
	if !ok {
		s.tb.Fatalf("the row is not the delivery's: %v", rows)
	}
	wgiMust(0, json.Unmarshal([]byte(raw), &s.record))
}

func (s *wgiState) rowNamesSession() {
	if r := s.record; r.State != webhook.Admitted || string(r.Session()) != s.session || r.Duplicates != 1 {
		s.tb.Errorf("the row is %+v, want admitted with session %s and one duplicate", r, s.session)
	}
}

// ---- Listener serves nothing else ----

func (s *wgiState) get(url string) int {
	res := wgiMust(s.client.Get(url))
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

func (s *wgiState) getOthers() {
	s.codes = map[string]int{}
	for _, path := range []string{"/", "/api/sessions"} {
		s.codes[path] = s.get(s.host.ingress + path)
	}
}

func (s *wgiState) bothNotFound() {
	for path, code := range s.codes {
		if code != http.StatusNotFound {
			s.tb.Errorf("GET %s on the dedicated listener: %d, want 404", path, code)
		}
	}
	if len(s.codes) != 2 {
		s.tb.Errorf("%d paths were requested, want 2", len(s.codes))
	}
}

func (s *wgiState) webServes() {
	if code := s.get(s.host.web + "/"); code == http.StatusNotFound {
		s.tb.Errorf("GET / on the web UI's own listener: %d, so the 404 above proves nothing", code)
	}
}

// deliveryServed posts an event no rule matches, so the scenario starts no session.
func (s *wgiState) deliveryServed() {
	r := wgiMust(s.send.Send(context.Background(), webhooksender.Delivery{ID: "d-ping", Event: "ping", Body: []byte(`{"zen":"ok"}`)}))
	if r.Status != http.StatusAccepted {
		s.tb.Errorf("the signed ping is answered %d %q, want 202", r.Status, r.Body)
	}
}

// ---- godog ----

func InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress(ctx *godog.ScenarioContext) {
	s := &wgiState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if wgiSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = wgiState{tb: &mapcTB{TB: wgiSuite.t}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Printf("  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
		return c, err
	})
	(&mcrTrace{}).register(ctx, wgiSuite.kw)

	// run is a step's body: a failure it records, or an error wgiMust meets, is
	// the step's error.
	run := func(f func()) (err error) {
		defer func() {
			if r := recover(); r != nil {
				e, ok := r.(error)
				if !ok {
					panic(r)
				}
				err = errors.Join(e, s.tb.take())
			}
		}()
		return s.tb.run(f)
	}
	step := func(text string, f func()) {
		ctx.Step("^"+regexp.QuoteMeta(text)+"$", func() error { return run(f) })
	}

	step("the GitHub listener on loopback", s.listener)
	ctx.Step(`^webhooksender posts a malformed JSON body with a "([^"]*)" signature$`, func(how string) error {
		return run(func() { s.postMalformed(how) })
	})
	step("each reply is 401 and no parse error is logged", s.refusedUnparsed)
	step("the same body with the right signature is parsed and refused 400", s.signedMalformed)
	step("the temp home holds no session and no delivery", s.nothingKept)

	step("a rule matching push", func() { s.boot(fakemodel.Reply("Read it.")) })
	step("the same delivery id is sent twice", s.sendTwice)
	step("both deliveries are answered 202 and the model is asked once", s.acceptedAskedOnce)
	step("exactly one session exists in the temp home and webhook.deliveries holds one row", s.oneSessionOneRow)
	step("that row names the session and counts one duplicate", s.rowNamesSession)

	step("the dedicated listener on an ephemeral port", s.listener)
	step("GET / and GET /api/sessions are requested on its port", s.getOthers)
	step("both return 404", s.bothNotFound)
	step("the web host's own listener does not answer GET / with 404", s.webServes)
	step("the dedicated listener answers a signed delivery on its one path with 202", s.deliveryServed)
}

func TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress(t *testing.T) {
	kw, err := mcrKeywords(wgiFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	wgiSuite.t, wgiSuite.kw = t, kw
	t.Cleanup(func() { wgiSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress",
		ScenarioInitializer: InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{wgiFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the webhook runtime and GitHub ingress scenarios failed")
	}
}
