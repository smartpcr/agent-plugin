package ssh_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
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
	return w.openTold(t, o, nil)
}

// openTold is open with the connection's state changes told to onState.
func (w world) openTold(t *testing.T, o fakessh.Options, onState func(ssh.State, error)) *ssh.Connection {
	t.Helper()
	o.Record = w.rec
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: w.ws, Program: w.fake, Env: o.Env(), Lease: 5 * time.Second}, onState)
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
		r, err := c.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-echo"}, Unbounded: true, Stdin: []byte("ok\nexit\n")}, &out)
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
	term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: []string{fake, "fake-echo"}, Unbounded: true, Cols: 80, Rows: 24})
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
	_, err := c.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-echo"}, Unbounded: true, Stdin: []byte(in)}, &bytes.Buffer{})
	if !herr.Has(err, ssh.ReasonOutcomeUnknown) || !herr.Has(err, ssh.ReasonConnectionLost) {
		t.Fatalf("run across the cut: %v, want %s over %s", err, ssh.ReasonOutcomeUnknown, ssh.ReasonConnectionLost)
	}
}

// A run whose program exits while a descendant it started (its stdio
// redirected, SIGTERM ignored) keeps going is reported only once the helper has
// stopped that descendant too: the reply means the whole tree is gone.
//
// The descendant appends its count rather than rewriting the file: the stop
// kills it at any instruction, and a kill between a rewrite's truncation and
// its write would leave the file empty, which says nothing about whether the
// descendant still runs. The program says "started" only once the descendant
// has written, so the count is never empty when the run is reported.
func TestARunIsReportedOnlyOnceItsWholeTreeIsGone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /bin/sh on the remote host")
	}
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	count := filepath.Join(w.ws, "count")
	script := "(trap '' TERM; i=0; while :; do i=$((i+1)); echo $i >> " + count + "; sleep 0.02; done) </dev/null >/dev/null 2>&1 & " +
		"while [ ! -s " + count + " ]; do sleep 0.01; done; echo started"
	var out bytes.Buffer
	r, err := c.Run(ctx, ssh.RunParams{Argv: []string{"/bin/sh", "-c", script}, Unbounded: true}, &out)
	if err != nil || r.ExitCode != 0 || !strings.Contains(out.String(), "started") {
		t.Fatalf("the run: %+v, %v, output %q", r, err, out.String())
	}
	before, _ := os.ReadFile(count)
	if len(before) == 0 {
		t.Fatal("the descendant's count is empty after the program saw it written")
	}
	time.Sleep(300 * time.Millisecond)
	if after, _ := os.ReadFile(count); !bytes.Equal(before, after) {
		t.Fatalf("the descendant still runs after the run was reported: %q then %q", before, after)
	}
}

