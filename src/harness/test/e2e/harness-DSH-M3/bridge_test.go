//go:build e2e

package e2e

// The bridge from the DH-S-22 suites to the scenario package (implementation-plan
// Stage 5.1). A 22.x binding never imports internal/testkit/scenarios (its
// scenarios live in _test.go files): runScenario drives the real toolchain
// through os/exec, as the M2 suites do. From src/harness it runs
//
//	go test -tags scenario -count=1 -json -run '^<test>$' ./<package>
//
// where <package> is the row's package (brgPackageOf): the scenario package,
// or, for a row whose acceptance tests live elsewhere, the one brgPackages
// names (DH-E-WEBAPP-5: the keyless lane's TestLane* of internal/testkit/web).
// A row may bridge several tests of its package in one run; -run then is
// '^(?:<a>|<b>)$' and each of them must pass exactly once.
//
// with this process's environment, so DSH_BROWSER and the model-route
// variables (DSH_SCENARIO_ROUTES, DSH_SCENARIO_CLAUDE_CODE_MODEL) pass through.
// The step passes only when the process exits 0 and the test2json stream has
// exactly one pass for <test> and no fail or skip; a skip (a preflight absent)
// fails the step and its row records "not run". The run's evidence: lines and
// full output go to docs/stories/harness-DSH-M3/evidence/runs/DH-S-22-<id>-<sha7>.txt
// (DH-S-22-<id>-<variant>-<sha7>.txt for an OS-legged row; brgRunName), where <sha7> is suffixed +dirty, in the file name and the row's Commit cell
// alike, when the tree has changes; and the bridge prints one row: line, which the operator inserts into
// evidence/DH-S-22.md: the livedoc is never written here.
//
// Every 22.x suite starts with s22Run: harness-gate entry --story harness:DSH-M3
// --stage DH-S-22 (Stage 1.3; DH-S-21 built with its 21.13 rows passed, DH-S-17
// closed) over the tree -root names (empty: this checkout), and a non-zero exit
// refuses the suite before any step, so before any browser starts.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
)

const (
	brgStory = "harness:DSH-M3"
	brgStage = "DH-S-22"
	// brgScenarios is the scenario package, relative to src/harness.
	brgScenarios = "./internal/testkit/scenarios"
	// brgWeb is the browser-lane package, relative to src/harness.
	brgWeb = "./internal/testkit/web"
	// brgRuns is where run files go, relative to the repository root; the row
	// names them relative to the record's directory.
	brgRuns  = "docs/stories/harness-DSH-M3/evidence/runs"
	brgIndex = "test/harness/acceptance-index.yaml"
	// brgVariantEnv overrides the row's variant (default: the OS of an
	// OS-legged scenario, else "chromium").
	brgVariantEnv = "DSH_S22_VARIANT"
)

// brgPassThrough are the variables a scenario reads to reach the browser and the
// model; the run file names which were set, never their values.
var brgPassThrough = []string{"DSH_BROWSER", "DSH_SCENARIO_ROUTES", "DSH_SCENARIO_CLAUDE_CODE_MODEL"}

// brgOSVariants are the two scenarios whose rows are legged by OS, not browser
// (Stage 1.2 obligations): DH-E-WEBAPP-5 on the hosted runners, DH-E-BOOT-1 at
// the acceptance venue.
var brgOSVariants = map[string]map[string]string{
	"DH-E-WEBAPP-5": {"linux": "Linux", "windows": "Windows"},
	"DH-E-BOOT-1":   {"linux": "Linux", "windows": "Windows 11"},
}

// brgPackages are the rows whose bridged tests are not in the scenario package,
// with the package they are in (operator decision webapp5-package).
var brgPackages = map[string]string{
	"DH-E-WEBAPP-5": brgWeb,
}

// brgPackageOf is the package row id's tests run in, relative to src/harness.
func brgPackageOf(id string) string {
	if p, ok := brgPackages[id]; ok {
		return p
	}
	return brgScenarios
}

// brgRoute checks that named, the package a 22.x feature names for row id
// ("" names the scenario package), is the row's package, and returns it.
func brgRoute(id, named string) (string, error) {
	pkg := brgScenarios
	if named != "" {
		pkg = "./" + named
	}
	if want := brgPackageOf(id); pkg != want {
		return "", fmt.Errorf("%s runs its tests in %s, not %s", id, want, pkg)
	}
	return pkg, nil
}

