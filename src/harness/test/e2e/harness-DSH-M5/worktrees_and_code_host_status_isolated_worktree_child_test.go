//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Stage 7.2 (P-242): the e2e suite of isolated children. Every name here has the
// prefix iwc. Git, the dsh process and the judges of a host's runs are the wte
// suite's; the scenario TB is the mapc suite's, the step trace the mcr suite's.

const (
	iwcFeature = "worktrees_and_code_host_status_isolated_worktree_child.feature"
	iwcPR      = 972
	iwcRuns    = "docs/stories/harness-DSH-M1/evidence/runs/"
	// iwcRecorded is the commit of the Windows lane record.
	iwcRecorded = "fe0d75e8e61b0c5363177b05f940d0602dc20d06"
	// iwcFirst is the first proof head, the only one the record counts for.
	iwcFirst    = "a87c00a53391f056a4e423ee4860f86111608253"
	iwcInternal = wteModule + "src/harness/internal/"
)

// iwcFigures are the packages whose figures P-242 names in the record.
var iwcFigures = []string{"delegate/subagent", "delegate/subagent/external", "delegate/subagent/tools", "world/sandbox", "world/sandbox/policy", "world/sandbox/sandboxtest", "x/worktree"}

var iwcSuite struct {
	t  *testing.T
	kw map[string][]string
	pr *mcrSuite // set on first use, so that the first three rows need no gh
}

type iwcState struct {
	wteState
	before, refs string // the user's checkout, and the repository's refs and worktrees
	had          []string
	routes       *iwcRoutes
	settled      subagent.Settled

	proof  iwcBlock
	facts  iwcFacts
	record string
	lanes  []string
	rows   []string
}

// ---- the user's workspace ----

func (s *iwcState) userRepo() {
	s.scratch()
	temphome.Write(s.tb, filepath.Join(s.repo, "b.txt"), "two\n")
	s.git(s.repo, "add", "-A")
	s.git(s.repo, "commit", "-q", "-m", "second")
	temphome.Write(s.tb, filepath.Join(s.repo, "b.txt"), "the user's edit\n")
	temphome.Write(s.tb, filepath.Join(s.repo, "mine.txt"), "the user's own file\n")
	s.had, s.before, s.refs = s.branches(), s.checkout(), s.gitState()
}

func (s *iwcState) gitState() string {
	return s.git(s.repo, "for-each-ref") + "\n" + s.git(s.repo, "worktree", "list")
}

// checkout is what the user sees of their checkout.
func (s *iwcState) checkout() string {
	out := s.git(s.repo, "status", "--porcelain=v1", "--untracked-files=all") + "\n" + s.git(s.repo, "rev-parse", "HEAD") + " " + s.git(s.repo, "symbolic-ref", "HEAD")
	for _, f := range []string{"a.txt", "b.txt", "mine.txt"} {
		out += "\n" + f + ": " + string(hrdMust(os.ReadFile(filepath.Join(s.repo, f))))
	}
	return out
}

func (s *iwcState) unchangedTree() {
	if got := s.checkout(); got != s.before {
		s.tb.Fatalf("the user's checkout is\n%s\nit was\n%s", got, s.before)
	}
}

func (s *iwcState) plainWorkspace() {
	s.repo = hrdMust(filepath.EvalSymlinks(s.tb.TempDir()))
	temphome.Write(s.tb, filepath.Join(s.repo, "a.txt"), "one\n")
	if out, err := exec.Command("git", "-C", s.repo, "rev-parse", "--git-dir").CombinedOutput(); err == nil {
		s.tb.Fatalf("the workspace is in the Git repository %s", out)
	}
}

// ---- dsh with one scripted model per agent ----

// iwcRoutes serves the parent's route, fake, and the child's, kid. With hold set, the
// child's request after its edit is never answered and closes working, and the parent
// goes on to cancel its child once cancel is closed.
type iwcRoutes struct {
	mu              sync.Mutex
	n               map[string]int
	hold            bool
	working, cancel chan struct{}
}

func (r *iwcRoutes) count(agent string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[agent]
}

