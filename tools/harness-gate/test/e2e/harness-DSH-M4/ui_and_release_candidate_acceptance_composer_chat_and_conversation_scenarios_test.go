//go:build e2e

package e2e

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The harness:DSH-M4 Stage 10.3 suite (composer, chat and conversation, DH-S-48
// steps 48.6 to 48.10). Each row runs the scenario test its //dsh:scenario marker
// names, in src/harness under -tags scenario, with DSH_REQUIRE_SCENARIOS=<row>
// (a missing operator input fails the row, never skips it) against:
//
//   - the release candidate: the operator's DSH_BIN and DSH_RELEASE_TAG when both
//     are set, else (neither set; one alone is refused) the local stand-in of the
//     Stage 10.1 suite (rcpWorld)
//     installed by the real "harness-gate rc-preflight"; either way its
//     dsh-rc.manifest must pass the release-candidate preflight (acceptance.S48Probe);
//   - the claude-code route, signed in: one tiny "claude -p" completion;
//   - the pinned Chromium: DSH_BROWSER, else ccsCfTVersion of Chrome for Testing
//     downloaded into the user cache (the repository's pin, DH-S-22 suite);
//   - for the Firefox row, the pinned Firefox: DSH_FIREFOX, else ccsFirefoxVersion
//     of Mozilla's release downloaded into the user cache (ccsFirefox).
//
// DH-E-LEXICAL-1 and DH-E-JOBS-5 in Chromium, and DH-E-LEXICAL-1 in Firefox
// (over Marionette, its input method through nsITextInputProcessor, "-engine
// firefox"), are driven by testdata/ccsdriver (built with "go build -overlay"
// inside src/harness, where chromedp is) unless the operator sets the row's UI
// input (ccsDriven, DSH_SCENARIO_LEXICAL1_FIREFOX_UI); every other row uses the
// operator's inputs as
// docs/stories/harness-DSH-M4/evidence/DH-S-48.md lists them. The page-created
// sessions run on the route through testdata/composer-layer.yml, and JOBS-5's
// with the file and shell tools through testdata/jobs5-layer.yml.

const (
	ccsRoute          = "claude-code"
	ccsCfTVersion     = "158.0.8127.88"
	ccsFirefoxVersion = "140.0.2"
	ccsModelEnv       = "DSH_SCENARIO_CLAUDE_CODE_MODEL"
	ccsDefaultModel   = "sonnet" // tools/harness-gate/inputs/s17.env
	ccsLexicalUIEnv   = "DSH_SCENARIO_LEXICAL1_UI"
	ccsFirefoxUIEnv   = "DSH_SCENARIO_LEXICAL1_FIREFOX_UI"
	ccsLayerEnv       = "DSH_SCENARIO_COMPOSER_LAYER"
	ccsRowTimeout     = 45 * time.Minute
	ccsLexicalRowID   = "DH-E-LEXICAL-1"
	ccsScenariosPath  = "internal/testkit/scenarios"
)

var ccsSteps = []string{"48.6", "48.7", "48.8", "48.9", "48.10"}

// ccsOnce builds one shared resource once per test run.
type ccsOnce struct {
	once sync.Once
	val  string
	err  error
}

func (o *ccsOnce) get(f func() (string, error)) (string, error) {
	o.once.Do(func() { o.val, o.err = f() })
	return o.val, o.err
}

var (
	ccsCand, ccsModel, ccsChrome, ccsFox, ccsDriver ccsOnce
	ccsCandWorld                                    = &rcpWorld{}
	ccsTag                                          string // the candidate's release tag
	ccsTmpMu                                        sync.Mutex
	ccsTmp                                          []string
)

func ccsTempDir(pattern string) (string, error) {
	d, err := os.MkdirTemp("", pattern)
	if err == nil {
		ccsTmpMu.Lock()
		ccsTmp = append(ccsTmp, d)
		ccsTmpMu.Unlock()
	}
	return d, err
}

func ccsLane() string {
	if runtime.GOOS == "windows" {
		return "win"
	}
	return "wsl"
}

// ccsRows are the DH-S-48 rows of this host's lane in steps 48.6 to 48.10.
func ccsRows() ([]acceptance.AcceptanceRow, error) {
	rows, err := acceptance.SelectS48(ccsLane(), nil)
	return slices.DeleteFunc(rows, func(r acceptance.AcceptanceRow) bool { return !slices.Contains(ccsSteps, r.Step) }), err
}

var ccsMarker = regexp.MustCompile(`(?m)^//dsh:scenario (DH-E-[A-Z0-9-]+)\s*\nfunc (Test\w+)\(`)

// ccsTests maps each scenario ID to the test its //dsh:scenario marker names.
func ccsTests() (map[string]string, error) {
	root, err := rcpRepoRoot()
	if err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(root, "src", "harness", filepath.FromSlash(ccsScenariosPath), "*_test.go"))
	if err != nil {
		return nil, err
	}
	tests := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, m := range ccsMarker.FindAllStringSubmatch(strings.ReplaceAll(string(data), "\r\n", "\n"), -1) {
			tests[m[1]] = m[2]
		}
	}
	return tests, nil
}

