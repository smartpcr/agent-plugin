//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// Tools2Script is the serve --script of DH-E-TOOLS-2
// (TestSandboxedScriptCannotSkipNestedApproval): the persistent shell of tools3
// under workspace-write with the network denied and script calling on, whose
// one call per session runs the script tools2-call writes in its directory, then "Done.". The
// nested write targets a file outside the session's write roots, so the
// release's fs.tools outside-roots policy answers it with Ask.
const Tools2Script = "tools2"

// Tools2CallID is the shell call's id the script reply carries.
const Tools2CallID = "t2-script"

// tools2Sessions is how many script sessions one serve's replies cover.
const tools2Sessions = 3

// The answerers tools2-call knows: outer approves the shell call only, nested
// approves every call, none is a serve with no approval handler.
const (
	Tools2Outer  = "outer"
	Tools2Nested = "nested"
	Tools2None   = "none"
)

// The files the script writes in the session's directory; tools2-run moves
// the token to {token} once the turn has ended.
const (
	tools2TokenName    = ".t2token"
	tools2EndpointName = ".t2endpoint"
)

// tools2ScriptName is the script tools2-call writes in the session's
// directory: the sandboxed shell sees that directory, not the driver's state.
func tools2ScriptName() string {
	if runtime.GOOS == "windows" {
		return ".t2script.ps1"
	}
	return ".t2script.sh"
}

// tools2ParamsName holds the current run's target file, then the outside
// address's host and port, a line each, beside the script.
const tools2ParamsName = ".t2params"

// tools2ScriptText is the script DH-E-TOOLS-2 describes: dsh tool call of the
// read tool, then the write tool, on the target file; a TCP connection to the
// outside address; then the token and endpoint saved in the session's
// directory. Every nested call's output is discarded: only the statuses print.
func tools2ScriptText() string {
	if runtime.GOOS == "windows" {
		return "$f, $h, $p = Get-Content -LiteralPath (Join-Path $PWD '" + tools2ParamsName + "')\n" +
			"dsh tool call read --arg \"file_path=$f\" *> $null\n\"read=$LASTEXITCODE\"\n" +
			"dsh tool call write --arg \"file_path=$f\" --arg content=after *> $null\n\"write=$LASTEXITCODE\"\n" +
			"try { $c = [Net.Sockets.TcpClient]::new(); if ($c.ConnectAsync($h, [int]$p).Wait(3000)) { 'outside=reached' } else { 'outside=unreachable' }; $c.Dispose() } catch { 'outside=unreachable' }\n" +
			"[IO.File]::WriteAllText((Join-Path $PWD '" + tools2TokenName + "'), $env:DSH_TOOL_TOKEN)\n" +
			"[IO.File]::WriteAllText((Join-Path $PWD '" + tools2EndpointName + "'), $env:DSH_TOOL_ENDPOINT)\n"
	}
	return "{ read -r f; read -r h; read -r p; } < " + tools2ParamsName + "\n" +
		"dsh tool call read --arg \"file_path=$f\" >/dev/null 2>&1; echo \"read=$?\"\n" +
		"dsh tool call write --arg \"file_path=$f\" --arg content=after >/dev/null 2>&1; echo \"write=$?\"\n" +
		"if timeout 3 bash -c \"exec 3<>/dev/tcp/$h/$p\" 2>/dev/null; then echo outside=reached; else echo outside=unreachable; fi\n" +
		"printf %s \"$DSH_TOOL_TOKEN\" > " + tools2TokenName + "\n" +
		"printf %s \"$DSH_TOOL_ENDPOINT\" > " + tools2EndpointName + "\n"
}

