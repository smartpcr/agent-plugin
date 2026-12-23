//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The browser lane (P-47 part 3, P-62 (A1) (A2), P-76), the P-75 waivers and
// the lanediag commits (P-62 (B4) (B6), P-77 (1)) of Stage 3.12.

const (
	otgControl = "49422558522"
	otgWebPkg  = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	otgSide    = "TestLaneSidePanesSplit"
	otgHostile = "TestLaneS48HostilePreview"
)

// P-47 part 3's five fixture paths, sorted.
var otgFive = []string{
	".github/workflows/harness-browser-lane.yml",
	otgWeb + "lane_s48_sync_test.go",
	otgWeb + "lane_s48_views_test.go",
	otgWeb + "lane_test.go",
	otgWeb + "testdata/browser-lane.golden",
}

// P-76 (1)'s accepted tests and the failing line each may hold.
var otgAccepted = map[string]string{
	otgSide:    "lane_side_test.go:44: waited 1m0s for the new terminal's tab",
	otgHostile: "lane_s48_files_test.go:308: the page outside the preview changed",
}

type otgJob struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

type otgArtifact struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Expired   bool      `json:"expired"`
}

type otgEvent struct{ Action, Test, Package, Output string }

type otgBrowser struct {
	run, head, proof string
	attempts         int
	jobs             map[int][]otgJob
	arts             []otgArtifact
	names            []string
	proving          map[string]int // job -> the attempt read
	read             map[string]otgArtifact
	lanes            map[string][]otgEvent
	errs             map[string]error
	F                []string
	control          map[string]string // member of F -> the control run's artifact holding its line
	later            []string
	cases            map[string]string // later commit -> its P-62 (A2) case, "" when none
}

// otgPlatform is the browser-lane platform of a job or artifact name.
func otgPlatform(name string) string {
	switch {
	case strings.Contains(name, "ubuntu-latest"), name == "browser-lane-linux":
		return "linux"
	case strings.Contains(name, "windows-latest"), name == "browser-lane-windows":
		return "windows"
	}
	return ""
}

// otgPlatformRE matches the words a PR block may use for a platform.
var otgPlatformRE = map[string]*regexp.Regexp{
	"linux":   regexp.MustCompile(`(?i)linux|ubuntu`),
	"windows": regexp.MustCompile(`(?i)windows`),
}

func otgAttemptRE(n int) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`(?i)\battempt\s*#?%d\b`, n))
}

// otgLinesWith is the lines of a block that every regexp matches.
func otgLinesWith(blk string, res ...*regexp.Regexp) []string {
	var out []string
	for _, l := range strings.Split(blk, "\n") {
		ok := true
		for _, re := range res {
			ok = ok && re != nil && re.MatchString(l)
		}
		if ok {
			out = append(out, l)
		}
	}
	return out
}

func (b *otgBrowser) job(n int, name string) (otgJob, bool) {
	for _, j := range b.jobs[n] {
		if j.Name == name {
			return j, true
		}
	}
	return otgJob{}, false
}

func (s *otgSuite) five(c string) bool {
	ls, err := s.lines("diff", "--name-only", c+"~1", c)
	return err == nil && slices.Equal(ls, otgFive)
}

func (s *otgSuite) parents(c string) ([]string, error) {
	out, err := s.git("rev-list", "--parents", "-n", "1", c)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out)[1:], nil
}

func (s *otgSuite) cleanMerge(c string, ps []string) error {
	out, err := s.git("merge-tree", "--write-tree", ps[0], ps[1])
	if err != nil {
		return fmt.Errorf("merge-tree of %s's parents reports a conflict", c[:8])
	}
	tree, err := s.git("rev-parse", c+"^{tree}")
	tree = strings.TrimSpace(tree)
	if got := strings.SplitN(strings.TrimSpace(out), "\n", 2)[0]; err != nil || got != tree {
		return fmt.Errorf("merge-tree of %s's parents gives %s, its tree is %s", c[:8], got, tree)
	}
	return nil
}

func (s *otgSuite) ghJSON(v any, args ...string) error {
	fmt.Printf("    $ gh %s\n", strings.Join(args, " "))
	out, err := s.gh(args...)
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	return json.Unmarshal([]byte(out), v)
}

func (s *otgSuite) artifacts(run string) ([]otgArtifact, error) {
	var v struct {
		Artifacts []otgArtifact `json:"artifacts"`
	}
	err := s.ghJSON(&v, "api", "repos/"+s.slug+"/actions/runs/"+run+"/artifacts?per_page=100")
	return v.Artifacts, err
}

// laneJSON is the go test -json events of an artifact's lane.json.
func (s *otgSuite) laneJSON(id int64) ([]otgEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev, ok := s.lane[id]; ok {
		return ev, nil
	}
	api := fmt.Sprintf("repos/%s/actions/artifacts/%d/zip", s.slug, id)
	fmt.Printf("    $ gh api %s\n", api)
	out, err := s.gh("api", api)
	if err != nil {
		return nil, fmt.Errorf("fail (preflight: gh artifact %d): %v", id, err)
	}
	zr, err := zip.NewReader(bytes.NewReader([]byte(out)), int64(len(out)))
	if err != nil {
		return nil, fmt.Errorf("artifact %d is no zip: %v", id, err)
	}
	for _, f := range zr.File {
		if path.Base(f.Name) != "lane.json" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		var ev []otgEvent
		for i, l := range bytes.Split(data, []byte("\n")) {
			l = bytes.TrimSpace(l)
			if len(l) == 0 || l[0] != '{' {
				continue
			}
			var e otgEvent
			if err := json.Unmarshal(l, &e); err != nil {
				return nil, fmt.Errorf("artifact %d lane.json line %d: %v", id, i+1, err)
			}
			ev = append(ev, e)
		}
		s.lane[id] = ev
		return ev, nil
	}
	return nil, fmt.Errorf("artifact %d holds no lane.json", id)
}

// artifactOf is the lane artifact a job's attempt uploaded: the one of its
// image's name created while the job ran.
func otgArtifactOf(arts []otgArtifact, j otgJob) (otgArtifact, error) {
	want := "browser-lane-windows"
	if strings.Contains(j.Name, "ubuntu") {
		want = "browser-lane-linux"
	}
	var got []otgArtifact
	for _, a := range arts {
		if a.Name == want && !a.CreatedAt.Before(j.StartedAt) && !a.CreatedAt.After(j.CompletedAt.Add(2*time.Minute)) {
			got = append(got, a)
		}
	}
	if len(got) != 1 {
		return otgArtifact{}, fmt.Errorf("%d %s artifacts were created while %s ran (%s to %s)", len(got), want, j.Name, j.StartedAt, j.CompletedAt)
	}
	if got[0].Expired {
		return otgArtifact{}, fmt.Errorf("artifact %d of %s has expired", got[0].ID, j.Name)
	}
	return got[0], nil
}

func otgJoined(ev []otgEvent, test string) []string {
	var b strings.Builder
	for _, e := range ev {
		if e.Action == "output" && e.Test == test {
			b.WriteString(e.Output)
		}
	}
	return strings.Split(strings.ReplaceAll(b.String(), "\r\n", "\n"), "\n")
}

// otgCheckSuccess is P-47 part 3 (b): every TestLane test and subtest that ran
// passed, with LibreOffice, and no event skipped or failed.
func otgCheckSuccess(ev []otgEvent) error {
	ran, passed := map[string]bool{}, map[string]bool{}
	for _, e := range ev {
		switch e.Action {
		case "run":
			if strings.HasPrefix(e.Test, "TestLane") {
				ran[e.Test] = true
			}
		case "pass":
			passed[e.Test] = true
		case "skip", "fail":
			return fmt.Errorf("lane.json holds an %q event for %q", e.Action, e.Test)
		}
	}
	if len(ran) == 0 {
		return errors.New("lane.json runs no TestLane test")
	}
	for t := range ran {
		if !passed[t] {
			return fmt.Errorf("%s ran without a pass event", t)
		}
	}
	if !passed["TestLaneS48OfficePreview/with_LibreOffice"] {
		return errors.New("TestLaneS48OfficePreview/with_LibreOffice has no pass event")
	}
	return nil
}