// A start the host did not mark unbounded is confined by the helper on its
// own host under the call's bounds, or refused; it never runs wider. Bounds
// with no mode or no write root inside the workspace are refused before
// anything runs. Off Linux the helper has no confining chain and refuses with
// sandbox/unavailable; on Linux the start is confined (a write outside its
// root fails, one inside lands) or, with no backend passing its probe here,
// refused the same way. An unbounded start runs reported unconfined.
func TestABoundedProgramStartIsConfinedOrRefused(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out bytes.Buffer
	echo := []string{w.fake, "fake-echo"}
	if _, err := c.Run(ctx, ssh.RunParams{Argv: echo, Stdin: []byte("ok\nexit\n")}, &out); !herr.Has(err, sandbox.CodeInvalidMode) || out.Len() != 0 {
		t.Fatalf("a run with no bounds: %v, output %q; want %s and no output", err, out.String(), sandbox.CodeInvalidMode)
	}
	other := t.TempDir()
	outside := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{other}}
	if _, err := c.Run(ctx, ssh.RunParams{Argv: echo, Bounds: outside, Stdin: []byte("ok\nexit\n")}, &out); !herr.Has(err, wfs.CodeSandboxDenied) || out.Len() != 0 {
		t.Fatalf("a run rooted outside the workspace: %v, output %q; want %s and no output", err, out.String(), wfs.CodeSandboxDenied)
	}
	in := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{w.ws}}
	term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: echo, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := term.Wait(ctx); !herr.Has(err, sandbox.CodeInvalidMode) {
		t.Fatalf("a terminal with no bounds: %v, want %s", err, sandbox.CodeInvalidMode)
	}
	if runtime.GOOS != "linux" {
		if _, err := c.Run(ctx, ssh.RunParams{Argv: echo, Bounds: in, Stdin: []byte("ok\nexit\n")}, &out); !herr.Has(err, sandbox.CodeUnavailable) || out.Len() != 0 {
			t.Fatalf("a bounded run off Linux: %v, output %q; want %s and no output", err, out.String(), sandbox.CodeUnavailable)
		}
	} else {
		script := "echo in > " + filepath.Join(w.ws, "in") + "; echo out > " + filepath.Join(other, "out")
		r, err := c.Run(ctx, ssh.RunParams{Argv: []string{"/bin/sh", "-c", script}, Bounds: in}, &out)
		switch {
		case herr.Has(err, sandbox.CodeUnavailable):
			t.Logf("no confining backend passed its probe on this host: %v", err)
		case err != nil:
			t.Fatalf("a bounded run: %v", err)
		case r.Confinement.State != sandbox.StateFull && r.Confinement.State != sandbox.StatePartial:
			t.Fatalf("a bounded run reported %+v, want confined", r.Confinement)
		default:
			t.Logf("confined by the helper: %+v", r.Confinement)
			if _, err := os.Stat(filepath.Join(w.ws, "in")); err != nil {
				t.Fatalf("the write inside the root: %v", err)
			}
			if _, err := os.Stat(filepath.Join(other, "out")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the confined program wrote outside its root (%v); output %q", err, out.String())
			}
		}
	}
	out.Reset()
	r, err := c.Run(ctx, ssh.RunParams{Argv: echo, Unbounded: true, Stdin: []byte("ok\nexit\n")}, &out)
	if err != nil || r.ExitCode != 0 || r.Confinement.State != sandbox.StateUnconfined {
		t.Fatalf("an unbounded run: %+v, %v; want exit 0 reported unconfined", r, err)
	}
}

func TestABoundedStartKeepsItsEnforcementRequirement(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out bytes.Buffer
	mark := filepath.Join(w.ws, "ran")
	argv := []string{"/bin/sh", "-c", "echo x > " + mark}
	if runtime.GOOS != "linux" {
		argv = []string{w.fake, "fake-echo"}
	}
	full := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{w.ws}, Require: string(sandbox.RequireFull)}
	unbounded := ssh.Bounds{Require: string(sandbox.RequireFull)}
	if _, err := c.Run(ctx, ssh.RunParams{Argv: argv, Unbounded: true, Bounds: unbounded}, &out); !herr.Has(err, sandbox.CodeEnforcementInsufficient) {
		t.Fatalf("an unbounded run requiring full enforcement: %v, want %s", err, sandbox.CodeEnforcementInsufficient)
	}
	if _, err := c.Run(ctx, ssh.RunParams{Argv: argv, Bounds: ssh.Bounds{Mode: string(sandbox.ReadOnly), Require: "most"}}, &out); !herr.Has(err, ssh.ReasonProtocol) {
		t.Fatalf("an unknown requirement: %v, want %s", err, ssh.ReasonProtocol)
	}
	r, err := c.Run(ctx, ssh.RunParams{Argv: argv, Bounds: full}, &out)
	switch {
	case runtime.GOOS != "linux" || herr.Has(err, sandbox.CodeUnavailable):
		if !herr.Has(err, sandbox.CodeUnavailable) {
			t.Fatalf("a run requiring full enforcement with no backend: %v, want %s", err, sandbox.CodeUnavailable)
		}
	case herr.Has(err, sandbox.CodeEnforcementInsufficient):
		t.Logf("partial backend refused a full requirement: %v", err)
	case err != nil:
		t.Fatalf("a run requiring full enforcement: %v", err)
	case r.Confinement.State != sandbox.StateFull:
		t.Fatalf("a run requiring full enforcement ran %+v", r.Confinement)
	}
	if err != nil {
		if _, serr := os.Stat(mark); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("a refused run ran (%v)", serr)
		}
	}
	term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: argv, Cols: 80, Rows: 24, Bounds: full})
	if err == nil {
		_, err = term.Wait(ctx)
	}
	if want := r.Confinement.State == sandbox.StateFull; want != (err == nil) {
		t.Fatalf("a terminal requiring full enforcement: %v, run reported %+v", err, r.Confinement)
	}
}

