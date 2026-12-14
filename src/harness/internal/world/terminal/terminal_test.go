package terminal_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

const marker = "\x1b]133;D\x07"

// fakeConn is a scripted program: emit writes its output, input records what
// was typed, and Close ends the output.
type fakeConn struct {
	out      *io.PipeReader
	outW     *io.PipeWriter
	exited   chan struct{}
	exitOnce sync.Once

	mu        sync.Mutex
	input     bytes.Buffer
	typed     chan struct{}
	size      proc.Size
	closeErrs int // Close fails this many times first
	closes    int
}

func newFakeConn() *fakeConn {
	r, w := io.Pipe()
	return &fakeConn{out: r, outW: w, exited: make(chan struct{}), typed: make(chan struct{}, 64)}
}

func (c *fakeConn) Read(p []byte) (int, error) { return c.out.Read(p) }
func (c *fakeConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.input.Write(p)
	c.typed <- struct{}{}
	return len(p), nil
}
func (c *fakeConn) Resize(s proc.Size) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size = s
	return nil
}
func (c *fakeConn) Signal(subprocess.TermSignal) error { return nil }
func (c *fakeConn) Exited() <-chan struct{}            { return c.exited }
func (c *fakeConn) exit() {
	c.exitOnce.Do(func() { close(c.exited); _ = c.outW.Close() })
}
func (c *fakeConn) Close(context.Context) error {
	c.mu.Lock()
	c.closes++
	fail := c.closes <= c.closeErrs
	c.mu.Unlock()
	if fail {
		return errors.New("fake: close failed")
	}
	c.exit()
	return nil
}
func (c *fakeConn) emit(t *testing.T, s string) {
	t.Helper()
	if _, err := c.outW.Write([]byte(s)); err != nil {
		t.Fatalf("emit: %v", err)
	}
}

// onTyped runs do once the next input is typed; the test's end releases it.
func (c *fakeConn) onTyped(t *testing.T, do func()) {
	t.Helper()
	done, stop := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-c.typed:
			do()
		case <-stop:
		}
	}()
	t.Cleanup(func() { close(stop); c.exit(); joinWithin(t, done) })
}

// write is emit for a goroutine: it reports instead of stopping the test.
func (c *fakeConn) write(t *testing.T, s string) func() {
	return func() {
		if _, err := c.outW.Write([]byte(s)); err != nil {
			t.Errorf("emit: %v", err)
		}
	}
}

// joinWithin waits for one exit signal of a test goroutine, bounded so a
// stuck one fails the test instead of hanging it.
func joinWithin(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("a test goroutine did not end")
	}
}

func (c *fakeConn) typedText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.input.String()
}
func (c *fakeConn) closeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closes
}

// fakeBackend hands out conns; with a prompt it prints it on start.
type fakeBackend struct {
	prompt string
	mu     sync.Mutex
	conns  []*fakeConn
	ctxs   []context.Context // each Start's context: the program's lifetime
	start  func(*fakeConn)
}

func (b *fakeBackend) Prompt() string { return b.prompt }
func (b *fakeBackend) Start(ctx context.Context, _ terminal.StartRequest) (terminal.Conn, error) {
	c := newFakeConn()
	b.mu.Lock()
	b.conns = append(b.conns, c)
	b.ctxs = append(b.ctxs, ctx)
	b.mu.Unlock()
	if b.start != nil {
		go b.start(c)
	} else if b.prompt != "" {
		go func() { _, _ = c.outW.Write([]byte(marker + b.prompt)) }()
	}
	return c, nil
}
func (b *fakeBackend) conn(i int) *fakeConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conns[i]
}

var size = proc.Size{Cols: 40, Rows: 10}

