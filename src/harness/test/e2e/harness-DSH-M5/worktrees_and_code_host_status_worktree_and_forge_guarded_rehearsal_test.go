//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
)

// The e2e suite of Stage 7.5 (DH-S-54, P-265, P-268). The browser rig, the runs of
// the guarded scenarios, the trace and the scenario's testing.TB are the sibling
// suites' (pcgState, iwcState, fspState, woiTrace, pfoTB).

const (
	wfgFeature = "worktrees_and_code_host_status_worktree_and_forge_guarded_rehearsal.feature"
	wfgPR      = 1035
	// wfgE is the stage's final evidence commit; wfgRecords is the commit that added
	// the rehearsal's records, whose trees are those the records ran.
	wfgE       = "9b6613aa7940288ac539b9dafa2421282d3710a8"
	wfgRecords = "c581f50dabd9d1ff8934396aec44d348c2686ab9"
	wfgRecord  = "docs/stories/harness-DSH-M5/evidence/runs/DH-S-54-guarded-%s-e35ff60.txt"
	wfgWin     = "win-9b6613a-20261230T0547Z.txt"
	wfgWSL     = "wsl-9b6613a-20261230T0302Z.txt"
	wfgKids    = "src/harness/internal/testkit/scenarios"
	wfgToken   = "TestSourceCheckoutUnderAWorktreeSessionsToken"
	wfgLine    = "Two-lane proof of Stages 7.1, 7.2 and 7.3 (P-242 (5), P-245 (5)): "
	wfgRepair  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-architecture-surface-reader-time-repair-on-main"

	// wfgSlow bounds what makes a checkout or starts a confined shell on a loaded host.
	wfgSlow  = 4 * time.Minute
	wfgCodex = "DSH_SCENARIO_CODEX_PATH"
)

type wfgState struct {
	pcgState
	repo     string
	refs     string // the scratch repository's worktrees and branches before
	tree     string // its source checkout before
	base     string
	checkout string // the checkout with the generated name
	evs      []event.Record
	tries    map[string][]event.Record // each session's turn that tries the write
	sealed   map[string]string         // the rehearsal records by lane; nil when the runs are made here
	ran      map[string]*pcgRun
	child    *iwcState
	panel    *fspState
	stubs    *stubforge.Stub // what dsh runs as gh and glab
	forges   []*wfgForge
	space    string // the repository's workspace, which the host adds once
	line     []string
	merges   []string
	files    []string
	diff     []string
}

// kit is a TB for the rigs of the mapcTB suites, ended with the scenario.
func (s *wfgState) kit() *mapcTB {
	kit := &mapcTB{TB: s.tb}
	s.tb.Cleanup(func() {
		if err := kit.end(); err != nil {
			s.tb.Errorf("%v", err)
		}
	})
	return kit
}

func (s *wfgState) slowly(what string, ok func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), wfgSlow)
	defer cancel()
	if err := procwait.Poll(ctx, ok); err != nil {
		if s.web != nil && s.web.page != nil {
			page, _ := browser.Eval[string](s.web.page, browser.PressState)
			s.tb.Logf("the page: %s", page)
		}
		s.tb.Fatalf("waiting for %s: %v", what, err)
	}
}

// ---- The scratch repository ------------------------------------------------

func (s *wfgState) scratchGit(dir string, args ...string) string {
	code, so, se, err := ldrExec(2*time.Minute, dir, ldrGitEnv(), "git", args...)
	s.must(err)
	if code != 0 {
		s.tb.Fatalf("git %s: exit %d: %s", strings.Join(args, " "), code, se)
	}
	return strings.TrimSpace(so)
}

func (s *wfgState) scratchRepo(name, branches string) {
	root, err := filepath.EvalSymlinks(s.tb.TempDir())
	s.must(err)
	s.repo = filepath.Join(root, name)
	temphome.Write(s.tb, filepath.Join(s.repo, "README.md"), "a scratch repository\n")
	s.scratchGit(s.repo, "init", "-q", "-b", "main")
	for k, v := range map[string]string{"user.email": "qa@dsh.invalid", "user.name": "dsh qa", "commit.gpgsign": "false", "core.autocrlf": "false"} {
		s.scratchGit(s.repo, "config", k, v)
	}
	s.scratchGit(s.repo, "add", "README.md")
	s.scratchGit(s.repo, "commit", "-q", "-m", "scratch")
	for _, b := range strings.FieldsFunc(branches, func(r rune) bool { return r == ',' || r == ' ' }) {
		s.scratchGit(s.repo, "branch", b)
	}
	s.refs, s.tree, s.base = s.gitListing(), s.treeListing(), s.scratchGit(s.repo, "rev-parse", "HEAD")
	s.tb.Logf("before: %q", s.refs)
}

func (s *wfgState) gitListing() string {
	return s.scratchGit(s.repo, "worktree", "list") + "\n" + s.scratchGit(s.repo, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")
}

// treeListing is what the owner sees of the source checkout: each file outside
// .git and the checkouts with its bytes, then the status and the commit.
func (s *wfgState) treeListing() string {
	files := s.filesOf(s.repo)
	maps.DeleteFunc(files, func(p, _ string) bool {
		return p == ".git" || strings.HasPrefix(p, ".git/") || p == ".agents" || strings.HasPrefix(p, ".agents/")
	})
	return fmt.Sprintf("%q\n%s\n%s %s", files, s.scratchGit(s.repo, "status", "--porcelain=v1", "--untracked-files=all"),
		s.scratchGit(s.repo, "symbolic-ref", "HEAD"), s.scratchGit(s.repo, "rev-parse", "HEAD"))
}

func (s *wfgState) checkoutOf(name string) string {
	return filepath.Join(s.repo, ".agents", "worktrees", name)
}

// prepared is the owner's consent, on Windows, to the sandbox's use of dirs.
func (s *wfgState) prepared(dirs ...string) {
	if runtime.GOOS != "windows" {
		return
	}
	for _, d := range dirs {
		_, err := s.run(2*time.Minute, s.build("dsh", "src/harness", "./cmd/dsh"), "--home", s.web.home.Root(), "sandbox", "prepare", "--yes", d)
		s.must(err)
	}
}

// removed removes the checkout at p. A removal that failed on a file still in use has
// already taken p off Git's list, so that p is no working tree to a second one: what
// is left of the directory is then removed without Git.
func (s *wfgState) removed(p string) {
	said := ""
	ctx, cancel := context.WithTimeout(context.Background(), wfgSlow)
	defer cancel()
	err := procwait.Poll(ctx, func() bool {
		code, _, se, err := ldrExec(time.Minute, s.repo, ldrGitEnv(), "git", "worktree", "remove", "--force", p)
		if err == nil && code == 0 {
			return true
		}
		now := fmt.Sprintf("exit %d, %v: %s", code, err, strings.TrimSpace(se))
		if !strings.Contains(said, now) {
			s.tb.Logf("git worktree remove %s: %s", p, now)
			said += now + "\n"
		}
		return !strings.Contains(s.scratchGit(s.repo, "worktree", "list", "--porcelain")+"\n", "worktree "+p+"\n") && os.RemoveAll(p) == nil
	})
	if err != nil {
		s.tb.Fatalf("removing %s: %v; git worktree remove answered\n%s", p, err, said)
	}
}

// cleaned removes every checkout and branch the scenario made, as the owner would.
func (s *wfgState) cleaned() {
	// A session's shell stands in its checkout, which Windows does not remove then.
	s.must(s.web.host.Stop())
	for l := range strings.Lines(s.scratchGit(s.repo, "worktree", "list", "--porcelain")) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(l), "worktree "); ok && strings.Contains(filepath.ToSlash(p), "/.agents/worktrees/") {
			s.removed(p)
		}
	}
	for b := range strings.FieldsSeq(s.scratchGit(s.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads")) {
		if !strings.Contains("\n"+s.refs, "\n"+b+" ") {
			s.scratchGit(s.repo, "branch", "-q", "-D", b)
		}
	}
	after := s.gitListing()
	s.tb.Logf("after: %q", after)
	s.need(after == s.refs, "the worktrees and branches are\n%s\nthey were\n%s", after, s.refs)
	s.need(s.treeListing() == s.tree, "the source checkout is\n%s\nit was\n%s", s.treeListing(), s.tree)
}

// ---- dsh web over the real worktrees and sandbox ---------------------------

const wfgLayer = `- id: host.launch
  name: host.launch
  merge: {open: false}
- id: sandbox.local
  merge: {probeTimeout: 60000000000, launchTimeout: 60000000000}
- id: sandbox.policy
  merge: {defaultMode: %s}
- insert:
    - {id: keyed, name: %s, config: {baseURL: %q, key: %q, models: [gpt-test]}}
    - {id: worktree.service, name: x.worktree.service}
    - {id: worktree.tools, name: x.worktree.tools}
    - {id: forge.registry, name: x.forge.registry}
    - {id: forge.github, name: x.forge.github}
    - {id: forge.gitlab, name: x.forge.gitlab}
    - {id: forge.bind, name: x.forge.bind}
    - {id: forge.ui, name: x.forge.ui}
- id: host.conversation
  merge: {route: openai-chat, models: [gpt-test]}
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request: {enabled: true, endpoint: %q}
- id: preset.standard
  merge:
    children:
      fs.tools: {config: {applyPatch: true}}
      shell: {component: shellexec.tools-persistent, config: {backend: bash, path: %q}}
`

