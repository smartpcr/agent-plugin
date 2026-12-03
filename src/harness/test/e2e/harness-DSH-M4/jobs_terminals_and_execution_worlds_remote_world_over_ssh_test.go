//go:build e2e

// Stage remote-world-over-ssh (harness:DSH-M4, impl.md DH-S-28): the ssh world's
// yamux transport, its typed connection loss, the guarded 28.3 batch on a
// scratch account and the install receipt in the home's dsh.db.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

// rwsPrintEnv makes this test binary, run as a remote program, print
// rwsPrintLines numbered lines and exit (the DH-E-STORAGE-4 leg's 2 MB of remote
// stdout). It has no DSH_ prefix because the environment builder strips DSH_*.
const rwsPrintEnv = "RWSE2E_PRINT"

// rwsPrintLines is how many 13-byte lines ("line 0000001\n") the remote program
// prints: 2,080,000 bytes.
const rwsPrintLines = 160_000

func init() {
	if os.Getenv(rwsPrintEnv) != "1" {
		return
	}
	w := bufio.NewWriterSize(os.Stdout, 1<<16)
	for i := 1; i <= rwsPrintLines; i++ {
		fmt.Fprintf(w, "line %07d\n", i)
	}
	_ = w.Flush()
	os.Exit(0)
}

// The suite's builds, made once by the test entry on its own goroutine.
var (
	rwsFake    string // the fake ssh, alone in its directory
	rwsFakeDir string
	rwsDsh     string // the release dsh built from ./cmd/dsh
	rwsTestBin string // this test binary (the remote program of the storage leg)
)

// rwsBatchIDs are the scenarios of guarded batch 28.3.
var rwsBatchIDs = []string{"DH-E-SANDBOX-6", "DH-E-FS-5", "DH-E-STORAGE-4"}

// rwsBatchTests are the scenario tests of rwsBatchIDs in internal/testkit/scenarios.
var rwsBatchTests = map[string]string{
	"TestRemoteWorldRefusesAnUntrustedHostOrHelper": "DH-E-SANDBOX-6",
	"TestRemoteFileToolsMatchTheLocalWorld":         "DH-E-FS-5",
	"TestRemoteSpillIsReadThroughTheTool":           "DH-E-STORAGE-4",
}

type rwsRun struct {
	code           int
	stdout, stderr string
}

type rwsState struct {
	ctx     context.Context
	cancel  context.CancelFunc
	tmp     string
	oldPath string
	pathSet bool

	ws    string
	rec   string
	files map[string][]byte
	opts  fakessh.Options
	conns []*ssh.Connection
	conn  *ssh.Connection

	readGot  []byte
	readErr  error
	runOut   string
	runRes   ssh.RunResult
	runErr   error
	termErr  error
	closeErr error

	firstInstance string
	secondGot     []byte
	secondErr     error

	// The scratch account: alias in the provided mode, acct in the ephemeral one.
	alias         string
	acct          string
	refuse        string
	bystander     string
	bystanderBody []byte
	listing       string
	before        []string
	after         []string
	allowed       []string
	verdicts      map[string]string
	preflightErr  error

	home       string
	remoteRoot string
	helperBody []byte
	digest     string
	installRes rwsRun
	receipts   []install.Receipt
}

func (s *rwsState) mkdir(name string) (string, error) {
	d := filepath.Join(s.tmp, name)
	return d, os.MkdirAll(d, 0o700)
}

func (s *rwsState) count(rec, event string) int {
	b, _ := os.ReadFile(rec)
	n := 0
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), event+" ") {
			n++
		}
	}
	return n
}

func (s *rwsState) open(cfg ssh.Config) (*ssh.Connection, error) {
	c, err := ssh.Open(cfg, nil)
	if err != nil {
		return nil, err
	}
	s.conns = append(s.conns, c)
	return c, nil
}

// --- Scenarios 1 and 2: the transport over the fake ssh on PATH ---

func (s *rwsState) fakeOnPath() error {
	s.oldPath, s.pathSet = os.Getenv("PATH"), true
	if err := os.Setenv("PATH", rwsFakeDir+string(os.PathListSeparator)+s.oldPath); err != nil {
		return err
	}
	got, err := exec.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("ssh is not on PATH: %w", err)
	}
	if !strings.EqualFold(filepath.Clean(got), filepath.Clean(rwsFake)) {
		return fmt.Errorf("ssh on PATH is %s, want the fake %s", got, rwsFake)
	}
	return nil
}

func (s *rwsState) workspaceFile(n int, name string) error {
	if s.ws == "" {
		ws, err := s.mkdir("ws")
		if err != nil {
			return err
		}
		s.ws = ws
	}
	b := make([]byte, n)
	_, _ = rand.Read(b)
	s.files[name] = b
	return os.WriteFile(filepath.Join(s.ws, name), b, 0o600)
}

