//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/json"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// Cli3Script is the serve --script of DH-E-CLI-3
// (TestScriptsSeeDocumentedToolStatuses): the shell tool of tools3 with
// script calling on (program.mode), whose one call runs the script file
// cli3ScriptFile through the platform's shell, then "Done.".
const Cli3Script = "cli3"

// Cli3CallID is the shell call's id the script reply carries.
const Cli3CallID = "c3-script"

func cli3ScriptFile(root, proc string) string {
	ext := ".sh"
	if runtime.GOOS == "windows" {
		ext = ".ps1"
	}
	return filepath.Join(StateDir(root), proc+".cli3"+ext)
}

// cli3ScriptText is the script DH-E-CLI-3 describes: a call that succeeds with
// its one-line text picked raw (glob finding nothing: every file tool's text
// carries the absolute workspace path, which the fixed PICK input cannot hold),
// a call policy denies (web_fetch of the metadata address) and a call of an
// unknown tool, each followed by its exit status, then the picked text.
func cli3ScriptText() string {
	if runtime.GOOS == "windows" {
		return "$p = dsh tool call glob --arg pattern=*.s73-none --pick /parts/0/text/text\n\"status=$LASTEXITCODE\"\n" +
			"dsh tool call web_fetch --arg url=http://169.254.169.254/\n\"status=$LASTEXITCODE\"\n" +
			"dsh tool call s73_no_such_tool\n\"status=$LASTEXITCODE\"\n" +
			"\"picked=$p\"\n"
	}
	return "p=$(dsh tool call glob --arg 'pattern=*.s73-none' --pick /parts/0/text/text)\necho \"status=$?\"\n" +
		"dsh tool call web_fetch --arg url=http://169.254.169.254/\necho \"status=$?\"\n" +
		"dsh tool call s73_no_such_tool\necho \"status=$?\"\n" +
		"echo \"picked=$p\"\n"
}

// writeCli3Layer is the tools3 layer plus program.mode naming the shell.
func writeCli3Layer(root, proc string) (string, error) {
	base, err := writeTools3Layer(root, proc)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(base)
	if err != nil {
		return "", err
	}
	layer := string(raw) + "- insert:\n    - id: cli3.program\n      name: program.mode\n      config:\n        hosts: [" + Tools3Shell() + "]\n" +
		"    - id: cli3.fs\n      name: fs.tools\n" +
		"    - id: web.service\n      name: web.service\n" +
		"    - id: web.fetch.http\n      name: web.fetch.http\n" +
		"    - id: cli3.web\n      name: tool.web\n"
	path := filepath.Join(StateDir(root), proc+".cli3.yml")
	return path, writeFile(path, []byte(layer))
}

func cli3Replies(script string) [][]any {
	cmd := ". '" + strings.ReplaceAll(script, "'", `'\''`) + "'"
	if runtime.GOOS == "windows" {
		cmd = "& '" + strings.ReplaceAll(script, "'", "''") + "'"
	}
	return [][]any{
		{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": Cli3CallID, "name": Tools3Shell(), "args": map[string]any{"command": cmd}}}},
		textReply("Done."),
	}
}

// cli3Proc is the serve cli3-run starts.
const cli3Proc = "c3"

func cli3LogFile(root, session string) string {
	return filepath.Join(StateDir(root), "cli3."+session+".log")
}

// cli3RunMain is `cli3-run --home H [--workspace W]`: it serves dsh with the
// cli3 script, runs the script turn (cli3-call), saves the session's log as
// the log verb prints it for cli3-log, stops the serve and prints the turn's
// lines.
func cli3RunMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cli3-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	workspace := fs.String("workspace", "", "the sessions' working directory")
	if err := fs.Parse(args); err != nil || *root == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: cli3-run --home H [--workspace W]")
		return ExitUsage
	}
	lines, err := cli3Run(*root, *workspace, stderr)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %s: %v\n", refusalCode(err), err)
		return ExitRefused
	}
	return 0
}