func newService(t *testing.T, b *fakeBackend) *terminal.Service {
	t.Helper()
	s := terminal.New(map[string]terminal.Backend{"fake": b}, terminal.Options{SendTimeout: 5 * time.Second, IdleSilence: time.Second})
	t.Cleanup(func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return s
}

func open(t *testing.T, s *terminal.Service, owner terminal.Owner) terminal.Info {
	t.Helper()
	info, err := s.Open(context.Background(), "fake", terminal.StartRequest{Owner: owner, Size: size})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return info
}

// waitSeq waits until the session has pumped seq chunks.
func waitSeq(t *testing.T, s *terminal.Service, owner terminal.Owner, id string, seq uint64) {
	t.Helper()
	a, err := s.Attach(owner, id, 0)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer a.Close()
	for got, deadline := a.Snapshot.Seq, time.After(5*time.Second); got < seq; {
		select {
		case ev, ok := <-a.C:
			if !ok {
				t.Fatalf("the session ended at seq %d before %d", got, seq)
			}
			a.Ack(len(ev.Bytes))
			got = max(got, ev.Seq)
		case <-deadline:
			t.Fatalf("seq %d never reached; at %d", seq, got)
		}
	}
}

func TestReasonDeclarations(t *testing.T) {
	for _, r := range terminal.Reasons {
		if !r.Valid() {
			t.Errorf("%q is not a valid reason", r)
		}
	}
}

// A foreign owner is refused on every operation and sees none of the sessions;
// an unknown type or id is refused.
//
//dsh:test DH-T-EXEC-10
func TestForeignOwnerRefused(t *testing.T) {
	s := newService(t, &fakeBackend{prompt: "$ "})
	info := open(t, s, "alice")
	ctx := context.Background()
	checks := map[string]error{
		"send":   func() error { _, err := s.Send(ctx, "bob", info.ID, terminal.SendRequest{}); return err }(),
		"read":   func() error { _, _, err := s.Read("bob", info.ID); return err }(),
		"signal": s.Signal("bob", info.ID, subprocess.Interrupt),
		"resize": s.Resize("bob", info.ID, size),
		"attach": func() error { _, err := s.Attach("bob", info.ID, 0); return err }(),
		"close":  s.Close(ctx, "bob", info.ID),
	}
	for op, err := range checks {
		if !herr.Has(err, terminal.ReasonForeignOwner) {
			t.Errorf("%s by a foreign owner = %v; want %s", op, err, terminal.ReasonForeignOwner)
		}
	}
	if got := s.List("bob"); len(got) != 0 {
		t.Errorf("List(bob) = %v; want none", got)
	}
	if got := s.List("alice"); len(got) != 1 || got[0].ID != info.ID {
		t.Errorf("List(alice) = %v", got)
	}
	if _, _, err := s.Read("alice", "term-99"); !herr.Has(err, terminal.ReasonNotFound) {
		t.Errorf("Read(unknown) = %v", err)
	}
	if _, err := s.Open(ctx, "nope", terminal.StartRequest{Owner: "alice", Size: size}); !herr.Has(err, terminal.ReasonUnknownType) {
		t.Errorf("Open(unknown type) = %v", err)
	}
}

// A session is published only once its first prompt is up; a program that ends
// first is closed and never listed.
//
//dsh:test DH-T-EXEC-10
func TestPublishAfterSetup(t *testing.T) {
	b := &fakeBackend{prompt: "$ ", start: func(c *fakeConn) { _, _ = c.outW.Write([]byte("booting\r\n")); c.exit() }}
	s := newService(t, b)
	if _, err := s.Open(context.Background(), "fake", terminal.StartRequest{Owner: "alice", Size: size}); !herr.Has(err, terminal.ReasonSetupFailed) {
		t.Fatalf("Open = %v; want %s", err, terminal.ReasonSetupFailed)
	}
	if got := s.List("alice"); len(got) != 0 {
		t.Errorf("a failed setup was published: %v", got)
	}
	if b.conn(0).closeCount() == 0 {
		t.Error("the failed session's program was not closed")
	}
}

// An open that gives up before the first prompt says how far the program got:
// how long it took to start, how long it has run and what it printed. Without
// that, a host too slow for the bound, a program that printed nothing and a
// prompt that was printed but not recognised all read "no prompt in time".
//
//dsh:test DH-T-EXEC-10
func TestOpenThatGivesUpSaysHowFarTheProgramGot(t *testing.T) {
	gaveUp := errors.New("the opener gave up")
	for name, tc := range map[string]struct{ out, want string }{
		"a silent program":        {"", "; it printed nothing)"},
		"output without a prompt": {"booting\r\n", "; it printed 9 bytes, the last "},
		"a mark without a prompt": {marker + "booting", " ago, with a prompt mark, but the cursor is not after the prompt text)"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			b := &fakeBackend{prompt: "$ ", start: func(c *fakeConn) {
				if tc.out != "" {
					_, _ = c.outW.Write([]byte(tc.out))
					// The pump takes this empty write with its next read, which
					// it starts only once the screen holds the output above.
					_, _ = c.outW.Write(nil)
				}
				cancel(gaveUp)
			}}
			s := newService(t, b)
			_, err := s.Open(ctx, "fake", terminal.StartRequest{Owner: "alice", Size: size})
			if !herr.Has(err, terminal.ReasonSetupFailed) || !errors.Is(err, gaveUp) {
				t.Fatalf("Open = %v; want %s caused by the opener's cancellation", err, terminal.ReasonSetupFailed)
			}
			for _, want := range []string{"wait for the first prompt (the program started in ", " and has run for ", tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Open = %v; want %q in it", err, want)
				}
			}
			if strings.Contains(err.Error(), "booting") {
				t.Errorf("Open = %v; the program's output is in the error", err)
			}
		})
	}
}