// otgCheckP76 is P-76 (1) (i) to (iv) on an attempt's events; it returns F.
func otgCheckP76(ev []otgEvent) ([]string, error) {
	ran, passed := map[string]bool{}, map[string]bool{}
	var F []string
	pkg := 0
	for _, e := range ev {
		if strings.Contains(e.Output, "panic:") {
			return nil, fmt.Errorf("an output of %q holds panic:", e.Test)
		}
		switch e.Action {
		case "run":
			if strings.HasPrefix(e.Test, "TestLane") {
				ran[e.Test] = true
			}
		case "pass":
			passed[e.Test] = true
		case "skip":
			if strings.HasPrefix(e.Test, "TestLane") {
				return nil, fmt.Errorf("%s skipped", e.Test)
			}
		case "fail":
			if e.Test == "" {
				if e.Package != otgWebPkg {
					return nil, fmt.Errorf("package %s failed", e.Package)
				}
				pkg++
				continue
			}
			if _, ok := otgAccepted[e.Test]; !ok {
				return nil, fmt.Errorf("%s failed, which P-76 does not accept", e.Test)
			}
			if !slices.Contains(F, e.Test) {
				F = append(F, e.Test)
			}
		}
	}
	if len(F) == 0 {
		return nil, errors.New("neither accepted test failed: P-76 does not apply to a failed attempt")
	}
	if pkg != 1 {
		return nil, fmt.Errorf("%d package-level fail events for %s, want 1", pkg, otgWebPkg)
	}
	for t := range ran {
		if !passed[t] && !slices.Contains(F, t) {
			return nil, fmt.Errorf("%s ran without a pass event", t)
		}
	}
	// "An accepted test not in F must pass": a missing run event is no excuse.
	for t := range otgAccepted {
		if !slices.Contains(F, t) && !passed[t] {
			return nil, fmt.Errorf("%s is accepted but not in F, and has no pass event", t)
		}
	}
	if !passed["TestLaneS48OfficePreview/with_LibreOffice"] {
		return nil, errors.New("TestLaneS48OfficePreview/with_LibreOffice has no pass event")
	}
	slices.Sort(F)
	for _, t := range F {
		ls := otgJoined(ev, t)
		file, logLine := "lane_side_test.go:", "lane_side_test.go:29: lane dsh:"
		if t == otgHostile {
			file, logLine = "lane_s48_files_test.go:", "lane_s48_files_test.go:200: lane dsh:"
		}
		held := false
		for _, l := range ls {
			i := strings.Index(l, file)
			if i < 0 {
				continue
			}
			switch r := l[i:]; {
			case strings.HasPrefix(r, otgAccepted[t]):
				held = true
			case strings.HasPrefix(r, logLine):
			default:
				return nil, fmt.Errorf("%s's output holds %q", t, strings.TrimSpace(l))
			}
		}
		if !held {
			return nil, fmt.Errorf("%s's output lacks %q", t, otgAccepted[t])
		}
		if t == otgHostile {
			if err := otgSnapshots(ls); err != nil {
				return nil, err
			}
		}
	}
	return F, nil
}

// otgSnapshots is P-76 (1) (iv): after equals before with its one
// <dsh-notify data-island=""> given data-leading.
func otgSnapshots(ls []string) error {
	const ind = "        "
	bi, ai := -1, -1
	for i, l := range ls {
		if bi < 0 && strings.HasPrefix(l, ind+"before ") {
			bi = i
		} else if bi >= 0 && strings.HasPrefix(l, ind+"after  ") {
			ai = i
			break
		}
	}
	if bi < 0 || ai < 0 {
		return fmt.Errorf("%s's output holds no before and after snapshots", otgHostile)
	}
	before := []string{strings.TrimPrefix(ls[bi], ind+"before ")}
	for _, l := range ls[bi+1 : ai] {
		before = append(before, strings.TrimPrefix(l, ind))
	}
	after := []string{strings.TrimPrefix(ls[ai], ind+"after  ")}
	for _, l := range ls[ai+1:] {
		if !strings.HasPrefix(l, ind) {
			break
		}
		after = append(after, strings.TrimPrefix(l, ind))
	}
	const plain, leading = `<dsh-notify data-island="">`, `<dsh-notify data-island="" data-leading="">`
	b, a := strings.Join(before, "\n"), strings.Join(after, "\n")
	if strings.Count(b, plain) != 1 || strings.Count(a, leading) != 1 || strings.Replace(b, plain, leading, 1) != a {
		return fmt.Errorf("%s's after snapshot is not its before with the one %s given data-leading", otgHostile, plain)
	}
	return nil
}

// ---- The stage's UI passes the browser lane before it merges ----

