//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	// The event types dsh declares, so the reader of its session log knows them.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Stage 7.1 (C208, P-224): the e2e suite of x.worktree. Every name here has the
// prefix wte. The scenario TB is the mapc suite's; the step trace and the P-87 (3)
// reader of a PR description are the mcr suite's.

const (
	wteFeature = "worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup.feature"
	wteBranch  = "ws/harness-DSH-M5/phase-worktrees-and-code-host-status-stage-worktree-enter-exit-and-owned-cleanup"
	wteModule  = "github.com/smartpcr/agent-plugin/"
	wteRecord  = "docs/stories/harness-DSH-M5/evidence/DH-S-54.md"
	wteFloor   = 85

	wteMergedHeading = "## No-lane proof (P-224), after the merge"
	wteWait          = 2 * time.Minute
)

var wteSuite struct {
	t  *testing.T
	kw map[string][]string
	// gh reads the PR; set on first use, so that the Git rows need no gh.
	pr     *mcrSuite
	squash string // the PR's squash commit, once it has merged
}

var wteBg = context.Background()

type wteState struct {
	tb   *mapcTB
	repo string
	l    home.Layout
	host *wteHost
	h    session.Handle

	head, branch, status string
	made, kept           worktree.Payload

	// The killed host.
	model   *wteModel
	hold    string
	command string
	id      session.ID
	proc    *launcher.Host
	op      worktree.Op
	mine    string

	// The pull request.
	block   wteBlock
	hrepo   *mcrSuite // the repository that has H
	e2eHead string    // the head of the e2e stage's PR, once it has one
	facts   wteFacts
	after   []wteCommit
	runs    string
	row     string
}

func (s *wteState) must(err error) {
	if err != nil {
		s.tb.Fatal(err)
	}
}

// run is a step's body: a failure it records, or an error hrdMust meets, is the
// step's error.
func (s *wteState) run(f func()) (err error) {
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

func wteExists(p string) bool { _, err := os.Lstat(p); return err == nil }

// ---- Git ----

// git runs the user's Git in dir.
func (s *wteState) git(dir string, args ...string) string {
	path, err := exec.LookPath("git")
	if err != nil {
		s.tb.Fatalf("fail (preflight: git): %v", err)
	}
	ctx, cancel := context.WithTimeout(wteBg, wteWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Dir = dir
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		s.tb.Fatalf("git %v: %v %s", args, err, errb.String())
	}
	return strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n"))
}

func (s *wteState) branches() []string {
	return strings.Fields(s.git(s.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"))
}

// registered is the branch Git has checked out in the worktree at dir, "" for none.
func (s *wteState) registered(dir string) string {
	for _, e := range strings.Split(s.git(s.repo, "worktree", "list", "--porcelain"), "\n\n") {
		at, rest, _ := strings.Cut(e, "\n")
		if p := filepath.FromSlash(strings.TrimPrefix(at, "worktree ")); workdir.Resolved(p) == workdir.Resolved(dir) {
			_, b, _ := strings.Cut(rest, "branch refs/heads/")
			return b
		}
	}
	return ""
}

func (s *wteState) pool(name string) string {
	return filepath.Join(s.repo, ".agents", "worktrees", name)
}

func (s *wteState) scratch() {
	s.repo = hrdMust(filepath.EvalSymlinks(s.tb.TempDir()))
	s.git(s.repo, "init", "-q")
	temphome.Write(s.tb, filepath.Join(s.repo, "a.txt"), "one\n")
	s.git(s.repo, "add", "-A")
	s.git(s.repo, "commit", "-q", "-m", "first")
}

func (s *wteState) scratchWithChange() {
	s.scratch()
	temphome.Write(s.tb, filepath.Join(s.repo, "mine.txt"), "the user's own change\n")
	s.head, s.branch, s.status = s.git(s.repo, "rev-parse", "HEAD"), s.git(s.repo, "symbolic-ref", "HEAD"), s.git(s.repo, "status", "--porcelain")
	if s.status != "?? mine.txt" {
		s.tb.Fatalf("the scratch repository's status is %q", s.status)
	}
}

func (s *wteState) scratchWithWorktree() {
	s.scratch()
	s.mine = filepath.Join(hrdMust(filepath.EvalSymlinks(s.tb.TempDir())), "mine")
	s.git(s.repo, "worktree", "add", "-q", "-b", "mine", s.mine)
	temphome.Write(s.tb, filepath.Join(s.mine, "a.txt"), "the user's edit\n")
}

// ---- one host in this process ----

// wteHost is a host with the session services and the x.worktree.service
// component, whose own listener cleans up after a deleted session.
type wteHost struct {
	svc   session.Service
	wd    *workdir.Service
	wt    worktree.Service
	close func()
}

func (s *wteState) open() *wteHost {
	st := hrdMust(sqlite.OpenHome(wteBg, s.l))
	root := cordis.New()
	root.Loggers().ClearExporters()
	h := &wteHost{close: sync.OnceFunc(func() {
		root.Dispose()
		if err := st.Close(wteBg); err != nil {
			s.tb.Errorf("closing the store: %v", err)
		}
	})}
	s.tb.Cleanup(h.close)
	provided := func(_ any, err error) { s.must(err) }
	reg := views.New()
	provided(views.Key.Provide(root, reg))
	provided(session.StoreKey.Provide(root, st))
	provided(fs.Key.Provide(root, fs.FS(local.New())))
	s.must(hrdMust(root.Use(workdir.Component, cordis.None{})).Wait())
	h.wd = hrdMust(workdir.ServiceKey.Get(root))
	h.svc = session.NewService(root, st, session.Config{Folder: reg})
	provided(session.Key.Provide(root, h.svc))
	provided(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: h.wd})))
	provided(sandbox.ServiceKey.Provide(root, sandbox.Service(mapcTrusted{})))
	s.must(hrdMust(root.Use(worktree.Component, worktree.Config{})).Wait())
	h.wt = hrdMust(worktree.Key.Get(root))
	return h
}

func (s *wteState) mounted() {
	s.l = temphome.New(s.tb)
	s.host = s.open()
	s.h = hrdMust(s.host.svc.Create(wteBg, nil, session.CreateOptions{Header: session.Header{Cwd: s.repo}, Scope: scope.Key{}}))
	hrdMust(s.host.wd.Attach(wteBg, s.h, nil))
	s.isAt("the new session", s.repo)
}

func (s *wteState) isAt(what, dir string) {
	got := hrdMust(hrdMust(s.host.wd.Access(s.h.ID())).Path())
	if workdir.Resolved(got) != workdir.Resolved(dir) {
		s.tb.Fatalf("%s is at %s, want %s", what, got, dir)
	}
}

// ---- Enter and exit restore the tree ----

func (s *wteState) enter(name string) {
	s.made = hrdMust(s.host.wt.Create(wteBg, s.h.ID(), worktree.CreateRequest{Name: name}))
}

func (s *wteState) listed(branch string) {
	if got := s.registered(s.made.Path); got != branch || s.made.Path != s.pool("feature") {
		s.tb.Fatalf("git worktree list has %q at %s, want %s", got, s.made.Path, branch)
	}
	s.isAt("the session", s.made.Path)
	if b := hrdMust(os.ReadFile(filepath.Join(s.made.Path, "a.txt"))); string(b) != "one\n" {
		s.tb.Fatalf("the worktree's a.txt is %q", b)
	}
}

func (s *wteState) commitAndExit() {
	temphome.Write(s.tb, filepath.Join(s.made.Path, "b.txt"), "two\n")
	s.git(s.made.Path, "add", "-A")
	s.git(s.made.Path, "commit", "-q", "-m", "in the worktree")
	hrdMust(s.host.wt.Exit(wteBg, s.h.ID()))
}

func (s *wteState) unchanged() {
	if g := s.git(s.repo, "rev-parse", "HEAD"); g != s.head {
		s.tb.Errorf("HEAD moved from %s to %s", s.head, g)
	}
	if g := s.git(s.repo, "symbolic-ref", "HEAD"); g != s.branch {
		s.tb.Errorf("the checkout moved from %s to %s", s.branch, g)
	}
	if g := s.git(s.repo, "status", "--porcelain"); g != s.status {
		s.tb.Errorf("the status is %q, was %q", g, s.status)
	}
	if b := hrdMust(os.ReadFile(filepath.Join(s.repo, "mine.txt"))); string(b) != "the user's own change\n" || wteExists(filepath.Join(s.repo, "b.txt")) {
		s.tb.Errorf("the user's file is %q, and b.txt in the original checkout: %v", b, wteExists(filepath.Join(s.repo, "b.txt")))
	}
}

func (s *wteState) commitOn(branch string) {
	c := s.git(s.repo, "rev-parse", branch)
	if on := s.git(s.repo, "for-each-ref", "--format=%(refname:short)", "--contains", c, "refs/heads"); c == s.head || on != branch {
		s.tb.Fatalf("the commit %s (the original HEAD is %s) is on %q, want %s only", c, s.head, on, branch)
	}
}

// ---- Dirty worktree not removed ----

func (s *wteState) owns(clean, dirty string) {
	s.enter(clean)
	hrdMust(s.host.wt.Exit(wteBg, s.h.ID()))
	s.kept = s.made
	s.enter(dirty)
	s.made, s.kept = s.kept, s.made
	temphome.Write(s.tb, filepath.Join(s.kept.Path, "unsaved.txt"), "not committed\n")
}

// delete is a host's own order; the cleanup is the component's, on the event.
func (s *wteState) delete() {
	s.must(s.h.Close(wteBg))
	s.host.wd.Detach(s.h.ID())
	s.must(s.host.svc.Delete(wteBg, s.h.ID()))
}

func (s *wteState) removed(name string) {
	ctx, cancel := context.WithTimeout(wteBg, wteWait)
	defer cancel()
	// The cleanup drops its row last, so a branch it deletes is gone by then too.
	procwait.Until(ctx, s.tb, func() bool {
		return !wteExists(s.pool(name)) && !slices.ContainsFunc(hrdMust(s.host.wt.Pending(wteBg, s.h.ID())), func(o worktree.Op) bool { return o.Path == s.pool(name) })
	})
	if list := s.git(s.repo, "worktree", "list", "--porcelain"); s.registered(s.pool(name)) != "" {
		s.tb.Fatalf("the directory of %s is gone, but Git still lists its worktree:\n%s", name, list)
	}
	if got := s.branches(); !slices.Contains(got, s.made.Branch) {
		s.tb.Fatalf("the cleanup deleted the branch %s; the branches are %v", s.made.Branch, got)
	}
}

func (s *wteState) remains(name string) {
	b, err := os.ReadFile(filepath.Join(s.pool(name), "unsaved.txt"))
	if err != nil || string(b) != "not committed\n" {
		s.tb.Fatalf("the uncommitted file is %q: %v", b, err)
	}
	if got := s.registered(s.pool(name)); got != s.kept.Branch || !slices.Contains(s.branches(), s.kept.Branch) {
		s.tb.Fatalf("the worktree is on %q, the branches are %v", got, s.branches())
	}
}