var brgRootFlag = flag.String("root", "", "the repository tree harness-gate entry reads before a DH-S-22 suite starts; empty is this checkout")

var (
	brgEvidenceLine = regexp.MustCompile(`^\s*(?:\S+\.go:\d+: )?(evidence: .*)$`)
	brgLogPrefix    = regexp.MustCompile(`^\s*\S+\.go:\d+: `)
	brgToken        = regexp.MustCompile(`([?&]token=)[A-Za-z0-9_\-]+`)
)

// brgBridge is one place runScenario runs: the module the go tool runs in, the
// package, and the tree whose index it reads and whose runs directory it writes.
type brgBridge struct {
	harness string
	pkg     string
	root    string
	out     io.Writer
	wrap    []string // a command the go tool runs under, its arguments first (Stage 5.10's egress jail)
	// hold records the run pending and prints no row until finalize: for a
	// suite whose own assertions on the run decide its verdict (Stage 5.10).
	hold bool
}

// brgRun is one bridged run of one or more tests; Test is their names joined
// by commas.
type brgRun struct {
	ID, Test, Variant, Evidence, Env, Commit string
	Result, File, Row                        string
	Bridged                                  string // the bridged tests' verdict; Result too unless held
	head, body, exit                         string
	Tests                                    []string
	Passes                                   map[string]int
	Fails, Skips                             []string
	Exit                                     error
}

func (r *brgRun) passed() bool { return r.Result == "passed" }

// runScenario runs tests of pkg (relative to src/harness; brgRoute checks it is
// the row's) for the 22.x row id and returns nil only when every one of them
// passed; it prints the row: line either way.
func runScenario(t testing.TB, id, pkg string, tests ...string) error {
	t.Helper()
	root, err := brgRepoRoot()
	if err != nil {
		return err
	}
	b := &brgBridge{harness: filepath.Join(root, "src", "harness"), pkg: pkg, root: root, out: os.Stdout}
	_, err = b.run(t, id, tests...)
	return err
}

// brgArgs is the go test command line for tests of pkg.
func brgArgs(pkg string, tests []string) []string {
	quoted := make([]string, len(tests))
	for i, test := range tests {
		quoted[i] = regexp.QuoteMeta(test)
	}
	run := "^" + quoted[0] + "$"
	if len(quoted) > 1 {
		run = "^(?:" + strings.Join(quoted, "|") + ")$"
	}
	return []string{"test", "-tags", "scenario", "-count=1", "-json", "-run", run, pkg}
}

func brgRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func (b *brgBridge) run(t testing.TB, id string, tests ...string) (*brgRun, error) {
	t.Helper()
	if len(tests) == 0 {
		return nil, fmt.Errorf("%s: the bridge needs a test to run", id)
	}
	test := strings.Join(tests, ",")
	r := &brgRun{ID: id, Test: test, Tests: tests, Passes: map[string]int{}, Variant: brgVariant(id), Env: runtime.GOOS + "/" + runtime.GOARCH}
	var err error
	if r.Evidence, err = brgEvidenceKind(filepath.Join(b.root, filepath.FromSlash(brgIndex)), id); err != nil {
		return nil, err
	}
	commit, dirty, err := brgCommit(b.harness)
	if err != nil {
		return nil, err
	}
	r.Commit = commit
	tool, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("the go tool is required: %w", err)
	}
	args := brgArgs(b.pkg, tests)
	ctx, cancel := brgContext(t)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	if len(b.wrap) > 0 {
		cmd = exec.CommandContext(ctx, b.wrap[0], append(append(slices.Clone(b.wrap[1:]), tool), args...)...)
	}
	cmd.Dir = b.harness
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	r.Exit = cmd.Run()

	output, evidence := r.read(stdout.Bytes())
	r.Bridged = r.verdict(b.pkg, output)
	r.Result = r.Bridged
	if b.hold {
		r.Result = brgPending
	}
	r.File = filepath.Join(b.root, filepath.FromSlash(brgRuns), brgRunName(id, r.Variant, commit))

	var set []string
	for _, k := range brgPassThrough {
		if _, ok := os.LookupEnv(k); ok {
			set = append(set, k)
		}
	}
	tree := "clean"
	if dirty {
		tree = "dirty"
	}
	r.exit = "0"
	if r.Exit != nil {
		r.exit = r.Exit.Error()
	}
	var head, body strings.Builder
	fmt.Fprintf(&head, "%s %s %s\n", brgStage, id, test)
	fmt.Fprintf(&head, "commit: %s (tree %s)\n", commit, tree)
	fmt.Fprintf(&head, "command: %sgo %s (in src/harness)\n", brgWrapLine(b.root, b.wrap), strings.Join(args, " "))
	fmt.Fprintf(&head, "environment: %s; set: %s\n", r.Env, strings.Join(set, ", "))
	body.WriteString("evidence:\n")
	for _, l := range evidence {
		body.WriteString(l + "\n")
	}
	body.WriteString("\noutput:\n" + output)
	if stderr.Len() > 0 {
		body.WriteString("\nstderr:\n" + stderr.String())
	}
	r.head, r.body = head.String(), body.String()
	if err := b.record(t, r, !b.hold); err != nil {
		return r, err
	}
	if r.Bridged != "passed" {
		return r, fmt.Errorf("%s %s: %s; the run's output is in %s", id, test, r.Bridged, r.File)
	}
	return r, nil
}