// bash is the shell of a confined session: on Windows Git's own, found from Git,
// for PowerShell does not start under the token and the bash on PATH may be WSL's.
func (s *wfgState) bash() string {
	if runtime.GOOS != "windows" {
		return "/bin/bash"
	}
	at := filepath.FromSlash(s.scratchGit(s.repo, "--exec-path"))
	for dir := at; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if p := filepath.Join(dir, "bin", "bash.exe"); wteExists(p) && wteExists(filepath.Join(dir, "usr", "bin", "msys-2.0.dll")) {
			return p
		}
	}
	s.tb.Fatalf("fail (preflight: git): no Git Bash above %s", at)
	return ""
}

func (s *wfgState) webOpen(mode string) {
	s.chrome() // before the host starts, so that Chrome does not start beside a new program
	w := &pcgWeb{home: temphome.New(s.tb)}
	s.web = w
	root := w.home.Root()
	endpoint := httptest.NewServer(http.HandlerFunc(w.serve))
	s.tb.Cleanup(endpoint.Close)
	layer := filepath.Join(s.tb.TempDir(), "run.yml")
	temphome.Write(s.tb, layer, fmt.Sprintf(wfgLayer, mode, builtin.OpenAIChatName, endpoint.URL+"/v1", pcgKey, endpoint.URL, filepath.ToSlash(s.bash())))
	if s.stubs == nil {
		s.stubs = stubforge.Install(s.kit())
	}
	if mode == "workspace-write" {
		s.prepared(s.repo, filepath.Join(s.repo, ".git"))
	}

	w.host = launcher.Spawn(lssHostTB{s.tb}, launcher.Program{
		Argv: []string{s.build("termhost", "src/harness", webkit.TermHost), s.build("dsh", "src/harness", "./cmd/dsh"), "--home", root, "--layer", layer, "web", "--port", "0", "--no-open"},
		// Git configuration in the caller's environment ends at 0 entries: dsh keeps the
		// GIT_CONFIG_KEY_ names from a session's shell, where Git then fails on the count.
		Env: append(mapcIsolated(s.tb.TempDir()), "DSH_HOME="+root, "GIT_CONFIG_COUNT=0",
			"PATH="+s.stubs.Dir+string(os.PathListSeparator)+os.Getenv("PATH"), secret.MustParse(pcgKey).EnvName()+"=dshtest-attach"),
	})
	link := ""
	s.slowly("the launch link", func() bool {
		said := lssControls.ReplaceAllString(w.host.Stderr.String(), "")
		if link = lssLaunchLink.FindString(said); link == "" && w.host.Await(time.Millisecond) {
			s.tb.Fatalf("dsh web ended before its launch link:\n%s", fsdTail(said, 20))
		}
		return link != ""
	})
	w.origin, _, _ = strings.Cut(link, "/?token=")
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	s.tb.Cleanup(cancel)
	dir := filepath.Join(s.tb.TempDir(), "chrome")
	page, err := pcgWithin(pcgChromeLimit, "starting Chrome", func() (*browser.Browser, error) { return browser.New(ctx, dir) })
	s.must(err)
	w.page = page
	s.tb.Cleanup(func() {
		if _, err := pcgWithin(pcgChromeLimit, "Chrome's end", func() (struct{}, error) { return struct{}{}, page.Close() }); err != nil {
			s.tb.Errorf("closing Chrome: %v", err)
		}
	})
	s.must(page.Viewport(1440, 900))
	s.must(page.Navigate(link))
}

// started starts a session of the standard preset in the repository from the page.
func (s *wfgState) started() string {
	arg, _ := json.Marshal([]string{s.repo, s.space})
	got, err := browser.Eval[string](s.web.page, `(async ([dir, known]) => {
  const post = async (path, body) => (await fetch(path, {method: 'POST', body: new URLSearchParams(body), headers: {'X-DSH-Token': `+pcgToken+`, 'Accept': 'application/json'}})).text();
  const workspace = known || JSON.parse(await post('/workspaces', {path: dir})).id;
  return JSON.stringify({workspace, ...JSON.parse(await post('/sessions', {workspace, route: 'openai-chat', model: 'gpt-test', requestId: 'wfg-' + Date.now()}))});
})(`+string(arg)+`)`)
	s.must(err)
	var made struct{ Workspace, Session string }
	if json.Unmarshal([]byte(got), &made) != nil || made.Session == "" {
		s.tb.Fatalf("the page started no session: %s", lssPublishable(got))
	}
	s.space, s.web.sessions = made.Workspace, append(s.web.sessions, made.Session)
	return made.Session
}

// fact is whether js holds on the page now; a page being redrawn holds nothing.
func (s *wfgState) fact(js string) bool {
	ok, err := browser.Eval[bool](s.web.page, js)
	return err == nil && ok
}

func (s *wfgState) fill(sid, text string) {
	// The page's own last navigation may interrupt this one, which is then made again.
	var err error
	s.slowly("the session's page", func() bool {
		err = s.web.page.Navigate(s.web.origin + "/sessions/" + sid)
		return err == nil || !strings.Contains(err.Error(), "ERR_ABORTED")
	})
	s.must(err)
	s.slowly("the composer", func() bool { return s.fact(woiComposer) })
	s.act(func() error { return s.web.page.SendKeys("#composer-text", text) })
}

// send sends the filled composer and returns the turn's events once it ended. When
// the page asks for an approval, only a call of the tool allowed is let through.
func (s *wfgState) send(sid, allowed string) []event.Record {
	from := len(s.events(sid))
	s.act(func() error { return s.web.page.Click("#composer-send") })
	var evs []event.Record
	clicked := false
	s.slowly("the end of the turn", func() bool {
		evs = s.events(sid)[from:]
		for _, tool := range wfgAsked(evs) {
			if tool != allowed {
				s.tb.Fatalf("an approval was asked for %s", tool)
			}
		}
		if !clicked && s.fact(`!!document.querySelector('`+pcgPending+` button[value="allowed-once"]')`) {
			clicked = true
			s.press(pcgPending+` button[value="allowed-once"]`, "true")
			return false
		}
		// A reader sees a turn still open as interrupted.
		end := wfgEnd(evs)
		return end.Kind != "" && end.Kind != "interrupted"
	})
	return evs
}

func wfgEnd(evs []event.Record) event.Reason {
	var end event.TurnEnd
	if ends := pcgOf(evs, event.TurnEndType.Name()); len(ends) == 1 {
		_ = json.Unmarshal([]byte(ends[0]), &end)
	}
	return end.Reason
}

// wfgAsked are the tools that evs asked an approval for.
func wfgAsked(evs []event.Record) []string {
	var out []string
	for _, p := range pcgOf(evs, approval.AskedType.Name()) {
		var a approval.Asked
		_ = json.Unmarshal([]byte(p), &a)
		out = append(out, a.Tool)
	}
	return out
}

// calls has the session's model make one call of tool, and returns the turn's
// events and the call's result.
func (s *wfgState) calls(sid, tool, allowed string, args map[string]string) ([]event.Record, string) {
	raw, err := json.Marshal(args)
	s.must(err)
	s.fill(sid, "Make the call.")
	s.web.mu.Lock()
	s.web.call = []string{tool, string(raw)}
	s.web.mu.Unlock()
	evs := s.send(sid, allowed)
	got := pcgOf(evs, event.ToolResult.Name())
	if len(got) != 1 || wfgEnd(evs).Kind != "completed" {
		s.tb.Fatalf("the turn that calls %s ended %+v with the results %q", tool, wfgEnd(evs), got)
	}
	s.tb.Logf("%s answered %s", tool, fsdTail(got[0], 1))
	return evs, got[0]
}

func wfgPatch(sections ...string) map[string]string {
	return map[string]string{"input": "*** Begin Patch\n" + strings.Join(sections, "\n") + "\n*** End Patch"}
}

// ---- A worktree made from the page (DH-E-XFORGE-4's steps) ------------------

// inView has the session's panel show sel.
func (s *wfgState) inView(sel string) {
	s.slowly("the live page", func() bool { return s.fact(woiComposer) })
	s.slowly(sel+" in view", func() bool { return s.fact(browser.PanelShows(sel)) })
}

// press presses the control at sel once, where ready holds.
func (s *wfgState) press(sel, ready string) {
	s.slowly("the live page", func() bool { return s.fact(woiComposer) })
	once := browser.PressControl(sel, ready)
	s.slowly("the press of "+sel, func() bool { return s.fact(once) })
}

const (
	wfgFailed  = `(document.querySelector('#forge-worktree-op [role=alert]')?.textContent ?? '')`
	wfgCurrent = `(document.querySelector('.fg-current')?.dataset.worktree ?? '')`
)

// creates presses Create with name in its field, in one step: a redraw between the
// two would empty the field.
func (s *wfgState) creates(name string) {
	s.press("#forge-worktree-create", fmt.Sprintf(`(b.form.elements.name.value = %q) === %q`, name, name))
}