func (r *iwcRoutes) handler(agent string) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		_, _ = io.Copy(io.Discard, q.Body)
		r.mu.Lock()
		r.n[agent]++
		n, hold := r.n[agent], r.hold
		r.mu.Unlock()
		if hold && agent == "kid" && n == 3 {
			close(r.working)
			<-q.Context().Done()
			return
		}
		if hold && agent == "fake" && n == 2 {
			select {
			case <-r.cancel:
			case <-q.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if c := iwcScript(agent, n, hold); c != nil {
			fmt.Fprintf(w, "event: tool\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"tool_calls\"}\n\n", hrdMust(json.Marshal(c)))
			return
		}
		fmt.Fprint(w, "event: text\ndata: {\"text\":\"done\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}
}

// iwcScript is the tool call that answers an agent's n-th request, nil for text.
func iwcScript(agent string, n int, cancels bool) map[string]any {
	call := func(name string, args map[string]any) map[string]any {
		return map[string]any{"id": fmt.Sprintf("%s-%d", agent, n), "name": name, "args": args}
	}
	switch fmt.Sprint(agent, "-", n) {
	case "fake-1":
		return call("subagent", map[string]any{"description": "edit a file", "prompt": "edit a.txt", "name": "kid", "provider": "kid", "wait": !cancels})
	case "fake-2":
		if cancels {
			return call("interrupt_agent", map[string]any{"agent": "kid"})
		}
	case "fake-3":
		return call("wait_agent", map[string]any{})
	case "kid-1":
		return call("read", map[string]any{"file_path": "a.txt"})
	case "kid-2":
		return call("edit", map[string]any{"file_path": "a.txt", "old_string": "one", "new_string": "the child's"})
	}
	return nil
}

// iwcLayer runs the parent with full access, so that every lane can start the seam's
// Git; the child is confined to its worktree all the same.
const iwcLayer = `- insert:
    - id: route-fake
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: route-kid
      name: llm.testkit-route
      config: {id: kid, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
          - {id: kid, route: kid, model: scripted, wire: openai-chat, displayName: Kid, contextWindow: 200000}
    - id: fs.tools
      name: fs.tools
    - id: worktree.service
      name: x.worktree.service
    - id: subagents
      name: subagent.manager
      config: {maxDepth: 2}
    - id: subagent.tools
      name: subagent.tools
    - id: tool.subagent
      name: tool.subagent
      config: {routes: [kid], %s}
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
`

func (s *iwcState) dsh(isolation string) {
	s.routes = &iwcRoutes{n: map[string]int{}, working: make(chan struct{}), cancel: make(chan struct{})}
	url := map[string]string{}
	for _, a := range []string{"fake", "kid"} {
		srv := httptest.NewServer(s.routes.handler(a))
		s.tb.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
		url[a] = srv.URL
	}
	s.l = temphome.New(s.tb)
	temphome.Layer(s.tb, s.l.Root(), profile.Headless, fmt.Sprintf(iwcLayer, url["fake"], url["kid"], isolation))
	dshbin.Path(s.tb, "testhook")
}

// ended waits for the parent's run and finds its session.
func (s *iwcState) ended() {
	if !s.proc.Await(wteWait) {
		s.tb.Fatalf("dsh did not end:\n%s", s.proc.Stderr.String())
	}
	m := wteRunLine.FindStringSubmatch(s.proc.Stderr.String())
	if m == nil {
		s.tb.Fatalf("no run line:\n%s", s.proc.Stderr.String())
	}
	s.id = session.ID(m[1])
}

func (s *iwcState) delegate() {
	s.start("delegate the edit")
	s.ended()
}

// events are the payloads of the parent's records of type typ.
func (s *iwcState) events(typ string) []string {
	st := hrdMust(sqlite.OpenHome(wteBg, s.l))
	defer func() { _ = st.Close(wteBg) }()
	rd := hrdMust(st.OpenRead(wteBg, string(s.id)))
	defer func() { _ = rd.Close(wteBg) }()
	var out []string
	for _, r := range hrdMust(rd.Read(wteBg, 0, 0, store.ReadOptions{})) {
		if r.Type == typ {
			out = append(out, r.Payload)
		}
	}
	return out
}

func (s *iwcState) settles(stop string) {
	es := s.events("subagent/settled")
	if len(es) != 1 {
		s.tb.Fatalf("%d subagent/settled records, want one: %q\ntool results: %q\n%s", len(es), es, s.events("tool/result"), s.proc.Stderr.String())
	}
	s.must(json.Unmarshal([]byte(es[0]), &s.settled))
	s.tb.Logf("subagent/settled %s", es[0])
	w := s.settled.Worktree
	if string(s.settled.Stop) != stop || w == nil {
		s.tb.Fatalf("settled %+v, want %s with a worktree", s.settled, stop)
	}
	if want := slices.Sorted(slices.Values(append(slices.Clone(s.had), w.Branch))); slices.Contains(s.had, w.Branch) || !slices.Equal(s.branches(), want) {
		s.tb.Errorf("the branches are %v, were %v; settled names %q", s.branches(), s.had, w.Branch)
	}
	if workdir.Resolved(w.Path) == workdir.Resolved(s.repo) || s.registered(w.Path) != w.Branch {
		s.tb.Errorf("Git has %q at the settled path %s", s.registered(w.Path), w.Path)
	}
}

// edited fails unless the child's checkout, and no other, holds its edit.
func (s *iwcState) edited() {
	for dir, want := range map[string]string{s.settled.Worktree.Path: "the child's\n", s.repo: "one\n"} {
		if b := hrdMust(os.ReadFile(filepath.Join(dir, "a.txt"))); string(b) != want {
			s.tb.Errorf("a.txt in %s is %q, want %q", dir, b, want)
		}
	}
	if n := strings.Count(s.git(s.repo, "worktree", "list", "--porcelain"), "worktree "); n != 2 {
		s.tb.Errorf("%d checkouts, want the user's and the child's", n)
	}
	head := s.git(s.repo, "rev-parse", "HEAD")
	for _, b := range s.branches() {
		if got := s.git(s.repo, "rev-parse", b); got != head {
			s.tb.Errorf("branch %s is at %s, want %s", b, got, head)
		}
	}
}

func (s *iwcState) committed() {
	w := s.settled.Worktree
	s.git(w.Path, "commit", "-q", "-a", "-m", "the child's edit")
	if got := s.git(s.repo, "show", w.Branch+":a.txt"); got != "the child's" {
		s.tb.Errorf("a.txt on %s is %q", w.Branch, got)
	}
	if on := s.git(s.repo, "for-each-ref", "--format=%(refname:short)", "--contains", w.Branch, "refs/heads"); on != w.Branch {
		s.tb.Errorf("the edit is on %q, want %s only", on, w.Branch)
	}
}

func (s *iwcState) atWork() {
	s.routes.hold = true
	s.start("delegate the edit")
	asked := func() bool {
		select {
		case <-s.routes.working:
			return true
		default:
			return false
		}
	}
	if why := s.seen("the child's request after its edit", asked); why != "" {
		s.tb.Fatal(why)
	}
	var edited []string
	for _, f := range hrdMust(filepath.Glob(s.pool(filepath.Join("*", "a.txt")))) {
		if b := hrdMust(os.ReadFile(f)); string(b) == "the child's\n" {
			edited = append(edited, f)
		}
	}
	if len(edited) != 1 {
		s.tb.Fatalf("the child at work has edited %v, want one file", edited)
	}
}

func (s *iwcState) cancels() {
	close(s.routes.cancel)
	s.ended()
}

func (s *iwcState) released(reason string) {
	w := s.settled.Worktree
	if w.Retained != reason || !w.BranchKept || string(hrdMust(os.ReadFile(filepath.Join(w.Path, "a.txt")))) != "the child's\n" {
		s.tb.Errorf("settled left %+v, want its edit kept as %s", w, reason)
	}
	// A worktree that was never released would be running, or uncertain to this host.
	s.resume(func() {
		ps := hrdMust(s.host.wt.Pending(wteBg, s.id))
		if len(ps) != 1 || ps[0].State != worktree.Retained || ps[0].Reason != reason || ps[0].Branch != w.Branch {
			s.tb.Errorf("pending %+v, want only %s, retained as %s", ps, w.Branch, reason)
		}
	})
}

func (s *iwcState) removable() {
	w := s.settled.Worktree
	s.git(s.repo, "worktree", "remove", "--force", w.Path)
	s.git(s.repo, "branch", "-q", "-D", w.Branch)
	if got := s.gitState(); got != s.refs {
		s.tb.Errorf("the refs and worktrees are\n%s\nwere\n%s", got, s.refs)
	}
	s.unchangedTree()
}

func (s *iwcState) refused(code string) {
	rs := s.events("tool/result")
	if len(rs) != 1 || !strings.Contains(rs[0], code) || !strings.Contains(rs[0], `"is_error":true`) {
		s.tb.Fatalf("the tool results are %q, want one that fails with %s", rs, code)
	}
	s.tb.Logf("tool/result %s", rs[0])
}

func (s *iwcState) noChild() {
	if st, n := append(s.events("subagent/started"), s.events("subagent/settled")...), s.routes.count("kid"); len(st) != 0 || n != 0 {
		s.tb.Errorf("runs %q, and the child's model was asked %d times", st, n)
	}
	es := hrdMust(os.ReadDir(s.repo))
	if len(es) != 1 || string(hrdMust(os.ReadFile(filepath.Join(s.repo, "a.txt")))) != "one\n" {
		s.tb.Errorf("the workspace has %v", es)
	}
}

// ---- the pull request (P-242) ----

func (s *iwcState) readPR() {
	if iwcSuite.pr != nil {
		return
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	pr := &mcrSuite{t: iwcSuite.t, root: filepath.Clean(strings.TrimSpace(string(root))), pr: iwcPR}
	hrdMust(pr.gh("auth", "status"))
	pr.head = strings.TrimSpace(hrdMust(pr.gh("pr", "view", fmt.Sprint(iwcPR), "--repo", mcrSlug, "--json", "headRefOid", "-q", ".headRefOid")))
	if out := hrdMust(pr.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
		s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
	}
	for _, c := range []string{"refs/remotes/origin/main", pr.head} {
		s.fetched(pr, c, fmt.Sprintf("main refs/pull/%d/head", iwcPR))
	}
	iwcSuite.pr = pr
}

func (s *iwcState) readProof() {
	b, err := iwcParse(hrdMust(iwcSuite.pr.description()))
	s.must(err)
	s.proof = b
	s.fetched(iwcSuite.pr, b.h, fmt.Sprintf("refs/pull/%d/head", iwcPR))
	s.tb.Logf("block %q, H %s", b.heading, b.h)
}

func (s *iwcState) readProofGit(record string) {
	g, h := iwcSuite.pr, s.proof.h
	s.facts = hrdMust(iwcReadFacts(g, h))
	s.after = hrdMust(wteAfter(g, "origin/main", h, g.head))
	s.record = hrdMust(g.git("show", g.head+":"+iwcRuns+record))
	s.tb.Logf("%d changed packages, %d commits after H", len(s.facts.packages), len(s.after))
}

// iwcFacts is what git says of H.
type iwcFacts struct {
	wteFacts
	tests    map[string]map[string]bool // by GOOS, the changed packages with a test in a build without tags
	diff     []string                   // the files from the merge base to H
	declares func(file, test string) bool
}

func iwcReadFacts(g *mcrSuite, h string) (iwcFacts, error) {
	f, err := wteReadFacts(g, h)
	if err != nil {
		return iwcFacts{}, err
	}
	return iwcFactsOf(g, h, f)
}

func iwcFactsOf(g *mcrSuite, h string, facts wteFacts) (iwcFacts, error) {
	f := iwcFacts{wteFacts: facts, tests: map[string]map[string]bool{"linux": {}, "windows": {}}}
	// P-242 (2): the changed packages are those of src/harness.
	f.packages = slices.DeleteFunc(f.packages, func(p string) bool { return !strings.HasPrefix(p, wteModule+"src/harness/") })
	diff, err := g.git("diff", "--name-only", f.base, h)
	if err != nil {
		return f, err
	}
	f.diff = mcrLines(diff)
	f.declares = func(file, test string) bool {
		src, err := g.git("show", h+":"+file)
		return err == nil && strings.Contains(src, "\nfunc "+test+"(")
	}
	for _, p := range f.packages {
		files, err := g.git("ls-tree", "--name-only", h, strings.TrimPrefix(p, wteModule)+"/")
		if err != nil {
			return f, err
		}
		for _, x := range mcrLines(files) {
			if !strings.HasSuffix(x, "_test.go") {
				continue
			}
			src, err := g.git("show", h+":"+x)
			if err != nil {
				return f, err
			}
			for goos, tested := range f.tests {
				has, err := wteHasStatements(path.Base(x), src, goos)
				if err != nil {
					return f, fmt.Errorf("%s: %w", x, err)
				}
				tested[p] = tested[p] || has
			}
		}
	}
	return f, nil
}

// iwcTest is a test and the import path of its package.
type iwcTest struct{ pkg, name string }

func (t iwcTest) String() string { return strings.TrimPrefix(t.pkg, iwcInternal) + ": " + t.name }

type iwcRun struct {
	wteRun
	failing []iwcTest
}

// iwcFallback is an own-test run of one package, with its counted statements.
type iwcFallback struct {
	wteRun
	pkg, command   string
	covered, total int
}

type iwcHost struct {
	name, goos      string
	tests, coverage []iwcRun
	fallback        []iwcFallback
	own             string // what "own failures:" says
}

func iwcLast(rs []iwcRun) iwcRun {
	if len(rs) == 0 {
		return iwcRun{}
	}
	return rs[len(rs)-1]
}

// iwcBlock is the block in force: the last one, as an earlier one stays in place
// when H changes.
type iwcBlock struct {
	heading, h, base string
	text             []string
	hosts            []iwcHost
	aside            map[string]string // "<host> <command> <package>: <test>" to the file that declares it
}

var (
	iwcHLine  = regexp.MustCompile("^- H: `([0-9a-f]{40})`$")
	iwcMBLine = regexp.MustCompile("^- Merge base with `origin/main`: `([0-9a-f]{40})`$")
	iwcRunRow = regexp.MustCompile("^\\| (\\*(Tests|Coverage)\\*, run (\\d+))(?:, `--limit (\\d+m)`)? \\| (\\S+Z) \\| (\\S+Z) \\| (\\d+) \\| [^|]+ \\| `failing tests: ([^`|]+)` \\|$")
	iwcFbRow  = regexp.MustCompile("^\\| \\*Fallback\\*: `([^`]+)` \\| (\\S+Z) \\| (\\S+Z) \\| (\\d+) \\| (\\d+) / (\\d+) \\| `([^`]+)` \\|$")
	iwcAside  = regexp.MustCompile("^\\| (WSL|Windows) \\| `([0-9a-f]{40})` \\| \\*(Tests|Coverage|Pins)\\* \\| `([^`]+)` \\| `([^`]+)` \\| `([^`]+)` \\| 3 of 3 \\|$")
	iwcNumber = regexp.MustCompile(`^\d+: `)
	iwcOwn    = regexp.MustCompile("^`?own failures: ([^`]+)`?$")
	iwcDenied = regexp.MustCompile(`\b(not|no|none)\b.*qualif`)
	// A test that a time-out lists as running failed too (P-224 (3b) case 1).
	iwcFailed = regexp.MustCompile(`^(?:--- FAIL: |\t)(Test[^\s/]*)\S* \(`)
	iwcCut    = regexp.MustCompile(`^panic:|test timed out|\[(?:build|setup) failed\]`)
	iwcErrAt  = regexp.MustCompile(`\.go:\d+: `)
)

func iwcParse(desc string) (iwcBlock, error) { return iwcParseAs(desc, "## No-lane proof (P-242)") }

// iwcParseAs reads the last block whose heading begins with heading.
func iwcParseAs(desc, heading string) (iwcBlock, error) {
	b := iwcBlock{}
	head, in := "", false
	var asides [][]string
	for _, l := range strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "## ") {
			if in = strings.HasPrefix(l, heading); in {
				b = iwcBlock{heading: l}
			}
		}
		if strings.HasPrefix(l, "#") {
			head = strings.TrimLeft(l, "# ")
		}
		if m := iwcAside.FindStringSubmatch(l); m != nil && head == "Other failures seen (P-194)" {
			asides = append(asides, m)
		}
		if !in {
			continue
		}
		b.text = append(b.text, l)
		if m := iwcHLine.FindStringSubmatch(l); m != nil {
			b.h = m[1]
		}
		if m := iwcMBLine.FindStringSubmatch(l); m != nil {
			b.base = m[1]
		}
	}
	if b.h == "" || b.base == "" {
		return b, fmt.Errorf("the block %q names H %q and the merge base %q", b.heading, b.h, b.base)
	}
	b.aside = map[string]string{}
	for _, m := range asides {
		if m[2] == b.h {
			b.aside[m[1]+" "+m[3]+" "+m[4]+": "+m[5]] = m[6]
		}
	}
	for _, host := range wteHosts {
		sec, err := wteSection(b.text, "### "+host[0])
		if err != nil {
			return b, err
		}
		h, err := iwcParseHost(host, sec)
		if err != nil {
			return b, fmt.Errorf("%s: %w", host[0], err)
		}
		b.hosts = append(b.hosts, h)
	}
	return b, nil
}

func iwcParseHost(host [2]string, sec []string) (iwcHost, error) {
	h := iwcHost{name: host[0], goos: host[1]}
	for _, l := range sec {
		if m := iwcOwn.FindStringSubmatch(l); m != nil {
			h.own = m[1]
		}
		if !strings.HasPrefix(l, "| *") {
			continue
		}
		if m := iwcFbRow.FindStringSubmatch(l); m != nil {
			fb := iwcFallback{wteRun: wteRun{start: m[2], end: m[3], exit: m[4]}, pkg: iwcInternal + m[1], command: m[7]}
			fb.covered, _ = strconv.Atoi(m[5])
			fb.total, _ = strconv.Atoi(m[6])
			h.fallback = append(h.fallback, fb)
			continue
		}
		m := iwcRunRow.FindStringSubmatch(l)
		if m == nil {
			return h, fmt.Errorf("the run %q cannot be read", l)
		}
		r := iwcRun{wteRun: wteRun{label: m[1], limit: m[4], start: m[5], end: m[6], exit: m[7]}}
		var err error
		if r.failing, err = iwcFailing(m[8]); err != nil {
			return h, err
		}
		rs := &h.coverage
		if m[2] == "Tests" {
			rs = &h.tests
		}
		*rs = append(*rs, r)
		if m[3] != strconv.Itoa(len(*rs)) {
			return h, fmt.Errorf("%s is row %d of its command", r.label, len(*rs))
		}
	}
	for name, rs := range map[string][]iwcRun{"*Tests*": h.tests, "*Coverage*": h.coverage} {
		var plain []wteRun
		for i := range rs {
			out, ok := wteQuote(sec, rs[i].label)
			if !ok && i == len(rs)-1 {
				out, ok = wteQuote(sec, name)
			}
			if !ok {
				return h, fmt.Errorf("%s has no quoted output", rs[i].label)
			}
			for _, l := range out {
				rs[i].out = append(rs[i].out, iwcNumber.ReplaceAllString(l, ""))
			}
			if i > 0 && rs[i].start <= rs[i-1].start {
				return h, fmt.Errorf("%s did not start after the run before it", rs[i].label)
			}
			plain = append(plain, rs[i].wteRun)
		}
		if err := wteDistinct(plain); err != nil {
			return h, err
		}
	}
	return h, nil
}

// iwcFailing reads what follows "failing tests:" in a run's row.
func iwcFailing(cell string) (failing []iwcTest, err error) {
	if cell == "none" {
		return nil, nil
	}
	for _, t := range strings.Split(cell, ", ") {
		pkg, name, ok := strings.Cut(t, ": ")
		if !ok {
			return nil, fmt.Errorf("the failing test %q names no package", t)
		}
		failing = append(failing, iwcTest{iwcInternal + pkg, name})
	}
	return failing, nil
}

func (b iwcBlock) namesOK(f iwcFacts) error {
	var errs []error
	if b.base != f.base {
		errs = append(errs, fmt.Errorf("the block's merge base is %s, H's is %s", b.base, f.base))
	}
	command := ""
	for _, l := range b.text {
		if strings.HasPrefix(l, "- *Tests*, in `src/harness`: `go test -tags= -race ") {
			command = strings.ReplaceAll(l, "`", " ")
		}
		for _, c := range strings.Split(strings.ToLower(l), ". ") {
			if strings.Contains(c, "qualif") && !iwcDenied.MatchString(c) {
				errs = append(errs, fmt.Errorf("the block calls a record qualifying: %q", c))
			}
		}
	}
	for _, p := range f.packages {
		if !slices.Contains(strings.Fields(command), "./"+strings.TrimPrefix(p, wteModule+"src/harness/")) {
			errs = append(errs, fmt.Errorf("the Tests command %q leaves out %s", command, p))
		}
	}
	return errors.Join(errs...)
}

// recordOK is P-242 (3), Windows' case (a): the committed record is of iwcRecorded,
// and its lines hold for iwcFirst because only one CoverageDebt entry, deleted, is
// between the two.
func (f iwcFacts) recordOK(numstat, record string) error {
	if got := mcrLines(numstat); !slices.Equal(got, []string{"0\t1\ttools/harness-gate/coverage.go"}) {
		return fmt.Errorf("the code changed since the record by %q", got)
	}
	var errs []error
	lines := mcrLines(strings.ReplaceAll(record, "\r\n", "\n"))
	has := func(what string, ok func(string) bool) {
		if !slices.ContainsFunc(lines, ok) {
			errs = append(errs, fmt.Errorf("the record has no line %q", what))
		}
	}
	has("commit: "+iwcRecorded, func(l string) bool { return l == "commit: "+iwcRecorded })
	has("harness-gate: PASS test", func(l string) bool { return strings.HasPrefix(l+" ", "harness-gate: PASS test ") })
	for _, p := range f.packages {
		if f.tests["windows"][p] {
			has("ok "+p, func(l string) bool { return iwcOK(l, p) })
		}
	}
	for _, short := range iwcFigures {
		has("coverage: "+short+" of 85 or more", func(l string) bool {
			n, ok := strings.CutPrefix(l, "coverage: "+iwcInternal+short+" ")
			v, err := strconv.ParseFloat(strings.TrimSuffix(n, "%"), 64)
			return ok && err == nil && v >= wteFloor
		})
	}
	return errors.Join(errs...)
}

func iwcOK(l, pkg string) bool {
	w := strings.Fields(l)
	return len(w) > 2 && w[0] == "ok" && w[1] == pkg
}

// judged is the hosts that need runs on H: Windows not when its record counts.
func (b iwcBlock) judged(judge func(iwcHost) error) error {
	var errs []error
	for _, h := range b.hosts {
		if h.goos == "windows" && b.h == iwcFirst {
			continue
		}
		if err := judge(h); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.name, err))
		}
	}
	return errors.Join(errs...)
}