func TestABoundedStartRefusesALinkedRoot(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if runtime.GOOS != "linux" {
		t.Skip("bounded programs are confined only by a Linux helper")
	}
	private, outside := filepath.Join(w.ws, "private"), t.TempDir()
	if err := os.Mkdir(private, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"sibling": private, "outside": outside} {
		allowed := filepath.Join(w.ws, "allowed-"+name)
		if err := os.Symlink(target, allowed); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
		for _, root := range []string{allowed, filepath.Join(allowed, "sub")} {
			b := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{root}}
			argv := []string{"/bin/sh", "-c", "echo x > " + filepath.Join(target, "leak")}
			var out bytes.Buffer
			if _, err := c.Run(ctx, ssh.RunParams{Argv: argv, Bounds: b}, &out); !herr.Has(err, wfs.CodeSandboxDenied) {
				t.Fatalf("%s: a run granted %s: %v, want %s", name, root, err, wfs.CodeSandboxDenied)
			}
			term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: argv, Cols: 80, Rows: 24, Bounds: b})
			if err == nil {
				_, err = term.Wait(ctx)
			}
			if !herr.Has(err, wfs.CodeSandboxDenied) {
				t.Fatalf("%s: a terminal granted %s: %v, want %s", name, root, err, wfs.CodeSandboxDenied)
			}
			if _, err := os.Stat(filepath.Join(target, "leak")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: the program wrote through the link (%v)", name, err)
			}
		}
	}
}

