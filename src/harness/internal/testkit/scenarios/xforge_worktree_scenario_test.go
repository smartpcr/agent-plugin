//go:build scenario

package scenarios

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The scenarios of batch 54.7 on worktrees (harness:DSH-M5 Stage 7.5). The
// "evidence: <listing>:" lines are the listings the batch requires
// (tools/harness-gate/guarded).

// xfEntries are the entries of the default-off bundles x.worktree and x.forge,
// which no shipped profile stacks, and a writable workspace. A confined start gets
// a minute (in nanoseconds), as an operator may set: a create is some twenty of
// them, and on a loaded Windows machine one can pass the 5 s default.
const xfEntries = `- id: sandbox.local
  merge:
    probeTimeout: 60000000000
    launchTimeout: 60000000000
- id: sandbox.policy
  merge:
    defaultMode: workspace-write
- insert:
    - {id: worktree.service, name: x.worktree.service}
    - {id: worktree.tools, name: x.worktree.tools}
    - {id: forge.registry, name: x.forge.registry}
    - {id: forge.github, name: x.forge.github}
    - {id: forge.gitlab, name: x.forge.gitlab}
    - {id: forge.bind, name: x.forge.bind}
    - {id: forge.ui, name: x.forge.ui}
`

// xfRepo is a scratch repository with its worktrees and branches as they were
// before the scenario.
type xfRepo struct {
	dir      string
	trees    string
	branches []string
}