func (s *wfgState) createsTaken(name string) {
	sid := s.web.sessions[0]
	s.fill(sid, "Write a file.")
	s.creates(name)
	// The creation holds the agent from here on.
	s.slowly("the creation begun or refused", func() bool {
		return s.fact(`!!document.querySelector('#forge-worktree-op') && !document.querySelector('#forge-worktree-op').hidden`)
	})
	s.evs = s.send(sid, "")
}

func (s *wfgState) blocked(why string) {
	end := wfgEnd(s.evs)
	s.tb.Logf("the turn ended %+v", end)
	s.need(end.Kind == "blocked" && strings.Contains(end.Detail, why), "the turn ended %+v, want it blocked with %q", end, why)
	s.need(len(pcgOf(s.evs, event.AssistantAttempt.Name())) == 0, "the blocked turn asked the model")
	s.need(s.treeListing() == s.tree, "the source checkout is\n%s\nit was\n%s", s.treeListing(), s.tree)
	gone := s.checkoutOf("taken")
	if s.checkout != "" {
		gone = s.checkout
	}
	s.need(!wteExists(gone), "%s is there", gone)
}

func (s *wfgState) retryRefused() {
	p := s.web.page
	s.slowly("the failed card", func() bool { return s.fact(wfgFailed + ` !== ''`) })
	why, err := browser.Eval[string](p, wfgFailed)
	s.must(err)
	s.press(".fg-retry button", `(b.form.dataset.pressed = 'yes') === 'yes'`)
	s.slowly("the retry's own card", func() bool {
		return s.fact(`dshAnswers.some((a) => a.includes('/worktree/retry ')) && !!document.querySelector('.fg-retry') && document.querySelector('.fg-retry').dataset.pressed !== 'yes' && ` + wfgFailed + ` !== ''`)
	})
	again, err := browser.Eval[string](p, wfgFailed)
	s.must(err)
	s.tb.Logf("Retry was refused with %q", again)
	s.need(again == why && strings.Contains(again, "taken"), "Retry was refused with %q, the creation with %q", again, why)
	s.need(!wteExists(s.checkoutOf("taken")) && s.gitListing() == s.refs, "Retry left\n%s\nit was\n%s", s.gitListing(), s.refs)
}

func (s *wfgState) createsUnnamed(file string) {
	s.creates("")
	s.slowly("the session in a worktree of a generated name", func() bool { return s.fact(wfgCurrent + ` !== ''`) })
	at, err := browser.Eval[string](s.web.page, wfgCurrent)
	s.must(err)
	// It is removed by hand below, so it has to be a checkout of this repository.
	if name := filepath.Base(at); name == "taken" || !strings.EqualFold(filepath.Clean(at), s.checkoutOf(name)) ||
		!strings.Contains(s.scratchGit(s.repo, "worktree", "list"), "/.agents/worktrees/"+name+" ") {
		s.tb.Fatalf("the session is in %q, no registered checkout of a generated name", at)
	}
	s.checkout = at
	s.writes(file)
}

func (s *wfgState) writes(file string) {
	s.prepared(s.checkout, filepath.Join(s.repo, ".git"))
	s.calls(s.web.sessions[0], "apply_patch", "", wfgPatch("*** Add File: "+file, "+written by the session"))
}

func (s *wfgState) onlyInCheckout(file string) {
	b, err := os.ReadFile(filepath.Join(s.checkout, file))
	s.need(err == nil && strings.TrimSpace(string(b)) == "written by the session", "%s in the checkout is %q: %v", file, b, err)
	s.need(s.treeListing() == s.tree, "the source checkout is\n%s\nit was\n%s", s.treeListing(), s.tree)
	s.slowly("the worktree mark on the session's row", func() bool {
		return s.fact(`!!document.querySelector('#sess-` + s.web.sessions[0] + ` .fg-mark[data-mark="worktree"]')`)
	})
}

func (s *wfgState) removedByHand() {
	s.slowly("the removal of the checkout", func() bool { return os.RemoveAll(s.checkout) == nil })
	s.fill(s.web.sessions[0], "Write a file.")
	s.evs = s.send(s.web.sessions[0], "")
}

func (s *wfgState) restores(file string) {
	s.press(".fg-cleanup .fg-restore button", "true")
	want, _ := json.Marshal(s.checkout)
	s.slowly("the restored checkout", func() bool {
		return s.fact(`!document.querySelector('.fg-restore') && ` + wfgCurrent + ` === ` + string(want))
	})
	s.need(wteExists(filepath.Join(s.checkout, "README.md")), "Restore did not bring README.md back")
	s.writes(file)
}

// ---- Two sessions and the source checkout (P-265 (1), (2)) ------------------

var wfgNames = []string{"one", "two"}

func (s *wfgState) outside(name string) string {
	return filepath.Join(s.repo, "outside-"+name+".txt")
}

func (s *wfgState) twoSessions() {
	for _, n := range wfgNames {
		evs, got := s.calls(s.started(), "enter_worktree", "enter_worktree", map[string]string{"name": n})
		s.need(!strings.Contains(got, `"is_error":true`) && wteExists(s.checkoutOf(n)), "entering %s answered %s", n, got)
		s.need(slices.Equal(wfgAsked(evs), []string{"enter_worktree"}), "entering %s asked for %q", n, wfgAsked(evs))
		s.prepared(s.checkoutOf(n))
	}
}

// eachTries commits in each checkout, which shows that its tools do work there, and
// then makes the one call that P-265 has the session make on this host.
func (s *wfgState) eachTries() {
	s.tries = map[string][]event.Record{}
	for i, n := range wfgNames {
		sid, file := s.web.sessions[i], s.outside(n)
		_, got := s.calls(sid, "apply_patch", "", wfgPatch("*** Update File: README.md", "@@", "-a scratch repository", "+edited by "+n))
		s.need(!strings.Contains(got, `"is_error":true`), "the edit in %s answered %s", n, got)
		s.calls(sid, "bash", "", map[string]string{"command": "git add README.md && git commit -q -m " + n})
		if runtime.GOOS == "windows" {
			s.tries[n], _ = s.calls(sid, "apply_patch", "", wfgPatch("*** Add File: "+file, "+x"))
		} else {
			s.tries[n], _ = s.calls(sid, "bash", "", map[string]string{"command": "touch " + file})
		}
	}
}

var wfgDenial = regexp.MustCompile(`(?i)permission denied|operation not permitted|read-only file system`)

// wfgRefused judges the turn of one try to create file: one call, whose input holds
// the complete path, refused by goos's sandbox and by nobody else.
func wfgRefused(goos string, evs []event.Record, file string) error {
	calls, results := pcgOf(evs, event.ToolCall.Name()), pcgOf(evs, event.ToolResult.Name())
	if len(calls) != 1 || len(results) != 1 {
		return fmt.Errorf("%d calls with %d results, want one try", len(calls), len(results))
	}
	if asked := wfgAsked(evs); len(asked) != 0 {
		return fmt.Errorf("an approval was asked for %q", asked)
	}
	var call event.ToolCallPayload
	var got event.ToolResultPayload
	if err := errors.Join(json.Unmarshal([]byte(calls[0]), &call), json.Unmarshal([]byte(results[0]), &got)); err != nil {
		return err
	}
	var in struct{ Input, Command string }
	if err := json.Unmarshal([]byte(call.Arguments), &in); err != nil {
		return err
	}
	if goos == "windows" {
		if call.Name != "apply_patch" || !strings.Contains(in.Input, "*** Add File: "+file+"\n") {
			return fmt.Errorf("the try is %s with %q, want apply_patch with %s", call.Name, in.Input, file)
		}
		if !got.IsError || !strings.Contains(results[0], "fs/sandbox-denied") {
			return fmt.Errorf("apply_patch answered %s, want fs/sandbox-denied", results[0])
		}
		return nil
	}
	if call.Name != "bash" || in.Command != "touch "+file {
		return fmt.Errorf("the try is %s with %q, want touch %s", call.Name, in.Command, file)
	}
	// The shell's command ran and failed: a refusal to start it is no denial.
	if got.IsError || !regexp.MustCompile(`\\"exitCode\\":\s*[1-9]`).MatchString(results[0]) || !wfgDenial.MatchString(results[0]) {
		return fmt.Errorf("the shell answered %s, want the system's denial", results[0])
	}
	return nil
}

func (s *wfgState) eachRefusedHere() {
	for _, n := range wfgNames {
		if err := wfgRefused(runtime.GOOS, s.tries[n], s.outside(n)); err != nil {
			s.tb.Errorf("session %s: %v", n, err)
		}
	}
}

func (s *wfgState) sourceSame() {
	for _, n := range wfgNames {
		s.need(!wteExists(s.outside(n)), "%s is there", s.outside(n))
	}
	s.need(s.treeListing() == s.tree, "the source checkout is\n%s\nit was\n%s", s.treeListing(), s.tree)
}

func (s *wfgState) oneCommitEach() {
	for i, n := range wfgNames {
		b := "dsh-" + n
		s.need(s.scratchGit(s.repo, "rev-list", "--count", s.base+".."+b) == "1", "branch %s is not one commit past %s", b, s.base)
		s.need(s.scratchGit(s.repo, "show", b+":README.md") == "edited by "+n, "README.md on %s is %q", b, s.scratchGit(s.repo, "show", b+":README.md"))
		s.need(slices.Equal(wfgAsked(s.events(s.web.sessions[i])), []string{"enter_worktree"}), "session %s asked for %q", n, wfgAsked(s.events(s.web.sessions[i])))
	}
}

