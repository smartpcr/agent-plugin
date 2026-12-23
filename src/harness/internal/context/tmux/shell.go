package tmux

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
)

// ShellProbe is the Probe through the shell seam (DH-D-EXEC-8): the bash
// executor runs the command under the session's resolved sandbox policy, so a
// probe the policy denies fails like any denied command.
type ShellProbe struct {
	Shells   *shellexec.Registry
	Resolver sandbox.Resolver
}

// Probe runs command once for a's session and returns its exit status and
// stdout; a run that did not exit by itself is an error.
func (p ShellProbe) Probe(ctx context.Context, a agent.Ref, command string, env []string) (Answer, error) {
	if p.Shells == nil || p.Resolver == nil {
		return Answer{}, fmt.Errorf("no shell seam")
	}
	if a.Session == "" {
		return Answer{}, fmt.Errorf("a probe needs a session")
	}
	e, err := p.Shells.Get(shellexec.Bash)
	if err != nil {
		return Answer{}, err
	}
	pol, err := p.Resolver.Resolve(ctx, sandbox.Request{Session: a.Session})
	if err != nil {
		return Answer{}, err
	}
	var timeout time.Duration
	if d, ok := ctx.Deadline(); ok {
		timeout = time.Until(d)
	}
	x, err := e.Start(ctx, shellexec.Request{
		Shell:       shellexec.Bash,
		Command:     command,
		Env:         env,
		Timeout:     timeout,
		Description: "read the tmux pane's location",
		Policy:      pol,
		Owner:       string(a.Session),
	})
	if err != nil {
		return Answer{}, err
	}
	o, err := x.Wait(ctx)
	if err != nil {
		lim := e.Limits()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lim.Grace+lim.Drain+time.Second)
		defer cancel()
		_, _ = x.Stop(sctx, context.Cause(ctx))
		return Answer{}, err
	}
	if o.Kind != shellexec.Exited {
		if o.Err != nil {
			return Answer{}, o.Err
		}
		return Answer{}, fmt.Errorf("the probe %s", o.Kind)
	}
	return Answer{ExitCode: o.ExitCode, Stdout: string(o.Stdout.Tail)}, nil
}

// HostFromEnv is the host's Host: TMUX and TMUX_PANE from getenv, and the
// controlling terminal the host's standard streams name. Only Linux reads the
// terminal (/proc/self/fd); elsewhere TTY is "", so the contributor does
// nothing (Windows has no tmux pane; macOS is not a supported M5 platform).
func HostFromEnv(getenv func(string) string) Host {
	h := Host{TMUX: getenv("TMUX"), Pane: getenv("TMUX_PANE")}
	if runtime.GOOS == "linux" {
		h.TTY = linuxTTY()
	}
	return h
}

// linuxTTY is the first of the host's standard streams that is a
// pseudo-terminal or console, read through /proc/self/fd.
func linuxTTY() string {
	for _, fd := range []string{"0", "1", "2"} {
		t, err := os.Readlink(filepath.Join("/proc/self/fd", fd))
		if err == nil && isTTYPath(t) {
			return t
		}
	}
	return ""
}

// isTTYPath reports a terminal device path: /dev/pts/N or /dev/ttyN.
func isTTYPath(p string) bool {
	dir, base := path.Dir(p), path.Base(p)
	return (dir == "/dev/pts" && base != "ptmx") || (dir == "/dev" && len(base) > 3 && base[:3] == "tty")
}
