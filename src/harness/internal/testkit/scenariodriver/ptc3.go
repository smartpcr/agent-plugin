//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"errors"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// DH-E-PTC-3 (TestWorkflowCancelAndBudget): one workflow call whose script
// ignores the polite stop request, starts a background child of its own (the
// tools3 fixture, which starts one more) and two members that wait (each
// member's one reply is a long shell sleep), under a 20 second budget. The
// turn is cancelled once both members are in flight ("cancel", membersInFlight)
// or runs until the budget ends ("budget").
const (
	// Ptc3Script is serve --script's value for DH-E-PTC-3.
	Ptc3Script = "ptc3"
	// Ptc3CallID is the workflow call's id in every run.
	Ptc3CallID = "p3-workflow"
	// ptc3Budget is the workflow engine's defaultRuntime, 20 s in nanoseconds (a
	// time.Duration in its JSON config).
	ptc3Budget = "20000000000"
	// ptc3SleepMs is each member's shell sleep budget: well past the run's.
	ptc3SleepMs = 120000
)

// Ptc3Command is the workflow script's text: this driver's ptc3-script, in the
// dialect of Tools3Shell.
func Ptc3Command(exe, pidsFile, dsh string) string {
	if runtime.GOOS == "windows" {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		return "& " + q(exe) + " ptc3-script --pidsfile " + q(pidsFile) + " --dsh " + q(dsh) + "\nexit $LASTEXITCODE\n"
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return q(exe) + " ptc3-script --pidsfile " + q(pidsFile) + " --dsh " + q(dsh) + "\n"
}

// writePtc3Layer writes tools3's shell layer (danger-full-access, the
// persistent shell the members sleep in) plus the workflow components, the
// engine's default budget ptc3Budget.
func writePtc3Layer(root, proc string) (string, error) {
	return writePtcLayer(root, proc, "ptc3", ptc3Budget)
}

// writePtcLayer is writePtc3Layer with the engine's default budget (a
// time.Duration in nanoseconds) and the layer's name given.
func writePtcLayer(root, proc, name, budget string) (string, error) {
	shell, err := writeTools3Layer(root, proc+"."+name)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(shell)
	if err != nil {
		return "", err
	}
	layer := string(raw) + ptcComponents(budget)
	path := filepath.Join(StateDir(root), proc+"."+name+".yml")
	return path, writeFile(path, []byte(layer))
}

// ptcComponents is the layer step inserting the workflow components, the
// engine's default budget given (a time.Duration in nanoseconds).
func ptcComponents(budget string) string {
	return "- insert:\n" +
		"    - id: subagents\n      name: subagent.manager\n" +
		"    - id: workflow.engine\n      name: workflow.engine\n      config:\n        defaultRuntime: " + budget + "\n" +
		"    - id: workflow.agent\n      name: workflow.agent\n" +
		"    - id: workflow.tools\n      name: workflow.tools\n"
}

// ptc3Replies are one run's replies, as ptc3-run serves each run afresh: the
// root's workflow call, then "Done." (the budget run; the cancelled turn asks
// nothing more), and each member's one long sleep.
func ptc3Replies(exe, pidsFile, dsh string) (root, member [][]any) {
	wf, member := workflowReplies(Ptc3CallID, "ptc3", exe, pidsFile, dsh)
	return [][]any{wf, textReply("Done.")}, member
}

// workflowReplies are the workflow call id running Ptc3Command (named name)
// and each member's one long sleep.
func workflowReplies(id, name, exe, pidsFile, dsh string) (wf []any, member [][]any) {
	sleep := "sleep 600"
	if runtime.GOOS == "windows" {
		sleep = "Start-Sleep -Seconds 600"
	}
	wf = []any{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": id, "name": "workflow", "args": map[string]any{
		"meta":   map[string]string{"name": name, "description": "two members that wait, beside a child that ignores the stop request"},
		"script": Ptc3Command(exe, pidsFile, dsh), "interpreter": Tools3Shell()}}}}
	sleeper := []any{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": "p3-sleep", "name": Tools3Shell(),
		"args": map[string]any{"command": sleep, "timeoutMs": ptc3SleepMs}}}}
	return wf, [][]any{sleeper}
}

