//go:build e2e

// Stage remote-world-over-ssh (harness:DSH-M4, impl.md DH-S-28): the ssh world's
// yamux transport, its typed connection loss, the guarded 28.3 batch on a
// scratch account and the install receipt in the home's dsh.db.
package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
	gossh "golang.org/x/crypto/ssh"
	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	spilltool "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/fstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

// The 28.3 legs' sizes, as the declared scenario tests use them.
const (
	rwsSandbox6Payload = 700_000   // the write cut mid-body (DH-E-SANDBOX-6)
	rwsFS5BigSize      = 580_000   // the file whose edit is cut (DH-E-FS-5)
	rwsCutAt           = 256 << 10 // bytes the cut ssh child forwards first
	rwsStorage4Lines   = 160_000   // 13-byte lines the remote command prints (DH-E-STORAGE-4)
)

var rwsStorage4Command = `awk 'BEGIN { for (i = 1; i <= 160000; i++) printf "line %07d\n", i }'`

// rwsSSHConfigEnv makes this test binary the ssh program dsh runs against the
// ephemeral scratch account: it runs the operator's OpenSSH client
// (RWSE2E_SSH_PROGRAM) with `-F <config>` before dsh's own argv, so the alias
// "scratch" resolves to the account's port, key and known_hosts. rwsCutEnv adds
// the sandbox6Cutter of the declared tests on top: each child's stdout is
// copied to <dir>/out.<n> and dsh's argv to <dir>/argv.<n>; the first child
// forwards rwsCutAt bytes, then ends the helper's channel and its own stdout
// mid-call and exits 255. No DSH_ prefix: the environment builder strips DSH_*.
const (
	rwsSSHConfigEnv  = "RWSE2E_SSH_CONFIG"
	rwsSSHProgramEnv = "RWSE2E_SSH_PROGRAM"
	rwsCutEnv        = "RWSE2E_CUT_DIR"
)

func init() {
	if d := os.Getenv(rwsCutEnv); d != "" {
		os.Exit(rwsCutter(d, os.Args[1:]))
	}
	if os.Getenv(rwsSSHConfigEnv) != "" {
		cmd := rwsOpenSSHCommand(os.Args[1:])
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		os.Exit(rwsExitCode(cmd.Run()))
	}
}

// rwsOpenSSHCommand is the operator's OpenSSH client with dsh's argv args.
func rwsOpenSSHCommand(args []string) *exec.Cmd {
	return exec.Command(os.Getenv(rwsSSHProgramEnv), append([]string{"-F", os.Getenv(rwsSSHConfigEnv)}, args...)...)
}

func rwsExitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	} else if err != nil {
		return 255
	}
	return 0
}

// rwsTee copies to the child's file, and to stdout until stdout is closed.
type rwsTee struct{ f *os.File }

func (t rwsTee) Write(p []byte) (int, error) {
	_, _ = os.Stdout.Write(p)
	return t.f.Write(p)
}

func rwsCutter(dir string, args []string) int {
	n := 1
	for os.Mkdir(filepath.Join(dir, fmt.Sprintf("child.%d", n)), 0o700) != nil {
		n++
	}
	_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("argv.%d", n)), []byte(strings.Join(args, "\n")), 0o600)
	out, err := os.Create(filepath.Join(dir, fmt.Sprintf("out.%d", n)))
	if err != nil {
		return 255
	}
	defer out.Close()
	cmd := rwsOpenSSHCommand(args)
	cmd.Stderr = os.Stderr
	if n > 1 {
		cmd.Stdin, cmd.Stdout = os.Stdin, rwsTee{out}
		return rwsExitCode(cmd.Run())
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return 255
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return 255
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(rwsTee{out}, stdout) }()
	got, _ := io.CopyN(in, os.Stdin, rwsCutAt)
	_ = os.WriteFile(filepath.Join(dir, "cut"), fmt.Appendf(nil, "cut ssh pid %d after it was handed %d bytes", cmd.Process.Pid, got), 0o600)
	_ = in.Close()        // the helper's channel ends: it cleans up and leaves a receipt
	_ = os.Stdout.Close() // dsh's transport ends mid-call
	<-done
	_ = cmd.Wait()
	return 255
}

// The suite's builds, made once by the test entry on its own goroutine.
var (
	rwsFake       string // the fake ssh, alone in its directory
	rwsFakeDir    string
	rwsDsh        string // the release dsh built from ./cmd/dsh
	rwsDshHook    string // dsh built with -tags testhook: headless with the one-shot bash tool
	rwsTestBin    string // this test binary (the ssh program of the ephemeral account)
	rwsOpenSSHBin string // the operator's OpenSSH client, found before any step edits PATH
	rwsT          *testing.T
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
	termOut  string
	termErr  error
	closeErr error

	firstInstance string
	secondGot     []byte
	secondErr     error

	// The scratch account: alias in the provided mode, acct in the ephemeral one,
	// served by sshd and reached by OpenSSH with sshEnv.
	alias         string
	acct          string
	sshd          *rwsSSHD
	sshEnv        []string
	helperPath    string // the helper's absolute path on the account
	bystander     string
	bystanderBody []byte
	listing       string
	before        []string
	after         []string
	allowed       []string
	verdicts      map[string]string
	evidence      map[string][]string // per leg: what its verdict rests on
	leg           string
	batchHome     string
	helperDigest  string
	preflightErr  error

	home       string
	host       string // the host the fake ssh stands for, named by the scenario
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
		s.termOut, s.termErr = rwsTerminal(s.ctx, c)
	}()
	wg.Wait()
	return nil
}

// rwsTerminal types a line into the remote echo program over a terminal stream
// and waits for the program's exit, returning the output it saw before typing exit.
func rwsTerminal(ctx context.Context, c *ssh.Connection) (string, error) {
	var seen bytes.Buffer
	err := rwsTerminalRun(ctx, c, &seen)
	return seen.String(), err
}