// The workspace, or a directory above it, swapped after the helper pinned it
// moves no grant: the start is refused, also for a root equal to the
// workspace, and allowed again once the original is back.
func TestABoundedStartRefusesASwappedWorkspace(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bounded programs are confined only by a Linux helper")
	}
	parent := filepath.Join(t.TempDir(), "parent")
	w := world{fake: fake, ws: filepath.Join(parent, "ws"), rec: filepath.Join(t.TempDir(), "record")}
	if err := os.MkdirAll(filepath.Join(w.ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	start := func(root string) error {
		b := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{root}}
		_, err := c.Run(ctx, ssh.RunParams{Argv: []string{"/bin/true"}, Bounds: b}, io.Discard)
		return err
	}
	if err := start(w.ws); herr.Has(err, sandbox.CodeUnavailable) {
		t.Skipf("no confining backend here: %v", err)
	} else if err != nil {
		t.Fatalf("a bounded start before any swap: %v", err)
	}
	swap := func(dir string, link bool) func() {
		old := dir + ".old"
		if err := os.Rename(dir, old); err != nil {
			t.Fatal(err)
		}
		var err error
		if link {
			err = os.Symlink(old, dir)
		} else {
			err = os.Mkdir(dir, 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(old, dir); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name string
		dir  string
		link bool
	}{{"workspace linked to itself", w.ws, true}, {"workspace replaced", w.ws, false}, {"parent linked to itself", parent, true}} {
		restore := swap(tc.dir, tc.link)
		for _, root := range []string{w.ws, filepath.Join(w.ws, "sub")} {
			if err := start(root); !herr.Has(err, wfs.CodeSandboxDenied) {
				t.Errorf("%s: a start granted %s: %v, want %s", tc.name, root, err, wfs.CodeSandboxDenied)
			}
		}
		restore()
		if err := start(filepath.Join(w.ws, "sub")); err != nil {
			t.Fatalf("%s restored: %v", tc.name, err)
		}
	}
}

// A live confined program could rename a directory below its root; a start
// granted such a directory is refused while it lives (the check could not
// hold until the bind), and allowed once it has ended. Equal roots coexist.
func TestABoundedStartRefusesARootALiveProgramCanMove(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bounded programs are confined only by a Linux helper")
	}
	w := newWorld(t)
	a, b := filepath.Join(w.ws, "a"), filepath.Join(w.ws, "a", "b")
	if err := os.MkdirAll(b, 0o755); err != nil {
		t.Fatal(err)
	}
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	in := func(root string) ssh.Bounds {
		return ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{root}}
	}
	live, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		script := "touch " + filepath.Join(a, "started") + "; exec sleep 30"
		_, err := c.Run(live, ssh.RunParams{Argv: []string{"/bin/sh", "-c", script}, Bounds: in(a)}, io.Discard)
		ended <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(a, "started")); err == nil {
			break
		}
		select {
		case err := <-ended:
			if herr.Has(err, sandbox.CodeUnavailable) {
				t.Skipf("no confining backend here: %v", err)
			}
			t.Fatalf("the live program ended early: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	start := func(root string) error {
		_, err := c.Run(ctx, ssh.RunParams{Argv: []string{"/bin/true"}, Bounds: in(root)}, io.Discard)
		return err
	}
	if err := start(b); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a start below a live program's root: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: []string{"/bin/true"}, Cols: 80, Rows: 24, Bounds: in(b)})
	if err == nil {
		_, err = term.Wait(ctx)
	}
	if !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a terminal below a live program's root: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	if err := start(a); err != nil {
		t.Fatalf("a start with the live program's own root: %v", err)
	}
	stop()
	<-ended
	if err := start(b); err != nil {
		t.Fatalf("a start below the root once the program ended: %v", err)
	}
}

// A live confined program of one helper, rooted at its workspace /outer, could
// rename the workspace of another helper serving /outer/inner: that helper's
// confined start is refused while it lives, and allowed once it has ended.
func TestABoundedStartSeesAnotherHelpersLiveRoot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bounded programs are confined only by a Linux helper")
	}
	outer := newWorld(t)
	inner := world{fake: fake, ws: filepath.Join(outer.ws, "inner"), rec: filepath.Join(t.TempDir(), "record")}
	if err := os.Mkdir(inner.ws, 0o755); err != nil {
		t.Fatal(err)
	}
	co, ci := outer.open(t, fakessh.Options{}), inner.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	in := func(root string) ssh.Bounds {
		return ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{root}}
	}
	live, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		script := "touch " + filepath.Join(outer.ws, "started") + "; exec sleep 30"
		_, err := co.Run(live, ssh.RunParams{Argv: []string{"/bin/sh", "-c", script}, Bounds: in(outer.ws)}, io.Discard)
		ended <- err
	}()
	awaitStarted(t, filepath.Join(outer.ws, "started"), ended)
	start := func() error {
		_, err := ci.Run(ctx, ssh.RunParams{Argv: []string{"/bin/true"}, Bounds: in(inner.ws)}, io.Discard)
		return err
	}
	if err := start(); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a start in a workspace below another helper's live root: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	stop()
	<-ended
	if err := start(); err != nil {
		t.Fatalf("the start once the outer program ended: %v", err)
	}
}

