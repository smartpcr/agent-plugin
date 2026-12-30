//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	hostsessions "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/gitlab"
	forgeui "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Stage 7.4 (P-259): the e2e suite of the forge status panel. Every name here has the
// prefix fsp. The panel's own tests keep their host in a test package that no other can
// import, so fspHost composes one like it: the real panel, bindings, registry, store and
// route pipeline.

const (
	fspFeature = "worktrees_and_code_host_status_forge_status_panel.feature"
	fspOrigin  = "http://dsh.test"
	fspA       = "https://github.com/o/r/pull/7"
	fspB       = "https://gitlab.com/g/p/-/merge_requests/4"
	fspLane    = "TestLaneForgePanelUpdatesWithoutReload"

	// fspGoTest bounds one go test run, its build included.
	fspGoTest = 8 * time.Minute

	fspRoute vocab.RouteID = "r/a"
)

var fspSuite struct {
	t  *testing.T
	kw map[string][]string
}

type fspState struct {
	wteState
	stub     *stubforge.Stub
	reader   *fspReader
	app      *fspHost
	golden   string
	drawn    string
	worktree string // the recorded worktree's folder
	run      int    // the exit code of the last go test run
	test     string
	out      string
	lanes    map[string]map[string][]string

	root     string // the session with an agent
	requests *model.Transport
	agents   agent.Registry
}

// ---- the panel's host ----

type fspPeer struct{ p access.Principal }

func (p fspPeer) ID() string                  { return p.p.ID }
func (p fspPeer) Principal() access.Principal { return p.p }
func (fspPeer) Context() context.Context      { return wteBg }
func (p fspPeer) FormToken() string           { return "form-" + p.p.ID }

type fspResolver struct{}

