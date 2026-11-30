//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

const (
	klEvidence = "docs/stories/harness-DSH-M3/evidence/DH-S-22.md"
	klLanePkg  = "./internal/testkit/web/..."
	// klLaneTimeout bounds one go test run of the lane; the hosted jobs allow 45 minutes
	// for all of theirs, the e2e package runs under go test's 10 minute default.
	klLaneTimeout = 8 * time.Minute

	// The committed multi_browser fixture's only DH-E-WEBAPP-5 row and index entry
	// (Stage 1.2 trees are immutable), and the live index entry of tech-spec sec. 4.2
	// row 22.1, which gives the obligation replay evidence.
	klFixtureRow   = "| DH-E-WEBAPP-5 | Linux | acceptance | required | no-model | scratch home | 0a1b2c3 | passed | run-dh-e-webapp-5.txt |\n"
	klFixtureEntry = "    - id: DH-E-WEBAPP-5\n      authored: DH-S-19\n      credential: none\n      evidence: no-model\n"
	klLiveEntry    = "    - id: DH-E-WEBAPP-5\n      authored: DH-S-21\n      credential: none\n      evidence: replay\n"

	klEntryRefusal = `harness-gate entry: harness:DSH-M3 DH-S-22: the entry does not hold (M3-DEC-1; impl.md DH-S-22 "Entry"); no run may start, `
	// klPreflightFailure is the browser preflight's failure when no browser runs
	// (browser.Require, ReasonUnavailable; M3-C-15).
	klPreflightFailure = "browser.Require: browser/unavailable"
)

var (
	klReadyS22 = []string{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22"}
	klEntryS22 = []string{"entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22"}
	// klActionsLink is a GitHub Actions run (or job) link, a hosted lane's run link.
	klActionsLink = regexp.MustCompile(`^https://github\.com/[^/\s]+/[^/\s]+/actions/runs/\d+(/job/\d+)?$`)
	// klSecretEnv names environment variables a keyless lane must not see.
	klSecretEnv = regexp.MustCompile(`API_KEY|SECRET|TOKEN|PASSWORD|ANTHROPIC|OPENAI|DEEPSEEK|CLAUDE|^DSH_SCENARIO_`)
	// klRunners maps the DH-E-WEBAPP-5 variant to the hosted runner image of its job.
	klRunners = map[string]string{"Linux": "ubuntu-latest", "Windows": "windows-latest"}
)

type klEvent struct {
	Action, Package, Test, Output string
}

// klLaneRun is one `go test -json` run of the lane.
type klLaneRun struct {
	tags   string
	code   int
	events []klEvent
	output string
	env    []string
}

func (r *klLaneRun) top(action string) []string {
	var out []string
	for _, e := range r.events {
		if e.Action == action && strings.HasPrefix(e.Test, "TestLane") && !strings.Contains(e.Test, "/") {
			out = append(out, e.Test)
		}
	}
	return out
}

func (r *klLaneRun) describe() string {
	tail := r.output
	if len(tail) > 4000 {
		tail = "..." + tail[len(tail)-4000:]
	}
	return fmt.Sprintf("lane -tags %q exit %d\n%s", r.tags, r.code, tail)
}

type klState struct {
	repo, mod string
	tmpDirs   []string

	workflow string
	jobs     map[string]string
	browser  string

	lane      *klLaneRun
	controls  []*klLaneRun
	noBrowser *klLaneRun

	own  string
	rows map[string]string

	fixture string
	hashes  map[string][32]byte
	code    int
	stdout  string
	stderr  string
}

func (s *klState) init() error {
	mod, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	s.mod, s.repo = mod, filepath.Dir(filepath.Dir(mod))
	if _, err := os.Stat(filepath.Join(s.repo, "src", "harness", "go.mod")); err != nil {
		return fmt.Errorf("repository root %s holds no src/harness module: %v", s.repo, err)
	}
	return nil
}

func klNorm(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func klRead(path string) (string, error) {
	b, err := os.ReadFile(path)
	return klNorm(string(b)), err
}

// klGate runs the built gate with --root root; exit 2 (usage or internal error) is
// never an answer.
func klGate(root string, args []string) (int, string, string, error) {
	bin, err := m3rBuildGate()
	if err != nil {
		return 0, "", "", err
	}
	cmd := exec.Command(bin, append(slices.Clone(args), "--root", root)...)
	cmd.Env = m3rEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return 0, "", "", fmt.Errorf("run %s: %w", strings.Join(args, " "), err)
		}
		code = exit.ExitCode()
	}
	if code == 2 {
		return code, "", "", fmt.Errorf("%s exits 2\nstdout:\n%sstderr:\n%s", strings.Join(args, " "), stdout.String(), stderr.String())
	}
	return code, stdout.String(), stderr.String(), nil
}