// A start granted both the workspace and a directory inside it does not
// conflict with itself, for a command or a terminal.
func TestABoundedStartMayNameNestedRoots(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bounded programs are confined only by a Linux helper")
	}
	w := newWorld(t)
	sub := filepath.Join(w.ws, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for _, roots := range [][]string{{w.ws, sub}, {sub, w.ws}} {
		b := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: roots}
		argv := []string{"/bin/sh", "-c", "echo x > " + filepath.Join(sub, "f")}
		_, err := c.Run(ctx, ssh.RunParams{Argv: argv, Bounds: b}, io.Discard)
		if herr.Has(err, sandbox.CodeUnavailable) {
			t.Skipf("no confining backend here: %v", err)
		}
		if err != nil {
			t.Fatalf("a run granted %v: %v", roots, err)
		}
		term, err := c.OpenTerminal(ctx, ssh.TermParams{Argv: argv, Cols: 80, Rows: 24, Bounds: b})
		if err == nil {
			_, err = term.Wait(ctx)
		}
		if err != nil {
			t.Fatalf("a terminal granted %v: %v", roots, err)
		}
	}
}

// While a live program shares the outer root, a start granted the workspace and
// a directory in it gets only the outer root from its backend: the inner one,
// unprotected by the locks (equal roots coexist), is never bound by path on its
// own, so swapping it for a link cannot move the grant. The program can still
// write there through the outer root.
func TestANestedRootIsBoundOnlyThroughItsOuterRoot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bounded programs are confined only by a Linux helper")
	}
	w := newWorld(t)
	sub := filepath.Join(w.ws, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	live, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		script := "touch " + filepath.Join(w.ws, "started") + "; exec sleep 30"
		b := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{w.ws}}
		_, err := c.Run(live, ssh.RunParams{Argv: []string{"/bin/sh", "-c", script}, Bounds: b}, io.Discard)
		ended <- err
	}()
	awaitStarted(t, filepath.Join(w.ws, "started"), ended)
	b := ssh.Bounds{Mode: string(sandbox.WorkspaceWrite), Roots: []string{w.ws, sub}}
	script := "echo x > " + filepath.Join(sub, "f") + " && cat /proc/self/mountinfo"
	var out bytes.Buffer
	r, err := c.Run(ctx, ssh.RunParams{Argv: []string{"/bin/sh", "-c", script}, Bounds: b}, &out)
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("a start granted %v beside a live program on %s: %v, exit %d, output %q", b.Roots, w.ws, err, r.ExitCode, out.String())
	}
	if r.Confinement.Backend != "bwrap" {
		t.Skipf("backend %s binds nothing by mount; the mount check needs bubblewrap", r.Confinement.Backend)
	}
	bound := map[string]bool{}
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) > 4 {
			bound[f[4]] = true
		}
	}
	if !bound[w.ws] {
		t.Fatalf("the outer root %s is not bound; mounts:\n%s", w.ws, out.String())
	}
	if bound[sub] {
		t.Fatalf("the inner root %s was bound on its own; mounts:\n%s", sub, out.String())
	}
	stop()
	<-ended
}