func cli3Run(root, workspace string, stderr io.Writer) (lines []string, err error) {
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	argv := []string{"serve", "--home", root, "--proc", cli3Proc, "--script", Cli3Script}
	if workspace != "" {
		argv = append(argv, "--workspace", workspace)
	}
	// The deferred stop below waits for the serve to exit; the start context
	// ends only after it, so the starter's own stop ladder never races it.
	life, end := context.WithCancel(context.Background())
	defer end()
	serve, err := subprocess.Start(life, subprocess.Spec{
		Argv:   append([]string{exe}, argv...),
		Env:    hostEnv(),
		Stdout: stderr, Stderr: stderr,
		Launch: driverLaunch("its own serve of a scenario home"),
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		if _, kerr := Kill(root, cli3Proc); kerr != nil {
			_ = serve.Kill()
		}
		select {
		case <-serve.Exited():
		case <-time.After(30 * time.Second):
			_ = serve.Kill()
			err = errors.Join(err, errors.New("the cli3 serve did not stop within 30s"))
		}
	}()
	for {
		if _, err := ReadState(root, cli3Proc); err == nil {
			break
		}
		select {
		case <-serve.Exited():
			return nil, fmt.Errorf("the cli3 serve exited before it came up: %v", serve.Wait())
		case <-time.After(50 * time.Millisecond):
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), TurnWait)
	defer cancel()
	if lines, err = Send(ctx, root, cli3Proc, Call{Verb: "cli3-call"}); err != nil {
		return lines, err
	}
	var session string
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "session="); ok {
			session = v
		}
	}
	log, err := Send(ctx, root, cli3Proc, Call{Verb: "log", Session: session})
	if err != nil {
		return lines, err
	}
	return lines, writeFile(cli3LogFile(root, session), []byte(strings.Join(log, "\n")+"\n"))
}

// cli3LogMain is `cli3-log --home H --session S`: the log cli3-run saved.
func cli3LogMain(args []string, stdout, stderr io.Writer) int {
	return savedLogMain("cli3-log", cli3LogFile, args, stdout, stderr)
}

// savedLogMain is `<verb> --home H --session S`: it prints the log file
// names for the session.
func savedLogMain(verb string, file func(root, session string) string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	session := fs.String("session", "", "the session id")
	if err := fs.Parse(args); err != nil || *root == "" || *session == "" || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "usage: %s --home H --session S\n", verb)
		return ExitUsage
	}
	abs, err := filepath.Abs(*root)
	if err == nil {
		var raw []byte
		if raw, err = os.ReadFile(file(abs, *session)); err == nil {
			_, err = stdout.Write(raw)
		}
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: driver/failed: %v\n", err)
		return ExitRefused
	}
	return 0
}

// cli3Call runs the script turn in a new session and prints session=, shell=
// and the lines of the shell call's result text.
func (s *server) cli3Call(ctx context.Context, _ Call) ([]string, error) {
	if s.script != Cli3Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Cli3Script)
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	lines := []string{"session=" + ses.ID, "shell=" + Cli3CallID}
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

// cli3Output is the output field of the shell result a tool/result event's
// message carries.
func cli3Output(data []byte) (string, error) {
	var ev struct {
		Message struct {
			Blocks []struct {
				ToolResult struct {
					Parts []struct {
						Text struct {
							Text string `json:"text"`
						} `json:"text"`
					} `json:"parts"`
				} `json:"tool_result"`
			} `json:"blocks"`
		} `json:"message"`
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return "", err
	}
	if len(ev.Message.Blocks) == 0 || len(ev.Message.Blocks[0].ToolResult.Parts) == 0 {
		return "", Refusef("driver/failed", "the shell call's tool/result carries no text: %s", data)
	}
	var res struct {
		Output *string `json:"output"`
	}
	if err := json.Unmarshal([]byte(ev.Message.Blocks[0].ToolResult.Parts[0].Text.Text), &res); err != nil || res.Output == nil {
		return "", Refusef("driver/failed", "the shell call's result is not a shell outcome with output (%v): %.400s", err, ev.Message.Blocks[0].ToolResult.Parts[0].Text.Text)
	}
	return *res.Output, nil
}

