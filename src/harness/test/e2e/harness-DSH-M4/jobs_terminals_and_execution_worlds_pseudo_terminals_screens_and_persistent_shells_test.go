//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	sblocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/screen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

// The wsl.sh lane from a Windows host: the parent cross-compiles this suite for
// linux and runs one @lane-linux row inside WSL with ptsChildEnv naming the
// row's tag. The child asserts every step of its row itself and records what it
// observed at ptsReportEnv; the parent asserts its Then steps on that record.
const (
	ptsChildEnv  = "PTS_LANE_CHILD"
	ptsReportEnv = "PTS_LANE_REPORT"
	ptsLanesEnv  = "PTS_LANES"
	ptsTestName  = "TestE2E_jobs_terminals_and_execution_worlds_pseudo_terminals_screens_and_persistent_shells"
)

// ptsStageEnv marks this binary re-executed by the sandbox seam as the launch
// stage of the persistent shell. It has no DSH_ prefix because the environment
// builder strips DSH_* names, and it keeps sibling suites' stages apart.
const ptsStageEnv = "PTSE2E_STAGE"

// init serves the sandbox-launch stage before the test framework starts when
// this binary is re-executed as the stage of this suite's persistent shell.
func init() {
	if os.Getenv(ptsStageEnv) != "1" {
		return
	}
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
}

// ptsLaunch is the plan of the shells this suite starts itself: the lane's own
// shell, given no model input.
var ptsLaunch = sandbox.Trusted("e2e: the lane's shell, started by the suite with fixed input")

// ptsRestoreStream is the recorded byte stream behind restore.golden: history,
// palette, bright, 256 and RGB colours, attributes, a wrapped line, cursor
// moves, bracketed paste, a hidden cursor and the alternate screen, entered
// with a magenta pen at (2,6) and left with a cyan pen active.
const ptsRestoreStream = "\x1b[31mred\x1b[0m plain\r\n" +
	"\x1b[1;44mbold on blue\x1b[0m\r\n" +
	"a line longer than twenty columns wraps\r\n" +
	"\x1b[93mbright\x1b[0m \x1b[5;38;5;200m\x1b[4mix\x1b[0m\r\n" +
	"four\r\nfive\r\nsix\r\nseven" +
	"\x1b[2;3H\x1b[7mrev\x1b[0m\x1b[?2004h\x1b[35m" +
	"\x1b[?1049h\x1b[0m\x1b[H\x1b[32malt page\x1b[0m\x1b[3;5H\x1b[38;2;1;2;3mrgb\x1b[0m" +
	"\x1b[2;2H\x1b[?25l\x1b[36m"

// ptsScreenOpts is the screen the golden was recorded on.
var ptsScreenOpts = screen.Options{Cols: 20, Rows: 6, History: 100}

// ptsGoldenDir is the screen package, which owns the committed golden.
var ptsGoldenDir = filepath.Join("..", "..", "..", "internal", "world", "terminal", "screen")

var ptsTag = regexp.MustCompile(`__DSH_(START|END)_(\S+)`)

// ptsFrame is one chunk a reader received.
type ptsFrame struct {
	Seq   uint64 `json:"seq"`
	Bytes []byte `json:"bytes"`
}

// ptsCall is one persistent call as its caller saw it; times are nanoseconds
// from the scenario's base.
type ptsCall struct {
	Command    string `json:"command"`
	Outcome    string `json:"outcome"`
	ShellState string `json:"shellState"`
	ExitCode   int    `json:"exitCode"`
	Cwd        string `json:"cwd"`
	Output     string `json:"output"`
	DurationMs int64  `json:"durationMs"`
	ArrivedNs  int64  `json:"arrivedNs"`
	ReturnedNs int64  `json:"returnedNs"`
	Err        string `json:"err,omitempty"`
}

// ptsObs is what a row observed; a child on the wsl.sh lane records it.
type ptsObs struct {
	GOOS      string     `json:"goos"`
	Shell     string     `json:"shell"`
	Argv      []string   `json:"argv"`
	Screen    string     `json:"screen"`
	SnapA     uint64     `json:"snapA"`
	SnapB     uint64     `json:"snapB"`
	FramesA   []ptsFrame `json:"framesA"`
	FramesB   []ptsFrame `json:"framesB"`
	Calls     []ptsCall  `json:"calls"`
	Tags      []string   `json:"tags"`
	Terminals int        `json:"terminals"`
}

// ptsCapture is the shellpty backend, keeping the terminal it started so the
// row can look at the job object behind it.
type ptsCapture struct {
	*shellpty.Backend
	mu   sync.Mutex
	term *subprocess.Terminal
}

func (c *ptsCapture) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	conn, err := c.Backend.Start(ctx, req)
	if t, ok := conn.(*subprocess.Terminal); ok {
		c.mu.Lock()
		c.term = t
		c.mu.Unlock()
	}
	return conn, err
}

