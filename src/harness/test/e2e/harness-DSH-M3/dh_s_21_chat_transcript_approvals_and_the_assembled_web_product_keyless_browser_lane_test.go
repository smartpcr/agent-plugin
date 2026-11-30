//go:build e2e

package e2e

// Stage 4.13, the keyless browser lane (impl.md 21.12, DH-D-WEBAPP-6, C85;
// TC-15s, TC-16s). internal/testkit/web keeps its browser seams and its stub
// page unexported, so the suite adds probe test files to that package through
// go test -overlay (nothing is written into the source tree) and drives them as
// child go test processes:
//
//   - Harness over stubs (service:dsh-process): the stub dsh of
//     testdata/stubdsh and the stub browser of testkit/browser, both built by
//     testkit/dshbin from test sources; no Chrome is needed or read.
//   - Keyless chat round trip (service:chromium): the testhook dsh built by
//     testkit/dshbin, answered by the replay layer, in headless Chromium from
//     DSH_BROWSER (else the runner's Chrome). browser.Require fails, never
//     skips, when no browser is present.
//   - Lane carries no secret (golden): the committed harness-browser-lane.yml
//     parsed with boot/yamlx and its job list compared with browser-lane.golden.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/yamlx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// kblOuterT is the suite's *testing.T: its temp dirs and logs.
var kblOuterT *testing.T

const (
	kblWebPkg       = "./internal/testkit/web/"
	kblWebDir       = "internal/testkit/web"
	kblStubDsh      = "internal/testkit/web/testdata/stubdsh"
	kblStubBrowser  = "internal/testkit/browser/testdata/stubbrowser"
	kblStubProbe    = "TestE2EKBLStubs"
	kblLaneProbe    = "TestE2EKBLLane"
	kblLaneWorkflow = ".github/workflows/harness-browser-lane.yml"
)

// kblStubProbeSrc is TC-15s as a probe in package web: with the stub page in
// place of Chromium (overStubs) and the stub dsh, which plays KBL_PLAY attempts
// of a KBL_REPLIES-reply recording, Start runs under a recording testing.TB in
// a subtest, so its cleanups (temp home, process tree) run before the probe
// looks; then Start over the stub browser, which exits instead of starting
// headless. It writes what it saw as JSON to KBL_OUT.
const kblStubProbeSrc = `package web

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
)

type kblE2EStubOut struct {
	Returned          bool      ` + "`json:\"returned\"`" + `
	URL               string    ` + "`json:\"url\"`" + `
	SignIn            string    ` + "`json:\"signIn\"`" + `
	Fatals            []string  ` + "`json:\"fatals\"`" + `
	Skips             []string  ` + "`json:\"skips\"`" + `
	Errs              []string  ` + "`json:\"errs\"`" + `
	Scripts           int       ` + "`json:\"scripts\"`" + `
	RecorderInstalled bool      ` + "`json:\"recorderInstalled\"`" + `
	Closed            bool      ` + "`json:\"closed\"`" + `
	Wires             Tripwires ` + "`json:\"wires\"`" + `
	Evidence          []string  ` + "`json:\"evidence\"`" + `
	HostLog           string    ` + "`json:\"hostLog\"`" + `
	AnswersAfterStop  bool      ` + "`json:\"answersAfterStop\"`" + `
	Report            string    ` + "`json:\"report\"`" + `
	BrowserReturned   bool      ` + "`json:\"browserReturned\"`" + `
	BrowserFatals     []string  ` + "`json:\"browserFatals\"`" + `
	BrowserSkips      []string  ` + "`json:\"browserSkips\"`" + `
}

func TestE2EKBLStubs(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("KBL_REPLIES"))
	play := os.Getenv("KBL_PLAY")
	report := filepath.Join(t.TempDir(), "report")
	var out kblE2EStubOut
	t.Run("run", func(t *testing.T) {
		p := &fakePage{resets: "[]"}
		stub := overStubs(t, p)
		rec := &recordingTB{TB: t}
		var in *Instance
		out.Returned = rec.run(func(tb testing.TB) {
			in = Start(tb, Options{Binary: stub, Replay: recording(t, n),
				Env: []string{"DSH_STUBDSH_PLAY=" + play, "DSH_STUBDSH_REPORT=" + report}})
			out.Wires = in.Stop()
		})
		if in != nil {
			out.URL, out.SignIn = in.URL, in.SignIn
			c := &http.Client{Timeout: 3 * time.Second}
			if resp, err := c.Get(in.SignIn); err == nil {
				resp.Body.Close()
				out.AnswersAfterStop = true
			}
		}
		out.Fatals, out.Skips, out.Errs = rec.fatals, rec.skips, rec.errs
		out.Scripts, out.Closed = len(p.scripts), p.closed
		out.RecorderInstalled = len(p.scripts) == 1 && p.scripts[0] == resetRecorder
		ents, _ := os.ReadDir(t.ArtifactDir())
		for _, e := range ents {
			out.Evidence = append(out.Evidence, e.Name())
		}
		if b, err := os.ReadFile(filepath.Join(t.ArtifactDir(), "host.log")); err == nil {
			out.HostLog = string(b)
		}
	})
	if b, err := os.ReadFile(report); err == nil {
		out.Report = string(b)
	}
	t.Run("stub browser", func(t *testing.T) {
		t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(browser.MinMajor)+".0.0.0")
		rec := &recordingTB{TB: t}
		out.BrowserReturned = rec.run(func(tb testing.TB) {
			Start(tb, Options{Binary: "no-dsh-is-started", Browser: dshbin.Program(t, "./internal/testkit/browser/testdata/stubbrowser")})
		})
		out.BrowserFatals, out.BrowserSkips = rec.fatals, rec.skips
	})
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("KBL_OUT"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
`

