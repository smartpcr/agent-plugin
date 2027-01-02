//go:build scenario

package scenarios

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The scenarios of batch 54.7 on worktrees (harness:DSH-M5 Stage 7.5). The
// "evidence: <listing>:" lines are the listings the batch requires
// (tools/harness-gate/guarded).

// xfWorktreeEntries are the entries of the default-off bundle x.worktree, which no
// shipped profile stacks, and a writable workspace. A confined start gets
// a minute (in nanoseconds), as an operator may set: a create is some twenty of
// them, and on a loaded Windows machine one can pass the 5 s default.
const xfWorktreeEntries = `- id: sandbox.local
  merge:
    probeTimeout: 60000000000
    launchTimeout: 60000000000
- id: sandbox.policy
  merge:
    defaultMode: workspace-write
- insert:
    - {id: worktree.service, name: x.worktree.service}
    - {id: worktree.tools, name: x.worktree.tools}
`

// xfEntries adds the default-off bundle x.forge, whose panel needs the web host.
const xfEntries = xfWorktreeEntries + `- insert:
    - {id: forge.registry, name: x.forge.registry}
    - {id: forge.github, name: x.forge.github}
    - {id: forge.gitlab, name: x.forge.gitlab}
    - {id: forge.bind, name: x.forge.bind}
    - {id: forge.ui, name: x.forge.ui}
`

// xfRepos lists the worktrees and branches of dirs now, logs them as the batch's
// before listings, and registers with cleanup, one for each repository, what takes
// away what the scenario left there, logs the after listings and requires them to
// equal the before ones. cleanup is s.Cleanup, or t.Cleanup in a route's subtest,
// which must log its own listings.
func xfRepos(t *testing.T, cleanup func(func()), dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		trees, branches := isoGit(t, d, "worktree", "list"), isoBranches(t, d)
		cleanup(func() { isoClean(t, d, trees, branches) })
		t.Logf("evidence: worktrees before: %s: %q", filepath.Base(d), trees)
		t.Logf("evidence: branches before: %s: %q", filepath.Base(d), branches)
	}
}

// xfVersionText is a version in what a program prints for --version.
var xfVersionText = regexp.MustCompile(`\d+(\.\d+)+[^\s,()]*`)

// xfVersions logs the versions line of the batch: what each program answers for
// --version, as "<name> <version>"; programs holds a name and its executable in turn.
func xfVersions(t *testing.T, programs ...string) {
	t.Helper()
	var all []string
	for i := 0; i+1 < len(programs); i += 2 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		out, err := exec.CommandContext(ctx, programs[i+1], "--version").Output()
		cancel()
		v := xfVersionText.FindString(string(out))
		if err != nil || v == "" {
			t.Fatalf("%s --version printed %q (%v), no version", programs[i], out, err)
		}
		all = append(all, programs[i]+" "+v)
	}
	t.Logf("evidence: versions: %s", strings.Join(all, ", "))
}

// xfByHand are the commands line, a log line of x.worktree, names after
// "By hand: ", each as its words. The log writes the list quoted, and the message
// that holds it quoted again where its format asks for that.
func xfByHand(t *testing.T, line string) [][]string {
	t.Helper()
	_, list, ok := strings.Cut(line, "By hand: ")
	if strings.HasPrefix(list, `[\"`) {
		var err error
		if list, err = strconv.Unquote(`"` + list + `"`); err != nil {
			t.Fatalf("reading the commands of %s: %v", line, err)
		}
	}
	words := func(s string) []string {
		var out []string
		for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
			w, _, _ := strings.Cut(s, " ")
			if q, err := strconv.QuotedPrefix(s); err == nil {
				s = s[len(q):]
				w, _ = strconv.Unquote(q)
			} else {
				s = s[len(w):]
			}
			out = append(out, w)
		}
		return out
	}
	var cmds [][]string
	for _, c := range words(strings.TrimSuffix(strings.TrimPrefix(list, "["), "]")) {
		cmds = append(cmds, words(c))
	}
	if !ok || len(cmds) == 0 {
		t.Fatalf("no command to run by hand in %s", line)
	}
	return cmds
}