// ccsCandidate is the candidate every row runs against: the operator's, when
// DSH_BIN and DSH_RELEASE_TAG are both set (as rc-preflight installed it), else,
// when neither is set, the stand-in installed with rc-preflight once. One set
// without the other is an incomplete candidate and is refused, never replaced
// by the stand-in. Either candidate is checked as the DH-S-48 release-candidate
// preflight does before any row runs.
func ccsCandidate() (string, error) {
	return ccsCand.get(func() (string, error) {
		bin, tag := os.Getenv(acceptance.BinEnv), os.Getenv(acceptance.ReleaseTagEnv)
		if (bin == "") != (tag == "") {
			set, unset := acceptance.BinEnv, acceptance.ReleaseTagEnv
			if bin == "" {
				set, unset = unset, set
			}
			return "", fmt.Errorf("preflight release-candidate: %s is set but %s is not; set both for the operator's candidate, or neither for the rc-preflight stand-in", set, unset)
		}
		if bin == "" {
			w := ccsCandWorld
			if err := w.standInCandidate(publish.ReleaseChecksumFile); err != nil {
				return "", err
			}
			if err := w.runRCPreflight(); err != nil {
				return "", err
			}
			if err := w.rowPasses(); err != nil {
				return "", err
			}
			bin, tag = filepath.Join(w.installed, publish.CandidateBinary(rcpPlatform())), w.tag
		}
		env := map[string]string{acceptance.BinEnv: bin, acceptance.ReleaseTagEnv: tag}
		p := acceptance.S48Probe{S39Probe: acceptance.HostS39Probe(nil)}
		p.Getenv = func(k string) string { return env[k] }
		id, err := p.CheckIdentify(context.Background(), acceptance.ServiceReleaseCandidate)
		if err != nil {
			return "", fmt.Errorf("preflight release-candidate: %w", err)
		}
		fmt.Printf("    [preflight: release-candidate: %s]\n", id)
		ccsTag = tag
		return bin, nil
	})
}

// ccsModelRoute is the service:model-route-claude-code preflight: one tiny
// completion through the signed-in client.
func ccsModelRoute() error {
	_, err := ccsModel.get(func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "claude", "-p", "Reply with the single word: ok", "--no-session-persistence").CombinedOutput()
		if err != nil || !strings.Contains(strings.ToLower(string(out)), "ok") {
			return "", fmt.Errorf("preflight model-route-%s: claude -p: %v\n%s", ccsRoute, err, out)
		}
		fmt.Printf("    [preflight: model-route-%s: %q]\n", ccsRoute, strings.TrimSpace(string(out)))
		return "", nil
	})
	return err
}