func rwsTerminalRun(ctx context.Context, c *ssh.Connection, seen *bytes.Buffer) error {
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

func (s *rwsState) terminalEchoed(line string) error {
	if s.termErr != nil {
		return fmt.Errorf("terminal: %w", s.termErr)
	}
	if want := "echo: " + line; !strings.Contains(s.termOut, want) {
		return fmt.Errorf("terminal printed %q, want it to contain %q", s.termOut, want)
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

const rwsHelperPath = "/.dsh/bin/dsh" // under the account's home

func (s *rwsState) scratchAccount() error {
	if alias := os.Getenv("DSH_SSH_HOST_ALIAS"); alias != "" {
		// Provided instance: everything already in the account's home is the
		// bystander, compared by its listing before and after.
		s.alias = alias
		s.allowed = []string{"./.dsh-scenario-"}
		return nil
	}
	if err := s.ephemeralAccount(); err != nil {
		return err
	}
	s.bystander = filepath.Join(s.acct, ".profile")
	s.bystanderBody = []byte("export PS1='scratch$ '\n")
	// The helper and its receipts, and the run's workspace and locks.
	s.allowed = []string{"./.dsh", "./dsh-run"}
	return os.WriteFile(s.bystander, s.bystanderBody, 0o600)
}

// ephemeralAccount stands the scratch account up: a temp home served by an
// SSH server on loopback, reached by the operator's OpenSSH as alias "scratch".
func (s *rwsState) ephemeralAccount() error {
	acct, err := s.mkdir("scratch-account")
	if err != nil {
		return err
	}
	dir, err := s.mkdir("sshd")
	if err != nil {
		return err
	}
	if s.sshd, err = rwsStartSSHD(dir, acct); err != nil {
		return err
	}
	s.acct, s.sshEnv = acct, s.sshd.env(s.sshd.config)
	s.helperPath = rwsRemotePath(acct) + rwsHelperPath
	return nil
}

// refusingAccount is the ephemeral account with its server stopped: OpenSSH
// meets a closed port, as with an unreachable host.
func (s *rwsState) refusingAccount() error {
	if err := s.ephemeralAccount(); err != nil {
		return err
	}
	s.sshd.Close()
	return nil
}

// --- the ephemeral scratch account (service:ssh-scratch-account) ---

// rwsSSHD is the scratch account's SSH server on 127.0.0.1: an ed25519 host
// key, one authorized client key for user "scratch", and each exec request run
// as `sh -c <line>` in the account's home, as sshd runs a remote command. The
// client is the operator's OpenSSH with a config naming the port, the key and a
// known_hosts holding only the host key; untrusted's known_hosts holds another
// key for the same host.
type rwsSSHD struct {
	acct, config, untrusted string
	sh, path                string
	ln                      net.Listener
	mu                      sync.Mutex
	conns                   []net.Conn
	cmds                    []*exec.Cmd
	procs                   sync.WaitGroup
}

func rwsStartSSHD(dir, acct string) (*rwsSSHD, error) {
	if rwsOpenSSHBin == "" {
		return nil, errors.New("no OpenSSH client (ssh) on PATH: the ssh world and its scratch account need one")
	}
	d := &rwsSSHD{acct: acct, sh: "/bin/sh", path: os.Getenv("PATH")}
	if runtime.GOOS == "windows" {
		// Git for Windows' POSIX shell and coreutils; its uname says MINGW64,
		// so the account answers uname as the Linux host it stands for.
		d.sh = `C:\Program Files\Git\usr\bin\sh.exe`
		if _, err := os.Stat(d.sh); err != nil {
			return nil, fmt.Errorf("no POSIX shell for the scratch account: %w", err)
		}
		shim := filepath.Join(dir, "bin")
		if err := os.MkdirAll(shim, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(shim, "uname"), []byte("#!/bin/sh\necho 'Linux x86_64'\n"), 0o700); err != nil {
			return nil, err
		}
		d.path = shim + string(os.PathListSeparator) + d.path
	}
	newKey := func() (gossh.Signer, error) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		return gossh.NewSignerFromKey(priv)
	}
	host, err := newKey()
	if err != nil {
		return nil, err
	}
	other, err := newKey()
	if err != nil {
		return nil, err
	}
	clientPub, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	authorized, err := gossh.NewPublicKey(clientPub)
	if err != nil {
		return nil, err
	}
	block, err := gossh.MarshalPrivateKey(clientPriv, "scratch")
	if err != nil {
		return nil, err
	}
	key := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(key, pem.EncodeToMemory(block), 0o600); err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		// OpenSSH for Windows ignores a key others can read: owner only.
		if out, err := exec.Command("icacls", key, "/inheritance:r", "/grant:r", os.Getenv("USERDOMAIN")+`\`+os.Getenv("USERNAME")+":F").CombinedOutput(); err != nil {
			return nil, fmt.Errorf("icacls %s: %v: %s", key, err, out)
		}
	}
	cfg := &gossh.ServerConfig{PublicKeyCallback: func(c gossh.ConnMetadata, k gossh.PublicKey) (*gossh.Permissions, error) {
		if c.User() == "scratch" && bytes.Equal(k.Marshal(), authorized.Marshal()) {
			return nil, nil
		}
		return nil, fmt.Errorf("key of %s not authorized", c.User())
	}}
	cfg.AddHostKey(host)
	if d.ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		return nil, err
	}
	port := d.ln.Addr().(*net.TCPAddr).Port
	write := func(name string, hostKey gossh.PublicKey) (string, error) {
		kh := filepath.Join(dir, "known_hosts."+name)
		if err := os.WriteFile(kh, fmt.Appendf(nil, "[127.0.0.1]:%d %s", port, gossh.MarshalAuthorizedKey(hostKey)), 0o600); err != nil {
			return "", err
		}
		conf := filepath.Join(dir, "ssh_config."+name)
		return conf, os.WriteFile(conf, fmt.Appendf(nil, "Host scratch\n  HostName 127.0.0.1\n  Port %d\n  User scratch\n  IdentityFile \"%s\"\n  IdentitiesOnly yes\n"+
			"  UserKnownHostsFile \"%s\"\n  GlobalKnownHostsFile none\n  PasswordAuthentication no\n  KbdInteractiveAuthentication no\n  CheckHostIP no\n",
			port, filepath.ToSlash(key), filepath.ToSlash(kh)), 0o600)
	}
	if d.config, err = write("trusted", host.PublicKey()); err == nil {
		d.untrusted, err = write("untrusted", other.PublicKey())
	}
	if err != nil {
		_ = d.ln.Close()
		return nil, err
	}
	go d.serve(cfg)
	return d, nil
}

// env is what the ssh program dsh runs needs to reach the account with config.
func (d *rwsSSHD) env(config string) []string {
	return []string{rwsSSHConfigEnv + "=" + config, rwsSSHProgramEnv + "=" + rwsOpenSSHBin}
}

func (d *rwsSSHD) serve(cfg *gossh.ServerConfig) {
	for {
		c, err := d.ln.Accept()
		if err != nil {
			return
		}
		d.mu.Lock()
		d.conns = append(d.conns, c)
		d.mu.Unlock()
		go func() {
			_, chans, reqs, err := gossh.NewServerConn(c, cfg)
			if err != nil {
				_ = c.Close()
				return
			}
			go gossh.DiscardRequests(reqs)
			for nc := range chans {
				if nc.ChannelType() != "session" {
					_ = nc.Reject(gossh.UnknownChannelType, "session channels only")
					continue
				}
				ch, creqs, err := nc.Accept()
				if err == nil {
					go d.session(ch, creqs)
				}
			}
		}()
	}
}

// session runs the channel's exec request; env, pty and shell requests are
// refused (dsh runs ssh -T with a command).
func (d *rwsSSHD) session(ch gossh.Channel, reqs <-chan *gossh.Request) {
	for r := range reqs {
		var x struct{ Command string }
		if r.Type != "exec" || gossh.Unmarshal(r.Payload, &x) != nil {
			_ = r.Reply(false, nil)
			continue
		}
		_ = r.Reply(true, nil)
		d.procs.Add(1)
		go func() {
			defer d.procs.Done()
			defer ch.Close()
			code := d.run(ch, x.Command)
			_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{uint32(code)}))
		}()
	}
}

func (d *rwsSSHD) run(ch gossh.Channel, line string) int {
	cmd := exec.Command(d.sh, "-c", line)
	cmd.Dir = d.acct
	cmd.Env = append(os.Environ(), "HOME="+d.acct, "PATH="+d.path)
	cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
	in, err := cmd.StdinPipe()
	if err != nil {
		return 255
	}
	d.mu.Lock()
	err = cmd.Start()
	if err == nil {
		d.cmds = append(d.cmds, cmd)
	}
	d.mu.Unlock()
	if err != nil {
		fmt.Fprintln(ch.Stderr(), err)
		return 127
	}
	// The channel's end is the command's stdin's end, not the command's.
	go func() { _, _ = io.Copy(in, ch); _ = in.Close() }()
	return rwsExitCode(cmd.Wait())
}

// Close stops listening and drops every connection, so each remote command's
// stdin ends; what still runs a while later is killed.
func (d *rwsSSHD) Close() {
	_ = d.ln.Close()
	d.mu.Lock()
	for _, c := range d.conns {
		_ = c.Close()
	}
	d.mu.Unlock()
	done := make(chan struct{})
	go func() { d.procs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		d.mu.Lock()
		for _, c := range d.cmds {
			_ = c.Process.Kill()
		}
		d.mu.Unlock()
		<-done
	}
}

// rwsRemotePath is p as the account's shell names it: C:\x is /c/x for Git's sh.
func rwsRemotePath(p string) string {
	if v := filepath.VolumeName(p); len(v) == 2 && v[1] == ':' {
		return "/" + strings.ToLower(v[:1]) + filepath.ToSlash(p[2:])
	}
	return filepath.ToSlash(p)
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
	// `ssh -F <config> <dsh's batch-mode, strict-host-key options> -- scratch true`
	// through the operator's OpenSSH, typed as dsh types an ssh failure.
	_, s.preflightErr = ssh.Exec(s.ctx, ssh.Config{Host: "scratch", HelperPath: s.helperPath, Program: rwsTestBin, Env: s.sshEnv}, "true", nil)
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
	// Ephemeral account: each leg replays its declared scenario's scripted
	// tool calls through the built dsh (headless --replay, the llm.replay
	// model) with fs.ssh and shellexec.ssh mounted on the account, reached by
	// the operator's OpenSSH; the installed helper serves them. Its verdict is
	// what those tool outcomes and the account's files show. The helper is
	// installed once by `dsh ssh install`.
	s.verdicts, s.evidence = map[string]string{}, map[string][]string{}
	if err := s.installHelper(); err != nil {
		for _, id := range rwsBatchIDs {
			s.verdicts[id] = "fail: " + err.Error()
		}
		return nil
	}
	for _, leg := range []struct {
		id  string
		run func() error
	}{{"DH-E-SANDBOX-6", s.legSandbox6}, {"DH-E-FS-5", s.legFS5}, {"DH-E-STORAGE-4", s.legStorage4}} {
		s.leg = leg.id
		if err := leg.run(); err != nil {
			s.verdicts[leg.id] = "fail: " + err.Error()
		} else {
			s.verdicts[leg.id] = "pass"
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
	// TestRemoteSpillIsReadThroughTheTool needs the storage-4 layer; without
	// it every row fails up front with the reason instead of an empty verdict.
	if os.Getenv("DSH_SCENARIO_STORAGE4_LAYER") == "" {
		s.verdicts, s.evidence = map[string]string{}, map[string][]string{}
		for _, id := range rwsBatchTests {
			s.verdicts[id] = "fail: DSH_SCENARIO_STORAGE4_LAYER is not set; the real-account batch needs it"
		}
		return nil
	}
	// The batch is bounded by its own 90m go test timeout (plus build slack),
	// not by the 10m per-scenario context; afterwards the scenario context is
	// renewed so the remaining steps and cleanup keep their own budget.
	bctx, bcancel := context.WithTimeout(context.Background(), 95*time.Minute)
	defer bcancel()
	cmd := exec.CommandContext(bctx, "go", "test", "-tags", "scenario", "-count=1", "-json", "-timeout", "90m",
		"-run", "^("+strings.Join(names, "|")+")$", "./internal/testkit/scenarios/")
	cmd.Dir = mod
	// The batch tests the same dsh this suite built.
	cmd.Env = append(os.Environ(), "DSH_BIN="+rwsDsh)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	if s.cancel != nil {
		s.cancel()
	}
	s.ctx, s.cancel = context.WithTimeout(context.Background(), 10*time.Minute)
	defer func() {
		for _, id := range rwsBatchTests {
			if _, ok := s.verdicts[id]; !ok {
				msg := "fail: no test verdict from go test"
				if runErr != nil {
					msg += ": " + runErr.Error()
				}
				if e := strings.TrimSpace(stderr.String()); e != "" {
					msg += ": " + e
				}
				s.verdicts[id] = msg
			}
		}
	}()
	s.verdicts, s.evidence = map[string]string{}, map[string][]string{}
	for _, line := range strings.Split(string(out), "\n") {
		var ev struct{ Action, Test, Output string }
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		top, _, _ := strings.Cut(ev.Test, "/")
		id, ok := rwsBatchTests[top]
		switch {
		case !ok:
		case ev.Test == top && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip"):
			s.verdicts[id] = ev.Action
		case ev.Action == "output" && strings.Contains(ev.Output, "evidence:"):
			s.evidence[id] = append(s.evidence[id], strings.TrimSpace(ev.Output))
		}
	}
	return nil
}

// note records a piece of evidence for the running leg.
func (s *rwsState) note(format string, a ...any) {
	s.evidence[s.leg] = append(s.evidence[s.leg], fmt.Sprintf(format, a...))
}

// installHelper is `dsh ssh install` of the release dsh onto the account,
// pinned in the batch's home.
func (s *rwsState) installHelper() error {
	h, err := s.mkdir("home-28.3")
	if err != nil {
		return err
	}
	s.batchHome = h
	if s.helperDigest, err = ssh.FileDigest(rwsDsh); err != nil {
		return err
	}
	rc, err := s.install()
	if err != nil {
		return err
	}
	onHost, err := ssh.FileDigest(filepath.Join(s.acct, filepath.FromSlash(rwsHelperPath)))
	if err != nil || rc.Digest != s.helperDigest || onHost != s.helperDigest {
		return fmt.Errorf("installed digest %s, on the account %s (%v), want %s", rc.Digest, onHost, err, s.helperDigest)
	}
	return nil
}

func (s *rwsState) install() (install.Receipt, error) {
	r := rwsDshRun(s.ctx, s.sshEnv, "--home", s.batchHome, "ssh", "install", "--ssh", rwsTestBin, "--path", s.helperPath, "--binary", rwsDsh, "--json", "scratch")
	var rc install.Receipt
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &rc) != nil {
		return rc, fmt.Errorf("dsh ssh install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	return rc, nil
}

// rwsCall is one scripted model tool call.
type rwsCall struct {
	Name string
	Args map[string]any
}

// rwsOutcome is what one scripted call came to, read from the --json events.
type rwsOutcome struct {
	Name    string
	IsError bool
	Text    string
	Calls   int // tool/call events: a call is never retried
}

type rwsHeadless struct {
	session string
	outs    []*rwsOutcome // in script order
	tools   map[string]any
}

// rwsWorld is the execution world of one headless run.
type rwsWorld struct {
	remote bool
	ws     string
	locks  string // the account's lock directory (remote)
	shell  bool   // shellexec.tools (testhook): the one-shot bash tool
	files  bool   // fs.tools
	spill  bool   // storage.spill and its policy, naming spill_read
}

func rwsQ(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// layer is the headless run's layer over the default world.
func (w rwsWorld) layer() string {
	var b strings.Builder
	if w.remote {
		// The local world's file system, sandbox and the skills read from it
		// give way to fs.ssh and shellexec.ssh; fs.ssh keeps its receipts in
		// storage.db.
		b.WriteString("- id: fs.local\n  remove: true\n- id: sandbox.local\n  remove: true\n- id: skill.filesystem\n  remove: true\n")
		b.WriteString("- insert:\n    - id: storage.db\n      name: storage.db\n")
		fmt.Fprintf(&b, "    - id: fs.ssh\n      name: fs.ssh\n      config: {host: scratch, program: %s, workspace: %s, locks: %s}\n", rwsQ(rwsTestBin), rwsQ(w.ws), rwsQ(w.locks))
		fmt.Fprintf(&b, "    - id: shellexec.ssh\n      name: shellexec.ssh\n      config: {bash: %s}\n", rwsQ(rwsBash()))
		if w.spill {
			b.WriteString("    - id: spill\n      name: storage.spill\n    - id: spillpolicy\n      name: storage.spill.policy\n      config: {readTool: spill_read}\n")
		}
	}
	b.WriteString("- id: sandbox.policy\n  merge: {defaultMode: danger-full-access}\n")
	b.WriteString("- id: preset.standard\n  name: agent.preset\n  merge:\n    children: {context.instructions: null")
	if w.shell {
		b.WriteString(", shellexec.tools: {}")
	}
	if w.files {
		b.WriteString(", fs.tools: {}")
	}
	b.WriteString("}\n")
	return b.String()
}

// rwsBash is the bash shellexec.ssh runs a command with on this machine.
func rwsBash() string {
	if gb := `C:\Program Files\Git\bin\bash.exe`; filepath.Separator == '\\' {
		if _, err := os.Stat(gb); err == nil {
			return gb
		}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	return "/bin/bash"
}

// writeReplay writes a --replay scenario playing calls one per model step,
// then "Done.".
func rwsWriteReplay(dir string, calls []rwsCall) error {
	if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "scenario.json"), []byte(`{"profile":"headless","input":"Run the scripted calls.","recording":"authored","route":"replay","model":"replay"}`), 0o600); err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString(`{"dsh_export":1}` + "\n")
	step := func(seq int, block map[string]any) {
		data, _ := json.Marshal(map[string]any{
			"message":        map[string]any{"id": fmt.Sprintf("m-%05d", seq+1), "role": "assistant", "blocks": []any{block}},
			"request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1},
		})
		line, _ := json.Marshal(map[string]any{"seq": seq, "type": "assistant/message", "pv": 4, "data": string(data)})
		b.Write(line)
		b.WriteByte('\n')
	}
	for i, c := range calls {
		step(i, map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": fmt.Sprintf("rws-%d", i+1), "name": c.Name, "args": c.Args}})
	}
	step(len(calls), map[string]any{"kind": "text", "text": map[string]any{"text": "Done."}})
	return os.WriteFile(filepath.Join(dir, "session.jsonl"), b.Bytes(), 0o600)
}

// headless runs calls in one headless dsh session over world w and reads each
// call's outcome from its --json events.
func (s *rwsState) headless(w rwsWorld, env []string, calls []rwsCall) (*rwsHeadless, error) {
	dir, err := os.MkdirTemp(s.tmp, "replay-")
	if err != nil {
		return nil, err
	}
	if err := rwsWriteReplay(filepath.Join(dir, "scenario"), calls); err != nil {
		return nil, err
	}
	if w.remote {
		w.locks = s.locks()
	}
	layer := filepath.Join(dir, "layer.yml")
	if err := os.WriteFile(layer, []byte(w.layer()), 0o600); err != nil {
		return nil, err
	}
	r := rwsExec(s.ctx, rwsDshHook, env, "--home", s.batchHome, "--layer", layer, "headless", "--json",
		"--replay", filepath.Join(dir, "scenario"), "--replay-workspace", w.ws)
	h := &rwsHeadless{}
	byID := map[string]*rwsOutcome{}
	reason := ""
	for _, line := range strings.Split(r.stdout, "\n") {
		var ev struct{ Type, Session, Reason, Data string }
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "run/result":
			h.session, reason = ev.Session, ev.Reason
		case "request/header":
			var d struct{ Tools []map[string]any }
			if h.tools == nil && json.Unmarshal([]byte(ev.Data), &d) == nil {
				h.tools = map[string]any{}
				for _, t := range d.Tools {
					if n, _ := t["name"].(string); n != "" {
						h.tools[n] = t
					}
				}
			}
		case "tool/call":
			var d struct {
				CallID string `json:"call_id"`
				Name   string
			}
			if json.Unmarshal([]byte(ev.Data), &d) == nil {
				if byID[d.CallID] == nil {
					byID[d.CallID] = &rwsOutcome{}
				}
				byID[d.CallID].Name, byID[d.CallID].Calls = d.Name, byID[d.CallID].Calls+1
			}
		case "tool/result":
			var d struct {
				CallID  string `json:"call_id"`
				Message struct {
					Blocks []struct {
						ToolResult *struct {
							IsError bool `json:"is_error"`
							Parts   []struct{ Text *struct{ Text string } }
						} `json:"tool_result"`
					}
				}
			}
			if json.Unmarshal([]byte(ev.Data), &d) != nil || byID[d.CallID] == nil {
				continue
			}
			for _, bl := range d.Message.Blocks {
				if tr := bl.ToolResult; tr != nil {
					byID[d.CallID].IsError = tr.IsError
					for _, p := range tr.Parts {
						if p.Text != nil {
							byID[d.CallID].Text += p.Text.Text
						}
					}
				}
			}
		}
	}
	if r.code != 0 || reason != "completed" {
		return h, fmt.Errorf("headless dsh over %s: exit %d, %q\n%s", w.ws, r.code, reason, r.stderr)
	}
	for i := range calls {
		o := byID[fmt.Sprintf("rws-%d", i+1)]
		if o == nil {
			return h, fmt.Errorf("session %s: scripted call %d (%s) did not run", h.session, i+1, calls[i].Name)
		}
		h.outs = append(h.outs, o)
	}
	s.note("headless session %s over %s ran %d scripted calls", h.session, w.ws, len(calls))
	return h, nil
}

// runWS is a fresh, empty workspace under the account's dsh-run.
func (s *rwsState) runWS(name string) (string, error) {
	ws := filepath.Join(s.acct, "dsh-run", name)
	return ws, os.MkdirAll(ws, 0o700)
}

// locks is the run's mutation lock directory on the account.
func (s *rwsState) locks() string { return rwsRemotePath(s.acct) + "/dsh-run/locks" }

// pinnedEnv reaches the account through OpenSSH, with extra switches for the
// cutter.
func (s *rwsState) pinnedEnv(extra ...string) []string {
	return append(slices.Clone(s.sshEnv), extra...)
}

// legSandbox6 is DH-E-SANDBOX-6: OpenSSH refuses the account behind a host key
// known_hosts does not hold; dsh checks the helper pinned to its receipt,
// refuses a replaced one, reinstalls; then a headless write whose ssh child is
// cut mid-body is ssh/outcome-unknown and run once, the next write lands on a
// fresh helper, the cut file is absent or whole, and the killed instance left
// a clean receipt. Every ssh child dsh started ran batch mode with strict host
// keys.
func (s *rwsState) legSandbox6() error {
	check := func(env []string) rwsRun {
		return rwsDshRun(s.ctx, env, "--home", s.batchHome, "ssh", "check", "--ssh", rwsTestBin, "--json", "scratch")
	}
	if r := check(s.sshd.env(s.sshd.untrusted)); r.code == 0 || !strings.Contains(r.stdout+r.stderr, string(ssh.ReasonConnectFailed)) || !strings.Contains(r.stdout+r.stderr, "Host key verification failed") {
		return fmt.Errorf("check against an untrusted host key: exit %d, want %s quoting OpenSSH's host key refusal\n%s%s", r.code, ssh.ReasonConnectFailed, r.stdout, r.stderr)
	}
	s.note("OpenSSH refused the account behind an unknown host key: %s, Host key verification failed", ssh.ReasonConnectFailed)
	var ok struct {
		Receipt  install.Receipt `json:"receipt"`
		Instance string          `json:"instance"`
	}
	if r := check(s.sshEnv); r.code != 0 || json.Unmarshal([]byte(r.stdout), &ok) != nil || ok.Instance == "" || ok.Receipt.Digest != s.helperDigest {
		return fmt.Errorf("dsh ssh check after install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	helper := filepath.Join(s.acct, filepath.FromSlash(rwsHelperPath))
	f, err := os.OpenFile(helper, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString("replaced")
	if cerr := f.Close(); err != nil || cerr != nil {
		return errors.Join(err, cerr)
	}
	if r := check(s.sshEnv); r.code == 0 || !strings.Contains(r.stdout+r.stderr, string(ssh.ReasonHelperMismatch)) {
		return fmt.Errorf("check of a replaced helper (digest %s): exit %d, want %s\n%s%s", s.digestOnHost(), r.code, ssh.ReasonHelperMismatch, r.stdout, r.stderr)
	}
	if _, err := s.install(); err != nil {
		return err
	}
	if r := check(s.sshEnv); r.code != 0 {
		return fmt.Errorf("check after reinstall: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	s.note("pinned check answered as %s; a replaced helper failed %s; reinstalled", ok.Instance, ssh.ReasonHelperMismatch)

	ws, err := s.runWS("sandbox6-ws")
	if err != nil {
		return err
	}
	big, after := filepath.Join(ws, "big.txt"), filepath.Join(ws, "after.txt")
	cut, err := s.mkdir("cut-sandbox6")
	if err != nil {
		return err
	}
	bigContent := strings.Repeat("0123456789abcde\n", rwsSandbox6Payload/16)
	h, err := s.headless(rwsWorld{remote: true, ws: ws, files: true}, s.pinnedEnv(rwsCutEnv+"="+cut), []rwsCall{
		{"write", map[string]any{"file_path": big, "content": bigContent}},
		{"write", map[string]any{"file_path": after, "content": "after the cut\n"}},
	})
	if err != nil {
		return err
	}
	if err := rwsCutHappened(cut); err != nil {
		return err
	}
	if o := h.outs[0]; !o.IsError || !strings.Contains(o.Text, "outcome-unknown") || o.Calls != 1 {
		return fmt.Errorf("the cut write: error %t, %d calls: %.300s; want ssh/outcome-unknown, run once", o.IsError, o.Calls, o.Text)
	}
	if o := h.outs[1]; o.IsError {
		return fmt.Errorf("the write after the cut failed; the connection was not reacquired: %.300s", o.Text)
	}
	if b, err := os.ReadFile(after); err != nil || string(b) != "after the cut\n" {
		return fmt.Errorf("after.txt holds %q, %v", b, err)
	}
	if b, err := os.ReadFile(big); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the cut file: %w", err)
	} else if err == nil && string(b) != bigContent {
		got, want := sha256.Sum256(b), sha256.Sum256([]byte(bigContent))
		return fmt.Errorf("the cut file is torn: %d bytes sha256 %x, want absent or the %d bytes sent (sha256 %x)", len(b), got, len(bigContent), want)
	}
	if err := s.killedReceipt(cut); err != nil {
		return err
	}
	return rwsStrictArgv(cut)
}

// digestOnHost is the digest of the helper file on the account, which the
// helper reports in its hello as it hashes itself.
func (s *rwsState) digestOnHost() string {
	d, _ := ssh.FileDigest(filepath.Join(s.acct, filepath.FromSlash(rwsHelperPath)))
	return d
}

var (
	rwsHelloInstance = regexp.MustCompile(`"instance":"([^"]+)"`)
	rwsHelloLost     = regexp.MustCompile(`"lost":(\[[^\]]*\])`)
)

func rwsCutHappened(dir string) error {
	how, err := os.ReadFile(filepath.Join(dir, "cut"))
	if err != nil {
		return fmt.Errorf("the first ssh child was not cut: %v", err)
	}
	if !strings.Contains(string(how), fmt.Sprintf("handed %d bytes", rwsCutAt)) {
		return fmt.Errorf("the cut came early: %s", how)
	}
	return nil
}

// killedReceipt correlates the cut helper (its hello in out.1) with its
// cleanup receipt: reported lost to a later hello, or still in receipts.
func (s *rwsState) killedReceipt(dir string) error {
	first, _ := os.ReadFile(filepath.Join(dir, "out.1"))
	m := rwsHelloInstance.FindSubmatch(first)
	if m == nil {
		return fmt.Errorf("no hello in what the cut ssh child carried (%d bytes)", len(first))
	}
	killed := string(m[1])
	type receipt struct {
		Instance string `json:"instance"`
		Why      string `json:"why"`
		Stopped  int    `json:"stopped"`
		Clean    bool   `json:"clean"`
	}
	var found *receipt
	fresh := ""
	for n := 2; ; n++ {
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("out.%d", n)))
		if err != nil {
			break
		}
		if m := rwsHelloInstance.FindSubmatch(data); m != nil && fresh == "" {
			fresh = string(m[1])
		}
		for _, l := range rwsHelloLost.FindAllSubmatch(data, -1) {
			var lost []receipt
			_ = json.Unmarshal(l[1], &lost)
			for i := range lost {
				if lost[i].Instance == killed {
					found = &lost[i]
				}
			}
		}
	}
	if fresh == "" || fresh == killed {
		return fmt.Errorf("the call after the cut answered as instance %q, want a fresh one (cut %s)", fresh, killed)
	}
	for deadline := time.Now().Add(time.Minute); found == nil; time.Sleep(200 * time.Millisecond) {
		files, _ := filepath.Glob(filepath.Join(s.acct, ".dsh", "bin", "receipts", "*"))
		for _, f := range files {
			var r receipt
			if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &r) == nil && r.Instance == killed {
				found = &r
			}
		}
		if found == nil && time.Now().After(deadline) {
			return fmt.Errorf("no cleanup receipt of the cut instance %s", killed)
		}
	}
	if found.Why != "channel-ended" || !found.Clean || found.Stopped != 0 {
		return fmt.Errorf("the cut instance's receipt %+v, want why channel-ended, clean, nothing stopped", *found)
	}
	s.note("cut instance %s left receipt %+v; the next call answered as %s", killed, *found, fresh)
	return nil
}

// rwsStrictArgv checks every ssh child dsh started ran in batch mode with
// strict host keys, the options under which OpenSSH refused the untrusted key.
func rwsStrictArgv(dir string) error {
	files, _ := filepath.Glob(filepath.Join(dir, "argv.*"))
	if len(files) < 2 {
		return fmt.Errorf("%d ssh children recorded, want the cut one and a fresh one", len(files))
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		argv := strings.Split(string(b), "\n")
		if !slices.Contains(argv, "BatchMode=yes") || !slices.Contains(argv, "StrictHostKeyChecking=yes") {
			return fmt.Errorf("ssh child %s ran %q, want BatchMode=yes and StrictHostKeyChecking=yes", filepath.Base(f), argv)
		}
	}
	return nil
}

// rwsFS5Calls are the DH-E-FS-5 scripted file-tool calls on workspace ws.
func rwsFS5Calls(ws string) []rwsCall {
	a, b := filepath.Join(ws, "a.txt"), filepath.Join(ws, "sub", "b.txt")
	patch := "*** Begin Patch\n*** Update File: " + a + "\n@@\n-alpha\n+delta\n*** Add File: " + b + "\n+bravo\n*** End Patch\n"
	return []rwsCall{
		{"write", map[string]any{"file_path": a, "content": "alpha\nbeta\n"}},
		{"read", map[string]any{"file_path": a, "offset": 1, "limit": 1}},
		{"edit", map[string]any{"file_path": a, "old_string": "beta", "new_string": "gamma"}},
		{"apply_patch", map[string]any{"input": patch}},
		{"glob", map[string]any{"pattern": "**/*.txt", "path": ws}},
		{"grep", map[string]any{"pattern": "gam+a", "path": ws}},
	}
}

// rwsJSON decodes the JSON value a result starts with; the shell tool's result
// is that value followed by plain lines (confinement, owner, limits).
func rwsJSON(text string, v any) error {
	return json.NewDecoder(strings.NewReader(text)).Decode(v)
}

// rwsShape is the structure of a result, its keys and value kinds, with no
// values: paths and digests that differ between worlds do not count.
func rwsShape(text string) any {
	var v any
	if rwsJSON(text, &v) != nil {
		return "text"
	}
	var shape func(v any) any
	shape = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			m := map[string]any{}
			for k, e := range x {
				m[k] = shape(e)
			}
			return m
		case []any:
			if len(x) == 0 {
				return []any{}
			}
			return []any{shape(x[0])}
		default:
			return fmt.Sprintf("%T", x)
		}
	}
	return shape(v)
}

// legFS5 is DH-E-FS-5: the same scripted file-tool calls in a local-world and
// a remote-world session give the same tool schemas, result shapes and files;
// the fs.FS conformance suite passes over fs.ssh on the account; and an edit
// whose ssh child is cut mid-write is outcome-unknown, run once, and leaves
// the file old or new, never torn, as the next read shows.
func (s *rwsState) legFS5() error {
	lws := filepath.Join(s.tmp, "fs5-local-ws")
	local, err := s.headless(rwsWorld{ws: lws, files: true}, nil, rwsFS5Calls(lws))
	if err != nil {
		return err
	}
	rws, err := s.runWS("fs5-ws")
	if err != nil {
		return err
	}
	remote, err := s.headless(rwsWorld{remote: true, ws: rws, files: true}, s.pinnedEnv(), rwsFS5Calls(rws))
	if err != nil {
		return err
	}
	var diffs []string
	for _, name := range []string{"write", "read", "edit", "apply_patch", "glob", "grep"} {
		if local.tools[name] == nil || !reflect.DeepEqual(local.tools[name], remote.tools[name]) {
			diffs = append(diffs, fmt.Sprintf("the %s tool sent to the model differs:\nlocal  %v\nremote %v", name, local.tools[name], remote.tools[name]))
		}
	}
	for i, l := range local.outs {
		r := remote.outs[i]
		if l.Name != r.Name || l.IsError || r.IsError || !reflect.DeepEqual(rwsShape(l.Text), rwsShape(r.Text)) {
			diffs = append(diffs, fmt.Sprintf("call %d (%s) differs:\nlocal  error %t %.300s\nremote error %t %.300s", i+1, l.Name, l.IsError, l.Text, r.IsError, r.Text))
		}
	}
	for _, rel := range []string{"a.txt", filepath.Join("sub", "b.txt")} {
		want, err := os.ReadFile(filepath.Join(lws, rel))
		got, rerr := os.ReadFile(filepath.Join(rws, rel))
		if err != nil || rerr != nil || !bytes.Equal(got, want) {
			diffs = append(diffs, fmt.Sprintf("%s: local %q (%v), remote %q (%v)", rel, want, err, got, rerr))
		}
	}
	if len(diffs) > 0 {
		return errors.New(strings.Join(diffs, "\n"))
	}
	s.note("6 file-tool calls matched the local world in schema, result shape and files")

	if err := s.fs5Conformance(); err != nil {
		return err
	}
	return s.fs5CutEdit()
}

// fs5Conformance runs the fs.FS conformance suite (DH-T-FS-8) over fs.ssh on
// the account, each subtest over its own connection and directory.
func (s *rwsState) fs5Conformance() error {
	root, err := s.runWS("fstest")
	if err != nil {
		return err
	}
	var symlink func(target, link string) error
	if probe := filepath.Join(root, "probe"); os.Symlink(root, probe) == nil {
		_ = os.Remove(probe)
		symlink = os.Symlink
	}
	n := 0
	passed := rwsT.Run("DH-E-FS-5 fstest over fs.ssh", func(t *testing.T) {
		fstest.Run(t, func(st *testing.T) fstest.Subject {
			n++
			base := filepath.Join(root, fmt.Sprintf("%03d", n))
			if err := os.MkdirAll(base, 0o700); err != nil {
				st.Fatal(err)
			}
			c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: s.helperPath, HelperDigest: s.helperDigest, Workspace: base,
				Locks: s.locks(), Program: rwsTestBin, Env: s.pinnedEnv(), Lease: 5 * time.Second}, nil)
			if err != nil {
				st.Fatal(err)
			}
			st.Cleanup(func() { _ = c.Close(context.Background()) })
			return fstest.Subject{FS: remotefs.New(c), Base: func(*testing.T) string { return base }, Symlink: symlink}
		})
	})
	if !passed {
		return fmt.Errorf("fs.ssh failed the conformance suite on the account (%d subtests; see the test log)", n)
	}
	s.note("the fstest suite passed over fs.ssh in %d subtests (symlinks %t)", n, symlink != nil)
	return nil
}

// fs5CutEdit is the leg's interrupted edit of a large remote file.
func (s *rwsState) fs5CutEdit() error {
	dir, err := s.runWS("fs5-big")
	if err != nil {
		return err
	}
	big := filepath.Join(dir, "big.txt")
	body := "MARK-OLD\n" + strings.Repeat("0123456789abcdef\n", rwsFS5BigSize/17+1)[:rwsFS5BigSize-9]
	if err := os.WriteFile(big, []byte(body), 0o600); err != nil {
		return err
	}
	ws, err := s.runWS("fs5-cut-ws")
	if err != nil {
		return err
	}
	cut, err := s.mkdir("cut-fs5")
	if err != nil {
		return err
	}
	h, err := s.headless(rwsWorld{remote: true, ws: ws, files: true}, s.pinnedEnv(rwsCutEnv+"="+cut), []rwsCall{
		{"edit", map[string]any{"file_path": big, "old_string": "MARK-OLD", "new_string": "MARK-NEW"}},
		{"read", map[string]any{"file_path": big, "limit": 1}},
	})
	if err != nil {
		return err
	}
	if err := rwsCutHappened(cut); err != nil {
		return err
	}
	if e := h.outs[0]; !e.IsError || !strings.Contains(e.Text, "outcome-unknown") || e.Calls != 1 {
		return fmt.Errorf("the cut edit: error %t, %d calls: %.300s; want ssh/outcome-unknown, run once", e.IsError, e.Calls, e.Text)
	}
	got, err := os.ReadFile(big)
	head, _, _ := strings.Cut(string(got), "\n")
	if err != nil || (head != "MARK-OLD" && head != "MARK-NEW") || len(got) != rwsFS5BigSize {
		return fmt.Errorf("the large file after the cut is torn: starts %q, %d bytes, %v", head, len(got), err)
	}
	other := map[string]string{"MARK-OLD": "MARK-NEW", "MARK-NEW": "MARK-OLD"}[head]
	if r := h.outs[1]; r.IsError || !strings.Contains(r.Text, head) || strings.Contains(r.Text, other) {
		return fmt.Errorf("the read after the cut does not show the host's %s: error %t: %.300s", head, r.IsError, r.Text)
	}
	s.note("after the cut edit the file starts %s, as the next read showed", head)
	return nil
}

// legStorage4 is DH-E-STORAGE-4: a remote command printing 2,080,000 bytes
// through the bash tool on shellexec.ssh keeps a tail and names a spill id,
// not a path of this machine; the whole stdout reads back through spill_read's
// Read over the home's spill store for that session, and another session gets
// spill/not-owner.
func (s *rwsState) legStorage4() error {
	ws, err := s.runWS("storage4-ws")
	if err != nil {
		return err
	}
	h, err := s.headless(rwsWorld{remote: true, ws: ws, shell: true, spill: true}, s.pinnedEnv(), []rwsCall{
		{"bash", map[string]any{"command": rwsStorage4Command}},
	})
	if err != nil {
		return err
	}
	o := h.outs[0]
	var res struct {
		ExitCode int `json:"exit_code"`
		Stdout   struct {
			Tail      string
			Bytes     int64
			Truncated bool
			Spill     *struct {
				ID    string
				Bytes int64
			}
		}
	}
	if o.IsError || rwsJSON(o.Text, &res) != nil || res.ExitCode != 0 {
		return fmt.Errorf("the remote command: error %t: %.400s", o.IsError, o.Text)
	}
	last := fmt.Sprintf("line %07d\n", rwsStorage4Lines)
	if res.Stdout.Bytes != rwsStorage4Lines*13 || !res.Stdout.Truncated || !strings.HasSuffix(res.Stdout.Tail, last) || strings.Contains(res.Stdout.Tail, "line 0010000") {
		return fmt.Errorf("the shell result keeps %d bytes (truncated %t), want the tail of %d: %.200s", res.Stdout.Bytes, res.Stdout.Truncated, rwsStorage4Lines*13, o.Text)
	}
	sp := res.Stdout.Spill
	if sp == nil || sp.Bytes != res.Stdout.Bytes || !strings.Contains(sp.ID, "/") || filepath.IsAbs(sp.ID) || strings.HasPrefix(sp.ID, "/") || strings.Contains(sp.ID, s.batchHome) {
		return fmt.Errorf("the stdout spill %+v is not a spill id of the whole stdout", sp)
	}
	store, err := spilllocal.New(home.New(s.batchHome), spilllocal.DefaultConfig)
	if err != nil {
		return err
	}
	line, err := spilltool.Read(s.ctx, store, h.session, spilltool.In{Ref: sp.ID, Pattern: "^line 0010000$"}, 0)
	if err != nil || !strings.Contains(line, ":line 0010000") || strings.Contains(line, "line 0010001") {
		return fmt.Errorf("spill_read of %s for session %s: %q, %v; want line 10,000", sp.ID, h.session, line, err)
	}
	if _, err := spilltool.Read(s.ctx, store, "ses_another", spilltool.In{Ref: sp.ID}, 0); !herr.Has(err, spill.ReasonNotOwner) {
		return fmt.Errorf("another session's spill_read of %s: %v, want %s", sp.ID, err, spill.ReasonNotOwner)
	}
	s.note("2,080,000 remote bytes spilled as %s; line 10,000 read back as %q; another session got %s", sp.ID, strings.TrimSpace(line), spill.ReasonNotOwner)
	return nil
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

// evidenceLogged prints each leg's evidence: headless sessions and tool
// outcomes in the ephemeral mode, the scenario tests' evidence lines in the
// provided one. A leg with none did not run.
func (s *rwsState) evidenceLogged() error {
	var none []string
	for _, id := range rwsBatchIDs {
		if len(s.evidence[id]) == 0 {
			none = append(none, id)
		}
		for _, e := range s.evidence[id] {
			fmt.Printf("    evidence %s: %s\n", id, e)
		}
	}
	if len(none) > 0 {
		return fmt.Errorf("no evidence logged for %s", strings.Join(none, ", "))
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
	return rwsExec(ctx, rwsDsh, env, args...)
}

func rwsExec(ctx context.Context, bin string, env []string, args ...string) rwsRun {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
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
	s.host = host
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
		"--home", s.home, "ssh", "install", "--ssh", rwsFake, "--path", path, "--binary", build, s.host)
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
	r := rwsDshRun(s.ctx, fakessh.Options{Root: s.remoteRoot, Digest: s.digest}.Env(), "--home", s.home, "ssh", "check", "--ssh", rwsFake, "--json", s.host)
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
		if s.sshd != nil {
			s.sshd.Close()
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
	ctx.Step(`^each of them logged the evidence its verdict rests on$`, s.evidenceLogged)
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
	rwsDshHook = launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	if rwsTestBin, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	rwsOpenSSHBin, _ = exec.LookPath("ssh") // checked by the scenario that needs it
	rwsT = t
	t.Cleanup(func() { rwsFake, rwsFakeDir, rwsDsh, rwsDshHook, rwsOpenSSHBin, rwsT = "", "", "", "", "", nil })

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
