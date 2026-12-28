//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/gitlab"
)

// Stage 7.3 (P-245): the e2e suite of the forge registry, its providers and the
// bindings. Every name here has the prefix frp. The proof block is read and judged by
// the iwc suite's judges, whose P-224 rules P-245 (3) shares. They know no test that
// Defender blocked (P-245 (4)): frpSettle checks and takes those out before they judge.

const (
	frpFeature = "worktrees_and_code_host_status_forge_registry_providers_and_bindings.feature"
	frpPR      = 948
	frpHeading = "## No-lane proof (P-245)"
	// frpModulesHead is the commit of the first modules run that P-245 (2) takes.
	frpModulesHead = "8ea3fe4695bf207abfd348e4174a996444bcf587"
	frpFailedLane  = "b5a496c"
	frpCall        = "call-7"
	// frpChild tells the test binary that noCredentialRead started it.
	frpChild = "FRP_REFRESH_IN_A_CHILD"

	// frpOpen is gh's answer for an open pull request whose checks pass.
	frpOpen = `{"title":"Add x","state":"OPEN","isDraft":false,"reviewDecision":"APPROVED","mergeable":"MERGEABLE","additions":12,"deletions":3,
"statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"},{"state":"SUCCESS"}],"closingIssuesReferences":[]}`
)

// frpCredentials are set in the harness's environment. The last two look like no
// credential: only the configured references name them.
var frpCredentials = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITLAB_TOKEN", "GITHUB_PAT", "GITLAB_PAT"}

var frpSuite struct {
	t  *testing.T
	kw map[string][]string
	pr *mcrSuite // set on first use, so that the first three rows need no gh
}

type frpState struct {
	wteState
	stub    *stubforge.Stub
	forge   *frpHost
	ref     forge.Ref
	refresh error
	asked   []string // the variables the secret store read
	bound   bind.Binding
	resumed session.Handle
	second  *frpHost

	proof   iwcBlock
	facts   iwcFacts
	modules frpModules
	lanes   []string
	rows    []string
}

// ---- the stub CLIs and one host ----

func (s *frpState) setenv(name, value string) {
	old, had := os.LookupEnv(name)
	s.must(os.Setenv(name, value))
	s.tb.Cleanup(func() {
		if had {
			s.must(os.Setenv(name, old))
		} else {
			s.must(os.Unsetenv(name))
		}
	})
}

func (s *frpState) stubs() {
	s.stub = stubforge.Install(s.tb)
	s.setenv("PATH", s.stub.Dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range frpCredentials {
		s.setenv(name, frpCanary(name))
	}
}

func frpCanary(name string) string { return "canary-" + strings.ToLower(name) }

// frpHost is a host with the session services, the registry, both providers and the
// bindings service. No bundle has them until Stage 7.4.
type frpHost struct {
	root     *cordis.Context
	sessions session.Service
	folds    *views.Registry
	forge    forge.Service
	bind     *bind.Service
	close    func()
}

func (s *frpState) open() *frpHost {
	db := hrdMust(sqlite.OpenHome(wteBg, s.l))
	root := cordis.New()
	root.Loggers().ClearExporters()
	h := &frpHost{root: root, folds: views.New(), close: sync.OnceFunc(func() {
		root.Dispose()
		if err := db.Close(wteBg); err != nil {
			s.tb.Errorf("closing the store: %v", err)
		}
	})}
	s.tb.Cleanup(h.close)
	provided := func(_ any, err error) { s.must(err) }
	eg, _, err := egress.Resolve(func(string) (string, bool) { return "", false }, egress.Config{})
	s.must(err)
	provided(egress.Key.Provide(root, eg))
	secrets := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		s.asked = append(s.asked, name)
		return os.LookupEnv(name)
	}))
	secrets.Name(secret.MustParse("secret://github/pat"), secret.MustParse("secret://gitlab/pat"))
	provided(secret.Key.Provide(root, secrets))
	provided(kv.DBKey.Provide(root, kv.DB(db)))
	provided(views.Key.Provide(root, h.folds))
	provided(session.StoreKey.Provide(root, db))
	h.sessions = session.NewService(root, db, session.Config{Folder: h.folds})
	provided(session.Key.Provide(root, h.sessions))
	s.must(hrdMust(root.Use(forge.Component, forge.Config{})).Wait())
	s.must(hrdMust(root.Use(github.Component, cli.Config{})).Wait())
	s.must(hrdMust(root.Use(gitlab.Component, cli.Config{})).Wait())
	s.must(hrdMust(root.Use(bind.Component, bind.Config{})).Wait())
	h.forge, h.bind = hrdMust(forge.Key.Get(root)), hrdMust(bind.Key.Get(root))
	return h
}

func (s *frpState) registry(provider string) {
	s.l = temphome.New(s.tb)
	s.forge = s.open()
	s.ref = map[string]forge.Ref{
		"github": {Repository: forge.Repository{Family: github.Family, Host: "github.com", Path: "o/r"}, Number: 7},
		"gitlab": {Repository: forge.Repository{Family: gitlab.Family, Host: "gitlab.com", Path: "g/sub/p"}, Number: 7},
	}[provider]
}

// oneCall is the only call the stubs got.
func (s *frpState) oneCall(program, verb string) stubforge.Call {
	calls := s.stub.Calls()
	if len(calls) != 1 || calls[0].Program != program || calls[0].Refused || !strings.HasPrefix(strings.Join(calls[0].Args, " ")+" ", verb+" ") {
		s.tb.Fatalf("the stubs got %+v, want one %s %s", calls, program, verb)
	}
	return calls[0]
}

func (s *frpState) latestIs(state, checks string) {
	s.must(s.refresh)
	u, ok := s.forge.forge.Latest(s.ref)
	if !ok || u.Failure != nil || u.Snapshot == nil || u.Snapshot.State != forge.State(state) || u.Snapshot.Checks != forge.Checks(checks) || u.Snapshot.Title != "Add x" {
		s.tb.Fatalf("Latest = %+v, %v", u, ok)
	}
}

func (s *frpState) noCredentialGiven() {
	c := s.oneCall(stubforge.GH, "pr view")
	for _, name := range c.Env {
		if slices.ContainsFunc(frpCredentials, func(n string) bool { return strings.EqualFold(n, name) }) {
			s.tb.Errorf("gh was given %s", name)
		}
	}
}

