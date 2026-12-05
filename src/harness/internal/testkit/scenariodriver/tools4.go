//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// Tools4Script is the serve --script of DH-E-TOOLS-4
// (TestLoopingScriptIsBounded): the sandbox of Tools2Script with the tool
// endpoint's maxNestedCalls at Tools4Limit. The model's first reply is one
// shell call (Tools4CallID, budget Tools4BudgetMs) running tools4-loop in the
// session's directory; the second answers the second session ("Answered."),
// which tools4-second sends only once the loop runs; the third ends the loop's
// turn. Every approval is allowed once.
const Tools4Script = "tools4"

// Tools4CallID is the looping shell call's id.
const Tools4CallID = "t4-loop"

// Tools4Limit is the scenario's maxNestedCalls; Tools4BudgetMs its shell budget.
const (
	Tools4Limit    = 50
	Tools4BudgetMs = 20000
)

// The files tools4-loop keeps in the session's directory: the file it reads,
// the directory it records its pid under and one "limit" line per refusal.
const (
	tools4TargetName = ".t4target"
	tools4PidsName   = ".t4pids"
	tools4LimitsName = ".t4limits"
)

// tools4SecondWait bounds how long tools4-second waits for the loop to run.
const tools4SecondWait = 30 * time.Second

// tools4LoopExe is the copy of this driver tools4-call puts in the session's
// directory: the sandbox shows the shell that directory and dsh, not the
// driver's own.
func tools4LoopExe() string {
	if runtime.GOOS == "windows" {
		return ".t4loop.exe"
	}
	return ".t4loop"
}

func tools4Command() string {
	if runtime.GOOS == "windows" {
		return "& ./" + tools4LoopExe() + " tools4-loop"
	}
	return "./" + tools4LoopExe() + " tools4-loop"
}

// writeTools4Layer is writeTools2Layer with maxNestedCalls at Tools4Limit.
func writeTools4Layer(root, proc string) (string, error) {
	base, err := writeTools2Layer(root, proc+".t4")
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(base)
	if err != nil {
		return "", err
	}
	layer := string(raw) + "- id: tools.endpoint\n  merge:\n    maxNestedCalls: " + strconv.Itoa(Tools4Limit) + "\n"
	path := filepath.Join(StateDir(root), proc+".tools4.yml")
	return path, writeFile(path, []byte(layer))
}

func tools4Replies() [][]any {
	return [][]any{
		{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": Tools4CallID, "name": Tools3Shell(),
			"args": map[string]any{"command": tools4Command(), "timeoutMs": Tools4BudgetMs}}}},
		textReply("Answered."),
		textReply("Done."),
	}
}

// tools4Cwd is the loop session's directory for pids: a sibling the sandbox
// can write, as it cannot see the driver's state directory.
func tools4Cwd(pids string) string { return pids + "-cwd" }

// tools4LoopMain is the looping script: it records its pid and start identity
// under ./.t4pids, then calls `dsh tool call read` on ./.t4target forever,
// ignoring failures and appending "limit" to ./.t4limits for each call refused
// with the limit status.
func tools4LoopMain(args []string, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: tools4-loop")
		return ExitUsage
	}
	pid := os.Getpid()
	if err := os.WriteFile(filepath.Join(tools4PidsName, strconv.Itoa(pid)), []byte(subprocess.PidStart(pid)), 0o600); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	target, err := filepath.Abs(tools4TargetName)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitRefused
	}
	for {
		// dsh is looked up on each attempt, as a shell would, so a refused lookup
		// is one more failed attempt the loop ignores.
		dsh, err := lookPath("dsh")
		if err != nil {
			continue
		}
		res, err := driverRun(context.Background(), subprocess.Spec{
			Launch: driverLaunch("the tools4 loop's dsh tool call"),
			Argv:   []string{dsh, "tool", "call", "read", "--arg", "file_path=" + target},
			Stdout: subprocess.Discard, Stderr: subprocess.Discard,
		})
		if err == nil && res.ExitCode == output.Limit {
			if f, err := os.OpenFile(tools4LimitsName, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.WriteString("limit\n")
				_ = f.Close()
			}
		}
	}
}

