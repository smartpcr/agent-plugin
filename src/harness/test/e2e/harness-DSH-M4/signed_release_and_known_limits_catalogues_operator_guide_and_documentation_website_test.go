//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/catalogs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Stage 9.1 (DH-S-46): the catalogues, the operator guide and the documentation
// website. Proofs, per the plan's [proof: ...] tags:
//   - catalogues and guide: golden, against the committed docs/reference/ files
//     and tools/hugo/testdata/site/operator-guide.golden;
//   - Hugo isolation: the gate's Go toolchain over the committed modules;
//   - deployment artifact (a separate, local scenario): an in-process host
//     serves the Hugo build docs.yml deploys under the baseURL path. It checks
//     the artifact's pages and links only and claims no deployment identity;
//   - first deployment live (service:website-host): only the real GitHub Pages
//     site, at DSH_PAGES_URL (the e2e-scenarios.md contract; it must keep the
//     baseURL path the build bakes into every link), else hugo.toml's
//     baseURL, after a preflight HEAD. Its recorded commit comes from
//     DSH_E2E_PAGES_COMMIT, else the Pages row of evidence/DH-S-46.md. When its
//     venue is selected it is required and never skipped: a site that does not
//     answer the preflight with 200 fails the scenario.
//
// Venues (e2e-scenarios.md): the first four rows are @venue:gate (Phase 14,
// nothing reaches GitHub Releases or Pages); the live row is @venue:guarded
// (Phase 15). cgwTags picks the rows: DSH_E2E_VENUES ("gate", "guarded" or
// "gate,guarded"), else gate plus guarded when DSH_PAGES_URL is set, else
// gate only.

const (
	cgwHugoModule  = "github.com/gohugoio/hugo"
	cgwHugoGoMod   = "tools/hugo/go.mod"
	cgwHugoRule    = "M4 rule 1: cmd/dsh depends on no Hugo package"
	cgwPagesURLEnv = "DSH_PAGES_URL"
	cgwPagesSHAEnv = "DSH_E2E_PAGES_COMMIT"
	cgwVenuesEnv   = "DSH_E2E_VENUES"
	cgwFakeTool    = "zz_fake_tool"
	cgwHarnessHome = "the harness home stays"
)

var cgwVenues = []string{"gate", "guarded"}

// cgwTags is the godog tag expression for the selected venues. An unknown or
// empty venue list is an error, so a typo never silently runs nothing.
func cgwTags() (string, error) {
	var selected []string
	if v, ok := os.LookupEnv(cgwVenuesEnv); ok {
		for _, f := range strings.Split(v, ",") {
			f = strings.TrimSpace(f)
			if !slices.Contains(cgwVenues, f) {
				return "", fmt.Errorf("%s=%q: unknown venue %q (want gate, guarded or gate,guarded)", cgwVenuesEnv, v, f)
			}
			if !slices.Contains(selected, f) {
				selected = append(selected, f)
			}
		}
	} else {
		selected = []string{"gate"}
		if strings.TrimSpace(os.Getenv(cgwPagesURLEnv)) != "" {
			selected = append(selected, "guarded")
		}
	}
	var not []string
	for _, v := range cgwVenues {
		if !slices.Contains(selected, v) {
			not = append(not, "~@venue:"+v)
		}
	}
	return strings.Join(not, " && "), nil
}

// cgwOuterT is the suite's *testing.T; the shared site build is removed in its
// cleanup.
var cgwOuterT *testing.T

// The site is built once per run and shared by the guide and deployment
// scenarios, as tools/hugo's TestMain does.
var (
	cgwSiteOnce sync.Once
	cgwSiteDir  string
	cgwSiteErr  error
)

// cgwRepoRoot is the repository root, five levels above this package.
func cgwRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func cgwRead(rel string) ([]byte, error) {
	root, err := cgwRepoRoot()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
}

// cgwEnv is the parent environment with the workspace off and GOFLAGS empty, as
// docs.yml and the tools/hugo tests run Go.
func cgwEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

func cgwRun(dir, name string, args ...string) ([]byte, error) {
	return cgwRunEnv(dir, cgwEnv(), name, args...)
}