func (s *frpState) noCredentialKept() {
	u, _ := s.forge.forge.Latest(s.ref)
	seen := map[string]string{"what gh was asked": fmt.Sprintf("%q", s.oneCall(stubforge.GH, "pr view").Args), "Latest": fmt.Sprintf("%+v", *u.Snapshot)}
	s.forge.close() // the store's last writes are then in its files
	stored := false
	s.must(filepath.WalkDir(s.l.Root(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		stored = stored || bytes.Contains(b, []byte("Add x"))
		seen[p] = string(b)
		return err
	}))
	if !stored {
		s.tb.Error("the home store has no snapshot, so the search proves nothing")
	}
	for where, text := range seen {
		for _, name := range frpCredentials {
			if strings.Contains(text, frpCanary(name)) {
				s.tb.Errorf("the value of %s is in %s", name, where)
			}
		}
	}
}

// noCredentialRead shows that the harness read no credential. The secret store
// answers from the environment, and the refresh asked it for nothing. Go's log of
// environment reads, taken in a process that does the same refresh, names none. That
// log leaves out os.Environ, so the source shows where x/forge uses it: only as what
// subprocess.BuildEnv filters by name.
func (s *frpState) noCredentialRead() {
	if len(s.asked) > 0 {
		s.tb.Errorf("the secret store read %v", s.asked)
	}
	log := filepath.Join(s.tb.TempDir(), "reads")
	cmd := exec.Command(hrdMust(os.Executable()), "-test.run=^TestFrpRefreshInAChild$", "-test.v", "-test.testlogfile="+log)
	cmd.Env = append(os.Environ(), frpChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestFrpRefreshInAChild (") {
		s.tb.Fatalf("the refresh in a process of its own: %v\n%s", err, out)
	}
	s.must(frpReads(string(hrdMust(os.ReadFile(log)))))
	n := 0
	s.must(filepath.WalkDir(filepath.Join("..", "..", "..", "internal", "x", "forge"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		built, err := frpEnvUses(p, hrdMust(os.ReadFile(p)))
		n += built
		return err
	}))
	if n == 0 {
		s.tb.Error("no file of x/forge builds a child environment, so the source check looked in the wrong place")
	}
}

// frpReads judges Go's log of environment reads. The child read frpChild with
// os.Getenv, so a log without it records nothing.
func frpReads(log string) error {
	var names []string
	for _, l := range mcrLines(log) {
		if name, ok := strings.CutPrefix(l, "getenv "); ok {
			names = append(names, strings.ToUpper(name))
		}
	}
	if !slices.Contains(names, frpChild) {
		return errors.New("the log of environment reads does not have the read that must be there")
	}
	for _, name := range frpCredentials {
		if slices.Contains(names, name) {
			return fmt.Errorf("the harness read %s", name)
		}
	}
	return nil
}

// frpEnvUses counts the uses of os.Environ in a source file as the first argument of
// subprocess.BuildEnv, and refuses every other way to read the environment.
func frpEnvUses(name string, src []byte) (built int, err error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return 0, err
	}
	for _, im := range file.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "syscall" || strings.HasPrefix(p, "golang.org/x/sys/") || (p == "os" && im.Name != nil) {
			return 0, fmt.Errorf("%s imports %s", name, p)
		}
	}
	sel := func(n ast.Node, pkg string, names ...string) bool {
		x, ok := n.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		id, ok := x.X.(*ast.Ident)
		return ok && id.Name == pkg && slices.Contains(names, x.Sel.Name)
	}
	filtered := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && sel(c.Fun, "subprocess", "BuildEnv") && len(c.Args) > 0 {
			if a, ok := c.Args[0].(*ast.CallExpr); ok && sel(a.Fun, "os", "Environ") {
				filtered[a.Fun] = true
				built++
			}
		}
		if sel(n, "os", "Getenv", "LookupEnv", "ExpandEnv", "Environ") && !filtered[n] {
			err = errors.Join(err, fmt.Errorf("%s reads the environment", fset.Position(n.Pos())))
		}
		return true
	})
	return built, err
}

// TestFrpRefreshInAChild is the process that noCredentialRead starts. By itself it
// has nothing to do. The stubs and the credentials come with its environment.
func TestFrpRefreshInAChild(t *testing.T) {
	if os.Getenv(frpChild) == "" {
		return
	}
	s := &frpState{wteState: wteState{tb: &mapcTB{TB: t}}}
	err := s.run(func() {
		for _, name := range frpCredentials {
			if !slices.Contains(os.Environ(), name+"="+frpCanary(name)) {
				s.tb.Fatalf("%s is not in the environment", name)
			}
		}
		s.registry("github")
		s.refresh = s.forge.forge.Refresh(wteBg, s.ref)
		s.latestIs("open", "passing")
	})
	if err = errors.Join(err, s.tb.end()); err != nil {
		t.Fatal(err)
	}
}

func (s *frpState) refreshFails(reason string) {
	if !herr.Has(s.refresh, forge.ReasonOutputTooLarge) || string(forge.ReasonOutputTooLarge) != reason {
		s.tb.Fatalf("Refresh = %v, want %s", s.refresh, reason)
	}
}

func (s *frpState) latestFailed() {
	if u, ok := s.forge.forge.Latest(s.ref); !ok || u.Snapshot != nil || u.Failure == nil || u.Failure.Reason != forge.ReasonOutputTooLarge {
		s.tb.Fatalf("Latest = %+v, %v", u, ok)
	}
}

func (s *frpState) childGone() {
	pid := s.oneCall(stubforge.GLab, "mr view").PID
	procwait.Until(wteBg, s.tb, func() bool { return subprocesstest.Exited(pid) })
}

// ---- bindings ----

// bindings reads the fold forge.bindings of an open session.
func (s *frpState) bindings(h *frpHost, from session.ReadSession) bind.Bindings {
	fold := hrdMust(views.Ensure(h.folds, bind.Fold()))
	return hrdMust(fold.Get(hrdMust(h.folds.Read(wteBg, from, bind.FoldKey))))
}

// settle ends a shell call in the session, as the tools service reports it.
func (s *frpState) settle(id session.ID, call, command, stdout string) {
	c := tools.NewCall(call, "bash", []byte("{}"), tools.OriginModel, "", agent.Ref{Session: id}, nil, nil)
	res := shelltools.Result{Shell: "bash", Command: command, Outcome: "exited", Stdout: shelltools.Stream{Tail: stdout}}
	tools.Settled.Notify(s.forge.root, scope.Key{}, tools.NewSettlement(c, tools.Result{CallID: call, Name: "bash", Value: res}, "{}"))
}

