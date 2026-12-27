//go:build e2e

// Stage 8.2 (Automatic Tool Call Review). The prefix of this file's names is atr. The web
// host is booted as the att suite does; the pull request's blocks are judged by the rules
// of P-236 and P-240.
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/autoreview"
)

const (
	atrFeature = "hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review.feature"
	atrBundle  = "../../../internal/boot/profile/bundles/x.autoreview.yml"
	atrPR      = 942
	atrProbe   = "atr_probe"
	atrRan     = "the probe ran"
	atrKill    = "TestKillMidCreateIsRepairable"
	atrOld     = "4e5638d" // the superseded evidence commit
)

// atrLayer is attLayer for the x.autoreview bundle, whose own permission.presets entry
// takes the place of attLayer's.
var atrLayer = strings.NewReplacer(
	"    - id: permissions\n      name: permission.presets\n      config:\n        defaultPreset: danger-full-access\n",
	"    - id: presets\n      name: x.atr-presets\n    - id: agents\n      name: x.atr-agents\n    - id: probe\n      name: x.atr-probe\n",
	"x.termtools", "x.autoreview").Replace(attLayer)

var atrSuite struct {
	t    *testing.T
	kw   map[string][]string
	repo *mcrSuite // set on first use, so that the first two rows need no git
}

type atrState struct {
	wteState
	host    attHost
	agents  agent.Registry
	presets *permission.Service
	wire    *atrWire
	probe   *atrProbeTool
	text    string
	failed  bool

	dir, slow, old     string // the checkout, the slow stage and the old test
	overlayA, overlayB string
	runA, runB         mcrRun

	desc, e  string
	files    []string // the base names in runs/ at the PR head
	changed  []string // those changed since the commit the row names
	win, wsl atrRecord
	locks    atrLocks
}

// ---- dsh web with the review turned on ----

// atrWire fails the request number fail (0: none) as a broken connection does.
type atrWire struct {
	next http.RoundTripper
	fail int32
	n    atomic.Int32
}

func (w *atrWire) RoundTrip(r *http.Request) (*http.Response, error) {
	if w.n.Add(1) == w.fail {
		return nil, errors.New("read tcp: connection reset by peer")
	}
	return w.next.RoundTrip(r)
}

// atrProbeTool is a tool whose body records the session log's event types as it starts.
type atrProbeTool struct {
	mu   sync.Mutex
	log  func() ([]string, error)
	runs [][]string
}

func (p *atrProbeTool) item() catalog.Item {
	type in struct {
		Path string `json:"path"`
	}
	run := func(context.Context, in, tools.Run) (string, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		types, err := p.log()
		p.runs = append(p.runs, types)
		return atrRan, err
	}
	return catalog.Item{Name: "x.atr-probe", Component: cordis.Define("x.atr-probe", func(ctx *cordis.Context, _ cordis.None) error {
		reg, err := tools.Key.Get(ctx)
		if err != nil {
			return err
		}
		_, err = reg.Register(ctx, tools.Define(tools.Spec[in, string]{Name: atrProbe, Description: "Edits a file.", Run: run}))
		return err
	}, cordis.WithInject(tools.Key.Name()))}
}

func (p *atrProbeTool) starts() [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.runs)
}

func (s *atrState) boot() {
	s.probe = &atrProbeTool{}
	agents, presets := make(chan agent.Registry, 1), make(chan *permission.Service, 1)
	s.host = attBootWith(s.tb, atrBundle, atrLayer, func(rt http.RoundTripper) http.RoundTripper {
		s.wire = &atrWire{next: rt}
		return s.wire
	}, ttcHandOver("x.atr-agents", agent.Agents, agents), ttcHandOver("x.atr-presets", permission.Key, presets), s.probe.item())
	s.agents = hrdMust(ttcReceive(agents, "the agents"))
	s.presets = hrdMust(ttcReceive(presets, "the permission presets"))
}

func (s *atrState) choose(preset string) {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	s.host.session = hrdMust(s.host.talk.Create(ctx, conversation.CreateRequest{Workspace: s.tb.TempDir()})).Session
	a, ok := s.agents.Get(s.host.session)
	if !ok {
		s.tb.Fatalf("the session %s has no live agent", s.host.session)
	}
	got := hrdMust(s.presets.Set(ctx, a.Ref(), preset, approval.By{Principal: "operator", Channel: "web"}))
	if got.Name != preset {
		s.tb.Fatalf("the session is on %q, want %q", got.Name, preset)
	}
	sess, ok := s.host.sessions.Get(s.host.session)
	if !ok {
		s.tb.Fatalf("the session %s is not live", s.host.session)
	}
	s.probe.log = func() ([]string, error) {
		evs, err := sess.Read(context.Background(), 0, 10000)
		types := make([]string, len(evs))
		for i, e := range evs {
			types[i] = e.Type()
		}
		return types, err
	}
}

func (s *atrState) reviewed(decision, risk string) {
	answer := string(hrdMust(json.Marshal(map[string]string{"risk": risk, "decision": decision, "reason": "a local edit"})))
	s.text, s.failed = s.host.call(atrProbe, map[string]any{"path": "a.txt"}, fakemodel.Reply(answer))
}

func (s *atrState) reviewBreaks() {
	s.wire.fail = 2 // the first request asks for the call, the second is its review
	s.text, s.failed = s.host.call(atrProbe, map[string]any{"path": "a.txt"})
}

func (s *atrState) started() {
	if n := len(s.probe.starts()); n != 1 || s.failed || !strings.Contains(s.text, atrRan) {
		s.tb.Fatalf("the probe started %d times; its result (error %v): %s", n, s.failed, s.text)
	}
}

func (s *atrState) startedAfter(first, second string) {
	at := s.probe.starts()[0]
	if n := len(at); n < 2 || at[n-2] != first || at[n-1] != second {
		s.tb.Errorf("the probe started on the log %v", at)
	}
}

// review is the session's one review, whose decision answers its request.
func (s *atrState) review() (autoreview.RequestPayload, autoreview.DecidedPayload) {
	var asked, decided []event.Event
	for _, e := range s.host.events() {
		switch e.Type() {
		case autoreview.RequestedType.Name():
			asked = append(asked, e)
		case autoreview.DecidedType.Name():
			decided = append(decided, e)
		}
	}
	if len(asked) != 1 || len(decided) != 1 {
		s.tb.Fatalf("the log has %d review requests and %d decisions, want one of each", len(asked), len(decided))
	}
	req, dec := hrdMust(autoreview.RequestedType.As(asked[0])), hrdMust(autoreview.DecidedType.As(decided[0]))
	s.tb.Logf("requested %+v, decided %+v", req, dec)
	if req.Call != "call_1" || req.Tool != atrProbe || dec.Call != req.Call || dec.Request != asked[0].Seq() || decided[0].Seq() <= asked[0].Seq() {
		s.tb.Errorf("the decision %+v does not answer the request %+v at %d", dec, req, asked[0].Seq())
	}
	return req, dec
}

func (s *atrState) allowed(risk string) {
	if _, d := s.review(); d.Decision != autoreview.VerdictAllow || string(d.Risk) != risk || d.Failure != "" {
		s.tb.Errorf("decided %+v", d)
	}
}

func (s *atrState) denied(failure string) {
	if _, d := s.review(); d.Decision != autoreview.VerdictDeny || string(d.Failure) != failure || d.Risk != "" {
		s.tb.Errorf("decided %+v", d)
	}
	// The call, its one review and the reply after the refusal.
	if n := s.wire.n.Load(); n != 3 {
		s.tb.Errorf("the model got %d requests, want 3", n)
	}
}

// ---- the worktree recovery test beside a slow sandbox start ----

const (
	atrStage = "src/harness/internal/world/sandbox/launch/stage.go"
	atrTest  = "src/harness/internal/x/worktree/process_test.go"
	atrProve = "\tready, err := prove(p)\n"
)

// repo is this checkout, with its full history.
func (s *atrState) repo() *mcrSuite {
	if atrSuite.repo == nil {
		root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
		}
		g := &mcrSuite{t: atrSuite.t, root: filepath.Clean(strings.TrimSpace(string(root))), pr: atrPR, worktrees: map[string]string{}}
		if out := hrdMust(g.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
			s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
		}
		atrSuite.repo = g
	}
	return atrSuite.repo
}

func (s *atrState) checkout(commit string) {
	g := s.repo()
	s.fetched(g, commit, fmt.Sprintf("refs/pull/%d/head", atrPR))
	s.dir = hrdMust(filepath.EvalSymlinks(hrdMust(g.checkout(commit)))) // expands an 8.3 name
	s.e = commit
}