func cgwRunEnv(dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

// cgwBuildSite builds website/ with the Hugo tools/hugo pins, warnings as errors,
// as the docs workflow's "Build the site" step does.
func cgwBuildSite() (string, error) {
	cgwSiteOnce.Do(func() {
		root, err := cgwRepoRoot()
		if err != nil {
			cgwSiteErr = err
			return
		}
		dir, err := os.MkdirTemp("", "dshe2esite")
		if err != nil {
			cgwSiteErr = err
			return
		}
		cgwSiteDir = dir
		_, cgwSiteErr = cgwRun(filepath.Join(root, "tools", "hugo"), "go", "tool", "hugo",
			"--source", filepath.Join(root, "website"), "--panicOnWarning", "--quiet", "--destination", dir)
	})
	return cgwSiteDir, cgwSiteErr
}

// cgwState is one scenario's state.
type cgwState struct {
	// Six catalogues: files are what the tools/catalog program writes; base and
	// withFake are rendered in this process without and with the fixture tool.
	files     []catalogs.File
	base      []catalogs.File
	withFake  []catalogs.File
	tmp       string
	generator string

	// Hugo isolation.
	harnessMod, hugoMod []byte
	hugoPinners         []string
	deps                []archtest.Package
	hugoViolations      []string

	// Operator guide.
	site  string
	guide []byte

	// First deployment.
	siteURL  *url.URL
	recorded string
	server   *httptest.Server
	client   *http.Client
	status   int
	index    []byte
	linked   []*url.URL
}

// ---- Scenario: Six catalogues equal the committed files ----

// cgwFixture registers one tool through the tool registry, as a shipped
// component does.
type cgwFakeIn struct {
	Text string `json:"text"`
}

var cgwFixture = catalog.Item{Name: "x.e2e-catalogue-fixture", Component: cordis.Define("x.e2e-catalogue-fixture", func(c *cordis.Context, _ cordis.None) error {
	svc, err := tools.Key.Get(c)
	if err != nil {
		return err
	}
	_, err = svc.Register(c, tools.Define(tools.Spec[cgwFakeIn, string]{
		Name: cgwFakeTool, Description: "A fake tool the e2e suite registers.",
		Run: func(_ context.Context, in cgwFakeIn, _ tools.Run) (string, error) { return in.Text, nil },
	}))
	return err
}, cordis.WithInject(tools.Key.Name()))}

// registries builds the tools/catalog program: its registries are those of the
// packages the generator links, not of this test binary, which links every
// sibling suite's packages (and so more event and persisted types).
func (s *cgwState) registries() error {
	root, err := cgwRepoRoot()
	if err != nil {
		return err
	}
	if s.tmp, err = os.MkdirTemp("", "dshe2ecat"); err != nil {
		return err
	}
	s.generator = filepath.Join(s.tmp, "catalog")
	if runtime.GOOS == "windows" {
		s.generator += ".exe"
	}
	_, err = cgwRunEnv(filepath.Join(root, "src", "harness"), os.Environ(), "go", "build", "-o", s.generator, "./tools/catalog")
	return err
}

// regenerate runs the generator as go generate does, into a fresh directory.
func (s *cgwState) regenerate() error {
	out := filepath.Join(s.tmp, "reference")
	if _, err := cgwRunEnv(s.tmp, os.Environ(), s.generator, "-out", out); err != nil {
		return err
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	s.files = nil
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(out, e.Name()))
		if err != nil {
			return err
		}
		s.files = append(s.files, catalogs.File{Name: e.Name(), Data: data})
	}
	return nil
}

func (s *cgwState) indexAndSixRendered() error {
	want := []string{catalogs.IndexFile, catalogs.ToolsFile, catalogs.EventsFile, catalogs.ConfigurationFile,
		catalogs.ServicesFile, catalogs.CommandsFile, catalogs.PersistedFile}
	var got []string
	for _, f := range s.files {
		got = append(got, f.Name)
		if len(f.Data) == 0 {
			return fmt.Errorf("%s rendered empty", f.Name)
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("rendered %q, want %q", got, want)
	}
	return nil
}

func cgwDiffers(dir string, files []catalogs.File) (map[string]bool, error) {
	root, err := cgwRepoRoot()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range files {
		want, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), f.Name))
		if err != nil {
			return nil, fmt.Errorf("committed %s/%s: %w", dir, f.Name, err)
		}
		out[f.Name] = !bytes.Equal(want, f.Data)
	}
	return out, nil
}