func (c *ptsCapture) terminal() *subprocess.Terminal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.term
}

// ptsDirs is a working-directory lookup with one root for every session.
type ptsDirs struct{ root string }

func (d ptsDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d ptsDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d ptsDirs) Path() (string, error) { return d.root, nil }
func (d ptsDirs) Root() (string, error) { return d.root, nil }

// ptsWorld is the state of one scenario.
type ptsWorld struct {
	remote bool // the wsl.sh lane is reached through WSL
	ran    bool // the child already ran this row
	obs    ptsObs
	base   time.Time

	terms   *terminal.Service
	capture *ptsCapture
	owner   terminal.Owner
	id      string

	sb   *sblocal.Service
	p    *shelltools.Persistent
	call htools.Run

	stream []byte
	snap   []byte

	tmp string
}

func (w *ptsWorld) cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if w.p != nil {
		_ = w.p.Close(ctx)
	}
	if w.terms != nil {
		_ = w.terms.Shutdown(ctx)
	}
	if w.sb != nil {
		_ = w.sb.Close()
	}
	if w.tmp != "" {
		_ = os.RemoveAll(w.tmp)
	}
}

func (w *ptsWorld) tempDir() (string, error) {
	if w.tmp == "" {
		d, err := os.MkdirTemp("", "pts-e2e-")
		if err != nil {
			return "", err
		}
		w.tmp = d
	}
	return w.tmp, nil
}

func (w *ptsWorld) screenText() (string, error) {
	text, _, err := w.terms.Read(w.owner, w.id)
	return text, err
}

func ptsLines(text string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		out = append(out, strings.TrimRight(l, " \r"))
	}
	return out
}

func ptsHasLine(text, want string) bool { return slices.Contains(ptsLines(text), want) }

// --- the win.ps1 lane: ConPTY -------------------------------------------------

func (w *ptsWorld) theWinLane(probe string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("this host is %s, not the win.ps1 lane", runtime.GOOS)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "cmd.exe", "/d", "/c", probe).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Windows") {
		return fmt.Errorf("preflight %q failed: %v: %q", probe, err, out)
	}
	groups, err := exec.CommandContext(ctx, "whoami.exe", "/groups").Output()
	if err != nil {
		return fmt.Errorf("preflight could not read the token's integrity level: %w", err)
	}
	if g := string(groups); strings.Contains(g, "S-1-16-12288") || strings.Contains(g, "S-1-16-16384") {
		return errors.New("the win.ps1 lane runs non-elevated; this process is elevated")
	}
	pty, err := proc.Open(proc.Size{Cols: 80, Rows: 24})
	if err != nil {
		return fmt.Errorf("ConPTY probe: %w", err)
	}
	if err := pty.Close(ctx); err != nil {
		return fmt.Errorf("ConPTY probe close: %w", err)
	}
	return nil
}

func (w *ptsWorld) conptySessionEchoes(program, word string) error {
	if program != "pwsh -NoProfile" {
		return fmt.Errorf("the feature names %q; this step runs pwsh -NoProfile", program)
	}
	env := subprocess.Env(os.Environ())
	path, err := subprocess.Lookup("pwsh", env)
	if err != nil {
		return fmt.Errorf("the win.ps1 lane requires pwsh on PATH: %w", err)
	}
	b, err := shellpty.New(shellpty.Config{Dialect: shellpty.Pwsh, Path: path, Env: env, Launch: ptsLaunch})
	if err != nil {
		return err
	}
	argv, err := b.Argv()
	if err != nil {
		return err
	}
	if !slices.Contains(argv, "-NoProfile") {
		return fmt.Errorf("the pwsh session's argv %q has no -NoProfile", argv)
	}
	w.obs.GOOS, w.obs.Shell, w.obs.Argv = runtime.GOOS, path, argv
	w.capture = &ptsCapture{Backend: b}
	w.terms = terminal.New(map[string]terminal.Backend{"shell": w.capture}, terminal.Options{SendTimeout: 60 * time.Second})
	w.owner = "pts-win"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	info, err := w.terms.Open(ctx, "shell", terminal.StartRequest{Owner: w.owner, Size: proc.Size{Cols: 100, Rows: 30}})
	if err != nil {
		return fmt.Errorf("Open: %w", err)
	}
	w.id = info.ID
	if w.capture.terminal() == nil {
		return errors.New("the backend started no subprocess.Terminal")
	}
	// Split so the typed line never contains the word itself.
	in := "'" + word[:len(word)/2] + "' + '" + word[len(word)/2:] + "'\r"
	r, err := w.terms.Send(ctx, w.owner, w.id, terminal.SendRequest{Input: []byte(in), Idle: 10 * time.Second})
	if err != nil {
		return fmt.Errorf("Send: %w", err)
	}
	if r.Ready != terminal.Prompt {
		return fmt.Errorf("Send ended %s with %q; want the prompt", r.Ready, r.Text)
	}
	text, err := w.screenText()
	if err != nil {
		return err
	}
	w.obs.Screen = text
	return nil
}