// kblLaneProbeSrc is TC-16s as a probe in package web under the scenario tag:
// startLane (the testhook dsh, the replay of a read of note.txt then the
// answer KBL_ANSWER, the seeded session, headless Chromium signed in), send
// KBL_MESSAGE, allow the read once on its inline card, wait for the answer, the
// turn's end and the tool card, then reload. It writes each stage reached, the
// transcripts and the tripwires as JSON to KBL_OUT, even when a wait fails.
const kblLaneProbeSrc = `//go:build scenario

package web

import (
	"encoding/json"
	"os"
	"testing"
)

type kblE2ELaneOut struct {
	Reached []string  ` + "`json:\"reached\"`" + `
	Before  []string  ` + "`json:\"before\"`" + `
	After   []string  ` + "`json:\"after\"`" + `
	Wires   Tripwires ` + "`json:\"wires\"`" + `
	Stopped bool      ` + "`json:\"stopped\"`" + `
}

func TestE2EKBLLane(t *testing.T) {
	var out kblE2ELaneOut
	defer func() {
		b, err := json.Marshal(out)
		if err == nil {
			err = os.WriteFile(os.Getenv("KBL_OUT"), b, 0o644)
		}
		if err != nil {
			t.Error(err)
		}
	}()
	call, answer := os.Getenv("KBL_CALL"), os.Getenv("KBL_ANSWER")
	r := startLane(t, laneRead("m1", call, "note.txt"), laneText("m2", answer))
	out.Reached = append(out.Reached, "signed-in")
	r.open(t)
	out.Reached = append(out.Reached, "opened")
	r.send(t, os.Getenv("KBL_MESSAGE"))
	out.Reached = append(out.Reached, "sent")
	r.waitFor(t, "the inline approval", ` + "`!!document.querySelector('section.ia[data-state=\"pending\"] button[value=\"allowed-once\"]')`" + `)
	if err := r.b.Click(` + "`section.ia[data-state=\"pending\"] button[value=\"allowed-once\"]`" + `); err != nil {
		t.Fatalf("allow once: %v", err)
	}
	out.Reached = append(out.Reached, "approved-once")
	r.waitFor(t, "the answer on the live tail", shows(answer))
	out.Reached = append(out.Reached, "answer-shown")
	r.waitFor(t, "the turn to end", idle)
	out.Reached = append(out.Reached, "turn-ended")
	q, _ := json.Marshal(call)
	r.waitFor(t, "the tool card", "!!document.querySelector('.tc[data-call=' + JSON.stringify("+string(q)+") + ']')")
	out.Reached = append(out.Reached, "tool-card")
	out.Before = r.transcript(t)
	r.open(t)
	out.After = r.transcript(t)
	out.Reached = append(out.Reached, "reloaded")
	out.Wires = r.in.Stop()
	out.Stopped = true
}
`