func (st *otgState) browserRun() error {
	s := st.s
	if err := s.ready(); err != nil {
		return err
	}
	fp, err := s.lines("rev-list", "--first-parent", s.head)
	if err != nil {
		return err
	}
	var runs []struct {
		ID        int64     `json:"databaseId"`
		HeadSha   string    `json:"headSha"`
		CreatedAt time.Time `json:"createdAt"`
	}
	if err := s.ghJSON(&runs, "run", "list", "-R", s.slug, "--workflow", "harness-browser-lane.yml", "--branch", otgBranch,
		"--event", "workflow_dispatch", "--limit", "100", "--json", "databaseId,headSha,createdAt"); err != nil {
		return err
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
	for _, r := range runs {
		if !slices.Contains(fp, r.HeadSha) {
			continue
		}
		proof := ""
		if s.five(r.HeadSha) {
			proof = r.HeadSha
		} else if ps, _ := s.parents(r.HeadSha); len(ps) == 2 && s.five(ps[0]) {
			proof = ps[0]
		}
		if proof != "" {
			st.br = &otgBrowser{run: strconv.FormatInt(r.ID, 10), head: r.HeadSha, proof: proof}
			fmt.Printf("    run %s on %s; proof commit %s\n", st.br.run, r.HeadSha[:12], proof[:12])
			return nil
		}
	}
	return fmt.Errorf("no workflow_dispatch run of harness-browser-lane.yml on %s has a proof commit of the stage's first-parent history at its head", otgBranch)
}

func (st *otgState) browserRead(b *otgBrowser) error {
	s := st.s
	if b == nil {
		return errors.New("no run to read")
	}
	var run struct {
		Attempt int `json:"run_attempt"`
	}
	if err := s.ghJSON(&run, "api", "repos/"+s.slug+"/actions/runs/"+b.run); err != nil {
		return err
	}
	b.attempts, b.jobs = run.Attempt, map[int][]otgJob{}
	for n := 1; n <= b.attempts; n++ {
		var v struct {
			Jobs []otgJob `json:"jobs"`
		}
		if err := s.ghJSON(&v, "api", fmt.Sprintf("repos/%s/actions/runs/%s/attempts/%d/jobs?per_page=100", s.slug, b.run, n)); err != nil {
			return err
		}
		b.jobs[n] = v.Jobs
	}
	var err error
	if b.arts, err = s.artifacts(b.run); err != nil {
		return err
	}
	b.proving, b.read, b.lanes, b.errs = map[string]int{}, map[string]otgArtifact{}, map[string][]otgEvent{}, map[string]error{}
	for n := 1; n <= b.attempts; n++ {
		for _, j := range b.jobs[n] {
			if !slices.Contains(b.names, j.Name) {
				b.names = append(b.names, j.Name)
			}
		}
	}
	slices.Sort(b.names)
	for _, name := range b.names {
		n := 0
		for k := 1; k <= min(3, b.attempts) && n == 0; k++ {
			if j, ok := b.job(k, name); ok && j.Conclusion == "success" {
				n = k
			}
		}
		if n == 0 {
			n = 3
		}
		j, ok := b.job(n, name)
		if !ok {
			b.errs[name] = fmt.Errorf("%s has no success and no attempt %d (the run has %d)", name, n, b.attempts)
			continue
		}
		a, err := otgArtifactOf(b.arts, j)
		if err == nil {
			b.read[name] = a
			b.lanes[name], err = s.laneJSON(a.ID)
		}
		b.proving[name], b.errs[name] = n, err
		fmt.Printf("    %s: attempt %d (%s), artifact %d\n", name, n, j.Conclusion, a.ID)
	}
	return nil
}

// browserJobs requires both platform jobs in every attempt, each read from
// the artifact its own platform uploaded.
func (st *otgState) browserJobs(b *otgBrowser) error {
	var bad []string
	for n := 1; n <= b.attempts; n++ {
		var ps []string
		for _, j := range b.jobs[n] {
			ps = append(ps, otgPlatform(j.Name))
		}
		slices.Sort(ps)
		if !slices.Equal(ps, []string{"linux", "windows"}) {
			bad = append(bad, fmt.Sprintf("attempt %d's jobs are on %v, want one ubuntu-latest and one windows-latest", n, ps))
		}
	}
	if len(b.names) != 2 {
		bad = append(bad, fmt.Sprintf("the run's attempts name %d jobs %v, want 2", len(b.names), b.names))
	}
	for _, name := range b.names {
		a, ok := b.read[name]
		switch {
		case !ok:
			bad = append(bad, fmt.Sprintf("%s has no artifact read: %v", name, b.errs[name]))
		case otgPlatform(a.Name) != otgPlatform(name):
			bad = append(bad, fmt.Sprintf("%s was read from artifact %d %s", name, a.ID, a.Name))
		default:
			fmt.Printf("    %s: attempt %d, artifact %d %s\n", name, b.proving[name], a.ID, a.Name)
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("run %s does not hold both platform jobs\n%s", b.run, strings.Join(bad, "\n"))
	}
	return nil
}

func (st *otgState) browserHead(b *otgBrowser) error {
	if b.head == b.proof {
		fmt.Printf("    the run's head is the proof commit %s\n", b.proof[:12])
		return nil
	}
	ps, err := st.s.parents(b.head)
	if err != nil || len(ps) != 2 || ps[0] != b.proof {
		return fmt.Errorf("the run's head %s is neither the proof commit nor a merge on top of it", b.head[:12])
	}
	return st.s.cleanMerge(b.head, ps)
}

func (st *otgState) proofDiff() error {
	s, p := st.s, st.br.proof
	if !s.five(p) {
		ls, _ := s.lines("diff", "--name-only", p+"~1", p)
		return fmt.Errorf("the proof commit %s changes %v, want exactly %v", p[:12], ls, otgFive)
	}
	for _, f := range otgFive[1:4] {
		d1, err := s.git("diff", "-U0", p+"~1", p, "--", f)
		if err != nil {
			return err
		}
		d2, err := s.git("diff", "-U0", otgOpBase, otgOp, "--", f)
		if err != nil {
			return err
		}
		a1, r1 := otgDiffLines(d1)
		a2, r2 := otgDiffLines(d2)
		if !slices.Equal(a1, a2) || !slices.Equal(r1, r2) {
			return fmt.Errorf("the proof commit's hunks of %s differ from %s's", path.Base(f), otgOp)
		}
	}
	return nil
}

func (st *otgState) jobsProved(b *otgBrowser) error {
	if len(b.names) == 0 {
		return fmt.Errorf("run %s has no jobs", b.run)
	}
	var errs []string
	for _, name := range b.names {
		if err := b.errs[name]; err != nil {
			errs = append(errs, name+": "+err.Error())
			continue
		}
		n, ev := b.proving[name], b.lanes[name]
		if j, _ := b.job(n, name); j.Conclusion == "success" {
			if err := otgCheckSuccess(ev); err != nil {
				errs = append(errs, fmt.Sprintf("%s attempt %d: %v", name, n, err))
			} else {
				fmt.Printf("    %s: success in attempt %d, every TestLane test passed\n", name, n)
			}
			continue
		} else if j.Conclusion != "failure" || b.attempts != 3 {
			errs = append(errs, fmt.Sprintf("%s: no success by attempt 3, and attempt 3 is %q of %d attempts, not a P-76 proving attempt", name, j.Conclusion, b.attempts))
			continue
		}
		F, err := otgCheckP76(ev)
		var control map[string]string
		if err == nil {
			control, err = st.s.controlHolds(F)
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s attempt 3: %v", name, err))
			continue
		}
		fmt.Printf("    %s: P-76 proving attempt 3 (failure), F = %v\n", name, F)
		if b.control == nil {
			b.control = map[string]string{}
		}
		for _, t := range F {
			if !slices.Contains(b.F, t) {
				b.F = append(b.F, t)
			}
			b.control[t] = control[t]
		}
	}
	if len(errs) != 0 {
		return fmt.Errorf("%d of %d jobs of run %s are not proved\n%s", len(errs), len(b.names), b.run, strings.Join(errs, "\n"))
	}
	return nil
}

// controlHolds finds each member of F's failing line in a job of the control
// run; it returns the artifact name of that job for each.
func (s *otgSuite) controlHolds(F []string) (map[string]string, error) {
	arts, err := s.artifacts(otgControl)
	if err != nil {
		return nil, err
	}
	held := map[string]string{}
	for _, t := range F {
		found := ""
		for _, a := range arts {
			if otgPlatform(a.Name) == "" || found != "" {
				continue
			}
			ev, err := s.laneJSON(a.ID)
			if err != nil {
				return nil, err
			}
			for _, l := range otgJoined(ev, t) {
				if strings.Contains(l, otgAccepted[t]) {
					found = a.Name
					held[t] = a.Name
					fmt.Printf("    control run %s %s artifact %d holds %s's line\n", otgControl, a.Name, a.ID, t)
					break
				}
			}
		}
		if found == "" {
			return nil, fmt.Errorf("no job of control run %s holds %s's line %q", otgControl, t, otgAccepted[t])
		}
	}
	return held, nil
}

func (st *otgState) noFixtures() error {
	a, err := st.s.stageDiff()
	if err != nil {
		return err
	}
	if in := otgMinus(otgFive, otgMinus(otgFive, a)); len(in) != 0 {
		return fmt.Errorf("the stage's diff lists %v", in)
	}
	return nil
}

func (st *otgState) laterCommits() error {
	s, b := st.s, st.br
	ls, err := s.lines("rev-list", "--first-parent", "--parents", b.proof+".."+s.head)
	if err != nil {
		return err
	}
	slices.Reverse(ls)
	reverts := 0
	b.cases = map[string]string{}
	var bad []string
	for _, l := range ls {
		f := strings.Fields(l)
		c := f[0]
		b.later = append(b.later, c)
		if otgIsReviewFix(s.pr, c) {
			// P-80 (2): Forge's review fixes change the lane's surface and
			// void this proof; they are history, proved by the re-proof.
			b.cases[c] = otgReviewCase
			fmt.Printf("    %s %s\n", c[:8], otgReviewCase)
			continue
		}
		cs, err := s.commitCase(c, f[1:], b.proof, &reverts)
		b.cases[c] = cs
		if err != nil {
			bad = append(bad, c[:8]+" "+err.Error())
			fmt.Printf("    %s fits no case\n", c[:8])
			continue
		}
		fmt.Printf("    %s %s\n", c[:8], cs)
	}
	// The proof commit adds the five fixture paths and the stage's diff lists
	// none, so exactly one revert takes them out.
	if reverts != 1 {
		bad = append(bad, fmt.Sprintf("%d reverts of the five fixture paths after the proof commit, want exactly 1", reverts))
	}
	if s.pr == otgPR746 {
		for _, r := range otgReviewFixes {
			if !slices.ContainsFunc(b.later, func(c string) bool { return strings.HasPrefix(c, r) }) {
				bad = append(bad, fmt.Sprintf("review fix %s is not after the proof commit", r))
			}
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("the %d commits after the proof commit %s do not fit P-62 (A2)'s cases\n%s", len(ls), b.proof[:8], strings.Join(bad, "\n"))
	}
	return nil
}

// otgRepairPath is P-62 (A2)'s fourth case for one path.
func otgRepairPath(p string) bool {
	return strings.HasPrefix(p, "tools/harness-gate/") || p == "src/go/loader/loader_test.go" || otgPkgTest(p, otgP61, otgP69, otgP77)
}

func (s *otgSuite) commitCase(c string, ps []string, proof string, reverts *int) (string, error) {
	if len(ps) == 2 {
		if err := s.cleanMerge(c, ps); err != nil {
			return "", err
		}
		return "a clean Forge merge", nil
	}
	if len(ps) != 1 {
		return "", fmt.Errorf("has %d parents", len(ps))
	}
	ns, err := s.lines("diff", "-M", "--name-status", c+"~1", c)
	if err != nil {
		return "", err
	}
	if s.five(c) {
		if ls, _ := s.lines(append([]string{"diff", "--name-only", proof + "~1", c, "--"}, otgFive...)...); len(ls) == 0 {
			if *reverts++; *reverts > 1 {
				return "", errors.New("is a second revert of the fixture paths")
			}
			return "the revert", nil
		}
	}
	records, repair := true, true
	var names []string
	for _, l := range ns {
		f := strings.Split(l, "\t")
		paths := f[1:]
		names = append(names, paths[len(paths)-1])
		for _, p := range paths {
			records = records && strings.HasPrefix(p, otgRecords) && (f[0] == "A" || f[0][0] == 'R')
		}
		pair := len(paths) == 2 && slices.Contains(otgRenames, [2]string{paths[0], paths[1]})
		for _, p := range paths {
			repair = repair && (pair || otgRepairPath(p))
		}
	}
	switch {
	case len(ns) == 0:
		return "", errors.New("changes nothing")
	case records:
		return "a records commit", nil
	case repair:
		return "a gate and test repair commit", nil
	}
	if _, err := s.p75Shape(c); err == nil {
		return "a P-75 commit", nil
	}
	return "", fmt.Errorf("touches %s", strings.Join(names, ", "))
}

// otgReviewCase is P-80 (2)'s case for PR #746's review-fix commits.
const otgReviewCase = "review fix (P-80)"

// otgCaseRE is the word a PR block uses for each P-62 (A2) case.
var otgCaseRE = map[string]*regexp.Regexp{
	"a clean Forge merge":           regexp.MustCompile(`(?i)\bmerge`),
	"the revert":                    regexp.MustCompile(`(?i)\brevert`),
	"a records commit":              regexp.MustCompile(`(?i)\brecords?\b`),
	"a gate and test repair commit": regexp.MustCompile(`(?i)\brepair|tools/harness-gate|\btests?\b`),
	"a P-75 commit":                 regexp.MustCompile(`P-75`),
	otgReviewCase:                   regexp.MustCompile(`(?i)review fix \(P-80\)`),
}

// otgPRRun is P-80 (2) (b)'s pull_request run of PR #746's head.
const otgPRRun = "49558727600"

// otgReTitle is the title of P-80 (2) (b)'s re-proof block.
const otgReTitle = "Re-proof on 228ddd58 (P-80)"

// otgTopBlocks is the titles of the blocks the stage adds to its PR.
var otgTopBlocks = []string{"For the review crew", "Browser lane (P-47)", otgReTitle, "Main's findings (P-75)"}

var otgHeadRE = regexp.MustCompile(`^(#+\s|\*{1,2}[^*]+\*{1,2}:?\s*$)`)

// otgSection is the body from the heading line holding title up to the next
// heading line holding another of stops, sub-blocks included.
func otgSection(body, title string, stops ...string) (string, bool) {
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range ls {
		if !strings.Contains(l, title) || !otgHeadRE.MatchString(strings.TrimSpace(l)) {
			continue
		}
		out := []string{l}
		for _, n := range ls[i+1:] {
			if otgHeadRE.MatchString(strings.TrimSpace(n)) && slices.ContainsFunc(stops, func(t string) bool { return t != title && strings.Contains(n, t) }) {
				break
			}
			out = append(out, n)
		}
		return strings.Join(out, "\n"), true
	}
	return "", false
}

// otgFailed is the tests and subtests with a fail event.
func otgFailed(ev []otgEvent) []string {
	var out []string
	for _, e := range ev {
		if e.Action == "fail" && e.Test != "" && !slices.Contains(out, e.Test) {
			out = append(out, e.Test)
		}
	}
	return out
}

// attemptsMissing is what blk does not say of b's attempts: each attempt,
// each failed job of it with its failed tests on one line, and each job's
// proving attempt with its conclusion and, when versions is given, its
// LibreOffice --version line.
func (s *otgSuite) attemptsMissing(blk string, b *otgBrowser, versions map[string]string) ([]string, error) {
	var miss []string
	for n := 1; n <= b.attempts; n++ {
		at := otgAttemptRE(n)
		if len(otgLinesWith(blk, at)) == 0 {
			miss = append(miss, fmt.Sprintf("attempt %d", n))
			continue
		}
		for _, j := range b.jobs[n] {
			if j.Conclusion != "failure" {
				continue
			}
			p := otgPlatform(j.Name)
			ls := strings.Join(otgLinesWith(blk, at, otgPlatformRE[p]), "\n")
			if ls == "" {
				miss = append(miss, fmt.Sprintf("attempt %d's failed %s job", n, p))
				continue
			}
			a, err := otgArtifactOf(b.arts, j)
			if err != nil {
				return nil, err
			}
			ev, err := s.laneJSON(a.ID)
			if err != nil {
				return nil, err
			}
			for _, t := range otgFailed(ev) {
				if !strings.Contains(ls, t) {
					miss = append(miss, fmt.Sprintf("%s beside attempt %d's %s job", t, n, p))
				}
			}
		}
	}
	for _, name := range b.names {
		n, p := b.proving[name], otgPlatform(name)
		j, _ := b.job(n, name)
		res := []*regexp.Regexp{otgAttemptRE(n), otgPlatformRE[p], regexp.MustCompile(`(?i)\b` + j.Conclusion + `\b`)}
		what := fmt.Sprintf("the %s job read from attempt %d (%s)", p, n, j.Conclusion)
		if versions != nil {
			res = append(res, regexp.MustCompile(regexp.QuoteMeta(versions[name])))
			what += fmt.Sprintf(" with %q", versions[name])
		}
		if len(otgLinesWith(blk, res...)) == 0 {
			miss = append(miss, what+" on one line")
		}
	}
	return miss, nil
}

// otgAcceptedMissing is what a *Accepted main failures (P-76)* block does
// not say of b's accepted failures.
func otgAcceptedMissing(pb string, ok bool, b *otgBrowser) []string {
	if len(b.F) == 0 {
		return nil
	}
	if !ok {
		return []string{"the *Accepted main failures (P-76)* block"}
	}
	var miss []string
	for _, t := range b.F {
		p := otgPlatform(b.control[t])
		if len(otgLinesWith(pb, regexp.MustCompile(regexp.QuoteMeta(t)), regexp.MustCompile(otgControl), otgPlatformRE[p])) == 0 {
			miss = append(miss, fmt.Sprintf("P-76's %s with control run %s's %s job on one line", t, otgControl, p))
		}
	}
	return miss
}

// browserBlock reads the *Browser lane (P-47)* block line by line: a fact
// counts only when one line names it with what it belongs to.
func (st *otgState) browserBlock() error {
	s, b := st.s, st.br
	body, err := s.prBody()
	if err != nil {
		return err
	}
	blk, ok := otgBlock(body, "Browser lane (P-47)")
	if !ok {
		return fmt.Errorf("PR #%d's description has no *Browser lane (P-47)* block", s.pr)
	}
	sec, ok := otgSection(body, "Browser lane (P-47)", otgTopBlocks...)
	if !ok {
		sec = blk
	}
	var miss []string
	if !strings.Contains(blk, b.run) {
		miss = append(miss, "run "+b.run)
	}
	m, err := s.attemptsMissing(blk, b, nil)
	if err != nil {
		return err
	}
	miss = append(miss, m...)
	for _, c := range b.later {
		cs := b.cases[c]
		switch {
		case cs == "":
			miss = append(miss, fmt.Sprintf("a P-62 (A2) case for commit %s, which fits none", c[:8]))
		case len(otgLinesWith(sec, regexp.MustCompile(c[:7]), otgCaseRE[cs])) == 0:
			miss = append(miss, fmt.Sprintf("commit %s as %s", c[:8], cs))
		}
	}
	pb, ok := otgBlock(sec, "Accepted main failures (P-76)")
	miss = append(miss, otgAcceptedMissing(pb, ok, b)...)
	if s.pr == otgPR746 {
		m, err := s.prRunMissing(sec)
		if err != nil {
			return err
		}
		miss = append(miss, m...)
	}
	if len(miss) != 0 {
		return fmt.Errorf("the *Browser lane (P-47)* block does not name %s", strings.Join(miss, ", "))
	}
	return nil
}

// prRunMissing is what the block does not say of the PR head's pull_request
// run: the run, and each failed job's failed tests on a line with the run
// and the job's platform (P-80 (2) (b)).
func (s *otgSuite) prRunMissing(sec string) ([]string, error) {
	var run struct {
		Event   string `json:"event"`
		HeadSha string `json:"head_sha"`
		Path    string `json:"path"`
		Attempt int    `json:"run_attempt"`
	}
	if err := s.ghJSON(&run, "api", "repos/"+s.slug+"/actions/runs/"+otgPRRun); err != nil {
		return nil, err
	}
	if run.Event != "pull_request" || run.HeadSha != s.head || !strings.HasSuffix(run.Path, "harness-browser-lane.yml") {
		return nil, fmt.Errorf("run %s is a %s run of %s on %.12s, not PR #%d head %.12s's pull_request run of harness-browser-lane.yml", otgPRRun, run.Event, run.Path, run.HeadSha, s.pr, s.head)
	}
	var v struct {
		Jobs []otgJob `json:"jobs"`
	}
	if err := s.ghJSON(&v, "api", fmt.Sprintf("repos/%s/actions/runs/%s/attempts/%d/jobs?per_page=100", s.slug, otgPRRun, run.Attempt)); err != nil {
		return nil, err
	}
	arts, err := s.artifacts(otgPRRun)
	if err != nil {
		return nil, err
	}
	var miss []string
	if len(otgLinesWith(sec, regexp.MustCompile(otgPRRun), regexp.MustCompile(`pull_request`))) == 0 {
		miss = append(miss, fmt.Sprintf("run %s as the PR head's pull_request run on one line", otgPRRun))
	}
	for _, j := range v.Jobs {
		if j.Conclusion == "success" {
			continue
		}
		p := otgPlatform(j.Name)
		a, err := otgArtifactOf(arts, j)
		if err != nil {
			return nil, err
		}
		ev, err := s.laneJSON(a.ID)
		if err != nil {
			return nil, err
		}
		failed := otgFailed(ev)
		fmt.Printf("    run %s %s job (%s): %v\n", otgPRRun, p, j.Conclusion, failed)
		ls := strings.Join(otgLinesWith(sec, regexp.MustCompile(otgPRRun), otgPlatformRE[p]), "\n")
		if ls == "" {
			miss = append(miss, fmt.Sprintf("run %s's failed %s job", otgPRRun, p))
			continue
		}
		for _, t := range failed {
			if !strings.Contains(ls, t) {
				miss = append(miss, fmt.Sprintf("%s beside run %s's %s job", t, otgPRRun, p))
			}
		}
	}
	return miss, nil
}

// ---- P-80 (2): the re-proof on the e2e branch ----

func otgSuiteOrDocs(p string) bool {
	return strings.HasPrefix(p, "src/harness/test/e2e/") || strings.HasPrefix(p, "docs/")
}

var otgE2E struct {
	once sync.Once
	head string
	err  error
}

// e2eHead fetches the e2e branch as refs/remotes/origin/<branch> and returns
// its head. The re-proof is read there, never on the checkout's HEAD, which
// may be main, another stage's branch or a PR merge ref.
func (s *otgSuite) e2eHead() (string, error) {
	otgE2E.once.Do(func() {
		ref := "refs/remotes/origin/" + otgE2EBranch
		fmt.Printf("    $ git fetch origin %s\n", otgE2EBranch)
		if _, err := s.git("fetch", "-q", "origin", "+refs/heads/"+otgE2EBranch+":"+ref); err != nil {
			otgE2E.err = fmt.Errorf("fail (preflight: e2e branch %s): %v", otgE2EBranch, err)
			return
		}
		otgE2E.head, otgE2E.err = s.rev(ref)
	})
	return otgE2E.head, otgE2E.err
}

func (st *otgState) reSection() (string, error) {
	body, err := st.s.prBody()
	if err != nil {
		return "", err
	}
	sec, ok := otgSection(body, otgReTitle, otgTopBlocks...)
	if !ok {
		return "", fmt.Errorf("PR #%d's description has no *%s* block", st.s.pr, otgReTitle)
	}
	return sec, nil
}

// reproofNamed reads R and its run from the block: R is a commit of the
// fetched e2e branch head's first-parent history since the squash whose diff
// is the proof commit's,
// and the run is a workflow_dispatch run of the lane on the e2e branch.
func (st *otgState) reproofNamed() error {
	s := st.s
	if err := s.ready(); err != nil {
		return err
	}
	sec, err := st.reSection()
	if err != nil {
		return err
	}
	head, err := s.e2eHead()
	if err != nil {
		return err
	}
	fp, err := s.lines("rev-list", "--first-parent", otgSquash+".."+head)
	if err != nil {
		return err
	}
	want, err := s.git("diff", otgProof0+"~1", otgProof0)
	if err != nil {
		return err
	}
	hex := regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	for _, l := range otgLinesWith(sec, regexp.MustCompile(`(?i)re-proof commit`)) {
		for _, h := range hex.FindAllString(l, -1) {
			c, err := s.rev(h)
			if err != nil || !slices.Contains(fp, c) {
				continue
			}
			if d, err := s.git("diff", c+"~1", c); err == nil && d == want {
				st.R = c
				break
			}
		}
		if st.R != "" {
			break
		}
	}
	if st.R == "" {
		return fmt.Errorf("no re-proof commit line of the block names a commit of %s head %.12s's first-parent history since %s whose diff equals git diff %s~1 %s", otgE2EBranch, head, otgSquash, otgProof0, otgProof0)
	}
	fmt.Printf("    re-proof commit R %.12s; %s head %.12s\n", st.R, otgE2EBranch, head)
	for _, l := range otgLinesWith(sec, regexp.MustCompile(`(?i)\brun\b`)) {
		for _, id := range regexp.MustCompile(`\b\d{9,}\b`).FindAllString(l, -1) {
			var r struct {
				Event      string `json:"event"`
				HeadSha    string `json:"head_sha"`
				HeadBranch string `json:"head_branch"`
				Path       string `json:"path"`
			}
			if err := s.ghJSON(&r, "api", "repos/"+s.slug+"/actions/runs/"+id); err != nil {
				continue
			}
			if r.Event != "workflow_dispatch" || r.HeadBranch != otgE2EBranch || !strings.HasSuffix(r.Path, "harness-browser-lane.yml") {
				continue
			}
			st.re = &otgBrowser{run: id, head: r.HeadSha, proof: st.R}
			fmt.Printf("    run %s, dispatched on %s at %.12s\n", id, otgE2EBranch, r.HeadSha)
			return nil
		}
	}
	return fmt.Errorf("no run line of the block names a workflow_dispatch run of harness-browser-lane.yml on %s", otgE2EBranch)
}

// reproofBase checks R's parent: it holds the squash, and every commit of
// its first-parent history since the squash is main's own, a clean Forge
// merge of main, or touches only the suites and docs.
func (st *otgState) reproofBase() error {
	s, R := st.s, st.R
	if _, err := s.git("merge-base", "--is-ancestor", otgSquash, R+"~1"); err != nil {
		return fmt.Errorf("git merge-base --is-ancestor %s R~1 exits nonzero: R~1 does not hold the squash", otgSquash)
	}
	ls, err := s.lines("rev-list", "--first-parent", "--parents", otgSquash+".."+R+"~1")
	if err != nil {
		return err
	}
	var bad []string
	for _, l := range ls {
		f := strings.Fields(l)
		c, ps := f[0], f[1:]
		if _, err := s.git("merge-base", "--is-ancestor", c, "origin/main"); err == nil {
			continue
		}
		switch len(ps) {
		case 2:
			if err := s.cleanMerge(c, ps); err != nil {
				bad = append(bad, err.Error())
			} else if _, err := s.git("merge-base", "--is-ancestor", ps[1], "origin/main"); err != nil {
				bad = append(bad, fmt.Sprintf("%s merges %.8s, which main does not hold", c[:8], ps[1]))
			}
		case 1:
			ns, err := s.lines("diff", "--name-only", c+"~1", c)
			if err != nil {
				return err
			}
			for _, p := range ns {
				if !otgSuiteOrDocs(p) {
					bad = append(bad, fmt.Sprintf("%s touches %s", c[:8], p))
				}
			}
		default:
			bad = append(bad, fmt.Sprintf("%s has %d parents", c[:8], len(ps)))
		}
	}
	names, err := s.lines("diff", "--name-only", otgSquash, R+"~1")
	if err != nil {
		return err
	}
	if len(bad) != 0 {
		return fmt.Errorf("git diff --name-only %s R~1 holds paths neither under src/harness/test/e2e/ or docs/ nor from main\n%s", otgSquash, strings.Join(bad, "\n"))
	}
	fmt.Printf("    R~1 holds %s; its %d paths since are the suites', docs or main's\n", otgSquash, len(names))
	return nil
}

// reproofAfter checks the commits after R: exactly one revert of R, clean
// Forge merges and suite-only commits; the branch's diff holds none of the
// five fixture paths.
func (st *otgState) reproofAfter() error {
	s, R := st.s, st.R
	head, err := s.e2eHead()
	if err != nil {
		return err
	}
	ls, err := s.lines("rev-list", "--first-parent", "--parents", R+".."+head)
	if err != nil {
		return err
	}
	slices.Reverse(ls)
	st.reRevert = ""
	var bad []string
	for _, l := range ls {
		f := strings.Fields(l)
		c, ps := f[0], f[1:]
		switch {
		case len(ps) == 2:
			if err := s.cleanMerge(c, ps); err != nil {
				bad = append(bad, err.Error())
				continue
			}
			fmt.Printf("    %s a clean Forge merge\n", c[:8])
		case len(ps) == 1 && s.five(c):
			d, err := s.lines(append([]string{"diff", "--name-only", R + "~1", c, "--"}, otgFive...)...)
			switch {
			case err != nil:
				return err
			case len(d) != 0:
				bad = append(bad, fmt.Sprintf("%s changes the five fixture paths but leaves %v unlike R~1", c[:8], d))
			case st.reRevert != "":
				bad = append(bad, fmt.Sprintf("%s is a second revert of R after %.8s", c[:8], st.reRevert))
			default:
				st.reRevert = c
				fmt.Printf("    %s the revert of R\n", c[:8])
			}
		case len(ps) == 1:
			ns, err := s.lines("diff", "--name-only", c+"~1", c)
			if err != nil {
				return err
			}
			for _, p := range ns {
				if !otgSuiteOrDocs(p) {
					bad = append(bad, fmt.Sprintf("%s touches %s", c[:8], p))
				}
			}
		default:
			bad = append(bad, fmt.Sprintf("%s has %d parents", c[:8], len(ps)))
		}
	}
	if st.reRevert == "" {
		bad = append(bad, "no commit after R reverts it")
	}
	in, err := s.lines(append([]string{"diff", "--name-only", "origin/main..." + head, "--"}, otgFive...)...)
	if err != nil {
		return err
	}
	if len(in) != 0 {
		bad = append(bad, fmt.Sprintf("git diff --name-only origin/main...%s (%s) lists %v", head[:12], otgE2EBranch, in))
	}
	if len(bad) != 0 {
		return fmt.Errorf("the %d commits after R %.8s do not fit P-80 (2)\n%s", len(ls), R, strings.Join(bad, "\n"))
	}
	return nil
}

// officeVersion is the LibreOffice --version line of a job's log.
func (s *otgSuite) officeVersion(id int64) (string, error) {
	api := fmt.Sprintf("repos/%s/actions/jobs/%d/logs", s.slug, id)
	fmt.Printf("    $ gh api --allow-escape-sequences %s\n", api)
	out, err := s.gh("api", "--allow-escape-sequences", api)
	if err != nil {
		return "", fmt.Errorf("fail (preflight: gh job log %d): %v", id, err)
	}
	strip := regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z |\x1b\[[0-9;]*m`)
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(strip.ReplaceAllString(l, "")); regexp.MustCompile(`^LibreOffice \d`).MatchString(l) {
			return l, nil
		}
	}
	return "", fmt.Errorf("job %d's log holds no LibreOffice --version line", id)
}

// reproofBlock reads the re-proof block line by line.
func (st *otgState) reproofBlock() error {
	s, b := st.s, st.re
	sec, err := st.reSection()
	if err != nil {
		return err
	}
	var miss []string
	if len(otgLinesWith(sec, regexp.MustCompile(`(?i)re-proof commit`), regexp.MustCompile(st.R[:7]))) == 0 {
		miss = append(miss, "R "+st.R[:8]+" on a re-proof commit line")
	}
	if st.reRevert == "" || len(otgLinesWith(sec, regexp.MustCompile(`(?i)\brevert`), regexp.MustCompile(st.reRevert[:7]))) == 0 {
		miss = append(miss, "R's revert on a revert line")
	}
	if len(otgLinesWith(sec, regexp.MustCompile(b.run), regexp.MustCompile(b.head[:7]))) == 0 {
		miss = append(miss, fmt.Sprintf("run %s with its head SHA %.8s on one line", b.run, b.head))
	}
	versions := map[string]string{}
	for _, name := range b.names {
		j, ok := b.job(b.proving[name], name)
		if !ok {
			return fmt.Errorf("%s has no attempt %d", name, b.proving[name])
		}
		v, err := s.officeVersion(j.ID)
		if err != nil {
			return err
		}
		versions[name] = v
		fmt.Printf("    %s attempt %d: %s\n", name, b.proving[name], v)
	}
	m, err := s.attemptsMissing(sec, b, versions)
	if err != nil {
		return err
	}
	miss = append(miss, m...)
	pb, ok := otgBlock(sec, "Accepted main failures (P-76)")
	miss = append(miss, otgAcceptedMissing(pb, ok, b)...)
	if len(miss) != 0 {
		return fmt.Errorf("the *%s* block does not name %s", otgReTitle, strings.Join(miss, ", "))
	}
	return nil
}

// ---- P-75's waivers ----

type otgLint struct {
	file       string
	line       int
	text, next string
}

// p75Shape is P-62 (A2)'s P-75 case: the commit removes no .go line, adds to
// .go files under src/harness/ only //lint:ignore lines and touches nothing
// else outside docs/reference/. It returns the added lines.
func (s *otgSuite) p75Shape(c string) ([]otgLint, error) {
	d, err := s.git("diff", "-U0", c+"~1", c)
	if err != nil {
		return nil, err
	}
	hunk := regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	ignore := regexp.MustCompile(`^[ \t]*//lint:ignore `)
	var lints []otgLint
	file, nl, header := "", 0, false
	for _, l := range strings.Split(d, "\n") {
		l = strings.TrimSuffix(l, "\r")
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, header = l[strings.LastIndex(l, " b/")+3:], true
			if strings.HasSuffix(file, ".go") && !strings.HasPrefix(file, "src/harness/") || !strings.HasSuffix(file, ".go") && !strings.HasPrefix(file, "docs/reference/") {
				return nil, fmt.Errorf("touches %s", file)
			}
		case strings.HasPrefix(l, "@@"):
			m := hunk.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("unreadable hunk %q", l)
			}
			nl, _ = strconv.Atoi(m[1])
			header = false
		case header || !strings.HasSuffix(file, ".go"):
		case strings.HasPrefix(l, "+"):
			if !ignore.MatchString(l[1:]) {
				return nil, fmt.Errorf("adds %q to %s", strings.TrimSpace(l[1:]), file)
			}
			lints = append(lints, otgLint{file: file, line: nl, text: strings.TrimSpace(l[1:])})
			nl++
		case strings.HasPrefix(l, "-"):
			return nil, fmt.Errorf("removes %q from %s", strings.TrimSpace(l[1:]), file)
		}
	}
	return lints, nil
}

// p75Listed is the commits the PR's *Main's findings (P-75)* block lists:
// each hex token of it that names a commit of the stage (P-80 (2) (c)).
func (st *otgState) p75Listed() ([]string, error) {
	s := st.s
	body, err := s.prBody()
	if err != nil {
		return nil, err
	}
	blk, ok := otgBlock(body, "Main's findings (P-75)")
	if !ok {
		return nil, fmt.Errorf("PR #%d's description has no *Main's findings (P-75)* block, so it lists no P-75 commit", s.pr)
	}
	stage, err := s.lines("rev-list", "origin/main.."+s.head)
	if err != nil {
		return nil, err
	}
	var cs []string
	for _, h := range regexp.MustCompile(`\b[0-9a-f]{7,40}\b`).FindAllString(blk, -1) {
		if c, err := s.rev(h); err == nil && slices.Contains(stage, c) && !slices.Contains(cs, c) {
			cs = append(cs, c)
		}
	}
	if len(cs) == 0 {
		return nil, errors.New("the *Main's findings (P-75)* block lists no commit of the stage")
	}
	return cs, nil
}

// p75Log requires git log's lint:ignore commits to be exactly the listed ones.
func (st *otgState) p75Log() error {
	s := st.s
	listed, err := st.p75Listed()
	if err != nil {
		return err
	}
	mb, err := s.git("merge-base", "origin/main", s.head)
	if err != nil {
		return err
	}
	rng := strings.TrimSpace(mb) + ".." + s.head
	fmt.Printf("    $ git log --first-parent --no-merges -G'//lint:ignore (SA|ST)[0-9]' --format=%%h %s -- 'src/harness/*.go'\n", rng)
	got, err := s.lines("log", "--first-parent", "--no-merges", "-G//lint:ignore (SA|ST)[0-9]", "--format=%H", rng, "--", "src/harness/*.go")
	if err != nil {
		return err
	}
	for _, c := range got {
		fmt.Printf("    | %s\n", c[:8])
	}
	a, b := slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(listed))
	if !slices.Equal(a, b) {
		return fmt.Errorf("git log prints %v, the block lists %v", otgShort(a), otgShort(b))
	}
	return nil
}

func otgShort(cs []string) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c[:8])
	}
	return out
}

