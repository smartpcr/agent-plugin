// Package stubacp is the C241 fixture: an ACP agent with scripted replies, an
// optional approval request before each reply, and a hang-on-cancel mode. It is
// served in-process over pipes (Serve) or as a real child process (Main and
// Spec re-execute the test binary), and it is built on wire/acpwire, the only
// package that may import the ACP library, so it speaks the same wire the
// harness does.
package stubacp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Env carries the Script of a re-executed test binary, as JSON.
const Env = "STUBACP_SCRIPT"

// Hanging is the one update a prompt in HangOnCancel mode streams once its
// handler has entered the hang: a client that sees it knows the prompt is
// past any point where the connection closing would end it.
const Hanging = "hanging"

// Rejected is the reply to a prompt whose approval was answered with a
// reject option.
const Rejected = "rejected"

// Script is what the stub does. The zero value answers every prompt "ok".
type Script struct {
	// Replies are the replies to the prompts, in order; past the end the last
	// one repeats.
	Replies []string
	// Approval, when set, is asked of the client before each reply: an allow
	// option gets the reply, a reject option gets Rejected, and a cancelled
	// request ends the prompt Cancelled.
	Approval *acpwire.Permission
	// HangOnCancel makes a prompt ignore session/cancel, so the served
	// connection never ends, and the process ignore stop signals: only the
	// stop ladder's kill ends it. It is for a child process (Spec) only.
	HangOnCancel bool
}

// Main serves the Script in Env on standard input and output and exits; without
// Env it runs the tests. A test binary that uses Spec calls it from TestMain.
func Main(m *testing.M) {
	raw, ok := os.LookupEnv(Env)
	if !ok {
		os.Exit(m.Run())
	}
	var s Script
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		fmt.Fprintln(os.Stderr, "stubacp:", err)
		os.Exit(2)
	}
	if s.HangOnCancel {
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
	}
	if err := Serve(context.Background(), s, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "stubacp:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Spec re-executes the test binary as a stub serving s under the sandbox plan
// launch (a test passes subprocesstest.Launch).
func Spec(t testing.TB, s Script, launch sandbox.Launch) subprocess.Spec {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("stubacp: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("stubacp: %v", err)
	}
	return subprocess.Spec{Argv: []string{exe}, Env: subprocess.Env([]string{Env + "=" + string(raw)}), Launch: launch}
}

// Serve answers ACP on r and w with s until r ends or ctx does.
func Serve(ctx context.Context, s Script, r io.Reader, w io.Writer) error {
	return acpwire.Serve(ctx, &agent{s: s}, acpwire.Info{Name: "stubacp", Version: "1"}, r, w)
}

// agent is the stub's acpwire.Agent; sessions are names, all kept.
type agent struct {
	s     Script
	mu    sync.Mutex
	n     int // sessions opened
	reply int // replies given
}

func (a *agent) NewSession(context.Context, string, []acpwire.MCPServer) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	return fmt.Sprintf("stub-%d", a.n), nil
}

func (a *agent) ListSessions(context.Context, string, string) ([]acpwire.Session, string, error) {
	return nil, "", nil
}

func (a *agent) ResumeSession(context.Context, string, string, []acpwire.MCPServer) error {
	return nil
}

func (a *agent) Prompt(ctx context.Context, _, _ string, emit func(acpwire.Update) error) (acpwire.StopReason, error) {
	if a.s.HangOnCancel {
		if err := emit(acpwire.Update{Kind: acpwire.UpdateText, Text: Hanging}); err != nil {
			return "", err
		}
		// Not select {}: once stdin ends every goroutine would be blocked and
		// the runtime would end the process as deadlocked, before the kill.
		for {
			time.Sleep(time.Hour)
		}
	}
	text := a.next()
	if p := a.s.Approval; p != nil {
		o, err := acpwire.RequestPermission(ctx, *p)
		switch {
		case errors.Is(err, acpwire.ErrPermissionCancelled) || ctx.Err() != nil:
			return acpwire.Cancelled, nil
		case err != nil:
			return "", err
		case o.Kind == acpwire.RejectOnce || o.Kind == acpwire.RejectAlways:
			text = Rejected
		}
	}
	if err := emit(acpwire.Update{Kind: acpwire.UpdateText, Text: text}); err != nil {
		return "", err
	}
	return acpwire.EndTurn, nil
}

// next is the next scripted reply.
func (a *agent) next() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.s.Replies) == 0 {
		return "ok"
	}
	r := a.s.Replies[min(a.reply, len(a.s.Replies)-1)]
	a.reply++
	return r
}

func (a *agent) Cancel(context.Context, string) error       { return nil }
func (a *agent) CloseSession(context.Context, string) error { return nil }

func (a *agent) Status(context.Context, string) (acpwire.SessionStatus, error) {
	return acpwire.SessionStatus{Open: true}, nil
}