// One send runs at a time: a second is refused while the first waits.
//
//dsh:test DH-T-EXEC-10
func TestSecondSendRefused(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	c := b.conn(0)
	first, done := make(chan terminal.Result, 1), make(chan struct{})
	t.Cleanup(func() { c.exit(); joinWithin(t, done) })
	go func() {
		defer close(done)
		r, err := s.Send(context.Background(), "alice", info.ID, terminal.SendRequest{Input: []byte("make\r"), Idle: time.Minute})
		if err != nil {
			t.Errorf("first Send: %v", err)
		}
		first <- r
	}()
	<-c.typed
	if _, err := s.Send(context.Background(), "alice", info.ID, terminal.SendRequest{Input: []byte("ls\r")}); !herr.Has(err, terminal.ReasonSendBusy) {
		t.Fatalf("second Send = %v; want %s", err, terminal.ReasonSendBusy)
	}
	c.emit(t, "make\r\nbuilt\r\n"+marker+"$ ")
	r := <-first
	if r.Ready != terminal.Prompt || !strings.Contains(r.Text, "built") {
		t.Errorf("first Send = %+v; want prompt with the output", r)
	}
	if got := c.typedText(); strings.Contains(got, "ls") {
		t.Errorf("the refused send was typed: %q", got)
	}
}

// Each readiness tier is reported when it is the first to hold.
func TestSendReadiness(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	c := b.conn(0)
	ctx := context.Background()

	c.onTyped(t, c.write(t, "start\r\n__end 0\r\n"))
	r, err := s.Send(ctx, "alice", info.ID, terminal.SendRequest{Input: []byte("x\r"), Idle: time.Minute,
		Until: func(text string) bool { return strings.Contains(text, "__end 0") }})
	if err != nil || r.Ready != terminal.Completed {
		t.Errorf("Send = %+v, %v; want %s", r, err, terminal.Completed)
	}

	c.onTyped(t, c.write(t, "partial"))
	if r, err = s.Send(ctx, "alice", info.ID, terminal.SendRequest{Input: []byte("y\r"), Idle: 100 * time.Millisecond}); err != nil || r.Ready != terminal.InferredIdle {
		t.Errorf("Send = %+v, %v; want %s", r, err, terminal.InferredIdle)
	}

	if r, err = s.Send(ctx, "alice", info.ID, terminal.SendRequest{Input: []byte("z\r"), Idle: time.Minute, Timeout: 100 * time.Millisecond}); err != nil || r.Ready != terminal.Timeout {
		t.Errorf("Send = %+v, %v; want %s", r, err, terminal.Timeout)
	}
	<-c.typed

	c.onTyped(t, c.exit)
	if r, err = s.Send(ctx, "alice", info.ID, terminal.SendRequest{Input: []byte("exit\r"), Idle: time.Minute}); err != nil || r.Ready != terminal.SessionExit {
		t.Errorf("Send = %+v, %v; want %s", r, err, terminal.SessionExit)
	}
}