func (s *cgwState) equalsCommitted(dir string) error {
	diff, err := cgwDiffers(dir, s.files)
	if err != nil {
		return err
	}
	var bad []string
	for name, d := range diff {
		if d {
			bad = append(bad, name)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return fmt.Errorf("%q differ from the registries of this build; run go -C src/harness generate ./tools/catalog", bad)
	}
	return nil
}

func (s *cgwState) noStalePage(dir string) error {
	root, err := cgwRepoRoot()
	if err != nil {
		return err
	}
	base := filepath.Join(root, filepath.FromSlash(dir))
	rendered := map[string]bool{}
	for _, f := range s.files {
		rendered[f.Name] = true
	}
	var stale []string
	err = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".md" {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err == nil && !rendered[filepath.ToSlash(rel)] {
			stale = append(stale, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return err
	}
	if len(stale) > 0 {
		return fmt.Errorf("committed under %s but generated by no catalogue: %q", dir, stale)
	}
	return nil
}

// addFakeTool renders the catalogues twice in this process through the same
// live collection path the generator uses: once as shipped and once with a
// composition entry that registers the fixture tool.
func (s *cgwState) addFakeTool(ctx context.Context, name string) error {
	if name != cgwFakeTool {
		return fmt.Errorf("the fixture registers %q, not %q", cgwFakeTool, name)
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	src, err := catalogs.Live(c)
	if err != nil {
		return fmt.Errorf("booting the presets: %w", err)
	}
	if s.base, err = catalogs.Render(src); err != nil {
		return err
	}
	if src, err = catalogs.Live(c, cgwFixture); err != nil {
		return fmt.Errorf("booting the presets with the fixture tool: %w", err)
	}
	s.withFake, err = catalogs.Render(src)
	return err
}

func cgwFile(files []catalogs.File, name string) []byte {
	for _, f := range files {
		if f.Name == name {
			return f.Data
		}
	}
	return nil
}

func (s *cgwState) toolsDiffersAndLists(name string) error {
	fake, base := cgwFile(s.withFake, catalogs.ToolsFile), cgwFile(s.base, catalogs.ToolsFile)
	committed, err := cgwRead(catalogs.Dir + "/" + catalogs.ToolsFile)
	if err != nil {
		return err
	}
	if !bytes.Equal(base, committed) {
		return fmt.Errorf("without the fixture %s already differs from its committed file", catalogs.ToolsFile)
	}
	if bytes.Equal(fake, committed) {
		return fmt.Errorf("%s still equals its committed file with %s registered", catalogs.ToolsFile, name)
	}
	if !bytes.Contains(fake, []byte("## "+name+"\n")) || bytes.Contains(committed, []byte("## "+name+"\n")) {
		return fmt.Errorf("%s does not list the fixture tool %s, or the committed one already does", catalogs.ToolsFile, name)
	}
	return nil
}

func (s *cgwState) othersUnchanged() error {
	if len(s.withFake) != len(s.base) || len(s.base) != 7 {
		return fmt.Errorf("rendered %d files with the fixture and %d without, want 7 each", len(s.withFake), len(s.base))
	}
	for _, f := range s.withFake {
		if f.Name != catalogs.ToolsFile && !bytes.Equal(f.Data, cgwFile(s.base, f.Name)) {
			return fmt.Errorf("with a fixture tool %s differs too; only %s should", f.Name, catalogs.ToolsFile)
		}
	}
	return nil
}

// ---- Scenario: Hugo stays out of the product module ----

// cgwRequiresHugo reports whether a go.mod names the Hugo module itself (not
// hugo-goldmark-extensions or another gohugoio module) outside a comment.
func cgwRequiresHugo(mod []byte) bool {
	for _, line := range strings.Split(string(mod), "\n") {
		line, _, _ = strings.Cut(line, "//")
		if slices.Contains(strings.Fields(line), cgwHugoModule) {
			return true
		}
	}
	return false
}

func (s *cgwState) committedModules(harness, hugo string) error {
	var err error
	if s.harnessMod, err = cgwRead(harness); err != nil {
		return err
	}
	if s.hugoMod, err = cgwRead(hugo); err != nil {
		return err
	}
	// The guard's own reading must not be vacuous: a planted require is caught
	// and a sibling gohugoio module is not mistaken for Hugo.
	if !cgwRequiresHugo([]byte("require (\n\t" + cgwHugoModule + " v0.150.0\n)\n")) {
		return errors.New("the guard misses a planted Hugo require")
	}
	if cgwRequiresHugo([]byte("require github.com/gohugoio/hugo-goldmark-extensions/passthrough v0.3.0 // not " + cgwHugoModule + "\n")) {
		return errors.New("the guard mistakes hugo-goldmark-extensions (or a comment) for Hugo")
	}
	return nil
}

func (s *cgwState) guardRuns(pattern string) error {
	root, err := cgwRepoRoot()
	if err != nil {
		return err
	}
	ls, err := cgwRun(root, "git", "ls-files", "-z")
	if err != nil {
		return err
	}
	for _, f := range strings.Split(string(ls), "\x00") {
		if path.Base(f) != "go.mod" {
			continue
		}
		mod, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return err
		}
		if cgwRequiresHugo(mod) {
			s.hugoPinners = append(s.hugoPinners, f)
		}
	}
	args := strings.Fields(pattern)
	if len(args) != 4 || args[0] != "go" || args[1] != "list" || args[2] != "-deps" {
		return fmt.Errorf("the guard runs go list -deps <pattern>, not %q", pattern)
	}
	out, err := cgwRun(filepath.Join(root, "src", "harness"), "go", "list", "-deps", "-json", args[3])
	if err != nil {
		return err
	}
	if s.deps, err = archtest.Parse(bytes.NewReader(out)); err != nil {
		return err
	}
	for _, r := range archtest.Rules {
		if r.Module == archtest.HarnessModule && strings.HasPrefix(r.Name, cgwHugoRule) {
			s.hugoViolations = r.Check(s.deps)
			return nil
		}
	}
	return fmt.Errorf("archtest has no rule %q", cgwHugoRule)
}

func (s *cgwState) pinnedAsTool(rel string) error {
	mod := string(s.hugoMod)
	if !strings.Contains(mod, "\ntool "+cgwHugoModule+"\n") || !strings.Contains(mod, "\t"+cgwHugoModule+" v") {
		return fmt.Errorf("%s does not pin %s as its tool", rel, cgwHugoModule)
	}
	return nil
}

func (s *cgwState) harnessNoHugo(rel string) error {
	if cgwRequiresHugo(s.harnessMod) {
		return fmt.Errorf("%s requires %s", rel, cgwHugoModule)
	}
	return nil
}

func (s *cgwState) onlyPinner(rel string) error {
	if !slices.Equal(s.hugoPinners, []string{rel}) {
		return fmt.Errorf("committed go.mod files requiring Hugo: %q, want only %q", s.hugoPinners, rel)
	}
	return nil
}

func (s *cgwState) dshListNoHugo() error {
	if !slices.ContainsFunc(s.deps, func(p archtest.Package) bool { return p.ImportPath == archtest.DshCommand }) {
		return fmt.Errorf("go list -deps ./cmd/dsh did not list %s (%d packages)", archtest.DshCommand, len(s.deps))
	}
	for _, p := range s.deps {
		if p.ImportPath == cgwHugoModule || strings.HasPrefix(p.ImportPath, cgwHugoModule+"/") {
			return fmt.Errorf("dsh depends on Hugo package %s", p.ImportPath)
		}
	}
	if len(s.hugoViolations) > 0 {
		return fmt.Errorf("%s:\n%s", cgwHugoRule, strings.Join(s.hugoViolations, "\n"))
	}
	return nil
}

// ---- Scenario: Operator guide covers the lifecycle ----

func (s *cgwState) builtSite() error {
	dir, err := cgwBuildSite()
	if err != nil {
		return fmt.Errorf("the site build failed: %w", err)
	}
	s.site = dir
	return nil
}

func (s *cgwState) guideRendered(page string) error {
	data, err := os.ReadFile(filepath.Join(s.site, filepath.FromSlash(page), "index.html"))
	if err != nil {
		return err
	}
	start, end := bytes.Index(data, []byte("<main>")), bytes.Index(data, []byte("</main>"))
	if start < 0 || end < start {
		return fmt.Errorf("%s has no <main>", page)
	}
	s.guide = append(bytes.Clone(data[start:end+len("</main>")]), '\n')
	return nil
}

func (s *cgwState) equalsGolden(rel string) error {
	want, err := cgwRead(rel)
	if err != nil {
		return err
	}
	if !bytes.Equal(s.guide, want) {
		return fmt.Errorf("the rendered operator guide differs from %s; rerun the tools/hugo test with -update and review", rel)
	}
	return nil
}

var cgwGuideSections = []string{"install", "first-start", "upgrade", "uninstall", "runtime-prerequisites"}

// cgwLifecycleProblems names each lifecycle section a rendered guide lacks, and
// an uninstall section that does not keep the harness home.
func cgwLifecycleProblems(guide []byte) []string {
	var bad []string
	for _, sec := range cgwGuideSections {
		if !bytes.Contains(guide, []byte(`<h2 id="`+sec+`">`)) {
			bad = append(bad, "no "+sec+" section")
		}
	}
	i := bytes.Index(guide, []byte(`<h2 id="uninstall">`))
	if i < 0 {
		return append(bad, "no uninstall section to keep the harness home")
	}
	uninstall, _, _ := bytes.Cut(guide[i+1:], []byte("<h2 "))
	if !bytes.Contains(uninstall, []byte(cgwHarnessHome)) {
		bad = append(bad, "the uninstall section does not keep the harness home")
	}
	return bad
}

func (s *cgwState) hasSections() error {
	for _, p := range cgwLifecycleProblems(s.guide) {
		if strings.HasPrefix(p, "no ") {
			return errors.New("the rendered guide has " + p)
		}
	}
	return nil
}

func (s *cgwState) uninstallKeepsHome() error {
	if bad := cgwLifecycleProblems(s.guide); len(bad) > 0 {
		return fmt.Errorf("%q", bad)
	}
	return nil
}

func (s *cgwState) droppedHomeFails() error {
	if !bytes.Contains(s.guide, []byte(cgwHarnessHome)) {
		return errors.New("the rendered guide never says " + cgwHarnessHome)
	}
	tampered := bytes.ReplaceAll(s.guide, []byte(cgwHarnessHome), []byte("the harness home goes"))
	bad := cgwLifecycleProblems(tampered)
	if !slices.Contains(bad, "the uninstall section does not keep the harness home") {
		return fmt.Errorf("a guide that drops the harness home passes the lifecycle check: %q", bad)
	}
	if err := s.equalsGoldenBytes(tampered); err == nil {
		return errors.New("a guide that drops the harness home still equals the golden")
	}
	return nil
}

func (s *cgwState) equalsGoldenBytes(got []byte) error {
	want, err := cgwRead("tools/hugo/testdata/site/operator-guide.golden")
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("differs")
	}
	return nil
}

// ---- Scenario: First deployment live ----

var cgwHexCommit = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// cgwEvidenceCommit is the deployed commit the Pages row of DH-S-46's evidence
// records, or an error naming the row's state.
func cgwEvidenceCommit() (string, error) {
	data, err := cgwRead("docs/stories/harness-DSH-M4/evidence/DH-S-46.md")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "| Pages deployment") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 5 {
			break
		}
		c := strings.Trim(strings.TrimSpace(cells[3]), "`")
		if !cgwHexCommit.MatchString(c) {
			return "", fmt.Errorf("evidence/DH-S-46.md records no deployed commit for Pages (%q); set %s", c, cgwPagesSHAEnv)
		}
		return c, nil
	}
	return "", errors.New("evidence/DH-S-46.md has no Pages deployment row")
}

