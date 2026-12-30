//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// xfForge is one code host of DH-E-XFORGE-3: its client, the test repository, the
// one branch the run may push there, and the batch's listing of what is left.
type xfForge struct {
	client, host, repo, branch, listing string
	made                                int           // the request the run was seen to open, 0 before that
	within                              time.Duration // how long settle tries
	run                                 func(ctx context.Context, stdin, name string, args ...string) (string, error)
}

// xfRequest is a pull request (number) or a merge request (iid) as its host lists it.
type xfRequest struct {
	Number int    `json:"number"`
	IID    int    `json:"iid"`
	State  string `json:"state"`
	// Merged is set once merged: GitHub's list then still says closed.
	Merged *string `json:"merged_at"`
}

func (r xfRequest) id() int    { return max(r.Number, r.IID) }
func (r xfRequest) open() bool { return strings.HasPrefix(r.State, "open") }

// closed is what the cleanup has to reach: closed as the host says it, and unmerged.
func (r xfRequest) closed() bool { return r.State == "closed" && r.Merged == nil }

// api asks the host's API through its client; out, when not nil, takes the JSON answer.
func (f xfForge) api(method, path string, out any, fields ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	prefix := "repos/" + f.repo
	if f.client == "glab" {
		prefix = "projects/" + url.PathEscape(f.repo)
	}
	args := []string{"api", "--hostname", f.host, "--method", method, prefix + path}
	for _, v := range fields {
		args = append(args, "-f", v)
	}
	text, err := f.run(ctx, "", f.client, args...)
	if err == nil && out != nil {
		err = json.Unmarshal([]byte(text), out)
	}
	if err != nil {
		return fmt.Errorf("%s %s of the test repository's %s: %w", f.client, method, path, err)
	}
	return nil
}

// left is what the host holds of the run: every request from the branch, whatever
// its state, and whether the branch is there.
func (f xfForge) left() (reqs []xfRequest, branch bool, err error) {
	owner, _, _ := strings.Cut(f.repo, "/")
	list, refs := "/pulls?state=all&head="+owner+":"+f.branch, "/git/matching-refs/heads/"+f.branch
	if f.client == "glab" {
		list, refs = "/merge_requests?state=all&source_branch="+f.branch, "/repository/branches?search="+f.branch
	}
	var named []struct{ Ref, Name string }
	err = errors.Join(f.api("GET", list, &reqs), f.api("GET", refs, &named))
	for _, n := range named {
		branch = branch || n.Ref == "refs/heads/"+f.branch || n.Name == f.branch
	}
	return reqs, branch, err
}

// settle closes every open request from the branch and deletes the branch, then
// reads both back from the host, until the host lists f.made and every other request
// from the branch as closed and has no branch, or f.within is over. A request in any
// other state, merged among them, is an error, and so is a f.made that is not listed.
// The branch's name is chosen before the run, so what a run that broke off had made is
// found too. The answer is the listing, "" when the run made no request.
func (f xfForge) settle() (string, error) {
	var reqs []xfRequest
	var last error
	if !pollUntil(f.within, 2*time.Second, func() bool {
		var branch bool
		reqs, branch, last = f.left()
		clean := last == nil && !branch
		if f.made != 0 && !slices.ContainsFunc(reqs, func(r xfRequest) bool { return r.id() == f.made }) {
			clean, last = false, errors.Join(last, fmt.Errorf("request #%d, which the run opened, is not listed", f.made))
		}
		for _, r := range reqs {
			if r.closed() {
				continue
			}
			clean = false
			if !r.open() {
				last = errors.Join(last, fmt.Errorf("request #%d has the state %q (merged: %v), want closed", r.id(), r.State, r.Merged != nil))
				continue
			}
			if f.client == "glab" {
				last = errors.Join(last, f.api("PUT", "/merge_requests/"+strconv.Itoa(r.id()), nil, "state_event=close"))
			} else {
				last = errors.Join(last, f.api("PATCH", "/pulls/"+strconv.Itoa(r.id()), nil, "state=closed"))
			}
		}
		if branch {
			ref := "/git/refs/heads/" + f.branch
			if f.client == "glab" {
				ref = "/repository/branches/" + f.branch
			}
			last = errors.Join(last, f.api("DELETE", ref, nil))
		}
		return clean
	}) {
		return "", fmt.Errorf("branch %s or a request from it is not settled at %s; see that it is closed and delete the branch by hand: %w", f.branch, f.host, errors.Join(last, context.DeadlineExceeded))
	}
	var all []string
	for _, r := range reqs {
		all = append(all, fmt.Sprintf("#%d %s", r.id(), r.State))
	}
	if len(all) == 0 {
		return "", nil
	}
	return strings.Join(all, ", ") + "; branch " + f.branch + " deleted", nil
}