func (w *ptsWorld) screenTextContains(word string) error {
	if !ptsHasLine(w.obs.Screen, word) {
		return fmt.Errorf("the screen has no line %q:\n%s", word, w.obs.Screen)
	}
	return nil
}

func (w *ptsWorld) resizeReportedToChild(cols, rows int) error {
	size := proc.Size{Cols: cols, Rows: rows}
	if err := w.terms.Resize(w.owner, w.id, size); err != nil {
		return fmt.Errorf("Resize: %w", err)
	}
	if got := w.terms.List(w.owner); len(got) != 1 || got[0].Size != size {
		return fmt.Errorf("the session lists %+v after the resize, want size %+v", got, size)
	}
	want := fmt.Sprintf("size=%dx%d", cols, rows)
	query := `"size=$($Host.UI.RawUI.WindowSize.Width)x$($Host.UI.RawUI.WindowSize.Height)"` + "\r"
	var last string
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); <-tick.C {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		r, err := w.terms.Send(ctx, w.owner, w.id, terminal.SendRequest{Input: []byte(query), Idle: 10 * time.Second})
		cancel()
		if err != nil {
			return fmt.Errorf("Send the size query: %w", err)
		}
		if ptsHasLine(r.Text, want) {
			return nil
		}
		last = r.Text
	}
	return fmt.Errorf("the child never reported %s; last answer %q", want, last)
}

func ptsAlive(pid int) (bool, error) {
	out, err := exec.Command("tasklist.exe", "/FI", fmt.Sprintf("PID eq %d", pid), "/NH", "/FO", "CSV").Output()
	if err != nil {
		return false, fmt.Errorf("tasklist: %w", err)
	}
	return strings.Contains(string(out), fmt.Sprintf(`"%d"`, pid)), nil
}

func (w *ptsWorld) closingLeavesNoChildInTheJob() error {
	term := w.capture.terminal()
	if k := term.Process().Owner().Kind; k != subprocess.JobObject {
		return fmt.Errorf("the session's tree owner is %q, want %q", k, subprocess.JobObject)
	}
	// A grandchild (cmd, and its ping) started by the shell joins the job.
	in := `$p = Start-Process -PassThru -NoNewWindow -FilePath cmd.exe -ArgumentList '/d','/c','ping -n 300 127.0.0.1 >NUL'; 'gc=' + $p.Id` + "\r"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r, err := w.terms.Send(ctx, w.owner, w.id, terminal.SendRequest{Input: []byte(in), Idle: 10 * time.Second})
	if err != nil {
		return fmt.Errorf("Send the grandchild: %w", err)
	}
	m := regexp.MustCompile(`(?m)^gc=(\d+)\s*$`).FindStringSubmatch(r.Text)
	if m == nil {
		return fmt.Errorf("the shell reported no grandchild pid: %q", r.Text)
	}
	gc, _ := strconv.Atoi(m[1])
	pids := []int{term.Pid(), gc}
	for _, pid := range pids {
		if alive, err := ptsAlive(pid); err != nil || !alive {
			return fmt.Errorf("pid %d is not running before the close (%v)", pid, err)
		}
	}
	if err := w.terms.Close(ctx, w.owner, w.id); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if got := w.terms.List(w.owner); len(got) != 0 {
		return fmt.Errorf("the closed session is still listed: %+v", got)
	}
	gctx, gcancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer gcancel()
	if err := term.Process().TreeGone(gctx); err != nil {
		return fmt.Errorf("the job object still holds processes after the close: %w", err)
	}
	for _, pid := range pids {
		var alive bool
		tick := time.NewTicker(100 * time.Millisecond)
		for deadline := time.Now().Add(10 * time.Second); ; <-tick.C {
			if alive, err = ptsAlive(pid); err != nil || !alive || time.Now().After(deadline) {
				break
			}
		}
		tick.Stop()
		if err != nil {
			return err
		}
		if alive {
			return fmt.Errorf("pid %d of the session's tree survived the close", pid)
		}
	}
	return nil
}

// --- the wsl.sh lane ------------------------------------------------------------

func ptsWSL(d time.Duration, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wsl.exe", append([]string{"-e"}, argv...)...).Output()
	return string(out), err
}

