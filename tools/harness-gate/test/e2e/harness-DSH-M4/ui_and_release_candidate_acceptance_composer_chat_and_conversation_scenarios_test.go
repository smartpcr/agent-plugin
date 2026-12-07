//go:build e2e

package e2e

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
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
//     (the repository's pin, DH-S-22 suite), its archive cached in the user cache
//     and checked against its committed SHA-256 (ccsCfTSHA256) on every use;
//   - for the Firefox row, the pinned Firefox: DSH_FIREFOX, else ccsFirefoxVersion
//     of Mozilla's release, likewise checked against ccsFirefoxSHA256 (ccsFirefox).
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
	ccsVenueEnv       = "DSH_E2E_S103_VENUE" // chromium, firefox: the lab scenarios to run
)

var ccsSteps = []string{"48.6", "48.7", "48.8", "48.9", "48.10"}

// The SHA-256 of each pinned browser archive, by platform. Firefox's are from
// Mozilla's SHA256SUMS of the release; Chrome for Testing publishes none, so
// its are of the archives as downloaded (and matched to the bucket's MD5) when
// the version was pinned. Moving a pin means updating its digests here.
var (
	ccsCfTSHA256 = map[string]string{
		"win64":   "fda73ca9ffc7f02c5c85165cb472152540a76a7cecd8ec11314ea781e4454109", // chrome-win64.zip
		"linux64": "59e3b43f8b3aaa292238fbdcfb36a93127debd53e212510dcdc2cc8812b4b57e", // chrome-linux64.zip
	}
	ccsFirefoxSHA256 = map[string]string{
		"windows/amd64": "f7e9d9f30c0e96c502a53b25797f69b7d64fa9dbb5416d94d2a5ac6c51689142", // win64/en-US/Firefox Setup 140.0.2.exe
		"linux/amd64":   "0de987e3065409d7feeba28e8b9c59c8270b917a293c140a5423579c7e70f8ce", // linux-x86_64/en-US/firefox-140.0.2.tar.xz
	}
)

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

// ccsChromium is DSH_BROWSER, else the pinned Chrome for Testing: its archive,
// verified against ccsCfTSHA256 (ccsPinned), unpacked into this run's temp dir.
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
		url := fmt.Sprintf("https://storage.googleapis.com/chrome-for-testing-public/%s/%s/chrome-%s.zip", ccsCfTVersion, plat, plat)
		archive := filepath.Join(cache, "dsh-e2e", "chrome-for-testing", ccsCfTVersion, "chrome-"+plat+".zip")
		data, err := ccsPinned(url, archive, ccsCfTSHA256[plat])
		if err != nil {
			return "", fmt.Errorf("pinned Chromium: %s: %w", url, err)
		}
		dir, err := ccsTempDir("dsh-e2e-cft-")
		if err != nil {
			return "", err
		}
		if err := ccsUnzip(data, dir); err != nil {
			return "", fmt.Errorf("pinned Chromium: %s: %w", archive, err)
		}
		exe := filepath.Join(dir, "chrome-"+plat, rcpExe("chrome"))
		fmt.Printf("    [preflight: chromium: Chrome for Testing %s (sha256 %s) at %s]\n", ccsCfTVersion, ccsCfTSHA256[plat], exe)
		return exe, nil
	})
}

func ccsSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ccsPinned returns the bytes of the pinned archive whose SHA-256 is want: the
// copy cached at cached when it still matches (it is checked on every reuse),
// else a fresh download from url, cached only once it matches. Bytes that do not
// match are never written, unpacked or run; callers unpack the returned
// (verified, in-memory) bytes, never the cache file, so the cache cannot change
// between the check and the use.
func ccsPinned(url, cached, want string) ([]byte, error) {
	if want == "" {
		return nil, fmt.Errorf("no pinned SHA-256 for %s", url)
	}
	if data, err := os.ReadFile(cached); err == nil {
		got := ccsSHA256(data)
		if got == want {
			return data, nil
		}
		fmt.Printf("    [preflight: cached %s has SHA-256 %s, pinned %s: downloading it again]\n", cached, got, want)
		if err := os.Remove(cached); err != nil {
			return nil, err
		}
	}
	data, err := ccsGet(url)
	if err != nil {
		return nil, err
	}
	if got := ccsSHA256(data); got != want {
		return nil, fmt.Errorf("downloaded SHA-256 %s, pinned %s", got, want)
	}
	if err := os.MkdirAll(filepath.Dir(cached), 0o755); err != nil {
		return nil, err
	}
	part := cached + ".part"
	if err := os.WriteFile(part, data, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(part, cached); err != nil {
		_ = os.Remove(part)
		return nil, err
	}
	return data, nil
}

// ccsUnzip unpacks the zip data into dir, which it must not leave.
func ccsUnzip(data []byte, dir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		dst := filepath.Join(dir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(dst, dir+string(filepath.Separator)) {
			return fmt.Errorf("zip entry %q leaves %s", f.Name, dir)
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
	return nil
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
// DH-S-22 pin): its archive, verified against ccsFirefoxSHA256 (ccsPinned),
// written from the verified bytes into this run's temp dir and unpacked there
// without an install: the Windows installer's /ExtractDir, the Linux archive's
// tar.
func ccsFirefox() (string, error) {
	return ccsFox.get(func() (string, error) {
		if b := strings.TrimSpace(os.Getenv(acceptance.FirefoxEnv)); b != "" {
			return b, nil
		}
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		base := "https://ftp.mozilla.org/pub/firefox/releases/" + ccsFirefoxVersion
		var url, name string
		switch rcpPlatform() {
		case "windows/amd64":
			url, name = base+"/win64/en-US/Firefox%20Setup%20"+ccsFirefoxVersion+".exe", "setup.exe"
		case "linux/amd64":
			url, name = base+"/linux-x86_64/en-US/firefox-"+ccsFirefoxVersion+".tar.xz", "firefox.tar.xz"
		default:
			return "", fmt.Errorf("%s is not set and Firefox %s has no pinned build here (%s)", acceptance.FirefoxEnv, ccsFirefoxVersion, rcpPlatform())
		}
		want := ccsFirefoxSHA256[rcpPlatform()]
		data, err := ccsPinned(url, filepath.Join(cache, "dsh-e2e", "firefox", ccsFirefoxVersion, name), want)
		if err != nil {
			return "", fmt.Errorf("pinned Firefox: %s: %w", url, err)
		}
		dir, err := ccsTempDir("dsh-e2e-firefox-")
		if err != nil {
			return "", err
		}
		archive := filepath.Join(dir, name)
		var exe string
		var unpack []string
		if rcpPlatform() == "windows/amd64" {
			exe = filepath.Join(dir, "x", "core", "firefox.exe")
			unpack = []string{archive, "/ExtractDir=" + filepath.Join(dir, "x")}
		} else {
			exe = filepath.Join(dir, "firefox", "firefox")
			unpack = []string{"tar", "-xJf", archive, "-C", dir}
		}
		if err := os.WriteFile(archive, data, 0o755); err != nil {
			return "", err
		}
		if out, err := exec.Command(unpack[0], unpack[1:]...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("pinned Firefox: %v: %v\n%s", unpack, err, out)
		}
		if _, err := os.Stat(exe); err != nil {
			return "", fmt.Errorf("pinned Firefox: %v: %w", unpack, err)
		}
		fmt.Printf("    [preflight: firefox: Firefox %s (sha256 %s) at %s]\n", ccsFirefoxVersion, want, exe)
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
			filepath.Join(harness, "internal", "testkit", "ccsdriver", "uiconv6.go"):  filepath.Join(src, "uiconv6.go"),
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
	"DH-E-UICONV-6": {"DSH_SCENARIO_UICONV6_UI", "DSH_SCENARIO_UICONV6_LAYER", "uiconv6-layer.yml",
		`uiconv6 -signin "{signin}" -workspace "{workspace}" -file "{file}" -prompt "{prompt}" -session "{session}" -phase "{phase}" -route "{route}" -model "{model}" -browser "{browser}" -keep "{keep}" -out "{out}"`},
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

// --- In process: the chat rows before the entry, and with every input withheld ---

// ccsGate runs the real "harness-gate acceptance" for steps 48.6 to 48.10 over
// scratch evidence, with the Stage 10.2 suite's scratch repository and stand-ins
// (rcsWorld) behind it.
type ccsGate struct {
	*rcsWorld
	lanes []string // the lane of each run in runs
}

// scratchUnmet writes a scratch git repository with no closure record at all, so
// the scored DH-S-48 entry refuses it; its go.mod is at the module floor, as the
// runner requires.
func (g *ccsGate) scratchUnmet() error {
	var err error
	if g.root, err = g.tempDir("dhs48-chat-unmet-"); err != nil {
		return err
	}
	mod, err := rcsModuleRoot()
	if err != nil {
		return err
	}
	gomod, err := os.ReadFile(filepath.Join(mod, "go.mod"))
	if err != nil {
		return err
	}
	floor := regexp.MustCompile(`(?m)^go (\S+)\s*$`).FindStringSubmatch(rcsNormalize(string(gomod)))
	if floor == nil {
		return fmt.Errorf("%s has no go line", filepath.Join(mod, "go.mod"))
	}
	if _, err := g.git("init", "-q"); err != nil {
		return err
	}
	if err := g.write("go.mod", "module example.invalid/dhs48chat\n\ngo "+floor[1]+"\n"); err != nil {
		return err
	}
	if err := g.write(acceptance.IndexPath, "built-through: DH-S-11\nstages:\n  DH-S-48: []\n"); err != nil {
		return err
	}
	if _, err := g.git("add", "-A"); err != nil {
		return err
	}
	if _, err := g.git("commit", "-q", "-m", "base"); err != nil {
		return err
	}
	refused, err := closure.CheckStageEntryAt(g.root, acceptance.S48Stage, true, "")
	if err != nil {
		return err
	}
	if len(refused) == 0 {
		return errors.New("fixture: the scored DH-S-48 entry admits the scratch evidence; it was meant to refuse it")
	}
	g.env = rcsEnv()
	return nil
}

// run runs each step from 48.6 to 48.10 on each lane, each with its own evidence
// record outside the scratch repository.
func (g *ccsGate) run(lanes ...string) error {
	out, err := g.tempDir("dhs48-chat-evidence-")
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	for _, lane := range lanes {
		for _, step := range ccsSteps {
			evidence := filepath.Join(out, fmt.Sprintf("DH-S-48-%s-%s.txt", lane, step))
			r := rcsStepRun{step: step}
			if r.stdout, r.stderr, r.exit, err = rcsRunGate(g.env, rcsStandInTimeout, "acceptance", "--root", g.root, "--story", rcsStory,
				"--stage", acceptance.S48Stage, "--lane", lane, "--step", step, "--run", "e2e-s103-"+stamp, "--evidence", evidence); err != nil {
				return err
			}
			b, err := os.ReadFile(evidence)
			if err != nil {
				return fmt.Errorf("step %s on lane %s exited %d and wrote no evidence record: %v\nstdout:\n%s\nstderr:\n%s", step, lane, r.exit, err, r.stdout, r.stderr)
			}
			r.record = rcsNormalize(string(b))
			g.runs, g.lanes = append(g.runs, r), append(g.lanes, lane)
		}
	}
	return nil
}

func (g *ccsGate) runBothLanes() error { return g.run("win", "wsl") }

func (g *ccsGate) runHostLane() error { return g.run(g.lane) }

// refusedAtEntry wants each run to fail at the entry gate with the entry's
// refusals and no row preflighted.
func (g *ccsGate) refusedAtEntry() error {
	if len(g.runs) != 2*len(ccsSteps) {
		return fmt.Errorf("%d runs, want %d", len(g.runs), 2*len(ccsSteps))
	}
	for i, r := range g.runs {
		for _, want := range []string{"entry: refused: ", "harness-gate: FAILED at gate entry", "no scenario may start"} {
			if r.exit != 1 || !strings.Contains(r.record, want) {
				return fmt.Errorf("step %s on lane %s exited %d, want 1 with %q\nrecord:\n%s\nstderr:\n%s", r.step, g.lanes[i], r.exit, want, r.record, r.stderr)
			}
		}
		if strings.Contains(r.record, "preflight: ") || strings.Contains(r.record, "row: ") {
			return fmt.Errorf("step %s on lane %s reached a row before its entry:\n%s", r.step, g.lanes[i], r.record)
		}
	}
	return nil
}

// selectsChatRows wants each step's preflights to be exactly that step's rows of
// this host's lane (ccsRows), in order.
func (g *ccsGate) selectsChatRows() error {
	rows, err := ccsRows()
	if err != nil {
		return err
	}
	if len(g.runs) != len(ccsSteps) {
		return fmt.Errorf("%d steps ran, want %d", len(g.runs), len(ccsSteps))
	}
	for _, r := range g.runs {
		var got, want []string
		for _, p := range rcsPreflights(r.record) {
			if p.step != r.step || p.lane != g.lane {
				return fmt.Errorf("step %s on lane %s preflighted %s of step %s, lane %s", r.step, g.lane, p.id, p.step, p.lane)
			}
			got = append(got, p.id)
		}
		for _, row := range rows {
			if row.Step == r.step {
				want = append(want, row.ID)
			}
		}
		if len(want) == 0 || !slices.Equal(got, want) {
			return fmt.Errorf("step %s on lane %s preflighted %q, want %q\nrecord:\n%s", r.step, g.lane, got, want, r.record)
		}
	}
	return nil
}

// ccsRecordRows are the results of the committed DH-S-48 record's Scenarios rows,
// keyed "<scenario> [<variant>]"; a key seen twice is an error.
func ccsRecordRows() (map[string]string, error) {
	doc, err := rcsCommittedRecord()
	if err != nil {
		return nil, err
	}
	lines := strings.Split(doc, "\n")
	from := slices.Index(lines, "## Scenarios")
	if from < 0 {
		return nil, errors.New("the committed DH-S-48 record has no \"## Scenarios\" section")
	}
	out := map[string]string{}
	for _, l := range lines[from+1:] {
		if strings.HasPrefix(l, "## ") {
			break
		}
		c := rcsCells(l)
		if len(c) < 7 || !strings.HasPrefix(c[0], "DH-E-") {
			continue
		}
		key := c[0] + " [" + c[1] + "]"
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("the Scenarios table has %s twice", key)
		}
		out[key] = c[6]
	}
	return out, nil
}

// ccsRecordHalves checks the committed record has a row reading want for each half
// of every 48.6..48.10 scenario that halves selects, and that no row of those
// scenarios reads pass.
func ccsRecordHalves(want string, halves func(acceptance.S48Scenario) []string) error {
	got, err := ccsRecordRows()
	if err != nil {
		return err
	}
	n := 0
	for _, s := range acceptance.S48Scenarios {
		if !slices.Contains(ccsSteps, s.Step) {
			continue
		}
		for key, res := range got {
			if strings.HasPrefix(key, s.ID+" [") && (res == "pass" || res == "passed") {
				return fmt.Errorf("%s reads %q before the entry", key, res)
			}
		}
		for _, v := range halves(s) {
			key := s.ID + " [" + v + "]"
			res, ok := got[key]
			if !ok {
				return fmt.Errorf("the committed DH-S-48 record has no %s row", key)
			}
			if res != want {
				return fmt.Errorf("%s reads %q, want %q", key, res, want)
			}
			n++
		}
	}
	if n == 0 {
		return fmt.Errorf("no 48.6..48.10 half reads %q", want)
	}
	return nil
}

// ccsStubChrome writes, in dir, a stand-in for the pinned Chrome that the gate's
// chromium preflight accepts: "--version" names Chrome for Testing ccsCfTVersion
// and the headless start's "--dump-dom about:blank" prints a page. It runs no
// browser and needs no network, so a scenario that only has to get past the
// chromium check stays in process on any host.
func ccsStubChrome(dir string) (string, error) {
	banner := "Google Chrome for Testing " + ccsCfTVersion
	path := filepath.Join(dir, "chrome")
	body := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo '" + banner + "'; else echo '<html><head></head><body></body></html>'; fi\n"
	if runtime.GOOS == "windows" {
		path = path + ".bat"
		body = "@echo off\r\nif \"%~1\"==\"--version\" (echo " + banner + "& exit /b 0)\r\necho ^<html^>^<head^>^</head^>^<body^>^</body^>^</html^>\r\n"
	}
	return path, os.WriteFile(path, []byte(body), 0o755)
}

// onlyBinMissing provides every input a chat row checks before its
// release-candidate preflight: in DSH_BROWSER a stand-in Chrome that identifies
// itself as the pin (ccsStubChrome; no browser is downloaded or started) and,
// first on PATH, a claude whose one tiny completion answers (no model is
// called); it sets DSH_RELEASE_TAG and leaves DSH_BIN unset.
func (g *ccsGate) onlyBinMissing() error {
	bin, err := g.tempDir("dhs48-chat-route-")
	if err != nil {
		return err
	}
	chrome, err := ccsStubChrome(bin)
	if err != nil {
		return err
	}
	path, body := filepath.Join(bin, "claude"), "#!/bin/sh\necho ok\n"
	if runtime.GOOS == "windows" {
		path, body = path+".bat", "@echo ok\r\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		return err
	}
	env := slices.DeleteFunc(rcsEnv(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(k, "PATH")
	})
	g.env = append(env, acceptance.BrowserEnv+"="+chrome, acceptance.ReleaseTagEnv+"=v0.0.0-e2e",
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return nil
}

// failsOnCandidate wants every row to fail at release-candidate, and every
// service its preflight checks before that one to be one this scenario provides,
// so release-candidate is the first that fails.
func (g *ccsGate) failsOnCandidate() error {
	host, hostOK := rcsHostService(g.lane)
	provided := []string{string(host), string(acceptance.ServiceRouteClaude), string(acceptance.ServiceChromium)}
	want, n := string(acceptance.ServiceReleaseCandidate), 0
	if !hostOK {
		want = string(host)
	}
	for _, r := range g.runs {
		for _, p := range rcsPreflights(r.record) {
			i := slices.Index(p.services, want)
			if i < 0 {
				return fmt.Errorf("step %s: %s's preflight %q does not check %s", r.step, p.id, p.services, want)
			}
			for _, s := range p.services[:i] {
				if !slices.Contains(provided, s) {
					return fmt.Errorf("step %s: %s checks %s before %s, which this scenario does not provide", r.step, p.id, s, want)
				}
			}
			if !strings.HasPrefix(p.result, "fail (preflight: "+want+"): ") {
				return fmt.Errorf("step %s: %s records %q, want %q", r.step, p.id, p.result, "fail (preflight: "+want+"): ...")
			}
			n++
		}
	}
	if n == 0 {
		return errors.New("no row was preflighted")
	}
	return nil
}

// ccsMissingInput is what a failed preflight's reason must name: the variable,
// or for the model route the completion command, that the service needs.
var ccsMissingInput = map[string]string{
	string(acceptance.ServiceReleaseCandidate): acceptance.BinEnv,
	string(acceptance.ServiceChromium):         acceptance.BrowserEnv,
	string(acceptance.ServiceRouteClaude):      "claude -p",
}

// namesMissingInput wants each failed row's reason to name its missing input.
func (g *ccsGate) namesMissingInput() error {
	n := 0
	for _, r := range g.runs {
		for _, p := range rcsPreflights(r.record) {
			svc, reason, ok := strings.Cut(strings.TrimPrefix(p.result, "fail (preflight: "), "): ")
			if !ok || !strings.HasPrefix(p.result, "fail (preflight: ") {
				return fmt.Errorf("step %s: %s records %q, not a failed preflight", r.step, p.id, p.result)
			}
			input, known := ccsMissingInput[svc]
			if strings.TrimSpace(reason) == "" || known && !strings.Contains(reason, input) {
				return fmt.Errorf("step %s: %s fails %s with %q, which does not name %q", r.step, p.id, svc, reason, input)
			}
			n++
		}
	}
	if n == 0 {
		return errors.New("no row was preflighted")
	}
	return nil
}

func ccsHostHalves() error {
	return ccsRecordHalves("not run (entry refused)", func(s acceptance.S48Scenario) []string {
		var v []string
		if s.Linux {
			v = append(v, "Linux (WSL)")
		}
		if s.Windows {
			v = append(v, "Windows")
		}
		return v
	})
}

func ccsSafariHalves() error {
	return ccsRecordHalves(acceptance.NotRunMacOS, func(s acceptance.S48Scenario) []string {
		if s.MacOS {
			return []string{"Safari"}
		}
		return nil
	})
}

func InitializeScenario_ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios(ctx *godog.ScenarioContext) {
	w := &ccsWorld{}
	g := &ccsGate{rcsWorld: &rcsWorld{}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range g.tmp {
			os.RemoveAll(d)
		}
		return c, err
	})
	ctx.Step(`^a scratch evidence set whose DH-S-48 entry is not met$`, g.scratchUnmet)
	ctx.Step(`^"harness-gate acceptance --stage DH-S-48" runs each step from 48\.6 to 48\.10 on lanes win and wsl$`, g.runBothLanes)
	ctx.Step(`^each run exits 1, refused at the entry before any row starts$`, g.refusedAtEntry)
	ctx.Step(`^the committed DH-S-48 record reads "not run \(entry refused\)" for every Linux and Windows half of 48\.6 to 48\.10$`, ccsHostHalves)
	ctx.Step(`^it reads "not run \(macos-return-stage\)" for every Safari half of 48\.6 to 48\.10, and no such row reads "pass"$`, ccsSafariHalves)
	ctx.Step(`^a scratch evidence set that admits a scored DH-S-48 run$`, g.scratchAdmitted)
	ctx.Step(`^the candidate, the pinned Chrome, Firefox, the clean VM and the model route are withheld$`, g.withheld)
	ctx.Step(`^"harness-gate acceptance --stage DH-S-48" runs each step from 48\.6 to 48\.10 on this host's lane$`, g.runHostLane)
	ctx.Step(`^each step selects exactly the chat rows of this host's lane$`, g.selectsChatRows)
	ctx.Step(`^each step exits 1 and its record says "DH-S-48 stays open"$`, g.eachStepOpen)
	ctx.Step(`^every row records "fail \(preflight: <service>\)" for the first withheld service it checks$`, g.failsOnFirstWithheld)
	ctx.Step(`^no scenario test was started and no row records "pass"$`, g.nothingStarted)
	ctx.Step(`^each failure names its missing input$`, g.namesMissingInput)
	ctx.Step(`^a stand-in Chrome that identifies as the pin and a model route that answers are provided, DSH_RELEASE_TAG is set and DSH_BIN is not$`, g.onlyBinMissing)
	ctx.Step(`^every row records "fail \(preflight: release-candidate\)" after passing every check before it$`, g.failsOnCandidate)

	ctx.Step(`^the DH-S-48 rows of this host's lane are selected for steps 48\.6 to 48\.10$`, w.rowsSelected)
	ctx.Step(`^they are exactly these rows, each with its scenario test$`, w.rowsAre)
	ctx.Step(`^the release candidate installed by rc-preflight$`, w.candidate)
	ctx.Step(`^the signed-in model route "([^"]*)" answers a one-turn request$`, w.modelRoute)
	ctx.Step(`^the pinned Chromium$`, w.chromium)
	ctx.Step(`^(DH-E-[A-Z0-9-]+) of step (48\.\d+) runs in Chromium against the candidate$`, w.runChromium)
	ctx.Step(`^the row records pass$`, w.rowPasses)
	ctx.Step(`^the pinned Firefox with Gecko's test input method$`, w.firefox)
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
		if rcsGateDir != "" {
			os.RemoveAll(rcsGateDir)
		}
		rcsGateOnce, rcsGateDir, rcsGateBin, rcsGateErr = sync.Once{}, "", "", nil
	})
	// Until DH-S-48's entry is met its rows are recorded not run (implementation-plan
	// Stage 10.3, operator decision); the live scenarios run only on their lab venue,
	// named in DSH_E2E_S103_VENUE, where a missing input fails them.
	venue := map[string]bool{}
	for _, v := range strings.Split(os.Getenv(ccsVenueEnv), ",") {
		switch v = strings.ToLower(strings.TrimSpace(v)); v {
		case "":
		case "chromium", "firefox":
			venue[v] = true
		default:
			t.Fatalf("%s=%q: %q is neither chromium nor firefox", ccsVenueEnv, os.Getenv(ccsVenueEnv), v)
		}
	}
	var deselect []string
	for _, lab := range []struct{ venue, tag, scenario string }{
		{"chromium", "@setup-lab-chat-chromium", "Chat scenarios pass with a real model"},
		{"firefox", "@setup-lab-chat-firefox", "Input methods in Firefox"},
	} {
		if !venue[lab.venue] {
			deselect = append(deselect, "~"+lab.tag)
			msg := fmt.Sprintf("%s skipped: %s runs only on its lab venue (%s=%s); DH-S-48's rows stay not run until the entry", lab.scenario, lab.tag, ccsVenueEnv, lab.venue)
			t.Log(msg)
			fmt.Println(msg)
		}
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios,
		Options: &godog.Options{Format: "pretty", Paths: []string{"ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios.feature"}, TestingT: t,
			Tags: strings.Join(deselect, " && "), Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 10.3 composer, chat and conversation scenarios failed")
	}
}

// A pinned archive is used only when its bytes match the committed SHA-256:
// a tampered cache entry is replaced by a matching download, and a download that
// does not match is refused and never cached.
func TestCcsPinned_tamperedCacheIsReplacedAndBadDownloadRefused(t *testing.T) {
	good, bad := []byte("pinned archive"), []byte("tampered archive")
	serve := good
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(serve) }))
	defer srv.Close()
	cached := filepath.Join(t.TempDir(), "a", "archive.zip")
	want := ccsSHA256(good)

	if err := os.MkdirAll(filepath.Dir(cached), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := ccsPinned(srv.URL, cached, want); err != nil || !bytes.Equal(data, good) {
		t.Fatalf("tampered cache: got %q, %v; want the verified download", data, err)
	}
	if data, _ := os.ReadFile(cached); !bytes.Equal(data, good) {
		t.Fatalf("tampered cache: cache holds %q after the verified download", data)
	}

	serve = bad
	if data, err := ccsPinned(srv.URL, cached, want); err != nil || !bytes.Equal(data, good) {
		t.Fatalf("verified cache: got %q, %v; want the cached bytes without a download", data, err)
	}

	if err := os.Remove(cached); err != nil {
		t.Fatal(err)
	}
	if _, err := ccsPinned(srv.URL, cached, want); err == nil || !strings.Contains(err.Error(), "pinned "+want) {
		t.Fatalf("bad download: err %v; want a SHA-256 mismatch", err)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Fatalf("bad download: cached anyway (%v)", err)
	}
	if _, err := ccsPinned(srv.URL, cached, ""); err == nil {
		t.Fatal("no pinned digest: accepted")
	}
}