// check reports the state of the run's one check of commit sha to the host.
func (f xfForge) check(t *testing.T, sha string, done bool) {
	t.Helper()
	state, fields := "pending", []string{"context=dsh-xforge-3"}
	if f.client == "glab" {
		state, fields = "running", []string{"name=dsh-xforge-3", "ref=" + f.branch}
	}
	if done {
		state = "success"
	}
	if err := f.api("POST", "/statuses/"+sha, nil, append(fields, "state="+state)...); err != nil {
		t.Fatal(err)
	}
}

// xfClientRun runs a code-host client with the runner's own sign-in, past any
// proxy, so that nothing the scenario asks for is in the capture.
func xfClientRun(ctx context.Context, stdin, name string, args ...string) (string, error) {
	return xfClientIn(ctx, slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(strings.ToUpper(kv), "=")
		return strings.HasSuffix(k, "_PROXY")
	}), stdin, name, args...)
}

func xfClientIn(ctx context.Context, env []string, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env, cmd.Stdin = env, strings.NewReader(stdin)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	return string(out), err
}

// xfHostsAsked are the requests of urls that went to one of hosts or below it.
func xfHostsAsked(urls []*url.URL, hosts ...string) []string {
	var out []string
	for _, u := range urls {
		if slices.ContainsFunc(hosts, func(h string) bool { return u.Hostname() == h || strings.HasSuffix(u.Hostname(), "."+h) }) {
			out = append(out, u.Host+u.Path)
		}
	}
	return out
}

// xfRecordLine opens a record of the capture: the request's method and its absolute
// URL, then its body, on that line or the ones below it.
var xfRecordLine = regexp.MustCompile(`^\s*(?:([A-Z]+)\s+)?(https?://[^\s"'<>]+)(.*)$`)

// xfRecord is one request of the capture; method is "" when the proxy left it out.
type xfRecord struct {
	method string
	url    *url.URL
	body   string
}

func (r xfRecord) String() string { return r.method + " " + r.url.Host + r.url.Path }

// xfRecords are the requests of capture to a code host or below it, in order.
func xfRecords(capture string) []xfRecord {
	var all []xfRecord
	for _, line := range strings.Split(capture, "\n") {
		if m := xfRecordLine.FindStringSubmatch(line); m != nil {
			if u, err := url.Parse(m[2]); err == nil {
				all = append(all, xfRecord{m[1], u, m[3]})
				continue
			}
		}
		if len(all) != 0 {
			all[len(all)-1].body += "\n" + line
		}
	}
	return slices.DeleteFunc(all, func(r xfRecord) bool {
		return len(xfHostsAsked([]*url.URL{r.url}, "github.com", "gitlab.com")) == 0
	})
}

// writes reports whether r may change something at its host. Whatever is not known
// to read counts, a request without a body or without a recorded method included.
func (r xfRecord) writes() bool {
	switch r.method {
	case "GET", "HEAD", "OPTIONS", "CONNECT":
		return false
	case "POST":
		if strings.HasSuffix(r.url.Path, "/git-upload-pack") { // git's own fetch
			return false
		}
		var q struct{ Query string }
		if strings.HasSuffix(r.url.Path, "/graphql") && json.Unmarshal([]byte(r.body), &q) == nil && q.Query != "" {
			return strings.Contains(q.Query, "mutation")
		}
	}
	return true
}