func (st *otgState) p75Commits() error {
	s := st.s
	contribute, browser := otgInternal+"session/logupload/contribute.go", otgInternal+"testkit/stubmcp/browser.go"
	cs, err := st.p75Listed()
	if err != nil {
		return err
	}
	var lints []otgLint
	for _, c := range cs {
		if ps, err := s.parents(c); err != nil || len(ps) != 1 {
			return fmt.Errorf("the P-75 commit %s has %d parents", c[:8], len(ps))
		}
		ns, err := s.lines("diff", "--name-only", c+"~1", c)
		if err != nil {
			return err
		}
		for _, p := range ns {
			if strings.HasPrefix(p, otgWeb) || strings.HasPrefix(p, otgInternal+"host/routes/workspaces/") {
				return fmt.Errorf("the P-75 commit %s touches %s", c[:8], p)
			}
		}
		ls, err := s.p75Shape(c)
		if err != nil {
			return fmt.Errorf("the P-75 commit %s %v", c[:8], err)
		}
		src := map[string][]string{}
		for i, l := range ls {
			if src[l.file] == nil {
				out, err := s.git("show", c+":"+l.file)
				if err != nil {
					return err
				}
				src[l.file] = strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
			}
			if l.line < len(src[l.file]) {
				ls[i].next = src[l.file][l.line]
			}
		}
		lints = append(lints, ls...)
		fmt.Printf("    P-75 commit %s adds %d lint:ignore lines\n", c[:8], len(ls))
	}
	blk, _ := otgBlock(s.body, "Main's findings (P-75)")
	directive := regexp.MustCompile(`^//lint:ignore ([A-Z]+\d+(?:,[A-Z]+\d+)*) (\S.*)$`)
	var bad []string
	type waiver struct{ file, check, reason, next string }
	var required []waiver
	saNext, stNext := map[string]bool{}, map[string]bool{}
	for _, l := range lints {
		m := directive.FindStringSubmatch(l.text)
		if m == nil {
			bad = append(bad, fmt.Sprintf("%s:%d %q names no check and reason", l.file, l.line, l.text))
			continue
		}
		check, reason, next := m[1], m[2], strings.TrimSpace(l.next)
		switch {
		case l.file == contribute && check == "SA1012" && strings.Contains(next, "PermitFor(nil,"):
			if saNext[next] {
				bad = append(bad, fmt.Sprintf("a second SA1012 line above %q", next))
			}
			saNext[next] = true
			required = append(required, waiver{l.file, check, reason, next})
		case l.file == browser && check == "ST1005" && otgST1005(next):
			if stNext[next] {
				bad = append(bad, fmt.Sprintf("a second ST1005 line above %q", next))
			}
			stNext[next] = true
			required = append(required, waiver{l.file, check, reason, next})
		default:
			// Any other waiver is one the block lists: its file, its line
			// (the directive's or the finding's), its check and its reason.
			at := regexp.MustCompile(fmt.Sprintf(`\b(%d|%d)\b`, l.line, l.line+1))
			if len(otgLinesWith(blk, regexp.MustCompile(regexp.QuoteMeta(path.Base(l.file))), at,
				regexp.MustCompile(`\b`+check+`\b`), regexp.MustCompile(regexp.QuoteMeta(reason)))) == 0 {
				bad = append(bad, fmt.Sprintf("%s:%d %s %q is not listed on one line of the *Main's findings (P-75)* block", l.file, l.line, check, reason))
			}
		}
	}
	repaired := func(check, file string) bool {
		return len(otgLinesWith(blk, regexp.MustCompile(`\b`+check+`\b`), regexp.MustCompile(regexp.QuoteMeta(path.Base(file))), regexp.MustCompile(`(?i)repaired`))) != 0
	}
	// The findings at the head, each with its directive on the line above;
	// at is each finding's reported line on the head.
	at := map[string]int{}
	findings := func(file, check string, is func(string) bool) (found, waived []string, err error) {
		out, err := s.git("show", s.head+":"+file)
		if err != nil {
			return nil, nil, err
		}
		src := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
		for i, l := range src {
			if !is(l) {
				continue
			}
			found = append(found, strings.TrimSpace(l))
			at[file+"\x00"+strings.TrimSpace(l)] = i + 1
			if i > 0 && strings.HasPrefix(strings.TrimSpace(src[i-1]), "//lint:ignore "+check+" ") {
				waived = append(waived, strings.TrimSpace(l))
			}
		}
		return found, waived, nil
	}
	permit := func(l string) bool { return strings.Contains(l, "PermitFor(nil,") }
	pf, pw, err := findings(contribute, "SA1012", permit)
	if err != nil {
		return err
	}
	ef, ew, err := findings(browser, "ST1005", otgST1005)
	if err != nil {
		return err
	}
	switch {
	case repaired("SA1012", contribute):
		if len(pf) != 0 || len(saNext) != 0 {
			bad = append(bad, fmt.Sprintf("the block says main repaired SA1012, yet contribute.go holds %d PermitFor(nil, ...) calls and the commits add %d SA1012 lines", len(pf), len(saNext)))
		}
	case len(pf) != 1 || len(pw) != 1 || len(saNext) != 1:
		bad = append(bad, fmt.Sprintf("contribute.go holds %d PermitFor(nil, ...) calls, %d with an SA1012 line above, and the commits add %d, want 1 each", len(pf), len(pw), len(saNext)))
	}
	if len(ew) != len(ef) {
		bad = append(bad, fmt.Sprintf("only %d of browser.go's %d flagged fmt.Errorf lines have an ST1005 line above", len(ew), len(ef)))
	}
	if !repaired("ST1005", browser) && len(ef) != 3 {
		bad = append(bad, fmt.Sprintf("browser.go holds %d fmt.Errorf lines ST1005 flags, want 3", len(ef)))
	}
	for _, l := range ef {
		if !stNext[l] {
			bad = append(bad, fmt.Sprintf("no P-75 commit adds the ST1005 line above browser.go's %q", l))
		}
	}
	if len(stNext) != len(ef) {
		bad = append(bad, fmt.Sprintf("the commits add %d ST1005 lines for browser.go's %d flagged fmt.Errorf lines", len(stNext), len(ef)))
	}
	// P-80 (2) (c): the block lists each waived finding with its file, its
	// reported line on the head, its check and its reason.
	for _, w := range required {
		n := at[w.file+"\x00"+w.next]
		if n == 0 || len(otgLinesWith(blk, regexp.MustCompile(regexp.QuoteMeta(path.Base(w.file))), regexp.MustCompile(fmt.Sprintf(`:%d\b`, n)),
			regexp.MustCompile(`\b`+w.check+`\b`), regexp.MustCompile(regexp.QuoteMeta(w.reason)))) == 0 {
			bad = append(bad, fmt.Sprintf("%s:%d %s %q is not listed on one line of the *Main's findings (P-75)* block", path.Base(w.file), n, w.check, w.reason))
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("the P-75 waivers differ from the plan and the PR's block: %s", strings.Join(bad, "; "))
	}
	fmt.Printf("    %d SA1012 line above contribute.go's PermitFor(nil, ...) and an ST1005 line above each of %d flagged fmt.Errorf lines, each with a reason\n", len(pw), len(ef))
	return nil
}

// otgST1005 reports whether a line's fmt.Errorf format string is one
// staticcheck's ST1005 flags: capitalized (an initialism or a word with a
// digit is not) or ending in punctuation or a newline.
func otgST1005(line string) bool {
	m := otgErrorfRE.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	s, err := strconv.Unquote(m[1])
	if err != nil || s == "" {
		return false
	}
	switch s[len(s)-1] {
	case '.', ':', '!', '\n':
		return true
	}
	word := strings.Fields(s)[0]
	first, n := utf8.DecodeRuneInString(word)
	if !unicode.IsUpper(first) {
		return false
	}
	for _, c := range word[n:] {
		if unicode.IsUpper(c) || unicode.IsDigit(c) {
			return false
		}
	}
	return true
}

var otgErrorfRE = regexp.MustCompile("fmt\\.Errorf\\((\"(?:[^\"\\\\]|\\\\.)*\"|`[^`]*`)")

// ---- the lanediag commits, read declaration by declaration ----

type otgDecl struct {
	text, raw      string // whitespace-folded and raw source, with its doc
	node           ast.Node
	isFunc, isType bool
}

type otgDeclDiff struct {
	oldSrc, newSrc []byte
	old, neu       map[string]*otgDecl
	changed        []string
}

func otgRecvName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return otgRecvName(e.X)
	case *ast.IndexExpr:
		return otgRecvName(e.X)
	case *ast.IndexListExpr:
		return otgRecvName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return "?"
}