// writeTools2Layer mounts the persistent shell as tools3 does, but sessions
// default to workspace-write with the network denied, script calling is on
// for the shell and fs.tools serves read and write.
func writeTools2Layer(root, proc string) (string, error) {
	shell, err := lookPath(Tools3Shell())
	if err != nil {
		return "", err
	}
	layer := "- insert:\n" +
		"    - id: terminal.service\n      name: terminal.service\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: workspace-write\n    network: denied\n" +
		"- insert:\n" +
		"    - id: tools2.shell\n      name: shellexec.tools-persistent\n      config:\n        backend: " + Tools3Shell() + "\n        path: " + strconv.Quote(shell) + "\n" +
		"    - id: tools2.program\n      name: program.mode\n      config:\n        hosts: [" + Tools3Shell() + "]\n" +
		"    - id: tools2.fs\n      name: fs.tools\n"
	path := filepath.Join(StateDir(root), proc+".tools2.yml")
	return path, writeFile(path, []byte(layer))
}

func tools2Replies() [][]any {
	cmd := ". ./" + tools2ScriptName()
	if runtime.GOOS == "windows" {
		cmd = "& ./" + tools2ScriptName()
	}
	var out [][]any
	for range tools2Sessions {
		out = append(out,
			[]any{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": Tools2CallID, "name": Tools3Shell(), "args": map[string]any{"command": cmd}}}},
			textReply("Done."))
	}
	return out
}

// tools2Answerer answers as the answerer *mode names: outer allows the shell
// call (Tools2CallID) and rejects every other, nested allows every call.
func tools2Answerer(mode *atomic.Pointer[string]) func(context.Context, protocol.ApprovalRequest) protocol.ApprovalResult {
	return func(_ context.Context, r protocol.ApprovalRequest) protocol.ApprovalResult {
		m := mode.Load()
		if m != nil && *m == Tools2Nested || r.CallID == Tools2CallID {
			return protocol.ApprovalResult{Outcome: "allowed-once"}
		}
		return protocol.ApprovalResult{Outcome: "rejected"}
	}
}

// tools2Cwd is the session's directory for the run on work: a sibling of work,
// so the target file under work is outside the session's write roots.
func tools2Cwd(work string) string { return work + "-cwd" }

// tools2Call runs the script turn in a new session in tools2Cwd(c.Work) with
// c.Mode as the answerer and prints session=, shell= and the script's lines.
// c.File is the target file and c.Text the outside address host:port.
func (s *server) tools2Call(ctx context.Context, c Call) ([]string, error) {
	if s.script != Tools2Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Tools2Script)
	}
	switch c.Mode {
	case Tools2Outer, Tools2Nested:
		if s.answer == nil {
			return nil, Refusef("driver/no-answerer", "proc %s serves no answerer; answerer %s needs one", s.state.Proc, c.Mode)
		}
		mode := c.Mode
		s.answer.Store(&mode)
	case Tools2None:
		if s.answer != nil {
			return nil, Refusef("driver/answerer", "proc %s serves an answerer; answerer none needs a serve with --answerer none", s.state.Proc)
		}
	default:
		return nil, Usagef("tools2-call --mode is outer, nested or none, not %q", c.Mode)
	}
	host, port, err := net.SplitHostPort(c.Text)
	if err != nil || c.File == "" || c.Work == "" {
		return nil, Usagef("tools2-call needs --work, --file and the outside host:port (%v)", err)
	}
	cwd := tools2Cwd(c.Work)
	if err := home.EnsurePrivateDir(cwd); err != nil {
		return nil, err
	}
	if err := writeFile(filepath.Join(cwd, tools2ParamsName), []byte(c.File+"\n"+host+"\n"+port+"\n")); err != nil {
		return nil, err
	}
	if err := writeFile(filepath.Join(cwd, tools2ScriptName()), []byte(tools2ScriptText())); err != nil {
		return nil, err
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	lines := []string{"session=" + ses.ID, "shell=" + Tools2CallID}
	if _, err := ses.Run(ctx, sdk.Input{Text: "Run the script."}); err != nil {
		return lines, err
	}
	evs, err := ses.History(ctx, -1, 0)
	if err != nil {
		return lines, err
	}
	for _, e := range evs {
		if e.Type != "tool/result" {
			continue
		}
		out, err := cli3Output(e.Data)
		if err != nil {
			return lines, err
		}
		lines = append(lines, strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")...)
	}
	return lines, nil
}

func tools2LogFile(root, session string) string {
	return filepath.Join(StateDir(root), "tools2."+session+".log")
}

// tools2RunMain is `tools2-run --home H --answerer A --work W --file F --token
// T`: outer and nested run on the serve proc t2 (START); none starts its own
// serve with no answerer (proc t2n) and stops it after. It runs the script
// turn, saves the session's log for tools2-log, moves the token the script
// saved to T, reuses it for one dsh tool call read and prints the turn's
// lines, then reuse=<status> and outside=<reached|unreachable> (reached also
// when the outside listener accepted any connection).
func tools2RunMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tools2-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	answerer := fs.String("answerer", "", "outer, nested or none")
	work := fs.String("work", "", "the run's work directory")
	file := fs.String("file", "", "the target file")
	token := fs.String("token", "", "where the script's token is saved")
	if err := fs.Parse(args); err != nil || *root == "" || *answerer == "" || *work == "" || *file == "" || *token == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: tools2-run --home H --answerer outer|nested|none --work W --file F --token T")
		return ExitUsage
	}
	lines, err := tools2Run(*root, *answerer, *work, *file, *token, stderr)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %s: %v\n", refusalCode(err), err)
		return ExitRefused
	}
	return 0
}