// brgWrapLine is the wrapper the go tool ran under (brgBridge.wrap) as it
// prefixes the run file's command: line, followed by a space; "" when unwrapped.
// An absolute path, alone or as a -flag=value value, is written relative to
// root when inside it and as <base> otherwise, so no host path is recorded.
func brgWrapLine(root string, wrap []string) string {
	if len(wrap) == 0 {
		return ""
	}
	redact := func(p string) string {
		if !filepath.IsAbs(p) {
			return p
		}
		if rel, err := filepath.Rel(root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
		return "<" + filepath.Base(p) + ">"
	}
	words := make([]string, len(wrap))
	for i, w := range wrap {
		if k, v, ok := strings.Cut(w, "="); ok && strings.HasPrefix(k, "-") {
			words[i] = k + "=" + redact(v)
			continue
		}
		words[i] = redact(w)
	}
	return strings.Join(words, " ") + " "
}

// brgPending is a held run's result until finalize records its verdict.
const brgPending = "pending (the bridged tests ran; the suite's own acceptance assertions decide the verdict)"

// record writes r's run file with its current result, and when row is set
// prints its row: line. A held run (brgBridge.hold) is written pending, so
// its file never reads passed before the suite has decided.
func (b *brgBridge) record(t testing.TB, r *brgRun, row bool) error {
	name := filepath.Base(r.File)
	r.Row = fmt.Sprintf("| %s | %s | acceptance | required | %s | %s | %s | %s | evidence/runs/%s |",
		r.ID, r.Variant, r.Evidence, r.Env, r.Commit, r.Result, name)
	doc := r.head + fmt.Sprintf("exit: %s\nresult: %s\nrow: %s\n\n", r.exit, r.Result, r.Row) + r.body
	if err := os.MkdirAll(filepath.Dir(r.File), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(r.File, []byte(brgToken.ReplaceAllString(doc, "${1}REDACTED")), 0o644); err != nil {
		return err
	}
	if row {
		fmt.Fprintln(b.out, "row: "+r.Row)
	}
	t.Logf("%s %s: %s (%s)", r.ID, r.Test, r.Result, r.File)
	return nil
}

// finalize records a held run's verdict, rewriting its run file, and prints
// its row: line. result is "passed" only when the bridged tests passed AND
// every assertion the suite adds held; otherwise brgCell's text of why not.
func (b *brgBridge) finalize(t testing.TB, r *brgRun, result string) error {
	if r.Bridged != "passed" {
		result = r.Bridged
	}
	r.Result = brgCell(result)
	return b.record(t, r, true)
}

// brgEvent is one test2json event.
type brgEvent struct {
	Action, Test, Output string
}

// read parses the test2json stream into r's counts and returns the full output
// (a line that is not an event is kept as it is) and the evidence: lines.
func (r *brgRun) read(stream []byte) (string, []string) {
	var out strings.Builder
	for _, line := range strings.Split(string(stream), "\n") {
		var ev brgEvent
		if strings.TrimSpace(line) == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			out.WriteString(line + "\n")
			continue
		}
		out.WriteString(ev.Output)
		switch ev.Action {
		case "pass":
			if slices.Contains(r.Tests, ev.Test) {
				r.Passes[ev.Test]++
			}
		case "fail":
			r.Fails = append(r.Fails, ev.Test)
		case "skip":
			r.Skips = append(r.Skips, ev.Test)
		}
	}
	text := strings.ReplaceAll(out.String(), "\r\n", "\n")
	var evidence []string
	for _, l := range strings.Split(text, "\n") {
		if m := brgEvidenceLine.FindStringSubmatch(l); m != nil {
			evidence = append(evidence, m[1])
		}
	}
	return text, evidence
}

// verdict is the row's result: passed only on exit 0 with exactly one pass of
// each test and no fail or skip anywhere; a test that failed is failed; a skip,
// a run that never reached the tests, or a missing test is not run, with why.
func (r *brgRun) verdict(pkg, output string) string {
	testFails := slices.DeleteFunc(slices.Clone(r.Fails), func(s string) bool { return s == "" })
	switch {
	case len(testFails) > 0:
		return "failed"
	case len(r.Skips) > 0:
		return "not run (skipped: " + brgCell(brgSkipReason(output, r.Skips[0])) + ")"
	case r.Exit != nil:
		return "not run (go test exited before " + r.Test + " ran: " + brgCell(r.Exit.Error()) + ")"
	}
	for _, test := range r.Tests {
		if r.Passes[test] == 0 {
			return "not run (no test " + test + " in " + pkg + ")"
		}
	}
	for _, test := range r.Tests {
		if n := r.Passes[test]; n > 1 {
			return fmt.Sprintf("failed (%s passed %d times)", test, n)
		}
	}
	return "passed"
}

// brgSkipReason is what the skipped test logged, its file:line prefixes cut.
func brgSkipReason(output, test string) string {
	var reason []string
	in := false
	for _, l := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(l, "=== ") || strings.HasPrefix(l, "--- "):
			// The test's own header lines; its log lines may come on either side.
			in = strings.Contains(l, " "+test+" ") || strings.HasSuffix(l, " "+test)
		case !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t"):
			in = false
		case in && strings.TrimSpace(l) != "":
			reason = append(reason, strings.TrimSpace(brgLogPrefix.ReplaceAllString(l, "")))
		}
	}
	if len(reason) == 0 {
		return test + " skipped without a reason"
	}
	return strings.Join(reason, "; ")
}