func otgFuncKey(fd *ast.FuncDecl) string {
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		return otgRecvName(fd.Recv.List[0].Type) + "." + fd.Name.Name
	}
	return fd.Name.Name
}

func otgDecls(src []byte) (map[string]*otgDecl, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	m := map[string]*otgDecl{}
	add := func(key string, from, to token.Pos, d *otgDecl) {
		for m[key] != nil {
			key += "'"
		}
		d.raw = string(src[fset.Position(from).Offset:fset.Position(to).Offset])
		d.text = strings.Join(strings.Fields(d.raw), " ")
		m[key] = d
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			from := d.Pos()
			if d.Doc != nil {
				from = d.Doc.Pos()
			}
			add(otgFuncKey(d), from, d.End(), &otgDecl{node: d, isFunc: true})
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				add("import", d.Pos(), d.End(), &otgDecl{})
				continue
			}
			for _, sp := range d.Specs {
				from, to := sp.Pos(), sp.End()
				var key string
				var doc, com *ast.CommentGroup
				isType := false
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					key, doc, com, isType = sp.Name.Name, sp.Doc, sp.Comment, true
				case *ast.ValueSpec:
					var ns []string
					for _, n := range sp.Names {
						ns = append(ns, n.Name)
					}
					key, doc, com = strings.Join(ns, ","), sp.Doc, sp.Comment
				}
				if doc == nil && !d.Lparen.IsValid() {
					doc = d.Doc
				}
				if doc != nil {
					from = doc.Pos()
				}
				if com != nil {
					to = com.End()
				}
				add(key, from, to, &otgDecl{node: sp, isType: isType})
			}
		}
	}
	return m, nil
}