func (fspResolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// fspGuest is a peer who holds every action of the panel's own controls on every session:
// the host's access rules let it through, so only the panel can refuse it.
var fspGuest = access.Principal{Kind: "peer", ID: "guest"}

func (h *fspHost) policy(p access.Principal) []access.Binding {
	if p != fspGuest {
		return nil
	}
	role := access.Role{Name: "guest", ResourceKind: access.ResourceSession, Actions: []string{
		"forge.refresh", "forge.bindings.add", "forge.bindings.remove", "forge.ask-create"}}
	return []access.Binding{{Role: role, Resource: access.Resource{Kind: access.ResourceSession, ID: h.asked}}}
}

// fspAwake is an activator to which every session is live.
type fspAwake struct{}

func (fspAwake) Defers(*web.Request) bool             { return false }
func (fspAwake) Live(context.Context, string) bool    { return true }
func (fspAwake) Resume(context.Context, string) error { return nil }

// fspReader is the GitHub provider with its reads counted and answered here.
type fspReader struct {
	forge.Provider
	reads atomic.Int32
}

func (r *fspReader) Readiness(context.Context, string) forge.Readiness {
	return forge.Readiness{State: forge.Ready}
}

func (r *fspReader) Fetch(_ context.Context, refs []forge.Ref) map[forge.RefKey]forge.Result {
	r.reads.Add(1)
	threads, out := 2, map[forge.RefKey]forge.Result{}
	for _, ref := range refs {
		out[ref.Key()] = forge.Result{Snapshot: forge.Snapshot{Title: "Fix <the> parser", State: forge.StateOpen, Checks: forge.ChecksPending,
			Review: forge.ReviewApproved, Mergeability: forge.MergeClean, Additions: 12, Deletions: 3, UnresolvedThreads: &threads, LinkedIssues: []string{"#3"}}}
	}
	return out
}

// fspTrees is a worktree service that folds the session's recorded events, as the real
// one does, and knows no operation and no Git.
type fspTrees struct {
	worktree.Service
	app  *fspHost
	fold views.Handle[worktree.State]
}

func (w fspTrees) Of(ctx context.Context, id session.ID) (worktree.State, error) {
	s, done, err := w.app.sessions.OpenRead(ctx, id)
	if err != nil {
		return worktree.State{}, err
	}
	defer done()
	snap, err := w.app.views.Read(ctx, s, worktree.FoldKey)
	if err != nil {
		return worktree.State{}, err
	}
	return w.fold.Get(snap)
}
func (fspTrees) Pending(context.Context, session.ID) ([]worktree.Op, error) { return nil, nil }
func (fspTrees) Removed(context.Context, session.ID) ([]worktree.Op, error) { return nil, nil }
func (fspTrees) Missing(context.Context, session.ID) (string, error)        { return "", nil }
func (fspTrees) Inspect(context.Context, session.ID, worktree.ReadLimits) (worktree.Checkout, error) {
	return worktree.Checkout{}, errors.New("no repository")
}
func (fspTrees) Bases(context.Context, session.ID, string, int, worktree.ReadLimits) ([]string, error) {
	return nil, nil
}

type fspHost struct {
	s        *fspState
	root     *cordis.Context
	sh       shell.Shell
	routes   *web.Routes
	views    *views.Registry
	sessions session.Service
	forge    forge.Service
	bind     *bind.Service
	who      access.Principal
	asked    string // the session of the request being sent
}

// mount composes the panel over a new store on disk. talk, when set, gives the
// conversation service, which the panel can do without.
func (s *fspState) mount(trees bool, talk func(*fspHost) conversation.Commands, providers ...forge.Provider) *fspHost {
	db := hrdMust(sqlite.Open(wteBg, filepath.Join(s.tb.TempDir(), "dsh.db")))
	s.tb.Cleanup(func() { s.must(db.Close(wteBg)) })
	root, reg := testkit.Tree(s.tb), views.New()
	h := &fspHost{s: s, root: root, sh: shell.New(), views: reg, who: access.OwnerPrincipal(), sessions: session.NewService(root, db, session.Config{Folder: reg})}
	rules := access.NewService(nil)
	s.must(rules.RegisterPolicy(nil, fspGuest.Kind, access.PolicyFunc(h.policy)))
	h.routes = web.New(web.Config{}, web.Options{Origin: func() string { return fspOrigin }, Resolver: fspResolver{}, Access: rules,
		Peer: func(*http.Request) (listen.Peer, bool) { return fspPeer{h.who}, true }})
	h.routes.SetActivator(fspAwake{})
	provided := func(_ any, err error) { s.must(err) }
	provided(kv.DBKey.Provide(root, kv.DB(db)))
	provided(views.Key.Provide(root, reg))
	provided(session.Key.Provide(root, h.sessions))
	provided(session.StoreKey.Provide(root, db))
	provided(shell.Key.Provide(root, h.sh))
	provided(web.Key.Provide(root, h.routes))
	provided(stream.Key.Provide(root, stream.New()))
	if trees {
		provided(worktree.Key.Provide(root, worktree.Service(fspTrees{app: h, fold: hrdMust(views.Ensure(reg, worktree.FoldView()))})))
	}
	for _, name := range []string{sessionpanel.RegionSection, sessionpanel.RegionEnvironment, shell.RegionMain, nav.RegionMark} {
		s.must(h.sh.Declare(root, shell.Region{Name: name, Kind: shell.List}))
	}
	if talk != nil {
		provided(conversation.Key.Provide(root, talk(h)))
	}
	h.use(forge.Component, forge.Config{})
	h.use(bind.Component, bind.Config{})
	h.forge, h.bind = hrdMust(forge.Key.Get(root)), hrdMust(bind.Key.Get(root))
	for _, p := range providers {
		s.must(h.forge.Register(root, p))
	}
	// An hour: a slow machine ends no throttle period between two presses. The plan's own
	// test has the shipped 10 s, in virtual time.
	h.use(forgeui.Component, forgeui.Config{RefreshThrottle: time.Hour})
	return h
}

func (h *fspHost) use(c *cordis.Component, cfg any) { h.s.must(hrdMust(h.root.Use(c, cfg)).Wait()) }

func (h *fspHost) session(id, creator string) session.Handle {
	head := session.Header{ID: id, Creator: creator}
	if creator != "" {
		head.Origin = "subagent"
	}
	sh := hrdMust(h.sessions.Create(wteBg, nil, session.CreateOptions{Header: head}))
	h.s.tb.Cleanup(func() { _ = sh.Close(wteBg) })
	return sh
}

func (h *fspHost) events(id string) []event.Event {
	r, done, err := h.sessions.OpenRead(wteBg, session.ID(id))
	h.s.must(err)
	defer done()
	return hrdMust(r.Read(wteBg, 0, 0))
}

func (h *fspHost) draw(region, id string) string {
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: h.who.Kind, ID: h.who.ID}, FormToken: fspPeer{h.who}.FormToken()}
	return h.sh.RenderRegion(wteBg, rq, region, shell.Scope{Session: id}, ui.SafeHTML{}).String()
}

// send makes a request as caller, one of the feature's four.
func (h *fspHost) send(caller, method, path string, form url.Values) *httptest.ResponseRecorder {
	fields := url.Values{}
	for k, v := range form {
		fields[k] = v
	}
	h.who = access.OwnerPrincipal()
	defer func() { h.who = access.OwnerPrincipal() }()
	switch caller {
	case "the owner":
		fields.Set("_token", fspPeer{h.who}.FormToken())
	case "not the owner":
		h.who = access.Principal{Kind: "peer", ID: "p2"}
		fields.Set("_token", fspPeer{h.who}.FormToken())
	case "a peer with a grant":
		h.who, h.asked = fspGuest, strings.Split(path, "/")[2]
		fields.Set("_token", fspPeer{h.who}.FormToken())
	case "no form token":
	default:
		h.s.tb.Fatalf("the feature names the caller %q", caller)
	}
	req := httptest.NewRequest(method, fspOrigin+path, strings.NewReader(fields.Encode()))
	if method == http.MethodGet {
		req = httptest.NewRequest(method, fspOrigin+path, nil)
	} else {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", fspOrigin)
	}
	req.Header.Set("Accept", "application/json") // the machine reason is in the JSON answer
	rec := httptest.NewRecorder()
	h.routes.ServeHTTP(rec, req)
	return rec
}