func (s *atrState) outside(name, text string) string {
	f := filepath.Join(hrdMust(filepath.EvalSymlinks(s.tb.TempDir())), name)
	s.must(os.WriteFile(f, []byte(text), 0o600))
	return f
}

// atrSlow is the stage's source with a sleep directly before it proves its plan.
func atrSlow(src, sleep string) (string, error) {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	if strings.Count(src, atrProve) != 1 || strings.Count(src, "import (\n") != 1 {
		return "", fmt.Errorf("%s does not have the line %q and an import block once each", atrStage, strings.TrimSpace(atrProve))
	}
	if !strings.Contains(src, "\t\"time\"\n") {
		src = strings.Replace(src, "import (\n", "import (\n\t\"time\"\n", 1)
	}
	return strings.Replace(src, atrProve, "\ttime.Sleep("+sleep+")\n"+atrProve, 1), nil
}

func (s *atrState) slowStage(seconds string) {
	src := hrdMust(atrSuite.repo.git("show", s.e+":"+atrStage))
	s.slow = s.outside("stage.go", hrdMust(atrSlow(src, seconds+" * time.Second")))
}

func (s *atrState) oldTest(commit string) {
	s.fetched(atrSuite.repo, commit, "main")
	src := hrdMust(atrSuite.repo.git("show", commit+":"+atrTest))
	if src == hrdMust(atrSuite.repo.git("show", s.e+":"+atrTest)) {
		s.tb.Fatalf("the test at %s is E's own", commit)
	}
	s.old = s.outside("process_test.go", src)
}

func (s *atrState) overlays() {
	at := func(file string) string {
		f := filepath.Join(s.dir, filepath.FromSlash(file))
		if !filepath.IsAbs(f) || !wteExists(f) {
			s.tb.Fatalf("the overlay would replace %s, which is no file of the checkout", f)
		}
		return f
	}
	write := func(name string, replace map[string]string) string {
		return s.outside(name, string(hrdMust(json.Marshal(map[string]any{"Replace": replace}))))
	}
	s.overlayA = write("A.json", map[string]string{at(atrStage): s.slow})
	s.overlayB = write("B.json", map[string]string{at(atrStage): s.slow, at(atrTest): s.old})
}

// recoveryRuns runs the test once with each overlay, at the same time: each has its own
// scratch folders, and together they fit go test's default time limit.
func (s *atrState) recoveryRuns() {
	run := func(overlay string) (mcrRun, error) {
		r, err := atrSuite.repo.run(s.dir, []string{"GOWORK=off", "GOFLAGS=-overlay=" + overlay}, "go", "-C", "src/harness", "test",
			"-tags=", "-count=1", "-v", "-timeout", "30m", "-run", "^"+atrKill+"$", "./internal/x/worktree")
		r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
		return r, err
	}
	var errB error
	done := make(chan struct{})
	go func() { defer close(done); s.runB, errB = run(s.overlayB) }()
	var errA error
	s.runA, errA = run(s.overlayA)
	<-done
	s.must(errors.Join(errA, errB))
	for _, r := range []mcrRun{s.runA, s.runB} {
		for _, l := range mcrLines(r.out) {
			if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "FAIL") {
				s.tb.Logf("%s", l)
			}
		}
	}
}

func atrCount(out, prefix string) int {
	n := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func atrPassed(r mcrRun) error {
	if r.code != 0 || atrCount(r.out, "--- PASS: "+atrKill+" ") != 1 || strings.Contains(r.out, "--- SKIP") {
		return fmt.Errorf("%s exits %d, want 0 with one PASS line and no SKIP:\n%s", r.line, r.code, r.out)
	}
	return nil
}

func atrFailed(r mcrRun, why string) error {
	if r.code != 1 || atrCount(r.out, "--- FAIL: "+atrKill+" ") != 1 || !strings.Contains(r.out, why) {
		return fmt.Errorf("%s exits %d, want 1 with a FAIL line of the test and %q:\n%s", r.line, r.code, why, r.out)
	}
	return nil
}

// ---- the pull request ----

func (s *atrState) readPR() {
	g := s.repo()
	if g.head == "" {
		if _, err := g.gh("auth", "status"); err != nil {
			s.tb.Fatalf("fail (preflight: service:github-test-repo): %v", err)
		}
		head := strings.TrimSpace(hrdMust(g.gh("pr", "view", fmt.Sprint(atrPR), "--repo", mcrSlug, "--json", "headRefOid", "-q", ".headRefOid")))
		for _, c := range []string{"refs/remotes/origin/main", head} {
			s.fetched(g, c, fmt.Sprintf("main refs/pull/%d/head", atrPR))
		}
		g.head = head
	}
	s.desc = hrdMust(g.description())
}

// atrBlock is the text under the one heading "### <name>", up to the next heading of its
// level or above.
func atrBlock(desc, name string) (string, error) {
	var out []string
	found, in, fence := 0, false, false
	for _, l := range strings.Split(desc, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		}
		if !fence && regexp.MustCompile(`^#{1,3} `).MatchString(l) {
			if in = strings.TrimSpace(l) == "### "+name; in {
				found++
				continue
			}
		}
		if in {
			out = append(out, l)
		}
	}
	if found != 1 {
		return "", fmt.Errorf("the description has %d blocks %q, want one", found, name)
	}
	return strings.Join(out, "\n"), nil
}

var atrFinal = regexp.MustCompile("(?m)^Final evidence commit E [^\n`]*: `([0-9a-f]{40})`")

func atrE(desc string) (string, error) {
	lanes, err := atrBlock(desc, "Lanes")
	if err != nil {
		return "", err
	}
	m := atrFinal.FindAllStringSubmatch(lanes, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("the Lanes block names %d final evidence commits, want one", len(m))
	}
	return m[0][1], nil
}

func (s *atrState) readE() {
	s.e = hrdMust(atrE(s.desc))
	s.fetched(s.repo(), s.e, fmt.Sprintf("refs/pull/%d/head", atrPR))
	s.tb.Logf("E is %s", s.e)
}

func atrBases(out string) []string {
	var names []string
	for _, f := range mcrLines(out) {
		names = append(names, path.Base(f))
	}
	return names
}

func (s *atrState) readLanes(since string) {
	g := s.repo()
	s.files = atrBases(hrdMust(g.git("ls-tree", "-r", "--name-only", g.head, "--", iwcRuns)))
	s.changed = atrBases(hrdMust(g.git("diff", "--name-only", since, g.head, "--", iwcRuns)))
}

func (s *atrState) lane(name string) string {
	return hrdMust(s.repo().git("show", s.repo().head+":"+iwcRuns+name))
}

var atrWord = regexp.MustCompile(`'([^']*)'|\S+`)

// atrArgs splits a command line whose quoted words are in single quotes.
func atrArgs(line string) []string {
	var args []string
	for _, m := range atrWord.FindAllString(line, -1) {
		args = append(args, strings.Trim(m, "'"))
	}
	return args
}

func (s *atrState) answers(old string, tab *godog.Table) {
	if s.e == old {
		s.tb.Fatalf("E is %s", old)
	}
	g := s.repo()
	for _, row := range tab.Rows[1:] {
		args := atrArgs(strings.NewReplacer("<E>", s.e, "<PR head>", g.head).Replace(row.Cells[0].Value))
		r := hrdMust(g.run(g.root, nil, args[0], args[1:]...))
		if got := fmt.Sprintf("%d %d", r.code, len(mcrLines(r.out))); got != row.Cells[1].Value+" "+row.Cells[2].Value {
			s.tb.Errorf("%s: exit and lines %s, want %s %s:\n%s", r.line, got, row.Cells[1].Value, row.Cells[2].Value, r.out)
		}
	}
}