// xfReported requires cmds, the commands a log line reported, to be the removal
// of the checkout path of repo and the deletion of branch there, and returns what
// runs each as a person would: its exact words, and nothing added.
func xfReported(t *testing.T, cmds [][]string, repo, path, branch string) (remove, unbranch func() (string, error)) {
	t.Helper()
	same := func(a, b string) bool {
		x, errA := os.Stat(a)
		y, errB := os.Stat(b)
		return errA == nil && errB == nil && os.SameFile(x, y)
	}
	if len(cmds) != 2 || len(cmds[0]) != 6 || len(cmds[1]) != 6 ||
		!slices.Equal(cmds[0][:2], []string{"git", "-C"}) || !same(cmds[0][2], repo) || !slices.Equal(cmds[0][3:5], []string{"worktree", "remove"}) || !same(cmds[0][5], path) ||
		!slices.Equal(cmds[1][:2], []string{"git", "-C"}) || !same(cmds[1][2], repo) || !slices.Equal(cmds[1][3:], []string{"branch", "-d", branch}) {
		t.Fatalf("the reported commands are %q; want the removal of %s and of branch %s in %s", cmds, path, branch, repo)
	}
	run := func(argv []string) func() (string, error) {
		return func() (string, error) {
			cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), "LC_ALL=C")
			out, err := cmd.CombinedOutput()
			t.Logf("evidence: DH-E-XFORGE-2 the reported %q answered %q (%v)", argv, strings.TrimSpace(string(out)), err)
			return string(out), err
		}
	}
	return run(cmds[0]), run(cmds[1])
}

// xfHasBranch reports whether repo has the local branch name.
func xfHasBranch(t *testing.T, repo, name string) bool {
	t.Helper()
	return slices.ContainsFunc(isoBranches(t, repo), func(b string) bool { return strings.HasPrefix(b, name+" ") })
}

// xfPrepare grants the sandbox dirs on Windows, where a write root needs its
// owner's consent before the first confined start (dsh sandbox prepare).
func xfPrepare(t *testing.T, s *scenario.S, home string, dirs ...string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	for _, d := range dirs {
		if r := runDsh(t, 2*time.Minute, []string{"DSH_HOME=" + home}, s.Bin, "--home", home, "sandbox", "prepare", "--yes", d); r.code != 0 {
			t.Fatalf("dsh sandbox prepare %s: exit %d\n%s%s", d, r.code, r.stdout, r.stderr)
		}
	}
}

// xfHostLog is what the host of home logged: its terminal's output, whose lines a
// terminal may have wrapped, and every log file of the home.
func xfHostLog(t *testing.T, h *dshHost, home string) string {
	t.Helper()
	out := strings.NewReplacer("\r", "", "\n", "").Replace(plainText(h.output()))
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(filepath.Base(p), ".log") {
			if b, err := os.ReadFile(p); err == nil {
				out += "\n" + string(b)
			}
		}
		return nil
	})
	return out
}

// xfSession starts a session in dir as the page's new-session form does.
func xfSession(t *testing.T, c *storageClient, dir string) string {
	t.Helper()
	var ws struct {
		ID string `json:"id"`
	}
	if code, body := c.call(http.MethodPost, "/workspaces", url.Values{"path": {dir}}, &ws); ws.ID == "" {
		t.Fatalf("adding %s as a workspace answered %d: %s", dir, code, body)
	}
	var made struct {
		Session string `json:"session"`
	}
	if code, body := c.call(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"xf-" + filepath.Base(dir)}}, &made); made.Session == "" {
		t.Fatalf("starting a session in %s answered %d: %s", dir, code, body)
	}
	return made.Session
}

// xfCheckout is where a worktree of repo named name is, and its branch.
func xfCheckout(repo, name string) (path, branch string) {
	return filepath.Join(repo, ".agents", "worktrees", name), "dsh-" + name
}

// xfFiles is how many files xfWideBase puts in a checkout: enough for Git to be
// still writing them when the host is killed.
const xfFiles = 30000