// answers sends a table row's request and checks its answer.
func (h *fspHost) answers(row map[string]string, method, path string, form url.Values) {
	rec := h.send(row["caller"], method, path, form)
	if !slices.Contains(strings.Split(row["answer"], " or "), strconv.Itoa(rec.Code)) || !strings.Contains(rec.Body.String(), row["reason"]) {
		h.s.tb.Errorf("%v answered %d: %s", row, rec.Code, rec.Body)
	}
}

func fspRows(tab *godog.Table) []map[string]string {
	var rows []map[string]string
	for _, r := range tab.Rows[1:] {
		m := map[string]string{}
		for i, c := range r.Cells {
			m[tab.Rows[0].Cells[i].Value] = c.Value
		}
		rows = append(rows, m)
	}
	return rows
}

// ---- the providers ----

func (s *fspState) fake() *fspReader {
	s.reader = &fspReader{Provider: hrdMust(github.New(cli.Config{}, egress.New(egress.Config{}), nil))}
	return s.reader
}

// stubs are the two real providers over stubforge's gh and glab, first on PATH.
func (s *fspState) stubs() []forge.Provider {
	s.stub = stubforge.Install(s.tb)
	s.stub.Script(stubforge.GH, stubforge.Reply{Verb: "auth status"}, stubforge.Reply{Verb: "pr view", Stdout: frpOpen})
	old := os.Getenv("PATH")
	s.must(os.Setenv("PATH", s.stub.Dir+string(os.PathListSeparator)+old))
	s.tb.Cleanup(func() { s.must(os.Setenv("PATH", old)) })
	eg := egress.New(egress.Config{})
	return []forge.Provider{hrdMust(github.New(cli.Config{}, eg, nil)), hrdMust(gitlab.New(cli.Config{}, eg, nil))}
}

func (s *fspState) readsOnly() {
	for _, c := range s.stub.Calls() {
		if verb := strings.Join(c.Args[:min(2, len(c.Args))], " "); c.Refused || !slices.Contains(archtest.CodeHostReads[c.Program], verb) {
			s.tb.Errorf("the panel ran %s %q", c.Program, c.Args)
		}
	}
	s.tb.Logf("the stubs were run %d times", len(s.stub.Calls()))
}

// pressed presses refresh and waits for a read of A and of B.
func (s *fspState) pressed() {
	if rec := s.app.send("the owner", "POST", "/sessions/s1/forge/refresh", nil); rec.Code != http.StatusSeeOther {
		s.tb.Fatalf("the press answered %d: %s", rec.Code, rec.Body)
	}
	procwait.Until(wteBg, s.tb, func() bool {
		seen := map[string]bool{}
		for _, c := range s.stub.Calls() {
			seen[c.Program+" "+strings.Join(c.Args[:min(2, len(c.Args))], " ")] = true
		}
		return seen["gh pr view"] && seen["glab mr view"]
	})
	s.settled()
}

// settled waits until no goroutine that the panel started is left. A press starts its
// reads before it answers, so what has not begun by then never will.
func (s *fspState) settled() {
	procwait.Until(wteBg, s.tb, func() bool {
		buf := make([]byte, 1<<20)
		for n := runtime.Stack(buf, true); n == len(buf); n = runtime.Stack(buf, true) {
			buf = make([]byte, 2*len(buf))
		}
		return !strings.Contains(string(buf), "created by github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/ui.")
	})
}

// ---- go test ----

func (s *fspState) goTest(tags, test, pkg string) {
	args := []string{"test", "-count=1", "-v", "-run", "^" + test + "$", pkg}
	if tags != "" {
		args = slices.Insert(args, 1, "-tags", tags)
	}
	s.tb.Logf("$ go %s", strings.Join(args, " "))
	at := time.Now()
	code, so, se, err := ldrExec(fspGoTest, fspModule, ldrGoEnv(), "go", args...)
	s.must(err)
	s.run, s.test, s.out = code, test, so+se
	s.tb.Logf("exit %d after %.0fs", code, time.Since(at).Seconds())
}

// inChrome runs the lane test. Chrome's own start is bounded at 10s, which a loaded
// machine can pass; such a run never reached the panel, so, as P-89 has it for the lane,
// it is made again, at most three times in all, and each is printed. Any other failure is
// the result.
func (s *fspState) inChrome() {
	for run := 1; run <= 3; run++ {
		s.goTest("scenario", fspLane, "./internal/testkit/web")
		if s.run == 0 || !fspNoChrome(s.out) {
			return
		}
		s.tb.Logf("attempt %d of 3: Chrome did not start within its 10s", run)
	}
}

var fspTestLine = regexp.MustCompile(`(?m)^\s*\w+_test\.go:\d+: (.*)$`)

// fspNoChrome: the run's only failure is that Chrome did not start in time.
func fspNoChrome(out string) bool {
	n := 0
	for _, m := range fspTestLine.FindAllStringSubmatch(out, -1) {
		switch {
		case strings.HasPrefix(m[1], "web: browser/start-timeout: "):
			n++
		case !strings.HasPrefix(m[1], "lane dsh: "):
			return false
		}
	}
	return n == 1 && !strings.Contains(out, "panic:")
}

func (s *fspState) testPassed() { s.must(fspPassed(s.run, s.test, s.out)) }