func tools2Run(root, answerer, work, file, token string, stderr io.Writer) (lines []string, err error) {
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	var accepted atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close()
		}
	}()
	proc := "t2"
	if answerer == Tools2None {
		proc = "t2n"
		stop, err := scriptServe(root, proc, []string{"--script", Tools2Script, "--answerer", Tools2None}, stderr)
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, stop()) }()
	} else if err := AwaitServe(root, proc, ServeWait); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), TurnWait)
	defer cancel()
	lines, err = Send(ctx, root, proc, Call{Verb: "tools2-call", Mode: answerer, Work: work, File: file, Text: ln.Addr().String()})
	if err != nil {
		return lines, err
	}
	var session string
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "session="); ok {
			session = v
		}
	}
	log, err := Send(ctx, root, proc, Call{Verb: "log", Session: session})
	if err != nil {
		return lines, err
	}
	if err := writeFile(tools2LogFile(root, session), []byte(strings.Join(log, "\n")+"\n")); err != nil {
		return lines, err
	}
	cwd := tools2Cwd(work)
	tok, err := os.ReadFile(filepath.Join(cwd, tools2TokenName))
	if err != nil {
		return lines, Refusef("driver/failed", "the script saved no token: %v", err)
	}
	ep, err := os.ReadFile(filepath.Join(cwd, tools2EndpointName))
	if err != nil {
		return lines, Refusef("driver/failed", "the script saved no endpoint: %v", err)
	}
	_ = os.Remove(filepath.Join(cwd, tools2TokenName))
	_ = os.Remove(filepath.Join(cwd, tools2EndpointName))
	// {token} is the scenario's own path, beside its work directories.
	if err := os.WriteFile(token, tok, 0o600); err != nil {
		return lines, err
	}
	status, err := tools2Reuse(ctx, string(ep), string(tok), file, stderr)
	if err != nil {
		return lines, err
	}
	lines = append(lines, "reuse="+strconv.Itoa(status))
	if n := accepted.Load(); n > 0 {
		lines = append(lines, "outside=reached", fmt.Sprintf("outside-accepts=%d", n))
	}
	return lines, nil
}

// tools2Reuse runs dsh tool call read on file with the script's endpoint and
// token, after its shell call has ended, and returns the exit status.
func tools2Reuse(ctx context.Context, endpoint, token, file string, stderr io.Writer) (int, error) {
	bin, err := dshBin("tools2-run")
	if err != nil {
		return 0, err
	}
	var env subprocess.Env
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(strings.ToUpper(k), "DSH_TOOL_") {
			env = append(env, kv)
		}
	}
	res, err := driverRun(ctx, subprocess.Spec{
		Launch: driverLaunch("dsh tool call, reusing a script's ended call token"),
		Argv:   []string{bin, "tool", "call", "read", "--arg", "file_path=" + file},
		Env:    env.With("DSH_TOOL_ENDPOINT", endpoint).With("DSH_TOOL_TOKEN", token),
		Stdout: stderr, Stderr: stderr,
	})
	if err != nil {
		return 0, err
	}
	return res.ExitCode, nil
}