func (s *wteState) pendingOnly(name, reason string) {
	var ps []worktree.Op
	ctx, cancel := context.WithTimeout(wteBg, wteWait)
	defer cancel()
	err := procwait.Poll(ctx, func() bool {
		ps = hrdMust(s.host.wt.Pending(wteBg, s.h.ID()))
		return len(ps) == 1 && ps[0].State == worktree.Retained
	})
	if err != nil || ps[0].Path != s.pool(name) || ps[0].Reason != reason {
		s.tb.Fatalf("pending %+v (%v), want only %s retained as %s", ps, err, name, reason)
	}
	s.remains(name)
}

// ---- Kill mid-create is repairable ----

// wteHoldingGit is the gitCommand of the killed host: the lane's Git, except that
// a checkout waits while the file hold is beside the program, and says so in held.
const wteHoldingGit = `package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

func main() {
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	hold := filepath.Join(filepath.Dir(self), "hold")
	held := func() bool { _, err := os.Stat(hold); return err == nil }
	if slices.Contains(os.Args, "checkout") && held() {
		if err := os.WriteFile(filepath.Join(filepath.Dir(self), "held"), nil, 0o644); err != nil {
			panic(err)
		}
		for end := time.Now().Add(5 * time.Minute); held() && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
		}
		os.Exit(1)
	}
	cmd := exec.Command("git", os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var ee *exec.ExitError
	if err := cmd.Run(); errors.As(err, &ee) {
		os.Exit(ee.ExitCode())
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(127)
	}
}
`

// wteModel answers one request with the tool call set by next, others with text.
type wteModel struct {
	mu   sync.Mutex
	call string
	url  string
}

func (m *wteModel) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	call := m.call
	m.call = ""
	m.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	if call != "" {
		fmt.Fprintf(w, "event: tool\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"tool_calls\"}\n\n", call)
		return
	}
	fmt.Fprint(w, "event: text\ndata: {\"text\":\"ok\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
}

func (s *wteState) next(tool string, args map[string]string) {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.model.call = string(hrdMust(json.Marshal(map[string]any{"id": "call-" + tool, "name": tool, "args": args})))
}

// wteLayer mounts x.worktree over the holding Git, and the sleep tool, on the
// scripted route. The sandbox is open, so that every lane can start that Git.
const wteLayer = `- insert:
    - id: route
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
    - id: sleep
      name: tools.testkit-sleep
    - id: worktree.service
      name: x.worktree.service
      config: {gitCommand: %q}
    - id: worktree.tools
      name: x.worktree.tools
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
`

func (s *wteState) dshHost() {
	dir := s.tb.TempDir()
	src := filepath.Join(dir, "main.go")
	temphome.Write(s.tb, src, wteHoldingGit)
	s.command, s.hold = filepath.Join(dir, "git"), filepath.Join(dir, "hold")
	if runtime.GOOS == "windows" {
		s.command += ".exe"
	}
	build := exec.Command("go", "build", "-o", s.command, src)
	build.Dir, build.Env = dir, append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		s.tb.Fatalf("building the holding Git: %v\n%s", err, out)
	}
	// A new program's first start can be slow; the host gives it 5 s.
	if out, err := exec.Command(s.command, "version").CombinedOutput(); err != nil {
		s.tb.Fatalf("fail (preflight: git): %v\n%s", err, out)
	}

	s.model = &wteModel{}
	srv := httptest.NewServer(s.model)
	s.tb.Cleanup(srv.Close)
	s.model.url = srv.URL
	s.l = temphome.New(s.tb)
	temphome.Layer(s.tb, s.l.Root(), profile.Headless, fmt.Sprintf(wteLayer, s.model.url, s.command))
	dshbin.Path(s.tb, "testhook")
}