func (w *ptsWorld) theWSLLane() error {
	switch runtime.GOOS {
	case "linux":
		if _, err := subprocess.Lookup("bash", subprocess.Env(os.Environ())); err != nil {
			return fmt.Errorf("the wsl.sh lane has no bash on PATH: %w", err)
		}
		return nil
	case "windows":
		out, err := ptsWSL(60*time.Second, "uname", "-s")
		if err != nil || strings.TrimSpace(out) != "Linux" {
			return fmt.Errorf("the wsl.sh lane is unreachable: WSL has no running Linux distribution (uname -s = %q): %v", out, err)
		}
		if out, err := ptsWSL(30*time.Second, "sh", "-c", "command -v bash"); err != nil || !strings.HasPrefix(strings.TrimSpace(out), "/") {
			return fmt.Errorf("the wsl.sh lane has no bash on PATH (%q): %v", out, err)
		}
		w.remote = true
		return nil
	}
	return fmt.Errorf("this host is %s: the wsl.sh lane is reachable only natively or through WSL on Windows", runtime.GOOS)
}

// ptsBuild is this suite cross-compiled for the wsl.sh lane, once per run.
var ptsBuild struct {
	once     sync.Once
	dir, bin string
	err      error
}

func ptsLinuxBinary() (string, error) {
	ptsBuild.once.Do(func() {
		pkg, err := os.Getwd()
		if err != nil {
			ptsBuild.err = err
			return
		}
		if ptsBuild.dir, err = os.MkdirTemp("", "pts-wsl-"); err != nil {
			ptsBuild.err = err
			return
		}
		bin := filepath.Join(ptsBuild.dir, "pts-e2e.linux.test")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		build := exec.CommandContext(ctx, "go", "test", "-c", "-tags", "e2e", "-o", bin, ".")
		build.Dir = pkg
		build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			ptsBuild.err = fmt.Errorf("cross-compile the suite for the wsl.sh lane: %v\n%s", err, out)
			return
		}
		out, err := ptsWSL(30*time.Second, "wslpath", "-a", bin)
		if err != nil {
			ptsBuild.err = fmt.Errorf("translate %s into the wsl.sh lane: %w", bin, err)
			return
		}
		ptsBuild.bin = strings.TrimSpace(out)
	})
	return ptsBuild.bin, ptsBuild.err
}

// runChild runs the row tagged tag on the wsl.sh lane and takes its record.
func (w *ptsWorld) runChild(tag string) error {
	if w.ran {
		return nil
	}
	w.ran = true
	bin, err := ptsLinuxBinary()
	if err != nil {
		return err
	}
	pkg, err := os.Getwd()
	if err != nil {
		return err
	}
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	report := filepath.Join(dir, "report.json")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, "wsl.exe", "--cd", pkg, "-e", bin,
		"-test.run", "^"+ptsTestName+"$", "-test.count=1", "-test.v", "-test.timeout=5m")
	wslenv := ptsChildEnv + "/u:" + ptsReportEnv + "/up"
	if prev := os.Getenv("WSLENV"); prev != "" {
		wslenv = prev + ":" + wslenv
	}
	child.Env = append(os.Environ(), ptsChildEnv+"="+tag, ptsReportEnv+"="+report, "WSLENV="+wslenv)
	out, err := child.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the row failed on the wsl.sh lane: %v\n%s", err, out)
	}
	b, err := os.ReadFile(report)
	if err != nil {
		return fmt.Errorf("the wsl.sh lane recorded nothing: %v\n%s", err, out)
	}
	if err := json.Unmarshal(b, &w.obs); err != nil {
		return fmt.Errorf("the wsl.sh lane's record: %w", err)
	}
	if w.obs.GOOS != "linux" || !strings.HasPrefix(w.obs.Shell, "/") {
		return fmt.Errorf("the wsl.sh lane ran on GOOS %q with shell %q, want a Linux bash", w.obs.GOOS, w.obs.Shell)
	}
	fmt.Printf("    [wsl.sh lane via WSL: GOOS=%s bash=%s]\n", w.obs.GOOS, w.obs.Shell)
	return nil
}