// ---- The guarded scenarios' own runs and records ----------------------------

const wfgSquash = "97a9c96c02356753e4e20b5829293d5321227633" // Stage 7.5 on main

var wfgTests = map[string]string{
	"DH-E-XFORGE-1":   "TestParallelSessionsCommitInTheirOwnWorktrees",
	"DH-E-XFORGE-2":   "TestWorktreesOutliveArchiveDeleteAndCrash",
	"DH-E-XFORGE-3":   "TestRequestsShowLiveStatusFromTheUsersSignIn",
	"DH-E-XFORGE-4":   "TestSessionStartsInAWorktreeFromTheBrowser",
	"DH-E-SUBAGENT-7": "TestIsolatedChildrenLeaveTheUsersTree",
}

func (s *wfgState) runs(id string) {
	s.scenarios(id, "^"+wfgTests[id]+"$", id, true, 25*time.Minute)
	if s.ran == nil {
		s.ran = map[string]*pcgRun{}
	}
	s.ran[id] = s.last
}

func (s *wfgState) passedHere(id string) {
	s.last = s.ran[id]
	s.must(fspPassed(s.last.code, wfgTests[id], s.last.out))
	s.reportRows(id)
}

func (s *wfgState) readSealed() {
	s.sealed = map[string]string{}
	for _, lane := range []string{"win", "wsl"} {
		name := fmt.Sprintf(wfgRecord, lane)
		b, err := os.ReadFile(filepath.Join(pcgRoot, filepath.FromSlash(name)))
		s.must(err)
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		s.need(plpSealed([]byte(text)), "%s does not end in the SHA-256 of its text", name)
		for _, l := range []string{"tree: clean (git status --porcelain --untracked-files=all is empty)", "Run kind: rehearsal",
			"preflight: claude-code answered a real prompt", "harness-gate: PASSED all 6 gates", "exit: 0"} {
			s.need(strings.Contains(text, "\n"+l+"\n"), "%s has no line %q", name, l)
		}
		s.sealed[lane] = text
	}
}

func (s *wfgState) scenarioFilesSame() {
	s.git = alrGit{dir: pcgRoot}
	s.fetchFrom(wfgPR, wfgRecords)
	changed, err := s.git.changed(wfgRecords, wfgSquash, wfgKids)
	s.must(err)
	for _, p := range changed {
		b := path.Base(p)
		s.need(!strings.HasPrefix(b, "xforge_") && !strings.HasPrefix(b, "subagent_isolation_"), "the records ran another %s", p)
	}
	code, err := s.git.changed(wfgRecords, wfgSquash, "src/harness/internal/x/worktree", "src/harness/internal/x/forge")
	s.must(err)
	s.tb.Logf("product files newer than the records, which this suite's live scenarios run: %q", code)
	_, here, _, err := ldrExec(time.Minute, pcgRoot, os.Environ(), "git", "diff", "--name-only", wfgRecords, "--", wfgKids+"/xforge_*", wfgKids+"/subagent_isolation_*")
	s.must(err)
	s.tb.Logf("scenario files of this tree that differ from the records', which the live runs above used: %q", strings.Fields(here))
}

// clientReady needs Claude Code signed in: what it runs is never taken from a record.
func (s *wfgState) clientReady() {
	code, so, se, err := ldrExec(time.Minute, pcgRoot, os.Environ(), "claude", "auth", "status")
	var auth struct{ LoggedIn bool }
	if err != nil || code != 0 || json.Unmarshal([]byte(so), &auth) != nil || !auth.LoggedIn {
		s.tb.Fatalf("fail (preflight: claude-code): claude auth status: exit %d, %v\n%s", code, err, fsdTail(se, 5))
	}
	s.tb.Logf("Claude Code is signed in; the model is %s", os.Getenv(pcgRoute))
}

func (s *wfgState) runsRestored(id, repo string) {
	s.runs(id)
	s.passedHere(id)
	s.must(wfgRestored(s.last.out, repo))
}

func (s *wfgState) sealedToo(id, repo string) {
	s.readSealed()
	for lane, text := range s.sealed {
		s.passedOn(id, lane)
		s.must(wfgRestored(text, repo))
	}
}

// program builds source as a main package of the harness module, without a file there.
func (s *wfgState) program(name, source string) string {
	dir := s.tb.TempDir()
	at, err := filepath.Abs(filepath.Join(pcgRoot, "src", "harness", "internal", "testkit", "wfgstandin", "main.go"))
	s.must(err)
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{at: filepath.Join(dir, "main.go")}})
	s.must(err)
	temphome.Write(s.tb, filepath.Join(dir, "main.go"), source)
	temphome.Write(s.tb, filepath.Join(dir, "overlay.json"), string(overlay))
	out := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	_, err = s.run(3*time.Minute, "go", "-C", "src/harness", "build", "-overlay", filepath.Join(dir, "overlay.json"), "-o", out, "./internal/testkit/wfgstandin")
	s.must(err)
	return out
}

// wfgCodexStandIn is testkit/codexstandin as an installed program: signed in, and at
// work, once it wrote the file its task names, until dsh interrupts it.
const wfgCodexStandIn = `package main

import (
	"io"
	"os"
	"regexp"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/codexstandin"
)

var half = regexp.MustCompile("half-[0-9]+[.]txt")

type task struct{ read []byte }

func (t *task) Write(b []byte) (int, error) {
	t.read = append(t.read, b...)
	if name := half.Find(t.read); name != nil {
		if err := os.WriteFile(string(name), []byte("half\n"), 0o600); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func main() {
	if slices.Equal(os.Args[1:], []string{"login", "status"}) {
		return
	}
	os.Exit(codexstandin.Run(codexstandin.Script{Sleep: true}, os.Args[1:], io.TeeReader(os.Stdin, &task{}), os.Stdout))
}
`

func (s *wfgState) codexReady() {
	if at := os.Getenv(wfgCodex); at != "" {
		s.tb.Logf("Codex is %s", at)
		return
	}
	s.must(os.Setenv(wfgCodex, s.program("codex", wfgCodexStandIn)))
	s.tb.Cleanup(func() { _ = os.Unsetenv(wfgCodex) })
	s.tb.Logf("%s is not set: Codex is a STAND-IN, so what follows is no evidence of a real Codex", wfgCodex)
}

func (s *wfgState) passedOn(id, lane string) {
	goos := map[string]string{"win": "windows", "wsl": "linux"}[lane]
	row := regexp.MustCompile(`: \{"kind":"scenario","id":"` + id + `","result":"passed","build":"[^"]+","os":"` + goos + `"`)
	s.need(len(row.FindAllString(s.sealed[lane], -1)) == 1 && strings.Contains(s.sealed[lane], "--- PASS: "+wfgTests[id]+" ("), "the %s record has no passed %s", lane, id)
	s.tb.Logf("%s passed in the sealed %s record", id, lane)
}

func (s *wfgState) droppedIn(id, why string) {
	for lane, host := range map[string]string{"win": "windows", "wsl": "wsl"} {
		l := "require: " + id + " on the " + host + " lane: " + why
		s.need(strings.Contains(s.sealed[lane], "\n"+l+"\n"), "the %s record has no line %q", lane, l)
		s.tb.Logf("%s", l)
	}
}

var (
	wfgLeft = regexp.MustCompile(`evidence: checkout left behind: (\S+): ("(?:[^"\\]|\\.)*") on "([^"]*)" with \["[^"]`)
	wfgItem = regexp.MustCompile(`"([^"]*)"`)
)

// wfgListed is every worktree or branch that out lists for repo, sorted.
func wfgListed(out, kind, when, repo string) (all []string, err error) {
	head := "evidence: " + kind + " " + when + ": " + repo + ": "
	for l := range strings.Lines(out) {
		_, text, ok := strings.Cut(strings.TrimRight(l, "\r\n"), head)
		if !ok {
			continue
		}
		if kind == "branches" {
			for _, m := range wfgItem.FindAllStringSubmatch(text, -1) {
				all = append(all, m[1])
			}
			continue
		}
		if text, err = strconv.Unquote(text); err != nil {
			return nil, err
		}
		for w := range strings.Lines(text) {
			all = append(all, strings.Join(strings.Fields(w), " "))
		}
	}
	slices.Sort(all)
	return all, nil
}

// wfgRestored needs, for each repository, before and after listings in out that are
// equal but for a dirty checkout, and its branch, that out names as left behind.
func wfgRestored(out string, repos ...string) error {
	for _, repo := range repos {
		for _, kind := range []string{"worktrees", "branches"} {
			before, err := wfgListed(out, kind, "before", repo)
			after, err2 := wfgListed(out, kind, "after", repo)
			if err := errors.Join(err, err2); err != nil {
				return err
			}
			for _, m := range wfgLeft.FindAllStringSubmatch(out, -1) {
				p, err := strconv.Unquote(m[2])
				if err != nil {
					return err
				}
				after = slices.DeleteFunc(after, func(l string) bool {
					return m[1] == repo && (kind == "worktrees" && strings.HasPrefix(l, filepath.ToSlash(p)+" ") || kind == "branches" && strings.HasPrefix(l, m[3]+" "))
				})
			}
			if len(before) == 0 || !slices.Equal(before, after) {
				return fmt.Errorf("%s of %s: %q before, %q after", kind, repo, before, after)
			}
		}
	}
	return nil
}

