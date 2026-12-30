package worktree_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	// The event types dsh declares, so the reader of its session log knows them.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// TestMain also makes a copy of this binary the gitCommand of a host: started
// with the seam's own first options, it is the holding Git of holdingGit.
func TestMain(m *testing.M) {
	if len(os.Args) > 3 && os.Args[1] == "-c" && os.Args[2] == "core.fsmonitor=false" {
		os.Exit(heldGit(os.Args[1:]))
	}
	// These tests wait for Git to start, not for a processor: on Windows more of
	// them at once start no more Git, and each takes longer. -parallel overrides it.
	if err := flag.Set("test.parallel", strconv.Itoa(min(8, runtime.GOMAXPROCS(0)))); err != nil {
		panic(err)
	}
	dshbin.Main(m)
}

// The files beside the holding Git: while hold exists the checkout waits, and
// held is written once it does.
const (
	holdFile = "hold"
	heldFile = "held"
)

// holdingGit is a Git that stops before it fills a worktree, with the directory
// of its hold file.
func holdingGit(t *testing.T) (command, dir string) {
	t.Helper()
	dir = t.TempDir()
	command = filepath.Join(dir, "git")
	if runtime.GOOS == "windows" {
		command += ".exe"
	}
	b, err := os.ReadFile(must(os.Executable()))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(command, b, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, holdFile), "")
	// Registered after TempDir, so a Git that outlives its host ends first.
	t.Cleanup(func() { _ = os.Remove(filepath.Join(dir, holdFile)) })
	return command, dir
}

func heldGit(args []string) int {
	dir := filepath.Dir(must(os.Executable()))
	if slices.Contains(args, "checkout") && exists(filepath.Join(dir, holdFile)) {
		_ = os.WriteFile(filepath.Join(dir, heldFile), nil, 0o644)
		ctx, cancel := context.WithTimeout(bg, 5*time.Minute)
		defer cancel()
		_ = procwait.Poll(ctx, func() bool { return !exists(filepath.Join(dir, holdFile)) })
		return 1
	}
	env := subprocess.Env(os.Environ())
	path, err := subprocess.Lookup("git", env)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 127
	}
	res, err := subprocess.Run(bg, subprocess.Spec{Argv: append([]string{path}, args...), Env: env,
		Launch: sandbox.Trusted("worktree test: the lane's git")}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 126
	}
	_, _ = os.Stdout.Write(res.Stdout.Bytes)
	_, _ = os.Stderr.Write(res.Stderr.Bytes)
	return res.ExitCode
}

// route is the fake model: it answers one request with the call set by next,
// and every other one with text.
type route struct {
	mu   sync.Mutex
	call string
	url  string
}