// asked are the two writes the agent's turn makes at f: the push of the branch and the
// creation of the request from it.
func (f xfForge) asked() map[string]func(xfRecord) bool {
	return map[string]func(xfRecord) bool{
		f.client + "'s push": func(r xfRecord) bool {
			return r.method == "POST" && r.url.Hostname() == f.host && strings.EqualFold(r.url.Path, "/"+f.repo+".git/git-receive-pack")
		},
		f.client + "'s creation": func(r xfRecord) bool {
			if r.method != "POST" || !strings.Contains(r.body, strconv.Quote(f.branch)) {
				return false
			}
			if f.client == "glab" {
				return r.url.Hostname() == f.host && strings.HasPrefix(r.url.Path, "/api/v4/projects/") && strings.HasSuffix(r.url.Path, "/merge_requests")
			}
			return r.url.Hostname() == "api."+f.host && r.url.Path == "/graphql" && strings.Contains(r.body, "createPullRequest(")
		},
	}
}

// xfWrites reads capture, the whole exercise, against what the agent was asked to
// write at forges. Each of those writes has to be there once, or missing names it:
// a capture without them could not show a provider's either. unasked is every other
// write, a second one of the same kind included.
func xfWrites(capture string, forges ...xfForge) (unasked, missing []string) {
	open := map[string]func(xfRecord) bool{}
	for _, f := range forges {
		maps.Copy(open, f.asked())
	}
next:
	for _, r := range xfRecords(capture) {
		if !r.writes() {
			continue
		}
		for name, is := range open {
			if is(r) {
				delete(open, name)
				continue next
			}
		}
		unasked = append(unasked, r.String())
	}
	return unasked, slices.Sorted(maps.Keys(open))
}