// ptc3ScriptMain is the workflow's script: it ignores the polite stop request,
// records its pid under the pids file's directory, starts the tools3 fixture
// (a background child of its own) and two workflow_agent members, and waits
// for the members.
func ptc3ScriptMain(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("ptc3-script", flag.ContinueOnError)
	fs.SetOutput(stderr)
	pidsFile := fs.String("pidsfile", "", "the file naming the directory to record pids under")
	dsh := fs.String("dsh", "", "the dsh binary")
	if err := fs.Parse(args); err != nil || *pidsFile == "" || *dsh == "" {
		fmt.Fprintln(stderr, "usage: ptc3-script --pidsfile <file> --dsh <bin>")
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
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	bin, err := lookPath(*dsh)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	// Neither the fixture nor a member is stopped by this script: their start
	// contexts never end, and the harness under test must stop them all.
	if _, err := subprocess.Start(context.Background(), subprocess.Spec{
		Argv:   []string{exe, "tools3-fixture", "--pidsfile", *pidsFile},
		Env:    hostEnv(),
		Launch: driverLaunch("the tools3 fixture a workflow script leaves running"),
	}); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	var members []*subprocess.Process
	for i := 1; i <= 2; i++ {
		m, err := subprocess.Start(context.Background(), subprocess.Spec{
			Argv:   []string{bin, "tool", "call", "workflow_agent", "--arg", "prompt=wait " + strconv.Itoa(i), "--arg", "label=m" + strconv.Itoa(i)},
			Env:    hostEnv(),
			Stdout: stderr, Stderr: stderr,
			Launch: driverLaunch("a workflow member a workflow script calls"),
		})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return ExitRefused
		}
		members = append(members, m)
	}
	for _, m := range members {
		_ = m.Wait()
	}
	return ExitOK
}

// ptc3Call creates a session and runs the workflow turn in c.Mode: "budget"
// waits for the turn; "cancel" cancels it once both members are in flight.
func (s *server) ptc3Call(ctx context.Context, c Call) ([]string, error) {
	if s.script != Ptc3Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Ptc3Script)
	}
	if c.Mode != "budget" && c.Mode != "cancel" {
		return nil, Usagef("ptc3-call --mode is budget or cancel, not %q", c.Mode)
	}
	return s.fixtureTurn(ctx, c.Pids, c.Mode == "cancel", membersInFlight, "Run the workflow.")
}

func ptc3LogFile(root, session string) string {
	return filepath.Join(StateDir(root), "ptc."+session+".log")
}

// ptc3RunMain is `ptc3-run --home H --pids P --mode cancel|budget`: it starts
// its own `serve --script ptc3` (proc p3), runs the turn, saves the session's
// log for ptc-log, stops the serve and prints the turn's lines.
func ptc3RunMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ptc3-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	pids := fs.String("pids", "", "the directory the run's processes are recorded under")
	mode := fs.String("mode", "", "cancel or budget")
	if err := fs.Parse(args); err != nil || *root == "" || *pids == "" || *mode == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: ptc3-run --home H --pids P --mode cancel|budget")
		return ExitUsage
	}
	lines, err := ownServeTurn(*root, "p3", Ptc3Script, Call{Verb: "ptc3-call", Mode: *mode, Pids: *pids}, stderr)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %s: %v\n", refusalCode(err), err)
		return ExitRefused
	}
	return ExitOK
}

// ownServeTurn starts its own `serve --script script` of proc on root, sends
// c, saves the session's log for ptc-log, stops the serve and returns c's lines.
func ownServeTurn(root, proc, script string, c Call, stderr io.Writer) (lines []string, err error) {
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	stop, err := scriptServe(root, proc, []string{"--script", script}, stderr)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, stop()) }()
	ctx, cancel := context.WithTimeout(context.Background(), TurnWait)
	defer cancel()
	lines, err = Send(ctx, root, proc, c)
	session := ""
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "session="); ok {
			session = v
		}
	}
	if session == "" {
		return lines, errors.Join(err, Refusef("driver/failed", "the turn printed no session"))
	}
	log, lerr := Send(ctx, root, proc, Call{Verb: "log", Session: session})
	if lerr == nil {
		lerr = writeFile(ptc3LogFile(root, session), []byte(strings.Join(log, "\n")+"\n"))
	}
	return lines, errors.Join(err, lerr)
}

// ptcLogMain is `ptc-log --home H --session S`: the log ptc3-run saved, or,
// when no run saved one, the session's log read from the home's database
// (PTC-4 reads it with no host running).
func ptcLogMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ptc-log", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	session := fs.String("session", "", "the session id")
	if err := fs.Parse(args); err != nil || *root == "" || *session == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: ptc-log --home H --session S")
		return ExitUsage
	}
	abs, err := filepath.Abs(*root)
	if err == nil {
		err = ptcLog(abs, *session, stdout)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: driver/failed: %v\n", err)
		return ExitRefused
	}
	return ExitOK
}