var (
	kblOverlayOnce sync.Once
	kblOverlay     string
	kblOverlayErr  error
)

// kblRepoRoot is the repository root, five levels above this package's
// directory (src/harness/test/e2e/harness-DSH-M3).
func kblRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func kblHarnessDir() (string, error) {
	root, err := kblRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "src", "harness"), nil
}

// kblEnv is os.Environ without the named variables, plus extra.
func kblEnv(drop []string, extra ...string) []string {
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

// kblOverlayFile writes the two probe files and the overlay naming them as
// files of internal/testkit/web.
func kblOverlayFile() (string, error) {
	kblOverlayOnce.Do(func() {
		h, err := kblHarnessDir()
		if err != nil {
			kblOverlayErr = err
			return
		}
		dir := kblOuterT.TempDir()
		repl := map[string]string{}
		for name, src := range map[string]string{
			"zz_e2e_kbl_stubs_test.go": kblStubProbeSrc,
			"zz_e2e_kbl_lane_test.go":  kblLaneProbeSrc,
		} {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				kblOverlayErr = err
				return
			}
			repl[filepath.Join(h, filepath.FromSlash(kblWebDir), name)] = p
		}
		b, err := json.Marshal(map[string]map[string]string{"Replace": repl})
		if err != nil {
			kblOverlayErr = err
			return
		}
		kblOverlay = filepath.Join(dir, "overlay.json")
		kblOverlayErr = os.WriteFile(kblOverlay, b, 0o644)
	})
	return kblOverlay, kblOverlayErr
}