// ccsChromium is DSH_BROWSER, else the pinned Chrome for Testing, downloaded once
// into the user cache.
func ccsChromium() (string, error) {
	return ccsChrome.get(func() (string, error) {
		if b := strings.TrimSpace(os.Getenv(acceptance.BrowserEnv)); b != "" {
			if _, err := os.Stat(b); err != nil {
				return "", fmt.Errorf("%s=%s: %v", acceptance.BrowserEnv, b, err)
			}
			return b, nil
		}
		plat, ok := map[string]string{"windows/amd64": "win64", "linux/amd64": "linux64"}[rcpPlatform()]
		if !ok {
			return "", fmt.Errorf("%s is not set and Chrome for Testing has no pinned build here (%s)", acceptance.BrowserEnv, rcpPlatform())
		}
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		dir := filepath.Join(cache, "dsh-e2e", "chrome-for-testing", ccsCfTVersion, "chrome-"+plat)
		exe := filepath.Join(dir, "chrome-"+plat, rcpExe("chrome"))
		if _, err := os.Stat(exe); err != nil {
			url := fmt.Sprintf("https://storage.googleapis.com/chrome-for-testing-public/%s/%s/chrome-%s.zip", ccsCfTVersion, plat, plat)
			if err := ccsUnzip(url, dir); err != nil {
				return "", fmt.Errorf("pinned Chromium: %s: %w", url, err)
			}
		}
		fmt.Printf("    [preflight: chromium: Chrome for Testing %s at %s]\n", ccsCfTVersion, exe)
		return exe, nil
	})
}

func ccsUnzip(url, dir string) error {
	data, err := ccsGet(url)
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	tmp := dir + ".part"
	_ = os.RemoveAll(tmp)
	for _, f := range zr.File {
		dst := filepath.Join(tmp, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(dst, tmp+string(filepath.Separator)) {
			return fmt.Errorf("zip entry %q leaves %s", f.Name, tmp)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode().Perm()|0o600)
		if err == nil {
			_, err = io.Copy(out, rc)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
		}
		rc.Close()
		if err != nil {
			return err
		}
	}
	_ = os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}

func ccsGet(url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// ccsFirefox is DSH_FIREFOX, else the pinned Firefox (ccsFirefoxVersion, the
// DH-S-22 pin) downloaded once into the user cache and unpacked without an
// install: the Windows installer's /ExtractDir, the Linux archive's tar.
func ccsFirefox() (string, error) {
	return ccsFox.get(func() (string, error) {
		if b := strings.TrimSpace(os.Getenv(acceptance.FirefoxEnv)); b != "" {
			return b, nil
		}
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		dir := filepath.Join(cache, "dsh-e2e", "firefox", ccsFirefoxVersion)
		base := "https://ftp.mozilla.org/pub/firefox/releases/" + ccsFirefoxVersion
		var exe, url, archive string
		var unpack []string
		switch rcpPlatform() {
		case "windows/amd64":
			exe, url, archive = filepath.Join(dir, "x", "core", "firefox.exe"), base+"/win64/en-US/Firefox%20Setup%20"+ccsFirefoxVersion+".exe", filepath.Join(dir, "setup.exe")
			unpack = []string{archive, "/ExtractDir=" + filepath.Join(dir, "x")}
		case "linux/amd64":
			exe, url, archive = filepath.Join(dir, "firefox", "firefox"), base+"/linux-x86_64/en-US/firefox-"+ccsFirefoxVersion+".tar.xz", filepath.Join(dir, "firefox.tar.xz")
			unpack = []string{"tar", "-xJf", archive, "-C", dir}
		default:
			return "", fmt.Errorf("%s is not set and Firefox %s has no pinned build here (%s)", acceptance.FirefoxEnv, ccsFirefoxVersion, rcpPlatform())
		}
		if _, err := os.Stat(exe); err != nil {
			data, err := ccsGet(url)
			if err == nil {
				err = os.MkdirAll(dir, 0o755)
			}
			if err == nil {
				err = os.WriteFile(archive, data, 0o755)
			}
			if err == nil {
				var out []byte
				if out, err = exec.Command(unpack[0], unpack[1:]...).CombinedOutput(); err != nil {
					err = fmt.Errorf("%v: %v\n%s", unpack, err, out)
				}
			}
			if err != nil {
				return "", fmt.Errorf("pinned Firefox: %s: %w", url, err)
			}
		}
		fmt.Printf("    [preflight: firefox: Firefox %s at %s]\n", ccsFirefoxVersion, exe)
		return exe, nil
	})
}

// ccsDriverBin builds testdata/ccsdriver once, overlaid into src/harness.
func ccsDriverBin() (string, error) {
	return ccsDriver.get(func() (string, error) {
		root, err := rcpRepoRoot()
		if err != nil {
			return "", err
		}
		mod, err := rcpModuleRoot()
		if err != nil {
			return "", err
		}
		dir, err := ccsTempDir("dsh-e2e-ccsdriver-")
		if err != nil {
			return "", err
		}
		harness := filepath.Join(root, "src", "harness")
		src := filepath.Join(mod, "test", "e2e", "harness-DSH-M4", "testdata", "ccsdriver")
		overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {
			filepath.Join(harness, "internal", "testkit", "ccsdriver", "main.go"):     filepath.Join(src, "main.go"),
			filepath.Join(harness, "internal", "testkit", "ccsdriver", "jobs5.go"):    filepath.Join(src, "jobs5.go"),
			filepath.Join(harness, "internal", "testkit", "ccsdriver", "firefox.go"):  filepath.Join(src, "firefox.go"),
			filepath.Join(harness, "internal", "testkit", "browser", "zz_ccs_ctx.go"): filepath.Join(src, "ctx.go"),
		}})
		path := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(path, overlay, 0o600); err != nil {
			return "", err
		}
		exe := filepath.Join(dir, rcpExe("ccsdriver"))
		return exe, rcpGoBuild(harness, "-overlay", path, "-o", exe, "./internal/testkit/ccsdriver")
	})
}