func (s *frpState) boundSession(url string) {
	s.l = temphome.New(s.tb)
	s.forge = s.open()
	s.h = hrdMust(s.forge.sessions.Create(wteBg, nil, session.CreateOptions{Header: session.Header{ID: "parent"}}))
	s.settle("parent", frpCall, "gh pr create --fill", url+"\n")
	s.settle("parent", "call-8", "gh pr view "+url, "") // later evidence of the same change request
	bs := s.bindings(s.forge, s.h)
	if len(bs) != 1 || bs[0].URL != url || bs[0].Action != bind.Created || bs[0].CallID != frpCall {
		s.tb.Fatalf("the session is bound to %+v, want %s from %s", bs, url, frpCall)
	}
	s.bound = bs[0]
}

func (s *frpState) closeFirst() {
	s.must(s.h.Close(wteBg))
	s.forge.close()
}

func (s *frpState) resumeAndFork() {
	s.second = s.open()
	h, _, err := s.second.sessions.Open(wteBg, nil, "parent", session.OpenOptions{})
	s.must(err)
	s.tb.Cleanup(func() { s.must(h.Close(wteBg)) })
	s.resumed = h
	s.h, _, err = s.second.sessions.Fork(wteBg, nil, session.ForkOptions{Source: "parent", Through: event.Seq(h.Len() - 1), Header: session.Header{ID: "fork"}})
	s.must(err)
	fork := s.h
	s.tb.Cleanup(func() { s.must(fork.Close(wteBg)) })
}

func (s *frpState) bothBound() {
	for id, h := range map[session.ID]session.Handle{"parent": s.resumed, "fork": s.h} {
		if bs := s.bindings(s.second, h); len(bs) != 1 || bs[0] != s.bound {
			s.tb.Errorf("%s holds %+v, want %+v", id, bs, s.bound)
		}
		l := hrdMust(s.second.bind.ChangeRequests(wteBg, id))
		if len(l.Items) != 1 || l.Items[0].Binding != s.bound {
			s.tb.Errorf("%s lists %+v, want %+v", id, l.Items, s.bound)
		}
	}
}

// ---- the pull request (P-245) ----

func (s *frpState) readPR() {
	if frpSuite.pr != nil {
		return
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	pr := &mcrSuite{t: frpSuite.t, root: filepath.Clean(strings.TrimSpace(string(root))), pr: frpPR}
	hrdMust(pr.gh("auth", "status"))
	pr.head = strings.TrimSpace(hrdMust(pr.gh("pr", "view", fmt.Sprint(frpPR), "--repo", mcrSlug, "--json", "headRefOid", "-q", ".headRefOid")))
	if out := hrdMust(pr.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
		s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
	}
	for _, c := range []string{"refs/remotes/origin/main", pr.head} {
		s.fetched(pr, c, fmt.Sprintf("main refs/pull/%d/head", frpPR))
	}
	frpSuite.pr = pr
}

func (s *frpState) readProof() {
	desc := hrdMust(frpSuite.pr.description())
	b, err := iwcParseAs(desc, frpHeading)
	s.must(err)
	s.proof, s.modules.heads = b, frpHeads(desc)
	s.fetched(frpSuite.pr, b.h, fmt.Sprintf("refs/pull/%d/head", frpPR))
	s.tb.Logf("block %q, H %s", b.heading, b.h)
}

// frpModules is the block's run of the modules gate test.
type frpModules struct {
	commit string
	heads  []string // every H the description names
}

var frpModulesRun = regexp.MustCompile("^\\*\\*`modules`\\.\\*\\* `[^`]*-run '\\^TestModulesGatePassesOnRepository\\$'[^`]*` ran on `([0-9a-f]{40})` .*`--- PASS: TestModulesGatePassesOnRepository \\([0-9.]+s\\)`, exit 0\\b")

func frpHeads(desc string) (heads []string) {
	for _, l := range mcrLines(strings.ReplaceAll(desc, "\r\n", "\n")) {
		if m := iwcHLine.FindStringSubmatch(l); m != nil {
			heads = append(heads, m[1])
		}
	}
	return heads
}

// read takes the block's modules run: one line with its commit, its PASS line and exit 0.
func (m *frpModules) read(b iwcBlock) error {
	for _, l := range b.text {
		if f := frpModulesRun.FindStringSubmatch(l); f != nil {
			m.commit = f[1]
		}
	}
	if m.commit == "" {
		return errors.New("the block shows no TestModulesGatePassesOnRepository run with its PASS line and exit 0")
	}
	if m.commit != frpModulesHead && !slices.Contains(m.heads, m.commit) {
		return fmt.Errorf("the modules run is on %s, which is no H of this PR and not %s", m.commit, frpModulesHead)
	}
	return nil
}

// frpCode is the Go files of src/harness, tests left out.
func frpCode(files []string) []string {
	return slices.DeleteFunc(files, func(p string) bool {
		return !strings.HasPrefix(p, "src/harness/") || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go")
	})
}

func (s *frpState) readAfter() {
	g := frpSuite.pr
	s.after = hrdMust(wteAfter(g, "origin/main", s.proof.h, g.head))
	s.must(s.modules.read(s.proof))
	s.tb.Logf("%d commits after H, modules run on %s", len(s.after), s.modules.commit)
}

func (s *frpState) readFacts() {
	g, h := frpSuite.pr, s.proof.h
	facts := hrdMust(wteFactsOf(g, h, func(p string) string {
		dir, _, _ := strings.Cut(path.Dir(p), "/testdata")
		return dir
	}))
	s.facts = hrdMust(iwcFactsOf(g, h, facts))
	s.tb.Logf("%d changed packages", len(s.facts.packages))
}

// ---- the tests that Defender blocked (P-245 (4)) ----

// frpEvent is a row of the block that says why a test counts as blocked, not as failed.
type frpEvent struct {
	run           string // "Tests, run 3", or "Own `x/forge`, run 1"
	pkg, test     string // the test may name a subtest
	line, program string // its first failure, and what the Defender event names
	at            string
}

var (
	frpEventRow = regexp.MustCompile("^\\| ((?:Tests|Coverage|Own `[^`]+`), run [123]) \\| `([^`:]+): (Test[^`]*)` \\| `([^`]+)` \\| (?:1116|1117) \\| (\\S+Z) \\| `([^`]+)` \\|$")
	frpOwnRow   = regexp.MustCompile("^\\| (Own `([^`]+)`, run [123]) \\| (\\S+Z) \\| (\\S+Z) \\| (\\d+) \\| `(go test -tags= -race [^`]+)` \\|$")
	frpAnyRow   = regexp.MustCompile("^\\| (?:Tests|Coverage|Own `[^`]*`), run ")
	frpPassed   = regexp.MustCompile(`\bpass(?:es|ed)?\b`)
	frpNot      = regexp.MustCompile(`\b(?:no|not|never|none)\b`)
)

const (
	frpVirus = "contains a virus or potentially unwanted software"
	frpBound = "TestRunsOfAllKindsShareOneBound"
)

func (e frpEvent) top() string { name, _, _ := strings.Cut(e.test, "/"); return name }

// blocks reports why e does not show that Defender blocked its test in r.
func (e frpEvent) blocks(r iwcRun) error {
	at, err := time.Parse(time.RFC3339, e.at)
	start, err1 := time.Parse(time.RFC3339, r.start)
	end, err2 := time.Parse(time.RFC3339, r.end)
	if err := errors.Join(err, err1, err2); err != nil {
		return err
	}
	if at.Before(start) || at.After(end) {
		return fmt.Errorf("the event at %s is not in the run", e.at)
	}
	// testing.TB.TempDir names the directory after the test, then a number.
	dir := strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsNumber(c) || strings.ContainsRune("!#$%&()+,-.=@^_{}~ ", c) {
			return c
		}
		return -1
	}, e.test[:min(len(e.test), 64)])
	dirs := strings.FieldsFunc(e.program, func(c rune) bool { return c == '\\' || c == '/' })
	if len(dirs) < 2 || !slices.ContainsFunc(dirs[:len(dirs)-1], regexp.MustCompile("^"+regexp.QuoteMeta(dir)+"[0-9]+$").MatchString) {
		return fmt.Errorf("the event names %s, which is not in the test's own temporary directory", e.program)
	}
	if !strings.Contains(e.line, frpVirus) && (e.top() != frpBound || !strings.Contains(e.line, "procwait: ") || !strings.Contains(e.line, "stopped after the default 30s")) {
		return fmt.Errorf("the failure %q is not one that Defender causes", e.line)
	}
	return nil
}