// kblRunProbe runs the probe test name of internal/testkit/web (with tags,
// when set) and decodes the JSON it wrote into into. It returns go test's
// output and exit error; a probe that wrote no result is an error.
func kblRunProbe(name, tags string, env []string, timeout time.Duration, into any) (string, error, error) {
	h, err := kblHarnessDir()
	if err != nil {
		return "", nil, err
	}
	overlay, err := kblOverlayFile()
	if err != nil {
		return "", nil, err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return "", nil, fmt.Errorf("the go tool is required: %w", err)
	}
	outFile := filepath.Join(kblOuterT.TempDir(), name+".json")
	args := []string{"test", "-overlay", overlay, "-count=1", "-v", "-timeout", timeout.String()}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	args = append(args, "-run", "^"+name+"$", kblWebPkg)
	ctx, cancel := context.WithTimeout(context.Background(), timeout+2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Dir = h
	cmd.Env = kblEnv(append([]string{"GOWORK", "GOFLAGS", "KBL_OUT"}, env...), append([]string{"GOWORK=off", "KBL_OUT=" + outFile}, env...)...)
	b, runErr := cmd.CombinedOutput()
	out := string(b)
	data, err := os.ReadFile(outFile)
	if err != nil {
		return out, runErr, fmt.Errorf("the probe %s wrote no result (%v): %v\n%s", name, runErr, err, out)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return out, runErr, fmt.Errorf("the probe %s result: %v", name, err)
	}
	return out, runErr, nil
}

// --- Scenario: Harness over stubs (TC-15s) ---

type kblStubOut struct {
	Returned          bool     `json:"returned"`
	URL               string   `json:"url"`
	SignIn            string   `json:"signIn"`
	Fatals            []string `json:"fatals"`
	Skips             []string `json:"skips"`
	Errs              []string `json:"errs"`
	Scripts           int      `json:"scripts"`
	RecorderInstalled bool     `json:"recorderInstalled"`
	Closed            bool     `json:"closed"`
	Wires             struct {
		ConsoleErrors    []string `json:"consoleErrors"`
		UnusedRecordings []string `json:"unusedRecordings"`
		Resets           []string `json:"resets"`
	} `json:"wires"`
	Evidence         []string `json:"evidence"`
	HostLog          string   `json:"hostLog"`
	AnswersAfterStop bool     `json:"answersAfterStop"`
	Report           string   `json:"report"`
	BrowserReturned  bool     `json:"browserReturned"`
	BrowserFatals    []string `json:"browserFatals"`
	BrowserSkips     []string `json:"browserSkips"`
}

type kblLaneOut struct {
	Reached []string `json:"reached"`
	Before  []string `json:"before"`
	After   []string `json:"after"`
	Wires   struct {
		ConsoleErrors    []string `json:"consoleErrors"`
		UnusedRecordings []string `json:"unusedRecordings"`
		Resets           []string `json:"resets"`
	} `json:"wires"`
	Stopped bool `json:"stopped"`
}

type kblState struct {
	// stubs
	replies, play int
	stub          *kblStubOut
	stubLog       string

	// lane
	browserInfo browser.Info
	message     string
	call        string
	answer      string
	lane        *kblLaneOut
	laneLog     string
	laneErr     error

	// workflow
	wfPath  string
	wfText  []byte
	wfRoot  yamlx.Value
	jobs    []yamlx.Field
	runners []string
	list    string
}

func (s *kblState) stubsBuilt() error {
	h, err := kblHarnessDir()
	if err != nil {
		return err
	}
	for _, pkg := range []string{kblStubDsh, kblStubBrowser, "internal/testkit/web/testdata/termhost"} {
		if _, err := os.Stat(filepath.Join(h, filepath.FromSlash(pkg), "main.go")); err != nil {
			return fmt.Errorf("the stub program %s is missing from the test sources: %v", pkg, err)
		}
	}
	return nil
}

func (s *kblState) aRecording(n, played int) error {
	if n < 1 || played < 0 || played > n {
		return fmt.Errorf("a recording of %d replies with %d answered is not a valid stub run", n, played)
	}
	s.replies, s.play = n, played
	return nil
}

func (s *kblState) startOverStubs() error {
	var out kblStubOut
	log, runErr, err := kblRunProbe(kblStubProbe, "", []string{"KBL_REPLIES=" + strconv.Itoa(s.replies), "KBL_PLAY=" + strconv.Itoa(s.play)}, 8*time.Minute, &out)
	s.stubLog = log
	if err != nil {
		return err
	}
	if runErr != nil || !strings.Contains(log, "--- PASS: "+kblStubProbe) {
		return fmt.Errorf("the stub probe failed (%v):\n%s", runErr, log)
	}
	s.stub = &out
	return nil
}

func (s *kblState) originAndLink(suffix string) error {
	o := s.stub
	if !o.Returned {
		return fmt.Errorf("Start did not return: fatals %q", o.Fatals)
	}
	if !strings.HasPrefix(o.URL, "http://127.0.0.1:") {
		return fmt.Errorf("URL %q, want the IPv4 loopback origin", o.URL)
	}
	if port, err := strconv.Atoi(strings.TrimPrefix(o.URL, "http://127.0.0.1:")); err != nil || port <= 0 {
		return fmt.Errorf("URL %q carries no real port", o.URL)
	}
	if o.SignIn != o.URL+suffix {
		return fmt.Errorf("SignIn %q, want %q", o.SignIn, o.URL+suffix)
	}
	return nil
}

func (s *kblState) recorderAndClosed() error {
	if !s.stub.RecorderInstalled || s.stub.Scripts != 1 || !s.stub.Closed {
		return fmt.Errorf("page scripts %d (reset recorder %v), closed %v: want the reset recorder installed once and the page closed",
			s.stub.Scripts, s.stub.RecorderInstalled, s.stub.Closed)
	}
	return nil
}

func (s *kblState) unusedHolds(want string) error {
	u := s.stub.Wires.UnusedRecordings
	if len(u) != 1 || !strings.Contains(u[0], want) {
		return fmt.Errorf("UnusedRecordings %q, want exactly one naming %q", u, want)
	}
	return nil
}

func (s *kblState) noOtherWires() error {
	if w := s.stub.Wires; len(w.ConsoleErrors)+len(w.Resets) != 0 {
		return fmt.Errorf("ConsoleErrors %q, Resets %q: want none", w.ConsoleErrors, w.Resets)
	}
	return nil
}

func (s *kblState) failedOnUnusedOnly() error {
	if len(s.stub.Fatals) != 0 {
		return fmt.Errorf("Start was fatal: %q", s.stub.Fatals)
	}
	if len(s.stub.Errs) != 1 || !strings.Contains(s.stub.Errs[0], "tripwire UnusedRecordings") {
		return fmt.Errorf("test errors %q, want exactly one naming the UnusedRecordings tripwire", s.stub.Errs)
	}
	return nil
}

func (s *kblState) neverSkipped() error {
	if len(s.stub.Skips) != 0 {
		return fmt.Errorf("Start over the stub dsh skipped: %q", s.stub.Skips)
	}
	if s.stub.BrowserReturned || len(s.stub.BrowserSkips) != 0 || len(s.stub.BrowserFatals) != 1 ||
		!strings.Contains(s.stub.BrowserFatals[0], "browser/unavailable") {
		return fmt.Errorf("Start over the stub browser: returned %v, skips %q, fatals %q; want one Fatal naming browser/unavailable and no skip",
			s.stub.BrowserReturned, s.stub.BrowserSkips, s.stub.BrowserFatals)
	}
	return nil
}

func (s *kblState) evidenceRedacted() error {
	for _, f := range []string{"host.log", "tripwires.json"} {
		if !slices.Contains(s.stub.Evidence, f) {
			return fmt.Errorf("evidence %q, want %s saved on the failure", s.stub.Evidence, f)
		}
	}
	if !strings.Contains(s.stub.HostLog, "?token=REDACTED") || strings.Contains(s.stub.HostLog, "token=stubtoken") {
		return fmt.Errorf("host.log does not redact the launch token:\n%s", s.stub.HostLog)
	}
	return nil
}

func (s *kblState) stubGone() error {
	if s.stub.AnswersAfterStop {
		return errors.New("the stub dsh still answers its sign-in link after Stop")
	}
	home, pidText, _ := strings.Cut(strings.TrimSpace(s.stub.Report), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	if err != nil || home == "" {
		return fmt.Errorf("the stub dsh reported no tree: %q", s.stub.Report)
	}
	if _, err := os.Stat(strings.TrimSpace(home)); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the temp home %s outlived the test: %v", home, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if procwait.Poll(ctx, func() bool { return subprocesstest.Exited(pid) }) != nil {
		return fmt.Errorf("the stub dsh's child %d still runs after the test", pid)
	}
	return nil
}

// --- Scenario: Keyless chat round trip (TC-16s) ---

// laneStarted resolves the browser as browser.Require does (DSH_BROWSER, else
// the runner's Chrome) and fails, never skips, when there is none.
func (s *kblState) laneStarted() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the keyless lane needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.browserInfo = info
	kblOuterT.Logf("keyless lane browser: %s from %s, %s", info.Path, info.Source, info.Product)
	return nil
}