func (s *wteState) start(words ...string) {
	s.proc = launcher.Spawn(s.tb, launcher.Program{Argv: append([]string{dshbin.Path(s.tb, "testhook"), "--home", s.l.Root(), "headless"}, words...),
		Env: []string{"DSH_HOME=" + s.l.Root(), "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}, Dir: s.repo})
}

// await waits for fact, which must come true while the host still runs.
func (s *wteState) await(what string, fact func() bool) {
	if why := s.seen(what, fact); why != "" {
		s.tb.Fatalf("%s\nresults: %s", why, strings.Join(s.results(), "\n"))
	}
}

// seen is await that returns the failure, "" for none.
func (s *wteState) seen(what string, fact func() bool) string {
	ctx, cancel := context.WithTimeout(wteBg, wteWait)
	defer cancel()
	ended := func() bool {
		select {
		case <-s.proc.Process.Exited():
			return true
		default:
			return false
		}
	}
	if err := procwait.Poll(ctx, func() bool { return fact() || ended() }); err != nil || !fact() {
		return fmt.Sprintf("%s: never seen (host ended %v, %v):\n%s", what, ended(), err, s.proc.Stderr.String())
	}
	return ""
}

// results are the session's tool results, read once its host has ended.
func (s *wteState) results() []string {
	s.kill()
	st := hrdMust(sqlite.OpenHome(wteBg, s.l))
	defer func() { _ = st.Close(wteBg) }()
	rd := hrdMust(st.OpenRead(wteBg, string(s.id)))
	defer func() { _ = rd.Close(wteBg) }()
	var out []string
	for _, r := range hrdMust(rd.Read(wteBg, 0, 0, store.ReadOptions{})) {
		if r.Type == "tool/result" {
			out = append(out, r.Payload)
		}
	}
	return out
}

func (s *wteState) kill() {
	s.must(s.proc.Process.Kill())
	if !s.proc.Await(time.Minute) {
		s.tb.Fatal("the killed host did not exit")
	}
}

// resume runs do on the home as its only host, with the session open.
func (s *wteState) resume(do func()) {
	s.host = s.open()
	h, _, err := s.host.svc.Open(wteBg, nil, s.id, session.OpenOptions{})
	s.must(err)
	s.h = h
	hrdMust(s.host.wd.Attach(wteBg, h, nil))
	do()
	s.must(h.Close(wteBg))
	s.host.close()
}

var wteRunLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

// enteredBefore gives the session its first enter, which needs an approval that a
// run with nobody to ask does not get, so that dsh may enter by itself later.
func (s *wteState) enteredBefore() {
	s.start("say ok")
	if !s.proc.Await(wteWait) || s.proc.Process.ExitCode() != 0 {
		s.tb.Fatalf("the first run exited %d:\n%s", s.proc.Process.ExitCode(), s.proc.Stderr.String())
	}
	m := wteRunLine.FindStringSubmatch(s.proc.Stderr.String())
	if m == nil {
		s.tb.Fatalf("no run line:\n%s", s.proc.Stderr.String())
	}
	s.id = session.ID(m[1])
	s.resume(func() {
		s.enter("before")
		hrdMust(s.host.wt.Exit(wteBg, s.id))
	})
}

// wteLaunchLimit is dsh's error when a confined Git was not started within its 5 s
// limit. Each start runs the dsh binary again, which can take that long on a loaded
// Windows host. The limit stays; the enter is repeated (P-224 (3b) case 2).
const (
	wteLaunchLimit = "sandbox/launch-failed: wait for the stage"
	wteEnterTries  = 5
)

func (s *wteState) killedMidCreate(name string) {
	temphome.Write(s.tb, s.hold, "")
	// A Git that outlives its host ends before its directory is removed.
	s.tb.Cleanup(func() { _ = os.Remove(s.hold) })
	for try := 1; ; try++ {
		s.next("enter_worktree", map[string]string{"name": name})
		s.start("--session", string(s.id), "enter a worktree")
		why := s.seen("the checkout of the new worktree", func() bool { return wteExists(filepath.Join(filepath.Dir(s.hold), "held")) })
		if why == "" {
			break
		}
		// Each try before this one left one result.
		rs := s.results()
		if try == wteEnterTries || len(rs) != try || !strings.Contains(rs[try-1], wteLaunchLimit) {
			s.tb.Fatalf("try %d: %s\nresults: %s", try, why, strings.Join(rs, "\n"))
		}
		s.tb.Logf("try %d: a Git passed the 5 s launch limit; undone and repeated", try)
		s.undone(name)
	}
	s.kill()
}

// undone takes back what an enter that ended at the launch limit left of the
// worktree name, so that the next try starts as the first did.
func (s *wteState) undone(name string) {
	s.resume(func() {
		for _, op := range hrdMust(s.host.wt.Pending(wteBg, s.id)) {
			if op.Kind != worktree.KindCreate || op.Path != s.pool(name) {
				s.tb.Fatalf("a failed create of %s left %+v", name, op)
			}
			hrdMust(s.host.wt.Restore(wteBg, s.id, op.ID))
		}
	})
	if s.registered(s.pool(name)) != "" {
		s.git(s.repo, "worktree", "remove", s.pool(name))
	}
	if slices.Contains(s.branches(), "dsh-"+name) {
		s.git(s.repo, "branch", "-q", "-D", "dsh-"+name)
	}
	s.resume(func() {
		if ps := hrdMust(s.host.wt.Pending(wteBg, s.id)); len(ps) != 0 || wteExists(s.pool(name)) {
			s.tb.Fatalf("after the undo: pending %+v, directory %v", ps, wteExists(s.pool(name)))
		}
	})
}

func (s *wteState) leftEmpty(branch string) {
	dir := s.pool(strings.TrimPrefix(branch, "dsh-"))
	if !wteExists(dir) || wteExists(filepath.Join(dir, "a.txt")) || s.registered(dir) != branch || !slices.Contains(s.branches(), branch) {
		s.tb.Fatalf("directory %v, a.txt %v, on %q, branches %v; want an empty worktree on %s",
			wteExists(dir), wteExists(filepath.Join(dir, "a.txt")), s.registered(dir), s.branches(), branch)
	}
}

// restart keeps the next host up with the sleep tool until its sweep has reported.
func (s *wteState) restart() {
	s.next("testkit_sleep", map[string]string{})
	s.start("--session", string(s.id), "again")
	s.await("the uncertain create", func() bool { return strings.Contains(s.proc.Stderr.String(), "is uncertain") })
	s.kill()
}

func (s *wteState) reported(name string) {
	for _, l := range strings.Split(s.proc.Stderr.String(), "\n") {
		if strings.Contains(l, "a create of worktree") && strings.Contains(l, name) && strings.Contains(l, "is uncertain") && strings.Contains(l, "nothing was removed") {
			return
		}
	}
	s.tb.Fatalf("no line reports the create of %s as uncertain with nothing removed:\n%s", name, s.proc.Stderr.String())
}

func (s *wteState) pendingCreate(branch, state string) {
	s.resume(func() {
		ps := hrdMust(s.host.wt.Pending(wteBg, s.id))
		if len(ps) != 1 || ps[0].Kind != worktree.KindCreate || string(ps[0].State) != state || ps[0].Branch != branch {
			s.tb.Fatalf("pending %+v, want only the create of %s %s", ps, branch, state)
		}
		s.op = ps[0]
	})
}

func (s *wteState) nothingDeleted() {
	s.leftEmpty("dsh-crash")
	if !wteExists(s.pool("before")) || !slices.Contains(s.branches(), "dsh-before") {
		s.tb.Errorf("the session's other worktree: directory %v, branches %v", wteExists(s.pool("before")), s.branches())
	}
	s.mineUnchanged()
}

func (s *wteState) mineUnchanged() {
	b, err := os.ReadFile(filepath.Join(s.mine, "a.txt"))
	if err != nil || string(b) != "the user's edit\n" || s.registered(s.mine) != "mine" {
		s.tb.Errorf("the user's worktree holds %q (%v) on %q", b, err, s.registered(s.mine))
	}
}

func (s *wteState) restore() {
	s.resume(func() {
		if got := hrdMust(s.host.wt.Restore(wteBg, s.id, s.op.ID)); !got.Completed {
			s.tb.Fatalf("restore: %+v, want it completed", got)
		}
	})
}

func (s *wteState) complete(name, branch string) {
	b, err := os.ReadFile(filepath.Join(s.pool(name), "a.txt"))
	if err != nil || string(b) != "one\n" || s.registered(s.pool(name)) != branch {
		s.tb.Fatalf("the restored a.txt is %q (%v) on %q", b, err, s.registered(s.pool(name)))
	}
	if st := s.git(s.pool(name), "status", "--porcelain"); st != "" {
		s.tb.Errorf("the restored worktree is not clean: %s", st)
	}
	s.resume(func() {
		if ps := hrdMust(s.host.wt.Pending(wteBg, s.id)); len(ps) != 0 {
			s.tb.Errorf("pending after the restore: %+v", ps)
		}
	})
}

// ---- the pull request (P-224) ----

// readPR finds the stage's one PR. The checkout has its head and origin/main from
// before the test and is only read (P-231 (3b)).
func (s *wteState) readPR() {
	if wteSuite.pr != nil {
		return
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	pr := &mcrSuite{t: wteSuite.t, root: filepath.Clean(strings.TrimSpace(string(root)))}
	hrdMust(pr.gh("auth", "status"))
	var prs []struct {
		Number      int    `json:"number"`
		HeadRefOid  string `json:"headRefOid"`
		MergeCommit struct {
			Oid string `json:"oid"`
		} `json:"mergeCommit"`
	}
	out := hrdMust(pr.gh("pr", "list", "--repo", mcrSlug, "--head", wteBranch, "--state", "all", "--json", "number,headRefOid,mergeCommit"))
	s.must(json.Unmarshal([]byte(out), &prs))
	if len(prs) != 1 {
		s.tb.Fatalf("%s has %d PRs, want one", wteBranch, len(prs))
	}
	pr.pr, pr.head = prs[0].Number, prs[0].HeadRefOid
	if out := hrdMust(pr.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
		s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
	}
	need := []string{"refs/remotes/origin/main", pr.head}
	if oid := prs[0].MergeCommit.Oid; oid != "" {
		need = append(need, oid)
	}
	for _, c := range need {
		s.fetched(pr, c, fmt.Sprintf("main refs/pull/%d/head", pr.pr))
	}
	s.tb.Logf("PR #%d, head %s", pr.pr, pr.head)
	wteSuite.pr, wteSuite.squash = pr, prs[0].MergeCommit.Oid
}

// fetched reports a commit that the checkout does not have.
func (s *wteState) fetched(g *mcrSuite, commit, refs string) {
	if _, err := g.git("cat-file", "-e", commit+"^{commit}"); err != nil {
		s.tb.Fatalf("fail (preflight: service:repo-files): run git fetch origin %s before the test: %v", refs, err)
	}
}

func (s *wteState) readBlock() {
	b, err := wteParse(hrdMust(wteSuite.pr.description()), wteSuite.squash != "")
	s.must(err)
	s.block = b
	s.tb.Logf("block %q, H %s", b.heading, b.h)
}

// fetchH has H of a merged PR in a temporary repository, and finds the head of the
// e2e stage's PR when there is one. An H from before the merge is in the checkout.
func (s *wteState) fetchH() {
	g := wteSuite.pr
	s.hrepo = g
	if wteSuite.squash == "" {
		return
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	out := hrdMust(g.gh("pr", "list", "--repo", mcrSlug, "--head", wteBranch+"-e2e", "--state", "all", "--json", "number,headRefOid"))
	s.must(json.Unmarshal([]byte(out), &prs))
	if len(prs) > 1 {
		s.tb.Fatalf("%s-e2e has %d PRs, want at most one", wteBranch, len(prs))
	}
	if len(prs) == 1 {
		s.e2eHead = prs[0].HeadRefOid
		s.fetched(g, s.e2eHead, fmt.Sprintf("refs/pull/%d/head", prs[0].Number))
	}
	t, err := wteFetchH(g, s.block.h, g.head, s.block.merged, s.tb.TempDir())
	s.must(err)
	s.hrepo = t
	s.tb.Logf("H fetched from the bundle into %s; e2e PRs %v", t.root, prs)
}

// placeOfH judges where H stands: on the open PR's history, or on the merged head
// with the e2e stage carrying its files.
func (s *wteState) placeOfH() {
	g := wteSuite.pr
	if wteSuite.squash == "" {
		s.must(wteHeadOK(g, s.block.h, g.head))
		return
	}
	s.must(wteAfterMergeOK(g, s.hrepo, s.block.h, s.block.merged, g.head, wteSuite.squash))
	s.must(wteCarriedOK(g, s.hrepo, s.block.merged.files, s.e2eHead))
}

func (s *wteState) readGit() {
	f, err := wteReadFacts(s.hrepo, s.block.h)
	s.must(err)
	s.facts = f
	s.after, err = wteAfter(s.hrepo, "origin/main", s.block.h, wteSuite.pr.head)
	s.must(err)
	s.tb.Logf("%d changed packages, %d of them want a figure in WSL and %d on Windows; %d commits after H", len(f.packages), len(f.judged("linux")), len(f.judged("windows")), len(s.after))
}

func (s *wteState) hasR223(r string) {
	hrdMust(s.hrepo.git("merge-base", "--is-ancestor", r, s.block.h))
	if s.block.base != s.facts.base {
		s.tb.Fatalf("the block names the merge base %s, git says %s", s.block.base, s.facts.base)
	}
}

func (s *wteState) eachHost(judge func(wteHostProof) error) {
	for _, h := range s.block.hosts {
		if err := judge(h); err != nil {
			s.tb.Errorf("%s: %v", h.name, err)
		}
	}
}

// ---- the block ----

// wteHosts are the two hosts as the block names them, with their GOOS.
var wteHosts = [][2]string{{"WSL", "linux"}, {"Windows", "windows"}}

type wteCount struct{ covered, total int }

// atLeast compares the two shares by their counts, never by a rounded figure.
func (c wteCount) atLeast(covered, total int) bool {
	return c.total > 0 && total > 0 && c.covered*total >= covered*c.total
}

// wteRun is one row of the runs table with the output quoted for it.
type wteRun struct {
	label, limit, start, end, exit string
	quoted                         bool
	out                            []string
}

type wteHostProof struct {
	name, goos      string
	tests, coverage []wteRun // the runs on H, by start; never empty
	earlier         int      // Coverage runs without a verdict on the stage's earlier heads
	own             string   // what "own failures:" says
	ownTests        map[string]wteRun
	pins            map[string]wteCount
	bases           map[string]wteCount
}

func (h wteHostProof) lastTests() wteRun    { return h.tests[len(h.tests)-1] }
func (h wteHostProof) lastCoverage() wteRun { return h.coverage[len(h.coverage)-1] }

type wteBlock struct {
	heading, h, base string
	hosts            []wteHostProof
	merged           *wteAfterMerge // of a block after the merge
}

var (
	wteHeadLine = regexp.MustCompile("^- Head: `([0-9a-f]{40})`, merge base with `origin/main` `([0-9a-f]{40})`")
	wteRunRow   = regexp.MustCompile("^\\| (WSL|Windows) \\| (\\*(Tests|Coverage)\\*(?:, run \\d+)?)(?:, `--limit (\\d+m)`)? \\| (\\d{4}-\\S+Z) \\| ([^|]*) \\| ([^|]+) \\|$")
	wteOwnRow   = regexp.MustCompile("^\\| (WSL|Windows) \\| \\*(?:Pins|Own test)\\*: `([^`]+)`( on the merge base)? \\| (\\d{4}-\\S+Z) \\| [^|]* \\| ([^|]+) \\|$")
	wteNoResult = regexp.MustCompile(`no (?:result|verdict)|without a figure`)
	wteCountRow = regexp.MustCompile("^\\| `([^`]+)` \\| (\\d+) / (\\d+) \\| (\\d+) \\| (?:(\\d+) / (\\d+)|not needed) \\|")
	wteFigure   = regexp.MustCompile(`^changed-coverage: (\S+) (?:>= )?(\d+(?:\.\d+)?)% floor \d+ (?:partial|complete)\b`)
	wteNotRun   = regexp.MustCompile(`not judged \(test binary (\S+)\.test failed\)`)
)

// wteSection is the lines from the one heading that begins with head to the next
// heading of its level or above.
func wteSection(lines []string, head string) ([]string, error) {
	level := strings.Count(strings.Fields(head)[0], "#")
	var out []string
	found := 0
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], head) {
			continue
		}
		found++
		end := i + 1
		for end < len(lines) {
			if f := strings.Fields(lines[end]); len(f) > 1 && strings.Trim(f[0], "#") == "" && len(f[0]) <= level {
				break
			}
			end++
		}
		out = lines[i:end]
	}
	if found != 1 {
		return nil, fmt.Errorf("%d headings begin with %q, want one", found, head)
	}
	return out, nil
}

// wteParse reads the latest No-lane proof (P-224) block of a PR description. P-224
// (4) asks for a new proof when a commit follows H, and P-87 (2) (iv) keeps an
// earlier block as it is, so the last one is the block in force. Once the PR has
// merged that is only a block "after the merge" (P-231 (4)).
func wteParse(desc string, merged bool) (wteBlock, error) {
	lines := strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n")
	from := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "## No-lane proof (P-224)") {
			from = i
		}
	}
	if from < 0 {
		return wteBlock{}, errors.New("the description has no No-lane proof (P-224) block")
	}
	if merged && !strings.HasPrefix(lines[from], wteMergedHeading) {
		return wteBlock{}, fmt.Errorf("the PR has merged and its latest block %q is not %q", lines[from], wteMergedHeading)
	}
	b := wteBlock{heading: strings.TrimPrefix(lines[from], "## ")}
	all := lines
	lines, err := wteSection(all[from:], all[from])
	if err != nil {
		return b, err
	}
	head, err := wteSection(lines, "### H")
	if err != nil {
		return b, err
	}
	for _, l := range head {
		if m := wteHeadLine.FindStringSubmatch(l); m != nil {
			b.h, b.base = m[1], m[2]
		}
	}
	if b.h == "" {
		return b, errors.New("the block names no H with its merge base")
	}
	older := all
	if merged {
		older = nil // the counts of runs start from zero on this H (P-231 (2))
		if b.merged, err = wteParseAfterMerge(head); err != nil {
			return b, err
		}
	}
	runs, err := wteSection(lines, "### Runs on H")
	if err != nil {
		return b, err
	}
	for _, host := range wteHosts {
		sec, err := wteSection(lines, "### "+host[0])
		if err != nil {
			return b, err
		}
		h, err := wteParseHost(host, older, runs, sec)
		if err != nil {
			return b, fmt.Errorf("%s: %w", host[0], err)
		}
		b.hosts = append(b.hosts, h)
	}
	return b, nil
}