// fspPassed: the run exits 0 and shows the named test passed. go test exits 0 for a test
// that was skipped, and for a name that matches none.
func fspPassed(code int, test, out string) error {
	if code != 0 || strings.Count(out, "--- PASS: "+test+" (") != 1 || strings.Contains(out, "--- SKIP") {
		return fmt.Errorf("%s: exit %d, want 0 and one PASS line:\n%s", test, code, fsdTail(out, 60))
	}
	return nil
}

// fspModule is src/harness, from this package's folder.
var fspModule = filepath.Join("..", "..", "..")

func (s *fspState) read(name string) string {
	return string(hrdMust(os.ReadFile(filepath.Join(fspModule, filepath.FromSlash(name)))))
}

// ---- panel render ----

func (s *fspState) recorded() {
	s.app = s.mount(true, func(*fspHost) conversation.Commands { return struct{ conversation.Commands }{} }, s.fake())
	h := s.app.session("s1", "")
	s.must(s.app.bind.Track(wteBg, "s1", fspA))
	s.worktree = filepath.Join(s.tb.TempDir(), "wt")
	hrdMust(h.Append(wteBg, hrdMust(worktree.EnteredType.Draft(worktree.Payload{Session: h.ID(), Path: s.worktree, Branch: "dsh-fix", Base: "abc", Repository: filepath.Dir(s.worktree)}))))
	s.must(h.Close(wteBg)) // the panel then reads the record in the store
	ref, ok := s.app.forge.Resolve(fspA)
	if !ok {
		s.tb.Fatal("A is not resolved")
	}
	s.must(s.app.forge.Refresh(wteBg, ref))
}

func (s *fspState) render() {
	got := s.app.draw(sessionpanel.RegionSection, "s1") + s.app.draw(sessionpanel.RegionEnvironment, "s1")
	got = strings.ReplaceAll(got, s.worktree, "/repo/wt")
	got = regexp.MustCompile(`(name="requestId" value=")[0-9a-f]{32}"`).ReplaceAllString(got, `${1}REQUEST"`)
	got = regexp.MustCompile(`<time datetime="[^"]+">As of [^<]+</time>`).ReplaceAllString(got, `<time datetime="STAMP">As of MINUTE</time>`)
	s.drawn = strings.ReplaceAll(got, "><", ">\n<") + "\n"
}

func (s *fspState) equalsGolden(name string) {
	if want := s.read(name); s.drawn != want {
		s.tb.Errorf("the panel differs from %s:\n%s", name, golden.Diff(want, s.drawn))
	}
}

func (s *fspState) notDrawn() {
	s.app.who = access.Principal{Kind: "peer", ID: "p2"}
	for _, region := range []string{sessionpanel.RegionSection, sessionpanel.RegionEnvironment} {
		if got := s.app.draw(region, "s1"); got != "" {
			s.tb.Errorf("a caller who is not the owner is drawn %s", got)
		}
	}
}

// ---- the routes ----

func (s *fspState) boundToBoth() {
	s.app = s.mount(true, nil, s.stubs()...)
	s.app.session("s1", "")
	for _, u := range []string{fspA, fspB} {
		s.must(s.app.bind.Track(wteBg, "s1", u))
	}
}