// connection opens the world with Program empty, so "ssh" is looked up on PATH.
func (s *rwsState) connection() (*ssh.Connection, error) {
	if s.conn != nil {
		return s.conn, nil
	}
	s.rec = filepath.Join(s.tmp, "record")
	o := s.opts
	o.Record = s.rec
	c, err := s.open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: s.ws, Env: o.Env(), Lease: 5 * time.Second})
	if err != nil {
		return nil, err
	}
	s.conn = c
	return c, nil
}

func (s *rwsState) threeStreams(name string) error {
	c, err := s.connection()
	if err != nil {
		return err
	}
	if err := c.Connect(s.ctx); err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		var got bytes.Buffer
		_, s.readErr = c.ReadFile(s.ctx, name, &got)
		s.readGot = got.Bytes()
	}()
	go func() {
		defer wg.Done()
		var out bytes.Buffer
		s.runRes, s.runErr = c.Run(s.ctx, ssh.RunParams{Argv: []string{rwsFake, "fake-echo"}, Unbounded: true, Stdin: []byte("ok\nexit\n")}, &out)
		s.runOut = out.String()
	}()
	go func() {
		defer wg.Done()
		s.termErr = rwsTerminal(s.ctx, c)
	}()
	wg.Wait()
	return nil
}

// rwsTerminal types a line into the remote echo program over a terminal stream
// and waits for the program's exit.
func rwsTerminal(ctx context.Context, c *ssh.Connection) error {
	term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: []string{rwsFake, "fake-echo"}, Unbounded: true, Cols: 80, Rows: 24})
	if err != nil {
		return err
	}
	defer term.Close()
	if err := term.Resize(ctx, 100, 30); err != nil {
		return err
	}
	if _, err := term.Write([]byte("hello\r")); err != nil {
		return err
	}
	var seen bytes.Buffer
	buf := make([]byte, 4096)
	for !strings.Contains(seen.String(), "echo: hello") {
		n, err := term.Read(buf)
		seen.Write(buf[:n])
		if err != nil {
			return fmt.Errorf("terminal output so far %q: %w", seen.String(), err)
		}
	}
	if _, err := term.Write([]byte("exit\r")); err != nil {
		return err
	}
	go func() {
		for {
			if _, err := term.Read(buf); err != nil {
				return
			}
		}
	}()
	code, err := term.Wait(ctx)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the terminal program exited %d", code)
	}
	return nil
}

func (s *rwsState) readReturned(name string) error {
	if s.readErr != nil {
		return fmt.Errorf("read of %s: %w", name, s.readErr)
	}
	if !bytes.Equal(s.readGot, s.files[name]) {
		return fmt.Errorf("read %d bytes of %s, want the %d written", len(s.readGot), name, len(s.files[name]))
	}
	return nil
}

func (s *rwsState) runPrinted(a, b string) error {
	if s.runErr != nil {
		return fmt.Errorf("run: %w", s.runErr)
	}
	if want := a + "\r\n" + b + "\r\n"; s.runRes.ExitCode != 0 || s.runOut != want {
		return fmt.Errorf("run exited %d printing %q, want 0 and %q", s.runRes.ExitCode, s.runOut, want)
	}
	return nil
}

func (s *rwsState) terminalEchoed(string) error {
	if s.termErr != nil {
		return fmt.Errorf("terminal: %w", s.termErr)
	}
	return nil
}

func (s *rwsState) helpersStarted(n int) error {
	if got := s.count(s.rec, "start"); got != n {
		return fmt.Errorf("the fake ssh started %d helpers, want %d", got, n)
	}
	return nil
}

func (s *rwsState) closeConnection() error {
	s.closeErr = s.conn.Close(s.ctx)
	return s.closeErr
}

func (s *rwsState) helperExited() error {
	if st, e := s.count(s.rec, "start"), s.count(s.rec, "exit"); st != 1 || e != 1 {
		return fmt.Errorf("the fake ssh recorded %d starts and %d exits, want 1 and 1", st, e)
	}
	if s.conn.State() != ssh.StateClosed {
		return fmt.Errorf("connection state %s, want %s", s.conn.State(), ssh.StateClosed)
	}
	return nil
}

func (s *rwsState) readAfterClose(name, reason string) error {
	_, err := s.conn.ReadFile(s.ctx, name, &bytes.Buffer{})
	if !herr.Has(err, herr.Reason(reason)) {
		return fmt.Errorf("read after close: %v, want %s", err, reason)
	}
	return nil
}

func (s *rwsState) cutAfter(n int) error {
	s.opts.ExitAfter = int64(n)
	return nil
}

func (s *rwsState) firstHelper() error {
	c, err := s.connection()
	if err != nil {
		return err
	}
	if err := c.Connect(s.ctx); err != nil {
		return err
	}
	h, ok := c.Hello()
	if !ok || h.Instance == "" {
		return fmt.Errorf("no hello after connect: %+v", h)
	}
	s.firstInstance = h.Instance
	return nil
}

func (s *rwsState) readInFlight(name string) error {
	_, s.readErr = s.conn.ReadFile(s.ctx, name, &bytes.Buffer{})
	return nil
}