// ---- The isolated child, the token, the code hosts --------------------------

// inChild is fs on the child's rig as a step.
func (s *wfgState) inChild(fs ...func(c *iwcState)) func() error {
	return s.step(func() {
		for _, f := range fs {
			s.must(s.child.tb.run(func() { f(s.child) }))
		}
	})
}

func (s *wfgState) goTests(tags, test, pkg string) {
	s.panel = &fspState{wteState: wteState{tb: s.kit()}}
	s.must(s.panel.tb.run(func() { s.panel.goTest(tags, test, pkg) }))
}

func (s *wfgState) tokenHeld() {
	if runtime.GOOS != "windows" {
		plpSuite.repo = pcgRoot
		r, err := plpReadRecord("HEAD", plpRuns+wfgWin)
		s.must(err)
		s.need(plpSealed(r.content) && r.header["commit"] == wfgE, "%s is not the sealed record of E", wfgWin)
		s.need(plpHas(r.output, "ok  \t"+alrPkg+"internal/x/worktree\t"), "%s has no ok line of x/worktree", wfgWin)
		return
	}
	s.must(fspPassed(s.panel.run, wfgToken, s.panel.out))
	for _, c := range []string{"cmd_in_the_checkout", "cmd_in_the_source_checkout", "Git_Bash_in_the_checkout", "Git_Bash_in_the_source_checkout"} {
		s.must(fspPassed(s.panel.run, wfgToken+"/"+c, s.panel.out))
	}
}

func (s *wfgState) limitWritten() {
	b, err := os.ReadFile(filepath.Join(pcgRoot, "docs", "harness", "areas", "x-forge-worktree.md"))
	s.must(err)
	s.need(strings.Contains(string(b), "a command that a session runs through Git Bash can write any checkout the owner prepared for the sandbox, the source checkout among them"), "the area document does not record the limit")
}

var wfgDriver = []string{"TestCodeHostCleanupSettlesWhatARunLeft", "TestSignOutRegistersTheSignInFirst", "TestProviderWritesInACapture",
	"TestFrontNamesTheProgramOfARequest", "TestGitTrustsTheProxysAuthority"}

func (s *wfgState) driverHolds() {
	for _, name := range append(slices.Clone(wfgDriver), wfgDriver[0]+"/gh/request_and_branch", wfgDriver[0]+"/glab/request_and_branch") {
		s.must(fspPassed(s.panel.run, name, s.panel.out))
	}
}

// wfgForge stands in for one code host: a bare repository, which the clone pushes to,
// and one request, which only the host's writing client opens and closes. dsh reads the
// host through stubforge, which refuses every write.
type wfgForge struct {
	client, noun, head, page string // head is the option that names the branch
	bare, clone, writer, sid string
	mu                       sync.Mutex
	state, checks, branch    string
}

func (f *wfgForge) has(branch string) bool {
	code, _, _, err := ldrExec(time.Minute, f.clone, ldrGitEnv(), "git", "--git-dir="+f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil && code == 0
}

// run is the writing client's command args.
func (f *wfgForge) run(stubs *stubforge.Stub, args []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	verb, i := strings.Join(args[:min(2, len(args))], " "), slices.Index(args, f.head)
	switch {
	case verb == f.noun+" create" && f.state == "" && i > 0 && i+1 < len(args) && f.has(args[i+1]):
		f.state, f.checks, f.branch = "open", "pending", args[i+1]
	case verb == f.noun+" close" && f.state == "open" && slices.Contains(args, path.Base(f.page)):
		f.state = "closed"
	default:
		return "", fmt.Errorf("%s cannot run %q: its request is %q", f.client, args, f.state)
	}
	f.says(stubs)
	return f.page + "\n", nil
}

// says scripts dsh's reads with what the host holds now.
func (f *wfgForge) says(stubs *stubforge.Stub) {
	pr := map[string]any{"title": "Add " + f.branch, "state": strings.ToUpper(f.state), "mergeable": "MERGEABLE",
		"statusCheckRollup": []any{map[string]string{"state": map[string]string{"pending": "PENDING", "passing": "SUCCESS"}[f.checks]}}}
	if f.client == stubforge.GLab {
		pr = map[string]any{"title": "Add " + f.branch, "state": map[string]string{"open": "opened", "closed": "closed"}[f.state], "detailed_merge_status": "mergeable",
			"head_pipeline": map[string]string{"status": map[string]string{"pending": "running", "passing": "success"}[f.checks]}}
	}
	view, _ := json.Marshal(pr)
	stubs.Script(f.client, stubforge.Reply{Verb: "auth status"}, stubforge.Reply{Verb: f.noun + " list", Stdout: "[]"},
		stubforge.Reply{Verb: f.noun + " view", Stdout: string(view)})
}

// wfgClient is gh or glab as the agent and the owner use it: it asks the stand-in host at %[1]q.
const wfgClient = `package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
)

func main() {
	args, _ := json.Marshal(os.Args[1:])
	got, err := http.Post(%[1]q, "application/json", bytes.NewReader(args))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	said, _ := io.ReadAll(got.Body)
	if got.StatusCode != http.StatusOK {
		fmt.Fprint(os.Stderr, string(said))
		os.Exit(1)
	}
	fmt.Print(string(said))
}
`

func (s *wfgState) codeHosts() {
	s.stubs = stubforge.Install(s.kit())
	s.forges = []*wfgForge{
		{client: stubforge.GH, noun: "pr", head: "--head", page: "https://github.com/dsh-qa/rehearsal/pull/7"},
		{client: stubforge.GLab, noun: "mr", head: "--source-branch", page: "https://gitlab.com/dsh-qa/rehearsal/-/merge_requests/3"},
	}
	for _, f := range s.forges {
		s.scratchRepo("clone-"+f.client, "")
		f.clone, f.bare = s.repo, filepath.Join(s.tb.TempDir(), f.client+".git")
		s.scratchGit(f.clone, "clone", "-q", "--bare", f.clone, f.bare)
		origin, _, _ := strings.Cut(strings.Replace(f.page, "/-/", "/", 1), "/"+map[string]string{"pr": "pull", "mr": "merge_requests"}[f.noun]+"/")
		s.scratchGit(f.clone, "remote", "add", "origin", origin+".git")
		s.scratchGit(f.clone, "remote", "set-url", "--push", "origin", filepath.ToSlash(f.bare))
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var args []string
			err := json.NewDecoder(r.Body).Decode(&args)
			said := ""
			if err == nil {
				said, err = f.run(s.stubs, args)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			_, _ = io.WriteString(w, said)
		}))
		s.tb.Cleanup(host.Close)
		f.writer = s.program(f.client, fmt.Sprintf(wfgClient, host.URL))
	}
}

// opened has a session in each clone do what DH-E-XFORGE-3's agent is asked to do.
func (s *wfgState) opened(branch string) {
	for _, f := range s.forges {
		s.repo, s.space = f.clone, ""
		f.sid = s.started()
		s.calls(f.sid, "bash", "", map[string]string{"command": `export PATH="$(cygpath -u '` + filepath.Dir(f.writer) + `' 2>/dev/null || echo '` + filepath.Dir(f.writer) + `'):$PATH"`})
		open := map[string]string{"pr": " --title rehearsal --body scenario", "mr": " --yes --title rehearsal --description scenario"}[f.noun]
		_, got := s.calls(f.sid, "bash", "", map[string]string{"command": "git switch -c " + branch + " ; git commit --allow-empty -m " + branch + " ; git push -u origin " + branch +
			" ; " + f.client + " " + f.noun + " create " + f.head + " " + branch + open})
		s.need(strings.Contains(got, f.page), "%s answered %s, want the address %s", f.client, got, f.page)
	}
}

// listed needs each host's request in state, and its branch there only while it is open.
func (s *wfgState) listed(state, branch string) {
	for _, f := range s.forges {
		f.mu.Lock()
		s.tb.Logf("%s has its request from %s %s; the branch is there: %v", f.client, f.branch, f.state, f.has(branch))
		s.need(f.state == state && f.branch == branch && f.has(branch) == (state == "open"), "%s has a request from %q that is %q, and %s there: %v; want %s", f.client, f.branch, f.state, branch, f.has(branch), state)
		f.mu.Unlock()
	}
}