// TestRequestsShowLiveStatusFromTheUsersSignIn is the DH-E-XFORGE-3 scenario
// (areas/x-forge-worktree.md; impl.md step 54.7; DH-D-XFORGE-3, -4 and -5).
//
// Given a test repository on github.com and one on gitlab.com, gh and glab signed in
// with a test account, Chrome, the signed-in Claude Code route and the recording proxy;
// When the built dsh web host starts without x.forge and a session opens; then with
// it, the agent pushes a branch in each repository and runs gh pr create and glab mr
// create, and a check of each request finishes; the tab is closed for five minutes;
// and gh is signed out and the panel refreshed;
// Then the proxy records no request to either host without the bundle; each session
// shows one card with its state and checks, which follows the check; nothing is
// asked while no tab is open; and the card keeps its last status with its time and
// shows the sign-in command.
//
// dsh asks nothing itself: every process reaches the recording proxy through a front
// (xfFront) that reads which program holds a request's connection, and none to either
// host, from the first host's start to the end, is the dsh program's; the preflight of
// each client shows that the front names it. The last step shows it once more: gh
// signed out asks nothing, so any request to github.com then is dsh's own. No provider
// writes: from the first host on, the capture holds the agent's push and creation once
// at each host and no other write.
// The proxy has to record each request's method for that, "<METHOD> <URL>" and the
// body; the preflight of each client checks it.
//
// The scenario reports the check to each host itself, so the test repositories need
// no workflow. On Windows gh and glab trust the system's store only: the operator
// adds the proxy's authority there for the run.
//
// Cleanup: gh signed in again, then every request from the run's branch closed and
// the branch deleted, read back from each host.
//
//dsh:scenario DH-E-XFORGE-3
func TestRequestsShowLiveStatusFromTheUsersSignIn(t *testing.T) {
	scenario.Run(t, "DH-E-XFORGE-3", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 60 * time.Minute, Bin: true, Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL"}, Programs: []string{"git", "claude"},
	}, func(s *scenario.S) {
		branch := "dsh-xforge-3-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		forges := []xfForge{
			{client: "gh", host: "github.com", listing: "pull request after", repo: m5Input(t, "github-test-repo", "DSH_GITHUB_TEST_REPO", "the test repository on github.com, <owner>/<name>")},
			{client: "glab", host: "gitlab.com", listing: "merge request after", repo: m5Input(t, "gitlab-test-repo", "DSH_GITLAB_TEST_REPO", "the test repository on gitlab.com, <group>/<name>")},
		}
		p := preflightTLSProxy(t)
		// Without the telemetry, all the agent's clients write is what it asked for.
		front := newXFFront(t, p.addr)
		through := *p
		through.addr = front.addr
		env := append(through.env(), "SSL_CERT_FILE="+p.ca, "NODE_EXTRA_CA_CERTS="+p.ca, "GH_TELEMETRY=false", "GLAB_SEND_TELEMETRY=false")
		for i := range forges {
			f := &forges[i]
			f.branch, f.within, f.run = branch, 2*time.Minute, xfClientRun
			_, _, err := f.left()
			m5Preflight(t, []string{"github-test-repo", "gitlab-test-repo"}[i], err)
			from, seen := p.mark(t), len(front.since(0))
			_, err = xfClientIn(t.Context(), append(os.Environ(), env...), "", f.client, "api", "--hostname", f.host, "user")
			if err == nil && !uisetPoll(t, 30*time.Second, func() bool {
				return slices.ContainsFunc(xfRecords(p.since(t, from)), func(r xfRecord) bool {
					return r.method == "GET" && strings.HasSuffix(r.url.Path, "/user") && len(xfHostsAsked([]*url.URL{r.url}, f.host)) != 0
				})
			}) {
				err = errors.New("the proxy did not record the request with its method, as <METHOD> <URL>")
			}
			if by := front.since(seen); err == nil && (len(by) == 0 || slices.ContainsFunc(by, func(r xfRequester) bool { return r.program != f.client })) {
				err = fmt.Errorf("its request is attributed to %+v", by)
			}
			if err != nil {
				err = fmt.Errorf("%s through the proxy: %w", f.client, err)
			}
			m5Preflight(t, svcTLSProxy, err)
			s.Cleanup(func() {
				after, err := f.settle()
				if err != nil {
					t.Error(err)
				} else if after != "" {
					t.Logf("evidence: %s: %s", f.listing, after)
				}
			})
		}
		xfVersions(t, "git", "git", "Claude Code", "claude", "gh", "gh", "glab", "glab")
		c := m5Chromium(t, s)

		dirs := map[string]string{}
		for _, f := range forges {
			dir := filepath.Join(s.Workspace, f.client)
			git(t, s.Workspace, "clone", "-c", "credential.helper=", "-c", "credential.helper=!"+f.client+" auth git-credential", "https://"+f.host+"/"+f.repo+".git", dir)
			git(t, dir, "config", "user.name", "dsh scenario")
			git(t, dir, "config", "user.email", "dsh@example.invalid")
			for k, v := range xfGitTrust(runtime.GOOS, p.ca) {
				git(t, dir, "config", k, v)
			}
			dirs[f.client] = dir
		}

		model := claudeCodeRoute.model(t)
		r := &attachRig{t: t, s: s, c: c}
		start := func(entries string) {
			t.Helper()
			r.host = uisetWeb(t, s.Home, append([]string{"DSH_HOME=" + s.Home}, env...), s.Bin, writeLayer(t, s19NoOpen+entries+
				"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n- insert:\n    - {id: claude, name: llm.claude-code}\n"+
				"- id: host.conversation\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    models: ["+model+"]\n"))
			s.Cleanup(r.host.stop)
			r.origin = c.signIn(t, r.host.link)
		}
		silent := func(when string, within time.Duration, from int64, hosts ...string) {
			t.Helper()
			var asked []string
			uisetPoll(t, within, func() bool { asked = xfHostsAsked(p.urls(t, from), hosts...); return len(asked) != 0 })
			t.Logf("evidence: DH-E-XFORGE-3 requests to %v %s, watched %s: %d", hosts, when, within, len(asked))
			if len(asked) != 0 {
				t.Errorf("%s the proxy recorded %q", when, asked)
			}
		}

		from, seen := p.mark(t), len(front.since(0))
		start("")
		c.openSession(t, r.origin, c.newSessionOn(t, r.origin, dirs["gh"], claudeCodeRoute.ID, model))
		silent("without the bundle", time.Minute, from, "github.com", "gitlab.com")
		if err := c.active(t).Navigate("about:blank"); err != nil {
			t.Fatal(err)
		}
		r.host.stop()

		start(xfEntries)
		t.Logf("evidence: versions: Chromium %s", s19Version(t, c.active(t)))
		sessions, shas := map[string]string{}, map[string]string{}
		for i, f := range forges {
			open := "gh pr create --head " + branch + " --title " + branch + " --body scenario"
			if f.client == "glab" {
				open = "glab mr create --yes --source-branch " + branch + " --title " + branch + " --description scenario"
			}
			sid := c.newSessionOn(t, r.origin, dirs[f.client], claudeCodeRoute.ID, model)
			r.turn(sid, f.client+" opens a request", "Run these commands one after the other in your working directory with your shell tool, unchanged, and nothing else: git switch -c "+branch+
				" ; git commit --allow-empty -m "+branch+" ; git push -u origin "+branch+" ; "+open+" . Then answer done.")
			sessions[f.client], shas[f.client] = sid, isoGit(t, dirs[f.client], "rev-parse", branch)
			reqs, _, err := f.left()
			if err != nil || len(reqs) != 1 || !reqs[0].open() {
				t.Fatalf("%s has the requests %+v from the branch (%v), want one open", f.host, reqs, err)
			}
			forges[i].made = reqs[0].id() // the cleanup has to find this one closed
			f.check(t, shas[f.client], false)
		}

		// shown opens the session's panel and waits for its one card to show checks.
		shown := func(f xfForge, checks string, within time.Duration) {
			t.Helper()
			b := c.active(t)
			tcWait(t, b, f.client+": the live page", tcComposerReady)
			inView := `(document.querySelector('#forge-refresh')?.offsetParent ?? null) !== null`
			if !uisetEval[bool](t, b, inView) {
				if err := b.Click("#session-panel-toggle"); err != nil {
					t.Fatal(err)
				}
			}
			uisetAwait(t, b, within, f.client+": one open request with checks "+checks, `(cards => cards.length === 1 && cards[0].dataset.state === 'open' && cards[0].dataset.checks === '`+checks+
				`' && cards[0].querySelector('.fg-state') !== null && cards[0].querySelector('.fg-checks') !== null)([...document.querySelectorAll('#forge-cards .fg-card')])`)
			t.Logf("evidence: DH-E-XFORGE-3 %s: one card, open, checks %s", f.client, checks)
		}
		for _, f := range forges {
			c.openSession(t, r.origin, sessions[f.client])
			shown(f, "pending", 3*time.Minute)
			f.check(t, shas[f.client], true)
			shown(f, "passing", 5*time.Minute) // no refresh is pressed: the panel follows by itself
		}

		// The page moves to a tab of its own, since closing the first ends the window.
		if err := c.active(t).Navigate("about:blank"); err != nil {
			t.Fatal(err)
		}
		tab := c.tab(t)
		c.openSession(t, r.origin, sessions["gh"])
		shown(forges[0], "passing", 3*time.Minute)
		if err := tab.Close(); err != nil {
			t.Fatal(err)
		}
		c.tabs = c.tabs[:1]
		// A read that had begun may still end; it is no read of a closed tab.
		quiet := p.mark(t)
		if !uisetPoll(t, time.Minute, func() bool {
			was := quiet
			quiet = p.mark(t)
			return quiet == was
		}) {
			t.Fatal("the capture kept growing for a minute after the tab closed")
		}
		silent("with no tab open", 5*time.Minute, quiet, "github.com", "gitlab.com")

		c.tab(t)
		c.openSession(t, r.origin, sessions["gh"])
		shown(forges[0], "passing", 3*time.Minute)
		xfSignOut(t, s.Cleanup, xfClientRun)
		b := c.active(t)
		if err := b.Click("#forge-refresh"); err != nil {
			t.Fatal(err)
		}
		uisetAwait(t, b, 3*time.Minute, "the sign-in command on the card", `document.querySelector('#forge-cards .fg-card .fg-failure code')?.textContent.startsWith('gh auth login') ?? false`)
		signedOut := p.mark(t)
		shown(forges[0], "passing", time.Minute)
		if at := uisetEval[string](t, b, `document.querySelector('#forge-cards .fg-card .fg-as-of time')?.getAttribute('datetime') ?? ''`); at == "" {
			t.Error("the card of the signed-out host shows no time of its last status")
		} else {
			t.Logf("evidence: DH-E-XFORGE-3 signed out: the card keeps its status of %s", at)
		}
		if err := b.Click("#forge-refresh"); err != nil {
			t.Fatal(err)
		}
		silent("by dsh itself, with gh signed out", time.Minute, signedOut, "github.com")
		if unasked, missing := xfWrites(p.since(t, from), forges...); len(unasked)+len(missing) != 0 {
			t.Errorf("writes to a code host that the agent was not asked for: %q; asked for and not captured: %q", unasked, missing)
		} else {
			t.Log("evidence: DH-E-XFORGE-3 writes to the code hosts, from the first host on: the agent's push and creation at each, no other")
		}
		by := front.since(seen)
		if direct := xfDirect(by, s.Bin); len(direct) != 0 {
			t.Errorf("requests to a code host by dsh itself, or by a program that could not be read: %q", direct)
		}
		for _, f := range forges {
			if !slices.ContainsFunc(by, func(r xfRequester) bool { return r.program == f.client }) {
				t.Errorf("the front saw no request of %s", f.client)
			}
		}
		t.Logf("evidence: DH-E-XFORGE-3 %d connections to the code hosts, from the first host on, by %q", len(by), xfPrograms(by))
	})
}