// klTable is the first table under the first line starting with heading, one map per
// row keyed by the lower-cased header.
func klTable(src, heading string) []map[string]string {
	lines := strings.Split(klNorm(src), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), heading) })
	if start < 0 {
		return nil
	}
	cells := func(l string) []string {
		parts := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
		for i := range parts {
			parts[i] = strings.Trim(strings.TrimSpace(parts[i]), "`")
		}
		return parts
	}
	var head []string
	var out []map[string]string
	for _, l := range lines[start+1:] {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			break
		}
		if !strings.HasPrefix(t, "|") {
			if head != nil {
				break
			}
			continue
		}
		if head == nil {
			head = cells(t)
			for i := range head {
				head[i] = strings.ToLower(head[i])
			}
			continue
		}
		if strings.HasPrefix(strings.ReplaceAll(t, " ", ""), "|---") {
			continue
		}
		row := map[string]string{}
		for i, c := range cells(t) {
			if i < len(head) {
				row[head[i]] = c
			}
		}
		out = append(out, row)
	}
	return out
}

// klRowProblems lists how the DH-E-WEBAPP-5 rows of a DH-S-22 record miss the Stage
// 5.2 form: exactly a Linux and a Windows row, each leg required, evidence replay,
// result passed, on its own hosted runner, keyless, with its own Actions run link.
func klRowProblems(src string) []string {
	var out []string
	links := map[string]string{}
	for _, r := range klTable(src, "## Scenarios") {
		if r["scenario"] != "DH-E-WEBAPP-5" {
			continue
		}
		v := r["variant"]
		runner, ok := klRunners[v]
		if !ok {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 row with variant %q; Stage 5.2 records Linux and Windows only", v))
			continue
		}
		if _, dup := links[v]; dup {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s] recorded twice", v))
		}
		for _, c := range [][2]string{{"leg", "required"}, {"evidence", "replay"}, {"result", "passed"}} {
			if !strings.EqualFold(r[c[0]], c[1]) {
				out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: %s %q, want %q", v, c[0], r[c[0]], c[1]))
			}
		}
		env := strings.ToLower(r["environment"])
		for _, want := range []string{runner, "no model key", "no cached home"} {
			if !strings.Contains(env, want) {
				out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: environment %q does not name %q", v, r["environment"], want))
			}
		}
		for ov, other := range klRunners {
			if ov != v && strings.Contains(env, other) {
				out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: environment %q names the other OS runner %q", v, r["environment"], other))
			}
		}
		if !klActionsLink.MatchString(r["artifacts"]) {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: artifacts %q is not a hosted-runner run link", v, r["artifacts"]))
		}
		links[v] = r["artifacts"]
	}
	for _, v := range slices.Sorted(maps.Keys(klRunners)) {
		if _, ok := links[v]; !ok {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s] has no row", v))
		}
	}
	if l, w := links["Linux"], links["Windows"]; l != "" && l == w {
		out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 Linux and Windows rows share the run link %q; each OS records its own", l))
	}
	return out
}

// --- Scenario: Clean runners pass keyless -------------------------------------