// ccsLayer writes testdata/<name> with the route and model expanded.
func ccsLayer(dir, name, model string) (string, error) {
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		return "", err
	}
	text := strings.NewReplacer("{route}", ccsRoute, "{model}", model).Replace(string(data))
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(text), 0o600)
}

// ccsKeepReport is cmd followed by a copy of the report it wrote to {out} into
// path, so the suite can read the report the scenario consumed.
func ccsKeepReport(cmd, path string) string {
	if runtime.GOOS == "windows" {
		return cmd + ` && copy /y "{out}" "` + path + `" >nul`
	}
	return cmd + ` && cp "{out}" '` + path + `'`
}

type ccsWorld struct {
	id, browser string
	dir         string
	out         string
	report      string // the composerReport the operator command wrote, kept
	result      string
	reason      string
	runErr      error // the row's go test run: nil only when it exited cleanly
}

func (w *ccsWorld) rowsSelected() error {
	_, err := ccsRows()
	return err
}

func (w *ccsWorld) rowsAre(table *godog.Table) error {
	rows, err := ccsRows()
	if err != nil {
		return err
	}
	tests, err := ccsTests()
	if err != nil {
		return err
	}
	var got, want []string
	for _, r := range rows {
		got = append(got, r.ID+" "+r.Step)
		if tests[r.ID] == "" {
			return fmt.Errorf("%s has no //dsh:scenario test in %s", r.ID, ccsScenariosPath)
		}
	}
	for _, r := range table.Rows[1:] {
		want = append(want, r.Cells[0].Value+" "+r.Cells[1].Value)
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("lane %s rows of steps 48.6..48.10 are\n  %q\nwant\n  %q", ccsLane(), got, want)
	}
	return nil
}

func (w *ccsWorld) candidate() error { _, err := ccsCandidate(); return err }

func (w *ccsWorld) modelRoute(route string) error {
	if route != ccsRoute {
		return fmt.Errorf("the suite signs in route %s, not %s", ccsRoute, route)
	}
	return ccsModelRoute()
}

func (w *ccsWorld) chromium() error {
	b, err := ccsChromium()
	w.browser = b
	return err
}

func (w *ccsWorld) firefox() error {
	ff, err := ccsFirefox()
	if err != nil {
		return err
	}
	p := acceptance.S48Probe{S39Probe: acceptance.HostS39Probe(nil)}
	p.Getenv = func(k string) string {
		if k == acceptance.FirefoxEnv {
			return ff
		}
		return os.Getenv(k)
	}
	if err := p.Check(context.Background(), acceptance.ServiceFirefox); err != nil {
		return fmt.Errorf("preflight firefox: %w", err)
	}
	w.browser = ff
	return nil
}