func (s *kblState) sendApproveReload(message string) error {
	s.message, s.call, s.answer = message, "call_lane_1", "The note says lane hello."
	var out kblLaneOut
	log, runErr, err := kblRunProbe(kblLaneProbe, "scenario", []string{
		browser.EnvBrowser + "=" + s.browserInfo.Path,
		"KBL_MESSAGE=" + s.message, "KBL_CALL=" + s.call, "KBL_ANSWER=" + s.answer,
		"DSH_TEST_RECONNECT_SCALE=0.05",
	}, 15*time.Minute, &out)
	s.laneLog, s.laneErr = log, runErr
	if err != nil {
		return err
	}
	s.lane = &out
	if !slices.Contains(out.Reached, "reloaded") {
		return fmt.Errorf("the lane stopped after %q (%v):\n%s", out.Reached, runErr, log)
	}
	return nil
}

func (s *kblState) answerShown(answer string) error {
	if answer != s.answer || !slices.Contains(s.lane.Reached, "answer-shown") {
		return fmt.Errorf("answer %q not shown on the live tail (reached %q)", answer, s.lane.Reached)
	}
	for _, n := range s.lane.Before {
		if strings.Contains(n, answer) {
			return nil
		}
	}
	return fmt.Errorf("no transcript node holds %q: %q", answer, s.lane.Before)
}