// writeReport records the row for a parent on another lane.
func (w *ptsWorld) writeReport() error {
	path := os.Getenv(ptsReportEnv)
	if path == "" {
		return nil
	}
	b, err := json.Marshal(w.obs)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func ptsBash() (string, subprocess.Env, error) {
	env := subprocess.Env(os.Environ())
	path, err := subprocess.Lookup("bash", env)
	return path, env, err
}

// drain reads a viewer until it has the chunk seq.
func ptsDrain(a *terminal.Attachment, seq uint64) ([]ptsFrame, error) {
	var out []ptsFrame
	timeout := time.After(15 * time.Second)
	for len(out) == 0 || out[len(out)-1].Seq < seq {
		select {
		case ev, ok := <-a.C:
			if !ok {
				return out, fmt.Errorf("the reader was dropped (dropped=%v) before chunk %d", a.Dropped(), seq)
			}
			if ev.Exit {
				return out, fmt.Errorf("the session exited before chunk %d", seq)
			}
			out = append(out, ptsFrame{Seq: ev.Seq, Bytes: ev.Bytes})
			a.Ack(len(ev.Bytes))
		case <-timeout:
			return out, fmt.Errorf("the reader never received chunk %d", seq)
		}
	}
	return out, nil
}

func (w *ptsWorld) bashPrintsInAPty(program, variable string) error {
	if program != "bash --noprofile" {
		return fmt.Errorf("the feature names %q; this step runs bash --noprofile", program)
	}
	if w.remote {
		return w.runChild("@wsl-pty")
	}
	path, env, err := ptsBash()
	if err != nil {
		return fmt.Errorf("the wsl.sh lane requires bash: %w", err)
	}
	b, err := shellpty.New(shellpty.Config{Dialect: shellpty.Bash, Path: path, Env: env, Launch: ptsLaunch})
	if err != nil {
		return err
	}
	argv, err := b.Argv()
	if err != nil {
		return err
	}
	if !slices.Contains(argv, "--noprofile") {
		return fmt.Errorf("the bash session's argv %q has no --noprofile", argv)
	}
	w.obs.GOOS, w.obs.Shell, w.obs.Argv = runtime.GOOS, path, argv
	w.terms = terminal.New(map[string]terminal.Backend{"shell": b}, terminal.Options{SendTimeout: 60 * time.Second})
	w.owner = "pts-wsl"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	info, err := w.terms.Open(ctx, "shell", terminal.StartRequest{Owner: w.owner, Size: proc.Size{Cols: 100, Rows: 30}})
	if err != nil {
		return fmt.Errorf("Open: %w", err)
	}
	w.id = info.ID
	first, err := w.terms.Attach(w.owner, w.id, 0)
	if err != nil {
		return fmt.Errorf("Attach (first reader): %w", err)
	}
	defer first.Close()
	second, err := w.terms.Attach(w.owner, w.id, 0)
	if err != nil {
		return fmt.Errorf("Attach (second reader): %w", err)
	}
	defer second.Close()
	w.obs.SnapA, w.obs.SnapB = first.Snapshot.Seq, second.Snapshot.Seq
	r, err := w.terms.Send(ctx, w.owner, w.id, terminal.SendRequest{Input: []byte(`printf '%s\n' "` + variable + `"` + "\r"), Idle: 10 * time.Second})
	if err != nil {
		return fmt.Errorf("Send: %w", err)
	}
	if r.Ready != terminal.Prompt {
		return fmt.Errorf("Send ended %s with %q; want the prompt", r.Ready, r.Text)
	}
	if w.obs.FramesA, err = ptsDrain(first, r.Seq); err != nil {
		return fmt.Errorf("first reader: %w", err)
	}
	if w.obs.FramesB, err = ptsDrain(second, r.Seq); err != nil {
		return fmt.Errorf("second reader: %w", err)
	}
	if w.obs.Screen, err = w.screenText(); err != nil {
		return err
	}
	return w.writeReport()
}

func (w *ptsWorld) screenShowsTerminalType() error {
	if w.obs.GOOS != "linux" {
		return fmt.Errorf("the pty ran on %s, not the wsl.sh lane", w.obs.GOOS)
	}
	if !ptsHasLine(w.obs.Screen, shellpty.TermType) {
		return fmt.Errorf("the screen has no line %q:\n%s", shellpty.TermType, w.obs.Screen)
	}
	return nil
}

func (w *ptsWorld) secondReaderGetsTheSameFrames() error {
	from := max(w.obs.SnapA, w.obs.SnapB)
	after := func(fs []ptsFrame) []ptsFrame {
		var out []ptsFrame
		for _, f := range fs {
			if f.Seq > from {
				out = append(out, f)
			}
		}
		return out
	}
	a, b := after(w.obs.FramesA), after(w.obs.FramesB)
	if len(b) == 0 {
		return errors.New("the second reader received no frames")
	}
	if len(a) != len(b) {
		return fmt.Errorf("the readers received %d and %d frames", len(a), len(b))
	}
	var all []byte
	for i := range a {
		if a[i].Seq != b[i].Seq || !bytes.Equal(a[i].Bytes, b[i].Bytes) {
			return fmt.Errorf("frame %d differs: first reader seq %d %q, second reader seq %d %q", i, a[i].Seq, a[i].Bytes, b[i].Seq, b[i].Bytes)
		}
		if i > 0 && b[i].Seq != b[i-1].Seq+1 {
			return fmt.Errorf("the second reader skipped from chunk %d to %d", b[i-1].Seq, b[i].Seq)
		}
		all = append(all, b[i].Bytes...)
	}
	if !bytes.Contains(all, []byte(shellpty.TermType)) {
		return fmt.Errorf("the second reader's frames do not carry %q: %q", shellpty.TermType, all)
	}
	return nil
}

// --- the screen serializer --------------------------------------------------------

// ptsReadable spells a snapshot one line per row break with ESC and CR visible,
// the form restore.golden is committed in.
func ptsReadable(b []byte) string {
	return strings.NewReplacer("\x1b", `\e`, "\r\n", "\\r\\n\n").Replace(string(b)) + "\n"
}

func (w *ptsWorld) aRecordedByteStream() error {
	w.stream = []byte(ptsRestoreStream)
	for _, part := range []string{"\x1b[31m", "\x1b[38;2;", "\x1b[2;3H", "\x1b[?1049h"} {
		if !bytes.Contains(w.stream, []byte(part)) {
			return fmt.Errorf("the stream lacks %q", part)
		}
	}
	return nil
}

func (w *ptsWorld) fedToTheScreenAndSerialized() error {
	s := screen.New(ptsScreenOpts)
	defer s.Close()
	if _, err := s.Write(w.stream); err != nil {
		return fmt.Errorf("Write: %w", err)
	}
	if !s.Alternate() {
		return errors.New("the screen is not on the alternate screen after the stream")
	}
	w.snap = s.Snapshot()
	return s.Err()
}

func (w *ptsWorld) outputEqualsGolden(rel string) error {
	b, err := os.ReadFile(filepath.Join(ptsGoldenDir, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed golden: %w", err)
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	if got := ptsReadable(w.snap); got != want {
		return fmt.Errorf("the serialized screen differs from %s:\n got:\n%s\nwant:\n%s", rel, got, want)
	}
	return nil
}

func (w *ptsWorld) restoresTheSameView() error {
	r := screen.New(ptsScreenOpts)
	defer r.Close()
	if _, err := r.Write(w.snap); err != nil {
		return fmt.Errorf("Write the snapshot: %w", err)
	}
	if got := r.Snapshot(); !bytes.Equal(got, w.snap) {
		return fmt.Errorf("the restored screen serializes differently:\n%s\nwant:\n%s", ptsReadable(got), ptsReadable(w.snap))
	}
	if !r.Alternate() {
		return errors.New("the restored screen is not showing the alternate screen")
	}
	return nil
}

// --- the persistent shell ------------------------------------------------------------

func (w *ptsWorld) aPersistentSession(dialect string) error {
	if dialect != "bash" {
		return fmt.Errorf("the wsl.sh lane's persistent shell is bash, not %q", dialect)
	}
	if w.remote {
		return nil
	}
	path, _, err := ptsBash()
	if err != nil {
		return fmt.Errorf("the wsl.sh lane requires bash: %w", err)
	}
	w.obs.GOOS, w.obs.Shell = runtime.GOOS, path
	tmp, err := w.tempDir()
	if err != nil {
		return err
	}
	root := filepath.Join(tmp, "work")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if w.sb, err = sblocal.New(context.Background(), sblocal.Config{}, nil); err != nil {
		return fmt.Errorf("the sandbox seam: %w", err)
	}
	w.terms = terminal.New(nil, terminal.Options{})
	wd := ptsDirs{root}
	w.p, err = shelltools.NewPersistent(shelltools.PersistentDeps{
		Terminals: w.terms,
		Resolver:  &sandboxtest.Resolver{Default: sandbox.DangerFullAccess, Workdir: wd},
		Sandbox:   w.sb,
		Workdir:   wd,
		Env:       subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}).With(ptsStageEnv, "1"),
	}, shelltools.PersistentConfig{Backend: dialect, Path: path, Grace: 5 * time.Second, RunDir: filepath.Join(tmp, "run")})
	if err != nil {
		return fmt.Errorf("NewPersistent: %w", err)
	}
	w.call = htools.Run{CallID: "pts-call", Agent: agent.Ref{Session: "s-pts-persistent", Incarnation: 1}}
	w.owner = terminal.Owner(w.call.Agent.String())
	w.base = time.Now()
	return nil
}

func (w *ptsWorld) runCall(command string) ptsCall {
	c := ptsCall{Command: command, ArrivedNs: time.Since(w.base).Nanoseconds()}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := w.p.Run(ctx, shelltools.PersistentIn{Command: command}, w.call)
	c.ReturnedNs = time.Since(w.base).Nanoseconds()
	if err != nil {
		c.Err = err.Error()
		return c
	}
	c.Outcome, c.ShellState, c.ExitCode, c.Cwd, c.Output, c.DurationMs = res.Outcome, res.ShellState, res.ExitCode, res.Cwd, res.Output, res.DurationMs
	return c
}

func ptsCallOK(c ptsCall, state string) error {
	if c.Err != "" {
		return fmt.Errorf("%q failed: %s", c.Command, c.Err)
	}
	if c.Outcome != shelltools.OutcomeExited || c.ExitCode != 0 || c.ShellState != state {
		return fmt.Errorf("%q = outcome %s exit %d shell %s, want exited 0 in a %s shell", c.Command, c.Outcome, c.ExitCode, c.ShellState, state)
	}
	return nil
}

func (w *ptsWorld) callOneRuns(command string) error {
	if w.remote {
		if err := w.runChild("@wsl-persistent"); err != nil {
			return err
		}
	} else {
		w.obs.Calls = append(w.obs.Calls, w.runCall(command))
	}
	if len(w.obs.Calls) < 1 || w.obs.Calls[0].Command != command {
		return fmt.Errorf("call 1 was not %q: %+v", command, w.obs.Calls)
	}
	c := w.obs.Calls[0]
	if err := ptsCallOK(c, shelltools.ShellStarted); err != nil {
		return err
	}
	if c.Cwd != "/tmp" {
		return fmt.Errorf("call 1 left the shell in %q, want /tmp", c.Cwd)
	}
	return nil
}

func ptsStarts(text string) int { return strings.Count(text, shellpty.StartTag) }

func (w *ptsWorld) callTwoRunsWithAThirdQueued(second, third string) error {
	if !w.remote {
		if err := w.runQueued(second, third); err != nil {
			return err
		}
		if err := w.writeReport(); err != nil {
			return err
		}
	}
	if len(w.obs.Calls) != 3 || w.obs.Calls[1].Command != second || w.obs.Calls[2].Command != third {
		return fmt.Errorf("the calls were not 1, %q and %q: %+v", second, third, w.obs.Calls)
	}
	return nil
}

// runQueued starts call 2, waits until the shell is running it, then sends the
// third call, which must queue behind it.
func (w *ptsWorld) runQueued(second, third string) error {
	ts := w.terms.List(w.owner)
	if len(ts) != 1 {
		return fmt.Errorf("the owner has %d shells after call 1, want 1", len(ts))
	}
	w.id = ts[0].ID
	text, err := w.screenText()
	if err != nil {
		return err
	}
	before := ptsStarts(text)
	results := make([]ptsCall, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); results[0] = w.runCall(second) }()
	running := false
	tick := time.NewTicker(10 * time.Millisecond)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); <-tick.C {
		if text, err = w.screenText(); err == nil && ptsStarts(text) > before {
			running = true
			break
		}
	}
	tick.Stop()
	if running {
		wg.Add(1)
		go func() { defer wg.Done(); results[1] = w.runCall(third) }()
	}
	wg.Wait()
	if !running {
		return fmt.Errorf("call 2 never started in the shell; screen:\n%s", text)
	}
	w.obs.Calls = append(w.obs.Calls, results...)
	if text, err = w.screenText(); err != nil {
		return err
	}
	for _, m := range ptsTag.FindAllStringSubmatch(text, -1) {
		w.obs.Tags = append(w.obs.Tags, m[1]+" "+m[2])
	}
	w.obs.Terminals = len(w.terms.List(w.owner))
	return nil
}

