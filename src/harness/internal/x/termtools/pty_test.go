package termtools

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// ptyTools is the tools over the machine's own shell in a real pseudo-terminal
// (ConPTY on Windows, /dev/ptmx elsewhere).
func ptyTools(t *testing.T) (*Tools, *terminal.Service) {
	t.Helper()
	terms := service(t)
	dir := t.TempDir()
	wd := workdirtest.New()
	wd.Set(sid, dir, dir)
	tl, err := New(Deps{Terminals: terms, Resolver: &sandboxtest.Resolver{}, Sandbox: trustedSeam{}, Workdir: wd}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	return tl, terms
}

func hasLine(text, want string) bool {
	return slices.ContainsFunc(strings.Split(text, "\n"), func(l string) bool { return strings.TrimSpace(l) == want })
}

var pidLine = regexp.MustCompile(`pid=(\d+)`)

// shellPid asks the terminal's shell for its process id.
func shellPid(t *testing.T, tl *Tools, id string) string {
	t.Helper()
	v := "$$"
	if runtime.GOOS == "windows" {
		v = "$PID"
	}
	out, err := tl.Send(context.Background(), SendIn{SessionID: id, Text: `echo "pid=` + v + `"`, Submit: true}, caller)
	if err != nil {
		t.Fatal(err)
	}
	m := pidLine.FindStringSubmatch(out.Output)
	if m == nil {
		t.Fatalf("the shell printed no pid: %+v", out)
	}
	return m[1]
}

func alive(pid string) bool {
	if runtime.GOOS == "windows" {
		out, _ := exec.Command("tasklist", "/FI", "PID eq "+pid, "/NH").Output()
		return bytes.Contains(out, []byte(" "+pid+" "))
	}
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return false
	}
	return !strings.HasPrefix(string(stat[bytes.LastIndexByte(stat, ')')+1:]), " Z")
}

// Stage 8.5, "Model terminal round-trip".
func TestModelTerminalRoundTrip(t *testing.T) {
	tl, _ := ptyTools(t)
	ctx := context.Background()
	id := open(t, tl, OpenIn{}).Terminal.SessionID
	pid := shellPid(t, tl, id)
	if !alive(pid) {
		t.Fatalf("the shell %s is not running", pid)
	}
	if out, err := tl.Send(ctx, SendIn{SessionID: id, Text: "echo hi", Submit: true}, caller); err != nil || out.Reason != string(terminal.Prompt) {
		t.Fatalf("send = %+v, %v; want the prompt back", out, err)
	}
	if r, err := tl.Read(ctx, ReadIn{SessionID: id}, caller); err != nil || !hasLine(r.Text, "hi") {
		t.Fatalf("read = %+v, %v; want a line hi", r, err)
	}
	if out, err := tl.End(ctx, SessionIn{SessionID: id}, caller); err != nil || out.Status != "closed" {
		t.Fatalf("close = %+v, %v", out, err)
	}
	eventually(t, "the shell's end", func() bool { return !alive(pid) })
}

// Stage 8.5, "Takeover transfers control", with the person's input coming in
// through the service the browser's socket uses.
func TestTakeoverTransfersControl(t *testing.T) {
	tl, terms := ptyTools(t)
	ctx := context.Background()
	id := open(t, tl, OpenIn{}).Terminal.SessionID
	pid := shellPid(t, tl, id)

	user := userterm.New(terms, userterm.Options{})
	person, err := user.Attach(string(sid), userterm.AgentID(id), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer person.Release()
	if person.Control() != userterm.ControlAgent {
		t.Fatalf("watching took control: %s", person.Control())
	}
	if err := person.Input([]byte("echo mine\r")); err != nil {
		t.Fatal(err)
	}
	if person.Control() != userterm.ControlPerson {
		t.Fatalf("after typing, control is %s", person.Control())
	}
	_, err = tl.Send(ctx, SendIn{SessionID: id, Text: "echo model", Submit: true}, caller)
	wantCode(t, "the model's send", err, terminal.ReasonPersonControl)
	eventually(t, "the person's command on the model's screen", func() bool {
		r, err := tl.Read(ctx, ReadIn{SessionID: id}, caller)
		if err != nil {
			t.Fatalf("the model's read: %v", err)
		}
		if strings.Contains(r.Text, "echo model") {
			t.Fatalf("the refused send reached the terminal:\n%s", r.Text)
		}
		return hasLine(r.Text, "mine")
	})
	if out, err := tl.End(ctx, SessionIn{SessionID: id}, caller); err != nil || out.Status != "released" {
		t.Fatalf("close = %+v, %v; want released", out, err)
	}
	if err := tl.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !alive(pid) {
		t.Fatal("the person's shell ended with the model's tools")
	}
	if err := user.Close(ctx, string(sid), userterm.AgentID(id)); err != nil {
		t.Fatalf("the person's close: %v", err)
	}
	eventually(t, "the shell's end", func() bool { return !alive(pid) })
}