func (s *kblState) toolCardShown(call string) error {
	if call != s.call || !slices.Contains(s.lane.Reached, "tool-card") {
		return fmt.Errorf("the tool card for %q was not shown (reached %q)", call, s.lane.Reached)
	}
	return nil
}

func (s *kblState) reloadEquals() error {
	before, after := s.lane.Before, s.lane.After
	if len(before) == 0 {
		return errors.New("the transcript showed no node before the reload")
	}
	seen := map[string]bool{}
	for _, n := range before {
		id, _, _ := strings.Cut(n, " | ")
		if seen[id] {
			return fmt.Errorf("node %s is shown twice before the reload: %q", id, before)
		}
		seen[id] = true
	}
	if !slices.Equal(before, after) {
		return fmt.Errorf("the transcript after the reload differs:\nbefore: %q\nafter:  %q", before, after)
	}
	if !slices.ContainsFunc(before, func(n string) bool { return strings.Contains(n, s.message) }) {
		return fmt.Errorf("the transcript does not hold the sent message %q: %q", s.message, before)
	}
	return nil
}

func (s *kblState) noTripwire() error {
	w := s.lane.Wires
	if !s.lane.Stopped {
		return errors.New("the run was never stopped, so its tripwires were not read")
	}
	if len(w.ConsoleErrors)+len(w.UnusedRecordings)+len(w.Resets) != 0 {
		return fmt.Errorf("tripwires fired: console %q, unused %q, resets %q", w.ConsoleErrors, w.UnusedRecordings, w.Resets)
	}
	if strings.Contains(s.laneLog, "web: tripwire ") {
		return fmt.Errorf("the lane log names a tripwire:\n%s", s.laneLog)
	}
	return nil
}

func (s *kblState) lanePassed() error {
	if s.laneErr != nil || !strings.Contains(s.laneLog, "--- PASS: "+kblLaneProbe) || strings.Contains(s.laneLog, "--- SKIP") {
		return fmt.Errorf("the lane test did not pass (%v):\n%s", s.laneErr, s.laneLog)
	}
	return nil
}

// --- Scenario: Lane carries no secret (golden) ---

var kblControls = []string{"lanecontrol_drop_event", "lanecontrol_script_error", "lanecontrol_unused_recording"}

func (s *kblState) workflow(rel string) error {
	root, err := kblRepoRoot()
	if err != nil {
		return err
	}
	s.wfPath = filepath.Join(root, filepath.FromSlash(rel))
	s.wfText, err = os.ReadFile(s.wfPath)
	return err
}