// A broken screen fails every read with terminal/screen-failed instead of
// passing for an empty screen: Send, Read, Mark and Attach.
//
//dsh:test DH-T-EXEC-10
func TestBrokenScreenFailsReads(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	terminal.FailScreen(s, info.ID)
	b.conn(0).emit(t, "output after the failure\r\n")
	checks := map[string]error{
		"send": func() error {
			_, err := s.Send(context.Background(), "alice", info.ID, terminal.SendRequest{Input: []byte("x\r"), Timeout: time.Second})
			return err
		}(),
		"read":   func() error { _, _, err := s.Read("alice", info.ID); return err }(),
		"mark":   func() error { _, err := s.Mark("alice", info.ID); return err }(),
		"attach": func() error { _, err := s.Attach("alice", info.ID, 0); return err }(),
	}
	for op, err := range checks {
		if !herr.Has(err, terminal.ReasonScreenFailed) {
			t.Errorf("%s on a broken screen = %v; want %s", op, err, terminal.ReasonScreenFailed)
		}
	}
}

// The screen failing while a Send waits and output keeps coming: the Send
// fails with screen-failed (race-checked against the pump), the failure is
// logged once with the chunk's number and never the terminal's contents, and
// an attachment keeps getting the raw chunks.
//
//dsh:test DH-T-XTERM-7
func TestScreenFailsDuringASend(t *testing.T) {
	var (
		mu    sync.Mutex
		warns []string
	)
	b := &fakeBackend{prompt: "$ "}
	s := terminal.New(map[string]terminal.Backend{"fake": b}, terminal.Options{SendTimeout: 5 * time.Second, IdleSilence: time.Minute,
		Warn: func(format string, args ...any) {
			mu.Lock()
			warns = append(warns, fmt.Sprintf(format, args...))
			mu.Unlock()
		}})
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	info := open(t, s, "alice")
	att, err := s.Attach("alice", info.ID, 0)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer att.Close()
	c := b.conn(0)
	// The program prints 10 lines, 50 more while the screen fails, more until
	// the Send has ended, then 10 more. io.Pipe paces each line to the pump.
	flowing, failed, ended, pumped := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(pumped)
		i := 0
		write := func() bool {
			_, err := c.outW.Write([]byte(fmt.Sprintf("secret-content-%d\r\n", i)))
			i++
			return err == nil
		}
		for i < 60 {
			if i == 10 {
				close(flowing)
			}
			if !write() {
				return
			}
		}
		<-failed
	running:
		for {
			select {
			case <-ended:
				break running
			default:
				if !write() {
					return
				}
			}
		}
		for n := i + 10; i < n; {
			if !write() {
				return
			}
		}
	}()
	type sent struct {
		res terminal.Result
		err error
	}
	done := make(chan sent, 1)
	go func() {
		res, err := s.Send(context.Background(), "alice", info.ID, terminal.SendRequest{
			Input: []byte("run\r"), Until: func(string) bool { return false }, UntilOnly: true})
		done <- sent{res, err}
	}()
	<-c.typed
	<-flowing
	terminal.FailScreen(s, info.ID)
	close(failed)
	var got sent
	select {
	case got = <-done:
		close(ended)
	case <-time.After(3 * time.Second):
		t.Fatal("the Send did not end when the screen failed")
	}
	if !herr.Has(got.err, terminal.ReasonScreenFailed) || got.res.Seq == 0 {
		t.Fatalf("Send = %+v, %v; want %s with the seq reached", got.res, got.err, terminal.ReasonScreenFailed)
	}
	// Chunks after the failure still reach the viewer.
	var after uint64
	for deadline := time.After(3 * time.Second); after < got.res.Seq+10; {
		select {
		case ev := <-att.C:
			att.Ack(len(ev.Bytes))
			after = ev.Seq
		case <-deadline:
			t.Fatalf("the attachment stopped at seq %d after the failure at %d", after, got.res.Seq)
		}
	}
	<-pumped
	mu.Lock()
	defer mu.Unlock()
	if len(warns) != 1 {
		t.Fatalf("warnings = %q; want the failure once", warns)
	}
	if !strings.Contains(warns[0], "chunk ") || strings.Contains(warns[0], "secret-content") {
		t.Errorf("warning %q: want the chunk's number, not the terminal's contents", warns[0])
	}
}