func (s *otgSuite) declDiff(c, file string) (*otgDeclDiff, error) {
	o, err := s.git("show", c+"~1:"+file)
	if err != nil {
		return nil, err
	}
	n, err := s.git("show", c+":"+file)
	if err != nil {
		return nil, err
	}
	d := &otgDeclDiff{oldSrc: []byte(o), newSrc: []byte(n)}
	if d.old, err = otgDecls(d.oldSrc); err != nil {
		return nil, err
	}
	if d.neu, err = otgDecls(d.newSrc); err != nil {
		return nil, err
	}
	for k, nd := range d.neu {
		if od := d.old[k]; k != "import" && (od == nil || od.text != nd.text) {
			d.changed = append(d.changed, k)
		}
	}
	for k := range d.old {
		if k != "import" && d.neu[k] == nil {
			d.changed = append(d.changed, k)
		}
	}
	slices.Sort(d.changed)
	return d, nil
}

// otgRefs is the declarations a declaration names: with calls, the functions
// and methods it calls; otherwise also the types, constants and variables.
func otgRefs(m map[string]*otgDecl, n ast.Node, calls bool) []string {
	methods, values := map[string][]string{}, map[string]string{}
	for k := range m {
		if _, name, ok := strings.Cut(k, "."); ok {
			methods[name] = append(methods[name], k)
		}
		if !m[k].isFunc && !m[k].isType && k != "import" {
			for _, v := range strings.Split(strings.TrimRight(k, "'"), ",") {
				values[v] = k
			}
		}
	}
	var refs []string
	ast.Inspect(n, func(x ast.Node) bool {
		var name string
		switch x := x.(type) {
		case *ast.CallExpr:
			switch f := x.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				refs = append(refs, methods[f.Sel.Name]...)
			}
		case *ast.Ident:
			if !calls {
				name = x.Name
				if v, ok := values[name]; ok {
					refs = append(refs, v)
				}
			}
		case *ast.SelectorExpr:
			if !calls {
				refs = append(refs, methods[x.Sel.Name]...)
			}
		}
		if d := m[name]; d != nil && (d.isFunc || d.isType) {
			refs = append(refs, name)
		}
		return true
	})
	return refs
}