func newRoute(t *testing.T) *route {
	r := &route{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		call := r.call
		r.call = ""
		r.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if call != "" {
			fmt.Fprintf(w, "event: tool\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"tool_calls\"}\n\n", call)
			return
		}
		fmt.Fprint(w, "event: text\ndata: {\"text\":\"ok\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

func (r *route) next(tool string, args map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.call = string(must(json.Marshal(map[string]any{"id": "call-" + tool, "name": tool, "args": args})))
}

// hostLayer mounts x.worktree over gitCommand and the sleep tool on the fake
// route. The sandbox is open, so that every lane can start the holding Git, and
// its launch limit of 60 s, not 5 s, leaves a busy machine time to start each one.
func hostLayer(url, gitCommand string) string {
	return fmt.Sprintf(`- insert:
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
- id: sandbox.local
  merge:
    launchTimeout: 60000000000
`, url, gitCommand)
}

var runLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

// Scenario: Kill mid-create is repairable. The real host is killed when the
// branch and the worktree's registration exist and its files do not; the next
// host reports the create uncertain and deletes nothing, and Restore finishes it.
// Not parallel: the hosts start Git through the real sandbox's launcher, which
// the package's other Git runs can slow down.
func TestKillMidCreateIsRepairable(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the dsh binary")
	}
	l := temphome.New(t)
	repo := scratch(t)
	model := newRoute(t)
	command, dir := holdingGit(t)
	temphome.Layer(t, l.Root(), profile.Headless, hostLayer(model.url, command))
	start := func(words ...string) *launcher.Host {
		return launcher.Spawn(t, launcher.Program{Argv: append([]string{dshbin.Path(t, "testhook"), "--home", l.Root(), "headless"}, words...),
			Env: []string{"DSH_HOME=" + l.Root(), "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}, Dir: repo})
	}
	var id session.ID
	// An enter starts Git many times, so slow starts add up to minutes.
	await := func(h *launcher.Host, what string, fact func() bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(bg, 10*time.Minute)
		defer cancel()
		ended := func() bool {
			select {
			case <-h.Process.Exited():
				return true
			default:
				return false
			}
		}
		if err := procwait.Poll(ctx, func() bool { return fact() || ended() }); err != nil || !fact() {
			t.Fatalf("%s: never seen (host ended %v, %v):\n%s\nresults:\n%s", what, ended(), err, h.Stderr.String(), resultsOf(t, l, id))
		}
	}
	kill := func(h *launcher.Host) {
		t.Helper()
		if err := h.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if !h.Await(time.Minute) {
			t.Fatal("the killed host did not exit")
		}
	}

	// The first enter in the repository needs an approval, which a run with
	// nobody to ask does not get.
	model.next("enter_worktree", map[string]string{"name": "crash"})
	h := start("--approval-policy", "never", "enter a worktree")
	if !h.Await(2*time.Minute) || h.Process.ExitCode() != 0 {
		t.Fatalf("the first run exited %d:\n%s", h.Process.ExitCode(), h.Stderr.String())
	}
	m := runLine.FindStringSubmatch(h.Stderr.String())
	if m == nil {
		t.Fatalf("no run line:\n%s", h.Stderr.String())
	}
	id = session.ID(m[1])
	if b := branches(t, repo); len(b) != 1 || !strings.Contains(resultsOf(t, l, id), "rejected") {
		t.Fatalf("an unapproved enter: branches %v, results %s\nstderr:\n%s", b, resultsOf(t, l, id), h.Stderr.String())
	}

	// The session enters once through the seam: later enters need no approval.
	resume(t, l, repo, id, func(r *rig) {
		must(r.Create(bg, id, worktree.CreateRequest{Name: "before"}))
		must(r.Exit(bg, id))
	})

	model.next("enter_worktree", map[string]string{"name": "crash"})
	h = start("--session", string(id), "enter a worktree")
	await(h, "the checkout of the new worktree", func() bool { return exists(filepath.Join(dir, heldFile)) })
	kill(h)
	path := filepath.Join(repo, ".agents", "worktrees", "crash")
	there := func(when string) {
		t.Helper()
		if !exists(path) || exists(filepath.Join(path, "a.txt")) || !slices.Contains(branches(t, repo), "dsh-crash") {
			t.Fatalf("%s: directory %v, files %v, branches %v; want an empty worktree on dsh-crash", when, exists(path), exists(filepath.Join(path, "a.txt")), branches(t, repo))
		}
	}
	there("after the kill")

	// The sleep tool keeps the next host up until its sweep has reported.
	model.next("testkit_sleep", map[string]string{})
	h = start("--session", string(id), "again")
	await(h, "the uncertain create", func() bool { return strings.Contains(h.Stderr.String(), "is uncertain") })
	if s := h.Stderr.String(); !strings.Contains(s, "crash") || !strings.Contains(s, "nothing was removed") {
		t.Fatalf("the report does not name the worktree:\n%s", s)
	}
	kill(h)
	there("after the restart")

	resume(t, l, repo, id, func(r *rig) {
		ps := must(r.Pending(bg, id))
		if len(ps) != 1 || ps[0].Kind != worktree.KindCreate || ps[0].State != worktree.Uncertain || ps[0].Branch != "dsh-crash" {
			t.Fatalf("pending %+v, want the create of dsh-crash uncertain", ps)
		}
		got, err := r.Restore(bg, id, ps[0].ID)
		if err != nil || !got.Completed {
			t.Fatalf("restore: %+v %v", got, err)
		}
		if b, err := os.ReadFile(filepath.Join(path, "a.txt")); err != nil || string(b) != "one\n" {
			t.Fatalf("the restored a.txt is %q: %v", b, err)
		}
		if ps := must(r.Pending(bg, id)); len(ps) != 0 {
			t.Fatalf("pending after the restore: %+v", ps)
		}
	})
}

// resume runs do in this process as the only host of the home, with session id
// open, and closes both.
func resume(t *testing.T, l home.Layout, repo string, id session.ID, do func(r *rig)) {
	t.Helper()
	r := openRig(t, worktree.Config{}, l, repo)
	h, _, err := r.svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	must(r.wd.Attach(bg, h, nil))
	do(r)
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.Seam.Close()
	if err := r.st.Close(bg); err != nil {
		t.Fatal(err)
	}
}

// resultsOf is the tool results in the session's log.
func resultsOf(t *testing.T, l home.Layout, id session.ID) string {
	t.Helper()
	st := must(sqlite.OpenHome(bg, l))
	defer func() { _ = st.Close(bg) }()
	rd := must(st.OpenRead(bg, string(id)))
	defer func() { _ = rd.Close(bg) }()
	var out []string
	for _, r := range must(rd.Read(bg, 0, 0, store.ReadOptions{})) {
		if r.Type == "tool/result" || strings.HasPrefix(r.Type, "approval/") {
			out = append(out, r.Type+" "+r.Payload)
		}
	}
	return strings.Join(out, "\n")
}