func (s *rwsState) inFlightFails(want, not string) error {
	if !herr.Has(s.readErr, herr.Reason(want)) || herr.Has(s.readErr, herr.Reason(not)) {
		return fmt.Errorf("read across the cut: %v, want %s and not %s", s.readErr, want, not)
	}
	return nil
}

func (s *rwsState) nextRead(name string) error {
	var got bytes.Buffer
	_, s.secondErr = s.conn.ReadFile(s.ctx, name, &got)
	s.secondGot = got.Bytes()
	return nil
}

func (s *rwsState) nextReturned(name string) error {
	if s.secondErr != nil {
		return fmt.Errorf("read after reconnect: %w", s.secondErr)
	}
	if !bytes.Equal(s.secondGot, s.files[name]) {
		return fmt.Errorf("the reconnected read returned other bytes than %s", name)
	}
	return nil
}

func (s *rwsState) dialsAndRecords(dials, starts, cuts int) error {
	if d, st, ct := s.conn.Dials(), s.count(s.rec, "start"), s.count(s.rec, "cut"); d != dials || st != starts || ct != cuts {
		return fmt.Errorf("dials %d, starts %d, cuts %d; want %d, %d, %d", d, st, ct, dials, starts, cuts)
	}
	return nil
}

func (s *rwsState) freshInstance() error {
	h, ok := s.conn.Hello()
	if !ok || h.Instance == "" || h.Instance == s.firstInstance {
		return fmt.Errorf("the reconnected helper is %q, want a fresh instance (the first was %s)", h.Instance, s.firstInstance)
	}
	return nil
}

// --- Scenario 3: the guarded 28.3 batch ---

const rwsHelperPath = "/.dsh/bin/dsh"

func (s *rwsState) scratchAccount() error {
	if alias := os.Getenv("DSH_SSH_HOST_ALIAS"); alias != "" {
		// Provided instance: everything already in the account's home is the
		// bystander, compared by its listing before and after.
		s.alias = alias
		s.allowed = []string{"./.dsh-scenario-"}
		return nil
	}
	acct, err := s.mkdir("scratch-account")
	if err != nil {
		return err
	}
	s.acct = acct
	s.bystander = filepath.Join(acct, ".profile")
	s.bystanderBody = []byte("export PS1='scratch$ '\n")
	// The helper and its receipts, and the run's workspace and locks.
	s.allowed = []string{"./.dsh", "./dsh-run"}
	return os.WriteFile(s.bystander, s.bystanderBody, 0o600)
}

// refusingAccount is always the ephemeral account, its fake ssh failing as an
// unreachable host does.
func (s *rwsState) refusingAccount() error {
	acct, err := s.mkdir("scratch-account")
	if err != nil {
		return err
	}
	s.acct = acct
	s.refuse = "ssh: connect to host scratch port 22: Connection refused"
	return nil
}

// fakeEnv are the FAKE_SSH_* switches standing for the ephemeral account.
func (s *rwsState) fakeEnv(o fakessh.Options) []string {
	o.Root = s.acct
	o.Receipts = filepath.Join(s.acct, ".dsh", "bin", "receipts")
	o.Refuse = s.refuse
	return o.Env()
}

// rwsGateSource is tools/harness-gate/guarded/batch.go.
func rwsGateSource() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(mod, "..", "..", "tools", "harness-gate", "guarded", "batch.go"))
	return string(b), err
}

var rwsListingDecl = regexp.MustCompile("const ScratchListing = `([^`]+)`")

func (s *rwsState) venueDeclares(step, a, b, c, input string) error {
	src, err := rwsGateSource()
	if err != nil {
		return err
	}
	i := strings.Index(src, `"`+step+`": {`)
	if i < 0 {
		return fmt.Errorf("guarded.Batches declares no batch %s", step)
	}
	block := src[i:]
	if j := strings.Index(block, "\n\t},"); j > 0 {
		block = block[:j]
	}
	ids := fmt.Sprintf("IDs:          []string{%q, %q, %q}", a, b, c)
	if !strings.Contains(block, ids) || !strings.Contains(block, fmt.Sprintf("SSHHostInput: %q", input)) || !strings.Contains(block, "[]Lane{WSL}") {
		return fmt.Errorf("batch %s does not declare %s and SSHHostInput %s on the WSL lane:\n%s", step, ids, input, block)
	}
	m := rwsListingDecl.FindStringSubmatch(src)
	if m == nil {
		return errors.New("guarded.ScratchListing is not declared")
	}
	s.listing = m[1]
	return nil
}

