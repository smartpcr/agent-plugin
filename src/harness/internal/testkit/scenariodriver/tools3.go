//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// Tools3Script is the serve --script of DH-E-TOOLS-3
// (TestDeadlineStopsCommandThatIgnoresTermination): a replay route whose model
// runs the fixture through the platform's shell tool with a 5 s budget, then
// one more tool call and "Done." (the deadline session), then the fixture
// again (the cancel session). The serve allows every approval once.
const Tools3Script = "tools3"

// Tools3BudgetMs is the shell call's budget the script asks for.
const Tools3BudgetMs = 5000

// tools3CancelAfter is how long into the fixture's call the cancel mode
// cancels the turn.
const tools3CancelAfter = time.Second

// tools3PidsFile names the directory the next fixture records its pids under;
// tools3-call writes it before the session's prompt, as the script is fixed
// when serve starts.
func tools3PidsFile(root, proc string) string {
	return filepath.Join(StateDir(root), proc+".pids")
}

// Tools3Shell is the shell tool the script calls: pwsh on Windows, else bash.
func Tools3Shell() string {
	if runtime.GOOS == "windows" {
		return "pwsh"
	}
	return "bash"
}

// Tools3Command is the shell text running the fixture (this driver) in the
// dialect of Tools3Shell.
func Tools3Command(exe, pidsFile string) string {
	if runtime.GOOS == "windows" {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		return "& " + q(exe) + " tools3-fixture --pidsfile " + q(pidsFile)
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return q(exe) + " tools3-fixture --pidsfile " + q(pidsFile)
}

// writeTools3Layer writes the layer mounting the release's shell tool: the
// persistent shell of the operating system (shellexec.tools-persistent, the
// minimal preset's shell) over the terminal host; the profile mounts the local
// sandbox. Sessions default to danger-full-access on this disposable home, as
// DH-E-EXEC-6 runs the persistent pwsh: the sdk profile serves no permission
// presets to ask for it per session, and the scenario is about the deadline,
// not the confinement.
func writeTools3Layer(root, proc string) (string, error) {
	shell, err := lookPath(Tools3Shell())
	if err != nil {
		return "", err
	}
	layer := "- insert:\n" +
		"    - id: terminal.service\n      name: terminal.service\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n" +
		"- insert:\n" +
		"    - id: tools3.shell\n      name: shellexec.tools-persistent\n      config:\n        backend: " + Tools3Shell() + "\n        path: " + strconv.Quote(shell) + "\n"
	path := filepath.Join(StateDir(root), proc+".tools3.yml")
	return path, writeFile(path, []byte(layer))
}

// tools3Replies are the script's replies in order.
func tools3Replies(exe, pidsFile string) [][]any {
	call := func(id, command string, budget int) []any {
		args := map[string]any{"command": command}
		if budget > 0 {
			args["timeoutMs"] = budget
		}
		return []any{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": id, "name": Tools3Shell(), "args": args}}}
	}
	fixture := Tools3Command(exe, pidsFile)
	return [][]any{
		call("t3-deadline", fixture, Tools3BudgetMs),
		call("t3-next", "echo next", 0),
		textReply("Done."),
		call("t3-cancel", fixture, Tools3BudgetMs),
		textReply("Done."),
	}
}

// allowOnce answers every approval allowed-once.
func allowOnce(context.Context, protocol.ApprovalRequest) protocol.ApprovalResult {
	return protocol.ApprovalResult{Outcome: "allowed-once"}
}

// tools3Call creates a session and runs the fixture's call in c.Mode:
// "deadline" waits for the turn; "cancel" cancels the turn tools3CancelAfter
// into the call and waits until the session is idle.
func (s *server) tools3Call(ctx context.Context, c Call) ([]string, error) {
	if s.script != Tools3Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Tools3Script)
	}
	if c.Mode != "deadline" && c.Mode != "cancel" {
		return nil, Usagef("tools3-call --mode is deadline or cancel, not %q", c.Mode)
	}
	return s.fixtureTurn(ctx, c.Pids, c.Mode == "cancel", sleepFor(tools3CancelAfter), "Run the fixture.")
}

