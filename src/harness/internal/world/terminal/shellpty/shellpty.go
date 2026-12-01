// Package shellpty is the terminal backend that runs an interactive shell in a
// pseudo-terminal (DH-D-EXEC-7, C114): bash on POSIX, pwsh anywhere. The shell
// starts without profiles and with a controlled prompt that prints the OSC 133;D
// marker before its fixed text, so the terminal service can tell when it waits.
// Spawning goes through world/subprocess (SP-12).
package shellpty

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Dialect is the shell a backend runs.
type Dialect string

const (
	Bash Dialect = "bash"
	Pwsh Dialect = "pwsh"
)

// ReasonDialect refuses a dialect the backend does not know.
const ReasonDialect herr.Reason = "shellpty/unknown-dialect"

// TermType is the TERM the shell is given.
const TermType = "xterm-256color"

// Prompt texts the controlled prompts print after the marker.
const (
	BashPrompt = "dsh$ "
	PwshPrompt = "dsh> "
)

// Config is one shell backend.
type Config struct {
	Dialect Dialect
	// Path is the shell; empty looks the dialect's name up on Env's PATH.
	Path string
	// Args replace the dialect's launch arguments when set.
	Args []string
	// Env is the shell's whole environment (subprocess.BuildEnv); TERM and the
	// prompt variables are set on top.
	Env    subprocess.Env
	Dir    string
	Launch sandbox.Launch
}

// Backend starts Config's shell.
type Backend struct{ cfg Config }

var _ terminal.Backend = (*Backend)(nil)

// New returns the backend for cfg.
func New(cfg Config) (*Backend, error) {
	if cfg.Dialect != Bash && cfg.Dialect != Pwsh {
		return nil, herr.Newf(ReasonDialect, "no shell dialect %q", cfg.Dialect)
	}
	return &Backend{cfg: cfg}, nil
}

// Prompt is the controlled prompt's text.
func (b *Backend) Prompt() string {
	if b.cfg.Dialect == Bash {
		return BashPrompt
	}
	return PwshPrompt
}

// Argv is the shell's command line.
func (b *Backend) Argv() ([]string, error) {
	path := b.cfg.Path
	if path == "" {
		p, err := subprocess.Lookup(string(b.cfg.Dialect), b.cfg.Env)
		if err != nil {
			return nil, err
		}
		path = p
	}
	args := b.cfg.Args
	if args == nil {
		args = launchArgs(b.cfg.Dialect)
	}
	return append([]string{path}, args...), nil
}

// launchArgs: no profile, no rc, interactive; pwsh's bootstrap uses core types
// only, so it works whatever modules are installed.
func launchArgs(d Dialect) []string {
	if d == Bash {
		return []string{"--noprofile", "--norc", "-i"}
	}
	return []string{"-NoLogo", "-NoProfile", "-NoExit", "-Command", pwshBootstrap}
}

const pwshBootstrap = `[Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); ` +
	`Remove-Module PSReadLine -ErrorAction SilentlyContinue; ` +
	`function global:prompt { "$([char]27)]133;D$([char]7)` + PwshPrompt + `" }`

// env is the shell's environment: TERM, and for bash the controlled prompt.
func (b *Backend) env() subprocess.Env {
	e := b.cfg.Env.With("TERM", TermType)
	if b.cfg.Dialect == Bash {
		e = e.With("PS1", `\[\e]133;D\a\]`+BashPrompt).With("PS2", "").With("PROMPT_COMMAND", "").With("HISTFILE", "")
	}
	return e
}

// Start runs the shell in a PTY of size.
func (b *Backend) Start(ctx context.Context, size proc.Size) (terminal.Conn, error) {
	argv, err := b.Argv()
	if err != nil {
		return nil, err
	}
	t, err := subprocess.StartTerminal(ctx, subprocess.Spec{Argv: argv, Env: b.env(), Dir: b.cfg.Dir, Launch: b.cfg.Launch}, size)
	if err != nil {
		return nil, err
	}
	return t, nil
}