// wteQuote is the fenced output that follows the line of sec that begins with label
// and ends in a colon.
func wteQuote(sec []string, label string) ([]string, bool) {
	for i, l := range sec {
		rest, ok := strings.CutPrefix(l, label)
		if !ok || !strings.HasSuffix(rest, ":") || (rest[0] != ':' && rest[0] != ',') || (strings.HasPrefix(rest, ", run ") && !strings.Contains(label, ", run ")) {
			continue
		}
		for i++; i < len(sec) && sec[i] == ""; i++ {
		}
		if i == len(sec) || !strings.HasPrefix(sec[i], "```") {
			return nil, false
		}
		if n := slices.Index(sec[i+1:], "```"); n >= 0 {
			return sec[i+1 : i+1+n], true
		}
	}
	return nil, false
}

// wteExit is the exit code an exit cell begins with, or the whole cell.
func wteExit(cell string) string {
	code, _, _ := strings.Cut(strings.TrimSpace(cell), " ")
	code = strings.TrimSuffix(code, ",")
	if _, err := strconv.Atoi(code); err != nil {
		return cell
	}
	return code
}

// wteDistinct sorts one command's runs on one host by start, and refuses two rows that
// can be the same run: a host runs a command once at a time, so each run starts after
// the one before it ended.
func wteDistinct(rs []wteRun) error {
	slices.SortStableFunc(rs, func(a, b wteRun) int { return strings.Compare(a.start, b.start) })
	for i, r := range rs {
		if _, err := time.Parse(time.RFC3339, r.start); err != nil {
			return fmt.Errorf("the start of %s: %w", r.label, err)
		}
		if i == 0 {
			continue
		}
		p := rs[i-1]
		_, err := time.Parse(time.RFC3339, p.end)
		if r.start == p.start || (err == nil && r.start < p.end) {
			return fmt.Errorf("%s from %s and %s from %s are not two separate runs", p.label, p.start, r.label, r.start)
		}
	}
	return nil
}

// wteParseHost reads one host's runs on H from the runs table, its section, and
// from the lines of older its Coverage runs on earlier heads.
func wteParseHost(host [2]string, older, runs, sec []string) (wteHostProof, error) {
	h := wteHostProof{name: host[0], goos: host[1], ownTests: map[string]wteRun{}, pins: map[string]wteCount{}, bases: map[string]wteCount{}}
	for _, l := range runs {
		if m := wteOwnRow.FindStringSubmatch(l); m != nil && m[1] == h.name && m[4] > h.ownTests[m[2]+m[3]].start {
			h.ownTests[m[2]+m[3]] = wteRun{start: m[4], exit: wteExit(m[5])}
		}
		if !strings.HasPrefix(l, "| "+h.name+" | *Tests*") && !strings.HasPrefix(l, "| "+h.name+" | *Coverage*") {
			continue
		}
		m := wteRunRow.FindStringSubmatch(l)
		if m == nil {
			return h, fmt.Errorf("the run %q cannot be read", l)
		}
		r := wteRun{label: m[2], limit: m[4], start: m[5], end: m[6], exit: wteExit(m[7])}
		r.out, r.quoted = wteQuote(sec, r.label)
		if m[3] == "Tests" {
			h.tests = append(h.tests, r)
		} else {
			h.coverage = append(h.coverage, r)
		}
	}
	for _, rs := range [][]wteRun{h.tests, h.coverage} {
		if len(rs) == 0 {
			return h, errors.New("the table has no Tests or no Coverage run on H")
		}
		if err := wteDistinct(rs); err != nil {
			return h, err
		}
		for i, r := range rs {
			if slices.ContainsFunc(rs[:i], func(o wteRun) bool { return o.label == r.label }) {
				return h, fmt.Errorf("two runs on H are called %s", r.label)
			}
		}
		if last := rs[len(rs)-1]; !last.quoted {
			return h, fmt.Errorf("no quoted output of %s", last.label)
		}
	}
	// An older block's run is counted once, however many blocks list it.
	all, first := slices.Clone(h.coverage), h.coverage[0].start
	for _, l := range older {
		m := wteRunRow.FindStringSubmatch(l)
		if m == nil || m[1] != h.name || m[3] != "Coverage" || m[5] >= first || !wteNoResult.MatchString(m[6]+m[7]) ||
			slices.ContainsFunc(all, func(r wteRun) bool { return r.start == m[5] }) {
			continue
		}
		all = append(all, wteRun{label: m[2], start: m[5], end: m[6]})
		h.earlier++
	}
	if err := wteDistinct(all); err != nil {
		return h, err
	}
	for _, l := range sec {
		if own, ok := strings.CutPrefix(l, "own failures:"); ok {
			h.own = strings.TrimSpace(h.own + " " + strings.TrimSpace(own))
		}
		if m := wteCountRow.FindStringSubmatch(l); m != nil {
			n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
			h.pins[m[1]] = wteCount{n(2), n(3)}
			if m[5] != "" {
				h.bases[m[1]] = wteCount{n(5), n(6)}
			}
		}
	}
	return h, nil
}

// ---- what git says of H ----

type wteFacts struct {
	base     string
	packages []string // import paths, sorted
	tested   map[string]bool
	code     map[string]bool // pkg@goos of each package that has statements there
	debt     map[string]int  // CoverageDebt at H, with its pkg@goos entries
}

func (f wteFacts) pin(pkg, goos string) (int, bool) {
	if p, ok := f.debt[pkg+"@"+goos]; ok {
		return p, true
	}
	p, ok := f.debt[pkg]
	return p, ok
}

// judged is the changed packages P-224 (3a) wants a figure of on goos: those that
// have statements and no pin.
func (f wteFacts) judged(goos string) []string {
	return slices.DeleteFunc(slices.Clone(f.packages), func(p string) bool {
		_, pinned := f.pin(p, goos)
		return pinned || !f.code[p+"@"+goos]
	})
}

// wteHasStatements reports whether the Go source has a statement that go tool cover
// counts, in a build for goos without tags.
func wteHasStatements(name, src, goos string) (bool, error) {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled, ctx.BuildTags = goos, "amd64", true, nil
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(src)), nil }
	if in, err := ctx.MatchFile(".", name); err != nil || !in {
		return false, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return false, err
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Name.Name == "_" {
				return false
			}
			found = found || n.Body != nil && len(n.Body.List) > 0
		case *ast.FuncLit:
			found = found || len(n.Body.List) > 0
		}
		return !found
	})
	return found, nil
}

var wteDebtRow = regexp.MustCompile(`(?m)^\s*"(` + regexp.QuoteMeta(wteModule) + `[^"]+)":\s*(\d+),`)

func wteReadFacts(g *mcrSuite, h string) (wteFacts, error) {
	f, err := wteFactsOf(g, h, func(p string) string {
		dir, _, _ := strings.Cut(path.Dir(p), "/testdata")
		return dir
	})
	if err == nil && !slices.Contains(f.packages, wteModule+"src/harness/internal/x/worktree") {
		err = fmt.Errorf("H does not change x/worktree: %v", f.packages)
	}
	return f, err
}

// wteFactsOf reads the facts of h; pkgDir is the package directory a changed file counts for.
func wteFactsOf(g *mcrSuite, h string, pkgDir func(file string) string) (wteFacts, error) {
	f := wteFacts{tested: map[string]bool{}, code: map[string]bool{}, debt: map[string]int{}}
	base, err := g.git("merge-base", "origin/main", h)
	if err != nil {
		return f, err
	}
	f.base = strings.TrimSpace(base)
	changed, err := g.git("diff", "--name-only", f.base, h)
	if err != nil {
		return f, err
	}
	seen := map[string]bool{}
	for _, p := range mcrLines(changed) {
		dir := pkgDir(p)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		files, err := g.git("ls-tree", "--name-only", h, dir+"/")
		if err != nil {
			return f, err
		}
		pkg := wteModule + dir
		for _, x := range mcrLines(files) {
			if strings.HasSuffix(x, ".go") && !slices.Contains(f.packages, pkg) {
				f.packages = append(f.packages, pkg)
			}
			f.tested[pkg] = f.tested[pkg] || strings.HasSuffix(x, "_test.go")
			if !strings.HasSuffix(x, ".go") || strings.HasSuffix(x, "_test.go") || (f.code[pkg+"@linux"] && f.code[pkg+"@windows"]) {
				continue
			}
			src, err := g.git("show", h+":"+x)
			if err != nil {
				return f, err
			}
			for _, host := range wteHosts {
				has, err := wteHasStatements(path.Base(x), src, host[1])
				if err != nil {
					return f, fmt.Errorf("%s: %w", x, err)
				}
				f.code[pkg+"@"+host[1]] = f.code[pkg+"@"+host[1]] || has
			}
		}
	}
	slices.Sort(f.packages)
	src, err := g.git("show", h+":tools/harness-gate/coverage.go")
	if err != nil {
		return f, err
	}
	for _, m := range wteDebtRow.FindAllStringSubmatch(src, -1) {
		f.debt[m[1]], _ = strconv.Atoi(m[2])
	}
	if len(f.debt) == 0 {
		return f, errors.New("no CoverageDebt entry was read at H")
	}
	return f, nil
}

// wteCommit is a first-parent commit after H and why it does not void the proof;
// allowed is empty when it does.
type wteCommit struct{ sha, allowed string }

// wteHeadOK: before the merge h stands on the history of the PR's head.
func wteHeadOK(g *mcrSuite, h, head string) error {
	if _, err := g.git("merge-base", "--is-ancestor", h, head); err != nil {
		return fmt.Errorf("H is not in the head of the open PR: %w", err)
	}
	return nil
}

// wteAfterMerge is what a block after the merge gives of H (P-231 (3)): H is on no
// remote branch, so the block carries it as a Git bundle.
type wteAfterMerge struct {
	p, squash string
	files     []wteListed
	bundle    []byte
}

// wteListed is a file that differs from P to H, with its blob in H.
type wteListed struct{ status, path, blob string }

var (
	wteParentRow = regexp.MustCompile("^- P: `([0-9a-f]{40})`, squash commit `([0-9a-f]{40})`")
	wteListedRow = regexp.MustCompile("^- Listed file: `([A-Z])` `(\\S+)`, blob `([0-9a-f]{40})`$")
	wteBundleRow = regexp.MustCompile("^- Bundle of H: `([A-Za-z0-9+/]+=*)`$")
)