func (w *ccsWorld) runChromium(id, step string) error {
	rows, err := ccsRows()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(rows, func(r acceptance.AcceptanceRow) bool { return r.ID == id && r.Step == step }) {
		return fmt.Errorf("%s is not a step %s row of lane %s", id, step, ccsLane())
	}
	ui := ""
	if dr, ok := ccsDriven[id]; ok && os.Getenv(dr.uiEnv) == "" {
		exe, err := ccsDriverBin()
		if err != nil {
			return err
		}
		ui = `"` + exe + `" ` + dr.args
	}
	return w.run(id, ui)
}

// ccsDriven are the rows testdata/ccsdriver drives unless the operator sets
// the row's UI input: that input, its layer input (testdata/<layer>, unless the
// operator sets it) and the driver's mode and flags over the row's variables.
var ccsDriven = map[string]struct{ uiEnv, layerEnv, layer, args string }{
	ccsLexicalRowID: {ccsLexicalUIEnv, ccsLayerEnv, "composer-layer.yml",
		`lexical1 -signin "{signin}" -workspace "{workspace}" -file "{file}" -token "{token}" -browser "{browser}" -keep "{keep}" -out "{out}"`},
	"DH-E-JOBS-5": {"DSH_SCENARIO_JOBS5_UI", "DSH_SCENARIO_JOBS5_LAYER", "jobs5-layer.yml",
		`jobs5 -signin "{signin}" -workspace "{workspace}" -file "{file}" -prompt "{prompt}" -session "{session}" -phase "{phase}" -route "{route}" -model "{model}" -browser "{browser}" -keep "{keep}" -out "{out}"`},
}

// runFirefox runs DH-E-LEXICAL-1 in Firefox: the operator's
// DSH_SCENARIO_LEXICAL1_FIREFOX_UI, else testdata/ccsdriver over Marionette with
// Gecko's input method (nsITextInputProcessor).
func (w *ccsWorld) runFirefox() error {
	ui := os.Getenv(ccsFirefoxUIEnv)
	if ui == "" {
		exe, err := ccsDriverBin()
		if err != nil {
			return err
		}
		ui = `"` + exe + `" ` + ccsDriven[ccsLexicalRowID].args + ` -engine firefox`
	}
	return w.run(ccsLexicalRowID, ui)
}

// run runs the scenario test of id with its row required, ui (when set) as its
// operator command and the report it writes kept.
func (w *ccsWorld) run(id, ui string) error {
	bin, err := ccsCandidate()
	if err != nil {
		return err
	}
	tests, err := ccsTests()
	if err != nil {
		return err
	}
	if tests[id] == "" {
		return fmt.Errorf("%s has no //dsh:scenario test", id)
	}
	root, err := rcpRepoRoot()
	if err != nil {
		return err
	}
	if w.dir, err = ccsTempDir("dsh-e2e-ccs-row-"); err != nil {
		return err
	}
	model := os.Getenv(ccsModelEnv)
	if model == "" {
		model = ccsDefaultModel
	}
	reportPath := filepath.Join(w.dir, "report.jsonl")
	w.id, w.report = id, filepath.Join(w.dir, "composer.json")
	env := rcpLabEnv("GOWORK=off", acceptance.BinEnv+"="+bin, acceptance.ReleaseTagEnv+"="+ccsTag,
		acceptance.BrowserEnv+"="+w.browser, acceptance.RequireEnv+"="+id, "DSH_SCENARIO_REPORT="+reportPath, ccsModelEnv+"="+model)
	layerEnvs := map[string]string{ccsLayerEnv: "composer-layer.yml"}
	if dr, ok := ccsDriven[id]; ok {
		layerEnvs[dr.layerEnv] = dr.layer
	}
	for name, file := range layerEnvs {
		if os.Getenv(name) == "" {
			layer, err := ccsLayer(w.dir, file, model)
			if err != nil {
				return err
			}
			env = append(env, name+"="+layer)
		}
	}
	if ui != "" {
		uiEnv := ccsLexicalUIEnv
		if dr, ok := ccsDriven[id]; ok {
			uiEnv = dr.uiEnv
		}
		env = append(env, uiEnv+"="+ccsKeepReport(ui, w.report))
	}
	ctx, cancel := context.WithTimeout(context.Background(), ccsRowTimeout+5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-tags", "scenario", "-run", "^"+tests[id]+"$", "-v",
		"-timeout", ccsRowTimeout.String(), "./"+ccsScenariosPath+"/")
	cmd.Dir, cmd.Env = filepath.Join(root, "src", "harness"), env
	out, runErr := cmd.CombinedOutput()
	w.out, w.runErr = string(out), runErr
	w.result, w.reason = ccsReportRow(reportPath, id)
	fmt.Printf("    [%s: %s %s (go test: %v)]\n", id, w.result, w.reason, runErr)
	return nil
}