// klJobs splits the workflow's jobs: block into its jobs, keyed by job id.
func klJobs(src string) map[string]string {
	_, body, ok := strings.Cut(src, "\njobs:\n")
	if !ok {
		return nil
	}
	jobs := map[string]string{}
	id := ""
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   ") && strings.HasSuffix(strings.TrimSpace(l), ":") {
			id = strings.TrimSuffix(strings.TrimSpace(l), ":")
			continue
		}
		if l != "" && !strings.HasPrefix(l, " ") {
			break
		}
		if id != "" {
			jobs[id] += l + "\n"
		}
	}
	return jobs
}

func (s *klState) givenWorkflow(rel, linux, windows string) error {
	src, err := klRead(filepath.Join(s.repo, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	s.workflow, s.jobs = src, klJobs(src)
	if len(s.jobs) != 2 {
		return fmt.Errorf("%s has %d jobs %v, want one per hosted OS", rel, len(s.jobs), slices.Sorted(maps.Keys(s.jobs)))
	}
	seen := map[string]bool{}
	for id, job := range s.jobs {
		runner := ""
		for _, r := range []string{linux, windows} {
			if strings.Contains(job, "\n    runs-on: "+r+"\n") {
				runner = r
			}
		}
		if runner == "" || seen[runner] {
			return fmt.Errorf("job %s does not run on its own one of %q and %q:\n%s", id, linux, windows, job)
		}
		seen[runner] = true
		for _, want := range []string{
			"- name: Export the preinstalled Chrome as DSH_BROWSER",
			`echo "DSH_BROWSER=$chrome" >> "$GITHUB_ENV"`,
			"go -C src/harness test -tags scenario -count=1 ",
			"-run '^TestLane' " + klLanePkg,
		} {
			if !strings.Contains(job, want) {
				return fmt.Errorf("job %s (%s) does not hold %q", id, runner, want)
			}
		}
		exp := strings.Index(job, "Export the preinstalled Chrome as DSH_BROWSER")
		lane := strings.Index(job, "- name: Lane\n")
		if lane < 0 || exp > lane {
			return fmt.Errorf("job %s (%s) does not export DSH_BROWSER before its Lane step", id, runner)
		}
	}
	return nil
}

func (s *klState) givenKeyless(perm string) error {
	if strings.Contains(s.workflow, "secrets.") {
		return errors.New("the lane workflow references a secret")
	}
	if regexp.MustCompile(`(?m)^\s+environment:`).MatchString(s.workflow) {
		return errors.New("a lane job names an environment")
	}
	if n := strings.Count(s.workflow, "permissions:"); n != 1 || !strings.Contains(s.workflow, "\npermissions:\n  "+perm+"\n\n") {
		return fmt.Errorf("the lane workflow does not grant exactly %q at the top (%d permissions blocks)", perm, n)
	}
	return nil
}

// givenBrowser resolves the browser the hosted job exports: DSH_BROWSER when set,
// else the runner's preinstalled Chrome at the path the workflow names. Its absence
// fails the scenario, as the preflight fails the job.
func (s *klState) givenBrowser() error {
	if v := os.Getenv("DSH_BROWSER"); v != "" {
		p, err := exec.LookPath(v)
		if err != nil {
			return fmt.Errorf("DSH_BROWSER=%q names no runnable browser: %v", v, err)
		}
		s.browser = p
		return nil
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		candidates = []string{`C:\Program Files\Google\Chrome\Application\chrome.exe`}
	case "linux":
		for _, n := range []string{"google-chrome", "google-chrome-stable"} {
			if p, err := exec.LookPath(n); err == nil {
				candidates = append(candidates, p)
			}
		}
	default:
		return fmt.Errorf("the keyless lane has hosted jobs for Linux and Windows only, not %s", runtime.GOOS)
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			s.browser = c
			return nil
		}
	}
	return fmt.Errorf("DSH_BROWSER is unset and this runner has no preinstalled Chrome (looked at %q); the lane's preflight fails the job", candidates)
}

// klLaneEnv is the environment of a keyless lane run: no secret, no model key, no
// stale dsh binary, GOWORK off, and the given browser as DSH_BROWSER.
func klLaneEnv(browser string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		switch name {
		case "GOWORK", "GOFLAGS", "DSH_BROWSER", "DSH_BIN", "DSH_TEST_RECONNECT_SCALE":
			return true
		}
		return klSecretEnv.MatchString(name)
	})
	return append(env, "GOWORK=off", "DSH_BROWSER="+browser, "DSH_TEST_RECONNECT_SCALE=0.05")
}