// frpFailure is the lines out[lo:hi] that a run quotes for a top-level test that
// failed, and its first failure line. With -v a test's messages stand before its FAIL
// line, else after it.
func frpFailure(out []string, test string) (lo, hi int, first string) {
	at := slices.IndexFunc(out, func(l string) bool { return strings.HasPrefix(l, "--- FAIL: "+test+" (") })
	if at < 0 {
		return 0, 0, ""
	}
	lo, hi = at, at+1
	for lo > 0 && strings.HasPrefix(out[lo-1], "    ") {
		lo--
	}
	for hi < len(out) && strings.HasPrefix(out[hi], "    ") {
		hi++
	}
	if i := slices.IndexFunc(out[lo:hi], iwcErrAt.MatchString); i >= 0 {
		first = strings.TrimSpace(out[lo+i])
	}
	return lo, hi, first
}

// frpUnblock takes the tests that events show as blocked in the run label out of r.
func frpUnblock(r *iwcRun, label string, events *[]frpEvent) (blocked []iwcTest, err error) {
	r.out, r.failing = slices.Clone(r.out), slices.Clone(r.failing)
	*events = slices.DeleteFunc(slices.Clone(*events), func(e frpEvent) bool {
		if e.run != label {
			return false
		}
		t := iwcTest{iwcInternal + e.pkg, e.top()}
		i := slices.Index(r.failing, t)
		lo, hi, first := frpFailure(r.out, t.name)
		switch bad := e.blocks(*r); {
		case bad != nil:
			err = errors.Join(err, fmt.Errorf("%s in %s: %w", t, label, bad))
		case i < 0 || lo == hi || first != strings.TrimSpace(e.line):
			err = errors.Join(err, fmt.Errorf("%s did not fail %s with %q first: %q", t, label, e.line, first))
		default:
			r.failing, r.out = slices.Delete(r.failing, i, i+1), slices.Delete(r.out, lo, hi)
			blocked = append(blocked, t)
		}
		return true
	})
	if len(blocked) > 0 && r.exit != "1" {
		err = errors.Join(err, fmt.Errorf("%s has blocked tests and exits %s", label, r.exit))
	}
	return blocked, err
}

// frpSettle returns the block as the iwc judges may read it. A blocked test is no
// result: in a first or second run it only asks for the next one. In a third run its
// package's own run stands for the package's Tests lines, and its fallback run, which
// figuresOK asks for, for the figure.
func frpSettle(b iwcBlock) (_ iwcBlock, settled []string, err error) {
	fail := func(format string, a ...any) { err = errors.Join(err, fmt.Errorf(format, a...)) }
	for _, l := range b.text {
		for _, c := range strings.Split(l, ". ") {
			if strings.Contains(c, "blocked") && frpPassed.MatchString(c) && !frpNot.MatchString(c) {
				fail("the block calls a blocked run a pass: %q", c)
			}
		}
	}
	b.hosts = slices.Clone(b.hosts)
	for i := range b.hosts {
		h := &b.hosts[i]
		sec, serr := wteSection(b.text, "### "+h.name)
		if serr != nil {
			return b, nil, serr
		}
		var events []frpEvent
		own := map[string][]iwcRun{} // by package
		command := map[string]string{}
		for _, l := range sec {
			if m := frpEventRow.FindStringSubmatch(l); m != nil {
				events = append(events, frpEvent{run: m[1], pkg: m[2], test: m[3], line: m[4], at: m[5], program: m[6]})
			} else if m := frpOwnRow.FindStringSubmatch(l); m != nil {
				r := iwcRun{wteRun: wteRun{label: m[1], start: m[3], end: m[4], exit: m[5]}}
				out, _ := wteQuote(sec, r.label)
				for _, l := range out {
					l = iwcNumber.ReplaceAllString(l, "")
					if f := iwcFailed.FindStringSubmatch(l); f != nil {
						r.failing = append(r.failing, iwcTest{iwcInternal + m[2], f[1]})
					}
					r.out = append(r.out, l)
				}
				own[m[2]], command[r.label] = append(own[m[2]], r), m[6]
			} else if frpAnyRow.MatchString(l) {
				fail("%s: the row %q cannot be read", h.name, l)
			}
		}
		if len(events)+len(own) == 0 {
			continue
		}
		if h.goos != "windows" {
			fail("%s: only a Windows test can be blocked", h.name)
			continue
		}
		h.tests, h.coverage = slices.Clone(h.tests), slices.Clone(h.coverage)
		for _, rs := range [][]iwcRun{h.tests, h.coverage} {
			for i := range rs {
				r := &rs[i]
				label := strings.ReplaceAll(r.label, "*", "")
				blocked, berr := frpUnblock(r, label, &events)
				if berr != nil {
					fail("%w", berr)
				}
				if len(blocked) == 0 {
					continue
				}
				settled = append(settled, fmt.Sprintf("%s %s: %v", h.name, label, blocked))
				if i < len(rs)-1 {
					continue // the next run is read instead
				}
				if i != 2 {
					fail("%s has blocked tests and is the last run, not the third", label)
				}
				if c := slices.IndexFunc(r.out, iwcCut.MatchString); c >= 0 {
					fail("%s did not run every test: %q", label, r.out[c])
				}
				for _, t := range blocked {
					pkg := strings.TrimPrefix(t.pkg, iwcInternal)
					if strings.HasPrefix(label, "Coverage") {
						names := strings.Split(h.own, ", ")
						n := slices.Index(names, t.String()+" (blocked)")
						if n < 0 {
							fail("own failures: %q leaves out %s (blocked)", h.own, t)
							continue
						}
						h.own = strings.Join(slices.Delete(names, n, n+1), ", ")
						if h.own == "" {
							h.own = "none"
						}
					}
					if slices.ContainsFunc(blocked[:slices.Index(blocked, t)], func(x iwcTest) bool { return x.pkg == t.pkg }) {
						continue // the package is settled
					}
					if perr := frpWithout(r, t.pkg); perr != nil {
						fail("%s: %w", label, perr)
					}
					if strings.HasPrefix(label, "Coverage") {
						continue
					}
					o, oerr := frpOwnRun(own[pkg], command, pkg, r.end, &events)
					if oerr != nil {
						fail("%w", oerr)
						continue
					}
					r.out = append(r.out, o...)
					delete(own, pkg)
				}
				if len(r.failing) == 0 {
					r.exit = "0"
				}
			}
		}
		for _, e := range events {
			fail("%s, which %s: %s names, is not shown", e.run, e.pkg, e.test)
		}
		for pkg := range own {
			fail("the own run of %s stands for no blocked test of a third Tests run", pkg)
		}
	}
	return b, settled, err
}