func (w *ptsWorld) callTwoPrints(dir, value string) error {
	c := w.obs.Calls[1]
	if err := ptsCallOK(c, shelltools.ShellKept); err != nil {
		return err
	}
	if got := strings.Split(c.Output, "\n"); !slices.Equal(got, []string{dir, value}) {
		return fmt.Errorf("call 2 printed %q, want %q then %q", c.Output, dir, value)
	}
	if c.Cwd != dir {
		return fmt.Errorf("call 2 reports cwd %q, want %q", c.Cwd, dir)
	}
	return nil
}

func (w *ptsWorld) thirdWaitsForTheSecond() error {
	second, third := w.obs.Calls[1], w.obs.Calls[2]
	if err := ptsCallOK(third, shelltools.ShellKept); err != nil {
		return err
	}
	if third.Output != "third" {
		return fmt.Errorf("the third call printed %q, want third", third.Output)
	}
	if third.ArrivedNs >= second.ReturnedNs {
		return fmt.Errorf("the third call arrived at %dns, after call 2 returned at %dns: nothing was queued", third.ArrivedNs, second.ReturnedNs)
	}
	if third.ReturnedNs < second.ReturnedNs {
		return fmt.Errorf("the third call returned at %dns, before call 2 at %dns", third.ReturnedNs, second.ReturnedNs)
	}
	waited := time.Duration(second.ReturnedNs - third.ArrivedNs)
	if d := time.Duration(third.DurationMs) * time.Millisecond; d+50*time.Millisecond < waited {
		return fmt.Errorf("the third call took %v from arrival, less than the %v it had to wait for call 2", d, waited)
	}
	// In the shell, call 2 ended before the third call started.
	n := len(w.obs.Tags)
	if n < 4 {
		return fmt.Errorf("the screen shows %d bracket lines, want at least 4: %q", n, w.obs.Tags)
	}
	last := w.obs.Tags[n-4:]
	a, b := strings.TrimPrefix(last[0], "START "), strings.TrimPrefix(last[2], "START ")
	if want := []string{"START " + a, "END " + a, "START " + b, "END " + b}; a == b || !slices.Equal(last, want) {
		return fmt.Errorf("the shell interleaved the calls: %q", last)
	}
	if w.obs.Terminals != 1 {
		return fmt.Errorf("the owner has %d shells, want the one kept shell", w.obs.Terminals)
	}
	return nil
}