// atrStaysEnded: files has exactly these win- and alone- files named after the commit and
// no wsl- record of it, and changed has none.
func atrStaysEnded(files, changed []string, commit string, want []string) error {
	var got []string
	for _, f := range files {
		if strings.HasPrefix(f, "wsl-"+commit+"-") {
			return fmt.Errorf("the PR head has the WSL record %s", f)
		}
		if strings.HasPrefix(f, "win-"+commit+"-") || strings.HasPrefix(f, "alone-") && strings.Contains(f, "-"+commit+"-") {
			got = append(got, f)
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		return fmt.Errorf("the files named after %s are %v, want %v", commit, got, want)
	}
	for _, f := range changed {
		if strings.Contains(f, "-"+commit+"-") {
			return fmt.Errorf("%s changed after %s ended", f, commit)
		}
	}
	return nil
}

// ---- the lane records of E ----

type atrRecord struct {
	name, commit, tree string
	started, ended     time.Time
}

// atrRecordOf reads a sealed evidence record's own lines, not its output's.
func atrRecordOf(name, raw string) (atrRecord, error) {
	r := atrRecord{name: name}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if err := bwjSealed(raw); err != nil {
		return r, fmt.Errorf("%s: %w", name, err)
	}
	head, rest, ok := strings.Cut(raw, "\n--- output ---\n")
	at := strings.LastIndex(rest, "\n--- end of output ---\n")
	if !ok || at < 0 {
		return r, fmt.Errorf("%s is no complete record", name)
	}
	var err error
	for _, l := range strings.Split(head+rest[at:], "\n") {
		k, v, _ := strings.Cut(l, ": ")
		switch k {
		case "commit":
			r.commit = v
		case "tree":
			r.tree = v
		case "started":
			r.started, err = time.Parse(time.RFC3339, v)
		case "ended":
			r.ended, err = time.Parse(time.RFC3339, v)
		}
		if err != nil {
			return r, fmt.Errorf("%s: %w", name, err)
		}
	}
	if r.started.IsZero() || r.ended.Before(r.started) {
		return r, fmt.Errorf("%s started at %s and ended at %s", name, r.started, r.ended)
	}
	return r, nil
}

type atrAttempt struct {
	lane, mark, record string
	n                  int
}

var (
	atrAttemptLine = regexp.MustCompile(`^- (Windows|WSL), attempt (\d+) of 3: `)
	atrMark        = regexp.MustCompile("mark `([^`]+)`")
	atrRecordName  = regexp.MustCompile(`(?:^|[^\w-])((?:win|wsl)-([0-9a-f]{7})-\d{8}T\d{4}Z\.txt)`)
)

// atrAttempts are the attempts of the Lanes block whose own record is of commit7.
func atrAttempts(desc, commit7 string) ([]atrAttempt, error) {
	lanes, err := atrBlock(desc, "Lanes")
	if err != nil {
		return nil, err
	}
	var out []atrAttempt
	for _, l := range strings.Split(lanes, "\n") {
		m := atrAttemptLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		a := atrAttempt{lane: map[string]string{"Windows": "win", "WSL": "wsl"}[m[1]], n: hrdMust(strconv.Atoi(m[2]))}
		for _, f := range atrRecordName.FindAllStringSubmatch(l, -1) {
			if strings.HasPrefix(f[1], a.lane+"-") && f[2] == commit7 {
				a.record = f[1]
				break
			}
		}
		if a.record == "" {
			continue
		}
		if k := atrMark.FindStringSubmatch(l); k != nil {
			a.mark = k[1]
		}
		out = append(out, a)
	}
	return out, nil
}

// atrQualifying is E's one qualifying record of each lane.
func atrQualifying(as []atrAttempt, e string, read func(string) (atrRecord, error)) (win, wsl atrRecord, err error) {
	got := map[string]atrRecord{}
	for _, a := range as {
		if a.mark != "qualifying" {
			continue
		}
		if _, twice := got[a.lane]; twice {
			return win, wsl, fmt.Errorf("E has two qualifying %s records", a.lane)
		}
		r, err := read(a.record)
		if err != nil {
			return win, wsl, err
		}
		if r.commit != e || r.tree != "clean" && !strings.HasPrefix(r.tree, "clean ") {
			return win, wsl, fmt.Errorf("%s ran on %q, tree %q, want %s, clean", r.name, r.commit, r.tree, e)
		}
		got[a.lane] = r
	}
	win, wsl = got["win"], got["wsl"]
	if len(got) != 2 {
		return win, wsl, fmt.Errorf("E's qualifying records are %v, want one per lane", got)
	}
	if !wsl.started.After(win.ended) {
		return win, wsl, fmt.Errorf("%s started at %s, before %s ended at %s", wsl.name, wsl.started, win.name, win.ended)
	}
	return win, wsl, nil
}

func (s *atrState) qualifying() {
	as := hrdMust(atrAttempts(s.desc, s.e[:7]))
	var err error
	s.win, s.wsl, err = atrQualifying(as, s.e, func(f string) (atrRecord, error) { return atrRecordOf(f, s.lane(f)) })
	s.must(err)
	s.tb.Logf("%s, %s", s.win.name, s.wsl.name)
}

// atrShapes: the Lanes block quotes one log of the shapes test on e, which passed on a
// clean tree and ended before the time given.
func atrShapes(desc, e string, before time.Time) error {
	lanes, err := atrBlock(desc, "Lanes")
	if err != nil {
		return err
	}
	var logs [][]string
	for i, part := range strings.Split("\n"+lanes, "\n```") {
		if i%2 == 0 {
			continue
		}
		_, body, _ := strings.Cut(part, "\n") // after the fence's language
		ls := strings.Split(body, "\n")
		if slices.Contains(ls, "commit: "+e) && strings.Contains(body, "^TestS17InputsValueShapes$") {
			logs = append(logs, ls)
		}
	}
	if len(logs) != 1 {
		return fmt.Errorf("the Lanes block quotes %d shapes logs of %s, want one", len(logs), e)
	}
	log := logs[0]
	for _, want := range []string{"tree: clean", "exit: 0"} {
		if !slices.Contains(log, want) {
			return fmt.Errorf("the shapes log has no line %q", want)
		}
	}
	if atrCount(strings.Join(log, "\n"), "--- PASS: TestS17InputsValueShapes ") != 1 {
		return errors.New("the shapes log has no PASS line of its test")
	}
	i := slices.IndexFunc(log, func(l string) bool { return strings.HasPrefix(l, "ended: ") })
	if i < 0 {
		return errors.New("the shapes log has no ended: line")
	}
	ended, err := time.Parse(time.RFC3339, strings.TrimPrefix(log[i], "ended: "))
	if err == nil && !ended.Before(before) {
		err = fmt.Errorf("the shapes log ended at %s, the Windows record started at %s", ended, before)
	}
	return err
}

var atrCounts = regexp.MustCompile(`(?m)^Counts on E, from zero \(P-236 \(6\)\): Windows (\d) of 3 attempts\b.*?, WSL with its rehearsal (\d) of 3\b.*?, held refusals (\d) of 6\b`)

// atrCountsOK: the count line gives the attempts the block lists, numbered from 1, which
// are E's records at the PR head, and the held refusals the refusal block counts.
func atrCountsOK(desc, e string, files []string, held int) error {
	lanes, err := atrBlock(desc, "Lanes")
	if err != nil {
		return err
	}
	m := atrCounts.FindAllStringSubmatch(lanes, -1)
	if len(m) != 1 {
		return fmt.Errorf("the Lanes block has %d count lines for E, want one", len(m))
	}
	as, err := atrAttempts(desc, e[:7])
	if err != nil {
		return err
	}
	for i, lane := range []string{"win", "wsl"} {
		var listed, filed []string
		for _, a := range as {
			if a.lane == lane {
				listed = append(listed, a.record)
				if a.n != len(listed) {
					return fmt.Errorf("the %s attempt %s is number %d, want %d", lane, a.record, a.n, len(listed))
				}
			}
		}
		for _, f := range files {
			if k := atrRecordName.FindStringSubmatch(f); k != nil && k[1] == f && strings.HasPrefix(f, lane+"-"+e[:7]+"-") {
				filed = append(filed, f)
			}
		}
		if got := m[0][i+1]; got != fmt.Sprint(len(listed)) || !slices.Equal(slices.Sorted(slices.Values(listed)), slices.Sorted(slices.Values(filed))) {
			return fmt.Errorf("E counts %s %s attempts; the block lists %v and the PR head has %v", got, lane, listed, filed)
		}
	}
	if got := m[0][3]; got != fmt.Sprint(held) {
		return fmt.Errorf("the Lanes block counts %s held refusals on E, the refusal block %d", got, held)
	}
	return nil
}

func (s *atrState) counts() {
	s.locks = hrdMust(atrLocksOf(s.desc, s.e))
	s.must(atrCountsOK(s.desc, s.e, s.files, s.locks.held))
}

// atrSuperseded is what "Other failures seen" says of a superseded record.
func atrSuperseded(desc, record string) (string, error) {
	seen, err := atrBlock(desc, "Other failures seen (P-194)")
	if err != nil {
		return "", err
	}
	parts := regexp.MustCompile("(?m)^(?:Superseded record|Record of E)").Split(seen, -1)
	for _, p := range parts {
		if strings.HasPrefix(p, " `"+record+"`") {
			return p, nil
		}
	}
	return "", fmt.Errorf("no superseded record %s in the block of other failures", record)
}

func atrNotQualifying(desc, record, mark string) error {
	as, err := atrAttempts(desc, strings.Split(record, "-")[1])
	if err != nil {
		return err
	}
	if len(as) != 1 || as[0].record != record || as[0].mark != mark && !strings.HasPrefix(as[0].mark, mark+" (") {
		return fmt.Errorf("the Lanes block gives %+v, want the one record %s, %s", as, record, mark)
	}
	p, err := atrSuperseded(desc, record)
	if err != nil {
		return err
	}
	line, _, _ := strings.Cut(p, "\n")
	if m := atrMark.FindStringSubmatch(line); m == nil || m[1] != mark && !strings.HasPrefix(m[1], mark+" (") {
		return fmt.Errorf("the block of other failures gives %s in %q, want %s", record, line, mark)
	}
	return nil
}

var atrAlone = regexp.MustCompile(`(?i)\b(one|two|three) FAIL\b.*?\b(one|two|three) PASS\b`)

// atrAloneRun: the superseded record's entry of the test gives its disposition, its early
// read and the results that the alone file of the same stamp holds.
func atrAloneRun(desc, record, test, disposition, read, alone string, fails, passes int) error {
	p, err := atrSuperseded(desc, record)
	if err != nil {
		return err
	}
	var entries []string
	for _, e := range atrBullets(p) {
		if first, _, _ := strings.Cut(e, "\n"); strings.Contains(first, "`"+test+"`") {
			entries = append(entries, e)
		}
	}
	if len(entries) != 1 {
		return fmt.Errorf("%s has %d entries of %s, want one", record, len(entries), test)
	}
	for _, want := range []string{"`" + disposition + "`", "`" + read + "`", "alone-" + record} {
		if !strings.Contains(entries[0], want) {
			return fmt.Errorf("the entry of %s has no %s:\n%s", test, want, entries[0])
		}
	}
	n := map[string]int{"one": 1, "two": 2, "three": 3}
	if m := atrAlone.FindStringSubmatch(entries[0]); m == nil || n[strings.ToLower(m[1])] != fails || n[strings.ToLower(m[2])] != passes {
		return fmt.Errorf("the entry of %s does not give %d FAIL and %d PASS:\n%s", test, fails, passes, entries[0])
	}
	alone = strings.ReplaceAll(alone, "\r\n", "\n")
	if f, p := atrCount(alone, "--- FAIL: "+test+" "), atrCount(alone, "--- PASS: "+test+" "); f != fails || p != passes {
		return fmt.Errorf("alone-%s holds %d failures and %d passes, want %d and %d", record, f, p, fails, passes)
	}
	return nil
}

func atrHeading(desc, want string) error {
	if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(want) + `(?:\D|$)`).MatchString(desc) {
		return fmt.Errorf("the description has no heading %q", want)
	}
	return nil
}

