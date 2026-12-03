//go:build e2e

package e2e

// Stage 6.11 "Admin Commands and Admin Guarded Batch" (harness:DSH-M4, impl.md
// DH-S-38; DH-D-CLI-7, TC-26, INV-12, DH-E-CLI-4).
//
// Every scenario runs real built dsh processes:
//   - the surface scenario runs the release dsh's `help --all --json` and
//     compares it byte for byte with the committed golden (proof: golden);
//   - the admin delete scenario starts a testhook `dsh web` on a temp home whose
//     host.testkit-sessions makes one idle and one mid-turn session, then runs
//     `dsh session delete` from a second dsh process (service:dsh-process);
//   - DH-E-CLI-4 runs the guarded scenario itself (the scenario-tagged
//     TestAdminCommandsBesideALiveHost, required so a skip fails) and reads its
//     report row and its before-and-after listings of the shared home.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// admDshPackage is the dsh the scenarios build: the release build and the
// testhook build (whose catalogue carries host.testkit-sessions).
const admDshPackage = "github.com/smartpcr/agent-plugin/src/harness/cmd/dsh"

// admModuleRel is the harness module's directory relative to this package.
var admModuleRel = filepath.Join("..", "..", "..")

var (
	admOuterT *testing.T
	admStart  time.Time // when the suite started, for the -timeout hint
	admDsh    string    // the release dsh, built once per suite
	admHook   string    // the testhook dsh, built once per suite
)

// admWithin bounds each wait on a dsh process or host.
const admWithin = 2 * time.Minute

// The exit statuses the scenarios assert (cli/output, app-cli.md §6.2.4).
const (
	admOK      = 0
	admInvalid = 5
	admBusy    = 6
	admUsage   = 64
)

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type admState struct {
	cleanups []func()

	// surface
	golden []byte
	help   admRun
	doc    admSurface

	// admin delete
	root, ws string
	origin   string // the host's bound origin, from its runtime record
	web      *admWeb
	idle     string
	busy     string
	spill    string
	busyN    int
	del      admRun

	// DH-E-CLI-4
	cli4Out    string
	cli4Rows   []admRow
	cli4Before []string
	cli4After  []string
	cli4Err    error
}

func (s *admState) cleanup(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *admState) close() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

type admRun struct {
	stdout, stderr string
	code           int
}