// outside is P-242 (4)'s outside failure: a test of a changed package, declared in a
// file that the stage did not change, listed for the command with 3 of 3 alone.
func (f iwcFacts) outside(b iwcBlock, h iwcHost, command string, t iwcTest) error {
	file, ok := b.aside[h.name+" "+command+" "+t.String()]
	switch {
	case !ok:
		return fmt.Errorf("%s has no entry with 3 of 3 alone for *%s*", t, command)
	case slices.Contains(f.diff, file):
		return fmt.Errorf("%s is declared in %s, which the stage changes", t, file)
	case wteModule+path.Dir(file) != t.pkg || !f.declares(file, t.name):
		return fmt.Errorf("%s is not declared in %s", t, file)
	}
	return nil
}

// noOwnFailure is (i), for every run on H.
func (f iwcFacts) noOwnFailure(b iwcBlock, committed time.Time) error {
	return b.judged(func(h iwcHost) error {
		var errs []error
		for command, rs := range map[string][]iwcRun{"Tests": h.tests, "Coverage": h.coverage} {
			if len(rs) == 0 || len(rs) > 3 {
				errs = append(errs, fmt.Errorf("%d *%s* runs on H, want one to three", len(rs), command))
			}
			for i, r := range rs {
				if err := f.runOK(b, h, command, r, i == len(rs)-1); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", r.label, err))
				}
				if start, err := time.Parse(time.RFC3339, r.start); err != nil || start.Before(committed) {
					errs = append(errs, fmt.Errorf("%s started at %s, before H's commit at %s (%v)", r.label, r.start, committed, err))
				}
			}
		}
		return errors.Join(errs...)
	})
}