// xfRepos lists the worktrees and branches of dirs now, logs them as the batch's
// before listings, and registers the cleanup that takes away what the scenario
// left, logs the after listings and requires them to equal the before ones.
func xfRepos(t *testing.T, s *scenario.S, dirs ...string) []xfRepo {
	t.Helper()
	repos := make([]xfRepo, len(dirs))
	for i, d := range dirs {
		repos[i] = xfRepo{dir: d, trees: isoGit(t, d, "worktree", "list"), branches: isoBranches(t, d)}
		t.Logf("evidence: worktrees before: %s: %q", filepath.Base(d), repos[i].trees)
		t.Logf("evidence: branches before: %s: %q", filepath.Base(d), repos[i].branches)
	}
	t.Logf("evidence: versions: %s", isoGit(t, dirs[0], "--version"))
	s.Cleanup(func() {
		for _, r := range repos {
			isoClean(t, r.dir, r.trees, r.branches)
		}
	})
	return repos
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
// many files and the host is killed while Git holds the new checkout's index; a
// new host starts on the same home; and the second session is deleted;
// Then the first checkout is gone and its branch, with the commit, remains; the
// second is there with its file, and the new host's log names the checkout, the file
// and the two commands that remove it; that log names the third as
// uncertain with its path and the two commands, its session's panel shows it as
// uncertain, and its directory, registration and branch are all still there.
//
// Cleanup: the reported commands run as a person would run them, and what they
// refuse is named; the checkouts and branches left are removed, after which git
// worktree list and the branches equal those from before.
//
//dsh:scenario DH-E-XFORGE-2
func TestWorktreesOutliveArchiveDeleteAndCrash(t *testing.T) {
	scenario.Run(t, "DH-E-XFORGE-2", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 25 * time.Minute, Bin: true, Programs: []string{"git"},
	}, func(s *scenario.S) {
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
		repos := xfRepos(t, s, dirs...)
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
		// The answer never comes: the host dies first.
		req, err := http.NewRequestWithContext(s.Context(), http.MethodPost, c.origin+"/sessions/"+sids[2]+"/worktree", strings.NewReader(url.Values{"name": {"killed"}, "from": {"wide"}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		go func() {
			if resp, err := c.http.Do(req); err == nil {
				resp.Body.Close()
			}
		}()
		lock := filepath.Join(dirs[2], ".git", "worktrees", "killed", "index.lock")
		if !pollUntil(2*time.Minute, 5*time.Millisecond, func() bool { return xcExists(lock) }) {
			t.Fatalf("Git never held %s:\n%s", lock, host.h.output())
		}
		rcCrash(t, host.h, s.Home)
		n := xfCount(lostPath)
		t.Logf("evidence: DH-E-XFORGE-2 killed with %d of %d files checked out", n, xfFiles)
		if n >= xfFiles {
			t.Fatalf("the host died after Git had written all %d files; the scenario did not kill it mid-checkout", n)
		}

		again := uisetWeb(t, s.Home, env, s.Bin, layer)
		s.Cleanup(again.stop)
		c = xfClient(t, s, again)
		uncertain := regexp.MustCompile(`create of worktree [^\n]{0,400}killed is uncertain: [^\n]{0,1000}nothing was removed\. By hand: ([^\n]*worktree remove[^\n]*` + lostBranch + `)`)
		waitUntil(t, 2*time.Minute, "the new host's log to name the uncertain worktree", func() bool { return uncertain.MatchString(xfHostLog(t, again.h, s.Home)) })
		t.Logf("evidence: DH-E-XFORGE-2 uncertain: %s", uncertain.FindString(xfHostLog(t, again.h, s.Home)))
		waitUntil(t, time.Minute, "the panel to show the uncertain worktree", func() bool { return strings.Contains(xfPanel(c, sids[2]), `data-state="uncertain"`) })
		if !xcExists(lostPath) || !isoListed(t, dirs[2], lostPath) || !slices.ContainsFunc(isoBranches(t, dirs[2]), func(b string) bool { return strings.HasPrefix(b, lostBranch+" ") }) {
			t.Errorf("after the restart: directory %v, listed %v, branches %q; want nothing removed", xcExists(lostPath), isoListed(t, dirs[2], lostPath), isoBranches(t, dirs[2]))
		}
		// Here, and not before the kill: the notice of its move into the worktree
		// waits in the session's inbox for a first turn, and a host does not let go
		// of a session with input waiting (conversation.Release), so the host that
		// made the worktree answers 409 session/writer-held.
		if code, body := c.send(http.MethodDelete, "/sessions/"+sids[1], url.Values{}, "application/json"); code/100 != 2 {
			t.Fatalf("deleting the second session answered %d: %s", code, body)
		}
		kept := regexp.MustCompile(`worktree [^\n]{0,400}dirty of session ` + sids[1] + ` is kept: it has uncommitted files \[\\?"` + regexp.QuoteMeta(draft) + `\\?"\]\. By hand: ([^\n]*worktree remove[^\n]*` + dirtyBranch + `)`)
		waitUntil(t, 2*time.Minute, "the host's log to name the uncommitted file", func() bool { return kept.MatchString(xfHostLog(t, again.h, s.Home)) })
		t.Logf("evidence: DH-E-XFORGE-2 retained: %s", kept.FindString(xfHostLog(t, again.h, s.Home)))
		if b, err := os.ReadFile(filepath.Join(dirtyPath, draft)); err != nil || string(b) != "not committed\n" || !isoListed(t, dirs[1], dirtyPath) {
			t.Errorf("the deleted session's checkout: its file is %q (%v), listed %v; want both as they were", b, err, isoListed(t, dirs[1], dirtyPath))
		}
		again.stop()

		for _, x := range []struct{ repo, path, branch string }{{repos[1].dir, dirtyPath, dirtyBranch}, {repos[2].dir, lostPath, lostBranch}} {
			for _, args := range [][]string{{"worktree", "remove", x.path}, {"branch", "-d", x.branch}} {
				if out, err := isoCommand(t, x.repo, args...).CombinedOutput(); err != nil {
					t.Logf("evidence: DH-E-XFORGE-2 the reported git %s %s of %s refused: %q", args[0], args[1], filepath.Base(x.path), strings.TrimSpace(string(out)))
				}
			}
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