// awaitStarted waits for the file mark a live program writes once started.
func awaitStarted(t *testing.T, mark string, ended <-chan error) {
	t.Helper()
	for {
		if _, err := os.Stat(mark); err == nil {
			return
		}
		select {
		case err := <-ended:
			if herr.Has(err, sandbox.CodeUnavailable) {
				t.Skipf("no confining backend here: %v", err)
			}
			t.Fatalf("the live program ended early: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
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
	if got := argv[len(argv)-1]; got != `'/opt/it'\''s/dsh' ssh-helper --protocol 1 --workspace '/w' --receipts '/opt/it'\''s/receipts'` {
		t.Errorf("remote command %q", got)
	}
	if got := ssh.RemoteHelperCommand(ssh.Config{HelperPath: "/h", Locks: "/s's/locks"}); !strings.HasSuffix(got, ` --locks '/s'\''s/locks'`) {
		t.Errorf("remote command with a lock directory %q", got)
	}
	if _, err := ssh.Open(ssh.Config{Host: "-oProxyCommand=x", HelperPath: "/h"}, nil); !herr.Has(err, ssh.ReasonBadConfig) {
		t.Errorf("an option as host: %v, want %s", err, ssh.ReasonBadConfig)
	}
}

// A state callback may call back into the connection: it runs outside its lock.
func TestStateCallbackMayCallTheConnection(t *testing.T) {
	w := newWorld(t)
	var c *ssh.Connection
	var mu sync.Mutex
	var seen []ssh.State
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: w.ws, Program: w.fake, Env: fakessh.Options{Record: w.rec}.Env(), Lease: 5 * time.Second}, func(s ssh.State, _ error) {
		_, _ = c.Hello()
		mu.Lock()
		seen = append(seen, c.State())
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 || seen[len(seen)-1] != ssh.StateClosed {
		t.Fatalf("states seen from the callback %v, want connecting, ready and closed", seen)
	}
}

// failAfter accepts n bytes, then fails every write.
type failAfter struct{ n int }

func (f *failAfter) Write(b []byte) (int, error) {
	if f.n -= len(b); f.n < 0 {
		return 0, os.ErrClosed
	}
	return len(b), nil
}

// A destination that fails mid-copy ends the call at once, larger than any
// window, and leaves the connection usable.
func TestFailingDestinationEndsTheCall(t *testing.T) {
	w := newWorld(t)
	w.file(t, "big.bin", 8<<20)
	small := w.file(t, "small.txt", 10)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if _, err := c.ReadFile(ctx, "big.bin", &failAfter{n: 1}); !herr.Has(err, ssh.ReasonProtocol) {
		t.Fatalf("read into a failing writer: %v, want %s", err, ssh.ReasonProtocol)
	}
	in := strings.Repeat(strings.Repeat("y", 1000)+"\n", 600) + "exit\n"
	if _, err := c.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-echo"}, Unbounded: true, Stdin: []byte(in)}, &failAfter{n: 1}); !herr.Has(err, ssh.ReasonOutcomeUnknown) {
		t.Fatalf("run into a failing writer: %v, want %s", err, ssh.ReasonOutcomeUnknown)
	}
	var got bytes.Buffer
	if _, err := c.ReadFile(ctx, "small.txt", &got); err != nil || !bytes.Equal(got.Bytes(), small) {
		t.Fatalf("read after the failures: %v", err)
	}
	if ctx.Err() != nil || c.Dials() != 1 {
		t.Fatalf("dials %d, ctx %v: want both failures on the first connection, in time", c.Dials(), ctx.Err())
	}
}

// readySignal closes ready on the first write.
type readySignal struct {
	once  sync.Once
	ready chan struct{}
}

func (r *readySignal) Write(b []byte) (int, error) {
	r.once.Do(func() { close(r.ready) })
	return len(b), nil
}

// Cancelling Run stops the remote program's tree; the connection stays up.
func TestCancelledRunStopsTheRemoteProgram(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	count := filepath.Join(w.ws, "count")

	rctx, stop := context.WithCancel(ctx)
	out := &readySignal{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(rctx, ssh.RunParams{Argv: []string{w.fake, "fake-hold", count}, Unbounded: true}, out)
		done <- err
	}()
	select {
	case <-out.ready:
	case err := <-done:
		t.Fatalf("Run ended before the program was ready: %v", err)
	}
	stop()
	if err := <-done; err == nil || herr.Has(err, ssh.ReasonOutcomeUnknown) {
		t.Fatalf("a cancelled Run: %v, want a confirmed stop (an error, not %s)", err, ssh.ReasonOutcomeUnknown)
	}
	if !stopsCounting(ctx, count) {
		t.Fatal("the remote program kept running after its Run was cancelled")
	}
	if c.State() != ssh.StateReady || c.Dials() != 1 {
		t.Fatalf("state %s, dials %d: want the first connection still ready", c.State(), c.Dials())
	}
}

// A helper that ended with a program running stops it and leaves a cleanup
// receipt; the next connection's hello reports that receipt to OnLost once,
// and nothing of the lost instance is replayed (DH-ADR-SANDBOX-10).
func TestNextConnectionReportsTheLostInstance(t *testing.T) {
	w := newWorld(t)
	receipts := t.TempDir()
	env := fakessh.Options{Record: w.rec, Receipts: receipts}.Env()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	lostc := make(chan []ssh.CleanupReceipt, 2)
	cfg := ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: w.ws, Program: w.fake, Env: env, Lease: 5 * time.Second,
		OnLost: func(_ string, lost []ssh.CleanupReceipt, _ []string) { lostc <- lost }}
	first, err := ssh.Open(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	count := filepath.Join(w.ws, "count")
	out := &readySignal{ready: make(chan struct{})}
	go func() {
		_, _ = first.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-hold", count}, Unbounded: true}, out)
	}()
	<-out.ready
	h1, _ := first.Hello()
	if len(h1.Lost) != 0 {
		t.Fatalf("the first hello reported %+v", h1.Lost)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !stopsCounting(ctx, count) {
		t.Fatal("the program outlived its helper")
	}

	// A host that rejects the helper consumes nothing.
	bad := cfg
	bad.HelperDigest = strings.Repeat("0", 64)
	rejected, err := ssh.Open(bad, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejected.Connect(ctx); !herr.Has(err, ssh.ReasonHelperMismatch) {
		t.Fatalf("connect with the wrong digest: %v, want %s", err, ssh.ReasonHelperMismatch)
	}
	_ = rejected.Close(ctx)
	// Another owner on the same account does not see this host's instances.
	other := cfg
	other.Owner, other.OnLost = "another-host", nil
	stranger, err := ssh.Open(other, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := stranger.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if h, _ := stranger.Hello(); len(h.Lost) != 0 {
		t.Fatalf("another owner was told %+v", h.Lost)
	}
	_ = stranger.Close(ctx)
	mine := filepath.Join(receipts, "scratch~"+h1.Instance+".json")
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("the lost instance's receipt went before reconciliation: %v", err)
	}
	second, err := ssh.Open(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	if err := second.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	var lost []ssh.CleanupReceipt
	select {
	case lost = <-lostc:
	case <-ctx.Done():
		t.Fatal("OnLost was never told")
	}
	var got *ssh.CleanupReceipt
	for i := range lost {
		if lost[i].Instance == h1.Instance {
			got = &lost[i]
		}
	}
	if got == nil || got.Stopped != 1 || !got.Clean || got.Why != "close" {
		t.Fatalf("lost %+v, want instance %s with one program stopped cleanly on close", lost, h1.Instance)
	}
	// The count must be there and readable, or the check below proves nothing:
	// to stopsCounting a missing or unreadable file is as still as a stopped one.
	// The read's own error is reported, so a failed read is not taken for a
	// program that never wrote.
	b, err := os.ReadFile(count)
	if err != nil {
		t.Fatalf("read the hold program's count: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("the hold program never counted")
	}
	if stopsCounting(ctx, count) == false {
		t.Fatal("the lost program was replayed")
	}
	// Only the acknowledgement removes the receipt, and it follows OnLost.
	for {
		if _, err := os.Stat(mine); os.IsNotExist(err) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the receipt was left after reconciliation")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// stopsCounting reports whether the count in path stays still for half a second.
func stopsCounting(ctx context.Context, path string) bool {
	last, still := "", time.Now()
	for ctx.Err() == nil {
		b, _ := os.ReadFile(path)
		if string(b) != last {
			last, still = string(b), time.Now()
		} else if time.Since(still) > 500*time.Millisecond {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// Close gives a helper that acknowledged it the time to finish its cleanup: the
// receipt of an instance that is slow to write it is on the remote host when
// Close returns. The delay is longer than the three seconds after which the
// host used to stop the ssh child whatever the helper was doing, which took the
// helper down before its receipt, so this does not depend on how fast the
// machine is (DH-ADR-SANDBOX-10).
func TestCloseWaitsForASlowHelpersReceipt(t *testing.T) {
	w := newWorld(t)
	receipts := t.TempDir()
	c := w.open(t, fakessh.Options{Receipts: receipts, ReceiptDelay: 4 * time.Second})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	h, _ := c.Hello()
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(receipts, "scratch~"+h.Instance+".json")); err != nil {
		t.Fatalf("Close returned before the helper had written its receipt: %v", err)
	}
}

// lateFail holds its first write until the program has surely ended, then fails.
type lateFail struct{ hold time.Duration }

func (f lateFail) Write([]byte) (int, error) {
	time.Sleep(f.hold)
	return 0, os.ErrClosed
}

// A destination that fails after the program ended still fails Run: the
// successful reply must not hide output that never arrived.
func TestDestinationFailingAfterTheReplyFailsRun(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := c.Run(ctx, ssh.RunParams{Argv: []string{w.fake, "fake-echo"}, Unbounded: true, Stdin: []byte("hi\nexit\n")}, lateFail{hold: 500 * time.Millisecond})
	if !herr.Has(err, ssh.ReasonOutcomeUnknown) {
		t.Fatalf("Run = %v, want %s", err, ssh.ReasonOutcomeUnknown)
	}
}

// readyThenFail says ready on its first write and fails it, so the copy
// goroutine records the output error while the caller cancels the run.
type readyThenFail struct{ ready chan struct{} }

func (r readyThenFail) Write([]byte) (int, error) {
	close(r.ready)
	return 0, errors.New("the destination is full")
}

// An output failure and an external cancellation that overlap are race free,
// and the run still ends as outcome-unknown with the remote program stopped.
func TestCancelledRunWithAFailingDestination(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	count := filepath.Join(w.ws, "count")
	rctx, stop := context.WithCancel(ctx)
	out := readyThenFail{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(rctx, ssh.RunParams{Argv: []string{w.fake, "fake-hold", count}, Unbounded: true}, out)
		done <- err
	}()
	<-out.ready
	stop()
	if err := <-done; !herr.Has(err, ssh.ReasonOutcomeUnknown) {
		t.Fatalf("a cancelled run whose output failed: %v, want %s", err, ssh.ReasonOutcomeUnknown)
	}
	if !stopsCounting(ctx, count) {
		t.Fatal("the remote program kept running")
	}
}

// A cancelled run whose stop the helper does not confirm in time is
// outcome-unknown, not a plain cancellation.
func TestAnUnconfirmedStopIsOutcomeUnknown(t *testing.T) {
	defer ssh.SetStopWait(0)()
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	count := filepath.Join(w.ws, "count")
	rctx, stop := context.WithCancel(ctx)
	out := &readySignal{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(rctx, ssh.RunParams{Argv: []string{w.fake, "fake-hold", count}, Unbounded: true}, out)
		done <- err
	}()
	<-out.ready
	stop()
	if err := <-done; !herr.Has(err, ssh.ReasonOutcomeUnknown) {
		t.Fatalf("an unconfirmed stop: %v, want %s", err, ssh.ReasonOutcomeUnknown)
	}
	if !stopsCounting(ctx, count) {
		t.Fatal("the remote program kept running")
	}
}

// A stop the helper reports as failed is outcome-unknown, not a stopped
// program, though the stream still closes (proc.stop's answer is the
// confirmation, not the stream's end).
func TestAFailedRemoteStopIsOutcomeUnknown(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{StopFault: "fake: the tree would not stop"})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	count := filepath.Join(w.ws, "count")
	rctx, stop := context.WithCancel(ctx)
	out := &readySignal{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(rctx, ssh.RunParams{Argv: []string{w.fake, "fake-hold", count}, Unbounded: true}, out)
		done <- err
	}()
	<-out.ready
	stop()
	err := <-done
	if !herr.Has(err, ssh.ReasonOutcomeUnknown) || !strings.Contains(err.Error(), "would not stop") {
		t.Fatalf("a failed remote stop: %v, want %s carrying the helper's failure", err, ssh.ReasonOutcomeUnknown)
	}
	if c.State() != ssh.StateReady || c.Dials() != 1 {
		t.Fatalf("state %s, dials %d: want the first connection still ready", c.State(), c.Dials())
	}
}
