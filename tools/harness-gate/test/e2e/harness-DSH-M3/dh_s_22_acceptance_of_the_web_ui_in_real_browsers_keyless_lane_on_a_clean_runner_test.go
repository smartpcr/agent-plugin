//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

const (
	klEvidence = "docs/stories/harness-DSH-M3/evidence/DH-S-22.md"
	klLanePkg  = "./internal/testkit/web/..."
	// klLaneTimeout bounds one go test run of the lane; the hosted jobs allow 45 minutes
	// for all of theirs. Without DSH_BROWSER the package runs one lane (thenNoBrowser)
	// within go test's 10 minute default; with DSH_BROWSER, thenProvided runs the lane
	// and each control build one after another and needs a -timeout above their sum.
	klLaneTimeout = 8 * time.Minute
	klAPITimeout  = 60 * time.Second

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

	// The step headers a hosted job log opens each of the lane workflow's run steps
	// with (the first line of each step's script), and the hosted image's group.
	klLogLane     = "##[group]Run set -o pipefail\n"
	klLogControls = "##[group]Run for control in $LANE_CONTROLS; do\n"
	klLogUpload   = "##[group]Run actions/upload-artifact"
	klLogImage    = "##[group]Runner Image\n"
)

var (
	klReadyS22 = []string{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22"}
	klEntryS22 = []string{"entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22"}
	// klActionsLink is a GitHub Actions run (or job) link, a hosted lane's run link.
	klActionsLink = regexp.MustCompile(`^https://github\.com/[^/\s]+/[^/\s]+/actions/runs/(\d+)(?:/job/(\d+))?$`)
	// klSecretEnv names environment variables a keyless lane must not see.
	klSecretEnv = regexp.MustCompile(`API_KEY|SECRET|TOKEN|PASSWORD|ANTHROPIC|OPENAI|DEEPSEEK|CLAUDE|^DSH_SCENARIO_`)
	// klRunners maps the DH-E-WEBAPP-5 variant to the hosted runner image of its job.
	klRunners = map[string]string{"Linux": "ubuntu-latest", "Windows": "windows-latest"}
	// klLaneSteps are the lane workflow's own steps; each must conclude success.
	klLaneSteps = []string{"Export the preinstalled Chrome as DSH_BROWSER", "Build dsh", "Lane", "The control builds of TC-19s fail the lane"}
	// klLogTimestamp prefixes every line of a hosted job log.
	klLogTimestamp = regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT[0-9:.]+Z ?`)
	klBadEvent     = regexp.MustCompile(`"Action":"(?:fail|skip)","Package":"[^"]*","Test":"TestLane[^"]*"`)
	klPassEvent    = regexp.MustCompile(`"Action":"pass","Package":"[^"]*","Test":"(TestLane[^"/]*)"`)
	klControlFail  = regexp.MustCompile(`(?m)^FAIL\s+github\.com/\S+/src/harness/internal/testkit/web\s`)
)

// --- GitHub API ---------------------------------------------------------------

type klGitHub struct {
	repo, token string
	client      *http.Client
}

var klOriginRepo = regexp.MustCompile(`github\.com[:/]([^/\s]+/[^/\s]+?)(?:\.git)?$`)

// klNewGitHub reads the repository from GITHUB_REPOSITORY, else the origin remote, and
// a token from GH_TOKEN, GITHUB_TOKEN or `gh auth token` (job logs need one).
func klNewGitHub(repoRoot string) (*klGitHub, error) {
	repo := os.Getenv("GITHUB_REPOSITORY")
	if repo == "" {
		out, err := exec.Command("git", "-C", repoRoot, "remote", "get-url", "origin").Output()
		if m := klOriginRepo.FindStringSubmatch(strings.TrimSpace(string(out))); err == nil && m != nil {
			repo = m[1]
		}
	}
	if repo == "" {
		return nil, errors.New("cannot tell the GitHub repository: GITHUB_REPOSITORY is unset and origin is not a github.com remote")
	}
	token := cmp.Or(os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN"))
	if token == "" {
		if out, err := exec.Command("gh", "auth", "token").Output(); err == nil {
			token = strings.TrimSpace(string(out))
		}
	}
	return &klGitHub{repo: repo, token: token, client: &http.Client{Timeout: klAPITimeout}}, nil
}

func (g *klGitHub) get(path string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, "https://api.github.com/"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GitHub API %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if g.token == "" {
			hint = " (no token: set GH_TOKEN or GITHUB_TOKEN, or sign in with gh)"
		}
		return nil, fmt.Errorf("GitHub API %s: %s%s: %.300s", path, resp.Status, hint, body)
	}
	return body, nil
}

func (g *klGitHub) json(path string, v any) error {
	b, err := g.get(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type klRunInfo struct {
	ID         int64  `json:"id"`
	HeadSHA    string `json:"head_sha"`
	Path       string `json:"path"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HTMLURL    string `json:"html_url"`
	Event      string `json:"event"`
}

type klJob struct {
	ID         int64    `json:"id"`
	RunID      int64    `json:"run_id"`
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	Conclusion string   `json:"conclusion"`
	HTMLURL    string   `json:"html_url"`
	Labels     []string `json:"labels"`
	RunnerName string   `json:"runner_name"`
	Steps      []struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

// klVariantOf is the DH-E-WEBAPP-5 variant a hosted job's single runner label gives.
func klVariantOf(j klJob) string {
	if len(j.Labels) != 1 {
		return ""
	}
	for v, r := range klRunners {
		if j.Labels[0] == r {
			return v
		}
	}
	return ""
}

// klJobProblem is "" when j is a passed job of the lane workflow on a fresh
// GitHub-hosted image of runner, with every lane step passed.
func klJobProblem(j klJob, runner string) string {
	switch {
	case j.Status != "completed" || j.Conclusion != "success":
		return fmt.Sprintf("job %s (%s) is %s/%s, want completed/success", j.Name, j.HTMLURL, j.Status, j.Conclusion)
	case !slices.Equal(j.Labels, []string{runner}):
		return fmt.Sprintf("job %s ran on %q, want only the hosted image %q", j.Name, j.Labels, runner)
	case !strings.HasPrefix(j.RunnerName, "GitHub Actions "):
		return fmt.Sprintf("job %s ran on runner %q, not a GitHub-hosted runner", j.Name, j.RunnerName)
	}
	for _, want := range klLaneSteps {
		i := slices.IndexFunc(j.Steps, func(st struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		}) bool {
			return st.Name == want
		})
		if i < 0 || j.Steps[i].Conclusion != "success" {
			return fmt.Sprintf("job %s: step %q did not conclude success", j.Name, want)
		}
	}
	return ""
}

// --- shared helpers -----------------------------------------------------------

type klEvent struct {
	Action, Package, Test, Output string
}

// klLaneRun is one local `go test -json` run of the lane.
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

	wfRel    string
	workflow string
	wfJobs   map[string]string
	controls []string
	// laneTests is the sorted lane test list named by the hosted-lane step.
	laneTests []string

	gh     *klGitHub
	run    klRunInfo
	hosted map[string]klJob
	logs   map[string]string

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

func (s *klState) git(args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", s.repo}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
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

func klBlockers(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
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
	s.wfRel, s.workflow, s.wfJobs = rel, src, klJobs(src)
	if len(s.wfJobs) != 2 {
		return fmt.Errorf("%s has %d jobs %v, want one per hosted OS", rel, len(s.wfJobs), slices.Sorted(maps.Keys(s.wfJobs)))
	}
	seen := map[string]bool{}
	for id, job := range s.wfJobs {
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
		_, ctl, ok := strings.Cut(job, "LANE_CONTROLS: ")
		ctl, _, _ = strings.Cut(ctl, "\n")
		if !ok || (s.controls != nil && strings.Join(s.controls, " ") != ctl) {
			return fmt.Errorf("job %s (%s) does not run the same LANE_CONTROLS as its sibling", id, runner)
		}
		s.controls = strings.Fields(ctl)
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

// klInputs are the tree of dir and the blob of the workflow file at ref: the lane's
// inputs, which decide whether a hosted run is a run of this commit's lane.
func (s *klState) klInputs(ref, dir string) (string, string, error) {
	tree, err1 := s.git("rev-parse", ref+":"+dir)
	blob, err2 := s.git("rev-parse", ref+":"+s.wfRel)
	if err1 == nil && err2 == nil {
		return tree, blob, nil
	}
	entry := func(parent, name string) (string, error) {
		var list []struct{ Name, SHA string }
		if err := s.gh.json(fmt.Sprintf("repos/%s/contents/%s?ref=%s", s.gh.repo, parent, ref), &list); err != nil {
			return "", err
		}
		for _, e := range list {
			if e.Name == name {
				return e.SHA, nil
			}
		}
		return "", nil
	}
	tree, err := entry(filepath.ToSlash(filepath.Dir(dir)), filepath.Base(dir))
	if err != nil {
		return "", "", err
	}
	blob, err = entry(filepath.ToSlash(filepath.Dir(s.wfRel)), filepath.Base(s.wfRel))
	return tree, blob, err
}

// givenHostedRun finds the newest completed run of the lane workflow whose lane
// inputs equal this commit's; its outcome, good or bad, is the one judged.
func (s *klState) givenHostedRun(dir string) error {
	if dirty, err := s.git("status", "--porcelain", "--", dir, s.wfRel); err != nil || dirty != "" {
		return fmt.Errorf("the lane inputs are not committed (%v):\n%s", err, dirty)
	}
	gh, err := klNewGitHub(s.repo)
	if err != nil {
		return err
	}
	s.gh = gh
	tree, blob, err := s.klInputs("HEAD", dir)
	if err != nil {
		return err
	}
	var list struct {
		Runs []klRunInfo `json:"workflow_runs"`
	}
	if err := gh.json(fmt.Sprintf("repos/%s/actions/workflows/%s/runs?status=completed&per_page=50", gh.repo, filepath.Base(s.wfRel)), &list); err != nil {
		return err
	}
	for _, r := range list.Runs {
		t, b, err := s.klInputs(r.HeadSHA, dir)
		if err != nil {
			return err
		}
		if t == tree && b == blob {
			s.run = r
			return nil
		}
	}
	return fmt.Errorf("no completed hosted run of %s among the newest %d has this commit's %s tree %s and workflow blob %s; dispatch the workflow on this commit (gh workflow run %s --ref <branch>)",
		s.wfRel, len(list.Runs), dir, tree, blob, filepath.Base(s.wfRel))
}

func (s *klState) whenReadHosted() error {
	var list struct {
		Jobs []klJob `json:"jobs"`
	}
	if err := s.gh.json(fmt.Sprintf("repos/%s/actions/runs/%d/jobs?per_page=100", s.gh.repo, s.run.ID), &list); err != nil {
		return err
	}
	s.hosted, s.logs = map[string]klJob{}, map[string]string{}
	for _, j := range list.Jobs {
		v := klVariantOf(j)
		if v == "" {
			return fmt.Errorf("run %s has job %q on %q, not one hosted OS image", s.run.HTMLURL, j.Name, j.Labels)
		}
		if _, dup := s.hosted[v]; dup {
			return fmt.Errorf("run %s has two %s jobs", s.run.HTMLURL, v)
		}
		s.hosted[v] = j
		if s.gh.token == "" {
			return errors.New("hosted job logs need a GitHub token: set GH_TOKEN or GITHUB_TOKEN, or sign in with gh")
		}
		b, err := s.gh.get(fmt.Sprintf("repos/%s/actions/jobs/%d/logs", s.gh.repo, j.ID))
		if err != nil {
			return err
		}
		s.logs[v] = klLogTimestamp.ReplaceAllString(klNorm(string(b)), "")
	}
	if len(s.hosted) != len(klRunners) {
		return fmt.Errorf("run %s has jobs for %v, want one per hosted OS", s.run.HTMLURL, slices.Sorted(maps.Keys(s.hosted)))
	}
	return nil
}

// klSection is the part of a job log from the step header start up to end.
func klSection(log, start, end string) (string, error) {
	_, rest, ok := strings.Cut(log, start)
	if !ok {
		return "", fmt.Errorf("the job log has no step %q", strings.TrimSpace(start))
	}
	sec, _, ok := strings.Cut(rest, end)
	if !ok {
		return "", fmt.Errorf("the job log has no step %q after %q", strings.TrimSpace(end), strings.TrimSpace(start))
	}
	return sec, nil
}

func (s *klState) thenHostedPassed(linux, windows string) error {
	if s.run.Status != "completed" || s.run.Conclusion != "success" || s.run.Path != s.wfRel {
		return fmt.Errorf("hosted run %s (%s) is %s/%s, want a completed, successful run of %s", s.run.HTMLURL, s.run.Path, s.run.Status, s.run.Conclusion, s.wfRel)
	}
	links := map[string]bool{}
	for v, j := range s.hosted {
		if p := klJobProblem(j, klRunners[v]); p != "" {
			return errors.New(p)
		}
		if m := klActionsLink.FindStringSubmatch(j.HTMLURL); m == nil || m[2] == "" || links[j.HTMLURL] {
			return fmt.Errorf("job %s has no job link of its own: %q", j.Name, j.HTMLURL)
		}
		links[j.HTMLURL] = true
		log := s.logs[v]
		if !strings.Contains(log, klLogImage) {
			return fmt.Errorf("job %s log names no hosted runner image", j.Name)
		}
		lane, err := klSection(log, klLogLane, klLogControls)
		if err != nil {
			return fmt.Errorf("job %s: %v", j.Name, err)
		}
		if !regexp.MustCompile(`(?m)^\s+DSH_BROWSER: \S`).MatchString(lane) {
			return fmt.Errorf("job %s: the Lane step ran without DSH_BROWSER in its environment", j.Name)
		}
		// checkout and setup-go receive the runner's automatic github.token (masked as
		// ***); the lane and its control builds, which run dsh, must see no secret.
		lanes, err := klSection(log, klLogLane, klLogUpload)
		if err != nil {
			return fmt.Errorf("job %s: %v", j.Name, err)
		}
		if strings.Contains(lanes, "***") {
			return fmt.Errorf("job %s: the lane or control step log masks a secret (***); the lane is keyless", j.Name)
		}
	}
	if !slices.Equal([]string{linux, windows}, []string{klRunners["Linux"], klRunners["Windows"]}) {
		return fmt.Errorf("step names runners %q and %q, want %q", linux, windows, klRunners)
	}
	return nil
}

func (s *klState) thenHostedLane(list string) error {
	want := slices.Sorted(slices.Values(strings.Fields(list)))
	if len(want) == 0 {
		return fmt.Errorf("the step names no lane test")
	}
	s.laneTests = want
	for v, j := range s.hosted {
		lane, err := klSection(s.logs[v], klLogLane, klLogControls)
		if err != nil {
			return err
		}
		if bad := klBadEvent.FindAllString(lane, -1); len(bad) != 0 {
			return fmt.Errorf("job %s: lane tests failed or skipped: %q", j.Name, bad)
		}
		var passed []string
		for _, m := range klPassEvent.FindAllStringSubmatch(lane, -1) {
			passed = append(passed, m[1])
		}
		slices.Sort(passed)
		if !slices.Equal(passed, want) {
			return fmt.Errorf("job %s: the lane passed %v, want each of %v exactly once", j.Name, passed, want)
		}
	}
	return nil
}

func (s *klState) thenHostedControls(list string) error {
	names := strings.Fields(list)
	if !slices.Equal(names, s.controls) {
		return fmt.Errorf("the workflow's LANE_CONTROLS are %q, want %q", s.controls, names)
	}
	if err := s.klControlFiles(names); err != nil {
		return err
	}
	for v, j := range s.hosted {
		sec, err := klSection(s.logs[v], klLogControls, klLogUpload)
		if err != nil {
			return err
		}
		if strings.Contains(sec, "##[error]") {
			return fmt.Errorf("job %s: the control step reported an error", j.Name)
		}
		if n := len(klControlFail.FindAllString(sec, -1)); n != len(names) {
			return fmt.Errorf("job %s: %d control builds failed the lane package, want %d", j.Name, n, len(names))
		}
		if n := strings.Count(sec, "--- FAIL: TestLane"); n < len(names) {
			return fmt.Errorf("job %s: %d failing TestLane tests across %d control builds", j.Name, n, len(names))
		}
	}
	return nil
}

func (s *klState) klControlFiles(names []string) error {
	for _, c := range names {
		ctl := filepath.Join(s.repo, "src", "harness", "internal", "testkit", "web", "control_"+strings.TrimPrefix(c, "lanecontrol_")+"_test.go")
		if b, err := os.ReadFile(ctl); err != nil || !strings.HasPrefix(klNorm(string(b)), "//go:build scenario && "+c+"\n") {
			return fmt.Errorf("control build %s has no control file %s under its tag (%v)", c, ctl, err)
		}
	}
	return nil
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

// klRunLane runs the lane's run contract (harness-browser-lane.yml's Lane step) here.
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

// thenNoBrowser is browser-free: with DSH_BROWSER naming no binary the preflight fails
// the lane test, it does not skip it.
func (s *klState) thenNoBrowser() error {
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

// thenProvided runs the lane and its control builds here on a provided DSH_BROWSER
// (service:chromium, deps: provided). The gate host is browser-free (M3-C-15) and the
// hosted jobs above are the required proof, so with no provided browser it adds none.
func (s *klState) thenProvided() error {
	v := os.Getenv("DSH_BROWSER")
	if v == "" {
		fmt.Println("DSH_BROWSER is not provided on this host; the hosted jobs' runs are the lane's proof (M3-C-15)")
		return nil
	}
	browser, err := exec.LookPath(v)
	if err != nil {
		return fmt.Errorf("DSH_BROWSER=%q is provided but names no runnable browser: %v", v, err)
	}
	if len(s.laneTests) == 0 {
		return fmt.Errorf("no lane test list: the hosted-lane step must name the lane tests first")
	}
	// One after another, plain lane first, as the workflow's Lane and control steps run:
	// parallel Chrome and dsh instances would contend for CPU and make the
	// reconnect-timed lane tests flake where the hosted jobs would not.
	need := time.Duration(1+len(s.controls)) * klLaneTimeout
	if !klTestDeadline.IsZero() && time.Until(klTestDeadline) < need {
		return fmt.Errorf("the lane and its %d control builds run one after another, each bounded by %s: run this package with go test -timeout %s or more when DSH_BROWSER is provided", len(s.controls), klLaneTimeout, need+5*time.Minute)
	}
	lane, err := s.klRunLane("scenario", "^TestLane", browser)
	if err != nil {
		return err
	}
	if lane.code != 0 || len(lane.top("fail"))+len(lane.top("skip")) != 0 {
		return fmt.Errorf("the lane on the provided browser did not pass:\n%s", lane.describe())
	}
	if passed := slices.Sorted(slices.Values(lane.top("pass"))); !slices.Equal(passed, s.laneTests) {
		return fmt.Errorf("the lane on the provided browser passed %v, want each of %v exactly once:\n%s", passed, s.laneTests, lane.describe())
	}
	for _, c := range s.controls {
		r, err := s.klRunLane("scenario,"+c, "^TestLane", browser)
		if err != nil {
			return err
		}
		if r.code == 0 || len(r.top("fail")) == 0 || len(r.top("skip")) != 0 {
			return fmt.Errorf("the control build did not fail a TestLane test:\n%s", r.describe())
		}
	}
	return nil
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

// thenRowsReady writes each hosted job's row from that job: its OS, its run's commit,
// its own job link and a result read from its conclusion.
func (s *klState) thenRowsReady(leg, evidence, result, cmdline string) error {
	if strings.Join(klReadyS22, " ") != cmdline {
		return fmt.Errorf("step names %q, want %q", cmdline, strings.Join(klReadyS22, " "))
	}
	s.rows = map[string]string{}
	for v, j := range s.hosted {
		got := "failed"
		if j.Conclusion == "success" {
			got = "passed"
		}
		if got != result {
			return fmt.Errorf("job %s reads %s, want %s", j.Name, got, result)
		}
		s.rows[v] = klRow(v, leg, evidence, s.run.HeadSHA[:7], got, j.HTMLURL)
	}
	rows := s.rows["Linux"] + s.rows["Windows"]
	tree, err := s.klWebapp5Tree(rows)
	if err != nil {
		return err
	}
	rec, err := klRead(filepath.Join(tree, filepath.FromSlash(klEvidence)))
	if err != nil {
		return err
	}
	if p := klRowProblems(rec); len(p) != 0 {
		return fmt.Errorf("the hosted jobs' rows miss the Stage 5.2 form: %q", p)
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
		want := "DH-E-WEBAPP-5 [" + other + "] (venue acceptance, leg required) has no row in ## Scenarios; the stage owes it"
		if b := klBlockers(stdout); code != 1 || len(b) != 1 || !strings.HasPrefix(b[0], want) {
			return fmt.Errorf("ready DH-S-22 over the %s row alone: exit %d, want 1 with the one blocker %q\nstdout:\n%sstderr:\n%s", v, code, want, stdout, stderr)
		}
	}
	return nil
}

// klVerifyLink checks a recorded run link is a passed job of the lane workflow on
// the variant's hosted image.
func (s *klState) klVerifyLink(variant, link string) error {
	m := klActionsLink.FindStringSubmatch(link)
	if m == nil {
		return fmt.Errorf("DH-E-WEBAPP-5 [%s]: %q is not an Actions run link", variant, link)
	}
	var run klRunInfo
	if err := s.gh.json(fmt.Sprintf("repos/%s/actions/runs/%s", s.gh.repo, m[1]), &run); err != nil {
		return err
	}
	if run.Path != s.wfRel {
		return fmt.Errorf("DH-E-WEBAPP-5 [%s]: %s is a run of %q, not of %s", variant, link, run.Path, s.wfRel)
	}
	var jobs []klJob
	if m[2] != "" {
		var j klJob
		if err := s.gh.json(fmt.Sprintf("repos/%s/actions/jobs/%s", s.gh.repo, m[2]), &j); err != nil {
			return err
		}
		jobs = []klJob{j}
	} else {
		var list struct {
			Jobs []klJob `json:"jobs"`
		}
		if err := s.gh.json(fmt.Sprintf("repos/%s/actions/runs/%s/jobs?per_page=100", s.gh.repo, m[1]), &list); err != nil {
			return err
		}
		jobs = slices.DeleteFunc(list.Jobs, func(j klJob) bool { return klVariantOf(j) != variant })
	}
	if len(jobs) != 1 {
		return fmt.Errorf("DH-E-WEBAPP-5 [%s]: %s names %d %s jobs, want 1", variant, link, len(jobs), klRunners[variant])
	}
	if p := klJobProblem(jobs[0], klRunners[variant]); p != "" {
		return fmt.Errorf("DH-E-WEBAPP-5 [%s]: %s", variant, p)
	}
	return nil
}

// thenLive judges the live DH-S-22 record. It is written when the stage runs, after
// the DH-S-22 entry holds (M3-DEC-1), so while the record is absent the entry must
// refuse; once it exists its DH-E-WEBAPP-5 rows must be in the Stage 5.2 form, link
// passed hosted jobs of the lane, and leave ready with no DH-E-WEBAPP-5 blocker.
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
	if p := klRowProblems(src); len(p) != 0 {
		return fmt.Errorf("the live DH-S-22 record misses the Stage 5.2 form: %q", p)
	}
	for _, r := range klTable(src, "## Scenarios") {
		if r["scenario"] == "DH-E-WEBAPP-5" {
			if err := s.klVerifyLink(r["variant"], r["artifacts"]); err != nil {
				return err
			}
		}
	}
	_, stdout, _, err := klGate(s.repo, klReadyS22)
	if err != nil {
		return err
	}
	for _, b := range klBlockers(stdout) {
		if strings.Contains(b, "DH-E-WEBAPP-5") {
			return fmt.Errorf("ready DH-S-22 over the live record still blocks on DH-E-WEBAPP-5: %s", b)
		}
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
	blockers := klBlockers(s.stdout)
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
	ctx.Step(`^the latest completed hosted run of that workflow whose "([^"]*)" tree and workflow file equal this commit's$`, s.givenHostedRun)
	ctx.Step(`^its jobs, their steps and their logs are read from the GitHub API$`, s.whenReadHosted)
	ctx.Step(`^the run and both its jobs concluded success, each job on its own fresh GitHub-hosted "([^"]*)" or "([^"]*)" image with the runner's Chrome as DSH_BROWSER and no secret masked in its lane and control steps$`, s.thenHostedPassed)
	ctx.Step(`^in each job every lane test "([^"]*)" passed once and none skipped or failed, so no tripwire fired$`, s.thenHostedLane)
	ctx.Step(`^in each job each control build "([^"]*)" failed the lane with a failing TestLane test$`, s.thenHostedControls)
	ctx.Step(`^here, with DSH_BROWSER naming no browser, the lane fails on the browser preflight and skips nothing$`, s.thenNoBrowser)
	ctx.Step(`^where DSH_BROWSER is provided here, the lane passes on it and each control build fails it$`, s.thenProvided)
	ctx.Step(`^the two jobs' DH-E-WEBAPP-5 rows, each leg "([^"]*)", evidence "([^"]*)", result "([^"]*)" with the job's own run link, make "([^"]*)" exit 0 over the multi_browser tree$`, s.thenRowsReady)
	ctx.Step(`^either OS row alone leaves ready naming the other OS row as owed$`, s.thenEitherAlone)
	ctx.Step(`^the live DH-S-22 record, once it exists, holds Linux and Windows rows in that form whose run links are passed jobs of the lane workflow on their own OS and ready names no DH-E-WEBAPP-5 blocker; while it is absent the DH-S-22 entry refuses, so no record precedes it$`, s.thenLive)

	ctx.Step(`^the committed fixture tree "([^"]*)" whose DH-E-WEBAPP-5 obligation has only its "([^"]*)" variant row with leg "([^"]*)"$`, s.givenFixture)
	ctx.Step(`^"([^"]*)" runs over it$`, s.whenFixtureReady)
	ctx.Step(`^it exits 1 with one blocker naming the owed "([^"]*)" variant row of DH-E-WEBAPP-5 as missing$`, s.thenOwesVariant)
	ctx.Step(`^its exit code and stdout equal the "([^"]*)" DH-S-22 section of "([^"]*)"$`, s.thenGolden)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.thenFixtureUnchanged)
}

// klTestDeadline is go test's -timeout deadline, zero when there is none.
var klTestDeadline time.Time

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_keyless_lane_on_a_clean_runner(t *testing.T) {
	klTestDeadline, _ = t.Deadline()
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