// brgCell makes s fit one table cell.
func brgCell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// brgVariant is the row's variant for id on this machine.
func brgVariant(id string) string {
	if v := strings.TrimSpace(os.Getenv(brgVariantEnv)); v != "" {
		return v
	}
	if v, ok := brgOSVariants[id][runtime.GOOS]; ok {
		return v
	}
	return "chromium"
}

// brgRunName is the run file name of one run of row id. An OS-legged row's legs
// (DH-E-BOOT-1 on Windows 11 and on Linux, Stage 5.4) run at the same commit on
// different machines, so its name carries the variant, spaces as dashes, and
// the two legs' files and Artifacts cells never collide.
func brgRunName(id, variant, commit string) string {
	if _, ok := brgOSVariants[id]; ok {
		return fmt.Sprintf("%s-%s-%s-%s.txt", brgStage, id, strings.ReplaceAll(variant, " ", "-"), commit)
	}
	return fmt.Sprintf("%s-%s-%s.txt", brgStage, id, commit)
}

// brgEvidenceKind reads id's evidence kind from the DH-S-22 entries of index.
func brgEvidenceKind(index, id string) (string, error) {
	data, err := os.ReadFile(index)
	if err != nil {
		return "", err
	}
	inStage, cur := false, ""
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		switch indent := len(line) - len(strings.TrimLeft(line, " ")); {
		case indent == 0:
			inStage = false
			continue
		case indent == 2:
			inStage, cur = trim == brgStage+":", ""
			continue
		}
		if !inStage {
			continue
		}
		if v, ok := strings.CutPrefix(trim, "- id:"); ok {
			cur = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(trim, "evidence:"); ok && cur == id {
			return strings.TrimSpace(v), nil
		}
	}
	return "", fmt.Errorf("%s lists no evidence kind for %s under %s", index, id, brgStage)
}

// brgDirty marks a commit cell whose run was taken on a tree with changes.
const brgDirty = "+dirty"