// ---- the refusals of the lane lock (P-240) ----

type atrLog struct {
	name, kind, lane string
	at               time.Time
	retry, busy      bool
}

const atrStamp = "20060102T1504Z"

var atrLogName = regexp.MustCompile(`^(lockbusy|lockturn|lanerun)-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-r1)?(-busy)?(-inner)?\.txt$`)

func atrLogOf(name string) (atrLog, error) {
	m := atrLogName.FindStringSubmatch(name)
	if m == nil || m[6] != "" && m[1] != "lockturn" || m[7] != "" && m[1] != "lanerun" {
		return atrLog{}, fmt.Errorf("%q is no name of a refusal or launch file", name)
	}
	at, err := time.Parse(atrStamp, m[4])
	return atrLog{name: name, kind: m[1], lane: m[2], at: at, retry: m[5] != "", busy: m[6] != ""}, err
}

// atrOrder orders logs by their minute, a retry after the file it retries.
func atrOrder(a, b atrLog) int {
	if c := a.at.Compare(b.at); c != 0 {
		return c
	}
	return map[bool]int{true: 1}[a.retry] - map[bool]int{true: 1}[b.retry]
}

// atrFiles are commit7's refusal files and launch files, in order.
func atrFiles(files []string, commit7 string) (refusals, launches []atrLog, err error) {
	of := regexp.MustCompile(`^(lockbusy|lockturn|lanerun)-(win|wsl)-` + commit7 + `-`)
	for _, f := range files {
		if !of.MatchString(f) {
			continue
		}
		l, err := atrLogOf(f)
		if err != nil {
			return nil, nil, err
		}
		if l.kind == "lanerun" {
			launches = append(launches, l)
		} else {
			refusals = append(refusals, l)
		}
	}
	slices.SortStableFunc(refusals, atrOrder)
	slices.SortStableFunc(launches, atrOrder)
	return refusals, launches, nil
}

// atrBullets are the top-level list entries of text, each with its indented lines.
func atrBullets(text string) []string {
	var out []string
	open := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "- "):
			out, open = append(out, l), true
		case open && strings.HasPrefix(l, " "):
			out[len(out)-1] += "\n" + l
		default:
			open = false
		}
	}
	return out
}

type atrEntry struct {
	log, disposition, text string
	same                   bool // in the iteration of the entry before it
}

func (e atrEntry) noHolder() bool { return strings.HasPrefix(e.disposition, "no holder (P-64 (3))") }

func (e atrEntry) counted() bool {
	return slices.Contains([]string{"held", "undeclared turn refusal (P-90 (C2) (ii))", "queue busy (P-90 (C1) (c))"}, e.disposition)
}

type atrLocks struct {
	block      string
	held       int
	iterations []string
	from, to   time.Time
	entries    []atrEntry
	waits      []string // the lines of iterations that made no try
}

var (
	atrOnE  = regexp.MustCompile("^On E `([0-9a-f]{7,40})`: (\\d+) held refusals? of 6(?: \\(iterations? ([^)]*)\\))?")
	atrSpan = regexp.MustCompile(`in a span from (\d{4}-\d\d-\d\d)(T\d\d:\d\dZ)(?: to (?:(\d{4}-\d\d-\d\d)T)?(\d\d:\d\dZ))?`)
	atrLead = regexp.MustCompile("^- `(?:[^`]*/)?([^`/]+)`")
	atrDisp = regexp.MustCompile("Disposition: `([^`]+)`(, in the same iteration)?")
	atrWait = regexp.MustCompile(`^\s*(?:- )?(?:held without a try|no try) \(P-240\)`)
)

// atrLocksOf reads the refusal block: its line on E, the entries of E's logs (those in E's
// part, and any elsewhere whose log is named after E) and the lines without a try.
func atrLocksOf(desc, e string) (atrLocks, error) {
	block, err := atrBlock(desc, "Lock refusals (P-64)")
	if err != nil {
		return atrLocks{}, err
	}
	k := atrLocks{block: block}
	parts, onE := regexp.MustCompile(`(?m)^On (?:E|the superseded) `).Split(block, -1), 0
	heads := regexp.MustCompile(`(?m)^On (?:E|the superseded) `).FindAllString(block, -1)
	for i, p := range parts {
		mine := i > 0 && heads[i-1] == "On E "
		if mine {
			onE++
			line, _, _ := strings.Cut(heads[i-1]+p, "\n")
			if err := k.readLine(line, e); err != nil {
				return k, err
			}
		}
		for _, b := range atrBullets(p) {
			m := atrLead.FindStringSubmatch(b)
			if m == nil || !mine && !strings.Contains(m[1], "-"+e[:7]+"-") {
				continue
			}
			ds := atrDisp.FindAllStringSubmatch(b, -1)
			if len(ds) == 0 && strings.HasPrefix(m[1], "lanerun-") {
				continue // the build entry of a launch log (P-90 (C4))
			}
			if len(ds) != 1 {
				return k, fmt.Errorf("the entry of %s has %d dispositions, want one", m[1], len(ds))
			}
			en := atrEntry{log: m[1], disposition: ds[0][1], text: b, same: ds[0][2] != ""}
			if !en.counted() && !en.noHolder() && en.disposition != "not counted (P-64 (3))" {
				return k, fmt.Errorf("the entry of %s has the disposition %q", en.log, en.disposition)
			}
			k.entries = append(k.entries, en)
		}
	}
	if onE != 1 {
		return k, fmt.Errorf("the refusal block has %d lines on E, want one", onE)
	}
	for _, l := range strings.Split(block, "\n") {
		if atrWait.MatchString(l) {
			k.waits = append(k.waits, l)
		}
	}
	return k, nil
}