// cgwSiteBase is the site's base URL from website/hugo.toml.
func cgwSiteBase() (*url.URL, error) {
	data, err := cgwRead("website/hugo.toml")
	if err != nil {
		return nil, err
	}
	m := regexp.MustCompile(`(?m)^baseURL\s*=\s*"([^"]+)"`).FindSubmatch(data)
	if m == nil {
		return nil, errors.New("website/hugo.toml has no baseURL")
	}
	return url.Parse(string(m[1]))
}

// cgwDeployShape checks what docs.yml deploys: the Hugo build, plus a commit.txt
// that only the workflow writes, from GITHUB_SHA, uploaded and deployed to Pages.
func cgwDeployShape() error {
	data, err := cgwRead(".github/workflows/docs.yml")
	if err != nil {
		return err
	}
	wf := string(data)
	for _, want := range []string{
		`go -C tools/hugo tool hugo --source ../../website --panicOnWarning --destination "$RUNNER_TEMP/site"`,
		`printf '%s\n' "$GITHUB_SHA" > "$RUNNER_TEMP/site/commit.txt"`,
		"path: ${{ runner.temp }}/site",
		"actions/deploy-pages@",
	} {
		if !strings.Contains(wf, want) {
			return fmt.Errorf("docs.yml no longer has %q", want)
		}
	}
	return nil
}