func (s *fspState) controlsAre(want []string) {
	writes := slices.DeleteFunc(mcrLines(s.golden), func(l string) bool { return strings.HasPrefix(l, "GET ") })
	var rule5 []string
	for _, c := range archtest.PanelControls {
		rule5 = append(rule5, c.Method+" "+c.Path)
	}
	slices.Sort(want)
	for what, got := range map[string][]string{"the golden": writes, "rule 5": rule5} {
		if slices.Sort(got); !slices.Equal(got, want) {
			s.tb.Errorf("%s has the controls\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func (s *fspState) holdsLine(line, prefix string) {
	if !slices.Contains(mcrLines(s.golden), line) || strings.Contains(s.golden, " "+prefix) {
		s.tb.Errorf("the golden is\n%s", s.golden)
	}
}

func (s *fspState) registersGolden() {
	var got []string
	for _, r := range s.app.routes.List() {
		got = append(got, r.Method+" "+r.Pattern)
	}
	slices.Sort(got)
	if d := strings.Join(got, "\n") + "\n"; d != s.golden {
		s.tb.Errorf("the panel's routes differ from the golden:\n%s", golden.Diff(s.golden, d))
	}
}

func (s *fspState) requestEach() {
	for _, l := range mcrLines(s.golden) {
		if pattern, get := strings.CutPrefix(l, "GET "); get {
			if rec := s.app.send("the owner", "GET", strings.ReplaceAll(pattern, "{sid}", "s1"), nil); rec.Code != http.StatusOK {
				s.tb.Errorf("%s answered %d: %s", l, rec.Code, rec.Body)
			}
		}
	}
	s.pressed()
}

// ---- refresh and the binding controls ----

func (s *fspState) countedReads() {
	s.app = s.mount(false, nil, s.fake())
	s.app.session("s1", "")
	s.must(s.app.bind.Track(wteBg, "s1", fspA))
}

func (s *fspState) refreshes(path string, tab *godog.Table) {
	s.settled()
	before := s.reader.reads.Load()
	for _, row := range fspRows(tab) {
		s.app.answers(row, row["method"], path, nil)
		s.settled()
		if n := s.reader.reads.Load() - before; strconv.Itoa(int(n)) != row["reads"] {
			s.tb.Errorf("after %v the provider was read %d times", row, n)
		}
	}
}

func (s *fspState) subagentBoundB() {
	s.app = s.mount(false, nil, s.stubs()...)
	s.app.session("s1", "")
	s.app.session("s2", "s1")
	s.must(s.app.bind.Track(wteBg, "s2", fspB))
}

func (s *fspState) listsA() {
	s.app = s.mount(false, nil)
	h := s.app.session("s1", "")
	hrdMust(h.Append(wteBg, hrdMust(bind.Type.Draft(bind.Payload{Action: bind.Referenced, URL: fspA, CallID: "c-1"}))))
}

func (s *fspState) bindings(path string, tab *godog.Table) {
	start := len(s.app.events("s1"))
	for _, row := range fspRows(tab) {
		address := row["address"]
		if rest, ok := strings.CutPrefix(address, "A"); ok {
			address = fspA + rest
		} else if address == "B" {
			address = fspB
		}
		s.app.answers(row, row["method"], path, url.Values{"url": {address}})
		var log []string
		for _, ev := range s.app.events("s1")[start:] {
			if ev.Type() != bind.Type.Name() {
				s.tb.Errorf("%v appended a %s event", row, ev.Type())
			} else if p := hrdMust(bind.Type.As(ev)); p.URL != fspA {
				s.tb.Errorf("%v logged %s of %s", row, p.Action, p.URL)
			} else {
				log = append(log, string(p.Action))
			}
		}
		if got := strings.Join(log, " "); got != row["log"] {
			s.tb.Errorf("after %v the log gained %q", row, got)
		}
		if got := fspDrawn(s.app.draw(sessionpanel.RegionSection, "s1")); got != row["drawn"] {
			s.tb.Errorf("after %v A is drawn as %q", row, got)
		}
	}
}

// fspDrawn is what a panel shows for A: its card, the undo of its removal, both or none.
func fspDrawn(html string) string {
	card := strings.Contains(html, `<a class="fg-link" href="`+fspA+`"`)
	undo := regexp.MustCompile(`<form class="fg-undo".*name="url" value="` + regexp.QuoteMeta(fspA) + `"`).MatchString(html)
	return map[[2]bool]string{{true, false}: "card", {false, true}: "undo", {true, true}: "both", {false, false}: "none"}[[2]bool{card, undo}]
}

func (s *fspState) onlyAHasRemove() {
	html := s.app.draw(sessionpanel.RegionSection, "s1")
	remove := regexp.MustCompile(`hx-delete="[^"]*url=([^"&]*)"`).FindAllStringSubmatch(html, -1)
	if !strings.Contains(html, `<a class="fg-link" href="`+fspB+`"`) || strings.Count(html, "fg-remove") != 1 || len(remove) != 1 || hrdMust(url.QueryUnescape(remove[0][1])) != fspA {
		s.tb.Errorf("the panel is\n%s", html)
	}
}

// ---- ask-create ----

type fspPrompt struct{}

func (fspPrompt) Assemble(context.Context, prompt.Input) (prompt.Assembly, error) {
	fp, err := vocab.Digest([]vocab.ToolSchema(nil))
	return prompt.Assembly{Fingerprint: fp, Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "fsp", Text: "You are the test agent."}}}, err
}

func (fspPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

func (s *fspState) conversation() {
	s.requests = model.NewTransport(s.tb, model.Reply("done"))
	var cmds conversation.Commands
	s.app = s.mount(false, func(h *fspHost) conversation.Commands {
		h.use(scope.Component, cordis.None{})
		h.use(core.Component, cordis.None{})
		rt, scopes := llm.New(), hrdMust(scope.TableKey.Get(h.root))
		model.Register(s.tb, rt, fspRoute, s.requests)
		s.agents = agent.NewRegistry(h.root)
		hrdMust(agent.Agents.Provide(h.root, s.agents))
		hrdMust(s.agents.SetFactory(h.root, hrdMust(driver.NewFactory(driver.FactoryOptions{Context: h.root, Sessions: h.sessions,
			Scopes: scopes, Models: rt, Tools: hrdMust(tools.Key.Get(h.root)), Prompt: fspPrompt{}}))))
		cat := hrdMust(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
		presets := hrdMust(agentpreset.New(h.root, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "test"}))
		s.must(presets.Load(agentpreset.Config{Default: "p"}, []agentpreset.Declaration{{ID: "p"}}))
		cmds = hrdMust(conversation.New(conversation.Options{Owner: h.root, Agents: s.agents, Sessions: h.sessions, Store: hrdMust(session.StoreKey.Get(h.root)),
			Presets: presets, Views: h.views, Config: conversation.Config{Route: fspRoute, Models: []string{model.ModelName}}}))
		return cmds
	}, s.stubs()...)
	s.app.routes.SetActivator(hostsessions.Activator(hostsessions.Deps{
		Commands: func() (conversation.Commands, bool) { return cmds, true },
		Agents:   func() (agent.Registry, bool) { return s.agents, true },
	}))
	s.root = string(hrdMust(cmds.Create(wteBg, conversation.CreateRequest{Workspace: s.tb.TempDir(), Preset: "p",
		Model: agent.ModelSelection{Route: fspRoute, Model: model.ModelName}})).Session)
	s.app.session("sub", s.root)
}

// queued is id's queued messages, "<list> <text>", and the number of its user messages.
func (s *fspState) queued(id string) (list []string, users int) {
	for _, ev := range s.app.events(id) {
		if store.IsPrompt(ev.Type(), ev.Op().Kind) {
			users++
		}
		if ev.Type() == agent.SplicedType.Name() {
			sp := hrdMust(agent.SplicedType.As(ev))
			for _, m := range sp.Inserted {
				list = append(list, string(sp.List)+" "+m.Text)
			}
		}
	}
	return list, users
}

func (s *fspState) askRefused(tab *godog.Table) {
	for _, row := range fspRows(tab) {
		form := url.Values{}
		for _, k := range []string{"requestId", "text"} {
			if row[k] != "" {
				form.Set(k, row[k])
			}
		}
		id := map[string]string{"root": s.root, "subagent": "sub"}[row["session"]]
		s.app.answers(row, "POST", "/sessions/"+id+"/forge/ask-create", form)
		if q, n := s.queued(id); len(q)+n != 0 {
			s.tb.Errorf("%v queued %q, with %d user messages", row, q, n)
		}
	}
	if got := s.app.draw(sessionpanel.RegionEnvironment, "sub"); got != "" {
		s.tb.Errorf("the subagent's page offers the control: %s", got)
	}
}

func (s *fspState) askTwice() {
	path := "/sessions/" + s.root + "/forge/ask-create"
	row := s.app.draw(sessionpanel.RegionEnvironment, s.root)
	id := regexp.MustCompile(`action="` + path + `".*name="requestId" value="([0-9a-f]{32})"`).FindStringSubmatch(row)
	if id == nil {
		s.tb.Fatalf("the page has no form to ask with:\n%s", row)
	}
	for range 2 {
		if rec := s.app.send("the owner", "POST", path, url.Values{"requestId": {id[1]}}); rec.Code != http.StatusSeeOther {
			s.tb.Fatalf("the request answered %d: %s", rec.Code, rec.Body)
		}
	}
	ctx, cancel := context.WithTimeout(wteBg, wteWait)
	defer cancel()
	s.must(s.requests.WaitRequests(ctx, 1))
	a, ok := s.agents.Get(session.ID(s.root))
	if !ok {
		s.tb.Fatal("the agent is not live")
	}
	s.must(agent.WaitIdle(ctx, a))
}

func (s *fspState) askedOnce() {
	want := string(agent.ListNextTurn) + " " + msg.T(ui.Req{Lang: "en"}, msg.ForgeAskText)
	if q, n := s.queued(s.root); len(q) != 1 || q[0] != want || n != 1 {
		s.tb.Errorf("queued %q, with %d user messages; want %q once", q, n, want)
	}
}

func (s *fspState) noConversation() {
	h := s.mount(false, nil, s.fake())
	h.session("s1", "")
	if got := h.draw(sessionpanel.RegionEnvironment, "s1"); got != "" {
		s.tb.Errorf("the control is drawn: %s", got)
	}
	n := len(h.events("s1"))
	if rec := h.send("the owner", "POST", "/sessions/s1/forge/ask-create", url.Values{"requestId": {"r1"}}); rec.Code != http.StatusServiceUnavailable || len(h.events("s1")) != n {
		s.tb.Errorf("the request answered %d: %s", rec.Code, rec.Body)
	}
}

// ---- Chrome ----

// fspRun is what GitHub's API recorded of a browser-lane run, as testdata/fsp/run.json
// keeps it beside the run's artifacts.
type fspRun struct {
	Run struct {
		ID                              int64
		Path, Event, Status, Conclusion string
		HeadSHA                         string `json:"head_sha"`
	}
	Artifacts []struct {
		Name, Digest string
		WorkflowRun  struct {
			ID      int64
			HeadSHA string `json:"head_sha"`
		} `json:"workflow_run"`
	}
}

// laneRun reads the committed artifacts of the browser run of the PR's head. No code host
// is asked: the gate has no gh and no token.
func (s *fspState) laneRun(run int64, head string) {
	files := map[string][]byte{}
	for _, name := range []string{"run.json", "browser-lane-linux.zip", "browser-lane-windows.zip"} {
		files[name] = hrdMust(os.ReadFile(filepath.Join("testdata", "fsp", name)))
	}
	s.lanes = hrdMust(fspLanes(files, run, head))
}

// fspLanes reads each lane's test events, from the bytes GitHub stored only: the record
// is of the completed pull-request run of head, and each artifact is of that run and has
// the digest GitHub gave it.
func fspLanes(files map[string][]byte, run int64, head string) (map[string]map[string][]string, error) {
	var rec fspRun
	if err := json.Unmarshal(files["run.json"], &rec); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	if r := rec.Run; r.ID != run || r.HeadSHA != head || r.Path != ".github/workflows/harness-browser-lane.yml" || r.Event != "pull_request" || r.Status != "completed" {
		return nil, fmt.Errorf("run.json is not of the completed browser-lane run %d of %s: %+v", run, head, r)
	}
	lanes := map[string]map[string][]string{}
	for _, a := range rec.Artifacts {
		data := files[a.Name+".zip"]
		if a.WorkflowRun.ID != run || a.WorkflowRun.HeadSHA != head {
			return nil, fmt.Errorf("%s is of run %d of %s", a.Name, a.WorkflowRun.ID, a.WorkflowRun.HeadSHA)
		}
		if got := fmt.Sprintf("sha256:%x", sha256.Sum256(data)); got != a.Digest {
			return nil, fmt.Errorf("%s has the digest %s, but GitHub stored %s", a.Name, got, a.Digest)
		}
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		f, err := z.Open("lane.json")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		text, err := io.ReadAll(f)
		if err := errors.Join(err, f.Close()); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		if lanes[strings.TrimPrefix(a.Name, "browser-")], err = blrLane(string(text)); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
	}
	return lanes, nil
}

// inTime reads the lane test's own measure of the press.
func (s *fspState) inTime() {
	m := regexp.MustCompile(`passing (\S+) after the press`).FindStringSubmatch(s.out)
	if m == nil {
		s.tb.Fatalf("the lane test shows no time:\n%s", fsdTail(s.out, 30))
	}
	if took := hrdMust(time.ParseDuration(m[1])); took > 45*time.Second {
		s.tb.Errorf("the card read passing %s after the press", took)
	}
	s.tb.Logf("%s", m[0])
}

// ---- godog ----

func InitializeScenario_worktrees_and_code_host_status_forge_status_panel(ctx *godog.ScenarioContext) {
	s := &fspState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if fspSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = fspState{wteState: wteState{tb: &mapcTB{TB: fspSuite.t}}}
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
	(&mcrTrace{}).register(ctx, fspSuite.kw)
	body := func(f func()) error { return s.wteState.run(f) }
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return body(f) })
	}

	step("a recorded session with one binding and one worktree in a store on disk", s.recorded)
	step("the panel is server-rendered for the owner", s.render)
	ctx.Step(`^it equals the golden "([^"]*)"$`, func(name string) error { return body(func() { s.equalsGolden(name) }) })
	step("a caller who is not the owner is drawn nothing", s.notDrawn)

	step(`the panel over stub "gh" and "glab", and a session bound to A and B`, s.boundToBoth)
	ctx.Step(`^the committed route golden "([^"]*)"$`, func(name string) error { return body(func() { s.golden = s.read(name) }) })
	ctx.Step(`^"([^"]*)" of "([^"]*)" runs in "src/harness" without -update$`, func(test, pkg string) error {
		return body(func() { s.goTest("", test, pkg) })
	})
	step("it exits 0 and that test passed", s.testPassed)
	ctx.Step(mapcLit("the golden's lines that are not GET, and rule 5's list, are exactly these controls:"), func(tab *godog.Table) error {
		var want []string
		for _, r := range tab.Rows {
			want = append(want, r.Cells[0].Value)
		}
		return body(func() { s.controlsAre(want) })
	})
	ctx.Step(`^the golden holds "([^"]*)" and no line under "([^"]*)"$`, func(line, prefix string) error {
		return body(func() { s.holdsLine(line, prefix) })
	})
	step("the mounted panel registers exactly the golden's lines", s.registersGolden)
	step(`after a request of each GET route and one refresh press the stubs ran "gh pr view" and "glab mr view"`, s.requestEach)
	step("the stubs ran nothing outside the read list of x/forge", s.readsOnly)

	step("the panel over a provider that counts its reads, and a session bound to A", s.countedReads)
	ctx.Step(`^these requests of "([^"]*)" are sent in turn, each has its answer and its reads:$`, func(path string, tab *godog.Table) error {
		return body(func() { s.refreshes(path, tab) })
	})
	step(`the panel over stub "gh" and "glab", and a session whose subagent alone bound B`, s.subagentBoundB)
	step("the panel with no provider, and a session that lists A", s.listsA)
	ctx.Step(`^these requests of "([^"]*)" are sent in turn, each has its answer, the actions logged for A since the start and what is drawn for A:$`, func(path string, tab *godog.Table) error {
		return body(func() { s.bindings(path, tab) })
	})
	step(`the card of B is drawn, and only the card of A has a "Remove"`, s.onlyAHasRemove)
	step(`after one refresh press the stubs ran "gh pr view" and "glab mr view"`, s.pressed)

	step(`the panel over a real conversation and stub "gh" and "glab", with a root session and a subagent session`, s.conversation)
	ctx.Step(mapcLit("these ask-create requests are sent, each is refused and adds no message:"), func(tab *godog.Table) error {
		return body(func() { s.askRefused(tab) })
	})
	step("the owner sends ask-create twice with the request id of the page's form", s.askTwice)
	step("the root session holds one new user message, the catalogue's text, queued as a follow-up and not as a steer", s.askedOnce)
	step("with no conversation service the control is not drawn and a request is refused", s.noConversation)

	ctx.Step(`^the committed artifacts of the "harness-browser-lane.yml" run (\d+) of this stage's pull request #1015 at its head "([0-9a-f]{40})", each with the digest GitHub stored$`, func(run int64, head string) error {
		return body(func() { s.laneRun(run, head) })
	})
	step(`"`+fspLane+`" runs here in Chrome with the polling defaults unchanged, again only if Chrome did not start`, s.inChrome)
	step("the card read passing within 45 seconds of the press", s.inTime)
	step(`the lane.json of "lane-linux" and of "lane-windows" of that run hold "Action":"pass" for the test, and no fail or skip`, func() {
		s.must(wctLanePassed(s.lanes, fspLane, "lane-linux", "lane-windows"))
	})
}