// brgCommit is the build identity a run records: HEAD's seven-character hash,
// suffixed brgDirty when the tree has changes, so a row: line copied into the
// livedoc never names a clean commit for an untested build; and whether the
// tree has changes.
func brgCommit(dir string) (string, bool, error) {
	sha, err := brgGit(dir, "rev-parse", "--short=7", "HEAD")
	if err != nil {
		return "", false, err
	}
	status, err := brgGit(dir, "status", "--porcelain")
	if err != nil {
		return "", false, err
	}
	commit, dirty := strings.TrimSpace(sha), strings.TrimSpace(status) != ""
	if dirty {
		commit += brgDirty
	}
	return commit, dirty, nil
}

// TestBridgeCommitMarksDirtyTree checks that a run on a tree with changes
// records a commit cell that is not the clean commit's.
func TestBridgeCommitMarksDirtyTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required: %v", err)
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		full := append([]string{"-c", "user.name=probe", "-c", "user.email=probe@example.invalid", "-c", "commit.gpgsign=false"}, args...)
		out, err := brgGit(dir, full...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	file := filepath.Join(dir, "probe.txt")
	git("init", "-q")
	if err := os.WriteFile(file, []byte("clean\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "probe.txt")
	git("commit", "-q", "-m", "probe")
	sha := git("rev-parse", "--short=7", "HEAD")

	commit, dirty, err := brgCommit(dir)
	if err != nil || dirty || commit != sha {
		t.Fatalf("clean tree: commit %q dirty %v err %v, want %q clean", commit, dirty, err, sha)
	}
	if err := os.WriteFile(file, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commit, dirty, err = brgCommit(dir)
	if err != nil || !dirty || commit != sha+brgDirty {
		t.Fatalf("dirty tree: commit %q dirty %v err %v, want %q dirty", commit, dirty, err, sha+brgDirty)
	}
}

func brgGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

// brgContext bounds a run by t's deadline, less a minute to write the file.
func brgContext(t testing.TB) (context.Context, context.CancelFunc) {
	if d, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if at, ok := d.Deadline(); ok {
			return context.WithDeadline(context.Background(), at.Add(-time.Minute))
		}
	}
	return context.WithTimeout(context.Background(), 2*time.Hour)
}

// brgEnv is os.Environ without the named variables, plus extra.
func brgEnv(drop []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// brgRefused is a DH-S-22 entry that does not hold.
type brgRefused struct {
	Code           int
	Stdout, Stderr string
}

func (e *brgRefused) Error() string {
	return fmt.Sprintf("harness-gate entry --story %s --stage %s exited %d:\n%s%s", brgStory, brgStage, e.Code, e.Stdout, e.Stderr)
}

// s22Entry builds tools/harness-gate of this checkout and runs its DH-S-22 entry
// over root; a nil error is an entry that holds.
func s22Entry(t testing.TB, root string) error {
	t.Helper()
	repo, err := brgRepoRoot()
	if err != nil {
		return err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	bin := filepath.Join(t.TempDir(), "harness-gate")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command(tool, "build", "-o", bin, ".")
	build.Dir = filepath.Join(repo, "tools", "harness-gate")
	build.Env = brgEnv([]string{"GOWORK"}, "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("building harness-gate: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "entry", "--story", brgStory, "--stage", brgStage, "--root", root)
	cmd.Dir = repo
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &brgRefused{Code: exit.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String()}
	}
	return err
}

// s22Start runs the DH-S-22 entry over root and then suite; when the entry does
// not hold, suite is never called.
func s22Start(t testing.TB, root string, suite func()) error {
	t.Helper()
	if err := s22Entry(t, root); err != nil {
		return err
	}
	suite()
	return nil
}

// s22Run is how every 22.x binding runs its feature: the entry first, over the
// tree -root names, then the godog suite of <name>.feature.
func s22Run(t *testing.T, name string, init func(*godog.ScenarioContext)) {
	t.Helper()
	root := *brgRootFlag
	if root == "" {
		var err error
		if root, err = brgRepoRoot(); err != nil {
			t.Fatal(err)
		}
	}
	err := s22Start(t, root, func() {
		suite := godog.TestSuite{
			Name:                name,
			ScenarioInitializer: init,
			Options: &godog.Options{
				Format:   "pretty",
				Paths:    []string{name + ".feature"},
				TestingT: t,
				Strict:   true,
			},
		}
		if suite.Run() != 0 {
			t.Fatalf("%s scenarios failed", name)
		}
	})
	if err != nil {
		t.Fatalf("the %s suite %s refuses to start: %v", brgStage, name, err)
	}
}