// klRunLane runs the lane's run contract (harness-browser-lane.yml's Lane step) with
// the given build tags and -run pattern.
func (s *klState) klRunLane(tags, run, browser string) (*klLaneRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), klLaneTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "-C", filepath.Join(s.repo, "src", "harness"), "test",
		"-tags", tags, "-count=1", "-json", "-run", run, klLanePkg)
	r := &klLaneRun{tags: tags, env: klLaneEnv(browser)}
	cmd.Env = r.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("go test -tags %s: %w", tags, err)
		}
		r.code = exit.ExitCode()
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("go test -tags %s did not finish within %s", tags, klLaneTimeout)
	}
	var out strings.Builder
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var e klEvent
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			out.WriteString(sc.Text() + "\n")
			continue
		}
		r.events = append(r.events, e)
		out.WriteString(e.Output)
	}
	out.WriteString(stderr.String())
	r.output = out.String()
	return r, nil
}

func (s *klState) whenLane() error {
	r, err := s.klRunLane("scenario", "^TestLane", s.browser)
	if err != nil {
		return err
	}
	for _, kv := range r.env {
		if name, _, _ := strings.Cut(kv, "="); klSecretEnv.MatchString(strings.ToUpper(name)) {
			return fmt.Errorf("the lane ran with %s in its environment", name)
		}
	}
	s.lane = r
	return nil
}