// frpWithout drops from r what its failed test binary of pkg says: the PASS lines, and,
// when only blocked tests failed there, the lines that say so.
func frpWithout(r *iwcRun, pkg string) error {
	line := func(l string) (string, bool) {
		w := strings.Fields(l)
		return strings.Join(w[:min(len(w), 2)], " "), len(w) > 1 && (w[0] == "ok" || w[0] == "FAIL" || w[0] == "?")
	}
	notRun := func(l string) bool { m := wteNotRun.FindStringSubmatch(l); return m != nil && m[1] == pkg }
	end := slices.IndexFunc(r.out, func(l string) bool { w, ok := line(l); return (ok && w == "FAIL "+pkg) || notRun(l) })
	if end < 0 {
		return fmt.Errorf("no line says that the test binary of %s failed", pkg)
	}
	start := end
	for start > 0 {
		if _, ok := line(r.out[start-1]); ok {
			break
		}
		start--
	}
	others := slices.ContainsFunc(r.failing, func(t iwcTest) bool { return t.pkg == pkg })
	var out []string
	for i, l := range r.out {
		w, _ := line(l)
		if (i >= start && i < end && strings.HasPrefix(l, "--- PASS: ")) || (!others && (w == "FAIL "+pkg || notRun(l))) {
			continue
		}
		out = append(out, l)
	}
	r.out = out
	return nil
}

// frpOwnRun is the output of the package's last own run, which must pass. Each one
// before it, two at most, has nothing but blocked tests.
func frpOwnRun(rs []iwcRun, command map[string]string, pkg, after string, events *[]frpEvent) ([]string, error) {
	if len(rs) == 0 {
		return nil, fmt.Errorf("%s has a blocked test and no run of its own", pkg)
	}
	for i := range rs {
		r := &rs[i]
		if r.label != fmt.Sprintf("Own `%s`, run %d", pkg, i+1) || r.start < after {
			return nil, fmt.Errorf("%s at %s is run %d of its own and must follow the run at %s", r.label, r.start, i+1, after)
		}
		after = r.end
		if p := slices.DeleteFunc(strings.Fields(command[r.label]), func(w string) bool { return !strings.HasPrefix(w, "./") }); !slices.Equal(p, []string{"./internal/" + pkg}) {
			return nil, fmt.Errorf("%s runs %v", r.label, p)
		}
		if i == len(rs)-1 {
			if r.exit != "0" || len(r.failing) > 0 || !slices.ContainsFunc(r.out, func(l string) bool { return iwcOK(l, iwcInternal+pkg) }) {
				return nil, fmt.Errorf("%s exits %s, or has no ok line", r.label, r.exit)
			}
			return r.out, nil
		}
		if blocked, err := frpUnblock(r, r.label, events); err != nil || len(blocked) == 0 || len(r.failing) > 0 {
			return nil, fmt.Errorf("%s has %v blocked and %v failed (%v)", r.label, blocked, r.failing, err)
		}
	}
	return nil, nil
}

func (s *frpState) settle245() {
	b, settled, err := frpSettle(s.proof)
	s.must(err)
	s.proof = b
	s.tb.Logf("blocked by Defender: %q", settled)
}

func (s *frpState) names() {
	s.must(s.proof.namesOK(s.facts))
	s.must(frpNoFailedLane(s.proof))
}

func frpNoFailedLane(b iwcBlock) error {
	for _, l := range b.text {
		if strings.Contains(l, frpFailedLane) {
			return fmt.Errorf("the block draws on the failed lane record: %q", l)
		}
	}
	return nil
}

// figures judges every changed package with statements and no pin; the ones named must
// be among them.
func (s *frpState) figures(named []string) {
	for _, host := range s.proof.hosts {
		judged := s.facts.judged(host.goos)
		for _, p := range named {
			if !slices.Contains(judged, iwcInternal+p) {
				s.tb.Errorf("%s: %s is no changed package with statements and no pin", host.name, p)
			}
		}
	}
	s.must(s.facts.figuresOK(s.proof))
}

func (s *frpState) readLanes(after string) {
	g := frpSuite.pr
	cs := mcrLines(hrdMust(g.git("log", "--first-parent", "--no-merges", "--format=%H", after+".."+g.head)))
	if len(cs) == 0 {
		s.tb.Fatalf("no commit follows %s", after)
	}
	for _, c := range cs {
		s.lanes = append(s.lanes, mcrLines(hrdMust(g.git("diff", "--name-only", c+"~1", c, "--", iwcRuns)))...)
	}
	for _, l := range mcrLines(hrdMust(g.git("show", g.head+":"+wteRecord))) {
		if regexp.MustCompile(`^\| 54\.[345] \| DH-D-XFORGE-[345] \|`).MatchString(l) {
			s.rows = append(s.rows, l)
		}
	}
	if len(s.rows) != 3 {
		s.tb.Fatalf("%s has %d of the rows 54.3 to 54.5", wteRecord, len(s.rows))
	}
}