func TestE2E_worktrees_and_code_host_status_forge_status_panel(t *testing.T) {
	kw, err := mcrKeywords(fspFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	fspSuite.t, fspSuite.kw = t, kw
	t.Cleanup(func() { fspSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "worktrees_and_code_host_status_forge_status_panel",
		ScenarioInitializer: InitializeScenario_worktrees_and_code_host_status_forge_status_panel,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"worktrees_and_code_host_status_forge_status_panel.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the forge panel scenarios failed")
	}
}

// TestFspARunWithoutThePassIsRefused: go test also exits 0 when the test was skipped or
// its name matches none.
func TestFspARunWithoutThePassIsRefused(t *testing.T) {
	const pass = "--- PASS: TestX (1.00s)\nok\n"
	if err := fspPassed(0, "TestX", pass); err != nil {
		t.Error(err)
	}
	for _, c := range []struct {
		code int
		out  string
	}{{1, pass}, {0, "--- SKIP: TestX (0.00s)\nok\n"}, {0, "testing: warning: no tests to run\nok\n"}, {0, "--- PASS: TestXY (1.00s)\nok\n"}} {
		if fspPassed(c.code, "TestX", c.out) == nil {
			t.Errorf("exit %d with %q is taken as a pass", c.code, c.out)
		}
	}
}

func TestFspOnlyAChromeThatDidNotStartIsRunAgain(t *testing.T) {
	const start = "    lane_forge_panel_test.go:97: lane dsh: dsh.exe\n    lane_forge_panel_test.go:97: web: browser/start-timeout: chrome did not start headless within 10s\n"
	if !fspNoChrome(start) {
		t.Error("a start timeout is not seen")
	}
	for _, out := range []string{
		"", "panic: boom\n" + start,
		start + "    lane_forge_panel_test.go:120: the card never read passing\n",
		"    lane_forge_panel_test.go:97: web: browser/unavailable: no Chrome\n",
	} {
		if fspNoChrome(out) {
			t.Errorf("%q is run again", out)
		}
	}
}

// TestFspLaneEvidenceOfAnotherRunIsRefused: only the bytes GitHub stored for the named run
// of the named head are read as its lanes.
func TestFspLaneEvidenceOfAnotherRunIsRefused(t *testing.T) {
	const head = "aaaa"
	pack := func(action string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		hrdMust(hrdMust(z.Create("lane.json")).Write([]byte(`{"Action":"` + action + `","Test":"` + fspLane + `"}` + "\n")))
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	good := pack("pass")
	record := func(path, status string, artifactRun int, data []byte) map[string][]byte {
		return map[string][]byte{"browser-lane-linux.zip": good, "run.json": fmt.Appendf(nil,
			`{"run":{"id":7,"path":%q,"event":"pull_request","status":%q,"head_sha":%q},"artifacts":[{"name":"browser-lane-linux","digest":"sha256:%x","workflow_run":{"id":%d,"head_sha":%q}}]}`,
			path, status, head, sha256.Sum256(data), artifactRun, head)}
	}
	const lane = ".github/workflows/harness-browser-lane.yml"
	lanes, err := fspLanes(record(lane, "completed", 7, good), 7, head)
	if err != nil || wctLanePassed(lanes, fspLane, "lane-linux") != nil {
		t.Fatalf("the run's own evidence is refused: %v %v", lanes, err)
	}
	if wctLanePassed(lanes, fspLane, "lane-linux", "lane-windows") == nil {
		t.Error("a missing lane is taken as a pass")
	}
	for name, c := range map[string]struct {
		files map[string][]byte
		run   int64
		head  string
	}{
		"another run":            {record(lane, "completed", 7, good), 8, head},
		"another head":           {record(lane, "completed", 7, good), 7, "bbbb"},
		"another workflow":       {record(".github/workflows/ci.yml", "completed", 7, good), 7, head},
		"an unfinished run":      {record(lane, "in_progress", 7, good), 7, head},
		"another run's artifact": {record(lane, "completed", 8, good), 7, head},
		"an altered archive":     {record(lane, "completed", 7, pack("fail")), 7, head},
	} {
		if _, err := fspLanes(c.files, c.run, c.head); err == nil {
			t.Errorf("%s is taken as evidence", name)
		}
	}
}