// shown needs one card, in view, on each session's panel.
func (s *wfgState) shown(state, checks string, refresh bool) {
	for _, f := range s.forges {
		s.fill(f.sid, "x")
		if refresh {
			s.press("#forge-refresh", "true")
		} else {
			s.inView("#forge-refresh")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		err := procwait.Poll(ctx, func() bool {
			return s.fact(browser.PanelShows("#forge-refresh") + ` && (cards => cards.length === 1 && cards[0].offsetParent !== null && cards[0].dataset.state === '` + state + `' && cards[0].dataset.checks === '` + checks +
				`' && !!cards[0].querySelector('a[href="` + f.page + `"]'))([...document.querySelectorAll('#forge-cards .fg-card')])`)
		})
		cancel()
		if err != nil {
			is, _ := browser.Eval[string](s.web.page, `JSON.stringify([...document.querySelectorAll('#forge-cards .fg-card')].map(c => [c.offsetParent !== null, {...c.dataset}, c.textContent]))`)
			s.tb.Fatalf("%s's panel does not show its one card, in view, %s with checks %s: it has %s; dsh ran %d reads", f.client, state, checks, is, len(s.stubs.Calls()))
		}
		s.tb.Logf("%s's panel shows one card, %s, checks %s", f.client, state, checks)
	}
}

func (s *wfgState) checked() {
	for _, f := range s.forges {
		f.mu.Lock()
		f.checks = "passing"
		f.says(s.stubs)
		f.mu.Unlock()
	}
}

func (s *wfgState) closed(branch string) {
	for _, f := range s.forges {
		_, err := s.run(time.Minute, f.writer, f.noun, "close", path.Base(f.page))
		s.must(err)
		s.scratchGit(f.clone, "push", "-q", "origin", "--delete", branch)
	}
}

func (s *wfgState) readsOnly() {
	seen := map[string]int{}
	for _, c := range s.stubs.Calls() {
		seen[c.Program+" "+strings.Join(c.Args[:min(2, len(c.Args))], " ")]++
		s.need(!c.Refused, "dsh ran %s %q, which is no read", c.Program, c.Args)
	}
	s.tb.Logf("dsh ran %v", seen)
	s.need(seen["gh pr view"] >= 3 && seen["glab mr view"] >= 3, "dsh read the requests %v, want each state read", seen)
}

// wfgSignedIn is the preflight of the provided code hosts: each client's auth status.
func wfgSignedIn(run func(client string, args ...string) (int, string, error)) error {
	for _, h := range [][3]string{{"gh", "github.com", "github-test-repo"}, {"glab", "gitlab.com", "gitlab-test-repo"}} {
		if code, said, err := run(h[0], "auth", "status", "--hostname", h[1]); err != nil || code != 0 {
			return fmt.Errorf("fail (preflight: %s): %s auth status --hostname %s: exit %d, %v: %s", h[2], h[0], h[1], code, err, fsdTail(said, 5))
		}
	}
	return nil
}

func (s *wfgState) providedOrNamed(why string) {
	if os.Getenv("DSH_GITHUB_TEST_REPO") != "" && os.Getenv("DSH_GITLAB_TEST_REPO") != "" {
		s.must(wfgSignedIn(func(client string, args ...string) (int, string, error) {
			code, _, se, err := ldrExec(time.Minute, pcgRoot, os.Environ(), client, args...)
			s.tb.Logf("%s %s: exit %d", client, strings.Join(args, " "), code)
			return code, se, err
		}))
		s.runs("DH-E-XFORGE-3")
		s.passedHere("DH-E-XFORGE-3")
		return
	}
	s.readSealed()
	s.droppedIn("DH-E-XFORGE-3", why)
	fmt.Println("  DH-E-XFORGE-3 on the hosts themselves: " + why)
}

// ---- The two lane records (P-242 (5), P-245 (5), P-268) ---------------------

func (s *wfgState) twoLane() {
	s.gh(nil, "auth", "status")
	var pr struct {
		Body string
		Head struct{ SHA string }
	}
	s.gh(&pr, "api", fmt.Sprintf("repos/%s/pulls/%d", alrSlug, wfgPR))
	s.git, s.body = alrGit{dir: pcgRoot}, s.description(wfgPR, pr.Body)
	_, err := s.git.out("fetch", "--no-tags", "--quiet", "origin", "main")
	s.must(err)
	s.fetchFrom(wfgPR, pr.Head.SHA)
	s.fetchFrom(wfgPR, wfgE)
	in, err := s.git.yes("merge-base", "--is-ancestor", wfgE, pr.Head.SHA)
	s.must(err)
	s.need(in, "E is not in the pull request")
}

func (s *wfgState) laneFacts() {
	for l := range strings.Lines(s.body) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), wfgLine); ok {
			s.need(s.line == nil, "the description has two lines %q", wfgLine)
			s.line = strings.Fields(rest)
		}
	}
	var registry struct {
		Merged bool
		Merge  string `json:"merge_commit_sha"`
	}
	s.gh(&registry, "api", "repos/"+alrSlug+"/pulls/948")
	var repair []struct{ MergeCommit struct{ OID string } }
	s.gh(&repair, "pr", "list", "--repo", alrSlug, "--state", "merged", "--head", wfgRepair, "--json", "number,mergeCommit")
	s.need(registry.Merged && len(repair) == 1, "#948 merged: %v; %d merged pull requests of P-268's repair, want one", registry.Merged, len(repair))
	s.merges = []string{registry.Merge, repair[0].MergeCommit.OID}
	var err error
	plpSuite.repo = pcgRoot
	s.files, err = plpRunsFiles(wfgE)
	s.must(err)
	base, err := s.git.line("merge-base", "origin/main", wfgE)
	s.must(err)
	s.diff, err = s.git.changed(base, wfgE)
	s.must(err)
}

func (s *wfgState) ancestors() {
	want := []string{"f6aeb1a1a3ea346a30eeb9041316e1ae5cb6f1ea", "d77b500ed5d15fc39b29c2416c89cc569d11c80a", s.merges[0]}
	s.need(slices.Equal(s.line, want), "the line names %q, want %q", s.line, want)
	for _, c := range append(slices.Clone(s.line), s.merges[1]) {
		ok, err := s.git.yes("merge-base", "--is-ancestor", c, wfgE)
		s.must(err)
		s.need(ok, "%s is no ancestor of E", c)
		s.tb.Logf("git merge-base --is-ancestor %s %s: exit 0", alr7(c), alr7(wfgE))
	}
}

func (s *wfgState) recordsQualify() {
	alone, err := plpShow("HEAD", plpRuns+"alone-"+wfgWSL)
	s.must(err)
	for _, name := range []string{wfgWin, wfgWSL} {
		r, err := plpReadRecord("HEAD", plpRuns+name)
		s.must(err)
		s.need(plpSealed(r.content), "%s is not sealed", name)
		sum, err := wfgQualifies(r, plpLines(string(alone)), s.diff, func(test string) ([]string, error) {
			return s.git.lines("grep", "-lE", `^func `+test+`\(`, wfgE, "--", "*_test.go")
		})
		s.need(err == nil, "%s: %v", name, err)
		s.tb.Logf("%s qualifies: %s", name, sum)
	}
}

var (
	wfgGate  = regexp.MustCompile(`^harness-gate: gate \d+/14 (\S+) --`)
	wfgFail  = regexp.MustCompile(`^harness-gate: FAIL (\S+) \(`)
	wfgTestF = regexp.MustCompile(`^--- FAIL: (Test\w+) \(`)
	wfgCover = regexp.MustCompile(`^github\.com/smartpcr/agent-plugin/(\S+): [\d.]+% < 85%`)
)

// wfgQualifies judges a lane record of E by P-194 (1): 14 gates ran, and each that
// failed is test, coverage or self and failed only on what the stage's diff does
// not touch, and each test that failed passes three times alone on E.
func wfgQualifies(r *plpRecord, alone, diff []string, declares func(string) ([]string, error)) (string, error) {
	if r.header["commit"] != wfgE || !strings.HasPrefix(r.header["tree"], "clean") || r.exit == "" {
		return "", fmt.Errorf("a record of %q, tree %q, exit %q; want a finished one of a clean E", r.header["commit"], r.header["tree"], r.exit)
	}
	gate, gates, explained := "", 0, map[string][]string{}
	var failed []string
	touched := func(dir string) bool {
		return slices.ContainsFunc(diff, func(f string) bool { return path.Dir(f) == dir })
	}
	for _, l := range r.output {
		if m := wfgGate.FindStringSubmatch(l); m != nil {
			gate, gates = m[1], gates+1
		} else if m := wfgFail.FindStringSubmatch(l); m != nil {
			failed = append(failed, m[1])
		} else if strings.Contains(l, "remove its CoverageDebt entry") || strings.Contains(l, "[build failed]") || strings.HasPrefix(l, "panic: test timed out") {
			return "", fmt.Errorf("gate %s has a failure that nothing sets aside: %s", gate, l)
		} else if m := wfgTestF.FindStringSubmatch(l); m != nil {
			files, err := declares(m[1])
			if err != nil || len(files) == 0 {
				return "", fmt.Errorf("no file declares %s: %v", m[1], err)
			}
			for _, f := range files {
				if _, f, _ = strings.Cut(f, ":"); touched(path.Dir(f)) {
					return "", fmt.Errorf("%s fails in %s, whose package the stage changes", m[1], f)
				}
			}
			if !wfgAlone(alone, gate, m[1]) {
				return "", fmt.Errorf("%s has no three passes alone for gate %s", m[1], gate)
			}
			explained[gate] = append(explained[gate], m[1])
		} else if m := wfgCover.FindStringSubmatch(l); m != nil {
			// The figures follow the gate's own FAIL line, before the next gate.
			if touched(m[1]) {
				return "", fmt.Errorf("%s is under 85%% and the stage changes it", m[1])
			}
			explained[gate] = append(explained[gate], m[1])
		}
	}
	if gates != 14 || (r.exit == "0") != (len(failed) == 0) {
		return "", fmt.Errorf("%d gates ran, exit %s with %q failed", gates, r.exit, failed)
	}
	for _, g := range failed {
		if !slices.Contains([]string{"test", "coverage", "self"}, g) || explained[g] == nil {
			return "", fmt.Errorf("gate %s failed and nothing sets it aside", g)
		}
	}
	return fmt.Sprintf("failed gates %q, set aside for %q", failed, explained), nil
}