func (f iwcFacts) runOK(b iwcBlock, h iwcHost, command string, r iwcRun, last bool) error {
	var errs []error
	quoted := map[string]bool{}
	launch, other := 0, 0
	for _, l := range r.out {
		if iwcRule(l) {
			errs = append(errs, fmt.Errorf("a failed rule: %q", l))
		}
		if m := iwcFailed.FindStringSubmatch(l); m != nil {
			quoted[m[1]] = true
		}
		if strings.Contains(l, "sandbox/launch-failed: wait for the stage") {
			launch++
		} else if iwcErrAt.MatchString(l) {
			other++
		}
		for _, p := range f.diff {
			if (r.exit != "0" || len(r.failing) > 0) && regexp.MustCompile(`(^|[^\w.-])`+regexp.QuoteMeta(path.Base(p))+`($|[^\w.-])`).MatchString(l) {
				errs = append(errs, fmt.Errorf("the failure names %s of the stage's diff: %q", p, l))
			}
		}
	}
	for _, t := range r.failing {
		if !quoted[t.name] {
			errs = append(errs, fmt.Errorf("the output quoted does not show that %s failed", t))
		}
		delete(quoted, t.name)
		if command == "Coverage" && !slices.Contains(f.packages, t.pkg) {
			continue // P-224 (3b) case 3: a run without a verdict
		}
		// Case 2, a load failure alone, only asks for another run.
		if err := f.outside(b, h, command, t); err != nil && (last || launch == 0 || other > 0) {
			errs = append(errs, err)
		}
	}
	for t := range quoted {
		errs = append(errs, fmt.Errorf("%s failed and the runs table does not name it", t))
	}
	return errors.Join(errs...)
}