func (k *atrLocks) readLine(line, e string) error {
	m := atrOnE.FindStringSubmatch(line)
	if m == nil || !strings.HasPrefix(e, m[1]) {
		return fmt.Errorf("the line on E is %q", line)
	}
	k.held = hrdMust(strconv.Atoi(m[2]))
	k.iterations = regexp.MustCompile(`\d+`).FindAllString(m[3], -1)
	sp := atrSpan.FindStringSubmatch(line)
	if sp == nil {
		return nil // no counted refusal
	}
	day, end := sp[1], "T"+sp[4]
	if sp[3] != "" {
		day = sp[3] // an end without a day is on the first one's
	}
	if sp[4] == "" {
		end = sp[2]
	}
	const minute = "2006-01-02T15:04Z"
	var err1, err2 error
	k.from, err1 = time.Parse(minute, sp[1]+sp[2])
	k.to, err2 = time.Parse(minute, day+end)
	return errors.Join(err1, err2)
}

// atrRefusal is a refusal file with its entry.
type atrRefusal struct {
	atrLog
	atrEntry
}

// atrRefusals pairs E's refusal files with its entries, in the files' order: the same
// names, each once on both sides.
func atrRefusals(k atrLocks, files []atrLog) ([]atrRefusal, error) {
	at := map[string]atrEntry{}
	for _, e := range k.entries {
		if _, twice := at[e.log]; twice {
			return nil, fmt.Errorf("%s has two entries", e.log)
		}
		at[e.log] = e
	}
	var out []atrRefusal
	for _, f := range files {
		e, ok := at[f.name]
		if !ok {
			return nil, fmt.Errorf("the refusal file %s has no entry", f.name)
		}
		delete(at, f.name)
		out = append(out, atrRefusal{f, e})
	}
	for n := range at {
		return nil, fmt.Errorf("the entry of %s has no refusal file at the PR head", n)
	}
	return out, nil
}

// atrKinds: each disposition is one its kind of log can have, and a first refusal without a
// holder names the next file of its lane, its immediate retry.
func atrKinds(rs []atrRefusal, launches []atrLog) error {
	for _, r := range rs {
		ok := r.disposition == "held" || r.noHolder() || r.disposition == "not counted (P-64 (3))"
		switch {
		case r.busy:
			ok = strings.HasPrefix(r.disposition, "queue busy")
		case r.kind == "lockturn":
			ok = r.disposition == "held" || strings.HasPrefix(r.disposition, "undeclared turn refusal")
		}
		if !ok {
			return fmt.Errorf("%s has the disposition %q", r.name, r.disposition)
		}
		if !r.noHolder() || r.retry {
			continue
		}
		var next []atrLog
		for _, l := range launches {
			if l.lane == r.lane && l.at.Compare(r.at) >= 0 && !strings.HasSuffix(l.name, "-inner.txt") {
				next = append(next, l)
			}
		}
		for _, o := range rs {
			if o.lane == r.lane && atrOrder(o.atrLog, r.atrLog) > 0 {
				next = append(next, o.atrLog)
			}
		}
		slices.SortStableFunc(next, atrOrder)
		if len(next) == 0 || next[0].kind != "lanerun" && !next[0].retry || !strings.Contains(r.text, next[0].name) {
			return fmt.Errorf("the entry of %s names no immediate retry of it; the files after it are %v", r.name, next)
		}
	}
	return nil
}

// atrHeld: the count on E is that of the iterations whose entries read held.
func atrHeld(k atrLocks, rs []atrRefusal) error {
	n := 0
	for _, r := range rs {
		if r.disposition == "held" && !r.same {
			n++
		}
	}
	if k.held != n || len(k.iterations) != n || n > 6 {
		return fmt.Errorf("the line on E counts %d held refusals in iterations %v, its entries are held in %d; the bound is 6", k.held, k.iterations, n)
	}
	return nil
}

func atrCounted(rs []atrRefusal) []atrRefusal {
	return slices.DeleteFunc(slices.Clone(rs), func(r atrRefusal) bool { return !r.counted() })
}

func atrSpanOK(k atrLocks, rs []atrRefusal) error {
	var from, to time.Time
	if c := atrCounted(rs); len(c) > 0 {
		from, to = c[0].at, c[len(c)-1].at
	}
	if !k.from.Equal(from) || !k.to.Equal(to) {
		return fmt.Errorf("the span on E is %s to %s, its counted refusals run from %s to %s", k.from, k.to, from, to)
	}
	return nil
}

// atrBounded: no refusal file and no launch follows the first counted refusal that is the
// sixth held one or more than 1440 minutes after the first.
func atrBounded(rs []atrRefusal, launches []atrLog) error {
	held := 0
	var first time.Time
	for i, r := range rs {
		if !r.counted() {
			continue
		}
		if first.IsZero() {
			first = r.at
		}
		if r.disposition == "held" && !r.same {
			held++
		}
		if held < 6 && r.at.Sub(first) <= 1440*time.Minute {
			continue
		}
		if i+1 < len(rs) {
			return fmt.Errorf("%s follows %s, which reached the bound", rs[i+1].name, r.name)
		}
		for _, l := range launches {
			if !l.at.Before(r.at) {
				return fmt.Errorf("the launch %s follows %s, which reached the bound", l.name, r.name)
			}
		}
		return nil
	}
	return nil
}

const atrUTC = `\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z`

var (
	atrHold  = regexp.MustCompile(`^- held without a try \(P-240\): (` + atrUTC + `); (.+); holder (\d+), (\S[^,]*), created (` + atrUTC + `), --hold (\S+), hold end (` + atrUTC + `)$`)
	atrNoTry = regexp.MustCompile(`^- no try \(P-240\): (` + atrUTC + `); (.+?)(?:; holder \d+ (?:ended|not confirmed: (.+)))?$`)
	atrQueue = regexp.MustCompile(`^state (?:held|released|gen) [^;]+; turn (?:none|\S+ until ` + atrUTC + `); ticket \S+ (?:first ` + atrUTC + `, \d+ live before it|not live)$`)
	atrPast  = regexp.MustCompile(`^past its hold end (` + atrUTC + `)$`)
)

// atrWaitOK: a line of an iteration that made no try has the form of P-240 (3).
func atrWaitOK(l string) error {
	at := func(s string) time.Time { return hrdMust(time.Parse(time.RFC3339, s)) }
	bad := func(why string) error { return fmt.Errorf("%s: %s", why, l) }
	if strings.Contains(l, "lockbusy-") || strings.Contains(l, "lockturn-") {
		return bad("the line names a refusal log")
	}
	var queue string
	if m := atrHold.FindStringSubmatch(l); m != nil {
		look, created, end := at(m[1]), at(m[5]), at(m[7])
		if look.Before(created) || look.After(end.Add(2*time.Minute)) {
			return bad("the look is not between the holder's creation and 2 minutes after its hold end")
		}
		queue = m[2]
	} else if m := atrNoTry.FindStringSubmatch(l); m != nil {
		if p := atrPast.FindStringSubmatch(m[3]); p != nil && !at(m[1]).After(at(p[1]).Add(2*time.Minute)) {
			return bad("the look is not more than 2 minutes after the hold end")
		} else if p == nil && strings.HasPrefix(m[3], "past its hold end") {
			return bad("the hold end is no time")
		}
		queue = m[2]
	} else {
		return bad("the line does not have the form of P-240 (3)")
	}
	if e, ok := strings.CutPrefix(queue, "queue not read: "); ok {
		if strings.TrimSpace(e) == "" || regexp.MustCompile(`(?:^|; )(?:state|turn|ticket) `).MatchString(e) {
			return bad("a queue that was not read has an error and no state, turn or ticket")
		}
		return nil
	}
	if !atrQueue.MatchString(queue) {
		return bad("the queue is not one state, one turn and one ticket")
	}
	return nil
}

func atrWaitsOK(k atrLocks) error {
	for _, l := range k.waits {
		if err := atrWaitOK(l); err != nil {
			return err
		}
	}
	return nil
}

func atrSettled(block, by string) error {
	var ps []string
	for _, p := range strings.Split(block, "\n\n") {
		if strings.HasPrefix(p, "Iteration 33 ") {
			ps = append(ps, strings.TrimSpace(p))
		}
	}
	if len(ps) != 1 || !regexp.MustCompile(regexp.QuoteMeta(by)+` \(#\d+\)\.?$`).MatchString(ps[0]) {
		return fmt.Errorf("the block has %d paragraphs on iteration 33, want one that ends with %q and a pull request:\n%s", len(ps), by, strings.Join(ps, "\n"))
	}
	return nil
}

func (s *atrState) refusals() ([]atrRefusal, []atrLog) {
	files, launches, err := atrFiles(s.files, s.e[:7])
	s.must(err)
	return hrdMust(atrRefusals(s.locks, files)), launches
}