// rwsOpenSSH runs the operator's OpenSSH as the venue does: batch mode, strict
// host keys.
func rwsOpenSSH(ctx context.Context, alias, remote string) (string, error) {
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "--", alias, remote)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("ssh %s %q: %v: %s", alias, remote, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func (s *rwsState) preflight() error {
	if s.alias != "" {
		_, s.preflightErr = rwsOpenSSH(s.ctx, s.alias, "true")
		return nil
	}
	// The fake's shell knows the install lines only; `uname -s -m` is the first
	// line an install sends, through the same batch-mode, strict-host-key argv.
	_, s.preflightErr = ssh.Exec(s.ctx, ssh.Config{Host: "scratch", HelperPath: rwsHelperPath, Program: rwsFake, Env: s.fakeEnv(fakessh.Options{})}, "uname -s -m", nil)
	return nil
}

func (s *rwsState) preflightReaches() error {
	if err := s.preflight(); err != nil {
		return err
	}
	if s.preflightErr != nil {
		return fmt.Errorf("preflight (ssh-scratch-account): %w", s.preflightErr)
	}
	return nil
}

func (s *rwsState) list() ([]string, error) {
	if s.alias != "" {
		listing := s.listing
		if listing == "" {
			listing = "cd && find . -mindepth 1 -maxdepth 3 | LC_ALL=C sort"
		}
		out, err := rwsOpenSSH(s.ctx, s.alias, listing)
		if err != nil {
			return nil, err
		}
		var l []string
		for _, x := range strings.Split(strings.TrimSpace(out), "\n") {
			if x = strings.TrimSpace(x); x != "" {
				l = append(l, x)
			}
		}
		return l, nil
	}
	// find . -mindepth 1 -maxdepth 3, over the directory standing for the home.
	var l []string
	err := filepath.WalkDir(s.acct, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(s.acct, p)
		if rel == "." {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		l = append(l, "./"+filepath.ToSlash(rel))
		if d.IsDir() && depth >= 3 {
			return filepath.SkipDir
		}
		return nil
	})
	slices.Sort(l)
	return l, err
}

func (s *rwsState) listBefore() error {
	l, err := s.list()
	s.before = l
	return err
}

func (s *rwsState) runBatch() error {
	if s.alias != "" {
		return s.realBatch()
	}
	s.verdicts = map[string]string{}
	for id, leg := range map[string]func() error{
		"DH-E-SANDBOX-6": s.legSandbox6,
		"DH-E-FS-5":      s.legFS5,
		"DH-E-STORAGE-4": s.legStorage4,
	} {
		if err := leg(); err != nil {
			s.verdicts[id] = "fail: " + err.Error()
		} else {
			s.verdicts[id] = "pass"
		}
	}
	return nil
}

// realBatch runs the batch's three scenario tests against the provided account.
func (s *rwsState) realBatch() error {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return err
	}
	names := make([]string, 0, len(rwsBatchTests))
	for n := range rwsBatchTests {
		names = append(names, n)
	}
	slices.Sort(names)
	cmd := exec.CommandContext(s.ctx, "go", "test", "-tags", "scenario", "-count=1", "-json", "-timeout", "90m",
		"-run", "^("+strings.Join(names, "|")+")$", "./internal/testkit/scenarios/")
	cmd.Dir = mod
	out, _ := cmd.Output()
	s.verdicts = map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		var ev struct{ Action, Test string }
		if json.Unmarshal([]byte(line), &ev) != nil || strings.Contains(ev.Test, "/") {
			continue
		}
		if id, ok := rwsBatchTests[ev.Test]; ok && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
			s.verdicts[id] = ev.Action
		}
	}
	return nil
}