// iwcRule is a line that fails a run whatever else it has.
func iwcRule(l string) bool {
	return strings.HasPrefix(l, "changed-coverage: FAILED:") || strings.Contains(l, "remove its CoverageDebt entry")
}

// setAside is the failing tests of changed packages in a command's last run, by
// package. Only the third run may have any, and then nothing else may have failed in
// it, in a package that the stage did not change either.
func (f iwcFacts) setAside(b iwcBlock, h iwcHost, command string, rs []iwcRun) (map[string][]string, error) {
	r, by := iwcLast(rs), map[string][]string{}
	var others []string
	for _, t := range r.failing {
		if !slices.Contains(f.packages, t.pkg) {
			others = append(others, t.String())
			continue
		}
		if err := f.outside(b, h, command, t); err != nil {
			return nil, err
		}
		by[t.pkg] = append(by[t.pkg], t.name)
	}
	if len(by) == 0 {
		return by, nil
	}
	if len(rs) != 3 {
		return nil, fmt.Errorf("%s has failing tests, and only a third run may set tests aside", r.label)
	}
	if i := slices.IndexFunc(r.out, iwcCut.MatchString); i >= 0 {
		return nil, fmt.Errorf("%s did not run every test: %q", r.label, r.out[i])
	}
	for _, l := range r.out {
		pkg := ""
		if m := wteNotRun.FindStringSubmatch(l); m != nil {
			pkg = m[1]
		} else if w := strings.Fields(l); len(w) > 1 && w[0] == "FAIL" {
			pkg = w[1]
		}
		if pkg != "" && len(by[pkg]) == 0 {
			others = append(others, l)
		}
	}
	if len(others) > 0 {
		return nil, fmt.Errorf("%s sets tests aside, and more than those failed: %q", r.label, others)
	}
	return by, nil
}

// testsOK is (ii) but for the named tests.
func (f iwcFacts) testsOK(b iwcBlock) error {
	return b.judged(func(h iwcHost) error {
		r := iwcLast(h.tests)
		aside, err := f.setAside(b, h, "Tests", h.tests)
		errs := []error{err}
		if want := map[bool]string{true: "0", false: "1"}[len(aside) == 0]; r.exit != want {
			errs = append(errs, fmt.Errorf("the last Tests run exits %q, want %s", r.exit, want))
		}
		for _, l := range r.out {
			if w := strings.Fields(l); len(w) > 1 && w[0] == "FAIL" && len(aside[w[1]]) == 0 {
				errs = append(errs, fmt.Errorf("the last Tests run has %q", l))
			}
		}
		for _, p := range f.packages {
			if f.tests[h.goos][p] && len(aside[p]) == 0 && !slices.ContainsFunc(r.out, func(l string) bool { return iwcOK(l, p) }) {
				errs = append(errs, fmt.Errorf("no ok line for %s", p))
			}
		}
		return errors.Join(errs...)
	})
}

func (f iwcFacts) passes(b iwcBlock, tests []string) error {
	return b.judged(func(h iwcHost) error {
		return f.testPasses(wteHostProof{tests: []wteRun{iwcLast(h.tests).wteRun}}, tests)
	})
}

// coverageOK is (iii). It leaves the exit code out: the lines count whatever it is.
func (f iwcFacts) coverageOK(b iwcBlock) error {
	return b.judged(func(h iwcHost) error {
		aside, err := f.setAside(b, h, "Coverage", h.coverage)
		errs := []error{err}
		binaries := map[string]bool{}
		for _, l := range f.failures(iwcLast(h.coverage).out) {
			m := wteNotRun.FindStringSubmatch(l)
			if iwcRule(l) || m == nil || len(aside[m[1]]) == 0 {
				errs = append(errs, fmt.Errorf("the last Coverage run has %q", l))
				continue
			}
			binaries[m[1]] = true
		}
		var want []string
		for p, names := range aside {
			if !binaries[p] {
				errs = append(errs, fmt.Errorf("no line says that the test binary of %s failed", p))
			}
			for _, n := range names {
				want = append(want, iwcTest{p, n}.String())
			}
		}
		if len(want) == 0 {
			want = []string{"none"}
		}
		own := strings.Split(h.own, ", ")
		slices.Sort(own)
		slices.Sort(want)
		if !slices.Equal(own, want) {
			errs = append(errs, fmt.Errorf("own failures: %q, want %q", own, want))
		}
		return errors.Join(errs...)
	})
}

// figuresOK is (iv). P-242 (4)'s exemption and P-224 (3b) case 3 both ask for a
// fallback run only after the third Coverage run; the stage had no run without a
// verdict on an earlier head, which would leave fewer.
func (f iwcFacts) figuresOK(b iwcBlock) error {
	return b.judged(func(h iwcHost) error {
		last := iwcLast(h.coverage)
		none, under := f.missing(h.goos, last.out)
		errs := []error{under}
		if len(none) > 0 && len(h.coverage) != 3 {
			return errors.Join(under, fmt.Errorf("no figure for %v after %d Coverage runs, and a fallback run needs three", none, len(h.coverage)))
		}
		for i := 1; i < len(h.coverage); i++ {
			before := h.coverage[i-1].out
			if n, _ := f.missing(h.goos, before); len(n) > 0 && len(f.failures(before)) == 0 && h.coverage[i].limit != "180m" {
				errs = append(errs, fmt.Errorf("%s follows a run without a verdict and does not show --limit 180m", h.coverage[i].label))
			}
		}
		skip := map[string][]string{}
		for command, rs := range map[string][]iwcRun{"Tests": h.tests, "Coverage": h.coverage} {
			aside, _ := f.setAside(b, h, command, rs) // judged in (ii) and (iii)
			for p, names := range aside {
				skip[p] = append(skip[p], names...)
			}
		}
		ran := map[string]bool{}
		for _, r := range h.fallback {
			ran[r.pkg] = true
			if r.exit != "0" || r.total == 0 || r.covered > r.total || r.covered*100 < wteFloor*r.total || r.start < last.end {
				errs = append(errs, fmt.Errorf("the fallback run of %s at %s exits %s with %d of %d statements", r.pkg, r.start, r.exit, r.covered, r.total))
			}
			if !slices.Contains(strings.Fields(r.command), "./"+strings.TrimPrefix(r.pkg, wteModule+"src/harness/")) || !strings.Contains(r.command, "-coverprofile=") {
				errs = append(errs, fmt.Errorf("%q is no own-test run of %s", r.command, r.pkg))
			}
			for _, n := range skip[r.pkg] {
				if _, s, ok := strings.Cut(r.command, "-skip "); !ok || !strings.Contains(s, n) {
					errs = append(errs, fmt.Errorf("%q does not skip %s", r.command, n))
				}
			}
		}
		for _, p := range none {
			if !ran[p] {
				errs = append(errs, fmt.Errorf("neither a figure nor a fallback run of %s", p))
			}
		}
		return errors.Join(errs...)
	})
}