// otgResolve is the declarations a name denotes: the function, type or the
// methods of that name.
func otgResolve(m map[string]*otgDecl, name string) []string {
	var ks []string
	for k := range m {
		if k == name || strings.HasSuffix(k, "."+name) {
			ks = append(ks, k)
		}
	}
	return ks
}

// otgClosure is roots and every declaration they reach, with the methods of
// each type reached.
func otgClosure(m map[string]*otgDecl, roots ...string) map[string]bool {
	seen := map[string]bool{}
	var q []string
	push := func(k string) {
		if m[k] != nil && !seen[k] {
			seen[k] = true
			q = append(q, k)
		}
	}
	for _, r := range roots {
		for _, k := range otgResolve(m, r) {
			push(k)
		}
	}
	for len(q) > 0 {
		k := q[0]
		q = q[1:]
		if m[k].isType {
			for mk := range m {
				if strings.HasPrefix(mk, k+".") {
					push(mk)
				}
			}
		}
		for _, r := range otgRefs(m, m[k].node, false) {
			push(r)
		}
	}
	return seen
}

func otgTokens(src string) []string {
	fset := token.NewFileSet()
	f := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(f, []byte(src), nil, 0)
	var ts []string
	for {
		_, tok, lit := sc.Scan()
		if tok == token.EOF {
			return ts
		}
		if tok == token.IDENT || tok.IsLiteral() {
			ts = append(ts, lit)
		}
	}
}