// wteParseAfterMerge reads those lines from the block's "### H" section.
func wteParseAfterMerge(head []string) (*wteAfterMerge, error) {
	m := &wteAfterMerge{}
	for _, l := range head {
		if f := wteParentRow.FindStringSubmatch(l); f != nil {
			m.p, m.squash = f[1], f[2]
		} else if f := wteListedRow.FindStringSubmatch(l); f != nil {
			m.files = append(m.files, wteListed{f[1], f[2], f[3]})
		} else if f := wteBundleRow.FindStringSubmatch(l); f != nil {
			var err error
			if m.bundle, err = base64.StdEncoding.DecodeString(f[1]); err != nil {
				return nil, fmt.Errorf("the bundle of H: %w", err)
			}
		}
	}
	if m.p == "" || len(m.files) == 0 || len(m.bundle) == 0 {
		return nil, errors.New("the block after the merge lacks P and the squash commit, a listed file or the bundle of H")
	}
	return m, nil
}

// wteFetchH makes a temporary repository in dir that has origin/main and the merged
// head p from the checkout g, and h from the block's bundle. A commit's hash covers its
// tree and its parents, so what has h's hash is h, whoever wrote the block.
func wteFetchH(g *mcrSuite, h, p string, m *wteAfterMerge, dir string) (*mcrSuite, error) {
	main, err := g.git("rev-parse", "refs/remotes/origin/main")
	if err != nil {
		return nil, err
	}
	t := &mcrSuite{t: g.t, root: filepath.Join(dir, "t")}
	if _, err := g.git("init", "--quiet", t.root); err != nil {
		return nil, err
	}
	// A background gc would still hold files of dir when the test removes it.
	if _, err := t.git("config", "maintenance.auto", "false"); err != nil {
		return nil, err
	}
	if _, err := t.git("fetch", "--quiet", "--no-tags", g.root, strings.TrimSpace(main)+":refs/remotes/origin/main", p+":refs/pull/953/head"); err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "h.bundle")
	if err := os.WriteFile(file, m.bundle, 0o600); err != nil {
		return nil, err
	}
	if _, err := t.git("fetch", "--quiet", "--no-tags", file, "refs/s71e/hprime:refs/p224/h"); err != nil {
		return nil, fmt.Errorf("the block's bundle does not give H: %w", err)
	}
	got, err := t.git("rev-parse", "refs/p224/h")
	if err != nil {
		return nil, err
	}
	if got = strings.TrimSpace(got); got != h {
		return nil, fmt.Errorf("the block's bundle gives %s, not H %s", got, h)
	}
	return t, nil
}

// wteAfterMergeOK judges h by P-231 (1) and (3). head is the merged PR's head and squash
// its merge commit, both read in the checkout g; t is the repository that has h.
func wteAfterMergeOK(g, t *mcrSuite, h string, m *wteAfterMerge, head, squash string) error {
	if m.p != head || m.squash != squash {
		return fmt.Errorf("the block gives P %s and squash commit %s, GitHub %s and %s", m.p, m.squash, head, squash)
	}
	parents, err := t.git("log", "-1", "--format=%P", h)
	if err != nil {
		return err
	}
	if parents = strings.TrimSpace(parents); parents != head {
		return fmt.Errorf("H has the parents %q, want only P %s", parents, head)
	}
	trees, err := g.git("rev-parse", head+"^{tree}", squash+"^{tree}")
	if err != nil {
		return err
	}
	if f := strings.Fields(trees); len(f) != 2 || f[0] != f[1] {
		return fmt.Errorf("P and the squash commit differ: trees %v", f)
	}
	// Without --no-renames a product file renamed to a test's name shows only that name.
	out, err := t.git("diff", "--no-renames", "--name-status", head, h)
	if err != nil {
		return err
	}
	var files []wteListed
	for _, l := range mcrLines(out) {
		status, p, _ := strings.Cut(l, "\t")
		if !strings.HasSuffix(p, "_test.go") || (status != "A" && status != "M") {
			return fmt.Errorf("H has %s %s after P, want only test files added or changed", status, p)
		}
		blob, err := t.git("rev-parse", h+":"+p)
		if err != nil {
			return err
		}
		files = append(files, wteListed{status, p, strings.TrimSpace(blob)})
	}
	if len(files) == 0 || !slices.Equal(files, m.files) {
		return fmt.Errorf("H changes %v after P, the block lists %v", files, m.files)
	}
	return nil
}

// wteCarriedOK reports a listed file of which the e2e stage no longer has H's text
// (P-231 (3)): in its PR's head e2e, or while it has no PR in its worktree g, whose
// files are hashed in t.
func wteCarriedOK(g, t *mcrSuite, files []wteListed, e2e string) error {
	place := "PR head " + e2e
	if e2e == "" {
		place = "worktree"
		// The attributes say how Git stores the text.
		if err := wteCopy(g.root, t.root, ".gitattributes"); err != nil {
			return err
		}
	}
	for _, f := range files {
		var blob string
		var err error
		if e2e != "" {
			blob, err = g.git("rev-parse", e2e+":"+f.path)
		} else if err = wteCopy(g.root, t.root, f.path); err == nil {
			blob, err = t.git("hash-object", f.path)
		}
		if err != nil {
			return fmt.Errorf("the e2e stage's %s does not give %s: %w", place, f.path, err)
		}
		if blob = strings.TrimSpace(blob); blob != f.blob {
			return fmt.Errorf("the e2e stage's %s has the blob %s of %s, H has %s, so the proof on H is superseded", place, blob, f.path, f.blob)
		}
	}
	return nil
}

func wteCopy(from, to, name string) error {
	raw, err := os.ReadFile(filepath.Join(from, filepath.FromSlash(name)))
	if err != nil {
		return err
	}
	file := filepath.Join(to, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, raw, 0o600)
}

// wteAfter reads the first-parent commits of h..head.
func wteAfter(g *mcrSuite, main, h, head string) ([]wteCommit, error) {
	out, err := g.git("rev-list", "--first-parent", "--parents", h+".."+head)
	if err != nil {
		return nil, err
	}
	var cs []wteCommit
	for _, l := range mcrLines(out) {
		f := strings.Fields(l)
		c := wteCommit{sha: f[0]}
		switch len(f) {
		case 2:
			paths, err := g.git("diff", "--name-only", f[1], f[0])
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(mcrLines(paths), func(p string) bool { return !strings.HasPrefix(p, "docs/") }) {
				c.allowed = "changes only docs/"
			}
		case 3:
			// Clean: the second parent is main's, and Git makes the same tree alone.
			in, err := g.run(g.root, nil, "git", "merge-base", "--is-ancestor", f[2], main)
			if err != nil {
				return nil, err
			}
			merged, err := g.run(g.root, nil, "git", "merge-tree", "--write-tree", f[1], f[2])
			if err != nil {
				return nil, err
			}
			tree, err := g.git("rev-parse", f[0]+"^{tree}")
			if err != nil {
				return nil, err
			}
			if in.code == 0 && merged.code == 0 && strings.TrimSpace(merged.out) == strings.TrimSpace(tree) {
				c.allowed = "clean merge of main"
			}
		}
		cs = append(cs, c)
	}
	return cs, nil
}

func wteAfterOK(cs []wteCommit) error {
	var bad []string
	for _, c := range cs {
		if c.allowed == "" {
			bad = append(bad, c.sha)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d commits after H are neither a clean merge of main nor docs only, so the proof is stale: %s", len(bad), strings.Join(bad, " "))
	}
	return nil
}

// ---- the judges, one host at a time ----

func (f wteFacts) testsOK(h wteHostProof) error {
	if e := h.lastTests().exit; e != "0" {
		return fmt.Errorf("the last Tests run exits %s", e)
	}
	var errs []error
	for _, l := range h.lastTests().out {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "--- FAIL") {
			errs = append(errs, fmt.Errorf("the last Tests run has %q", l))
		}
	}
	for _, p := range f.packages {
		if f.tested[p] && !slices.ContainsFunc(h.lastTests().out, func(l string) bool { w := strings.Fields(l); return len(w) > 2 && w[0] == "ok" && w[1] == p }) {
			errs = append(errs, fmt.Errorf("no ok line for %s", p))
		}
	}
	return errors.Join(errs...)
}

func (f wteFacts) testPasses(h wteHostProof, tests []string) error {
	for _, t := range tests {
		if !slices.ContainsFunc(h.lastTests().out, func(l string) bool { return strings.HasPrefix(l, "--- PASS: "+t+" (") }) {
			return fmt.Errorf("no PASS line for %s", t)
		}
	}
	return nil
}

// missing is the judged packages that out has no figure of, and the errors of those
// whose figure is under the floor.
func (f wteFacts) missing(goos string, out []string) (none []string, under error) {
	fig := map[string]string{}
	for _, l := range out {
		if m := wteFigure.FindStringSubmatch(l); m != nil {
			fig[m[1]] = m[2]
		}
	}
	for _, p := range f.judged(goos) {
		if fig[p] == "" {
			none = append(none, p)
		} else if v, err := strconv.ParseFloat(fig[p], 64); err != nil || v < wteFloor {
			under = errors.Join(under, fmt.Errorf("%s has the figure %s, want %d or more", p, fig[p], wteFloor))
		}
	}
	return none, under
}

// failures is the lines of a Coverage output that fail a host whatever its figures.
func (f wteFacts) failures(out []string) []string {
	var bad []string
	for _, l := range out {
		m := wteNotRun.FindStringSubmatch(l)
		if strings.HasPrefix(l, "changed-coverage: FAILED:") || strings.Contains(l, "remove its CoverageDebt entry") || (m != nil && slices.Contains(f.packages, m[1])) {
			bad = append(bad, l)
		}
	}
	return bad
}

// figuresOK takes no exit code as a pass. A judged package without a figure in the
// last Coverage run on H stands only by P-224 (3b) case 3: the host has no Coverage
// run left, and the package's own-test run on this host and H, after that run,
// exits 0 with counts that meet the floor.
func (f wteFacts) figuresOK(h wteHostProof) error {
	last := h.lastCoverage()
	none, err := f.missing(h.goos, last.out)
	if len(none) == 0 {
		return err
	}
	errs := []error{err}
	if err := f.exhausted(h); err != nil {
		errs = append(errs, fmt.Errorf("no figure for %v, and P-224 (3b) case 3 does not hold: %w", none, err))
	}
	for _, p := range none {
		short := wteShort(p)
		if err := h.ownTestOK(short, last.start); err != nil {
			errs = append(errs, err)
		} else if c, ok := h.pins[short]; !ok || !c.atLeast(wteFloor, 100) {
			errs = append(errs, fmt.Errorf("%s has the own-test counts %+v (found %v), want %d%% or more", p, c, ok, wteFloor))
		}
	}
	return errors.Join(errs...)
}

// exhausted reports whether the host has had the stage's three Coverage runs without
// a verdict. Each one on H shows that in its quoted output, and a repeat after one,
// or a run on a later head than the third's, had 180 minutes.
func (f wteFacts) exhausted(h wteHostProof) error {
	n := h.earlier
	again := n >= 3
	for _, r := range h.coverage {
		if again && r.limit != "180m" {
			return fmt.Errorf("%s from %s follows a run without a verdict and does not show --limit 180m", r.label, r.start)
		}
		if !r.quoted {
			return fmt.Errorf("%s from %s has no quoted output", r.label, r.start)
		}
		none, _ := f.missing(h.goos, r.out)
		noVerdict := len(none) > 0 && len(f.failures(r.out)) == 0
		if noVerdict {
			n++
		}
		again = noVerdict || n >= 3
	}
	if n < 3 {
		return fmt.Errorf("%s shows %d Coverage runs without a verdict in the stage, want 3", h.name, n)
	}
	return nil
}