// sleepFor is fixtureTurn's ready that waits d.
func sleepFor(d time.Duration) func(context.Context, *sdk.Session) error {
	return func(ctx context.Context, _ *sdk.Session) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// fixtureTurn records pidsDir in the serve's pids file, creates a session and
// runs one turn of text: it waits for the turn, or (cancel) cancels it once
// ready returns after the first tool call and waits until the session is idle.
func (s *server) fixtureTurn(ctx context.Context, pidsDir string, cancel bool, ready func(context.Context, *sdk.Session) error, text string) ([]string, error) {
	pids, err := filepath.Abs(pidsDir)
	if err != nil {
		return nil, err
	}
	if err := writeFile(tools3PidsFile(s.state.Home, s.state.Proc), []byte(pids)); err != nil {
		return nil, err
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	lines := []string{"session=" + ses.ID}
	in := sdk.Input{Text: text}
	if !cancel {
		res, err := ses.Run(ctx, in)
		if err != nil {
			return lines, err
		}
		return append(lines, "finish="+res.FinishReason), nil
	}
	sub := ses.Events(1024)
	defer sub.Close()
	if _, err := ses.Prompt(ctx, in); err != nil {
		return lines, err
	}
	for called := false; !called; {
		select {
		case ev, ok := <-sub.C():
			if !ok {
				return lines, fmt.Errorf("the event stream ended before the tool call: %v", sub.Err())
			}
			called = ev.Type == "tool/call"
		case <-ctx.Done():
			return lines, fmt.Errorf("no tool call within %s: %w", TurnWait, ctx.Err())
		}
	}
	if err := ready(ctx, ses); err != nil {
		return lines, err
	}
	if err := ses.Cancel(ctx, sdk.CancelOptions{Scope: "turn"}); err != nil {
		return lines, err
	}
	if err := ses.Wait(ctx); err != nil {
		return lines, err
	}
	return append(lines, "finish=cancelled"), nil
}

// logLine is one line of the log verb.
type logLine struct {
	Seq     int64  `json:"seq"`
	Type    string `json:"type"`
	Time    int64  `json:"time"`
	Payload string `json:"payload"`
}

// log prints the session's stored events in order, one JSON object
// {"seq","type","time" (Unix ms),"payload" (the payload's JSON text)} a line.
func (s *server) log(ctx context.Context, c Call) ([]string, error) {
	ses, err := s.session(ctx, c.Session)
	if err != nil {
		return nil, err
	}
	var lines []string
	for after := int64(-1); ; {
		evs, err := ses.History(ctx, after, 0)
		if err != nil {
			return nil, err
		}
		if len(evs) == 0 {
			return lines, nil
		}
		for _, e := range evs {
			at, err := time.Parse(time.RFC3339Nano, e.Time)
			if err != nil {
				return nil, fmt.Errorf("event %d: time %q: %w", e.Seq, e.Time, err)
			}
			raw, err := json.Marshal(logLine{Seq: e.Seq, Type: e.Type, Time: at.UnixMilli(), Payload: string(e.Data)})
			if err != nil {
				return nil, err
			}
			lines = append(lines, string(raw))
			after = e.Seq
		}
	}
}

// tools3FixtureMain is the fixture: it ignores the polite stop request
// (interrupt, and SIGTERM where there is one), records its pid and start
// identity as {dir}/{pid} under the directory the pids file names, starts one
// child that does the same (unless it is that child) and sleeps.
func tools3FixtureMain(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("tools3-fixture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	pidsFile := fs.String("pidsfile", "", "the file naming the directory to record pids under")
	child := fs.Bool("child", false, "run as the fixture's child")
	if err := fs.Parse(args); err != nil || *pidsFile == "" {
		fmt.Fprintln(stderr, "usage: tools3-fixture --pidsfile <file> [--child]")
		return ExitUsage
	}
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	dir, err := os.ReadFile(*pidsFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	pid := os.Getpid()
	if err := os.WriteFile(filepath.Join(strings.TrimSpace(string(dir)), strconv.Itoa(pid)), []byte(subprocess.PidStart(pid)), 0o600); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	if !*child {
		exe, err := os.Executable()
		if err == nil {
			// The child outlives this call and is never stopped by it: the
			// harness under test must stop the whole tree.
			_, err = subprocess.Start(context.Background(), subprocess.Spec{
				Argv:   []string{exe, "tools3-fixture", "--pidsfile", *pidsFile, "--child"},
				Env:    hostEnv(),
				Launch: driverLaunch("the tools3 fixture's child"),
			})
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return ExitRefused
		}
	}
	fmt.Printf("fixture %d running\n", pid)
	time.Sleep(10 * time.Minute)
	return ExitOK
}

// tools3PsMain prints "<pid> <command>" for each pid recorded under dir whose
// process still runs with the recorded start identity.
func tools3PsMain(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: tools3-ps <dir>")
		return ExitUsage
	}
	entries, err := os.ReadDir(args[0])
	if err != nil {
		fmt.Fprintln(stdout, "error:", err)
		return ExitRefused
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		start, err := os.ReadFile(filepath.Join(args[0], e.Name()))
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return ExitRefused
		}
		if now := subprocess.PidStart(pid); now != "" && (len(start) == 0 || now == string(start)) {
			fmt.Fprintf(stdout, "%d dsh-scenario-driver tools3-fixture\n", pid)
		}
	}
	return ExitOK
}

// tools3KillMain hard-kills one pid.
func tools3KillMain(args []string, stdout, stderr io.Writer) int {
	pid, err := 0, error(nil)
	if len(args) == 1 {
		pid, err = strconv.Atoi(args[0])
	}
	if len(args) != 1 || err != nil || pid <= 0 {
		fmt.Fprintln(stderr, "usage: tools3-kill <pid>")
		return ExitUsage
	}
	killed, err := subprocess.KillPid(pid, "")
	if err != nil {
		fmt.Fprintln(stdout, "error:", err)
		return ExitRefused
	}
	fmt.Fprintf(stdout, "killed=%v\n", killed)
	return ExitOK
}