// ccsReportRow is the result and reason of id's row in the scenario report.
func ccsReportRow(path, id string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "missing", fmt.Sprintf("no scenario report: %v", err)
	}
	defer f.Close()
	var rows []struct{ Kind, ID, Result, Reason string }
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r struct{ Kind, ID, Result, Reason string }
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Kind == "scenario" && r.ID == id {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		return "missing", fmt.Sprintf("%d report rows for %s, want 1", len(rows), id)
	}
	return rows[0].Result, rows[0].Reason
}

// rowPasses holds when the row's report records passed and its go test run
// exited cleanly: a passing row whose test still failed (a later t.Error, a
// panic after the report) is no pass.
func (w *ccsWorld) rowPasses() error {
	if w.result == "passed" && w.runErr == nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(w.out, "\n"), "\n")
	return fmt.Errorf("%s recorded %s: %s; its go test run: %v\nlast lines of its run:\n%s", w.id, w.result, w.reason, w.runErr, strings.Join(lines[max(0, len(lines)-40):], "\n"))
}

func (w *ccsWorld) composedOnce() error {
	data, err := os.ReadFile(w.report)
	if err != nil {
		return fmt.Errorf("the operator command's report was not kept: %v", err)
	}
	var r struct{ ComposedTimes, SentComposing int }
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	if r.ComposedTimes != 1 || r.SentComposing != 0 {
		return fmt.Errorf("the composed word is in the draft %d times and %d messages were sent while composing; want 1 and 0", r.ComposedTimes, r.SentComposing)
	}
	return nil
}

func InitializeScenario_ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios(ctx *godog.ScenarioContext) {
	w := &ccsWorld{}
	ctx.Step(`^the DH-S-48 rows of this host's lane are selected for steps 48\.6 to 48\.10$`, w.rowsSelected)
	ctx.Step(`^they are exactly these rows, each with its scenario test$`, w.rowsAre)
	ctx.Step(`^the release candidate installed by rc-preflight$`, w.candidate)
	ctx.Step(`^the signed-in model route "([^"]*)" answers a one-turn request$`, w.modelRoute)
	ctx.Step(`^the pinned Chromium$`, w.chromium)
	ctx.Step(`^(DH-E-[A-Z0-9-]+) of step (48\.\d+) runs in Chromium against the candidate$`, w.runChromium)
	ctx.Step(`^the row records pass$`, w.rowPasses)
	ctx.Step(`^the operator-installed Firefox with an input method$`, w.firefox)
	ctx.Step(`^DH-E-LEXICAL-1 runs in Firefox with the input method$`, w.runFirefox)
	ctx.Step(`^the composed text lands once and nothing is sent while composing$`, w.composedOnce)
}

func TestE2E_ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios(t *testing.T) {
	t.Cleanup(func() {
		for _, d := range append(ccsTmp, ccsCandWorld.tmp...) {
			os.RemoveAll(d)
		}
		// The rc-preflight build and release are the Stage 10.1 suite's, built once
		// per process: removed here, they are rebuilt when that suite runs next.
		for _, d := range []string{rcpGateDir, rcpReleaseDir} {
			if d != "" {
				os.RemoveAll(d)
			}
		}
		rcpGateOnce, rcpGateDir, rcpGateBin, rcpGateErr = sync.Once{}, "", "", nil
		rcpReleaseOnce, rcpReleaseDir, rcpReleaseErr = sync.Once{}, "", nil
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios,
		Options:             &godog.Options{Format: "pretty", Paths: []string{"ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios.feature"}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 10.3 composer, chat and conversation scenarios failed")
	}
}