// ownTestOK reports whether the last own-test run of what on H, or on the merge
// base, started after the time given and exits 0.
func (h wteHostProof) ownTestOK(what, after string) error {
	if r, ok := h.ownTests[what]; !ok || r.exit != "0" || r.start <= after {
		return fmt.Errorf("the own-test run of %s (found %v) starts at %q and exits %q, want exit 0 after %q", what, ok, r.start, r.exit, after)
	}
	return nil
}

func wteShort(pkg string) string {
	return strings.TrimPrefix(pkg, wteModule+"src/harness/internal/")
}

func (f wteFacts) pinsOK(h wteHostProof) error {
	var errs []error
	for _, p := range f.packages {
		pin, pinned := f.pin(p, h.goos)
		if !pinned {
			continue
		}
		short := wteShort(p)
		c, ok := h.pins[short]
		base := h.bases[short]
		if err := h.ownTestOK(short, ""); err != nil {
			errs = append(errs, err)
		}
		if ok && c.atLeast(pin, 100) {
			continue
		}
		if !ok || !c.atLeast(base.covered, base.total) {
			errs = append(errs, fmt.Errorf("%s has the counts %+v (found %v), which meet neither the pin %d nor the merge base's %+v", p, c, ok, pin, base))
		} else if err := h.ownTestOK(short+" on the merge base", ""); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// coverageClean wants exit 0 of a run that has every figure. One that gave no verdict
// may have any exit (P-224 (3b) case 3); figuresOK judges it.
func (f wteFacts) coverageClean(h wteHostProof) error {
	var errs []error
	last := h.lastCoverage()
	if none, _ := f.missing(h.goos, last.out); len(none) == 0 && last.exit != "0" {
		errs = append(errs, fmt.Errorf("the last Coverage run exits %s", last.exit))
	}
	for _, l := range f.failures(last.out) {
		errs = append(errs, fmt.Errorf("the last Coverage run has %q", l))
	}
	if h.own != "none" {
		errs = append(errs, fmt.Errorf("own failures: %q, want none", h.own))
	}
	return errors.Join(errs...)
}

// ---- No lane file and no lane claim (P-224 (1)) ----

func (s *wteState) readLaneClaims() {
	pr := wteSuite.pr
	s.runs = hrdMust(pr.git("diff", "--name-only", "origin/main..."+pr.head, "--", "docs/stories/harness-DSH-M1/evidence/runs/"))
	for _, l := range mcrLines(hrdMust(pr.git("show", pr.head+":"+wteRecord))) {
		if strings.HasPrefix(l, "| 54.2 | DH-D-XFORGE-2 |") {
			s.row = l
		}
	}
	if s.row == "" {
		s.tb.Fatalf("%s has no row 54.2 at %s", wteRecord, pr.head)
	}
}

var wteLaneClaim = regexp.MustCompile(`(?i)\bWSL lane\b|final evidence commit`)

func wteNoLaneClaim(row string) error {
	if c := wteLaneClaim.FindString(row); c != "" {
		return fmt.Errorf("row 54.2 still says %q", c)
	}
	return nil
}

// ---- godog ----

func InitializeScenario_worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup(ctx *godog.ScenarioContext) {
	s := &wteState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if wteSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = wteState{tb: &mapcTB{TB: wteSuite.t}}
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
	(&mcrTrace{}).register(ctx, wteSuite.kw)
	step := func(text string, f func()) {
		ctx.Step("^"+regexp.QuoteMeta(text)+"$", func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}
	step2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.run(func() { f(a, b) }) })
	}

	step("a scratch repository created by git init, holding one commit and the user's own uncommitted change", s.scratchWithChange)
	step("a host that mounts x.worktree.service, with a session in the original checkout", s.mounted)
	step1(`^the session enters the worktree "([^"]*)"$`, s.enter)
	step1(`^"git worktree list" shows it on the branch "([^"]*)" and the session is in it$`, s.listed)
	step("the session commits a file there and exits", s.commitAndExit)
	step("the session is back in the original checkout", func() { s.isAt("the session", s.repo) })
	step("the original checkout's HEAD, branch, files and status are unchanged", s.unchanged)
	step1(`^the commit is on "([^"]*)" only$`, s.commitOn)

	step2(`^the session owns the clean worktree "([^"]*)" and the worktree "([^"]*)" with an uncommitted file$`, s.owns)
	step("the session is deleted", s.delete)
	step1(`^the cleanup removes the checkout of "([^"]*)" and its worktree entry in Git, and keeps its branch$`, s.removed)
	step1(`^the worktree "([^"]*)", its branch and its uncommitted file remain$`, s.remains)
	step2(`^Pending names only "([^"]*)", retained as "([^"]*)"$`, s.pendingOnly)

	step("a scratch repository created by git init, with a branch and a worktree of the user's own", s.scratchWithWorktree)
	step("a dsh host with a scripted model, x.worktree and a Git that stops before a checkout", s.dshHost)
	step("a session that has entered a worktree of the repository before", s.enteredBefore)
	step1(`^dsh is killed between the branch creation and the checkout of the worktree "([^"]*)"$`, s.killedMidCreate)
	step1(`^the branch "([^"]*)" and its empty worktree are left$`, s.leftEmpty)
	step("dsh restarts on the session", s.restart)
	step1(`^it reports the create of "([^"]*)" as uncertain and that nothing was removed$`, s.reported)
	step2(`^Pending names the create of "([^"]*)" "([^"]*)"$`, s.pendingCreate)
	step("nothing was deleted", s.nothingDeleted)
	step("the uncertain create is restored", s.restore)
	step2(`^the worktree "([^"]*)" is complete on "([^"]*)" and nothing is pending$`, s.complete)
	step("the user's own branch and worktree are unchanged", s.mineUnchanged)

	step("this stage's pull request, read with gh, with origin/main and the PR head fetched", s.readPR)
	step(`its latest "No-lane proof (P-224)" block, which names H; once the PR has merged, its "No-lane proof (P-224), after the merge" block`, s.readBlock)
	step("once the PR has merged, H fetched from the block's bundle into a temporary repository by P-231 (3)", s.fetchH)
	step("the packages H changes, their CoverageDebt pins and the first-parent commits after H are read from git", s.readGit)
	step1(`^R223 "([^"]*)" is in H, and the block names H's merge base with origin/main$`, s.hasR223)
	step("each host's last Tests run on H exits 0 with an ok line for every changed package that has tests", func() { s.eachHost(s.facts.testsOK) })
	ctx.Step(`^each host's last Tests run shows a PASS line for each of these tests:$`, func(tab *godog.Table) error {
		var names []string
		for _, r := range tab.Rows {
			names = append(names, r.Cells[0].Value)
		}
		return s.run(func() { s.eachHost(func(h wteHostProof) error { return s.facts.testPasses(h, names) }) })
	})
	step("each host's last Coverage run on H gives every changed package that has statements and no pin a figure of 85 or more, or its own-test counts stand in by P-224 (3b) case 3", func() { s.eachHost(s.facts.figuresOK) })
	step("each host's own-test counts of every pinned package meet its pin or its merge-base figure", func() { s.eachHost(s.facts.pinsOK) })
	step(`each host's last Coverage run on H shows no failure, no paid-off pin and no failed test binary of a changed package, and "own failures: none"`, func() { s.eachHost(s.facts.coverageClean) })
	step("before the merge H is on the PR's history, and after it H is one commit of test files on the merged head, whose blobs the e2e stage's worktree has, or its PR head once it has a PR (P-231, P-232)", s.placeOfH)
	step("every commit after H is a clean merge of main or changes only files under docs/", func() { s.must(wteAfterOK(s.after)) })

	step("the PR's lane-record paths and row 54.2 of its evidence record are read from git", s.readLaneClaims)
	step(`the PR changes no file under "docs/stories/harness-DSH-M1/evidence/runs/"`, func() {
		if s.runs != "" {
			s.tb.Fatalf("the PR changes lane records:\n%s", s.runs)
		}
	})
	step(`the row names the PR block "No-lane proof (P-224)" and Stage 7.2's records`, func() {
		if !strings.Contains(s.row, "PR block *No-lane proof (P-224)*") || !strings.Contains(s.row, "Stage 7.2's records") {
			s.tb.Fatalf("row 54.2 is %s", s.row)
		}
	})
	step("the row leaves no test to a WSL lane of a final evidence commit", func() { s.must(wteNoLaneClaim(s.row)) })
}