// --- registration -------------------------------------------------------------------

func InitializeScenario_jobs_terminals_and_execution_worlds_pseudo_terminals_screens_and_persistent_shells(ctx *godog.ScenarioContext) {
	w := &ptsWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = ptsWorld{base: time.Now()}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.cleanup()
		return c, nil
	})

	ctx.Step(`^the win\.ps1 lane, non-elevated, with "([^"]*)" and a ConPTY probe passing preflight$`, w.theWinLane)
	ctx.Step(`^a terminal session runs "([^"]*)" and echoes "([^"]*)"$`, w.conptySessionEchoes)
	ctx.Step(`^the screen text contains "([^"]*)"$`, w.screenTextContains)
	ctx.Step(`^a resize to (\d+) columns by (\d+) rows is reported to the child$`, w.resizeReportedToChild)
	ctx.Step(`^closing the session leaves no child in the job object$`, w.closingLeavesNoChildInTheJob)

	ctx.Step(`^the wsl\.sh lane$`, w.theWSLLane)
	ctx.Step(`^"([^"]*)" runs in a pty and prints "([^"]*)"$`, w.bashPrintsInAPty)
	ctx.Step(`^the screen shows the configured terminal type$`, w.screenShowsTerminalType)
	ctx.Step(`^Attach from a second reader receives the same frames$`, w.secondReaderGetsTheSameFrames)

	ctx.Step(`^a recorded byte stream with colour, cursor moves and an alternate screen$`, w.aRecordedByteStream)
	ctx.Step(`^it is fed to the screen and serialized$`, w.fedToTheScreenAndSerialized)
	ctx.Step(`^the output equals "([^"]*)"$`, w.outputEqualsGolden)
	ctx.Step(`^the serialized output restores the same view on a fresh screen$`, w.restoresTheSameView)

	ctx.Step(`^a persistent "([^"]*)" session$`, w.aPersistentSession)
	ctx.Step(`^call 1 runs "([^"]*)"$`, w.callOneRuns)
	ctx.Step(`^call 2 runs "([^"]*)" while a third call "([^"]*)" is queued behind it$`, w.callTwoRunsWithAThirdQueued)
	ctx.Step(`^call 2 prints "([^"]*)" and "([^"]*)"$`, w.callTwoPrints)
	ctx.Step(`^the third queued call waits for the second$`, w.thirdWaitsForTheSecond)
}