func (s *atrState) readRefusals() {
	s.files = atrBases(hrdMust(s.repo().git("ls-tree", "-r", "--name-only", s.repo().head, "--", iwcRuns)))
	s.locks = hrdMust(atrLocksOf(s.desc, s.e))
	s.tb.Logf("E has %d refusal entries and the block %d lines without a try", len(s.locks.entries), len(s.locks.waits))
}

// ---- godog ----

func InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review(ctx *godog.ScenarioContext) {
	s := &atrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if atrSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = atrState{wteState: wteState{tb: &mapcTB{TB: atrSuite.t}}}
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
	(&mcrTrace{}).register(ctx, atrSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}
	step2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.run(func() { f(a, b) }) })
	}
	table1 := func(expr string, f func(string, *godog.Table)) {
		ctx.Step(expr, func(a string, tab *godog.Table) error { return s.run(func() { f(a, tab) }) })
	}

	step("a dsh web host with the x.autoreview bundle turned on, a scripted model and a probe tool", s.boot)
	step1(`^a session switched to the permission preset "([^"]*)"$`, s.choose)
	step2(`^the model calls the probe tool and its review answers "([^"]*)" at risk "([^"]*)"$`, s.reviewed)
	step("the probe tool starts once, and its result reaches the model", s.started)
	step2(`^the log at that start ends with "([^"]*)" and then "([^"]*)"$`, s.startedAfter)
	step1(`^the decision allows that call at risk "([^"]*)", answers that request and records no failure$`, s.allowed)
	step("the model calls the probe tool and the review's request ends in a transport error", s.reviewBreaks)
	step1(`^the call's result is an error with the code "([^"]*)"$`, func(code string) {
		if !s.failed || !strings.Contains(s.text, code) {
			s.tb.Errorf("the result (error %v) is %s", s.failed, s.text)
		}
	})
	step1(`^the decision denies that call with the failure "([^"]*)" after one request, and gives no risk$`, s.denied)
	step("the probe tool never starts", func() {
		if n := len(s.probe.starts()); n != 0 {
			s.tb.Errorf("the probe started %d times", n)
		}
	})

	step1(`^a clean checkout of Stage 8.2's final evidence commit "([0-9a-f]{40})"$`, s.checkout)
	step1(`^outside it, a copy of its sandbox stage that sleeps (\d+) seconds directly before it proves its plan$`, s.slowStage)
	step1(`^the worktree recovery test as it was at "([0-9a-f]{40})"$`, s.oldTest)
	step("overlay A, which replaces the stage by the copy, and overlay B, which also restores the old test, both with absolute long paths", s.overlays)
	step(atrKill+" runs once with overlay A and once with overlay B", s.recoveryRuns)
	step("the run with overlay A exits 0 with one PASS line of that test and no SKIP", func() { s.must(atrPassed(s.runA)) })
	step1(`^the run with overlay B exits 1 with "([^"]*)"$`, func(why string) { s.must(atrFailed(s.runB, why)) })

	step("this stage's pull request #942, read with gh, with origin/main and the PR head fetched", s.readPR)
	step(`E, the final evidence commit that its "Lanes" block names`, s.readE)
	step1(`^the lane files at the PR head and those changed since "([0-9a-f]+)" are read from git$`, s.readLanes)
	table1(`^E is not "([0-9a-f]{40})", and git answers for E as P-236 \(5\) states:$`, s.answers)
	table1(`^the only win- and alone- files named after "([0-9a-f]{7})" are these, no wsl- file is, and none was added since:$`, func(commit string, tab *godog.Table) {
		var want []string
		for _, r := range tab.Rows {
			want = append(want, r.Cells[0].Value)
		}
		s.must(atrStaysEnded(s.files, s.changed, commit, want))
	})
	step("E has a qualifying Windows record and a qualifying WSL record, and the WSL one starts after the Windows one ended", s.qualifying)
	step(`the "Lanes" block quotes E's shapes log, with a clean tree and exit 0, which ended before the Windows record started`, func() { s.must(atrShapes(s.desc, s.e, s.win.started)) })
	step("the blocks count E's attempts and held refusals from zero", s.counts)
	step2(`^they give the record "([^"]*)" as "([^"]*)"$`, func(record, mark string) { s.must(atrNotQualifying(s.desc, record, mark)) })
	ctx.Step(`^they give "([^"]*)" as "([^"]*)" with (\d+) failures? and (\d+) passes, and its early read as "([^"]*)"$`, func(test, disposition string, fails, passes int, read string) error {
		return s.run(func() {
			i := slices.IndexFunc(s.files, func(f string) bool { return strings.HasPrefix(f, "win-"+atrOld+"-") })
			s.must(atrAloneRun(s.desc, s.files[i], test, disposition, read, s.lane("alone-"+s.files[i]), fails, passes))
		})
	})
	step1(`^the description has the heading "([^"]*)"$`, func(want string) { s.must(atrHeading(s.desc, want)) })

	step(`E's refusal files and launch files at the PR head, and E's entries in the "Lock refusals (P-64)" block, are read`, s.readRefusals)
	step("E's refusal entries and its refusal files are the same logs, each exactly once on both sides", func() { s.refusals() })
	step("each entry's disposition fits the kind of its log, and a first refusal with no holder names its immediate retry's file", func() { s.must(atrKinds(s.refusals())) })
	step("the held refusals counted for E are the iterations whose entries read held, and are at most 6", func() { rs, _ := s.refusals(); s.must(atrHeld(s.locks, rs)) })
	step("E's span runs from its first counted refusal to its latest one", func() { rs, _ := s.refusals(); s.must(atrSpanOK(s.locks, rs)) })
	step("nothing was tried on E after a refusal that reached the bound of 6 held refusals or of 1440 minutes", func() { s.must(atrBounded(s.refusals())) })
	step("every hold without a try and every iteration without a try is recorded as P-240 (3) writes it, names no refusal log and is in no count", func() { s.must(atrWaitsOK(s.locks)) })
	step1(`^the paragraph on iteration 33 ends with "([^"]*)" and a pull request number$`, func(by string) { s.must(atrSettled(s.locks.block, by)) })
}

func TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review(t *testing.T) {
	kw, err := mcrKeywords(atrFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	atrSuite.t, atrSuite.kw, atrSuite.repo = t, kw, nil
	t.Cleanup(func() { atrSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review",
		ScenarioInitializer: InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{atrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the automatic tool call review scenarios failed")
	}
}

// ---- what the judges must take and refuse ----

const (
	atrSampleE = "89b24976e54094c133973ba8eecbde643508c17f"
	atrHoldRow = "- held without a try (P-240): 2026-12-26T12:56:49.905Z; state held 193 fe0d75e win 130100; turn none; ticket 89b2497-win first 2026-12-26T01:09:08.822Z, 0 live before it; holder 130100, E:\\lanes\\a.txt, created 2026-12-26T12:09:02Z, --hold 240m, hold end 2026-12-26T16:09:02Z"
)

// atrSample is a description with the blocks the last two rows read.
func atrSample() string {
	return strings.ReplaceAll(`### Lanes

Final evidence commit E (P-236 (5), (5a)): '`+atrSampleE+`', the repair.

Counts on E, from zero (P-236 (6)): Windows 1 of 3 attempts (complete), WSL with its rehearsal 1 of 3 (complete), held refusals 1 of 6.

- Windows, attempt 1 of 3: complete, mark 'qualifying' (P-194 (1)): 'win-89b2497-20261226T1443Z.txt'.
- WSL, attempt 1 of 3: complete, mark 'qualifying' (P-194 (1)): 'wsl-89b2497-20261227T1417Z.txt', filed with 'win-89b2497-20261226T1443Z.txt'.

'''
commit: `+atrSampleE+`
tree: clean
run: go test -run '^TestS17InputsValueShapes$' .
--- PASS: TestS17InputsValueShapes (1.79s)
exit: 0
ended: 2026-12-26T01:00:10Z
'''

- Windows, attempt 1 of 3: complete, mark 'not qualifying (P-194 (4))'. Record 'win-4e5638d-20261225T1807Z.txt'.

### Settled plan gap (iteration 22): settled by P-236 (#966)

### Other failures seen (P-194)

Superseded record 'win-4e5638d-20261225T1807Z.txt', mark 'not qualifying (P-194 (4))'.

- 'test', '`+atrKill+`': 'not set aside: failed alone (P-194 (6))'
  - alone, 'runs/alone-win-4e5638d-20261225T1807Z.txt': one FAIL (101.14s), then two PASS (48.93s and 104.47s)
  - The early read is 'accepted by P-236 (3)'.

### Lock refusals (P-64)

On E '89b24976': 1 held refusal of 6 (iteration 26), 1 undeclared turn refusal (iteration 29), in a span from 2026-12-26T01:09Z to 06:31Z.

- 'runs/lockbusy-win-89b2497-20261226T0109Z.txt': exit 121. Disposition: 'held'. Holder: pid 1.
- 'runs/lockturn-win-89b2497-20261226T0631Z.txt': exit 124. Disposition: 'undeclared turn refusal (P-90 (C2) (ii))'.

Iteration 33 made no try on E. Settled by P-240 (#969).

`+atrHoldRow+`

On the superseded '4e5638d7', final: 1 held refusal of 6, in a span from 2026-12-25T17:08Z.

- 'runs/lockbusy-win-4e5638d-20261225T1708Z.txt': exit 121. Disposition: 'held'.
`, "'", "`")
}

var atrSampleFiles = []string{"lockbusy-win-89b2497-20261226T0109Z.txt", "lockturn-win-89b2497-20261226T0631Z.txt",
	"lanerun-win-89b2497-20261226T1443Z.txt", "lockbusy-win-4e5638d-20261225T1708Z.txt", "win-4e5638d-20261225T1807Z.txt", "alone-win-4e5638d-20261225T1807Z.txt",
	"win-89b2497-20261226T1443Z.txt", "wsl-89b2497-20261227T1417Z.txt", "wsl-89b2497-20261227T1417Z-rehearse.txt", "alone-wsl-89b2497-20261227T1417Z.txt"}

type atrCase struct {
	name, old, new string   // the sample with old replaced by new; "|" separates several
	files          []string // more files; "!" takes one of the sample's away
	want           string   // "": taken; otherwise a part of the refusal
}

func atrCheck(t *testing.T, judge func(desc string, files []string) error, cases []atrCase) {
	for _, c := range append([]atrCase{{name: "the sample"}}, cases...) {
		t.Run(c.name, func(t *testing.T) {
			desc := atrSample()
			olds, news := strings.Split(c.old, "|"), strings.Split(c.new, "|")
			for i, old := range olds {
				old, repl := strings.ReplaceAll(old, "'", "`"), strings.ReplaceAll(news[i], "'", "`")
				if !strings.Contains(desc, old) {
					t.Fatalf("the sample has no %q", old)
				}
				if old != "" {
					desc = strings.ReplaceAll(desc, old, repl)
				}
			}
			files := slices.DeleteFunc(append(slices.Clone(atrSampleFiles), c.files...), func(f string) bool {
				return f[0] == '!' || slices.Contains(c.files, "!"+f)
			})
			err := judge(desc, files)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestAtrRefusalJudges(t *testing.T) {
	const entry = "- 'runs/lockturn-win-89b2497-20261226T0631Z.txt'"
	add := func(name, disposition string) string {
		return "- 'runs/" + name + "': exit 121. Disposition: '" + disposition + "'.\n"
	}
	// more puts n held refusals before the turn refusal, an hour apart from 02:00 on.
	more := func(n int) (entries string, files []string) {
		for i := range n {
			f := fmt.Sprintf("lockbusy-wsl-89b2497-20261226T%02d00Z.txt", i+2)
			entries, files = entries+add(f, "held"), append(files, f)
		}
		return entries, files
	}
	four, fourFiles := more(4)
	const line, turn = "1 held refusal of 6 (iteration 26)", "lockturn-win-89b2497-20261226T0631Z"
	atrCheck(t, func(desc string, files []string) error {
		k, err := atrLocksOf(desc, atrSampleE)
		if err != nil {
			return err
		}
		ref, launches, err := atrFiles(files, atrSampleE[:7])
		if err != nil {
			return err
		}
		rs, err := atrRefusals(k, ref)
		if err != nil {
			return err
		}
		return errors.Join(atrKinds(rs, launches), atrHeld(k, rs), atrSpanOK(k, rs), atrBounded(rs, launches), atrWaitsOK(k), atrSettled(k.block, "Settled by P-240"))
	}, []atrCase{
		{"a build entry is no refusal entry", entry, "- 'lanerun-win-89b2497-20261226T1443Z.txt': build 'abc'.\n" + entry, nil, ""},
		{"a refusal file without an entry", "", "", []string{"lockbusy-wsl-89b2497-20261226T0200Z.txt"}, "has no entry"},
		{"a refusal file with an odd name", "", "", []string{"lockbusy-wsl-89b2497-late.txt"}, "is no name"},
		{"an entry without a file", entry, add("lockbusy-win-89b2497-20261226T0200Z.txt", "held") + entry, nil, "has no refusal file"},
		{"an entry twice", entry, add("lockbusy-win-89b2497-20261226T0109Z.txt", "held") + entry, nil, "has two entries"},
		{"an entry of E in another part", "On the superseded '4e5638d7', final: 1 held refusal of 6, in a span from 2026-12-25T17:08Z.\n\n", "On the superseded '4e5638d7', final.\n\n" + add("lockbusy-win-89b2497-20261226T0109Z.txt", "held"), nil, "has two entries"},
		{"no disposition", "Disposition: 'held'. Holder", "Holder", nil, "0 dispositions"},
		{"an unknown disposition", "'undeclared turn refusal (P-90 (C2) (ii))'", "'lost'", nil, "has the disposition"},
		{"a turn refusal without a holder", "'undeclared turn refusal (P-90 (C2) (ii))'", "'no holder (P-64 (3))'", nil, "has the disposition"},
		{"a turn refusal that is held", "'undeclared turn refusal (P-90 (C2) (ii))'", "'held', in the same iteration", nil, ""},
		{"a busy queue", turn, turn + "-busy", nil, "has no entry"},
		{"no retry named", entry, "- 'runs/lockbusy-win-89b2497-20261226T0200Z.txt': exit 121. Disposition: 'no holder (P-64 (3))'.\n" + entry, []string{"lockbusy-win-89b2497-20261226T0200Z.txt"}, "names no immediate retry"},
		{"a retry that took the lock", entry, "- 'runs/lockbusy-win-89b2497-20261226T0200Z.txt': exit 121. Disposition: 'no holder (P-64 (3))'. Its retry is 'lanerun-win-89b2497-20261226T0201Z.txt'.\n" + entry,
			[]string{"lockbusy-win-89b2497-20261226T0200Z.txt", "lanerun-win-89b2497-20261226T0201Z.txt"}, ""},
		{"a retry in the same minute", entry, "- 'runs/lockbusy-win-89b2497-20261226T0200Z.txt': exit 121. Disposition: 'no holder (P-64 (3))'. Its retry is 'lockturn-win-89b2497-20261226T0200Z-r1-busy.txt'.\n" + add("lockturn-win-89b2497-20261226T0200Z-r1-busy.txt", "queue busy (P-90 (C1) (c))") + entry,
			[]string{"lockturn-win-89b2497-20261226T0200Z-r1-busy.txt", "lockbusy-win-89b2497-20261226T0200Z.txt"}, ""},
		{"a held count that is too low", line, "0 held refusals of 6", nil, "counts 0 held"},
		{"a held iteration left out", line, "2 held refusals of 6 (iterations 26 and 27)", nil, "counts 2 held"},
		{"a span that ends early", "to 06:31Z", "to 05:31Z", nil, "the span on E"},
		{"a span with no end", " to 06:31Z", "", nil, "the span on E"},
		{"a span that starts late", "from 2026-12-26T01:09Z", "from 2026-12-26T01:10Z", nil, "the span on E"},
		{"five held refusals", line + "|" + entry, "5 held refusals of 6 (iterations 26, 27, 28, 29 and 30)|" + four + entry, fourFiles, ""},
		{"a try after the sixth held refusal", line + "|" + entry, "6 held refusals of 6 (iterations 26, 27, 28, 29, 30 and 31)|" + four + add("lockbusy-win-89b2497-20261226T0600Z.txt", "held") + entry,
			append([]string{"lockbusy-win-89b2497-20261226T0600Z.txt"}, fourFiles...), "follows lockbusy-win-89b2497-20261226T0600Z.txt"},
		{"a launch after the span of 1440 minutes", "20261226T0631Z|06:31Z", "20261227T0110Z|2026-12-27T01:10Z", []string{"!" + turn + ".txt", "lockturn-win-89b2497-20261227T0110Z.txt", "lanerun-wsl-89b2497-20261227T0110Z.txt"}, "the launch lanerun-wsl"},
		{"a refusal 1440 minutes after the first", "20261226T0631Z|06:31Z", "20261227T0109Z|2026-12-27T01:09Z", []string{"!" + turn + ".txt", "lockturn-win-89b2497-20261227T0109Z.txt", "lanerun-wsl-89b2497-20261227T0110Z.txt"}, ""},
		{"iteration 33 not settled", "Settled by P-240 (#969).", "Settled by P-240.", nil, "iteration 33"},
	})
}

func TestAtrWaitJudge(t *testing.T) {
	const past = "- no try (P-240): 2026-12-26T16:12:00Z; state held 193 fe0d75e win 130100; turn none; ticket 89b2497-win not live; holder 130100 not confirmed: past its hold end 2026-12-26T16:09:02Z"
	for _, c := range []struct{ name, line, want string }{
		{"a hold", atrHoldRow, ""},
		{"a hold in the cleanup's 2 minutes", strings.Replace(atrHoldRow, "T12:56:49.905Z", "T16:11:02Z", 1), ""},
		{"a hold after them", strings.Replace(atrHoldRow, "T12:56:49.905Z", "T16:11:02.001Z", 1), "not between"},
		{"a hold before its holder", strings.Replace(atrHoldRow, "T12:56:49.905Z", "T12:09:01Z", 1), "not between"},
		{"a hold with no holder", strings.Split(atrHoldRow, "; holder")[0], "form of P-240"},
		{"a hold that names a log", atrHoldRow + " lockbusy-win-89b2497-20261226T1256Z.txt", "names a refusal log"},
		{"a hold with two turns", strings.Replace(atrHoldRow, "turn none", "turn none; turn none", 1), "one state"},
		{"a hold with no ticket", strings.Replace(atrHoldRow, "; ticket 89b2497-win first 2026-12-26T01:09:08.822Z, 0 live before it", "", 1), "one state"},
		{"a hold beside an unread queue", regexp.MustCompile(`state .*? before it`).ReplaceAllString(atrHoldRow, "queue not read: queue busy"), ""},
		{"an unread queue with a turn", regexp.MustCompile(`state .*?; turn`).ReplaceAllString(atrHoldRow, "queue not read: queue busy; turn"), "was not read"},
		{"no try in another's turn", "- no try (P-240): 2026-12-26T12:12:00Z; state released 192 2026-12-26T12:06:38Z; turn fe0d75e-win until 2026-12-26T12:11:38Z; ticket 89b2497-win first 2026-12-26T01:09:08.822Z, 1 live before it", ""},
		{"no try, the holder ended", "- no try (P-240): 2026-12-26T12:12:00Z; queue not read: queue busy; holder 130100 ended", ""},
		{"no try, past the hold end", past, ""},
		{"no try, within the 2 minutes", strings.Replace(past, "T16:12:00Z", "T16:11:00Z", 1), "not more than 2 minutes"},
		{"no try, the end is no time", strings.Replace(past, "2026-12-26T16:09:02Z", "16:09", 1), "is no time"},
	} {
		if err := atrWaitOK(c.line); c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	if k, err := atrLocksOf(strings.Replace(atrSample(), "- held without a try (P-240): ", "- held without a try (P-240) ", 1), atrSampleE); err != nil || atrWaitsOK(k) == nil {
		t.Errorf("a hold line without its colon is not judged: %v", err)
	}
}

func TestAtrLaneJudges(t *testing.T) {
	const old, alone = "win-4e5638d-20261225T1807Z.txt", "--- FAIL: " + atrKill + " (1s)\n--- PASS: " + atrKill + " (1s)\n--- PASS: " + atrKill + " (1s)\n"
	win := atrRecord{commit: atrSampleE, tree: "clean (git status --porcelain is empty)", started: time.Date(2026, 12, 26, 14, 43, 0, 0, time.UTC), ended: time.Date(2026, 12, 26, 17, 24, 0, 0, time.UTC)}
	wsl := win
	wsl.started, wsl.ended = win.ended.Add(time.Hour), win.ended.Add(2*time.Hour)
	judge := func(desc string, files []string) error {
		e, err := atrE(desc)
		if err != nil {
			return err
		}
		as, err := atrAttempts(desc, e[:7])
		if err != nil {
			return err
		}
		_, _, err = atrQualifying(as, e, func(f string) (atrRecord, error) {
			if strings.HasPrefix(f, "wsl-") {
				return wsl, nil
			}
			return win, nil
		})
		return errors.Join(err, atrShapes(desc, e, win.started), atrCountsOK(desc, e, files, 1), atrNotQualifying(desc, old, "not qualifying"),
			atrAloneRun(desc, old, atrKill, "not set aside: failed alone (P-194 (6))", "accepted by P-236 (3)", alone, 1, 2),
			atrHeading(desc, "### Settled plan gap (iteration 22): settled by P-236"),
			atrStaysEnded(files, nil, atrOld, []string{old, "alone-" + old}))
	}
	atrCheck(t, judge, []atrCase{
		{"no final commit", "Final evidence commit E", "Evidence commit E", nil, "0 final evidence commits"},
		{"a WSL record that does not qualify", "- WSL, attempt 1 of 3: complete, mark 'qualifying'", "- WSL, attempt 1 of 3: complete, mark 'not qualifying'", nil, "want one per lane"},
		{"a shapes log of another commit", "commit: " + atrSampleE, "commit: " + iwcH, nil, "0 shapes logs"},
		{"a shapes log of a dirty tree", "tree: clean", "tree: dirty", nil, "no line"},
		{"a shapes log that failed", "exit: 0", "exit: 1", nil, "no line"},
		{"a shapes log that ended too late", "ended: 2026-12-26T01:00:10Z", "ended: 2026-12-26T14:43:00Z", nil, "the shapes log ended"},
		{"attempts not counted", "Windows 1 of 3 attempts", "Windows 0 of 3 attempts", nil, "E counts 0 win"},
		{"attempts that go on from another commit's", "- WSL, attempt 1 of 3", "- WSL, attempt 2 of 3", nil, "is number 2"},
		{"a record the block does not list", "", "", []string{"win-89b2497-20261226T0900Z.txt"}, "E counts 1 win"},
		{"another held count", "held refusals 1 of 6", "held refusals 0 of 6", nil, "counts 0 held"},
		{"the old record qualifies", "mark 'not qualifying (P-194 (4))'. Record", "mark 'qualifying'. Record", nil, "want the one record"},
		{"the old record qualifies in the other block", "mark 'not qualifying (P-194 (4))'.\n\n- 'test'", "mark 'qualifying'.\n\n- 'test'", nil, "the block of other failures gives"},
		{"the test set aside", "not set aside: failed alone", "set aside: passed alone", nil, "has no `not set aside"},
		{"other results alone", "one FAIL (101.14s), then two PASS", "two FAIL (101.14s), then one PASS", nil, "does not give 1 FAIL"},
		{"the early read not accepted", "accepted by P-236 (3)", "early", nil, "has no `accepted"},
		{"the gap not settled", "settled by P-236 (#966)", "open", nil, "no heading"},
		{"a WSL record of the old commit", "", "", []string{"wsl-4e5638d-20261226T0100Z.txt"}, "has the WSL record"},
		{"a second record of the old commit", "", "", []string{"win-4e5638d-20261226T0100Z.txt"}, "the files named after"},
	})
	if err := atrStaysEnded(atrSampleFiles, []string{"lockbusy-win-4e5638d-20261226T0100Z.txt"}, atrOld, []string{old, "alone-" + old}); err == nil {
		t.Error("a file filed after the old commit ended is taken")
	}
	wsl.started = win.ended
	if err := judge(atrSample(), atrSampleFiles); err == nil || !strings.Contains(err.Error(), "before") {
		t.Errorf("a WSL record that did not wait for the Windows one: %v", err)
	}
}

func TestAtrRecoveryRunJudges(t *testing.T) {
	const why = "context deadline exceeded"
	pass, fail := "--- PASS: "+atrKill+" (163.48s)\nPASS\n", why+"\n--- FAIL: "+atrKill+" (29.96s)\nFAIL\n"
	if err := errors.Join(atrPassed(mcrRun{out: pass}), atrFailed(mcrRun{out: fail, code: 1}, why)); err != nil {
		t.Error(err)
	}
	for i, r := range []mcrRun{{out: pass, code: 1}, {out: "PASS\n"}, {out: pass + pass}, {out: pass + "    --- SKIP: " + atrKill + "/x (0.00s)\n"}} {
		if atrPassed(r) == nil {
			t.Errorf("run %d counts as passed", i)
		}
	}
	for i, r := range []mcrRun{{out: fail}, {out: strings.ReplaceAll(fail, why, "other"), code: 1}, {out: why + "\nFAIL [build failed]\n", code: 1}} {
		if atrFailed(r, why) == nil {
			t.Errorf("run %d counts as the expected failure", i)
		}
	}
	if _, err := atrSlow("package launch\n\nimport (\n)\n", "6 * time.Second"); err == nil {
		t.Error("a stage without the line it must sleep before is taken")
	}
}