func frpRowOK(row string) error {
	if !strings.Contains(row, "two-lane proof of this code is Stage 7.5's records") {
		return fmt.Errorf("the row does not name Stage 7.5's records as the two-lane proof: %s", row)
	}
	if strings.Contains(row, frpFailedLane) {
		return fmt.Errorf("the row draws on the failed lane record: %s", row)
	}
	return nil
}

// ---- godog ----

func InitializeScenario_worktrees_and_code_host_status_forge_registry_providers_and_bindings(ctx *godog.ScenarioContext) {
	s := &frpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if frpSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = frpState{wteState: wteState{tb: &mapcTB{TB: frpSuite.t}}}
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
	(&mcrTrace{}).register(ctx, frpSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}
	step2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.run(func() { f(a, b) }) })
	}
	list := func(text string, f func([]string)) {
		ctx.Step(mapcLit(text), func(tab *godog.Table) error {
			var cells []string
			for _, r := range tab.Rows {
				cells = append(cells, r.Cells[0].Value)
			}
			return s.run(func() { f(cells) })
		})
	}
	judge := func(text string, f func() error) { step(text, func() { s.must(f()) }) }

	step(`stub "gh" and "glab" first on PATH, and credentials in the harness's environment`, s.stubs)
	step1(`^the stub "gh" answers "pr view" of "([^"]*)" with an open pull request whose checks pass$`, func(url string) {
		s.stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Contains: url, Stdout: frpOpen})
	})
	step(`the stub "glab" answers "mr view" with 9 MiB and stays running`, func() {
		s.stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Flood: 9 << 20})
	})
	step1(`^a forge registry with the "(github|gitlab)" provider over a temp home store$`, s.registry)
	step("change request 7 is refreshed", func() { s.refresh = s.forge.forge.Refresh(wteBg, s.ref) })
	step2(`^Latest returns the state "([^"]*)" with the checks "([^"]*)"$`, s.latestIs)
	step(`"gh" ran once, for "pr view", and was given none of the credentials`, s.noCredentialGiven)
	step(`no credential's value is in what "gh" was asked, in what Latest returns or in the home store`, s.noCredentialKept)
	step("the harness itself read none of the credentials from its environment", s.noCredentialRead)
	step1(`^the refresh fails with "([^"]*)"$`, s.refreshFails)
	step("Latest returns that failure and no status", s.latestFailed)
	step(`the one "glab" child is gone`, s.childGone)

	step1(`^a session in a temp home store, bound to "([^"]*)" by its settled "gh pr create" call$`, s.boundSession)
	step("that session and its host are closed", s.closeFirst)
	step("a second host on the same store resumes the session and then forks it", s.resumeAndFork)
	step(`"forge.bindings" of the resumed session and of the fork hold that one binding, with the same evidence call id`, s.bothBound)

	step("this stage's pull request #948, read with gh, with origin/main and the PR head fetched", s.readPR)
	step(`its latest "No-lane proof (P-245)" block, which names H`, s.readProof)
	step(`the commits after H and the block's "TestModulesGatePassesOnRepository" run are read`, s.readAfter)
	list(`"git merge-base --is-ancestor <c> <H>" exits 0 for each of these commits:`, func(cs []string) {
		for _, c := range cs {
			hrdMust(frpSuite.pr.git("merge-base", "--is-ancestor", c, s.proof.h))
		}
	})
	judge("every commit after H is a clean merge of main or changes only files under docs/", func() error { return wteAfterOK(s.after) })
	step(`that run has exit code 0 and its PASS line, on H, "8ea3fe46" or an earlier H`, func() {
		hrdMust(frpSuite.pr.git("merge-base", "--is-ancestor", s.modules.commit, s.proof.h))
	})
	step("no Go file of src/harness other than tests differs between that run's commit and H", func() {
		if code := frpCode(mcrLines(hrdMust(frpSuite.pr.git("diff", "--name-only", s.modules.commit, s.proof.h)))); len(code) > 0 {
			s.tb.Fatalf("code changed between the modules run and H: %v", code)
		}
	})

	step("the packages H changes are read from git", s.readFacts)
	step("each test that Defender blocked on Windows is settled by its event and, after a third run, by its package's own run or fallback run", s.settle245)
	step(`the block names H's merge base, tests the packages H changes and takes nothing from the lane record of "b5a496cb"`, s.names)
	step("no run on H, on either host, has a failure of the stage's own, and each started after H was committed", func() {
		at := hrdMust(time.Parse(time.RFC3339, strings.TrimSpace(hrdMust(frpSuite.pr.git("show", "-s", "--format=%cI", s.proof.h)))))
		s.must(s.facts.noOwnFailure(s.proof, at))
	})
	judge("the last Tests run on H exits 0 on each host, with an ok line for every changed package that has tests", func() error { return s.facts.testsOK(s.proof) })
	list("the last Tests run on H shows, on each host, a PASS line for each of these tests:", func(names []string) { s.must(s.facts.passes(s.proof, names)) })
	judge("the last Coverage run on H shows, on each host, no failed rule, no paid-off pin and no failed test binary of a changed package", func() error { return s.facts.coverageOK(s.proof) })
	list("each of these packages has, on each host, a figure of 85 or more in that run or a fallback run whose counts reach 85%:", s.figures)

	step1(`^the PR's own commits after "([^"]*)" and rows 54\.3 to 54\.5 of its evidence record are read from git$`, s.readLanes)
	step2(`^"([^"]*)" is still the blob "([0-9a-f]{40})" at the PR head$`, func(name, blob string) {
		if got := strings.TrimSpace(hrdMust(frpSuite.pr.git("rev-parse", frpSuite.pr.head+":"+iwcRuns+name))); got != blob {
			s.tb.Fatalf("%s is the blob %s", name, got)
		}
	})
	step(`none of those commits changes a file under "`+iwcRuns+`"`, func() {
		if len(s.lanes) != 0 {
			s.tb.Fatalf("lane files changed: %v", s.lanes)
		}
	})
	step(`each row names Stage 7.5's records as the two-lane proof, and none calls the record of "b5a496cb" a pass`, func() {
		for _, r := range s.rows {
			s.must(frpRowOK(r))
		}
	})
}

