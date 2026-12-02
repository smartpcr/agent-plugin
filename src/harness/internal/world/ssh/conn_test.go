package ssh_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
)

// world is one fake remote: the fake ssh, a workspace and a record file.
type world struct {
	fake, ws, rec string
}

// fake is the package's one build of the fake ssh.
var fake string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakessh")
	if err != nil {
		panic(err)
	}
	if fake, err = fakessh.BuildTo(dir); err != nil {
		_ = os.RemoveAll(dir)
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func newWorld(t *testing.T) world {
	t.Helper()
	return world{fake: fake, ws: t.TempDir(), rec: filepath.Join(t.TempDir(), "record")}
}

func (w world) open(t *testing.T, o fakessh.Options) *ssh.Connection {
	t.Helper()
	o.Record = w.rec
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: w.ws, Program: w.fake, Env: o.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func (w world) file(t *testing.T, name string, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	_, _ = rand.Read(b)
	if err := os.WriteFile(filepath.Join(w.ws, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

func (w world) count(t *testing.T, event string) int {
	n := 0
	for _, l := range fakessh.Records(t, w.rec) {
		if strings.HasPrefix(l, event+" ") {
			n++
		}
	}
	return n
}

// Scenario: yamux streams over the fake ssh.
func TestThreeConcurrentStreams(t *testing.T) {
	w := newWorld(t)
	want := w.file(t, "big.bin", 1<<20)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		var got bytes.Buffer
		if _, err := c.ReadFile(ctx, "big.bin", &got); err != nil {
			errs <- err
		} else if !bytes.Equal(got.Bytes(), want) {
			errs <- herr.Newf("test/bytes", "read %d bytes, want the %d written", got.Len(), len(want))
		}
	}()
	go func() {
		defer wg.Done()
		var out bytes.Buffer
		r, err := c.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-echo"}, Stdin: []byte("ok\nexit\n")}, &out)
		if err != nil {
			errs <- err
		} else if r.ExitCode != 0 || out.String() != "echo: ok\r\nbye\r\n" {
			errs <- herr.Newf("test/run", "exit %d, output %q", r.ExitCode, out.String())
		}
	}()
	go func() {
		defer wg.Done()
		errs <- terminal(ctx, c, w.fake)
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if c.State() != ssh.StateClosed {
		t.Fatalf("state %s, want closed", c.State())
	}
	if s, e := w.count(t, "start"), w.count(t, "exit"); s != 1 || e != 1 {
		t.Fatalf("record %q: want one start and one exit", fakessh.Records(t, w.rec))
	}
	if _, err := c.ReadFile(ctx, "big.bin", &bytes.Buffer{}); !herr.Has(err, ssh.ReasonClosed) {
		t.Fatalf("read after close: %v, want %s", err, ssh.ReasonClosed)
	}
}

// terminal types a line into the remote echo program and waits for its answer.
func terminal(ctx context.Context, c *ssh.Connection, fake string) error {
	term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: []string{fake, "fake-echo"}, Cols: 80, Rows: 24})
	if err != nil {
		return err
	}
	defer term.Close()
	// Sent at once: the helper holds a size that arrives before the terminal.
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
			return herr.Wrap("test/terminal", err, "terminal output so far: "+seen.String())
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
		return herr.Newf("test/terminal", "the terminal program exited %d", code)
	}
	return nil
}

// Scenario: Connection loss is typed.
func TestConnectionLossIsTyped(t *testing.T) {
	w := newWorld(t)
	w.file(t, "big.bin", 1<<20)
	small := w.file(t, "small.txt", 100)
	c := w.open(t, fakessh.Options{ExitAfter: 64 << 10})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	_, err := c.ReadFile(ctx, "big.bin", &bytes.Buffer{})
	if !herr.Has(err, ssh.ReasonConnectionLost) || herr.Has(err, ssh.ReasonOutcomeUnknown) {
		t.Fatalf("read across the cut: %v, want %s", err, ssh.ReasonConnectionLost)
	}
	var got bytes.Buffer
	if _, err := c.ReadFile(ctx, "small.txt", &got); err != nil {
		t.Fatalf("read after reconnect: %v", err)
	}
	if !bytes.Equal(got.Bytes(), small) {
		t.Fatal("the reconnected read returned other bytes")
	}
	if c.Dials() != 2 || w.count(t, "start") != 2 || w.count(t, "cut") != 1 {
		t.Fatalf("dials %d, record %q: want a fresh helper after the cut", c.Dials(), fakessh.Records(t, w.rec))
	}
}

// A program running when the connection drops has an unknown outcome.
func TestRunAcrossLossIsOutcomeUnknown(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{ExitAfter: 16 << 10})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	in := strings.Repeat(strings.Repeat("x", 100)+"\n", 2000) + "exit\n"
	_, err := c.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-echo"}, Stdin: []byte(in)}, &bytes.Buffer{})
	if !herr.Has(err, ssh.ReasonOutcomeUnknown) || !herr.Has(err, ssh.ReasonConnectionLost) {
		t.Fatalf("run across the cut: %v, want %s over %s", err, ssh.ReasonOutcomeUnknown, ssh.ReasonConnectionLost)
	}
}

func TestHelperMismatchIsFinal(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{Protocol: ssh.Protocol + 1})
	err := c.Connect(t.Context())
	if !herr.Has(err, ssh.ReasonHelperMismatch) || !strings.Contains(err.Error(), "dsh ssh install") {
		t.Fatalf("connect: %v, want %s naming dsh ssh install", err, ssh.ReasonHelperMismatch)
	}
	if c.Dials() != 1 {
		t.Fatalf("dials %d: a mismatch is not retried", c.Dials())
	}
}

func TestSSHFailureQuotesStderr(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{Refuse: "Host key verification failed."})
	err := c.Connect(t.Context())
	if !herr.Has(err, ssh.ReasonConnectFailed) || !strings.Contains(err.Error(), "Host key verification failed.") {
		t.Fatalf("connect: %v, want %s quoting ssh", err, ssh.ReasonConnectFailed)
	}
	if c.Dials() != ssh.DefaultReconnect {
		t.Fatalf("dials %d, want %d", c.Dials(), ssh.DefaultReconnect)
	}
}

func TestMissingSSHIsUnavailable(t *testing.T) {
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh", Program: filepath.Join(t.TempDir(), "no-ssh")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(t.Context()); !herr.Has(err, ssh.ReasonUnavailable) {
		t.Fatalf("connect: %v, want %s", err, ssh.ReasonUnavailable)
	}
}

func TestArgvRefusesSharingAndQuotesTheHelper(t *testing.T) {
	argv := ssh.Argv(ssh.Config{Host: "box", HelperPath: "/opt/it's/dsh", Workspace: "/w"})
	line := strings.Join(argv, " ")
	for _, want := range []string{"BatchMode=yes", "StrictHostKeyChecking=yes", "ControlMaster=no", "ControlPath=none", "ForwardAgent=no", "-- box"} {
		if !strings.Contains(line, want) {
			t.Errorf("argv %q lacks %q", line, want)
		}
	}
	if got := argv[len(argv)-1]; got != `'/opt/it'\''s/dsh' ssh-helper --protocol 1 --workspace '/w'` {
		t.Errorf("remote command %q", got)
	}
	if _, err := ssh.Open(ssh.Config{Host: "-oProxyCommand=x", HelperPath: "/h"}, nil); !herr.Has(err, ssh.ReasonBadConfig) {
		t.Errorf("an option as host: %v, want %s", err, ssh.ReasonBadConfig)
	}
}