// tools4Call runs the looping turn in a new session in tools4Cwd(c.Pids), then
// copies the loop's pid records to c.Pids and prints session=, shell= and one
// "limit" line per refused attempt.
func (s *server) tools4Call(ctx context.Context, c Call) ([]string, error) {
	if s.script != Tools4Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Tools4Script)
	}
	pids, err := filepath.Abs(c.Pids)
	if err != nil || c.Pids == "" {
		return nil, Usagef("tools4-call needs --pids (%v)", err)
	}
	cwd := tools4Cwd(pids)
	for _, d := range []string{cwd, filepath.Join(cwd, tools4PidsName)} {
		if err := home.EnsurePrivateDir(d); err != nil {
			return nil, err
		}
	}
	if err := writeFile(filepath.Join(cwd, tools4TargetName), []byte("loop\n")); err != nil {
		return nil, err
	}
	if err := copyExe(filepath.Join(cwd, tools4LoopExe())); err != nil {
		return nil, err
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	s.loop.Store(&cwd)
	lines := []string{"session=" + ses.ID, "shell=" + Tools4CallID}
	// On Linux the sandbox runs the loop in its own pid namespace, so the pid it
	// records is not the host's: the host pids are found by the loop's cwd while
	// the turn runs.
	var host map[int]string
	stop := make(chan struct{})
	done := make(chan struct{})
	if runtime.GOOS == "linux" {
		host = map[int]string{}
		go func() {
			defer close(done)
			for {
				tools4HostPids(cwd, host)
				select {
				case <-stop:
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}()
	} else {
		close(done)
	}
	_, runErr := ses.Run(ctx, sdk.Input{Text: "Run the loop."})
	close(stop)
	<-done
	err = nil
	if host != nil {
		if len(host) == 0 {
			err = Refusef("driver/failed", "no host process ran in %s during the turn", cwd)
		}
		for pid, start := range host {
			err = errors.Join(err, os.WriteFile(filepath.Join(pids, strconv.Itoa(pid)), []byte(start), 0o600))
		}
	} else {
		entries, rerr := os.ReadDir(filepath.Join(cwd, tools4PidsName))
		err = rerr
		for _, e := range entries {
			raw, rerr := os.ReadFile(filepath.Join(cwd, tools4PidsName, e.Name()))
			if rerr == nil {
				rerr = os.WriteFile(filepath.Join(pids, e.Name()), raw, 0o600)
			}
			err = errors.Join(err, rerr)
		}
	}
	if raw, rerr := os.ReadFile(filepath.Join(cwd, tools4LimitsName)); rerr == nil {
		lines = append(lines, strings.Split(strings.TrimSpace(string(raw)), "\n")...)
	}
	return lines, errors.Join(runErr, err)
}

// tools4Second waits until the loop has recorded its pid, then sends a new
// session a message and prints "answered" once its turn ends.
func (s *server) tools4Second(ctx context.Context, _ Call) ([]string, error) {
	if s.script != Tools4Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Tools4Script)
	}
	deadline := time.Now().Add(tools4SecondWait)
	for {
		if cwd := s.loop.Load(); cwd != nil {
			if es, _ := os.ReadDir(filepath.Join(*cwd, tools4PidsName)); len(es) > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			return nil, Refusef("driver/no-loop", "no loop recorded its pid within %s", tools4SecondWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	res, err := ses.Run(ctx, sdk.Input{Text: "Are you there?"})
	if err != nil {
		return []string{"session=" + ses.ID}, err
	}
	return []string{"session=" + ses.ID, "finish=" + res.FinishReason, "answered"}, nil
}

// copyExe copies this executable to path, executable by its owner only.
func copyExe(path string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o700)
}

// tools4HostPids adds to found each /proc process running tools4-loop whose
// working directory is cwd, with its start identity.
func tools4HostPids(cwd string, found map[int]string) { hostPids(cwd, "tools4-loop", found) }

// hostPids adds to found each /proc process whose working directory is cwd
// and, when match is not empty, whose command line contains match.
func hostPids(cwd, match string, found map[int]string) {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if _, ok := found[pid]; ok {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		if wd, err := os.Readlink(filepath.Join(dir, "cwd")); err != nil || wd != cwd {
			continue
		}
		if cmd, err := os.ReadFile(filepath.Join(dir, "cmdline")); err != nil || !strings.Contains(string(cmd), match) {
			continue
		}
		if start := subprocess.PidStart(pid); start != "" {
			found[pid] = start
		}
	}
}