func TestE2E_worktrees_and_code_host_status_forge_registry_providers_and_bindings(t *testing.T) {
	kw, err := mcrKeywords(frpFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	frpSuite.t, frpSuite.kw, frpSuite.pr = t, kw, nil
	t.Cleanup(func() { frpSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "worktrees_and_code_host_status_forge_registry_providers_and_bindings",
		ScenarioInitializer: InitializeScenario_worktrees_and_code_host_status_forge_registry_providers_and_bindings,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"worktrees_and_code_host_status_forge_registry_providers_and_bindings.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the forge registry scenarios failed")
	}
}

// ---- what this suite's own judges must take and refuse ----

func TestFrpTheModulesRunIsOnAProvedCommit(t *testing.T) {
	h, earlier, other := strings.Repeat("a", 40), strings.Repeat("e", 40), strings.Repeat("c", 40)
	line := func(c, end string) string {
		return "**`modules`.** `DSH_GATE_SELF=1 go test -v -run '^TestModulesGatePassesOnRepository$' .` ran on `" + c +
			"` on Windows from 1 to 2: `--- " + end
	}
	const pass = "PASS: TestModulesGatePassesOnRepository (785.57s)`, exit 0."
	for _, c := range []struct {
		name, line string
		ok         bool
	}{
		{"on H", line(h, pass), true},
		{"on an earlier H", line(earlier, pass), true},
		{"on 8ea3fe46", line(frpModulesHead, pass), true},
		{"on another commit", line(other, pass), false},
		{"failed", line(h, "FAIL: TestModulesGatePassesOnRepository (785.57s)`, exit 1"), false},
		{"passed with exit 1", line(h, strings.Replace(pass, "exit 0", "exit 1", 1)), false},
		{"without a PASS line", line(h, "`, exit 0"), false},
		{"missing", "", false},
	} {
		m := frpModules{heads: frpHeads("- H: `" + earlier + "`\n\n- H: `" + h + "`\n")}
		if err := m.read(iwcBlock{h: h, text: []string{c.line}}); (err == nil) != c.ok {
			t.Errorf("a modules run %s: %v", c.name, err)
		}
	}
	files := []string{"docs/x.go", "src/harness/a/a.go", "src/harness/a/a_test.go", "src/harness/a/testdata/x.json", "tools/harness-gate/m5.go"}
	if got := frpCode(files); !slices.Equal(got, []string{"src/harness/a/a.go"}) {
		t.Errorf("the code changed is %v", got)
	}
}

func TestFrpTheFailedLaneRecordIsNoProof(t *testing.T) {
	const row = "| 54.3 | DH-D-XFORGE-3 |  | The two-lane proof of this code is Stage 7.5's records (P-245 (5)). |"
	if err := frpRowOK(row); err != nil {
		t.Error(err)
	}
	for _, r := range []string{strings.Replace(row, "7.5's", "7.3's", 1), row + " The record of `b5a496cb` passes."} {
		if frpRowOK(r) == nil {
			t.Errorf("the row is accepted: %s", r)
		}
	}
	if frpNoFailedLane(iwcBlock{text: []string{"ok lines: `win-b5a496c-20261226T2035Z.txt`"}}) == nil {
		t.Error("a block that quotes the failed lane record is accepted")
	}
	// The block that merged with the PR has another heading level and an H before the merged code.
	if _, err := iwcParseAs("### No-lane proof (P-245)\n\n- H: `"+strings.Repeat("a", 40)+"`\n", frpHeading); err == nil {
		t.Error("the block from before the merge is accepted")
	}
}

// frpProof is iwcProof's description with the runs given on Windows, not in WSL.
func frpProof(tests, coverage []string, more, own string) string {
	return strings.NewReplacer("P-242)", "P-245)", "### Windows", "### WSL", "### WSL", "### Windows", ", WSL:", ":").Replace(iwcProof(tests, coverage, more, own))
}

func frpJudge(desc string) error {
	b, err := iwcParseAs(desc, frpHeading)
	if err != nil {
		return err
	}
	if b, _, err = frpSettle(b); err != nil {
		return err
	}
	sub := iwcInternal + "delegate/subagent"
	has := map[string]bool{sub: true, iwcWT: true}
	f := iwcFacts{
		wteFacts: wteFacts{base: strings.Repeat("b", 40), packages: []string{sub, iwcWT}, code: map[string]bool{sub + "@linux": true, sub + "@windows": true, iwcWT + "@linux": true, iwcWT + "@windows": true}},
		tests:    map[string]map[string]bool{"linux": has, "windows": has},
		diff:     []string{"src/harness/internal/x/worktree/child_test.go"},
	}
	return errors.Join(b.namesOK(f), f.noOwnFailure(b, time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)), f.testsOK(b),
		f.passes(b, []string{"TestChild", "TestTree"}), f.coverageOK(b), f.figuresOK(b))
}