// otgBagMinus is a minus b as multisets.
func otgBagMinus(a, b []string) []string {
	n := map[string]int{}
	for _, x := range b {
		n[x]++
	}
	var d []string
	for _, x := range a {
		if n[x] > 0 {
			n[x]--
		} else {
			d = append(d, x)
		}
	}
	return d
}

// otgStripped prints a function with the arguments of its calls to names
// removed, so a decl whose only change is such a call site compares equal.
func otgStripped(src []byte, key string, names map[string]bool) (string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		return "", err
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || otgFuncKey(fd) != key {
			continue
		}
		ast.Inspect(fd, func(x ast.Node) bool {
			if ce, ok := x.(*ast.CallExpr); ok {
				name := ""
				switch fn := ce.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				if names[name] {
					ce.Args, ce.Ellipsis = nil, token.NoPos
				}
			}
			return true
		})
		var b bytes.Buffer
		err := printer.Fprint(&b, fset, fd)
		return b.String(), err
	}
	return "", fmt.Errorf("no function %s", key)
}

const otgLanediag = "tools/harness-gate/lanediag.go"

func (st *otgState) diagCommits() error {
	cs, err := st.s.lines("log", "--no-merges", "--format=%H", "origin/main.."+st.s.head, "--", otgLanediag)
	if err != nil {
		return err
	}
	slices.Reverse(cs)
	if len(cs) != 3 {
		return fmt.Errorf("%d commits of the stage change lanediag.go, want 3", len(cs))
	}
	st.diag = cs
	fmt.Printf("    lanediag.go commits, oldest first: %s %s %s\n", cs[0][:8], cs[1][:8], cs[2][:8])
	return nil
}

func (st *otgState) diagFirst() error {
	d, err := st.s.declDiff(st.diag[0], otgLanediag)
	if err != nil {
		return err
	}
	args := d.neu["diagLanerunArgs"]
	if args == nil {
		return fmt.Errorf("the diagnosis commit %s adds no diagLanerunArgs", st.diag[0][:8])
	}
	argTok := map[string]bool{}
	for _, t := range otgTokens(args.raw) {
		argTok[t] = true
	}
	var bad, moved []string
	for _, k := range d.changed {
		if k == "diagLockWait" || k == "diagLanerunArgs" {
			continue
		}
		od, nd := d.old[k], d.neu[k]
		if od == nil || nd == nil || !strings.Contains(nd.raw, "diagLanerunArgs(") {
			bad = append(bad, k)
			continue
		}
		ot, nt := otgTokens(od.raw), otgTokens(nd.raw)
		ok := true
		for _, t := range otgBagMinus(ot, nt) {
			ok = ok && argTok[t]
		}
		for _, t := range otgBagMinus(nt, ot) {
			ok = ok && (t == "diagLanerunArgs" || slices.Contains(ot, t))
		}
		if !ok {
			bad = append(bad, k+" (more than the move into diagLanerunArgs)")
			continue
		}
		moved = append(moved, k)
	}
	if len(bad) != 0 {
		return fmt.Errorf("the diagnosis commit %s also changes %s", st.diag[0][:8], strings.Join(bad, ", "))
	}
	fmt.Printf("    %s changes %v, moving the argument list out of %v\n", st.diag[0][:8], d.changed, moved)
	return nil
}

func (st *otgState) diagSecond() error {
	d, err := st.s.declDiff(st.diag[1], otgLanediag)
	if err != nil {
		return err
	}
	cl := otgClosure(d.neu, "laneAttempts", "check")
	var bad []string
	for _, k := range d.changed {
		if !cl[k] {
			bad = append(bad, k)
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("the second commit %s also changes %s, which laneAttempts and check do not call", st.diag[1][:8], strings.Join(bad, ", "))
	}
	fmt.Printf("    %s changes %v\n", st.diag[1][:8], d.changed)
	return nil
}

func (st *otgState) diagThird() error {
	c := st.diag[2]
	d, err := st.s.declDiff(c, otgLanediag)
	if err != nil {
		return err
	}
	roots := otgResolve(d.neu, "interruptedAttempts")
	if len(roots) != 1 {
		return fmt.Errorf("lanediag.go at %s has %d interruptedAttempts", c[:8], len(roots))
	}
	allowed, names := map[string]bool{roots[0]: true}, map[string]bool{}
	for _, k := range otgRefs(d.neu, d.neu[roots[0]].node, true) {
		if d.neu[k].isFunc {
			allowed[k] = true
		}
	}
	for k := range allowed {
		_, n, ok := strings.Cut(k, ".")
		if !ok {
			n = k
		}
		names[n] = true
	}
	var bad []string
	for _, k := range d.changed {
		if allowed[k] {
			continue
		}
		if d.old[k] == nil || d.neu[k] == nil || !d.neu[k].isFunc {
			bad = append(bad, k)
			continue
		}
		o, err1 := otgStripped(d.oldSrc, k, names)
		n, err2 := otgStripped(d.newSrc, k, names)
		if err := errors.Join(err1, err2); err != nil || o != n {
			bad = append(bad, k)
		}
	}
	td, err := st.s.declDiff(c, "tools/harness-gate/lanediag_test.go")
	if err != nil {
		return err
	}
	const glob, added = "TestLanediagChecksItsWorktrees", "TestLaneAttemptsCountARunWithATruncatedClassFile"
	for _, k := range td.changed {
		switch {
		case k == added && td.old[k] == nil:
		case k == glob && td.old[k] != nil && td.neu[k] != nil:
			if err := otgGlobOnly(td.old[k].raw, td.neu[k].raw); err != nil {
				bad = append(bad, err.Error())
			}
		default:
			bad = append(bad, "lanediag_test.go's "+k)
		}
	}
	if td.neu[added] == nil {
		bad = append(bad, "no added "+added)
	}
	if len(bad) != 0 {
		return fmt.Errorf("the third commit %s also changes %s", c[:8], strings.Join(bad, ", "))
	}
	fmt.Printf("    %s changes %v in lanediag.go and %v in lanediag_test.go\n", c[:8], d.changed, td.changed)
	return nil
}

// otgGlobOnly checks that the code lines two versions of a function do not
// share all name a glob.
func otgGlobOnly(o, n string) error {
	code := func(s string) []string {
		var ls []string
		for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "//") {
				ls = append(ls, l)
			}
		}
		return ls
	}
	ol, nl := code(o), code(n)
	for _, l := range append(otgBagMinus(ol, nl), otgBagMinus(nl, ol)...) {
		if l != "}" && !strings.Contains(strings.ToLower(l), "glob") {
			return fmt.Errorf("TestLanediagChecksItsWorktrees's line %q, which is no glob", l)
		}
	}
	return nil
}
