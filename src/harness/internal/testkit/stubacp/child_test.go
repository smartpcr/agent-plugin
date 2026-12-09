package stubacp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// coverDir is where a re-executed child writes its coverage data so that it
// is merged with this process's: the gate's GOCOVERDIR, else the directory
// go test -cover gave this binary; "" for a binary built without coverage.
func coverDir() string {
	if d := os.Getenv(subprocesstest.CoverDirEnv); d != "" {
		return d
	}
	if f := flag.Lookup("test.gocoverdir"); f != nil {
		return f.Value.String()
	}
	return ""
}

// child is a started stub process: its input, its output and its standard
// error, which is complete once the process has been waited for.
type child struct {
	p      *subprocess.Process
	in     *os.File
	out    *os.File
	stderr *bytes.Buffer
}

// startChild starts spec, the stub re-executed, with the coverage directory
// forwarded. The process is stopped at cleanup if a test left it running.
func startChild(t *testing.T, spec subprocess.Spec) *child {
	t.Helper()
	if d := coverDir(); d != "" {
		spec.Env = append(spec.Env, subprocesstest.CoverDirEnv+"="+d)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &child{in: inW, out: outR, stderr: &bytes.Buffer{}}
	spec.Stdin, spec.Stdout, spec.Stderr = inR, outW, c.stderr
	c.p, err = subprocess.Start(context.Background(), spec)
	_, _ = inR.Close(), outW.Close()
	if err != nil {
		_, _ = inW.Close(), outR.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.in.Close()
		_ = c.p.Stop(context.Background(), errors.New("the test is over"))
		_ = c.out.Close()
	})
	return c
}

// exit closes the child's input and returns its exit code once it is gone.
func (c *child) exit(t *testing.T) int {
	t.Helper()
	_ = c.in.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.p.Stop(context.Background(), errors.New("the stub did not exit")) })
	_ = c.p.Wait()
	if !stop() {
		t.Fatal("the stub did not exit once its input ended")
	}
	return c.p.ExitCode()
}

// Main serves the script of Env on its standard streams as a child process
// and exits cleanly once its input ends.
func TestSpecServesTheScriptAsAChild(t *testing.T) {
	c := startChild(t, stubacp.Spec(t, stubacp.Script{Replies: []string{"from the child"}}, subprocesstest.Launch))
	var mu sync.Mutex
	var got []string
	cl := acpwire.DialWith(c.out, c.in, acpwire.Handlers{OnUpdate: func(_ string, u acpwire.Update) {
		mu.Lock()
		got = append(got, u.Text)
		mu.Unlock()
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := cl.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := cl.NewSession(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if stop, err := cl.Prompt(ctx, id, "go"); err != nil || stop != acpwire.EndTurn {
		t.Fatalf("prompt = %v, %v", stop, err)
	}
	if code := c.exit(t); code != 0 {
		t.Fatalf("the stub exited %d: %s", code, c.stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, []string{"from the child"}) {
		t.Fatalf("replies %q", got)
	}
}

// A child whose script is not JSON says so and exits 2 without serving.
func TestMainRefusesAScriptThatIsNotJSON(t *testing.T) {
	spec := stubacp.Spec(t, stubacp.Script{}, subprocesstest.Launch)
	spec.Env = subprocess.Env{stubacp.Env + "={not json"}
	c := startChild(t, spec)
	if code := c.exit(t); code != 2 || !strings.Contains(c.stderr.String(), "stubacp:") {
		t.Fatalf("the stub exited %d: %q", code, c.stderr)
	}
}

// A hang-on-cancel child that is never prompted still ends with its input.
func TestHangOnCancelChildEndsWithItsInputWhenNotPrompted(t *testing.T) {
	c := startChild(t, stubacp.Spec(t, stubacp.Script{HangOnCancel: true}, subprocesstest.Launch))
	cl := acpwire.DialWith(c.out, c.in, acpwire.Handlers{})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := cl.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if code := c.exit(t); code != 0 {
		t.Fatalf("the stub exited %d: %s", code, c.stderr)
	}
}

// The session calls the stub does not script are answered: one open session,
// none listed, and cancel and close succeed.
func TestSessionCallsAreAnswered(t *testing.T) {
	c, id, texts := stub(t, stubacp.Script{}, acpwire.Handlers{})
	ctx := t.Context()
	if st, err := c.SessionStatus(ctx, id); err != nil || !st.Open {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if got, err := c.ListSessions(ctx, t.TempDir()); err != nil || len(got) != 0 {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if stop, err := c.Prompt(ctx, id, "go"); err != nil || stop != acpwire.EndTurn {
		t.Fatalf("prompt = %v, %v", stop, err)
	}
	if err := c.Cancel(ctx, id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := c.CloseSession(ctx, id); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := texts(); !slices.Equal(got, []string{"ok"}) {
		t.Fatalf("replies %q", got)
	}
}

// failOn is a writer that refuses every write holding bad.
type failOn struct {
	w   io.Writer
	bad []byte
}

func (f failOn) Write(p []byte) (int, error) {
	if bytes.Contains(p, f.bad) {
		return 0, errors.New("the client is gone")
	}
	return f.w.Write(p)
}

// A hang-on-cancel prompt that cannot tell its client it hangs fails rather
// than hanging unseen; so does a scripted reply the client cannot be sent.
func TestPromptFailsWhenItCannotStreamItsUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script stubacp.Script
		bad    string
	}{
		{"hang on cancel", stubacp.Script{HangOnCancel: true}, stubacp.Hanging},
		{"reply", stubacp.Script{Replies: []string{"unsayable"}}, "unsayable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testPromptFailsWhenItCannotStream(t, tc.script, tc.bad)
		})
	}
}

func testPromptFailsWhenItCannotStream(t *testing.T, s stubacp.Script, bad string) {
	ar, cw := io.Pipe()
	cr, aw := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(cancel)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = stubacp.Serve(ctx, s, ar, failOn{w: aw, bad: []byte(bad)})
		_ = aw.Close()
	}()
	c := acpwire.DialWith(cr, cw, acpwire.Handlers{})
	pctx, done := context.WithTimeout(t.Context(), 30*time.Second)
	defer done()
	if _, err := c.Initialize(pctx); err != nil {
		t.Fatal(err)
	}
	id, err := c.NewSession(pctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if stop, err := c.Prompt(pctx, id, "go"); err == nil || pctx.Err() != nil {
		t.Fatalf("prompt = %v, %v; want the stub's failure", stop, err)
	}
}

// session/resume, which acpwire's client does not send, is answered on the
// wire: the stub keeps every session it names.
func TestResumeIsAnsweredOnTheWire(t *testing.T) {
	ar, cw := io.Pipe()
	cr, aw := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(cancel)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = stubacp.Serve(ctx, stubacp.Script{}, ar, aw)
		_ = aw.Close()
	}()
	t.Cleanup(func() { _ = cw.Close() })
	params, err := json.Marshal(map[string]any{"sessionId": "stub-1", "cwd": t.TempDir(), "mcpServers": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan string, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		line, _ := bufio.NewReader(cr).ReadString('\n')
		read <- line
		_, _ = io.Copy(io.Discard, cr)
	}()
	if _, err := io.WriteString(cw, `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":`+string(params)+"}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-read:
		var resp struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil || resp.ID != 1 || resp.Result == nil || resp.Error != nil {
			t.Fatalf("resume answered %q (%v)", line, err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("session/resume was not answered")
	}
}