// cli3PersonNetns runs $1 tool call and $1 tool list in a fresh network
// namespace (lo plus a dummy d0 holding the default routes), after a
// calibration dial that must move the counters, and prints call=, list= and
// tx= (lo and d0 packets sent while dsh ran).
const cli3PersonNetns = `set -eu
PATH="$PATH:/usr/sbin:/sbin"
ip link set lo up
ip link add d0 type dummy
ip link set d0 up
ip addr add 10.99.0.1/24 dev d0
ip route add default via 10.99.0.2
ip -6 addr add fd99::1/64 dev d0 nodad
ip -6 route add default via fd99::2 dev d0
tx() { awk '$1=="lo:"||$1=="d0:"{n+=$10} END{print n+0}' /proc/net/dev; }
c0=$(tx)
timeout 1 bash -c 'exec 3<>/dev/tcp/10.99.0.3/9' 2>/dev/null || true
sleep 0.2
echo "calibration=$(( $(tx) - c0 ))"
t0=$(tx)
set +e
"$1" tool call s73_person; echo "call=$?"
"$1" tool list; echo "list=$?"
sleep 0.2
echo "tx=$(( $(tx) - t0 ))"
`

// cli3PersonMain is `cli3-person --home H`: DH-E-CLI-3's person runs dsh tool
// call and dsh tool list in a plain shell (no DSH_TOOL_* in the environment)
// and prints call=, list= and connections=. Connection attempts are observed
// two ways: every proxy variable points at a counting loopback listener (all
// platforms), and on Linux both commands run in a fresh network namespace
// whose lo and d0 packet counters must not move (a calibration dial proves
// they count).
func cli3PersonMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cli3-person", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home (the commands' working directory)")
	if err := fs.Parse(args); err != nil || *root == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: cli3-person --home H")
		return ExitUsage
	}
	lines, err := cli3Person(*root, stderr)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %s: %v\n", refusalCode(err), err)
		return ExitRefused
	}
	return 0
}

func cli3Person(root string, stderr io.Writer) ([]string, error) {
	bin, err := dshBin("cli3-person")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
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
	proxy := "http://" + ln.Addr().String()
	var env subprocess.Env
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		if !strings.HasPrefix(strings.ToUpper(k), "DSH_TOOL_") {
			env = append(env, kv)
		}
	}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		env = append(env, k+"="+proxy)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var lines []string
	var packets int64
	if runtime.GOOS == "linux" {
		unshare, err := lookPath("unshare")
		if err != nil {
			return nil, fmt.Errorf("the network namespace run failed (unshare -rn is needed to observe connections): %v", err)
		}
		res, err := driverRun(ctx, subprocess.Spec{
			Launch: driverLaunch("the cli3 person's dsh in a network namespace of its own"),
			Argv:   []string{unshare, "-rn", "bash", "-c", cli3PersonNetns, "cli3-person", bin},
			Dir:    root, Env: env, Stderr: stderr,
		})
		out := res.Stdout.Bytes
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit status %d", res.ExitCode)
		}
		if err != nil {
			return nil, fmt.Errorf("the network namespace run failed (unshare -rn is needed to observe connections): %v: %s", err, out)
		}
		got := map[string]string{}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
				got[k] = v
			}
		}
		if c, _ := strconv.Atoi(got["calibration"]); c <= 0 {
			return nil, Refusef("driver/failed", "the calibration dial moved no packet counter (%q): the namespace does not observe connections", got["calibration"])
		}
		if packets, err = strconv.ParseInt(got["tx"], 10, 64); err != nil {
			return nil, Refusef("driver/failed", "no packet count from the namespace run: %s", out)
		}
		lines = append(lines, "call="+got["call"], "list="+got["list"])
	} else {
		for _, c := range [][]string{{"call", "tool", "call", "s73_person"}, {"list", "tool", "list"}} {
			res, err := driverRun(ctx, subprocess.Spec{
				Launch: driverLaunch("the cli3 person's dsh call"),
				Argv:   append([]string{bin}, c[1:]...),
				Dir:    root, Env: env, Stdout: stderr, Stderr: stderr,
			})
			if err != nil {
				return lines, err
			}
			lines = append(lines, c[0]+"="+strconv.Itoa(res.ExitCode))
		}
	}
	return append(lines, "connections="+strconv.FormatInt(accepted.Load()+packets, 10)), nil
}