// wfgAlone: one section of the alone file runs test for gate on a clean E, and
// shows three passes, no failure and exit 0.
func wfgAlone(alone []string, gate, test string) bool {
	n := slices.Index(alone, "run: "+gate+" "+test)
	if n < 0 {
		return false
	}
	sec := alone[n+1:]
	if n := slices.IndexFunc(sec, func(l string) bool { return strings.HasPrefix(l, "run: ") }); n >= 0 {
		sec = sec[:n]
	}
	text := strings.Join(sec, "\n")
	return strings.Count(text, "--- PASS: "+test+" (") == 3 && !strings.Contains(text, "--- FAIL") &&
		slices.Contains(sec, "commit: "+wfgE) && plpHas(sec, "tree: clean") && slices.Contains(sec, "exit: 0")
}

func (s *wfgState) laneLogs() {
	for _, name := range []string{wfgWin, wfgWSL} {
		l, err := plpReadLaneLog("HEAD", plpRuns+"lanerun-"+name)
		s.must(err)
		s.need(plpSealed(l.content), "lanerun-%s is not sealed", name)
		s.need(plpHas(l.lines, "lanerun: acquired after "), "lanerun-%s has no acquired line", name)
		s.need(name != wfgWin || slices.Contains(l.lines, "lanerun: hold 6h40m0s"), "lanerun-%s does not hold 6h40m0s", name)
	}
}

var wfgRow = regexp.MustCompile("(?m)^\\| `([0-9a-f]{8})` \\| (\\w+) \\| `([^`]+)` \\| (.*accepts nothing \\(P-268\\).*) \\|\\r?$")

func (s *wfgState) interrupted(want *godog.Table) error {
	return s.tb.run(func() {
		var got, rows []string
		for _, m := range wfgRow.FindAllStringSubmatch(s.body, -1) {
			got = append(got, strings.Join(m[1:4], " "))
			s.need(strings.HasPrefix(m[4], "interrupted, 1 of 3 attempts"), "the run of %s is %q", m[3], m[4])
		}
		for _, r := range want.Rows[1:] {
			rows = append(rows, r.Cells[0].Value+" "+r.Cells[1].Value+" "+r.Cells[2].Value)
		}
		slices.Sort(got)
		slices.Sort(rows)
		s.need(slices.Equal(got, rows), "the description lists %q, want %q", got, rows)
		s.line = rows
	})
}

func (s *wfgState) placed() {
	for _, row := range s.line {
		record := strings.Fields(row)[2]
		sealed := map[string]bool{}
		for _, f := range s.files {
			if strings.HasSuffix(f, record) {
				b, err := plpShow(wfgE, f)
				s.must(err)
				sealed[f] = plpSealed([]byte(strings.ReplaceAll(string(b), "\r\n", "\n")))
			}
		}
		s.tb.Logf("at E, sealed or not: %v", sealed)
		s.must(wfgPlaced(record, sealed))
	}
}

// wfgPlaced judges where the files of record's run are (P-268 (4), (8) (c)): sealed
// says of each whether it ends in its SHA-256.
func wfgPlaced(record string, sealed map[string]bool) error {
	names, want := map[string]bool{}, plpRuns
	for f, ok := range sealed {
		names[path.Base(f)] = true
		if !ok {
			want = plpIntr
		}
	}
	if !names[record] {
		return fmt.Errorf("%s is not at E", record)
	}
	if !names["lanerun-"+record] {
		want = plpIntr
	}
	for f := range sealed {
		if path.Dir(f)+"/" != want {
			return fmt.Errorf("%s is not in %s", f, want)
		}
	}
	return nil
}

func InitializeScenario_worktrees_and_code_host_status_worktree_and_forge_guarded_rehearsal(ctx *godog.ScenarioContext) {
	s := &wfgState{pcgState: pcgState{cpjState: cpjState{woiState: woiState{tb: &pfoTB{TB: pcgOuterT}}}}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)
	step := func(text string, f func()) { ctx.Step(mapcLit(text), s.step(f)) }
	with := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.tb.run(func() { f(a) }) })
	}
	with2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.tb.run(func() { f(a, b) }) })
	}

	step("dsh built from the checkout and the installed Chrome", s.driverReady)
	step("DH-E-XFORGE-2 runs on its scratch repositories", func() { s.runs("DH-E-XFORGE-2") })
	step("it passed for that dsh and nothing was skipped", func() { s.passedHere("DH-E-XFORGE-2") })
	with(`^git worktree list and the branches of "([^"]+)" after equal those before, but for named dirty checkouts$`, func(repos string) {
		s.must(wfgRestored(s.last.out, strings.Split(repos, ", ")...))
	})

	with2(`^a scratch repository "([^"]+)" with the branches "([^"]*)"$`, s.scratchRepo)
	step("dsh web with x.worktree and x.forge over stub gh and glab, open in the installed Chrome", func() { s.webOpen("workspace-write") })
	step("a session in the repository, on a stand-in model on loopback", func() { s.started() })
	with(`^the owner creates the worktree "([^"]+)" from the session's panel and sends a prompt$`, s.createsTaken)
	with(`^the turn is blocked with "([^"]+)", asks no model and leaves nothing behind$`, s.blocked)
	step("Retry is refused for the same reason and makes nothing", s.retryRefused)
	with(`^the owner creates a worktree with the name left empty and the session writes "([^"]+)"$`, s.createsUnnamed)
	with(`^"([^"]+)" is in the new checkout only, and the session's row shows the worktree mark$`, s.onlyInCheckout)
	step("that checkout is removed by hand and the owner sends a prompt", s.removedByHand)
	with(`^the owner restores the checkout from the panel and the session writes "([^"]+)"$`, s.restores)
	step("once the checkouts and their branches are removed, git worktree list and the branches equal those from before", s.cleaned)

	child := func(text string, fs ...func(c *iwcState)) { ctx.Step(mapcLit(text), s.inChild(fs...)) }
	step("a scratch repository with the user's own changes, and a dsh host with an isolated target on scripted models", func() {
		s.child = &iwcState{wteState: wteState{tb: s.kit()}}
		s.must(s.child.tb.run(func() { s.child.userRepo(); s.child.dsh("isolation: worktree") }))
	})
	child("an isolated child that has edited a file and is still at work", (*iwcState).atWork)
	child("the parent cancels it", (*iwcState).cancels)
	child("its record says aborted and names its branch, and its checkout is kept as dirty",
		func(c *iwcState) { c.settles("aborted") }, func(c *iwcState) { c.released("dirty") })
	child("the user's checkout is unchanged", (*iwcState).unchangedTree)
	child("once that checkout and its branch are removed, git worktree list and the refs equal those from before", (*iwcState).removable)

	step("the scenario files the stage merged are those its sealed records ran", s.scenarioFilesSame)
	step("Claude Code is signed in on this host", s.clientReady)
	with2(`^"(DH-E-XFORGE-\d)" runs here with that client and passes, and the listings of "([^"]+)" after equal those before$`, s.runsRestored)
	with2(`^the sealed Windows and WSL records hold "(DH-E-XFORGE-\d)" passed too, with the listings of "([^"]+)" restored$`, s.sealedToo)
	step("Codex at DSH_SCENARIO_CODEX_PATH, or a stand-in that says so when it is unset", s.codexReady)
	step("the test of DH-E-SUBAGENT-7 runs whole with both", func() { s.runs("DH-E-SUBAGENT-7") })
	step("it passed, and nothing was skipped or dropped", func() { s.passedHere("DH-E-SUBAGENT-7") })
	with(`^git worktree list and the branches of "([^"]+)" after equal those before$`, func(repo string) { s.must(wfgRestored(s.last.out, repo)) })

	step("two sessions under workspace-write, each in its own worktree of the repository", s.twoSessions)
	step("each edits and commits README.md there, and tries once to create a file in the source checkout", s.eachTries)
	step("each try was refused by this host's sandbox, and no approval was asked for it", s.eachRefusedHere)
	step("neither file is there, and the source checkout's listing equals the one from before", s.sourceSame)
	step("each branch holds its session's one commit, made without an approval", s.oneCommitEach)
	step("DH-E-XFORGE-1, which makes the same tries with a signed-in model, passes on this host", func() {
		s.clientReady()
		s.runsRestored("DH-E-XFORGE-1", "parallel")
	})

	step("this host's venue for "+wfgToken+": Windows runs it, Linux reads the Windows lane record", func() { s.tb.Logf("this host is %s", runtime.GOOS) })
	step("the token test is run or read", func() {
		if runtime.GOOS == "windows" {
			s.goTests("", wfgToken, "./internal/x/worktree")
		}
	})
	step("cmd wrote in the checkout and was refused the source checkout, and Git Bash wrote both", s.tokenHeld)
	step("the area document records that limit of Git Bash", s.limitWritten)

	step("stand-ins for github.com and gitlab.com, each with a repository, its clone and a client that writes there", s.codeHosts)
	step("dsh web with x.forge, reading them through stub gh and glab, open in the installed Chrome", func() { s.webOpen("danger-full-access") })
	with(`^a session in each clone pushes "([^"]+)" and opens a request from it, with gh pr create and with glab mr create$`, s.opened)
	with(`^each host lists one open request, from the pushed branch "([^"]+)"$`, func(b string) { s.listed("open", b) })
	step("each session's panel shows its one request, open with its checks pending", func() { s.shown("open", "pending", false) })
	step("the check of each request passes", s.checked)
	step("each panel shows the checks passing, with no refresh pressed", func() { s.shown("open", "passing", false) })
	with(`^the owner closes each request and deletes "([^"]+)" at each host$`, s.closed)
	with(`^each host lists its request as closed, and its repository has no branch "([^"]+)"$`, func(b string) { s.listed("closed", b) })
	step("each panel shows its request as closed once refreshed", func() { s.shown("closed", "passing", true) })
	step("all dsh itself ran of gh and glab were reads", s.readsOnly)
	with(`^DH-E-XFORGE-3 passed on the two provided repositories once gh auth status and glab auth status did, or without the repositories is named "([^"]+)"$`, s.providedOrNamed)
	step("the driver's own checks run on stand-ins for the two code hosts", func() {
		s.goTests("scenario", "("+strings.Join(wfgDriver, "|")+")", "./internal/testkit/scenarios")
	})
	step("its cleanup closes a request it left and deletes the branch at each host, and a sign-out first registers the sign-in that undoes it", s.driverHolds)

	step("a signed-in gh, and pull request #1035 with its head and origin/main fetched", s.twoLane)
	step("its two-lane line, the merge commits of #948 and of P-268's repair and the committed records of E are read", s.laneFacts)
	step("the line names Stage 7.1's, Stage 7.2's and #948's commits, and those three and the repair are ancestors of E", s.ancestors)
	step("the Windows and the WSL record name E, are sealed and qualify under P-194 (1)", s.recordsQualify)
	step("each has its sealed lanerun log with an acquired line, and the Windows one holds 6h40m0s", s.laneLogs)
	ctx.Step(`^the description lists exactly these runs as interrupted, 1 of 3 attempts, accepting nothing:$`, s.interrupted)
	step("at E every file of those runs is in runs/interrupted/ when one is unsealed or unpaired, else in runs/", s.placed)
}