func (s *klState) whenControls(list string) error {
	names := strings.Fields(list)
	for id, job := range s.jobs {
		if !strings.Contains(job, "LANE_CONTROLS: "+list+"\n") {
			return fmt.Errorf("job %s does not run the control builds %q", id, list)
		}
	}
	runs := make([]*klLaneRun, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, c := range names {
		ctl := filepath.Join(s.repo, "src", "harness", "internal", "testkit", "web", "control_"+strings.TrimPrefix(c, "lanecontrol_")+"_test.go")
		if b, err := os.ReadFile(ctl); err != nil || !strings.HasPrefix(klNorm(string(b)), "//go:build scenario && "+c+"\n") {
			return fmt.Errorf("control build %s has no control file %s under its tag (%v)", c, ctl, err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[i], errs[i] = s.klRunLane("scenario,"+c, "^TestLane", s.browser)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	s.controls = runs
	return nil
}

func (s *klState) whenNoBrowser() error {
	missing := filepath.Join(os.TempDir(), "dsh-e2e-no-such-browser")
	if runtime.GOOS == "windows" {
		missing += ".exe"
	}
	if _, err := os.Stat(missing); err == nil {
		return fmt.Errorf("%s exists; it must name no browser", missing)
	}
	r, err := s.klRunLane("scenario", "^TestLaneNetworkCut$", missing)
	if err != nil {
		return err
	}
	s.noBrowser = r
	return nil
}

func (s *klState) thenLanePassed(list string) error {
	r := s.lane
	want := strings.Fields(list)
	if r.code != 0 {
		return fmt.Errorf("the lane failed:\n%s", r.describe())
	}
	if f, sk := r.top("fail"), r.top("skip"); len(f)+len(sk) != 0 {
		return fmt.Errorf("lane tests failed %v or skipped %v:\n%s", f, sk, r.describe())
	}
	passed := r.top("pass")
	slices.Sort(passed)
	ws := slices.Sorted(slices.Values(want))
	if !slices.Equal(passed, ws) {
		return fmt.Errorf("the lane passed %v, want each of %v exactly once:\n%s", passed, ws, r.describe())
	}
	for _, e := range r.events {
		if e.Action == "skip" {
			return fmt.Errorf("the lane skipped %q:\n%s", e.Test, r.describe())
		}
	}
	return nil
}

func (s *klState) thenControlsFailed() error {
	if len(s.controls) == 0 {
		return errors.New("no control build ran")
	}
	for _, r := range s.controls {
		if r.code == 0 {
			return fmt.Errorf("the control build passed the lane:\n%s", r.describe())
		}
		if len(r.top("fail")) == 0 || !strings.Contains(r.output, "--- FAIL: TestLane") {
			return fmt.Errorf("the control build did not fail a TestLane test (a build failure proves nothing):\n%s", r.describe())
		}
		if sk := r.top("skip"); len(sk) != 0 {
			return fmt.Errorf("the control build skipped %v:\n%s", sk, r.describe())
		}
	}
	return nil
}

func (s *klState) thenNoBrowserFailed() error {
	r := s.noBrowser
	if r.code == 0 || !slices.Equal(r.top("fail"), []string{"TestLaneNetworkCut"}) {
		return fmt.Errorf("without a browser the lane did not fail TestLaneNetworkCut:\n%s", r.describe())
	}
	if !strings.Contains(r.output, klPreflightFailure) {
		return fmt.Errorf("without a browser the lane did not fail on %q:\n%s", klPreflightFailure, r.describe())
	}
	for _, e := range r.events {
		if e.Action == "skip" && e.Test != "" {
			return fmt.Errorf("without a browser the lane skipped %q:\n%s", e.Test, r.describe())
		}
	}
	return nil
}

// klRunLinkFor is the run link the row of a variant's job records: this workflow
// run's own link under GitHub Actions, else a placeholder Actions job link that is
// distinct per OS; the rows are judged in a private tree, never committed.
func klRunLinkFor(variant string) string {
	job := map[string]string{"Linux": "1", "Windows": "2"}[variant]
	server, repo, run := os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID")
	if server == "https://github.com" && repo != "" && run != "" {
		return fmt.Sprintf("%s/%s/actions/runs/%s/job/%s", server, repo, run, job)
	}
	return "https://github.com/smartpcr/agent-plugin/actions/runs/1/job/" + job
}

func (s *klState) commit() string {
	out, err := exec.Command("git", "-C", s.repo, "rev-parse", "--short", "HEAD").Output()
	if sha := strings.TrimSpace(string(out)); err == nil && regexp.MustCompile(`^[0-9a-f]{7,40}$`).MatchString(sha) {
		return sha
	}
	return "0a1b2c3"
}

func klRow(variant, leg, evidence, commit, result, link string) string {
	return fmt.Sprintf("| DH-E-WEBAPP-5 | %s | acceptance | %s | %s | hosted %s, no model key, no cached home | %s | %s | %s |\n",
		variant, leg, evidence, klRunners[variant], commit, result, link)
}

// klWebapp5Tree is multi_browser entered over m2_closed, its DH-E-WEBAPP-5 index entry
// given the live index's replay kind and its fixture row replaced by rows.
func (s *klState) klWebapp5Tree(rows string) (string, error) {
	live, err := klRead(filepath.Join(s.repo, filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		return "", err
	}
	if !strings.Contains(live, klLiveEntry) {
		return "", fmt.Errorf("the live index no longer gives DH-E-WEBAPP-5 replay evidence: want %q", klLiveEntry)
	}
	tmp, err := os.MkdirTemp("", "kl-webapp5-")
	if err != nil {
		return "", err
	}
	s.tmpDirs = append(s.tmpDirs, tmp)
	if err := os.CopyFS(tmp, os.DirFS(filepath.Join(s.mod, "testdata", "entry", "m3", "m2_closed"))); err != nil {
		return "", err
	}
	src := filepath.Join(s.mod, "testdata", "closure", "m3", "multi_browser")
	if err := os.CopyFS(filepath.Join(tmp, "docs"), os.DirFS(filepath.Join(src, "docs"))); err != nil {
		return "", err
	}
	idx := filepath.Join(tmp, filepath.FromSlash(acceptance.IndexPath))
	m2, err := klRead(idx)
	if err != nil {
		return "", err
	}
	m3, err := klRead(filepath.Join(src, filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		return "", err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 || strings.Count(stages, klFixtureEntry) != 1 {
		return "", errors.New("cannot merge the indexes of m2_closed and multi_browser with the live DH-E-WEBAPP-5 entry")
	}
	if err := os.WriteFile(idx, []byte(head+strings.Replace(stages, klFixtureEntry, klLiveEntry, 1)), 0o644); err != nil {
		return "", err
	}
	rec := filepath.Join(tmp, filepath.FromSlash(klEvidence))
	body, err := klRead(rec)
	if err != nil {
		return "", err
	}
	if strings.Count(body, klFixtureRow) != 1 {
		return "", fmt.Errorf("%s holds %d of the fixture DH-E-WEBAPP-5 row, want 1", rec, strings.Count(body, klFixtureRow))
	}
	return tmp, os.WriteFile(rec, []byte(strings.Replace(body, klFixtureRow, rows, 1)), 0o644)
}

func (s *klState) thenRowsReady(leg, evidence, result, cmdline string) error {
	if strings.Join(klReadyS22, " ") != cmdline {
		return fmt.Errorf("step names %q, want %q", cmdline, strings.Join(klReadyS22, " "))
	}
	switch runtime.GOOS {
	case "linux":
		s.own = "Linux"
	case "windows":
		s.own = "Windows"
	default:
		return fmt.Errorf("no DH-E-WEBAPP-5 row for %s", runtime.GOOS)
	}
	ownResult := "failed"
	if s.lane != nil && s.lane.code == 0 && len(s.lane.top("pass")) > 0 && len(s.lane.top("fail"))+len(s.lane.top("skip")) == 0 {
		ownResult = "passed"
	}
	if ownResult != result {
		return fmt.Errorf("this runner's lane result reads %s, want %s", ownResult, result)
	}
	commit := s.commit()
	s.rows = map[string]string{}
	for v := range klRunners {
		r := result
		if v == s.own {
			r = ownResult
		}
		s.rows[v] = klRow(v, leg, evidence, commit, r, klRunLinkFor(v))
	}
	rows := s.rows["Linux"] + s.rows["Windows"]
	if p := klRowProblems("## Scenarios\n\n| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n" + rows); len(p) != 0 {
		return fmt.Errorf("the two rows miss the Stage 5.2 form: %q", p)
	}
	tree, err := s.klWebapp5Tree(rows)
	if err != nil {
		return err
	}
	if p := klRowProblems(mustRead(filepath.Join(tree, filepath.FromSlash(klEvidence)))); len(p) != 0 {
		return fmt.Errorf("the tree's DH-S-22 record misses the Stage 5.2 form: %q", p)
	}
	code, stdout, stderr, err := klGate(tree, klReadyS22)
	if err != nil {
		return err
	}
	if code != 0 || !strings.Contains(stdout, ": ready;") || stderr != "" {
		return fmt.Errorf("ready DH-S-22 over both OS rows: exit %d, want 0 and ready\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	}
	return nil
}

func mustRead(path string) string {
	s, _ := klRead(path)
	return s
}

func (s *klState) thenEitherAlone() error {
	for v := range klRunners {
		other := "Linux"
		if v == "Linux" {
			other = "Windows"
		}
		tree, err := s.klWebapp5Tree(s.rows[v])
		if err != nil {
			return err
		}
		code, stdout, stderr, err := klGate(tree, klReadyS22)
		if err != nil {
			return err
		}
		want := "  - DH-E-WEBAPP-5 [" + other + "] (venue acceptance, leg required) has no row in ## Scenarios; the stage owes it"
		if code != 1 || !strings.Contains(stdout, want) || strings.Count(stdout, "DH-E-WEBAPP-5") != 1 {
			return fmt.Errorf("ready DH-S-22 over the %s row alone: exit %d, want 1 with the one blocker %q\nstdout:\n%sstderr:\n%s", v, code, want, stdout, stderr)
		}
	}
	return nil
}

// thenLive is state-relative: the live DH-S-22 record is written only when the stage
// runs. Once ready exits 0 over it, its DH-E-WEBAPP-5 rows hold the Stage 5.2 form;
// while it is absent the DH-S-22 entry refuses (M3-DEC-1), so the check is never
// vacuous by omission.
func (s *klState) thenLive() error {
	rec := filepath.Join(s.repo, filepath.FromSlash(klEvidence))
	src, err := klRead(rec)
	if errors.Is(err, os.ErrNotExist) {
		code, stdout, stderr, err := klGate(s.repo, klEntryS22)
		if err != nil {
			return err
		}
		if code != 1 || stderr != "" || !strings.HasPrefix(stdout, klEntryRefusal) || !strings.Contains(stdout, "\n  - ") {
			return fmt.Errorf("no live DH-S-22 record, yet the DH-S-22 entry does not refuse on its prerequisites: exit %d\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
		}
		return nil
	}
	if err != nil {
		return err
	}
	code, stdout, stderr, err := klGate(s.repo, klReadyS22)
	if err != nil {
		return err
	}
	if code != 0 {
		fmt.Printf("live ready DH-S-22 (exit %d), the stage is still open:\n%s%s", code, stdout, stderr)
		return nil
	}
	if p := klRowProblems(src); len(p) != 0 {
		return fmt.Errorf("ready exits 0 but the live DH-S-22 record misses the Stage 5.2 form: %q", p)
	}
	return nil
}

// --- Scenario: Row needs both OS runs -----------------------------------------

func (s *klState) givenFixture(rel, variant, leg string) error {
	s.fixture = filepath.Join(s.mod, filepath.FromSlash(strings.TrimSuffix(rel, "/")))
	h, err := m3rHashTree(s.fixture)
	if err != nil {
		return err
	}
	s.hashes = h
	idx, err := klRead(filepath.Join(s.fixture, filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		return err
	}
	_, s22, ok := strings.Cut(idx, "\n  DH-S-22:\n")
	if !ok || !strings.Contains(s22, "    - id: DH-E-WEBAPP-5\n") {
		return fmt.Errorf("the fixture index does not owe DH-E-WEBAPP-5 at DH-S-22")
	}
	rec, err := klRead(filepath.Join(s.fixture, filepath.FromSlash(klEvidence)))
	if err != nil {
		return err
	}
	var got []string
	for _, r := range klTable(rec, "## Scenarios") {
		if r["scenario"] == "DH-E-WEBAPP-5" {
			got = append(got, r["variant"]+"/"+r["leg"])
		}
	}
	if !slices.Equal(got, []string{variant + "/" + leg}) {
		return fmt.Errorf("the fixture's DH-E-WEBAPP-5 rows are %v, want only %s with leg %s", got, variant, leg)
	}
	return nil
}

func (s *klState) whenFixtureReady(cmdline string) error {
	rest, ok := strings.CutPrefix(cmdline, "harness-gate ")
	rest, ok2 := strings.CutSuffix(rest, " --root <tree>")
	if !ok || !ok2 || rest != strings.Join(klReadyS22, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	code, stdout, stderr, err := m3rRunEntered(s.fixture, klReadyS22)
	if err != nil {
		return err
	}
	if code == 2 {
		return fmt.Errorf("ready exits 2\nstdout:\n%sstderr:\n%s", stdout, stderr)
	}
	s.code, s.stdout, s.stderr = code, stdout, stderr
	return nil
}

func (s *klState) thenOwesVariant(variant string) error {
	var blockers []string
	for _, l := range strings.Split(s.stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			blockers = append(blockers, b)
		}
	}
	want := "DH-E-WEBAPP-5 [" + variant + "] (venue acceptance, leg required) has no row in ## Scenarios; the stage owes it"
	if s.code != 1 || len(blockers) != 1 || !strings.HasPrefix(blockers[0], want) {
		return fmt.Errorf("ready: exit %d, blockers %q; want exit 1 and the one blocker %q\nstderr:\n%s", s.code, blockers, want, s.stderr)
	}
	return nil
}

func (s *klState) thenGolden(tree, rel string) error {
	golden, err := klRead(filepath.Join(s.mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	prefix := "== " + tree + ": " + strings.Join(klReadyS22, " ") + " (exit "
	i := strings.Index(golden, prefix)
	if i < 0 {
		return fmt.Errorf("%s has no %q section", rel, prefix)
	}
	want := golden[i:]
	if j := strings.Index(want[len(prefix):], "\n== "); j >= 0 {
		want = want[:len(prefix)+j+1]
	}
	got := fmt.Sprintf("%s%d)\n%s", prefix, s.code, s.stdout)
	if s.stderr != "" {
		got += "stderr: " + s.stderr
	}
	if got != want {
		return fmt.Errorf("ready over %s differs from %s\n--- got\n%s--- want\n%s", tree, rel, got, want)
	}
	return nil
}

func (s *klState) thenFixtureUnchanged() error {
	h, err := m3rHashTree(s.fixture)
	if err != nil {
		return err
	}
	if !maps.Equal(h, s.hashes) {
		return fmt.Errorf("the committed fixture tree %s changed", s.fixture)
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_keyless_lane_on_a_clean_runner(ctx *godog.ScenarioContext) {
	s := &klState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = klState{}
		return c, s.init()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range s.tmpDirs {
			_ = os.RemoveAll(d)
		}
		return c, err
	})

	ctx.Step(`^the committed lane workflow "([^"]*)" with one job per hosted OS "([^"]*)" and "([^"]*)", each exporting the runner's Chrome as DSH_BROWSER$`, s.givenWorkflow)
	ctx.Step(`^the workflow references no secret, names no environment and grants only "([^"]*)"$`, s.givenKeyless)
	ctx.Step(`^this runner's Chrome is exported as DSH_BROWSER$`, s.givenBrowser)
	ctx.Step(`^the lane runs on this runner with no secret and no model key in its environment$`, s.whenLane)
	ctx.Step(`^the control builds "([^"]*)" run the lane$`, s.whenControls)
	ctx.Step(`^the lane runs with DSH_BROWSER naming no browser$`, s.whenNoBrowser)
	ctx.Step(`^every lane test "([^"]*)" passed once and none skipped or failed, so no tripwire fired$`, s.thenLanePassed)
	ctx.Step(`^each control build failed the lane with a failing TestLane test$`, s.thenControlsFailed)
	ctx.Step(`^without a browser the lane failed on the browser preflight and skipped nothing$`, s.thenNoBrowserFailed)
	ctx.Step(`^this runner's DH-E-WEBAPP-5 row and the other OS's row, each leg "([^"]*)", evidence "([^"]*)", result "([^"]*)" with its own run link, make "([^"]*)" exit 0 over the multi_browser tree$`, s.thenRowsReady)
	ctx.Step(`^either OS row alone leaves ready naming the other OS row as owed$`, s.thenEitherAlone)
	ctx.Step(`^the live DH-S-22 record holds that Linux and Windows row form whenever ready exits 0 over it, and while it is absent the DH-S-22 entry refuses$`, s.thenLive)

	ctx.Step(`^the committed fixture tree "([^"]*)" whose DH-E-WEBAPP-5 obligation has only its "([^"]*)" variant row with leg "([^"]*)"$`, s.givenFixture)
	ctx.Step(`^"([^"]*)" runs over it$`, s.whenFixtureReady)
	ctx.Step(`^it exits 1 with one blocker naming the owed "([^"]*)" variant row of DH-E-WEBAPP-5 as missing$`, s.thenOwesVariant)
	ctx.Step(`^its exit code and stdout equal the "([^"]*)" DH-S-22 section of "([^"]*)"$`, s.thenGolden)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.thenFixtureUnchanged)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_keyless_lane_on_a_clean_runner(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_keyless_lane_on_a_clean_runner,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_22_acceptance_of_the_web_ui_in_real_browsers_keyless_lane_on_a_clean_runner.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("keyless lane on a clean runner scenarios failed")
	}
}