// legSandbox6 installs the helper through dsh, checks it pinned to its receipt,
// refuses a replaced helper, then kills the connection under a running program:
// ssh/outcome-unknown, run once, and the next write lands on a fresh helper.
func (s *rwsState) legSandbox6() error {
	h, err := s.mkdir("home-28.3")
	if err != nil {
		return err
	}
	env := s.fakeEnv(fakessh.Options{})
	inst := func() (install.Receipt, error) {
		r := rwsDshRun(s.ctx, env, "--home", h, "ssh", "install", "--ssh", rwsFake, "--path", rwsHelperPath, "--binary", rwsDsh, "--json", "scratch")
		var rc install.Receipt
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &rc) != nil {
			return rc, fmt.Errorf("dsh ssh install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		return rc, nil
	}
	rc, err := inst()
	if err != nil {
		return err
	}
	want, err := ssh.FileDigest(rwsDsh)
	if err != nil {
		return err
	}
	onHost, err := ssh.FileDigest(filepath.Join(s.acct, filepath.FromSlash(rwsHelperPath)))
	if err != nil || rc.Digest != want || onHost != want {
		return fmt.Errorf("installed digest %s, on the account %s (%v), want %s", rc.Digest, onHost, err, want)
	}
	check := func(digest string) rwsRun {
		return rwsDshRun(s.ctx, s.fakeEnv(fakessh.Options{Digest: digest}), "--home", h, "ssh", "check", "--ssh", rwsFake, "--json", "scratch")
	}
	var ok struct {
		Receipt  install.Receipt `json:"receipt"`
		Instance string          `json:"instance"`
	}
	if r := check(want); r.code != 0 || json.Unmarshal([]byte(r.stdout), &ok) != nil || ok.Instance == "" || ok.Receipt.Digest != want {
		return fmt.Errorf("dsh ssh check after install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	other := sha256.Sum256([]byte("a replaced helper"))
	if r := check(hex.EncodeToString(other[:])); r.code == 0 || !strings.Contains(r.stdout+r.stderr, string(ssh.ReasonHelperMismatch)) {
		return fmt.Errorf("check of a replaced helper: exit %d, want %s\n%s%s", r.code, ssh.ReasonHelperMismatch, r.stdout, r.stderr)
	}
	if _, err := inst(); err != nil {
		return err
	}
	if r := check(want); r.code != 0 {
		return fmt.Errorf("check after reinstall: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}

	ws, err := s.runWorkspace()
	if err != nil {
		return err
	}
	rec := filepath.Join(s.tmp, "record-28.3-cut")
	c, err := s.open(ssh.Config{Host: "scratch", HelperPath: rwsHelperPath, HelperDigest: want, Workspace: ws, Locks: "/dsh-run/locks",
		Program: rwsFake, Env: s.fakeEnv(fakessh.Options{Digest: want, Record: rec, ExitAfter: 16 << 10}), Lease: 5 * time.Second})
	if err != nil {
		return err
	}
	defer c.Close(s.ctx)
	if err := c.Connect(s.ctx); err != nil {
		return err
	}
	first, _ := c.Hello()
	in := strings.Repeat(strings.Repeat("x", 100)+"\n", 2000) + "exit\n"
	_, err = c.Run(s.ctx, ssh.RunParams{Argv: []string{rwsFake, "fake-echo"}, Dir: ws, Unbounded: true, Stdin: []byte(in)}, &bytes.Buffer{})
	if !herr.Has(err, ssh.ReasonOutcomeUnknown) || !herr.Has(err, ssh.ReasonConnectionLost) {
		return fmt.Errorf("run across the killed connection: %v, want %s over %s", err, ssh.ReasonOutcomeUnknown, ssh.ReasonConnectionLost)
	}
	if n := s.count(rec, "start"); n != 1 || s.count(rec, "cut") != 1 {
		return fmt.Errorf("the cut run was retried: %d helper starts, want 1", n)
	}
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, ws)
	if _, err := remotefs.New(c).Write(s.ctx, wfs.Ref{Path: "after.txt", Dir: ws}, []byte("after the cut\n"), wfs.NoGuard, pol); err != nil {
		return fmt.Errorf("the write after the cut did not reconnect: %w", err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "after.txt")); string(b) != "after the cut\n" {
		return fmt.Errorf("after.txt holds %q", b)
	}
	if h, _ := c.Hello(); c.Dials() != 2 || h.Instance == "" || h.Instance == first.Instance {
		return fmt.Errorf("after the cut: %d dials, instance %q (first %q); want 2 and a fresh one", c.Dials(), h.Instance, first.Instance)
	}
	return c.Close(s.ctx)
}

func (s *rwsState) runWorkspace() (string, error) {
	ws := filepath.Join(s.acct, "dsh-run", "ws")
	return ws, os.MkdirAll(ws, 0o700)
}

// pinnedConn is a connection to the installed helper over the run's workspace.
func (s *rwsState) pinnedConn() (*ssh.Connection, string, error) {
	ws, err := s.runWorkspace()
	if err != nil {
		return nil, "", err
	}
	c, err := s.open(ssh.Config{Host: "scratch", HelperPath: rwsHelperPath, Workspace: ws, Locks: "/dsh-run/locks",
		Program: rwsFake, Env: s.fakeEnv(fakessh.Options{}), Lease: 5 * time.Second})
	return c, ws, err
}

// legFS5 drives the file tools' seam (fs.FS) on the remote world: write, read
// back with its digest, list, a stale guard refused, move, delete, and a write
// outside the helper's workspace refused with the bystander untouched.
func (s *rwsState) legFS5() error {
	c, ws, err := s.pinnedConn()
	if err != nil {
		return err
	}
	defer c.Close(s.ctx)
	f := remotefs.New(c)
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, ws)
	ref := func(p string) wfs.Ref { return wfs.Ref{Path: p, Dir: ws} }
	body := []byte("# notes\nfirst line\n")
	if out, err := f.Write(s.ctx, ref("src/a.txt"), body, wfs.CreateIfAbsent, pol); err != nil || !out.Created || out.Version.Digest != sha256.Sum256(body) {
		return fmt.Errorf("write of a new remote file: %+v, %v", out, err)
	}
	rc, info, err := f.Open(s.ctx, ref("src/a.txt"))
	if err != nil {
		return err
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, body) || !info.Version.HasDigest || info.Version.Digest != sha256.Sum256(body) {
		return fmt.Errorf("read back %q (%v), info %+v", got, err, info)
	}
	ents, _, err := f.ReadDir(s.ctx, ref("src"), 0)
	if err != nil || len(ents) != 1 || ents[0].Name != "a.txt" {
		return fmt.Errorf("list of src: %+v, %v", ents, err)
	}
	stale := wfs.ReplaceIfVersion{Version: wfs.Version{Digest: sha256.Sum256([]byte("other")), HasDigest: true}}
	if _, err := f.Write(s.ctx, ref("src/a.txt"), []byte("x"), stale, pol); !herr.Has(err, wfs.CodeStaleVersion) {
		return fmt.Errorf("write with a stale version: %v, want %s", err, wfs.CodeStaleVersion)
	}
	if _, err := f.Move(s.ctx, ref("src/a.txt"), ref("notes.md"), wfs.MoveOptions{}, pol); err != nil {
		return fmt.Errorf("move: %w", err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "notes.md")); !bytes.Equal(b, body) {
		return fmt.Errorf("the moved file holds %q", b)
	}
	if _, err := f.Write(s.ctx, ref("scratch.tmp"), []byte("t"), wfs.NoGuard, pol); err != nil {
		return err
	}
	if d, err := f.Delete(s.ctx, ref("scratch.tmp"), wfs.NoGuard, pol); err != nil || !d.Existed {
		return fmt.Errorf("delete: %+v, %v", d, err)
	}
	wide := sandboxtest.Policy(sandbox.WorkspaceWrite, ws, s.acct)
	if _, err := f.Write(s.ctx, wfs.Ref{Path: s.bystander}, []byte("overwritten"), wfs.NoGuard, wide); !herr.Has(err, wfs.CodeSandboxDenied) {
		return fmt.Errorf("write outside the helper's workspace: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	return c.Close(s.ctx)
}

// legStorage4 runs a remote program printing about 2 MB and checks every byte
// of its stdout came back over its stream: the 10,000th and the last line.
func (s *rwsState) legStorage4() error {
	c, ws, err := s.pinnedConn()
	if err != nil {
		return err
	}
	defer c.Close(s.ctx)
	var out bytes.Buffer
	r, err := c.Run(s.ctx, ssh.RunParams{Argv: []string{rwsTestBin}, Dir: ws, Env: []string{rwsPrintEnv + "=1"}, Unbounded: true}, &out)
	if err != nil || r.ExitCode != 0 {
		return fmt.Errorf("the remote program: exit %d, %v: %.300s", r.ExitCode, err, out.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if out.Len() != rwsPrintLines*13 || len(lines) != rwsPrintLines || lines[9999] != "line 0010000" || lines[len(lines)-1] != fmt.Sprintf("line %07d", rwsPrintLines) {
		return fmt.Errorf("remote stdout: %d bytes in %d lines, want %d in %d", out.Len(), len(lines), rwsPrintLines*13, rwsPrintLines)
	}
	return c.Close(s.ctx)
}

func (s *rwsState) recordPass(a, b, c, verdict string) error {
	var bad []string
	for _, id := range []string{a, b, c} {
		if v := s.verdicts[id]; v != verdict {
			bad = append(bad, fmt.Sprintf("%s: %q", id, v))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("want %q for every scenario of the batch: %s", verdict, strings.Join(bad, "; "))
	}
	return nil
}

func (s *rwsState) afterListing() error {
	after, err := s.list()
	if err != nil {
		return err
	}
	s.after = after
	var problems []string
	for _, b := range s.before {
		if !slices.Contains(after, b) {
			problems = append(problems, "removed "+b)
		}
	}
	for _, a := range after {
		if slices.Contains(s.before, a) {
			continue
		}
		allowed := false
		for _, p := range s.allowed {
			allowed = allowed || a == p || strings.HasPrefix(a, p+"/") || strings.HasPrefix(a, p) && strings.HasSuffix(p, "-")
		}
		if !allowed || strings.HasSuffix(a, ".dsh-upload") {
			problems = append(problems, "added "+a)
		}
	}
	if s.alias == "" && !slices.Contains(after, "."+rwsHelperPath) {
		problems = append(problems, "the helper ."+rwsHelperPath+" is missing")
	}
	if len(problems) > 0 {
		return fmt.Errorf("the scratch account's after-listing differs beyond the helper and the run's files: %s\nbefore %q\nafter %q", strings.Join(problems, "; "), s.before, after)
	}
	return nil
}

func (s *rwsState) bystanderUnchanged() error {
	if s.alias != "" {
		// The provided account's own entries were compared by afterListing.
		return nil
	}
	b, err := os.ReadFile(s.bystander)
	if err != nil || !bytes.Equal(b, s.bystanderBody) {
		return fmt.Errorf("the bystander file holds %q, %v; want %q", b, err, s.bystanderBody)
	}
	return nil
}

func (s *rwsState) preflightFails(reason, quote string) error {
	if !herr.Has(s.preflightErr, herr.Reason(reason)) || !strings.Contains(fmt.Sprint(s.preflightErr), quote) {
		return fmt.Errorf("preflight against an unreachable account: %v, want %s quoting %q", s.preflightErr, reason, quote)
	}
	return nil
}

func (s *rwsState) nothingWritten() error {
	after, err := s.list()
	if err != nil {
		return err
	}
	if !slices.Equal(after, s.before) {
		return fmt.Errorf("the account changed: before %q, after %q", s.before, after)
	}
	return nil
}

// --- Scenario 4: the install receipt in dsh.db ---

func rwsDshRun(ctx context.Context, env []string, args ...string) rwsRun {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, rwsDsh, args...)
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code, errb = -1, *bytes.NewBufferString(err.Error())
	}
	return rwsRun{code: code, stdout: out.String(), stderr: errb.String()}
}

func (s *rwsState) tempHome() error {
	h, err := s.mkdir("home")
	s.home = h
	return err
}

func (s *rwsState) fakeHost(host string) error {
	r, err := s.mkdir("remote-root")
	s.remoteRoot = r
	return err
}

func (s *rwsState) installRuns(path string) error {
	build := filepath.Join(s.tmp, "dsh-linux-amd64")
	s.helperBody = []byte("a linux helper build for the receipt scenario")
	if err := os.WriteFile(build, s.helperBody, 0o600); err != nil {
		return err
	}
	sum := sha256.Sum256(s.helperBody)
	s.digest = hex.EncodeToString(sum[:])
	s.installRes = rwsDshRun(s.ctx, fakessh.Options{Root: s.remoteRoot}.Env(),
		"--home", s.home, "ssh", "install", "--ssh", rwsFake, "--path", path, "--binary", build, "scratch")
	return nil
}

func (s *rwsState) installedAt(path string) error {
	r := s.installRes
	if r.code != 0 || !strings.Contains(r.stdout, "sha256:"+s.digest) {
		return fmt.Errorf("dsh ssh install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	got, err := os.ReadFile(filepath.Join(s.remoteRoot, filepath.FromSlash(path)))
	if err != nil || !bytes.Equal(got, s.helperBody) {
		return fmt.Errorf("the remote helper at %s holds %q, %v", path, got, err)
	}
	return nil
}

func (s *rwsState) reopened() error {
	r := rwsDshRun(s.ctx, nil, "--home", s.home, "ssh", "receipts", "--json")
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &s.receipts) != nil {
		return fmt.Errorf("dsh ssh receipts on the reopened home: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	return nil
}

func (s *rwsState) oneReceipt(host string) error {
	if len(s.receipts) != 1 {
		return fmt.Errorf("%d receipts, want 1: %+v", len(s.receipts), s.receipts)
	}
	rc := s.receipts[0]
	if rc.Host != host || rc.Digest != s.digest || rc.InstalledAt.IsZero() || time.Since(rc.InstalledAt) > time.Hour {
		return fmt.Errorf("receipt %+v, want host %s, digest %s and a recent install time", rc, host, s.digest)
	}
	return nil
}

func (s *rwsState) dbRow(ns, key string) error {
	db, err := sql.Open("sqlite", filepath.Join(s.home, home.DBName))
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(s.ctx, `SELECT key, value FROM kv WHERE namespace = ?`, ns)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys []string
	var value []byte
	for rows.Next() {
		var k string
		if err := rows.Scan(&k, &value); err != nil {
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(keys) != 1 || keys[0] != key {
		return fmt.Errorf("namespace %s holds keys %q, want exactly [%s]", ns, keys, key)
	}
	var rc install.Receipt
	if err := json.Unmarshal(value, &rc); err != nil || rc.Host != key || rc.Digest != s.digest || rc.InstalledAt.IsZero() {
		return fmt.Errorf("the stored row %s (%v) does not name host %s, digest %s and a time", value, err, key, s.digest)
	}
	return nil
}

func (s *rwsState) checkPinned() error {
	r := rwsDshRun(s.ctx, fakessh.Options{Root: s.remoteRoot, Digest: s.digest}.Env(), "--home", s.home, "ssh", "check", "--ssh", rwsFake, "--json", "scratch")
	var got struct {
		Receipt  install.Receipt `json:"receipt"`
		Instance string          `json:"instance"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil || got.Receipt.Digest != s.digest || got.Instance == "" {
		return fmt.Errorf("dsh ssh check: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	return nil
}

// --- registration ---

func InitializeScenario_jobs_terminals_and_execution_worlds_remote_world_over_ssh(ctx *godog.ScenarioContext) {
	s := &rwsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if rwsFake == "" || rwsDsh == "" {
			return c, errors.New("the suite must run from TestE2E_jobs_terminals_and_execution_worlds_remote_world_over_ssh")
		}
		tmp, err := os.MkdirTemp("", "rws-e2e-")
		if err != nil {
			return c, err
		}
		*s = rwsState{tmp: tmp, files: map[string][]byte{}}
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 10*time.Minute)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, conn := range s.conns {
			_ = conn.Close(context.Background())
		}
		if s.pathSet {
			_ = os.Setenv("PATH", s.oldPath)
		}
		s.cancel()
		_ = os.RemoveAll(s.tmp)
		return c, nil
	})

	ctx.Step(`^the fake ssh executable first on PATH$`, s.fakeOnPath)
	ctx.Step(`^the remote workspace holds a (\d+)-byte file "([^"]*)"$`, s.workspaceFile)
	ctx.Step(`^the connection opens three concurrent streams: a read of "([^"]*)", a run of the echo program and a terminal$`, s.threeStreams)
	ctx.Step(`^the read returned the bytes of "([^"]*)"$`, s.readReturned)
	ctx.Step(`^the run printed "([^"]*)" then "([^"]*)" and exited 0$`, s.runPrinted)
	ctx.Step(`^the terminal echoed "([^"]*)" and its program exited 0$`, s.terminalEchoed)
	ctx.Step(`^the fake ssh started exactly (\d+) helpers?$`, s.helpersStarted)
	ctx.Step(`^the connection is closed$`, s.closeConnection)
	ctx.Step(`^the helper has exited and the connection is closed$`, s.helperExited)
	ctx.Step(`^a read of "([^"]*)" after the close fails with "([^"]*)"$`, s.readAfterClose)

	ctx.Step(`^the fake ssh cuts the connection after (\d+) bytes of helper output$`, s.cutAfter)
	ctx.Step(`^the connection has reached its first helper$`, s.firstHelper)
	ctx.Step(`^a remote read of "([^"]*)" is in flight when the fake ssh exits$`, s.readInFlight)
	ctx.Step(`^the in-flight read fails with "([^"]*)" and not "([^"]*)"$`, s.inFlightFails)
	ctx.Step(`^the next remote read of "([^"]*)" runs$`, s.nextRead)
	ctx.Step(`^it returns the bytes of "([^"]*)"$`, s.nextReturned)
	ctx.Step(`^the connection dialled (\d+) times and the fake ssh recorded (\d+) helper starts and (\d+) cut$`, s.dialsAndRecords)
	ctx.Step(`^the reconnected helper is a fresh instance$`, s.freshInstance)

	ctx.Step(`^an operator SSH host with a scratch account holding a bystander file$`, s.scratchAccount)
	ctx.Step(`^the guarded venue declares batch "([^"]*)" running "([^"]*)", "([^"]*)" and "([^"]*)" on input "([^"]*)"$`, s.venueDeclares)
	ctx.Step(`^the preflight reaches the scratch account in batch mode$`, s.preflightReaches)
	ctx.Step(`^the scratch account's home is listed before the batch$`, s.listBefore)
	ctx.Step(`^the 28\.3 batch installs the helper, runs file tools remotely and kills the connection$`, s.runBatch)
	ctx.Step(`^"([^"]*)", "([^"]*)" and "([^"]*)" record "([^"]*)"$`, s.recordPass)
	ctx.Step(`^the after-listing of the scratch account shows only the helper and the run's files$`, s.afterListing)
	ctx.Step(`^the bystander file is unchanged$`, s.bystanderUnchanged)
	ctx.Step(`^a scratch account whose ssh refuses the connection$`, s.refusingAccount)
	ctx.Step(`^the preflight runs$`, s.preflight)
	ctx.Step(`^the preflight fails with "([^"]*)" quoting "([^"]*)"$`, s.preflightFails)
	ctx.Step(`^nothing was written to the scratch account$`, s.nothingWritten)

	ctx.Step(`^the release dsh built from \./cmd/dsh on a temp home$`, s.tempHome)
	ctx.Step(`^the fake ssh standing for host "([^"]*)" over an empty remote root$`, s.fakeHost)
	ctx.Step("^`dsh ssh install --path ([^`]*)` runs against the fake ssh with a helper build$", s.installRuns)
	ctx.Step(`^it exits 0 and the remote root holds the helper's bytes at "([^"]*)"$`, s.installedAt)
	ctx.Step(`^the home is closed and reopened by a second dsh process listing the receipts$`, s.reopened)
	ctx.Step(`^exactly one receipt row names host "([^"]*)", the helper's digest and an install time$`, s.oneReceipt)
	ctx.Step(`^the home's dsh\.db holds exactly one row in namespace "([^"]*)" keyed "([^"]*)"$`, s.dbRow)
	ctx.Step("^`dsh ssh check` on the reopened home answers pinned to that digest$", s.checkPinned)
}

func TestE2E_jobs_terminals_and_execution_worlds_remote_world_over_ssh(t *testing.T) {
	// Build here, on t's own goroutine: launcher.Build fails t directly.
	dir := t.TempDir()
	fake, err := fakessh.BuildTo(dir)
	if err != nil {
		t.Fatal(err)
	}
	rwsFake, rwsFakeDir = fake, dir
	rwsDsh = launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh")
	if rwsTestBin, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rwsFake, rwsFakeDir, rwsDsh = "", "", "" })

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_jobs_terminals_and_execution_worlds_remote_world_over_ssh,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"jobs_terminals_and_execution_worlds_remote_world_over_ssh.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