func (s *kblState) readWorkflow() error {
	doc, err := yamlx.Parse(s.wfPath, s.wfText)
	if err != nil {
		return err
	}
	s.wfRoot = doc.Value()
	jobs, ok := s.wfRoot.Get("jobs")
	if !ok || jobs.Kind != yamlx.Map || len(jobs.Fields) == 0 {
		return errors.New("the workflow has no jobs")
	}
	s.jobs = jobs.Fields
	var list strings.Builder
	s.runners = nil
	for _, job := range s.jobs {
		on, _ := job.Value.Get("runs-on")
		s.runners = append(s.runners, on.Text)
		fmt.Fprintf(&list, "job %s runs-on %s\n", job.Key, on.Text)
		steps, _ := job.Value.Get("steps")
		for _, step := range steps.Items {
			name, _ := step.Get("name")
			uses, _ := step.Get("uses")
			fmt.Fprintf(&list, "  step %s\n", strings.TrimSpace(name.Text+" "+uses.Text))
			env, _ := step.Get("env")
			if c, ok := env.Get("LANE_CONTROLS"); ok {
				for _, c := range strings.Fields(c.Text) {
					fmt.Fprintf(&list, "    control %s must fail\n", c)
				}
			}
		}
	}
	s.list = list.String()
	return nil
}

func (s *kblState) noSecret(ref string) error {
	if strings.Contains(string(s.wfText), ref) {
		return fmt.Errorf("the workflow references %q", ref)
	}
	for _, job := range s.jobs {
		steps, _ := job.Value.Get("steps")
		for i, step := range steps.Items {
			if strings.Contains(fmt.Sprint(step.Plain()), ref) {
				return fmt.Errorf("job %s step %d references %q", job.Key, i, ref)
			}
		}
	}
	return nil
}

func (s *kblState) noEnvironment() error {
	for _, job := range s.jobs {
		if _, ok := job.Value.Get("environment"); ok {
			return fmt.Errorf("job %s names an environment", job.Key)
		}
	}
	if perms, _ := s.wfRoot.Get("permissions"); fmt.Sprint(perms.Plain()) != "map[contents:read]" {
		return fmt.Errorf("permissions %v, want contents: read only", perms.Plain())
	}
	return nil
}

func (s *kblState) bothRunners(a, b string) error {
	got := slices.Clone(s.runners)
	slices.Sort(got)
	want := []string{a, b}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("runners %q, want %q", got, want)
	}
	return nil
}

func (s *kblState) runsContract(contract string) error {
	for _, job := range s.jobs {
		steps, _ := job.Value.Get("steps")
		found := false
		for _, step := range steps.Items {
			run, _ := step.Get("run")
			if strings.Contains(run.Text, "go -C src/harness test -tags scenario -count=1 -json") && strings.Contains(run.Text, contract) &&
				strings.Contains(run.Text, `"Action":"(skip|fail)"`) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("job %s does not run the lane contract %q failing on a skip", job.Key, contract)
		}
	}
	return nil
}

func (s *kblState) controlsFail(list string) error {
	want := strings.Fields(list)
	if !slices.Equal(want, kblControls) {
		return fmt.Errorf("the scenario names controls %q, the plan's are %q", want, kblControls)
	}
	for _, job := range s.jobs {
		steps, _ := job.Value.Get("steps")
		found := false
		for _, step := range steps.Items {
			env, _ := step.Get("env")
			c, ok := env.Get("LANE_CONTROLS")
			if !ok {
				continue
			}
			if got := strings.Fields(c.Text); !slices.Equal(got, want) {
				return fmt.Errorf("job %s runs the control builds %q, want %q", job.Key, got, want)
			}
			run, _ := step.Get("run")
			for _, frag := range []string{`if go -C src/harness test -tags "scenario,$control"`, "passed the lane", "exit 1", "--- FAIL: TestLane"} {
				if !strings.Contains(run.Text, frag) {
					return fmt.Errorf("job %s's control step lacks %q:\n%s", job.Key, frag, run.Text)
				}
			}
			found = true
		}
		if !found {
			return fmt.Errorf("job %s runs no control builds", job.Key)
		}
	}
	return nil
}