// ptsTags selects the rows this run covers: a child runs its one row; else
// PTS_LANES ("windows,linux"); else every lane this host reaches. Windows
// reaches both (Linux through WSL); Linux reaches its own, the ConPTY row
// running in the Windows job of the CI matrix.
func ptsTags() (string, error) {
	if t := os.Getenv(ptsChildEnv); t != "" {
		return t, nil
	}
	lanes := []string{"windows", "linux"}
	if v := os.Getenv(ptsLanesEnv); v != "" {
		lanes = nil
		for _, l := range strings.Split(v, ",") {
			l = strings.TrimSpace(l)
			if l != "linux" && l != "windows" {
				return "", fmt.Errorf("%s: unknown lane %q", ptsLanesEnv, l)
			}
			lanes = append(lanes, l)
		}
	} else if runtime.GOOS == "linux" {
		lanes = []string{"linux"}
	}
	var not []string
	for _, l := range []string{"windows", "linux"} {
		if !slices.Contains(lanes, l) {
			not = append(not, "~@lane-"+l)
		}
	}
	return strings.Join(not, " && "), nil
}

func TestE2E_jobs_terminals_and_execution_worlds_pseudo_terminals_screens_and_persistent_shells(t *testing.T) {
	tags, err := ptsTags()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pseudo-terminal rows (tags %q)", tags)
	t.Cleanup(func() {
		if ptsBuild.dir != "" {
			_ = os.RemoveAll(ptsBuild.dir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_jobs_terminals_and_execution_worlds_pseudo_terminals_screens_and_persistent_shells,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"jobs_terminals_and_execution_worlds_pseudo_terminals_screens_and_persistent_shells.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the pseudo-terminal scenarios failed")
	}
}