// windows settles which of the two cases holds: the record counts for iwcFirst alone,
// and a later H needs runs of its own there, which judged then asks for.
func (s *iwcState) windows(first string) {
	g, h := iwcSuite.pr, s.proof.h
	if first != iwcFirst {
		s.tb.Fatalf("the feature names %s, P-242 (2) names %s", first, iwcFirst)
	}
	if h == iwcFirst {
		s.must(s.facts.recordOK(hrdMust(g.git("diff", "--numstat", iwcRecorded, h, "--", ".", ":(exclude)docs")), s.record))
		s.tb.Logf("case (a): the lane record's lines")
		return
	}
	hrdMust(g.git("merge-base", "--is-ancestor", iwcFirst, h))
	s.tb.Logf("case (b): runs on H")
}

func (s *iwcState) committedAt() time.Time {
	return hrdMust(time.Parse(time.RFC3339, strings.TrimSpace(hrdMust(iwcSuite.pr.git("show", "-s", "--format=%cI", s.proof.h)))))
}

// ---- no lane file after iteration 20 (P-242 (1)) ----

func (s *iwcState) readLanes(after string) {
	g := iwcSuite.pr
	cs := mcrLines(hrdMust(g.git("log", "--first-parent", "--no-merges", "--format=%H", after+".."+g.head)))
	if len(cs) == 0 {
		s.tb.Fatalf("no commit follows %s", after)
	}
	for _, c := range cs {
		s.lanes = append(s.lanes, mcrLines(hrdMust(g.git("diff", "--name-only", c+"~1", c, "--", iwcRuns)))...)
	}
	for _, l := range mcrLines(hrdMust(g.git("show", g.head+":"+wteRecord))) {
		if strings.HasPrefix(l, "| 54.2 | DH-D-XFORGE-2 |") || strings.HasPrefix(l, "| 54.8 | DH-D-SUBAGENT-10 |") {
			s.rows = append(s.rows, l)
		}
	}
	if len(s.rows) != 2 {
		s.tb.Fatalf("%s has %d of the rows 54.2 and 54.8", wteRecord, len(s.rows))
	}
}

// iwcRowOK takes "the Stage 7.2 branch", which is no claim about records.
func iwcRowOK(row string) error {
	if !strings.Contains(row, "two-lane proof of this code is Stage 7.5's records") || strings.Contains(row, "Stage 7.2's") {
		return fmt.Errorf("the row does not name Stage 7.5's records alone as the two-lane proof: %s", row)
	}
	return nil
}

// ---- godog ----

func InitializeScenario_worktrees_and_code_host_status_isolated_worktree_child(ctx *godog.ScenarioContext) {
	s := &iwcState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if iwcSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = iwcState{wteState: wteState{tb: &mapcTB{TB: iwcSuite.t}}}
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
	(&mcrTrace{}).register(ctx, iwcSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}

	step("a scratch repository made by git init, with the user's own uncommitted changes", s.userRepo)
	step1(`^a dsh host with x\.worktree\.service and a target with "([^"]*)"$`, s.dsh)
	step(`the parent delegates to the target, the child edits "a.txt" and the run settles`, s.delegate)
	step1(`^subagent/settled says "([^"]*)" and names a new branch and its checkout$`, s.settles)
	step("the child's edit is in that checkout only, and no branch has moved", s.edited)
	step("once the user commits that checkout, the edit is on that branch only", s.committed)
	step("the user's checkout, its status, HEAD and branch are unchanged", s.unchangedTree)

	step(`an isolated child that has edited "a.txt" and is still at work`, s.atWork)
	step("the parent cancels it", s.cancels)
	step1(`^the child's worktree is released, kept as "([^"]*)" for its unsaved edit$`, s.released)
	step("the user can remove that checkout and its branch, and nothing else is left", s.removable)

	step("a workspace that is not a Git repository", s.plainWorkspace)
	step("the parent delegates to the target", s.delegate)
	step1(`^the call fails with "([^"]*)"$`, s.refused)
	step("no child was started, and the workspace is unchanged", s.noChild)

	step("this stage's pull request #972, read with gh, with origin/main and the PR head fetched", s.readPR)
	step(`its latest "No-lane proof (P-242)" block, which names H`, s.readProof)
	step1(`^the packages H changes, the commits after H and the lane record "([^"]*)" are read from git$`, s.readProofGit)
	judge := func(text string, f func() error) { step(text, func() { s.must(f()) }) }
	judge("the block names H's merge base and tests the packages H changes, and it calls no lane record qualifying", func() error { return s.proof.namesOK(s.facts) })
	judge("every commit after H is a clean merge of main or changes only files under docs/", func() error { return wteAfterOK(s.after) })
	step1(`^for Windows the lane record's lines count only when H is "([0-9a-f]{40})", and a later H needs the runs that WSL needs$`, s.windows)
	judge("no run on H has a failure of the stage's own, and each started after H was committed", func() error { return s.facts.noOwnFailure(s.proof, s.committedAt()) })
	judge("the last Tests run on H exits 0 with an ok line for every changed package that has tests, but for tests P-242 (4) sets aside", func() error { return s.facts.testsOK(s.proof) })
	ctx.Step(`^the last Tests run on H shows a PASS line for each of these tests:$`, func(tab *godog.Table) error {
		var names []string
		for _, r := range tab.Rows {
			names = append(names, r.Cells[0].Value)
		}
		return s.run(func() { s.must(s.facts.passes(s.proof, names)) })
	})
	judge(`the last Coverage run on H shows no failed rule, no paid-off pin and no failed test binary of a changed package but for tests set aside there, which "own failures:" names`, func() error { return s.facts.coverageOK(s.proof) })
	judge("every changed package that has statements has a figure of 85 or more in that run, or a fallback run whose counts reach 85%", func() error { return s.facts.figuresOK(s.proof) })

	step1(`^the PR's own commits after "([^"]*)" and rows 54\.2 and 54\.8 of its evidence record are read from git$`, s.readLanes)
	step(`none of those commits changes a file under "`+iwcRuns+`"`, func() {
		if len(s.lanes) != 0 {
			s.tb.Fatalf("lane files changed: %v", s.lanes)
		}
	})
	step("both rows name Stage 7.5's records as the two-lane proof, and neither names Stage 7.2's", func() {
		for _, r := range s.rows {
			s.must(iwcRowOK(r))
		}
	})
}