func (s *kblState) controlFiles() error {
	h, err := kblHarnessDir()
	if err != nil {
		return err
	}
	for _, c := range kblControls {
		p := filepath.Join(h, filepath.FromSlash(kblWebDir), "control_"+strings.TrimPrefix(c, "lanecontrol_")+"_test.go")
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("control %s: %v", c, err)
		}
		if first, _, _ := strings.Cut(string(b), "\n"); strings.TrimSpace(first) != "//go:build scenario && "+c {
			return fmt.Errorf("%s: build line %q, want scenario && %s", p, first, c)
		}
	}
	return nil
}

func (s *kblState) equalsGolden(name string) error {
	h, err := kblHarnessDir()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(h, filepath.FromSlash(kblWebDir), "testdata", name))
	if err != nil {
		return err
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	if s.list != want {
		return fmt.Errorf("the parsed job list differs from %s:\ngot:\n%s\nwant:\n%s", name, s.list, want)
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_keyless_browser_lane(ctx *godog.ScenarioContext) {
	s := &kblState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = kblState{}
		return c, nil
	})

	ctx.Step(`^a stub dsh binary and the stub browser built by testkit/dshbin$`, s.stubsBuilt)
	ctx.Step(`^a replay recording of (\d+) replies of which the stub answers (\d+)$`, s.aRecording)
	ctx.Step(`^web\.Start runs over the stubs and the run is stopped$`, s.startOverStubs)
	ctx.Step(`^Start returned the loopback origin and the sign-in link "([^"]*)"$`, s.originAndLink)
	ctx.Step(`^the reset recorder was installed on the page and the page was closed$`, s.recorderAndClosed)
	ctx.Step(`^the UnusedRecordings tripwire holds exactly "([^"]*)"$`, s.unusedHolds)
	ctx.Step(`^no ConsoleErrors or Resets tripwire fired$`, s.noOtherWires)
	ctx.Step(`^the test failed on the UnusedRecordings tripwire and on nothing else$`, s.failedOnUnusedOnly)
	ctx.Step(`^Start never skipped the test$`, s.neverSkipped)
	ctx.Step(`^the run's evidence was saved with the launch token redacted$`, s.evidenceRedacted)
	ctx.Step(`^the stub dsh no longer answers its sign-in link$`, s.stubGone)

	ctx.Step(`^the testhook dsh web started by web\.Start with the replay model and Chromium from DSH_BROWSER$`, s.laneStarted)
	ctx.Step(`^the test sends "([^"]*)", approves the tool call once and reloads$`, s.sendApproveReload)
	ctx.Step(`^the answer "([^"]*)" was shown on the live tail$`, s.answerShown)
	ctx.Step(`^the tool card for "([^"]*)" was shown$`, s.toolCardShown)
	ctx.Step(`^the transcript after the reload equals the one before, every node once$`, s.reloadEquals)
	ctx.Step(`^no tripwire fired$`, s.noTripwire)
	ctx.Step(`^the lane test passed and was not skipped$`, s.lanePassed)

	ctx.Step(`^the committed workflow "([^"]*)"$`, s.workflow)
	ctx.Step(`^the workflow test reads it$`, s.readWorkflow)
	ctx.Step(`^no step references "([^"]*)"$`, s.noSecret)
	ctx.Step(`^no job names an environment and the permissions are contents read only$`, s.noEnvironment)
	ctx.Step(`^both OS runners "([^"]*)" and "([^"]*)" are listed$`, s.bothRunners)
	ctx.Step(`^every job runs the lane run contract "([^"]*)"$`, s.runsContract)
	ctx.Step(`^every job expects the control builds "([^"]*)" to fail a TestLane test$`, s.controlsFail)
	ctx.Step(`^each control build tag has its control file under internal/testkit/web$`, s.controlFiles)
	ctx.Step(`^the parsed job list equals the committed "([^"]*)"$`, s.equalsGolden)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_keyless_browser_lane(t *testing.T) {
	kblOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_keyless_browser_lane",
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_keyless_browser_lane,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_keyless_browser_lane.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("keyless browser lane scenarios failed")
	}
}