// artifactHost serves the site docs.yml builds from an in-process host under the
// baseURL path. It checks the deployment artifact only: it has no deployment
// identity and proves nothing about GitHub Pages.
func (s *cgwState) artifactHost() error {
	if err := cgwDeployShape(); err != nil {
		return err
	}
	base, err := cgwSiteBase()
	if err != nil {
		return err
	}
	if err := s.builtSite(); err != nil {
		return err
	}
	prefix := strings.TrimSuffix(base.Path, "/")
	mux := http.NewServeMux()
	mux.Handle(prefix+"/", http.StripPrefix(prefix, http.FileServer(http.Dir(s.site))))
	s.server = httptest.NewServer(mux)
	if s.siteURL, err = url.Parse(s.server.URL + prefix + "/"); err != nil {
		return err
	}
	s.client = &http.Client{Timeout: 30 * time.Second}
	return s.preflight()
}

// artifactCommitFromWorkflow: the Hugo build writes no commit.txt of its own, so
// the deployed commit can come only from the workflow's GITHUB_SHA (checked by
// cgwDeployShape), and the artifact host serves none.
func (s *cgwState) artifactCommitFromWorkflow() error {
	if err := cgwDeployShape(); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.site, "commit.txt")); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the Hugo build itself holds a commit.txt (%v); only docs.yml may write it", err)
	}
	status, _, err := s.get(s.siteURL.ResolveReference(&url.URL{Path: "commit.txt"}))
	if err != nil {
		return err
	}
	if status != http.StatusNotFound {
		return fmt.Errorf("the artifact host serves a commit.txt (%d) the build never wrote", status)
	}
	return nil
}

// cgwPagesTarget is the live site URL: raw (DSH_PAGES_URL) when set, else base
// (website/hugo.toml's baseURL), with a trailing slash. The Hugo build bakes
// every link from base's path, so an override serving the site under another
// path (a custom domain root, say) could never link the required pages; it is
// rejected here rather than failing later as a misleading missing-link error.
func cgwPagesTarget(raw string, base *url.URL) (*url.URL, error) {
	slash := func(p string) string {
		if !strings.HasSuffix(p, "/") {
			p += "/"
		}
		return p
	}
	u := *base
	if raw != "" {
		o, err := url.Parse(raw)
		if err != nil || !o.IsAbs() {
			return nil, fmt.Errorf("%s=%q is not an absolute URL", cgwPagesURLEnv, raw)
		}
		if slash(o.Path) != slash(base.Path) {
			return nil, fmt.Errorf("%s=%q serves the site under path %q, but website/hugo.toml's baseURL %q bakes every link under %q; the override must keep that path",
				cgwPagesURLEnv, raw, slash(o.Path), base, slash(base.Path))
		}
		u = *o
	}
	u.Path = slash(u.Path)
	return &u, nil
}