// admDshRun runs bin with args, on home when home is set.
func admDshRun(bin, root string, args ...string) (admRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), admWithin)
	defer cancel()
	if root != "" {
		args = append([]string{"--home", root}, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = admEnv()
	if root != "" {
		cmd.Dir = filepath.Dir(root)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := admRun{stdout: out.String(), stderr: errb.String()}
	if cmd.ProcessState != nil {
		r.code = cmd.ProcessState.ExitCode()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return r, fmt.Errorf("dsh %v: %w", args, err)
	}
	return r, nil
}

// admEnv is a launch's environment: a display, so the host may open its
// (testhook) browser, no SSH session and no inherited DSH_HOME.
func admEnv() []string {
	env := []string{"DISPLAY=:0"}
	for _, kv := range os.Environ() {
		u := strings.ToUpper(kv)
		if !strings.HasPrefix(u, "SSH_") && !strings.HasPrefix(kv, "DISPLAY=") && !strings.HasPrefix(u, "DSH_HOME=") {
			env = append(env, kv)
		}
	}
	return env
}

// ---------------------------------------------------------------------------
// Scenario: Command surface equals the binary
// ---------------------------------------------------------------------------

type admSurface struct {
	Commands []struct {
		Name  string `json:"name"`
		Admin string `json:"admin"`
		Group bool   `json:"group"`
	} `json:"commands"`
}

func (s *admState) builtDshAndGolden(rel string) error {
	b, err := os.ReadFile(filepath.Join(admModuleRel, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed surface golden: %w", err)
	}
	if len(b) == 0 {
		return errors.New("the committed surface golden is empty")
	}
	s.golden = b
	return nil
}

func (s *admState) dshCommandRuns(line string) error {
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "dsh" {
		return fmt.Errorf("%q is not a dsh command line", line)
	}
	r, err := admDshRun(admDsh, "", f[1:]...)
	s.help = r
	return err
}

func (s *admState) exitsWith(code int) error {
	if s.help.code != code {
		return fmt.Errorf("exited %d, want %d:\n%s", s.help.code, code, s.help.stderr)
	}
	return nil
}

func (s *admState) outputEqualsGolden() error {
	got := []byte(s.help.stdout)
	if !bytes.Equal(got, s.golden) {
		gl, wl := bytes.Split(got, []byte("\n")), bytes.Split(s.golden, []byte("\n"))
		for i := 0; i < len(gl) || i < len(wl); i++ {
			var g, w []byte
			if i < len(gl) {
				g = gl[i]
			}
			if i < len(wl) {
				w = wl[i]
			}
			if !bytes.Equal(g, w) {
				return fmt.Errorf("the binary's surface differs from the golden at line %d:\n got: %q\nwant: %q\n(%d bytes vs %d)", i+1, g, w, len(got), len(s.golden))
			}
		}
		return fmt.Errorf("the binary's surface differs from the golden (%d bytes vs %d)", len(got), len(s.golden))
	}
	if err := json.Unmarshal(got, &s.doc); err != nil {
		return fmt.Errorf("the surface is not JSON: %w", err)
	}
	fmt.Printf("    evidence: dsh help --all --json = surface.golden (%d bytes, %d commands)\n", len(got), len(s.doc.Commands))
	return nil
}

func (s *admState) surfaceClasses(name, class string) error {
	for _, c := range s.doc.Commands {
		if c.Name == name {
			if c.Admin != class {
				return fmt.Errorf("%s is admin %q, want %q", name, c.Admin, class)
			}
			return nil
		}
	}
	return fmt.Errorf("the surface does not list %s", name)
}

func (s *admState) helpJSONWithoutAll(code int) error {
	r, err := admDshRun(admDsh, "", "help", "--json")
	if err != nil {
		return err
	}
	if r.code != code {
		return fmt.Errorf("dsh help --json exited %d, want %d:\n%s%s", r.code, code, r.stdout, r.stderr)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Admin delete beside a live host
// ---------------------------------------------------------------------------

// admHoldingModel serves the kit's SSE dialect: its first request ends its turn
// at once; every later one is an open stream that never finishes (held closes
// when the second arrives).
func admHoldingModel(s *admState) (url string, held <-chan struct{}) {
	arrived := make(chan struct{})
	var mu sync.Mutex
	n := 0
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		i := n
		if i == 2 {
			close(arrived)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if i == 1 {
			fmt.Fprint(w, "event: text\ndata: {\"text\":\"done\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv.Start()
	s.cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv.URL, arrived
}

// admHostOrigin waits for the runtime record (<home>/run/web-*.json) that the
// host w writes once its listener is bound, and returns the origin it names. The
// record must name w's pid and a real port, so an HTTP check against the origin
// reaches this host and no other listener.
func admHostOrigin(w *admWeb, root string) (string, error) {
	pid := w.cmd.Process.Pid
	var last string
	for deadline := time.Now().Add(admWithin); ; time.Sleep(50 * time.Millisecond) {
		recs, _ := filepath.Glob(filepath.Join(home.New(root).Run(), "web-*.json"))
		for _, p := range recs {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var rec hostlaunch.Record
			if err := json.Unmarshal(b, &rec); err != nil {
				last = fmt.Sprintf("%s: %v", p, err)
				continue
			}
			if rec.PID != pid {
				last = fmt.Sprintf("%s names pid %d, want the host's %d", p, rec.PID, pid)
				continue
			}
			u, err := url.Parse(rec.Origin)
			if err != nil || u.Port() == "" || u.Port() == "0" {
				return "", fmt.Errorf("runtime record %s origin %q names no bound port (%v)", p, rec.Origin, err)
			}
			return strings.TrimSuffix(rec.Origin, "/"), nil
		}
		if w.exited() {
			return "", fmt.Errorf("dsh web exited before writing its runtime record:\n%s", w.out.String())
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the host never wrote its runtime record (records %v; %s):\n%s", recs, last, w.out.String())
		}
	}
}

var admSessionLine = regexp.MustCompile(`testkit-session: (\d+) (\S+)`)

func (s *admState) liveHostWithSessions() error {
	// A short home: the control socket's path is bounded.
	dir, err := os.MkdirTemp("", "dshadm-")
	if err != nil {
		return err
	}
	s.cleanup(func() { _ = os.RemoveAll(dir) })
	s.root, s.ws = filepath.Join(dir, "home"), filepath.Join(dir, "ws")
	if err := os.MkdirAll(s.ws, 0o700); err != nil {
		return err
	}
	if err := home.Ensure(home.New(s.root)); err != nil {
		return err
	}
	url, held := admHoldingModel(s)
	q := strconv.Quote
	temphome.Layer(admOuterT, s.root, profile.Web,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+q(url)+"\n"+
			"    - id: sessions\n      name: host.testkit-sessions\n      config:\n        workspace: "+q(s.ws)+
			"\n        route: fake\n        prompts: [idle, busy]\n"+
			"- id: host.conversation\n  name: host.conversation\n  merge:\n    route: fake\n    models: ["+q(model.ModelName)+"]\n")
	if s.web, err = admStartWeb(admHook, s.root); err != nil {
		return err
	}
	s.cleanup(func() { s.web.stop(admHook, s.root) })
	if s.origin, err = admHostOrigin(s.web, s.root); err != nil {
		return err
	}

	ids := map[string]string{}
	deadline := time.Now().Add(admWithin)
	for len(ids) < 2 {
		out := s.web.out.String()
		for _, m := range admSessionLine.FindAllStringSubmatch(out, -1) {
			ids[m[1]] = m[2]
		}
		if strings.Contains(out, "testkit-session: 0 failed") || strings.Contains(out, "testkit-session: 1 failed") {
			return fmt.Errorf("the host did not make its sessions:\n%s", out)
		}
		if s.web.exited() {
			return fmt.Errorf("dsh web exited before it made its sessions:\n%s", out)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the host never made its sessions:\n%s", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-held:
	case <-time.After(admWithin):
		return fmt.Errorf("the second session's turn never reached the model:\n%s", s.web.out.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), admWithin)
	defer cancel()
	s.idle, s.busy = ids["0"], ids["1"]
	for !admTurnEnded(ctx, s.root, s.idle) && !admTurnEnded(ctx, s.root, s.busy) {
		select {
		case <-ctx.Done():
			return errors.New("neither session finished its turn")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if admTurnEnded(ctx, s.root, s.busy) {
		s.idle, s.busy = s.busy, s.idle
	}
	s.busyN = len(admReadLog(ctx, s.root, s.busy))
	if s.busyN == 0 {
		return fmt.Errorf("the mid-turn session %s has no events", s.busy)
	}
	fmt.Printf("    evidence: host pid %d holds idle S=%s and mid-turn B=%s (%d events)\n", s.web.cmd.Process.Pid, s.idle, s.busy, s.busyN)
	return nil
}

func (s *admState) spilledBlob() error {
	s.spill = filepath.Join(home.New(s.root).Spill(), sqlite.SpillName(s.idle))
	if err := os.MkdirAll(s.spill, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.spill, "blob"), []byte("x"), 0o600)
}

func (s *admState) deleteRunsFromSecond() error {
	if s.web.exited() {
		return fmt.Errorf("the host is not running:\n%s", s.web.out.String())
	}
	r, err := admDshRun(admHook, s.root, "session", "delete", s.idle)
	s.del = r
	return err
}

func (s *admState) deleteExitsPrinting() error {
	if s.del.code != admOK || s.del.stdout != "deleted "+s.idle+"\n" {
		return fmt.Errorf("dsh session delete %s exited %d, want 0 printing \"deleted %s\":\n%s%s\nhost:\n%s", s.idle, s.del.code, s.idle, s.del.stdout, s.del.stderr, s.web.out.String())
	}
	return nil
}

func (s *admState) noReleaseWarning() error {
	if strings.Contains(s.del.stderr, "did not release") || strings.Contains(s.del.stderr, "warning:") {
		return fmt.Errorf("the delete warned instead of the host releasing S:\n%s", s.del.stderr)
	}
	return nil
}

func (s *admState) idleGone() error {
	ctx, cancel := context.WithTimeout(context.Background(), admWithin)
	defer cancel()
	if recs := admReadLog(ctx, s.root, s.idle); len(recs) != 0 {
		return fmt.Errorf("session %s still has %d events", s.idle, len(recs))
	}
	if _, err := os.Stat(s.spill); !os.IsNotExist(err) {
		return fmt.Errorf("the spilled blob of %s is left: %v", s.idle, err)
	}
	return nil
}

func (s *admState) listDropsIdleKeepsBusy() error {
	r, err := admDshRun(admHook, s.root, "session", "list")
	if err != nil {
		return err
	}
	if r.code != admOK || strings.Contains(r.stdout, s.idle) || !strings.Contains(r.stdout, s.busy) {
		return fmt.Errorf("dsh session list exited %d, want %s and not %s:\n%s%s", r.code, s.busy, s.idle, r.stdout, r.stderr)
	}
	return nil
}

func (s *admState) secondDeleteNotFound(code int, reason string) error {
	r, err := admDshRun(admHook, s.root, "session", "delete", s.idle)
	if err != nil {
		return err
	}
	if r.code != code || !strings.Contains(r.stderr, reason) {
		return fmt.Errorf("the second delete of %s exited %d, want %d %s:\n%s%s", s.idle, r.code, code, reason, r.stdout, r.stderr)
	}
	return nil
}

func (s *admState) busyDeleteOwned(code int, reason string) error {
	r, err := admDshRun(admHook, s.root, "session", "delete", s.busy)
	if err != nil {
		return err
	}
	if r.code != code || !strings.Contains(r.stderr, reason) {
		return fmt.Errorf("deleting the mid-turn session exited %d, want %d %s:\n%s%s", r.code, code, reason, r.stdout, r.stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), admWithin)
	defer cancel()
	if n := len(admReadLog(ctx, s.root, s.busy)); n < s.busyN {
		return fmt.Errorf("the refused session %s lost events: %d, had %d", s.busy, n, s.busyN)
	}
	return nil
}

func (s *admState) hostStillServing() error {
	if s.web.exited() {
		return fmt.Errorf("the host exited:\n%s", s.web.out.String())
	}
	var last error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		resp, err := http.Get(s.origin + "/")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 500 {
				return fmt.Errorf("the host answered GET / with %d after the delete", resp.StatusCode)
			}
			fmt.Printf("    evidence: host pid %d still serving its recorded origin %s: GET / -> %d (any HTTP answer; the UI is sign-in gated)\n", s.web.cmd.Process.Pid, s.origin, resp.StatusCode)
			return nil
		}
		last = err
	}
	return fmt.Errorf("the host stopped serving HTTP: %v", last)
}

func (s *admState) statusOK() error {
	r, err := admDshRun(admHook, s.root, "status")
	if err != nil {
		return err
	}
	if r.code != admOK {
		return fmt.Errorf("dsh status exited %d:\n%s%s", r.code, r.stdout, r.stderr)
	}
	return nil
}

func admTurnEnded(ctx context.Context, root, id string) bool {
	for _, r := range admReadLog(ctx, root, id) {
		if r.Type == event.TurnEndType.Name() {
			return true
		}
	}
	return false
}

// admReadLog is a session's records, read without a lease.
func admReadLog(ctx context.Context, root, id string) []store.Record {
	st, err := sqlite.InspectHome(ctx, home.New(root))
	if err != nil {
		return nil
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, id)
	if err != nil {
		return nil
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, _ := rd.Read(ctx, 0, 0, store.ReadOptions{})
	return recs
}

// admBuf is a buffer a host's output is copied into while steps read it.
type admBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *admBuf) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *admBuf) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

type admWeb struct {
	cmd  *exec.Cmd
	out  admBuf
	done chan struct{}
}

func admStartWeb(bin, root string) (*admWeb, error) {
	w := &admWeb{cmd: exec.Command(bin, "--home", root, "web", "--port", "0", "--no-open"), done: make(chan struct{})}
	w.cmd.Env, w.cmd.Dir = admEnv(), filepath.Dir(root)
	w.cmd.Stdout, w.cmd.Stderr = &w.out, &w.out
	if err := w.cmd.Start(); err != nil {
		return nil, fmt.Errorf("dsh web: %w", err)
	}
	go func() { _ = w.cmd.Wait(); close(w.done) }()
	return w, nil
}

func (w *admWeb) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// stop asks the host to stop (dsh stop --yes) and kills it after a minute.
func (w *admWeb) stop(bin, root string) {
	if w.exited() {
		return
	}
	_, _ = admDshRun(bin, root, "stop", "--yes")
	select {
	case <-w.done:
		return
	case <-time.After(time.Minute):
	}
	_ = w.cmd.Process.Kill()
	<-w.done
}

// ---------------------------------------------------------------------------
// Scenario: Guarded DH-E-CLI-4 on a shared scratch home
// ---------------------------------------------------------------------------

// admGuardedBatch is the harness gate's batch table, relative to this package.
var admGuardedBatch = filepath.Join(admModuleRel, "..", "..", "tools", "harness-gate", "guarded", "batch.go")

func (s *admState) gateDeclaresBatch(env string) error {
	b, err := os.ReadFile(admGuardedBatch)
	if err != nil {
		return err
	}
	_, rest, ok := strings.Cut(string(b), `"38.4": {`)
	block, _, closed := strings.Cut(rest, "\n\t},")
	if !ok || !closed {
		return fmt.Errorf("the gate's batch table %s has no batch 38.4", admGuardedBatch)
	}
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`Step:\s*"38\.4"`),
		regexp.MustCompile(`IDs:\s*\[\]string\{"DH-E-CLI-4"\}`),
		regexp.MustCompile(`Environment:\s*` + regexp.QuoteMeta(strconv.Quote(env))),
	} {
		if !want.MatchString(block) {
			return fmt.Errorf("the gate's batch 38.4 lacks %s:\n%s", want, block)
		}
	}
	return nil
}

// admRow is a scenario report row (testkit/scenario.Row).
type admRow struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason"`
	OS     string `json:"os"`
}

func (s *admState) sharedScratchHome() error {
	// The scenario makes the shared scratch home and its live host itself: here
	// only that this host is one of its lanes (Linux or Windows).
	switch runtime.GOOS {
	case "linux", "windows":
		return nil
	default:
		return fmt.Errorf("DH-E-CLI-4 runs on the Linux and Windows lanes, not %s (macOS returns with its stage)", runtime.GOOS)
	}
}

var admListing = regexp.MustCompile(`the shared home (before|after): (\[.*\])`)
var admQuoted = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

func (s *admState) batchRuns() error {
	dir, err := os.MkdirTemp("", "dshcli4-")
	if err != nil {
		return err
	}
	s.cleanup(func() { _ = os.RemoveAll(dir) })
	report := filepath.Join(dir, "report.jsonl")
	limit, childTimeout, err := admCLI4Budget(admOuterT.Deadline())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-tags", "scenario", "-count=1", "-v", "-timeout", childTimeout.String(),
		"-run", "^TestAdminCommandsBesideALiveHost$", "./internal/testkit/scenarios/")
	cmd.Dir = admModuleRel
	// The child's own -timeout ends it first, after the scenario's dsh stop
	// --yes cleanup; this is the backstop for a hung run. Killing only the go
	// driver would leave the test binary and its dsh web on the shared home.
	cmd.Cancel = func() error { return admKillTree(cmd.Process.Pid) }
	cmd.WaitDelay = 30 * time.Second
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "DSH_REQUIRE_SCENARIOS=") && !strings.HasPrefix(kv, "DSH_SCENARIO_REPORT=") && !strings.HasPrefix(strings.ToUpper(kv), "DSH_HOME=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "DSH_REQUIRE_SCENARIOS=DH-E-CLI-4", "DSH_SCENARIO_REPORT="+report)
	raw, runErr := cmd.CombinedOutput()
	s.cli4Out = string(raw)
	fmt.Printf("    [DH-E-CLI-4, TestAdminCommandsBesideALiveHost]\n%s\n", admIndent(s.cli4Out))

	f, err := os.Open(report)
	if err != nil {
		return fmt.Errorf("the DH-E-CLI-4 run wrote no report (%v): %w", runErr, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var row admRow
		if json.Unmarshal(sc.Bytes(), &row) == nil && row.Kind == "scenario" {
			s.cli4Rows = append(s.cli4Rows, row)
		}
	}
	for _, m := range admListing.FindAllStringSubmatch(s.cli4Out, -1) {
		var items []string
		for _, q := range admQuoted.FindAllString(m[2], -1) {
			if v, err := strconv.Unquote(q); err == nil {
				items = append(items, v)
			}
		}
		if m[1] == "before" {
			s.cli4Before = items
		} else {
			s.cli4After = items
		}
	}
	s.cli4Err = runErr
	return nil
}

func admIndent(s string) string {
	return "      " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n      ")
}

const (
	// admCLI4Child is the nested go test's -timeout: DH-E-CLI-4's own 15m
	// deadline, its dsh build and its dsh stop --yes cleanup.
	admCLI4Child = 18 * time.Minute
	// admCLI4Driver is the go driver's compile and link before the child's
	// timer starts, and its exit after.
	admCLI4Driver = 2 * time.Minute
	// admCleanupMargin is what the outer test keeps after the nested run: the
	// tree kill, the report, the remaining steps and the scenario cleanups.
	admCleanupMargin = 2 * time.Minute
)

// admCLI4Budget is the nested run's bound and the child's -timeout, failing
// before the run starts when the outer go test deadline cannot hold them: a
// shorter child -timeout would end the scenario before its own deadline and
// cleanup, and an outer panic mid-run leaves no verdict.
func admCLI4Budget(deadline time.Time, ok bool) (limit, child time.Duration, err error) {
	limit = admCLI4Child + admCLI4Driver
	if !ok {
		return limit, admCLI4Child, nil
	}
	if left := time.Until(deadline); left-admCleanupMargin < limit {
		need := (time.Since(admStart) + limit + admCleanupMargin).Round(time.Minute) + time.Minute
		return 0, 0, fmt.Errorf("only %s of the go test deadline remains; DH-E-CLI-4 needs %s plus %s for cleanup: rerun with -timeout >= %s",
			left.Round(time.Second), limit, admCleanupMargin, need)
	}
	return limit, admCLI4Child, nil
}

// admKillTree kills pid and every process under it: the go driver, the
// scenario test binary and the dsh processes it started.
func admKillTree(pid int) error {
	if runtime.GOOS == "windows" {
		return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	}
	kids := map[int][]int{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold spaces and parentheses.
		i := bytes.LastIndexByte(stat, ')')
		if i < 0 {
			continue
		}
		if f := strings.Fields(string(stat[i+1:])); len(f) > 1 {
			if ppid, err := strconv.Atoi(f[1]); err == nil {
				kids[ppid] = append(kids[ppid], n)
			}
		}
	}
	var order []int
	var walk func(int)
	walk = func(p int) {
		for _, c := range kids[p] {
			walk(c)
		}
		order = append(order, p)
	}
	walk(pid)
	var first error
	for _, p := range order {
		if proc, err := os.FindProcess(p); err == nil {
			if err := proc.Kill(); err != nil && p == pid && !errors.Is(err, os.ErrProcessDone) {
				first = err
			}
		}
	}
	return first
}

func (s *admState) recordsVerdict(want string) error {
	var rows []admRow
	for _, r := range s.cli4Rows {
		if r.ID == "DH-E-CLI-4" {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("the run reported %d DH-E-CLI-4 rows, want 1: %+v (go test: %v)", len(rows), s.cli4Rows, s.cli4Err)
	}
	verdict := map[string]string{"passed": "pass", "failed": "fail", "skipped": "skip"}[rows[0].Result]
	fmt.Printf("    evidence: DH-E-CLI-4 (%s lane) verdict %s %s\n", rows[0].OS, verdict, rows[0].Reason)
	if verdict != want {
		return fmt.Errorf("DH-E-CLI-4 recorded %q (%s), want %q", verdict, rows[0].Reason, want)
	}
	if s.cli4Err != nil {
		return fmt.Errorf("DH-E-CLI-4 passed its row but go test failed: %v", s.cli4Err)
	}
	return nil
}

func (s *admState) listingsBeforeAndAfter() error {
	if len(s.cli4Before) == 0 || len(s.cli4After) == 0 {
		return fmt.Errorf("the run logged no before (%d) or after (%d) listing of the shared home", len(s.cli4Before), len(s.cli4After))
	}
	fmt.Printf("    evidence: DH-E-CLI-4 shared home before: %q\n", s.cli4Before)
	fmt.Printf("    evidence: DH-E-CLI-4 shared home after: %q\n", s.cli4After)
	// The live host's run record is in both: the admin commands ran beside it.
	for _, l := range [][]string{s.cli4Before, s.cli4After} {
		if !slices.ContainsFunc(l, func(p string) bool { return strings.HasPrefix(p, home.RunDir+"/web-") && strings.HasSuffix(p, ".json") }) {
			return fmt.Errorf("a listing holds no live web host record: %q", l)
		}
	}
	// plugin add installed the fixture into the home between the listings.
	if slices.Contains(s.cli4Before, "plugins/stub") || !slices.Contains(s.cli4After, "plugins/stub") {
		return fmt.Errorf("the after-listing does not show the plugin the admin commands added: before %q, after %q", s.cli4Before, s.cli4After)
	}
	return nil
}

func (s *admState) storeStillHeld() error {
	if !slices.Contains(s.cli4After, home.DBName) {
		return fmt.Errorf("the shared home lost its session store %s: %q", home.DBName, s.cli4After)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_admin_commands_and_admin_guarded_batch(ctx *godog.ScenarioContext) {
	s := &admState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if admOuterT == nil || admDsh == "" || admHook == "" {
			return c, errors.New("the suite must run from TestE2E_connectors_plugins_credentials_and_operations_admin_commands_and_admin_guarded_batch")
		}
		*s = admState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^the built release dsh and the committed surface golden "([^"]+)"$`, s.builtDshAndGolden)
	ctx.Step(`^"(dsh help --all --json)" runs$`, s.dshCommandRuns)
	ctx.Step(`^it exits (\d+)$`, s.exitsWith)
	ctx.Step(`^its output equals the surface golden byte for byte$`, s.outputEqualsGolden)
	ctx.Step(`^the surface classes "([^"]+)" as admin "([^"]+)"$`, s.surfaceClasses)
	ctx.Step(`^"dsh help --json" without --all is a usage error with status (\d+)$`, s.helpJSONWithoutAll)

	ctx.Step(`^a running dsh web on a temp home holding an idle session S and a mid-turn session B$`, s.liveHostWithSessions)
	ctx.Step(`^session S has a spilled blob in the home$`, s.spilledBlob)
	ctx.Step(`^"dsh session delete S" runs from a second dsh process$`, s.deleteRunsFromSecond)
	ctx.Step(`^the delete exits 0 printing "deleted S"$`, s.deleteExitsPrinting)
	ctx.Step(`^no host warned that it did not release S$`, s.noReleaseWarning)
	ctx.Step(`^session S has no events left in the store and its spilled blob is gone$`, s.idleGone)
	ctx.Step(`^"dsh session list" no longer lists S but still lists B$`, s.listDropsIdleKeepsBusy)
	ctx.Step(`^deleting S a second time exits (\d+) with "([^"]+)"$`, s.secondDeleteNotFound)
	ctx.Step(`^"dsh session delete B" from a second process exits (\d+) with "([^"]+)" and B keeps its events$`, s.busyDeleteOwned)
	ctx.Step(`^the dsh web host is still running and serving HTTP$`, s.hostStillServing)
	ctx.Step(`^"dsh status" exits 0$`, s.statusOK)

	ctx.Step(`^the gate declares batch 38\.4 for DH-E-CLI-4 on a "([^"]+)"$`, s.gateDeclaresBatch)
	ctx.Step(`^a shared scratch home with a live host, made by the DH-E-CLI-4 scenario on this host's lane$`, s.sharedScratchHome)
	ctx.Step(`^the batch runs DH-E-CLI-4 as a required scenario$`, s.batchRuns)
	ctx.Step(`^DH-E-CLI-4 records "([^"]+)"$`, s.recordsVerdict)
	ctx.Step(`^the run logged the shared home's listing before and after the admin commands$`, s.listingsBeforeAndAfter)
	ctx.Step(`^the shared home still holds its session store after the admin commands$`, s.storeStillHeld)
}

// TestE2E_connectors_plugins_credentials_and_operations_admin_commands_and_admin_guarded_batch
// runs the stage 6.11 scenarios (impl.md DH-S-38): the binary's surface against
// its golden, an admin delete beside a live host and DH-E-CLI-4.
func TestE2E_connectors_plugins_credentials_and_operations_admin_commands_and_admin_guarded_batch(t *testing.T) {
	admOuterT = t
	admStart = time.Now()
	admDsh = launcher.Build(t, ".", admDshPackage)
	admHook = launcher.Build(t, ".", admDshPackage, "testhook")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_admin_commands_and_admin_guarded_batch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_admin_commands_and_admin_guarded_batch.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("admin commands and admin guarded batch scenarios failed")
	}
}