// fgConn is a fakeConn whose terminal is held by group.
type fgConn struct {
	*fakeConn
	group *atomic.Int64
}

func (c fgConn) ForegroundGroup() (int, error) { return int(c.group.Load()), nil }

type fgBackend struct {
	*fakeBackend
	group atomic.Int64
}

func (b *fgBackend) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	c, err := b.fakeBackend.Start(ctx, req)
	if err != nil {
		return nil, err
	}
	return fgConn{c.(*fakeConn), &b.group}, nil
}

// A foreground child that prints the prompt's marker and text is not the
// shell's prompt: Prompt needs the shell's group back on the terminal.
//
//dsh:test DH-T-EXEC-11
func TestPromptNeedsTheShellInTheForeground(t *testing.T) {
	b := &fgBackend{fakeBackend: &fakeBackend{prompt: "$ "}}
	b.group.Store(100)
	s := terminal.New(map[string]terminal.Backend{"fake": b}, terminal.Options{SendTimeout: 5 * time.Second, IdleSilence: time.Minute})
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	info, err := s.Open(context.Background(), "fake", terminal.StartRequest{Owner: "alice", Size: size})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := b.conn(0)
	send := func(timeout time.Duration, then func()) terminal.Result {
		t.Helper()
		done := make(chan terminal.Result, 1)
		go func() {
			res, err := s.Send(context.Background(), "alice", info.ID, terminal.SendRequest{Input: []byte("x\r"), Timeout: timeout})
			if err != nil {
				t.Errorf("Send: %v", err)
			}
			done <- res
		}()
		<-c.typed
		then()
		return <-done
	}
	// The child (group 200) holds the terminal and prints the prompt.
	res := send(time.Second, func() {
		b.group.Store(200)
		c.emit(t, "x\r\n"+marker+"$ ")
	})
	if res.Ready != terminal.Timeout {
		t.Fatalf("a child's prompt-shaped output = %s; want %s", res.Ready, terminal.Timeout)
	}
	// The shell takes the terminal back and prompts.
	res = send(5*time.Second, func() {
		b.group.Store(100)
		c.emit(t, "\r\n"+marker+"$ ")
	})
	if res.Ready != terminal.Prompt {
		t.Fatalf("the shell's prompt = %s; want %s", res.Ready, terminal.Prompt)
	}
}

// A Send from an earlier Mark reads from there: the output a command printed
// before it timed out is in the interrupt Send's text.
//
//dsh:test DH-T-EXEC-10
func TestSendFromAMarkKeepsEarlierOutput(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	c := b.conn(0)
	ctx := context.Background()
	m, err := s.Mark("alice", info.ID)
	if err != nil {
		t.Fatal(err)
	}
	c.onTyped(t, c.write(t, "run\r\nbefore-block\r\n"))
	r, err := s.Send(ctx, "alice", info.ID, terminal.SendRequest{Input: []byte("run\r"), Idle: time.Minute, Timeout: 300 * time.Millisecond})
	if err != nil || r.Ready != terminal.Timeout || !strings.Contains(r.Text, "before-block") {
		t.Fatalf("first Send = %+v, %v", r, err)
	}
	c.onTyped(t, c.write(t, "^C\r\n"+marker+"$ "))
	r, err = s.Send(ctx, "alice", info.ID, terminal.SendRequest{Input: []byte{3}, Idle: time.Minute, From: m})
	if err != nil || r.Ready != terminal.Prompt || !strings.Contains(r.Text, "before-block") || !strings.Contains(r.Text, "^C") {
		t.Fatalf("interrupt Send from the mark = %+v, %v; want the earlier output kept", r, err)
	}
}