func TestE2E_worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup(t *testing.T) {
	kw, err := mcrKeywords(wteFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	wteSuite.t, wteSuite.kw, wteSuite.pr, wteSuite.squash = t, kw, nil, ""
	t.Cleanup(func() { wteSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup",
		ScenarioInitializer: InitializeScenario_worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the worktree enter, exit and owned cleanup scenarios failed")
	}
}

// ---- the judges refuse what they must ----

// wteSample is a description whose last block passes; the first is an older one.
func wteSample() (string, wteFacts) {
	p := wteModule + "src/harness/internal/"
	f := wteFacts{packages: []string{p + "pinned", p + "x/worktree"}, tested: map[string]bool{p + "pinned": true, p + "x/worktree": true},
		debt: map[string]int{p + "pinned": 77}}
	f.packages = append(f.packages, p+"empty")
	f.code = map[string]bool{p + "x/worktree@linux": true, p + "x/worktree@windows": true, p + "pinned@linux": true, p + "pinned@windows": true}
	h, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	host := func(name string) string {
		return "### " + name + ": pass\n\n*Tests*, run 1:\n\n```text\nFAIL\t" + p + "x/worktree\t9s\n```\n\n*Tests*, run 2:\n\n```text\nok  \t" + p + "pinned\t1s\n" +
			"--- PASS: TestA (1s)\nok  \t" + p + "x/worktree\t9s\n```\n\n*Coverage*, every line:\n\n```text\nchanged-coverage: " + p + "x/worktree >= 85.1% floor 85 partial (1 of 2 test binaries)\n```\n\n" +
			"own failures: none\n\n| `pinned` | 712 / 960 | 77 | 709 / 957 | merge base |\n\n"
	}
	runs := ""
	for _, n := range []string{"WSL", "Windows"} {
		runs += "| " + n + " | *Tests*, run 1 | 2026-01-01T01:00:00Z | 2026-01-01T02:00:00Z | 1 (case 2) |\n| " + n + " | *Coverage* | 2026-01-01T02:00:00Z | 2026-01-01T03:00:00Z | 0 |\n" +
			"| " + n + " | *Tests*, run 2 | 2026-01-01T03:00:00Z | 2026-01-01T04:00:00Z | 0 |\n" +
			"| " + n + " | *Pins*: `pinned` | 2026-01-01T03:10:00Z | 2026-01-01T03:11:00Z | 0 |\n| " + n + " | *Pins*: `pinned` on the merge base | 2026-01-01T03:12:00Z | 2026-01-01T03:13:00Z | 0 |\n"
	}
	return "## No-lane proof (P-224)\n\n### H\n\nold\n\n## No-lane proof (P-224): again\n\n### H\n\n- Head: `" + h + "`, merge base with `origin/main` `" + b + "`.\n\n### Runs on H\n\n" +
		runs + "\n" + host("WSL") + host("Windows"), f
}

func wteJudge(desc string, f wteFacts) error {
	b, err := wteParse(desc, false)
	if err != nil {
		return err
	}
	var errs []error
	for _, h := range b.hosts {
		errs = append(errs, f.testsOK(h), f.testPasses(h, []string{"TestA"}), f.figuresOK(h), f.pinsOK(h), f.coverageClean(h))
	}
	return errors.Join(errs...)
}

func TestWteAFalseProofIsRefused(t *testing.T) {
	good, f := wteSample()
	if err := wteJudge(good, f); err != nil {
		t.Fatalf("the sample proof is refused: %v", err)
	}
	p := wteModule + "src/harness/internal/"
	for name, c := range map[string]struct{ old, new, want string }{
		"last Tests run failed":        {"T04:00:00Z | 0 |", "T04:00:00Z | 1 |", "Tests run exits 1"},
		"package without an ok line":   {"ok  \t" + p + "pinned\t1s\n", "", "no ok line for " + p + "pinned"},
		"named test not shown":         {"--- PASS: TestA (1s)\n", "", "no PASS line for TestA"},
		"figure below the floor":       {">= 85.1%", ">= 84.9%", "84.9"},
		"exit 0 without a figure":      {"changed-coverage: " + p + "x/worktree >= 85.1% floor 85 partial (1 of 2 test binaries)", "changed-coverage: no changed package", "case 3 does not hold"},
		"pinned own test failed":       {"T03:11:00Z | 0 |", "T03:11:00Z | 1 |", "own-test run of pinned"},
		"merge-base own test missing":  {"*Pins*: `pinned` on the merge base", "*Pins*: `other` on the merge base", "pinned on the merge base"},
		"last Tests run has no record": {"T04:00:00Z | 0 |", "T04:00:00Z | no result |", "Tests run exits no result"},
		"pin and merge base both miss": {"709 / 957", "710 / 957", "meet neither the pin 77"},
		"pinned counts missing":        {"| `pinned` | 712 / 960", "| `other` | 712 / 960", "found false"},
		"failed coverage line":         {"own failures: none", "own failures: x/worktree", "own failures"},
		"pinned package's binary": {"changed-coverage: " + p + "x/worktree", "changed-coverage: " + p + "pinned not judged (test binary " + p + "pinned.test failed)\nchanged-coverage: " + p + "x/worktree",
			"pinned.test failed"},
		"paid-off pin":     {"changed-coverage: " + p + "x/worktree", "\t" + p + "pinned: 90% reaches 85%; remove its CoverageDebt entry\nchanged-coverage: " + p + "x/worktree", "remove its CoverageDebt entry"},
		"no block":         {"## No-lane proof (P-224)", "## Lane proof", "no No-lane proof"},
		"one host missing": {"### Windows: pass", "### Mac: pass", `"### Windows"`},
	} {
		t.Run(name, func(t *testing.T) {
			bad := strings.ReplaceAll(good, c.old, c.new)
			if err := wteJudge(bad, f); bad == good || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the judge says %v, want it to name %q", err, c.want)
			}
		})
	}
}

// TestWteOwnTestCountsStandInOnlyByCase3 is P-224 (3b) case 3: the last Coverage run
// has no figure of x/worktree, and its own-test counts are taken only when the host
// has no Coverage run left.
func TestWteOwnTestCountsStandInOnlyByCase3(t *testing.T) {
	good, f := wteSample()
	p := wteModule + "src/harness/internal/"
	const row = " | *Coverage* | 2026-01-01T02:00:00Z | 2026-01-01T03:00:00Z | 0 |\n"
	var runs, quotes string
	for _, r := range [][3]string{{", run 1", "2", "0"}, {", run 2, `--limit 180m`", "4", "no result"}, {", run 3, `--limit 180m`", "8", "2"}} {
		runs += "| HOST | *Coverage*" + r[0] + " | 2026-01-01T0" + r[1] + ":00:00Z | 2026-01-01T0" + r[1] + ":30:00Z | " + r[2] + " |\n"
		quotes += "*Coverage*" + r[0][:7] + ":\n\n```text\nchanged-coverage: " + p + "x/worktree not judged (limit)\n```\n\n"
	}
	runs += "| HOST | *Own test*: `x/worktree` | 2026-01-01T09:00:00Z | 2026-01-01T09:01:00Z | 0 |\n"
	quote := good[strings.Index(good, "*Coverage*, every line"):strings.Index(good, "own failures")]
	good = strings.ReplaceAll(good, quote, quotes)
	good = strings.ReplaceAll(good, "| `pinned` | 712", "| `x/worktree` | 850 / 1000 | 85 | not needed | floor |\n| `pinned` | 712")
	for _, h := range wteHosts {
		good = strings.ReplaceAll(good, "| "+h[0]+row, strings.ReplaceAll(runs, "HOST", h[0]))
	}
	if err := wteJudge(good, f); err != nil {
		t.Fatalf("a host that ran out of Coverage runs is refused: %v", err)
	}
	// Runs on an earlier head count too: a row of the older block replaces run 1.
	first := "| Windows | *Coverage*, run 1 | 2026-01-01T02:00:00Z | 2026-01-01T02:30:00Z | 0 |\n"
	second := "| Windows | *Coverage*, run 2, `--limit 180m` | 2026-01-01T04:00:00Z | 2026-01-01T04:30:00Z | no result |\n"
	moved := strings.Replace(strings.Replace(good, first, "", 1), "\nold\n", "\n"+strings.Replace(first, "| 0 |", "| 0, without a figure for `x/worktree` |", 1), 1)
	if err := wteJudge(moved, f); err != nil {
		t.Fatalf("a run without a verdict on an earlier head is not counted: %v", err)
	}
	older := strings.Replace(first, "| 0 |", "| 0, without a figure for `x/worktree` |", 1)
	twice := strings.Replace(strings.Replace(moved, second, "", 1), older, older+older, 1)
	if err := wteJudge(twice, f); err == nil || !strings.Contains(err.Error(), "Windows shows 2 Coverage runs") {
		t.Fatalf("an earlier run listed twice counts twice: %v", err)
	}
	shifted := strings.Replace(twice, older+older, older+strings.Replace(older, "02:00:00Z", "02:10:00Z", 1), 1)
	if err := wteJudge(shifted, f); err == nil || !strings.Contains(err.Error(), "not two separate runs") {
		t.Fatalf("an earlier run listed with another start counts twice: %v", err)
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"two runs only":              {first, "", "Windows shows 2 Coverage runs"},
		"repeat without 180 minutes": {"run 2, `--limit 180m`", "run 2", "does not show --limit 180m"},
		"run 1 not quoted":           {"*Coverage*, run 1:", "Run 1:", "no quoted output"},
		"run 1 had a verdict":        {"run 1:\n\n```text\nchanged-coverage: " + p + "x/worktree not judged (limit)", "run 1:\n\n```text\nchanged-coverage: " + p + "x/worktree 86% floor 85 complete", "shows 2 Coverage runs"},
		"run 1 was an own failure":   {"run 1:\n\n```text\n", "run 1:\n\n```text\nchanged-coverage: " + p + "pinned not judged (test binary " + p + "pinned.test failed)\n", "shows 2 Coverage runs"},
		"own-test run fails":         {"T09:01:00Z | 0 |", "T09:01:00Z | 1 |", "own-test run of x/worktree"},
		"own-test run on one host":   {"| Windows | *Own test*", "| WSL | *Own test*", "own-test run of x/worktree (found false)"},
		"own-test run too early":     {"2026-01-01T09:00:00Z", "2026-01-01T07:00:00Z", "own-test run of x/worktree"},
		"84.96 is not 85":            {"850 / 1000", "8496 / 10000", "own-test counts"},
		"no counts":                  {"850 / 1000", "85.0%", "own-test counts"},
		"run 2 listed twice":         {first, strings.Replace(second, "run 2", "run 1", 1), "not two separate runs"},
		"run 2 listed with its name": {first, second, "not two separate runs"},
		"runs that overlap":          {"02:30:00Z | 0 |", "04:00:01Z | 0 |", "not two separate runs"},
		"two runs of one name":       {"| *Coverage*, run 1 |", "| *Coverage*, run 2 |", "two runs on H are called *Coverage*, run 2"},
		"last run has a failure":     {"run 3:\n\n```text\n", "run 3:\n\n```text\nchanged-coverage: FAILED: 1 of 3 changed packages\n", "FAILED"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := strings.ReplaceAll(good, c.old, c.new)
			if err := wteJudge(bad, f); bad == good || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the judge says %v, want it to name %q", err, c.want)
			}
		})
	}
}

func TestWtePackagesWithoutStatementsNeedNoFigure(t *testing.T) {
	for name, c := range map[string]struct {
		file, src      string
		linux, windows bool
	}{
		"doc only":         {"doc.go", "// Package p has no code.\npackage p\n", false, false},
		"empty body":       {"a.go", "package p\nfunc f() {}\n", false, false},
		"function":         {"a.go", "package p\nfunc f() int { return 1 }\n", true, true},
		"function literal": {"a.go", "package p\nvar f = func() int { return 1 }\n", true, true},
		"file name":        {"a_windows.go", "package p\nfunc f() int { return 1 }\n", false, true},
		"build constraint": {"a.go", "//go:build !windows\n\npackage p\nfunc f() int { return 1 }\n", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			if l, w := hrdMust(wteHasStatements(c.file, c.src, "linux")), hrdMust(wteHasStatements(c.file, c.src, "windows")); l != c.linux || w != c.windows {
				t.Fatalf("statements on linux %v and windows %v, want %v and %v", l, w, c.linux, c.windows)
			}
		})
	}
}