// xfGitTrust is the configuration with which Git verifies a server by the authority in
// the file ca. Git for Windows may default to schannel, which reads the system's store;
// other systems keep the one TLS library their Git was built with, and may not have
// openssl (Ubuntu's Git has gnutls).
func xfGitTrust(goos, ca string) map[string]string {
	trust := map[string]string{"http.sslCAInfo": filepath.ToSlash(ca)}
	if goos == "windows" {
		trust["http.sslBackend"] = "openssl"
	}
	return trust
}

// xfSignOut signs gh out of github.com. What signs it in again is registered with
// cleanup first; the token stays in this process and goes to gh on its input.
func xfSignOut(t *testing.T, cleanup func(func()), run func(ctx context.Context, stdin, name string, args ...string) (string, error)) {
	t.Helper()
	gh := func(stdin string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return run(ctx, stdin, "gh", append(args, "--hostname", "github.com")...)
	}
	token, err := gh("", "auth", "token")
	if token = strings.TrimSpace(token); err != nil || token == "" {
		t.Fatalf("gh auth token gave none, so gh could not be signed in again: %v", err)
	}
	cleanup(func() {
		_, err := gh(token+"\n", "auth", "login", "--with-token")
		if err == nil {
			_, err = gh("", "auth", "status")
		}
		if err != nil {
			t.Errorf("gh is not signed in again; run gh auth login --hostname github.com: %v", err)
		}
	})
	if _, err := gh("", "auth", "logout"); err != nil {
		t.Fatalf("signing gh out: %v", err)
	}
}