func TestE2E_worktrees_and_code_host_status_isolated_worktree_child(t *testing.T) {
	kw, err := mcrKeywords(iwcFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	iwcSuite.t, iwcSuite.kw, iwcSuite.pr = t, kw, nil
	t.Cleanup(func() { iwcSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "worktrees_and_code_host_status_isolated_worktree_child",
		ScenarioInitializer: InitializeScenario_worktrees_and_code_host_status_isolated_worktree_child,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{iwcFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the isolated worktree child scenarios failed")
	}
}

// ---- what the judges must take and refuse ----

const (
	iwcH      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	iwcWT     = iwcInternal + "x/worktree"
	iwcKill   = "src/harness/internal/x/worktree/process_test.go"
	iwcTable  = "| Run on H | Start (UTC) | End (UTC) | Exit | Reason | Failing tests |\n| --- | --- | --- | --- | --- | --- |\n"
	iwcAlone  = "\n### Other failures seen (P-194)\n\n| WSL | `" + iwcH + "` | *Tests* | `x/worktree` | `TestKill` | `" + iwcKill + "` | 3 of 3 |\n| WSL | `" + iwcH + "` | *Coverage* | `x/worktree` | `TestKill` | `" + iwcKill + "` | 3 of 3 |\n"
	iwcPassed = "7: --- PASS: TestChild (0.10s)\n8: ok  \t" + iwcInternal + "delegate/subagent\t3.1s\n"
	iwcSub    = "3: changed-coverage: " + iwcInternal + "delegate/subagent 86.0% floor 85 complete\n"
	iwcFig    = "4: changed-coverage: " + iwcWT + " 91.0% floor 85 complete\n"
)

// iwcRunsOf writes a command's rows from 21:00Z or 23:00Z on, and the outputs, one a
// run. A run whose output has "TestKill (" failed with it.
func iwcRunsOf(command, hour string, outs ...string) (rows, quotes string) {
	for i, o := range outs {
		exit, failing, limit := "0", "none", ""
		if strings.Contains(o, "TestKill (") {
			exit, failing = "1", "x/worktree: TestKill"
		}
		if strings.Contains(o, "TestOther (") {
			failing += ", x/other: TestOther"
		}
		if i > 0 && command == "Coverage" {
			limit = ", `--limit 180m`"
		}
		rows += fmt.Sprintf("| *%s*, run %d%s | 2026-12-26T%s:%d0:00Z | 2026-12-26T%s:%d5:00Z | %s | run | `failing tests: %s` |\n", command, i+1, limit, hour, i, hour, i, exit, failing)
		quotes += fmt.Sprintf("\n*%s*, run %d, WSL:\n\n```text\n%s```\n", command, i+1, o)
	}
	return rows, quotes
}

// iwcProof is a description whose WSL runs have the outputs given.
func iwcProof(tests, coverage []string, more, own string) string {
	clean := func(name, more, own string, tests, coverage []string) string {
		tr, tq := iwcRunsOf("Tests", "21", tests...)
		cr, cq := iwcRunsOf("Coverage", "23", coverage...)
		return "### " + name + "\n\n" + iwcTable + tr + cr + more + tq + cq + "\n`own failures: " + own + "`\n\n"
	}
	good := []string{iwcPassed + "9: ok  \t" + iwcWT + "\t3.1s\n"}
	if tests == nil {
		tests = good
	}
	if coverage == nil {
		coverage = []string{iwcSub + iwcFig}
	}
	return "## No-lane proof (P-242)\n\n- H: `" + strings.Repeat("1", 40) + "`\n\n## No-lane proof (P-242), after the merge\n\n- H: `" + iwcH + "`\n- Merge base with `origin/main`: `" + strings.Repeat("b", 40) + "`\n" +
		"- *Tests*, in `src/harness`: `go test -tags= -race -v ./internal/delegate/subagent ./internal/x/worktree`\n\nNo lane record qualifies.\n\n" +
		clean("Windows", "", "none", good, []string{iwcSub + iwcFig}) + clean("WSL", more, own, tests, coverage) + iwcAlone + "\n## Lanes\n"
}

func iwcJudge(desc string) error {
	b, err := iwcParse(desc)
	if err != nil {
		return err
	}
	sub := iwcInternal + "delegate/subagent"
	has := map[string]bool{sub: true, iwcWT: true}
	f := iwcFacts{
		wteFacts: wteFacts{base: strings.Repeat("b", 40), packages: []string{sub, iwcWT}, code: map[string]bool{sub + "@linux": true, sub + "@windows": true, iwcWT + "@linux": true, iwcWT + "@windows": true}},
		tests:    map[string]map[string]bool{"linux": has, "windows": has},
		diff:     []string{"src/harness/internal/x/worktree/child.go", "src/harness/internal/x/worktree/child_test.go"},
		declares: func(file, test string) bool { return file == iwcKill && test == "TestKill" },
	}
	return errors.Join(b.namesOK(f), f.noOwnFailure(b, time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)), f.testsOK(b),
		f.passes(b, []string{"TestChild"}), f.coverageOK(b), f.figuresOK(b))
}

func TestIwcTheProofIsJudgedByP242(t *testing.T) {
	const (
		failT = "5:     process_test.go:88: launch took 6s\n6: --- FAIL: TestKill (6.00s)\n" + iwcPassed + "9: FAIL\t" + iwcWT + "\t9.1s\n10: FAIL\n"
		failC = iwcSub + "5:     process_test.go:88: launch took 6s\n6: --- FAIL: TestKill (6.00s)\n7: changed-coverage: " + iwcWT + " not judged (test binary " + iwcWT + ".test failed)\n"
		noFig = iwcSub + "5: changed-coverage: " + iwcWT + " not judged (the limit)\n"
		fb    = "| *Fallback*: `x/worktree` | 2026-12-26T23:30:00Z | 2026-12-26T23:35:00Z | 0 | 85 / 100 | `go test -tags= -count=1 -coverprofile=/tmp/p -skip '^TestKill$' ./internal/x/worktree` |\n"
		kill  = "x/worktree: TestKill"
	)
	okT := iwcPassed + "9: ok  \t" + iwcWT + "\t3.1s\n"
	plain := iwcProof(nil, nil, "", "none")
	asideT := iwcProof([]string{failT, failT, failT}, nil, "", "none")
	asideC := iwcProof(nil, []string{failC, failC, failC}, fb, kill)
	noVerdict := iwcProof(nil, []string{noFig, noFig, noFig}, fb, "none")
	repeated := iwcProof([]string{failT, okT}, []string{failC, iwcSub + iwcFig}, "", "none")
	load := iwcProof([]string{strings.Replace(failT, "launch took 6s", "sandbox/launch-failed: wait for the stage", 1), okT}, nil, "", "none")
	noEntry := func(s, command string) string {
		return strings.Replace(s, "` | *"+command+"* | `x/worktree`", "` | *"+command+"* | `x/other`", 1)
	}
	for name, s := range map[string]string{
		"clean runs": plain, "tests set aside in Tests": asideT, "tests set aside in Coverage": asideC,
		"no verdict three times": noVerdict, "an outside failure, then a pass": repeated, "a load failure, then a pass": noEntry(load, "Tests"),
	} {
		if err := iwcJudge(s); err != nil {
			t.Fatalf("%s: the proof is refused: %v", name, err)
		}
	}
	// Each case spoils the last match only, which is WSL's where both hosts have it.
	for _, c := range []struct{ name, in, old, new string }{
		{"a record called qualifying", plain, "No lane record qualifies.", "The Windows record qualifies."},
		{"another merge base", plain, strings.Repeat("b", 40), strings.Repeat("c", 40)},
		{"a changed package not tested", plain, "./internal/x/worktree`", "./internal/x/other`"},
		{"no WSL section", plain, "### WSL", "### Elsewhere"},
		{"no WSL runs", iwcProof([]string{}, nil, "", "none"), "", ""},
		{"a run before H", plain, "| 2026-12-26T21:00:00Z |", "| 2026-12-26T19:00:00Z |"},
		{"a failing Tests run", plain, "21:05:00Z | 0 |", "21:05:00Z | 1 |"},
		{"no ok line", plain, "9: ok ", "9: ?"},
		{"no PASS line", plain, "PASS: TestChild (", "PASS: TestChildren ("},
		{"a figure under the floor", plain, "91.0%", "84.9%"},
		{"a failed rule", plain, iwcFig, iwcFig + "changed-coverage: FAILED: x\n"},
		{"a paid-off pin", plain, iwcFig, iwcFig + "x: 86% reaches 85%; remove its CoverageDebt entry\n"},
		{"a failed binary not explained", plain, iwcFig, iwcFig + "not judged (test binary " + iwcWT + ".test failed)\n"},
		{"an own failure not in the run", plain, "own failures: none", "own failures: " + kill},
		{"a fourth run", iwcProof([]string{okT, okT, okT, okT}, nil, "", "none"), "", ""},

		{"Tests set aside in the second run", iwcProof([]string{failT, failT}, nil, "", "none"), "", ""},
		{"Tests set aside without an entry", noEntry(asideT, "Tests"), "", ""},
		{"Tests set aside after 2 of 3 alone", strings.Replace(asideT, "3 of 3", "2 of 3", 1), "", ""},
		{"Tests set aside on another H", strings.Replace(asideT, "| WSL | `"+iwcH, "| WSL | `"+strings.Repeat("1", 40), 1), "", ""},
		{"a test the stage changes set aside", strings.Replace(asideT, "process_test.go` |", "child_test.go` |", 1), "", ""},
		{"a failure that names the stage's file", asideT, "process_test.go:88", "child.go:88"},
		{"a time-out", asideT, "10: FAIL", "10: panic: test timed out after 30m0s"},
		{"a second failing test, not named", asideT, "10: FAIL", "10: --- FAIL: TestOther (0.1s)"},
		{"another package failed", asideT, "10: FAIL", "10: FAIL\t" + iwcInternal + "delegate/subagent\t1s"},
		{"a test set aside in Tests on the own failures line", asideT, "own failures: none", "own failures: " + kill},

		{"Coverage set aside without an entry", noEntry(asideC, "Coverage"), "", ""},
		{"Coverage set aside, own failures none", asideC, "own failures: " + kill, "own failures: none"},
		{"Coverage set aside in the second run", iwcProof(nil, []string{failC, failC}, fb, kill), "", ""},
		{"Coverage set aside beside a test of an unchanged package", iwcProof(nil, []string{failC, failC, "1: --- FAIL: TestOther (0.10s)\n" + failC}, fb, kill), "", ""},
		{"Coverage set aside beside a failed binary of an unchanged package", asideC, "7: changed-coverage: ", "7: changed-coverage: " + iwcInternal + "world/sandbox not judged (test binary " + iwcInternal + "x/other.test failed)\n8: changed-coverage: "},
		{"no fallback run", iwcProof(nil, []string{failC, failC, failC}, "", kill), "", ""},
		{"a fallback run that failed", asideC, "| 0 | 85 / 100", "| 1 | 85 / 100"},
		{"a fallback run under the floor", asideC, "85 / 100", "849 / 1000"},
		{"a fallback run with a percentage only", asideC, "85 / 100", "85.0%"},
		{"a fallback run without an exit code", asideC, "| 0 | 85 / 100", "| | 85 / 100"},
		{"a fallback run before the last Coverage run", asideC, "2026-12-26T23:30", "2026-12-26T22:30"},
		{"a fallback run of another package", asideC, "./internal/x/worktree` |", "./internal/x` |"},
		{"a fallback run with the set-aside test", asideC, " -skip '^TestKill$'", ""},
		{"a fallback run after two runs", iwcProof(nil, []string{noFig, noFig}, fb, "none"), "", ""},
		{"a repeat with the short limit", noVerdict, "`--limit 180m`", "`--limit 90m`"},
		{"an own failure before a pass", noEntry(repeated, "Tests"), "", ""},
		{"an earlier run not quoted", repeated, "*Tests*, run 1, WSL:", "*Tests*, run 1, WSL"},
	} {
		s := c.in
		if c.old != "" {
			i := strings.LastIndex(s, c.old)
			if i < 0 {
				t.Fatalf("%s: the sample has no %q", c.name, c.old)
			}
			s = s[:i] + c.new + s[i+len(c.old):]
		}
		if iwcJudge(s) == nil {
			t.Errorf("%s: the proof is accepted", c.name)
		}
	}
}

func TestIwcTheWindowsRecordCountsForOneCommit(t *testing.T) {
	const numstat = "0\t1\ttools/harness-gate/coverage.go\n"
	record := "commit: " + iwcRecorded + "\nok  \t" + iwcWT + "\t390.7s\nharness-gate: PASS test (21m42.222s)\n"
	for _, p := range iwcFigures {
		record += "coverage: " + iwcInternal + p + " 86.1%\n"
	}
	f := iwcFacts{wteFacts: wteFacts{packages: []string{iwcWT}}, tests: map[string]map[string]bool{"windows": {iwcWT: true}}}
	if err := f.recordOK(numstat, record); err != nil {
		t.Fatal(err)
	}
	if f.recordOK(numstat+"1\t1\tsrc/harness/x.go\n", record) == nil {
		t.Error("the record is taken for changed code")
	}
	for _, c := range [][2]string{{"commit: fe0d75e8", "commit: a87c00a5"}, {"PASS test ", "FAIL test "}, {"ok  \t", "FAIL\t"}, {"86.1%", "84.9%"}, {"coverage: " + iwcWT, "seen: " + iwcWT}} {
		if f.recordOK(numstat, strings.Replace(record, c[0], c[1], 1)) == nil {
			t.Errorf("the record is taken with %q", c[1])
		}
	}
	// Without a run of its own, Windows stands on iwcFirst and on no later H.
	win := iwcHost{name: "Windows", goos: "windows"}
	for h, want := range map[string]bool{iwcFirst: true, iwcH: false} {
		if err := (iwcFacts{}).noOwnFailure(iwcBlock{h: h, hosts: []iwcHost{win}}, time.Time{}); (err == nil) != want {
			t.Errorf("H %s without Windows runs: %v", h, err)
		}
	}
}

func TestIwcOnlyStage75IsTheTwoLaneProof(t *testing.T) {
	for _, row := range []string{"| 54.2 | the two-lane proof of this code is Stage 7.2's records", "| 54.8 | the two-lane proof of this code is Stage 7.5's records and Stage 7.2's"} {
		if iwcRowOK(row) == nil {
			t.Errorf("the row is accepted: %s", row)
		}
	}
}