// pagesDeployment targets the real GitHub Pages site only: DSH_PAGES_URL, else
// website/hugo.toml's baseURL. An override must keep baseURL's path (see
// cgwPagesTarget). A preflight HEAD that does not answer 200 fails the
// scenario: it is required and never skipped.
func (s *cgwState) pagesDeployment() error {
	s.client = &http.Client{Timeout: 30 * time.Second}
	base, err := cgwSiteBase()
	if err != nil {
		return err
	}
	if s.siteURL, err = cgwPagesTarget(strings.TrimSpace(os.Getenv(cgwPagesURLEnv)), base); err != nil {
		return err
	}
	if err := s.preflight(); err != nil {
		return fmt.Errorf("website-host %s: %w (GitHub Pages must serve the site; set %s for another provided site)", s.siteURL, err, cgwPagesURLEnv)
	}
	if s.recorded = strings.TrimSpace(os.Getenv(cgwPagesSHAEnv)); s.recorded == "" {
		if s.recorded, err = cgwEvidenceCommit(); err != nil {
			return err
		}
	}
	if !cgwHexCommit.MatchString(s.recorded) {
		return fmt.Errorf("the recorded commit %q is not a commit id", s.recorded)
	}
	return nil
}

// preflight is the HEAD request on the site URL, which must answer 200.
func (s *cgwState) preflight() error {
	req, err := http.NewRequest(http.MethodHead, s.siteURL.String(), nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("preflight HEAD %s: %w", s.siteURL, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("preflight HEAD %s returned %d", s.siteURL, resp.StatusCode)
	}
	return nil
}

func (s *cgwState) get(u *url.URL) (int, []byte, error) {
	resp, err := s.client.Get(u.String())
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

func (s *cgwState) fetchSite() error {
	status, body, err := s.get(s.siteURL)
	if err != nil {
		return fmt.Errorf("GET %s: %w", s.siteURL, err)
	}
	s.status, s.index = status, body
	return nil
}

func (s *cgwState) returns200() error {
	if s.status != http.StatusOK {
		return fmt.Errorf("GET %s returned %d", s.siteURL, s.status)
	}
	return nil
}

var cgwHref = regexp.MustCompile(`\shref="([^"]*)"`)

func (s *cgwState) indexLinks() error {
	have := map[string]*url.URL{}
	for _, m := range cgwHref.FindAllSubmatch(s.index, -1) {
		ref, err := url.Parse(html.UnescapeString(string(m[1])))
		if err != nil {
			continue
		}
		u := s.siteURL.ResolveReference(ref)
		if u.Host == s.siteURL.Host {
			u.Fragment = ""
			have[u.Path] = u
		}
	}
	base := s.siteURL.Path
	want := []string{base + "operator/guide/"}
	for _, f := range []string{catalogs.ToolsFile, catalogs.EventsFile, catalogs.ConfigurationFile,
		catalogs.ServicesFile, catalogs.CommandsFile, catalogs.PersistedFile} {
		want = append(want, base+"reference/"+strings.TrimSuffix(f, ".md")+"/")
	}
	// The protocol reference, which website/hugo.toml mounts from src/sdk/protocol/REFERENCE.md.
	want = append(want, base+"reference/protocol/")
	var missing []string
	s.linked = nil
	for _, w := range want {
		if u, ok := have[w]; ok {
			s.linked = append(s.linked, u)
		} else {
			missing = append(missing, w)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the index at %s does not link %q", s.siteURL, missing)
	}
	return nil
}

func (s *cgwState) linkedPagesOK() error {
	for _, u := range s.linked {
		status, body, err := s.get(u)
		if err != nil {
			return fmt.Errorf("GET %s: %w", u, err)
		}
		if status != http.StatusOK || !bytes.Contains(body, []byte("<main>")) {
			return fmt.Errorf("GET %s returned %d (%d bytes) and no page", u, status, len(body))
		}
	}
	return nil
}

// cgwKnownLimit names a DH-S-47 known-limits page in a link's path or text,
// whatever section 47.16 publishes the pages under.
var (
	cgwKnownLimit = regexp.MustCompile(`(?i)known[-_ ]?limit`)
	cgwAnchor     = regexp.MustCompile(`(?is)<a\s[^>]*\bhref="([^"]*)"[^>]*>(.*?)</a>`)
)

// cgwKnownLimitLinks returns every link of the index whose target or text names
// a known-limits page.
func cgwKnownLimitLinks(index []byte) []string {
	var out []string
	for _, m := range cgwAnchor.FindAllSubmatch(index, -1) {
		href, text := html.UnescapeString(string(m[1])), html.UnescapeString(string(m[2]))
		if p, err := url.PathUnescape(href); err == nil {
			href = p
		}
		if cgwKnownLimit.MatchString(href) || cgwKnownLimit.MatchString(text) {
			out = append(out, href)
		}
	}
	return out
}

// noKnownLimitsYet is the DH-S-46 clause "the deployment is not blocked by the
// missing known-limits pages, which the index does not yet link": the live site
// answered 200 and linked every required page (the steps before it) while its
// index links no known-limits page. It belongs to the first deployment only;
// the DH-S-47 redeployment adds those links by design.
func (s *cgwState) noKnownLimitsYet() error {
	if s.status != http.StatusOK || len(s.linked) == 0 {
		return errors.New("the site did not answer with an index linking the required pages, so the deployment is blocked")
	}
	if got := cgwKnownLimitLinks(s.index); len(got) > 0 {
		return fmt.Errorf("the index at %s already links known-limits pages %q; this is not the first (DH-S-46) deployment", s.siteURL, got)
	}
	return nil
}

func (s *cgwState) deployedCommit() error {
	if s.server != nil || s.recorded == "" {
		return errors.New("only the live Pages site has a deployed commit to compare with the recorded one")
	}
	u := s.siteURL.ResolveReference(&url.URL{Path: "commit.txt"})
	status, body, err := s.get(u)
	if err != nil {
		return fmt.Errorf("GET %s: %w", u, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET %s returned %d", u, status)
	}
	got := strings.TrimSpace(string(body))
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(got) {
		return fmt.Errorf("%s holds %q, not a full commit id", u, got)
	}
	// The record may abbreviate the commit (at least 7 hex digits).
	if !strings.HasPrefix(got, s.recorded) {
		return fmt.Errorf("the deployed commit %s is not the recorded %s", got, s.recorded)
	}
	return nil
}

func InitializeScenario_signed_release_and_known_limits_catalogues_operator_guide_and_documentation_website(ctx *godog.ScenarioContext) {
	s := &cgwState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = cgwState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.server != nil {
			s.server.Close()
		}
		if s.tmp != "" {
			_ = os.RemoveAll(s.tmp)
		}
		return c, nil
	})

	ctx.Step(`^the registries of the built binary$`, s.registries)
	ctx.Step(`^tools/catalog regenerates tools, events, configuration, services, commands and persisted types$`, s.regenerate)
	ctx.Step(`^the index and the six catalogues are rendered$`, s.indexAndSixRendered)
	ctx.Step(`^each output equals its committed file under "([^"]*)" byte for byte$`, s.equalsCommitted)
	ctx.Step(`^no committed page under "([^"]*)" is left ungenerated$`, s.noStalePage)
	ctx.Step(`^a fake tool "([^"]*)" is added to the registry and the catalogues are regenerated$`, s.addFakeTool)
	ctx.Step(`^the tools catalogue differs from its committed file and lists "([^"]*)"$`, s.toolsDiffersAndLists)
	ctx.Step(`^every other catalogue is unchanged by the fake tool$`, s.othersUnchanged)

	ctx.Step(`^the committed "([^"]*)" and the tools module "([^"]*)"$`, s.committedModules)
	ctx.Step(`^the dependency guard reads them and runs "([^"]*)"$`, s.guardRuns)
	ctx.Step(`^Hugo is pinned as a tool in "([^"]*)"$`, s.pinnedAsTool)
	ctx.Step(`^"([^"]*)" does not require Hugo$`, s.harnessNoHugo)
	ctx.Step(`^of every committed go\.mod only "([^"]*)" requires Hugo$`, s.onlyPinner)
	ctx.Step(`^the dsh dependency list names cmd/dsh and no Hugo package$`, s.dshListNoHugo)

	ctx.Step(`^the built site$`, s.builtSite)
	ctx.Step(`^the guide page "([^"]*)" is rendered$`, s.guideRendered)
	ctx.Step(`^it equals its golden "([^"]*)"$`, s.equalsGolden)
	ctx.Step(`^it contains the sections install, first start, upgrade, uninstall and runtime prerequisites$`, s.hasSections)
	ctx.Step(`^the uninstall section states that the harness home is kept$`, s.uninstallKeepsHome)
	ctx.Step(`^a rendered guide whose uninstall section drops the harness home fails the lifecycle check$`, s.droppedHomeFails)

	ctx.Step(`^the site artifact docs\.yml deploys, served by an in-process host under the baseURL path$`, s.artifactHost)
	ctx.Step(`^the artifact's site URL is fetched$`, s.fetchSite)
	ctx.Step(`^the artifact holds no commit of its own, only the one docs\.yml records from GITHUB_SHA$`, s.artifactCommitFromWorkflow)

	ctx.Step(`^the Pages deployment$`, s.pagesDeployment)
	ctx.Step(`^the site URL is fetched$`, s.fetchSite)
	ctx.Step(`^it returns 200$`, s.returns200)
	ctx.Step(`^the index links the operator guide, the catalogues and the protocol reference$`, s.indexLinks)
	ctx.Step(`^every linked page returns 200$`, s.linkedPagesOK)
	ctx.Step(`^the deployed commit equals the recorded one$`, s.deployedCommit)
	ctx.Step(`^the deployment is not blocked by the missing known-limits pages, which the index does not yet link$`, s.noKnownLimitsYet)
}

func TestE2E_signed_release_and_known_limits_catalogues_operator_guide_and_documentation_website(t *testing.T) {
	tags, err := cgwTags()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("catalogue and website rows (tags %q)", tags)
	cgwOuterT = t
	t.Cleanup(func() {
		if cgwSiteDir != "" {
			_ = os.RemoveAll(cgwSiteDir)
		}
	})
	suite := godog.TestSuite{
		Name:                "signed_release_and_known_limits_catalogues_operator_guide_and_documentation_website",
		ScenarioInitializer: InitializeScenario_signed_release_and_known_limits_catalogues_operator_guide_and_documentation_website,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"signed_release_and_known_limits_catalogues_operator_guide_and_documentation_website.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}

func TestCgwKnownLimitLinks(t *testing.T) {
	cases := []struct {
		name, index string
		want        []string
	}{
		{name: "guide, catalogues and protocol only", index: `<a class="site" href="/x/">dsh</a>
<a href="/x/operator/guide/">Operator guide</a><a href="/x/reference/protocol/">Protocol</a>
<a href="/x/reference/tools/">Tools</a><a href="/x/harness/">Harness</a>`},
		{name: "known-limits path", index: `<a href="/x/known-limits/">Limits</a>`, want: []string{"/x/known-limits/"}},
		{name: "known limits text", index: `<a href="/x/harness/debt/">Known Limits</a>`, want: []string{"/x/harness/debt/"}},
		{name: "escaped path", index: `<a href="/x/Known%5FLimits/">x</a>`, want: []string{"/x/Known_Limits/"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := cgwKnownLimitLinks([]byte(c.index)); !slices.Equal(got, c.want) {
				t.Fatalf("cgwKnownLimitLinks() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCgwPagesTarget_overridePath(t *testing.T) {
	base, _ := url.Parse("https://smartpcr.github.io/agent-plugin/")
	cases := []struct {
		name, raw, want string
		wantErr         bool
	}{
		{name: "no override uses baseURL", want: "https://smartpcr.github.io/agent-plugin/"},
		{name: "same path on another host", raw: "https://mirror.test/agent-plugin", want: "https://mirror.test/agent-plugin/"},
		{name: "custom domain root is rejected", raw: "https://docs.example/", wantErr: true},
		{name: "deeper path is rejected", raw: "https://mirror.test/agent-plugin/v2/", wantErr: true},
		{name: "relative url is rejected", raw: "/agent-plugin/", wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := cgwPagesTarget(c.raw, base)
			if c.wantErr {
				if err == nil {
					t.Fatalf("cgwPagesTarget(%q) = %s, want an error", c.raw, got)
				}
				return
			}
			if err != nil || got.String() != c.want {
				t.Fatalf("cgwPagesTarget(%q) = %v, %v; want %q", c.raw, got, err, c.want)
			}
		})
	}
	if base.String() != "https://smartpcr.github.io/agent-plugin/" {
		t.Fatalf("cgwPagesTarget mutated base to %s", base)
	}
}

func TestCgwTags_venueSelection(t *testing.T) {
	unset := func(t *testing.T, k string) {
		t.Helper()
		if prev, ok := os.LookupEnv(k); ok {
			t.Cleanup(func() { os.Setenv(k, prev) })
		} else {
			t.Cleanup(func() { os.Unsetenv(k) })
		}
		os.Unsetenv(k)
	}
	cases := []struct {
		name, venues, pagesURL, want string
		unsetVenues, wantErr         bool
	}{
		{name: "default runs gate only", unsetVenues: true, want: "~@venue:guarded"},
		{name: "DSH_PAGES_URL adds guarded", unsetVenues: true, pagesURL: "https://example.test/x/", want: ""},
		{name: "blank DSH_PAGES_URL stays gate only", unsetVenues: true, pagesURL: "   ", want: "~@venue:guarded"},
		{name: "guarded only", venues: "guarded", want: "~@venue:gate"},
		{name: "explicit gate wins over pages url", venues: "gate", pagesURL: "https://example.test/x/", want: "~@venue:guarded"},
		{name: "both", venues: " gate , guarded ", want: ""},
		{name: "typo fails", venues: "gaurded", wantErr: true},
		{name: "empty fails", venues: "", wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			unset(t, cgwVenuesEnv)
			unset(t, cgwPagesURLEnv)
			if !c.unsetVenues {
				os.Setenv(cgwVenuesEnv, c.venues)
			}
			if c.pagesURL != "" {
				os.Setenv(cgwPagesURLEnv, c.pagesURL)
			}
			got, err := cgwTags()
			if c.wantErr {
				if err == nil {
					t.Fatalf("cgwTags() = %q, want an error", got)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("cgwTags() = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}