func TestFrpABlockedTestIsJudgedByP245(t *testing.T) {
	const (
		virus = "child_test.go:88: fork/exec gh.exe: the file " + frpVirus + "."
		fail  = "4:     " + virus + "\n5: --- FAIL: TestKill (6.00s)\n"
		failT = iwcPassed + "3: --- PASS: TestTree (0.10s)\n" + fail + "9: FAIL\t" + iwcWT + "\t9.1s\n10: FAIL\n"
		okT   = iwcPassed + "3: --- PASS: TestTree (0.10s)\n9: ok  \t" + iwcWT + "\t3.1s\n"
		failC = iwcSub + fail + "7: changed-coverage: " + iwcWT + " not judged (test binary " + iwcWT + ".test failed)\n"
		fb    = "| *Fallback*: `x/worktree` | 2026-12-26T23:30:00Z | 2026-12-26T23:35:00Z | 0 | 85 / 100 | `go test -tags= -count=1 -coverprofile=/tmp/p ./internal/x/worktree` |\n"
		kill  = "x/worktree: TestKill (blocked)"
	)
	event := func(run, at string) string {
		return "| " + run + " | `x/worktree: TestKill` | `" + virus + "` | 1116 | 2026-12-26T" + at + ":30Z | `C:\\Temp\\TestKill123\\001\\gh.exe` |\n"
	}
	ownRun := func(n int, at, exit, out string) string {
		label := fmt.Sprintf("Own `x/worktree`, run %d", n)
		return "| " + label + " | 2026-12-26T21:" + at + "0:00Z | 2026-12-26T21:" + at + "5:00Z | " + exit + " | `go test -tags= -race -v ./internal/x/worktree` |\n\n" + label + ":\n\n```text\n" + out + "```\n\n"
	}
	// The own run has only its own package's lines, so TestTree's PASS line comes from it.
	const ownOK = "1: --- PASS: TestTree (0.10s)\n2: ok  \t" + iwcWT + "\t3.1s\n"
	threeT := event("Tests, run 1", "21:01") + event("Tests, run 2", "21:11") + event("Tests, run 3", "21:21")
	threeC := event("Coverage, run 1", "23:01") + event("Coverage, run 2", "23:11") + event("Coverage, run 3", "23:21")
	failsT, failsC := []string{failT, failT, failT}, []string{failC, failC, failC}
	cov := []string{iwcSub + iwcFig}
	inT := frpProof(failsT, cov, threeT+ownRun(1, "3", "0", ownOK), "none")
	inC := frpProof([]string{okT}, failsC, threeC+fb, kill)
	twice := frpProof(failsT, cov, threeT+event("Own `x/worktree`, run 1", "21:31")+ownRun(1, "3", "1", fail)+ownRun(2, "4", "0", ownOK), "none")
	once := frpProof([]string{failT, okT}, []string{failC, iwcSub + iwcFig}, event("Tests, run 1", "21:01")+event("Coverage, run 1", "23:01"), "none")
	bound := strings.NewReplacer("TestKill", frpBound, virus, "child_test.go:88: procwait: the condition stopped after the default 30s").Replace(inT)
	// iwcProof's runs on the other host are clean, and they need TestTree's line too.
	wsl := func(s string) string {
		i := strings.Index(s, "### WSL")
		return s[:i] + strings.Replace(s[i:], iwcPassed, iwcPassed+"8: --- PASS: TestTree (0.10s)\n", 1)
	}
	for name, s := range map[string]string{
		"nothing blocked": frpProof([]string{okT}, cov, "", "none"), "blocked in three Tests runs": inT, "blocked in three Coverage runs": inC,
		"blocked in the first own run too": twice, "blocked once, then a pass": once, "the shared bound's time limit": bound,
	} {
		if err := frpJudge(wsl(s)); err != nil {
			t.Fatalf("%s: the proof is refused: %v", name, err)
		}
	}
	for _, c := range []struct{ name, in, old, new string }{
		{"no event", inT, event("Tests, run 3", "21:21"), ""},
		{"another event", inT, "| 1116 |", "| 1015 |"},
		{"an event before the run", inT, "21:21:30Z", "21:19:59Z"},
		{"an event after the run", inC, "23:21:30Z", "23:25:01Z"},
		{"a program outside the test's directory", inT, `Temp\TestKill123`, `Temp\go-build123`},
		{"a program in the directory of a test with a longer name", inT, `TestKill123`, `TestKillAll123`},
		{"another failure", strings.ReplaceAll(inT, frpVirus, "is missing"), "", ""},
		{"a failure that the event's row does not quote", inT, frpVirus, "is missing"},
		{"another failure first", inT, "4:     " + virus, "3:     child_test.go:80: launch took 6s\n4:     " + virus},
		{"another test with the bound's time limit", strings.ReplaceAll(inT, virus, "child_test.go:88: procwait: x stopped after the default 30s"), "", ""},
		{"a blocked test in the second and last run", frpProof(failsT[:2], cov, event("Tests, run 1", "21:01")+event("Tests, run 2", "21:11")+ownRun(1, "3", "0", ownOK), "none"), "", ""},
		{"a blocked run with exit 0", inT, "21:25:00Z | 1 |", "21:25:00Z | 0 |"},
		{"a blocked run called a pass", inT, "No lane record qualifies.", "The blocked run 3 is a pass."},
		{"a second test that failed", inT, "10: FAIL", "10: --- FAIL: TestOther (0.1s)"},
		{"a time-out beside it", inT, "10: FAIL", "10: panic: test timed out after 30m0s"},
		{"no own run", frpProof(failsT, cov, threeT, "none"), "", ""},
		{"an own run that failed", inT, "21:35:00Z | 0 |", "21:35:00Z | 1 |"},
		{"an own run without its ok line", inT, "2: ok ", "2: ?"},
		{"an own run without its PASS line", inT, "1: --- PASS: TestTree (0.10s)\n2: ok", "2: ok"},
		{"an own run of more packages", inT, "`go test -tags= -race -v ./internal/x/worktree` |", "`go test -tags= -race -v ./internal/x/worktree ./internal/x/other` |"},
		{"an own run before the third run", inT, "2026-12-26T21:30:00Z", "2026-12-26T21:20:00Z"},
		{"a first own run that failed by itself", twice, event("Own `x/worktree`, run 1", "21:31"), ""},
		{"an own run that nothing asked for", frpProof([]string{okT}, cov, ownRun(1, "3", "0", ownOK), "none"), "", ""},
		{"own failures without the blocked test", inC, "own failures: " + kill, "own failures: none"},
		{"own failures without the mark", inC, " (blocked)", ""},
		{"the mark with nothing blocked", once, "own failures: none", "own failures: " + kill},
		{"no fallback run", frpProof([]string{okT}, failsC, threeC, kill), "", ""},
		{"a fallback run under the floor", inC, "85 / 100", "84 / 100"},
		{"no line that its test binary failed", frpProof([]string{okT}, []string{failC, failC, iwcSub + fail + iwcFig}, threeC, kill), "", ""},
		{"a blocked test in WSL", strings.NewReplacer("### Windows", "### WSL", "### WSL", "### Windows").Replace(inT), "", ""},
		{"a row that cannot be read", once, "| Tests, run 1 |", "| Tests, run one |"},
	} {
		s := c.in
		if c.name != "a blocked test in WSL" {
			s = wsl(s)
		}
		if c.old != "" {
			i := strings.LastIndex(s, c.old)
			if i < 0 {
				t.Fatalf("%s: the sample has no %q", c.name, c.old)
			}
			s = s[:i] + c.new + s[i+len(c.old):]
		}
		if frpJudge(s) == nil {
			t.Errorf("%s: the proof is accepted", c.name)
		}
	}
}

func TestFrpACredentialReadIsSeen(t *testing.T) {
	log := "# test log\ngetenv " + frpChild + "\ngetenv PATH\n"
	if err := frpReads(log); err != nil {
		t.Error(err)
	}
	for _, l := range []string{log + "getenv GH_TOKEN\n", log + "getenv gitlab_pat\n", "# test log\n"} {
		if frpReads(l) == nil {
			t.Errorf("the log is accepted: %q", l)
		}
	}
	const good = "subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})"
	for expr, ok := range map[string]bool{
		good: true, `os.Getenv("X")`: false, `os.LookupEnv("X")`: false, `os.ExpandEnv("$X")`: false, "os.Environ()": false,
		"f(os.Environ)": false, "subprocess.BuildEnv(nil, f(os.Environ()))": false, "append(" + good + ", os.Environ()...)": false,
	} {
		n, err := frpEnvUses("x.go", []byte("package x\n\nimport \"os\"\n\nvar _ = "+expr+"\n"))
		if (err == nil) != ok || (ok && n != 1) {
			t.Errorf("%s: %d, %v", expr, n, err)
		}
	}
	for _, im := range []string{`"syscall"`, `env "os"`, `. "os"`} {
		if _, err := frpEnvUses("x.go", []byte("package x\n\nimport "+im+"\n")); err == nil {
			t.Errorf("import %s is accepted", im)
		}
	}
}