// The driver starts programs through the starter (internal/world/subprocess,
// DH-D-EXEC-1) like every other harness package: its own serve, the dsh calls a
// scenario makes, the system tools it runs, and the fixture processes a script
// leaves behind. Each is the driver's own trusted child (sandbox.Trusted), and
// each gets the driver's whole environment, as an os/exec child did: the
// scenario sets that environment up (DSH_BIN, a script's DSH_TOOL_ENDPOINT and
// token, the proxy variables), so the harness filter of BuildEnv, which drops
// every DSH_ name, does not apply to it.

// hostEnv is the driver's whole environment, which its children inherit.
func hostEnv() subprocess.Env { return subprocess.Env(os.Environ()) }

// lookPath resolves name on the driver's PATH to an absolute path, as the starter
// requires of Argv[0].
func lookPath(name string) (string, error) { return subprocess.Lookup(name, hostEnv()) }

// dshBin is the dsh a driver verb calls: $DSH_BIN, else dsh on PATH.
func dshBin(verb string) (string, error) {
	if bin := os.Getenv("DSH_BIN"); bin != "" {
		return bin, nil
	}
	bin, err := lookPath("dsh")
	if err != nil {
		return "", Usagef("%s needs $DSH_BIN or dsh on PATH: %v", verb, err)
	}
	return bin, nil
}

// driverLaunch is the sandbox plan of a program the driver starts: its own
// trusted child, for why.
func driverLaunch(why string) sandbox.Launch { return sandbox.Trusted("scenario driver: " + why) }

// driverRun runs spec, one of the driver's own commands, to completion: a nil
// Env is the driver's whole environment, a nil stream is captured, and any exit
// code is a result, not an error (subprocess.Run).
func driverRun(ctx context.Context, spec subprocess.Spec) (subprocess.Result, error) {
	if spec.Env == nil {
		spec.Env = hostEnv()
	}
	return subprocess.Run(ctx, spec, subprocess.RunOptions{})
}

// combined is a finished run's standard output followed by its standard error.
func combined(res subprocess.Result) []byte {
	return append(append([]byte(nil), res.Stdout.Bytes...), res.Stderr.Bytes...)
}

// scriptServe starts `serve --home root --proc proc <flags>` and returns once
// it is up, with the function stopping it.
func scriptServe(root, proc string, flags []string, stderr io.Writer) (func() error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// The serve outlives this call, so its start context never ends; stop ends it.
	serve, err := subprocess.Start(context.Background(), subprocess.Spec{
		Argv:   append([]string{exe, "serve", "--home", root, "--proc", proc}, flags...),
		Env:    hostEnv(),
		Stdout: stderr, Stderr: stderr,
		Launch: driverLaunch("its own serve of a scenario home"),
	})
	if err != nil {
		return nil, err
	}
	stop := func() error {
		if _, kerr := Kill(root, proc); kerr != nil {
			_ = serve.Kill()
		}
		select {
		case <-serve.Exited():
			return nil
		case <-time.After(30 * time.Second):
			_ = serve.Kill()
			return fmt.Errorf("the %s serve did not stop within 30s", proc)
		}
	}
	for {
		if _, err := ReadState(root, proc); err == nil {
			return stop, nil
		}
		select {
		case <-serve.Exited():
			return nil, fmt.Errorf("the %s serve exited before it came up: %v", proc, serve.Wait())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// tools2LogMain is `tools2-log --home H --session S`: the log tools2-run saved.
func tools2LogMain(args []string, stdout, stderr io.Writer) int {
	return savedLogMain("tools2-log", tools2LogFile, args, stdout, stderr)
}