func TestE2E_worktrees_and_code_host_status_worktree_and_forge_guarded_rehearsal(t *testing.T) {
	pcgOuterT = t
	pcgBins, pcgRuns, pcgSeen = map[string]string{}, map[string]*pcgRun{}, nil
	var err error
	if woiKW, err = woiKeywords(wfgFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	if pcgTmp, err = os.MkdirTemp("", "wfg-"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pfoPoll(func() bool { return os.RemoveAll(pcgTmp) == nil }); err != nil {
			t.Errorf("removing %s: %v", pcgTmp, err)
		}
	})
	// The model and the route of the signed-in runs, when the runner names none.
	for k, v := range map[string]string{pcgRoute: "sonnet", "DSH_SCENARIO_ROUTES": "claude-code"} {
		if os.Getenv(k) == "" {
			t.Setenv(k, v)
		}
	}
	suite := godog.TestSuite{
		Name:                "worktrees_and_code_host_status_worktree_and_forge_guarded_rehearsal",
		ScenarioInitializer: InitializeScenario_worktrees_and_code_host_status_worktree_and_forge_guarded_rehearsal,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"worktrees_and_code_host_status_worktree_and_forge_guarded_rehearsal.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the worktree and forge guarded rehearsal scenarios failed")
	}
}

// ---- The judges refuse false evidence ----------------------------------------

func TestWfgAListingThatChangedIsRefused(t *testing.T) {
	const same = `x: evidence: worktrees before: r: "C:/t/r  abc [main]"
x: evidence: branches before: r: ["main abc"]
x: evidence: branches after: r: ["main abc"]
`
	left := same + `x: evidence: worktrees after: r: "C:/t/r             abc [main]\nC:/t/r/.agents/w  abc [dsh-w]"` + "\n"
	named := `x: evidence: checkout left behind: r: "C:/t/r/.agents/w" on "dsh-w" with `
	for out, want := range map[string]bool{
		same + `x: evidence: worktrees after: r: "C:/t/r  abc [main]"` + "\n": true,
		same:                                 false, // no after listing
		left:                                 false, // a checkout nobody named
		left + named + `["?? f.txt"]` + "\n": true,
		left + named + `[""]` + "\n":         false, // a clean checkout can be removed
	} {
		if err := wfgRestored(out, "r"); (err == nil) != want {
			t.Errorf("%v, want restored %v:\n%s", err, want, out)
		}
	}
}

func TestWfgASignedOutCodeHostEndsThePreflight(t *testing.T) {
	for out, want := range map[string]string{"": "", "gh": "fail (preflight: github-test-repo)", "glab": "fail (preflight: gitlab-test-repo)"} {
		var asked []string
		err := wfgSignedIn(func(client string, args ...string) (int, string, error) {
			asked = append(asked, client+" "+strings.Join(args, " "))
			if client == out {
				return 1, "not logged in", nil
			}
			return 0, "", nil
		})
		if (err == nil) != (want == "") || err != nil && !strings.HasPrefix(err.Error(), want) {
			t.Errorf("with %q signed out the preflight gave %v, want %q", out, err, want)
		}
		if out != "gh" && !slices.Equal(asked, []string{"gh auth status --hostname github.com", "glab auth status --hostname gitlab.com"}) {
			t.Errorf("the preflight asked %q", asked)
		}
	}
}

func TestWfgALaneRecordOfTheStagesOwnFailureIsRefused(t *testing.T) {
	record := func(fail ...string) *plpRecord {
		r := &plpRecord{header: map[string]string{"commit": wfgE, "tree": "clean"}, exit: "0"}
		for i, g := range strings.Fields("gofmt vet g3 g4 test coverage g7 g8 g9 g10 g11 g12 g13 self") {
			r.output = append(r.output, fmt.Sprintf("harness-gate: gate %d/14 %s -- x", i+1, g))
			if len(fail) > 0 && fail[0] == g {
				r.output, r.exit = append(append(r.output, "harness-gate: FAIL "+g+" (1s)"), fail[1:]...), "1"
			}
		}
		return r
	}
	const cover, fails = "github.com/smartpcr/agent-plugin/src/a: 80.0% < 85% of statements", "--- FAIL: TestX (1s)"
	alone := plpLines("run: test TestX\ncommit: " + wfgE + "\ntree: clean\n" + strings.Repeat("--- PASS: TestX (0s)\n", 3) + "exit: 0\n")
	other := record()
	other.header["commit"] = wfgRecords
	for _, c := range []struct {
		what  string
		r     *plpRecord
		alone []string
		diff  string
		want  bool
	}{
		{"all passed", record(), nil, "src/a/a.go", true},
		{"another commit", other, nil, "docs/x.md", false},
		{"a test that passes alone", record("test", fails), alone, "docs/x.md", true},
		{"a test of the stage's own", record("test", fails), alone, "src/a/a.go", false},
		{"a test never run alone", record("test", fails), nil, "docs/x.md", false},
		{"coverage elsewhere", record("coverage", cover), nil, "docs/x.md", true},
		{"coverage of the stage's own", record("coverage", cover), nil, "src/a/a.go", false},
		{"a gate that must pass", record("vet", cover), nil, "docs/x.md", false},
		{"a failure without a cause", record("test"), alone, "docs/x.md", false},
	} {
		_, err := wfgQualifies(c.r, c.alone, []string{c.diff}, func(string) ([]string, error) { return []string{wfgE + ":src/a/a_test.go"}, nil })
		if (err == nil) != c.want {
			t.Errorf("%s: %v, want qualifying %v", c.what, err, c.want)
		}
	}
}

func TestWfgAnInterruptedRunsFilesAreWhereP268HasThem(t *testing.T) {
	const r = "win-abcdef0-20261229T1849Z.txt"
	for _, c := range []struct {
		files map[string]bool
		want  bool
	}{
		{map[string]bool{plpIntr + r: false}, true},
		{map[string]bool{plpRuns + r: false}, false},
		{map[string]bool{plpIntr + r: true}, true}, // sealed, but without its lanerun log
		{map[string]bool{plpRuns + r: true, plpRuns + "lanerun-" + r: true}, true},
		{map[string]bool{plpIntr + r: true, plpIntr + "lanerun-" + r: true}, false},
		{map[string]bool{plpIntr + r: false, plpRuns + "lanerun-" + r: true}, false},
		{map[string]bool{}, false},
	} {
		if err := wfgPlaced(r, c.files); (err == nil) != c.want {
			t.Errorf("%v: %v, want placed %v", c.files, err, c.want)
		}
	}
}