// xfWideBase gives repo a branch named base whose tree holds xfFiles files, and
// merges it into the current branch without taking any of them: a branch started
// from base is merged, so `git branch -d` deletes it.
func xfWideBase(t *testing.T, repo, base string) {
	t.Helper()
	var b strings.Builder
	body := strings.Repeat("a file of a wide checkout\n", 40)
	fmt.Fprintf(&b, "blob\nmark :1\ndata %d\n%s\n", len(body), body)
	fmt.Fprintf(&b, "commit refs/heads/%s\ncommitter dsh scenario <scenario@dsh.invalid> 1700000000 +0000\ndata 4\nwide\n", base)
	fmt.Fprintf(&b, "from %s\n", isoGit(t, repo, "rev-parse", "HEAD"))
	for i := range xfFiles {
		fmt.Fprintf(&b, "M 100644 :1 wide/%03d/%05d.txt\n", i/100, i)
	}
	b.WriteString("\ndone\n")
	cmd := isoCommand(t, repo, "fast-import", "--quiet", "--done")
	cmd.Stdin = strings.NewReader(b.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v\n%s", err, out)
	}
	git(t, repo, "merge", "-q", "-s", "ours", "-m", "keep the tree", base)
}

// TestWorktreesOutliveArchiveDeleteAndCrash is the DH-E-XFORGE-2 scenario
// (areas/x-forge-worktree.md; impl.md step 54.7; DH-D-XFORGE-2): what a cleanup
// takes away and what it leaves, and a host killed while Git fills a checkout.
//
// Given three Git repositories, the built dsh web host with x.worktree and
// x.forge mounted and the real sandbox in workspace-write, and a session in each
// repository; the first session's worktree holds a commit and nothing else, the
// second's an uncommitted file;
// When the first session is archived; the third creates a worktree of a base with
// many files and the host is killed while Git holds the new checkout's index and
// writes the files; a
// new host starts on the same home; and the second session is deleted;
// Then the first checkout is gone and its branch, with the commit, remains; the
// second is there with its file, and the new host's log names the checkout, the file
// and the two commands that remove it; that log names the third as
// uncertain with its path and the two commands, its session's panel shows it as
// uncertain, and its directory, registration and branch are all still there.
//
// The two commands the log reports for each name its repository, checkout and
// branch. Run word for word, those of the second refuse while the file is there and
// remove the checkout and the branch once the user took the file away; those of the
// third refuse, because the files Git never wrote count as changes, and remove
// nothing.
//
// Cleanup: the checkouts and branches left are removed, repository by repository,
// after which git worktree list and the branches equal those from before.
//
//dsh:scenario DH-E-XFORGE-2
func TestWorktreesOutliveArchiveDeleteAndCrash(t *testing.T) {
	scenario.Run(t, "DH-E-XFORGE-2", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 25 * time.Minute, Bin: true, Programs: []string{"git"},
	}, func(s *scenario.S) {
		xcPreflight(t, "git", "git", "--version")
		var dirs []string
		for _, n := range []string{"clean", "dirty", "killed"} {
			d := filepath.Join(s.Workspace, n)
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			scratchRepo(t, d)
			dirs = append(dirs, d)
		}
		xfWideBase(t, dirs[2], "wide")
		xfRepos(t, s.Cleanup, dirs...)
		xfVersions(t, "git", "git")
		xfPrepare(t, s, s.Home, dirs...)

		layer := writeLayer(t, s19NoOpen+xfEntries)
		env := []string{"DSH_HOME=" + s.Home}
		host := uisetWeb(t, s.Home, env, s.Bin, layer)
		s.Cleanup(host.stop) // before the repositories' cleanup, which it would hold up
		c := xfClient(t, s, host)
		var sids []string
		for _, d := range dirs {
			sids = append(sids, xfSession(t, c, d))
		}
		create := func(i int, name string) (path, branch string) {
			t.Helper()
			if code, body := c.send(http.MethodPost, "/sessions/"+sids[i]+"/worktree", url.Values{"name": {name}}, "application/json"); code/100 != 2 {
				t.Fatalf("creating worktree %s answered %d: %s", name, code, body)
			}
			path, branch = xfCheckout(dirs[i], name)
			waitUntil(t, 2*time.Minute, "the worktree "+name, func() bool {
				return xcExists(filepath.Join(path, "README.md")) && isoListed(t, dirs[i], path) &&
					strings.Contains(xfPanel(c, sids[i]), `data-worktree="`)
			})
			return path, branch
		}

		cleanPath, cleanBranch := create(0, "clean")
		if err := os.WriteFile(filepath.Join(cleanPath, "work.txt"), []byte("committed work\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, cleanPath, "add", "work.txt")
		git(t, cleanPath, "commit", "-q", "-m", "work")
		tip := isoGit(t, cleanPath, "rev-parse", "HEAD")
		dirtyPath, dirtyBranch := create(1, "dirty")
		const draft = "draft-of-the-user.txt"
		if err := os.WriteFile(filepath.Join(dirtyPath, draft), []byte("not committed\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		if code, body := c.send(http.MethodPost, "/sessions/"+sids[0]+"/archive", url.Values{}, "application/json"); code/100 != 2 {
			t.Fatalf("archiving the first session answered %d: %s", code, body)
		}
		waitUntil(t, 2*time.Minute, "the clean checkout of the archived session to go", func() bool { return !xcExists(cleanPath) && !isoListed(t, dirs[0], cleanPath) })
		if got := isoGit(t, dirs[0], "rev-parse", cleanBranch); got != tip {
			t.Errorf("branch %s of the archived session is at %s, want its commit %s", cleanBranch, got, tip)
		}

		lostPath, lostBranch := xfCheckout(dirs[2], "killed")
		// Found before the create: looking for the host and killing it through a
		// shell takes seconds on a busy machine, in which Git writes every file.
		pid := rcHostPID(t, host.h, s.Home)
		victim, err := os.FindProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		// The answer never comes: the host dies first.
		reqCtx, cancel := context.WithCancel(s.Context())
		answered := make(chan struct{})
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.origin+"/sessions/"+sids[2]+"/worktree", strings.NewReader(url.Values{"name": {"killed"}, "from": {"wide"}}.Encode()))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		client := c.http
		release := func() { cancel(); <-answered }
		t.Cleanup(release)
		go func() {
			defer close(answered)
			if resp, err := client.Do(req); err == nil {
				resp.Body.Close()
			}
		}()
		lock, first := filepath.Join(dirs[2], ".git", "worktrees", "killed", "index.lock"), filepath.Join(lostPath, "wide", "000")
		if !pollUntil(2*time.Minute, 5*time.Millisecond, func() bool { return xcExists(lock) && xcExists(first) }) {
			t.Fatalf("Git never held %s with %s made:\n%s", lock, first, host.h.output())
		}
		if err := victim.Kill(); err != nil {
			t.Fatalf("killing the host (pid %d): %v", pid, err)
		}
		goneWithin(t, pid, "the killed host", 30*time.Second)
		if !host.h.await(time.Minute) {
			t.Errorf("the terminal host (pid %d) still runs a minute after its host (pid %d) was killed", host.h.pid(), pid)
		}
		release()
		n := xfCount(lostPath)
		t.Logf("evidence: DH-E-XFORGE-2 killed with %d of %d files checked out", n, xfFiles)
		if n >= xfFiles {
			t.Fatalf("the host died after Git had written all %d files; the scenario did not kill it mid-checkout", n)
		}

		again := uisetWeb(t, s.Home, env, s.Bin, layer)
		s.Cleanup(again.stop)
		c = xfClient(t, s, again)
		uncertain := regexp.MustCompile(`create of worktree [^\n]{0,400}killed is uncertain: [^\n]{0,1000}nothing was removed\. By hand: \[[^\]\n]*\]`)
		waitUntil(t, 2*time.Minute, "the new host's log to name the uncertain worktree", func() bool { return uncertain.MatchString(xfHostLog(t, again.h, s.Home)) })
		lost := uncertain.FindString(xfHostLog(t, again.h, s.Home))
		t.Logf("evidence: DH-E-XFORGE-2 uncertain: %s", lost)
		waitUntil(t, time.Minute, "the panel to show the uncertain worktree", func() bool { return strings.Contains(xfPanel(c, sids[2]), `data-state="uncertain"`) })
		if !xcExists(lostPath) || !isoListed(t, dirs[2], lostPath) || !xfHasBranch(t, dirs[2], lostBranch) {
			t.Errorf("after the restart: directory %v, listed %v, branches %q; want nothing removed", xcExists(lostPath), isoListed(t, dirs[2], lostPath), isoBranches(t, dirs[2]))
		}
		// Here, and not before the kill: the notice of its move into the worktree
		// waits in the session's inbox for a first turn, and a host does not let go
		// of a session with input waiting (conversation.Release), so the host that
		// made the worktree answers 409 session/writer-held.
		if code, body := c.send(http.MethodDelete, "/sessions/"+sids[1], url.Values{}, "application/json"); code/100 != 2 {
			t.Fatalf("deleting the second session answered %d: %s", code, body)
		}
		kept := regexp.MustCompile(`worktree [^\n]{0,400}dirty of session ` + sids[1] + ` is kept: it has uncommitted files \[\\?"` + regexp.QuoteMeta(draft) + `\\?"\]\. By hand: \[[^\]\n]*\]`)
		waitUntil(t, 2*time.Minute, "the host's log to name the uncommitted file", func() bool { return kept.MatchString(xfHostLog(t, again.h, s.Home)) })
		retained := kept.FindString(xfHostLog(t, again.h, s.Home))
		t.Logf("evidence: DH-E-XFORGE-2 retained: %s", retained)
		if b, err := os.ReadFile(filepath.Join(dirtyPath, draft)); err != nil || string(b) != "not committed\n" || !isoListed(t, dirs[1], dirtyPath) {
			t.Errorf("the deleted session's checkout: its file is %q (%v), listed %v; want both as they were", b, err, isoListed(t, dirs[1], dirtyPath))
		}
		again.stop()

		remove, unbranch := xfReported(t, xfByHand(t, retained), dirs[1], dirtyPath, dirtyBranch)
		if out, err := remove(); err == nil || !strings.Contains(out, "modified or untracked") || !xcExists(filepath.Join(dirtyPath, draft)) {
			t.Errorf("removing the dirty checkout by hand: %q (%v); want Git to refuse for the user's file and keep it", out, err)
		}
		if out, err := unbranch(); err == nil || !xfHasBranch(t, dirs[1], dirtyBranch) {
			t.Errorf("deleting the branch of the dirty checkout: %q (%v); want a refusal while it is checked out", out, err)
		}
		if err := os.Remove(filepath.Join(dirtyPath, draft)); err != nil {
			t.Fatal(err)
		}
		if out, err := remove(); err != nil || xcExists(dirtyPath) || isoListed(t, dirs[1], dirtyPath) {
			t.Errorf("removing the checkout once the file is gone: %q (%v); want it removed", out, err)
		}
		if out, err := unbranch(); err != nil || xfHasBranch(t, dirs[1], dirtyBranch) {
			t.Errorf("deleting its branch: %q (%v); want it deleted", out, err)
		}

		remove, unbranch = xfReported(t, xfByHand(t, lost), dirs[2], lostPath, lostBranch)
		if out, err := remove(); err == nil || !strings.Contains(out, "modified or untracked") || !isoListed(t, dirs[2], lostPath) {
			t.Errorf("removing the half-made checkout by hand: %q (%v); want Git to refuse for the files it never wrote", out, err)
		}
		if out, err := unbranch(); err == nil || !xfHasBranch(t, dirs[2], lostBranch) {
			t.Errorf("deleting the branch of the half-made checkout: %q (%v); want a refusal while it is checked out", out, err)
		}
	})
}

// xfClient is a client signed in to host. A create answers once Git is done, some
// twenty starts later, which a loaded Windows machine takes minutes for.
func xfClient(t *testing.T, s *scenario.S, host uisetHost) *storageClient {
	t.Helper()
	c := storageSignIn(t, s.Context(), host.link)
	c.http.Timeout = 4 * time.Minute
	return c
}

// xfPanel is session sid's forge panel as the host serves it.
func xfPanel(c *storageClient, sid string) string {
	_, body := c.send(http.MethodGet, "/sessions/"+sid+"/forge", nil, "text/html")
	return string(body)
}

// xfCount is how many of xfWideBase's files dir holds.
func xfCount(dir string) int {
	n := 0
	_ = filepath.WalkDir(filepath.Join(dir, "wide"), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}