func TestWteACodeCommitAfterHVoidsTheProof(t *testing.T) {
	tb := &mapcTB{TB: t}
	t.Cleanup(func() {
		if err := tb.end(); err != nil {
			t.Error(err)
		}
	})
	s := &wteState{tb: tb}
	var err error
	if e := s.run(func() {
		s.scratch()
		g := &mcrSuite{t: t, root: s.repo}
		commit := func(file, text string) string {
			s.must(os.MkdirAll(filepath.Dir(filepath.Join(s.repo, file)), 0o755))
			temphome.Write(tb, filepath.Join(s.repo, file), text)
			s.git(s.repo, "add", "-A")
			s.git(s.repo, "commit", "-q", "-m", file)
			return s.git(s.repo, "rev-parse", "HEAD")
		}
		s.git(s.repo, "checkout", "-q", "-B", "main")
		s.git(s.repo, "checkout", "-q", "-b", "work")
		h := commit("code.go", "h\n")
		s.git(s.repo, "checkout", "-q", "main")
		commit("other.go", "main\n")
		s.git(s.repo, "checkout", "-q", "work")
		s.git(s.repo, "merge", "-q", "--no-edit", "main")
		good := commit("docs/note.md", "docs\n")
		if err = wteAfterOK(hrdMust(wteAfter(g, "main", h, good))); err != nil {
			tb.Fatalf("a clean merge and a docs commit are refused: %v", err)
		}
		// A merge of main that also edits code is not the merge Git makes.
		s.git(s.repo, "checkout", "-q", "main")
		commit("third.go", "main\n")
		s.git(s.repo, "checkout", "-q", "work")
		s.git(s.repo, "merge", "-q", "--no-commit", "--no-ff", "main")
		evil := commit("code.go", "changed in the merge\n")
		code := commit("code.go", "changed\n")
		err = wteAfterOK(hrdMust(wteAfter(g, "main", h, code)))
		if err == nil || !strings.Contains(err.Error(), "2 commits") || !strings.Contains(err.Error(), code) || !strings.Contains(err.Error(), evil) {
			tb.Fatalf("the judge says %v, want it to name %s and %s", err, evil, code)
		}
	}); e != nil {
		t.Fatal(e)
	}
}

// TestWteAnHAfterTheMergeIsFetchedAndJudged is P-231 (1) to (3b) in a scratch repository:
// H is one commit of test files on the merged head and comes from the block's bundle
// alone, and each way it can fail to be that is refused.
func TestWteAnHAfterTheMergeIsFetchedAndJudged(t *testing.T) {
	tb := &mapcTB{TB: t}
	t.Cleanup(func() {
		if err := tb.end(); err != nil {
			t.Error(err)
		}
	})
	s := &wteState{tb: tb}
	if e := s.run(func() {
		s.scratch()
		g := &mcrSuite{t: t, root: s.repo}
		commit := func(from string, files ...string) string {
			s.git(s.repo, "checkout", "-q", "--detach", from)
			for _, f := range files {
				if name, ok := strings.CutPrefix(f, "-"); ok {
					s.git(s.repo, "rm", "-q", name)
					continue
				}
				name, text, _ := strings.Cut(f, "=")
				temphome.Write(tb, filepath.Join(s.repo, name), text+"\n")
			}
			s.git(s.repo, "add", "-A")
			s.git(s.repo, "commit", "-q", "-m", strings.Join(files, " "))
			return s.git(s.repo, "rev-parse", "HEAD")
		}
		body := "a long enough body for git to see a rename\n2\n3\n4"
		first := commit(s.git(s.repo, "rev-parse", "HEAD"), ".gitattributes=* text=auto eol=lf")
		p := commit(commit(first, "a.go=1"), "a.go=2", "c.go="+body, "a_test.go=1", "b_test.go=1")
		squash := commit(first, "a.go=2", "c.go="+body, "a_test.go=1", "b_test.go=1")
		s.git(s.repo, "update-ref", "refs/remotes/origin/main", squash)
		h := commit(p, "a_test.go=2", "n_test.go=1")
		// block is what a block gives of h, with the bundle of the commit in.
		block := func(h, in string) *wteAfterMerge {
			s.git(s.repo, "update-ref", "refs/s71e/hprime", in)
			file := filepath.Join(tb.TempDir(), "h.bundle")
			s.git(s.repo, "bundle", "create", "-q", file, "refs/s71e/hprime", "^"+first)
			lines := []string{"- P: `" + p + "`, squash commit `" + squash + "`.", "- Bundle of H: `" + base64.StdEncoding.EncodeToString(hrdMust(os.ReadFile(file))) + "`"}
			for _, l := range mcrLines(s.git(s.repo, "diff", "--no-renames", "--name-status", p, h)) {
				status, name, _ := strings.Cut(l, "\t")
				blob := strings.Repeat("0", 40)
				if status != "D" {
					blob = s.git(s.repo, "rev-parse", h+":"+name)
				}
				lines = append(lines, "- Listed file: `"+status+"` `"+name+"`, blob `"+blob+"`")
			}
			lines = append(lines, "- Listed file: `M` `none`, blob `"+strings.Repeat("0", 40)+"`")
			m := hrdMust(wteParseAfterMerge(lines))
			m.files = m.files[:len(m.files)-1]
			return m
		}
		refused := func(name string, err error, want string) {
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				tb.Errorf("%s: the judge says %v, want %q", name, err, want)
			}
		}

		// The checkout is a clone without H, and it stays without H.
		clone := filepath.Join(tb.TempDir(), "clone")
		s.git(s.repo, "init", "-q", clone)
		s.git(clone, "fetch", "-q", s.repo, squash+":refs/remotes/origin/main", p)
		co := &mcrSuite{t: t, root: clone}
		refs := s.git(clone, "for-each-ref")
		good := block(h, h)
		temp := hrdMust(wteFetchH(co, h, p, good, tb.TempDir()))
		s.must(wteAfterMergeOK(co, temp, h, good, p, squash))
		if _, err := co.git("cat-file", "-e", h); err == nil || s.git(clone, "for-each-ref") != refs {
			tb.Error("the checkout has H or a new ref after the fetch")
		}

		_, err := wteFetchH(co, h, p, block(h, commit(p, "a_test.go=3")), tb.TempDir())
		refused("a bundle of another commit", err, "not H "+h)
		bad := *good
		bad.bundle = []byte("no bundle")
		_, err = wteFetchH(co, h, p, &bad, tb.TempDir())
		refused("no bundle", err, "the block's bundle does not give H")

		other := commit(squash, "a.go=3")
		for name, b := range map[string]struct{ h, head, squash, want string }{
			"a product file":             {commit(p, "a_test.go=2", "a.go=3"), p, squash, "H has M a.go after P"},
			"a deleted test":             {commit(p, "a_test.go=2", "-b_test.go"), p, squash, "H has D b_test.go after P"},
			"a product file renamed":     {commit(p, "-c.go", "c_test.go="+body), p, squash, "H has D c.go after P"},
			"two commits on P":           {commit(commit(p, "b_test.go=2"), "a_test.go=2"), p, squash, "H has the parents"},
			"H on the squash commit":     {commit(squash, "a_test.go=2"), p, squash, "H has the parents"},
			"H that is P":                {p, p, squash, "H has the parents"},
			"another merged head":        {h, first, squash, "GitHub " + first},
			"another squash commit":      {h, p, other, "and " + other},
			"an H that changes no files": {s.git(s.repo, "commit-tree", "-p", p, "-m", "empty", p+"^{tree}"), p, squash, "H changes [] after P"},
		} {
			refused(name, wteAfterMergeOK(g, g, b.h, block(b.h, b.h), b.head, b.squash), b.want)
		}
		bad = *good
		bad.squash = other
		refused("a squash commit with another tree", wteAfterMergeOK(g, g, h, &bad, p, other), "P and the squash commit differ")
		bad = *good
		bad.files = slices.Clone(good.files)
		bad.files[0].blob = strings.Repeat("0", 40)
		refused("another blob id in the block", wteAfterMergeOK(g, g, h, &bad, p, squash), "the block lists")
		bad.files = good.files[:1]
		refused("a file the block leaves out", wteAfterMergeOK(g, g, h, &bad, p, squash), "the block lists")

		// Without a PR the e2e stage's worktree is read, with uncommitted files.
		s.git(s.repo, "checkout", "-q", "--detach", squash)
		tree := func(name, text string) { temphome.Write(tb, filepath.Join(s.repo, name), text) }
		tree("a_test.go", "2\r\n")
		refused("a worktree without the new test", wteCarriedOK(g, temp, good.files, ""), "does not give n_test.go")
		tree("n_test.go", "1\n")
		refused("a worktree with H's files", wteCarriedOK(g, temp, good.files, ""), "")
		tree("a_test.go", "3\n")
		refused("an edit in the worktree", wteCarriedOK(g, temp, good.files, ""), "of a_test.go, H has")
		// Its PR's head counts once there is one, whatever the worktree holds.
		carry := commit(squash, "a_test.go=2", "n_test.go=1")
		tree("a_test.go", "3\n")
		refused("a PR head with H's files", wteCarriedOK(g, temp, good.files, carry), "")
		s.git(s.repo, "checkout", "-q", "--", ".")
		refused("an edit in the PR", wteCarriedOK(g, temp, good.files, commit(carry, "a_test.go=4")), "is superseded")
		refused("a revert in the PR", wteCarriedOK(g, temp, good.files, squash), "is superseded")

		if err := wteHeadOK(g, h, p); err == nil {
			tb.Error("an H on top of an open PR's head is accepted")
		}
		s.must(wteHeadOK(g, first, p))
	}); e != nil {
		t.Fatal(e)
	}
}

// TestWteAMergedPRNeedsTheBlockAfterTheMerge: the block from before the merge, or one
// that lacks what gives H, is no proof of a merged PR (P-231 (3) and (4)).
func TestWteAMergedPRNeedsTheBlockAfterTheMerge(t *testing.T) {
	old, _ := wteSample()
	if _, err := wteParse(old, true); err == nil || !strings.Contains(err.Error(), "the PR has merged") {
		t.Fatalf("the judge says %v of the block from before the merge", err)
	}
	c := strings.Repeat("c", 40)
	lines := []string{"- P: `" + c + "`, squash commit `" + c + "`.", "- Listed file: `M` `a_test.go`, blob `" + c + "`", "- Bundle of H: `dHJlZQ==`"}
	block := func(ls []string) string {
		d := strings.Replace(old, "## No-lane proof (P-224): again", wteMergedHeading, 1)
		return strings.Replace(d, "\n\n### Runs on H", "\n"+strings.Join(ls, "\n")+"\n\n### Runs on H", 1)
	}
	b, err := wteParse(block(lines), true)
	if err != nil || b.merged == nil || len(b.merged.files) != 1 || string(b.merged.bundle) != "tree" {
		t.Fatalf("a whole block is read as %+v, %v", b.merged, err)
	}
	for i := range lines {
		if _, err := wteParse(block(slices.Delete(slices.Clone(lines), i, i+1)), true); err == nil || !strings.Contains(err.Error(), "lacks") {
			t.Errorf("without %q the judge says %v", lines[i], err)
		}
	}
	// The counts of runs start from zero on H (P-231 (2)).
	const earlier = "\nold\n| Windows | *Coverage*, run 1 | 2025-12-31T01:00:00Z | 2025-12-31T02:00:00Z | 0, without a figure |\n"
	b, err = wteParse(strings.Replace(block(lines), "\nold\n", earlier, 1), true)
	if err != nil || b.hosts[1].earlier != 0 {
		t.Errorf("a run on a head before the merge counts on H: %+v, %v", b.hosts, err)
	}
	if b, err = wteParse(strings.Replace(old, "\nold\n", earlier, 1), false); err != nil || b.hosts[1].earlier != 1 {
		t.Errorf("before the merge that run does not count: %+v, %v", b.hosts, err)
	}
}
