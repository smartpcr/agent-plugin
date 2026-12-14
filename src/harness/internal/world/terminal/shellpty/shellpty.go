// Package shellpty is the terminal backend that runs an interactive shell in a
// pseudo-terminal (DH-D-EXEC-7, C114): bash on POSIX, pwsh anywhere. The shell
// starts without profiles and with a controlled prompt that prints the OSC 133;D
// marker before its fixed text, so the terminal service can tell when it waits.
// Spawning goes through world/subprocess (SP-12).
package shellpty

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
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
	Env subprocess.Env
	// Dir is the starting directory when the StartRequest names none.
	Dir string
	// Launch is the sandbox plan of every shell; Plan, when set, makes one per
	// start instead (the owner's policy).
	Launch sandbox.Launch
	Plan   func(ctx context.Context, req terminal.StartRequest, argv []string) (sandbox.Launch, error)
	// RunDir, when set, installs __dsh_run (DH-ADR-EXEC-6): `__dsh_run <nonce>`
	// (pwsh: `. __dsh_run <nonce>`) prints StartTag+nonce, applies and removes
	// the sidecar RunDir/<nonce>.env, runs RunDir/<nonce> in the shell itself
	// (RunDir may be read-only to the shell: the opener removes the files too),
	// unsets the sidecar's variables and prints EndTag+nonce, the exit status
	// and the working directory.
	RunDir string
}

// The bracket lines __dsh_run prints around a command.
const (
	StartTag = "__DSH_START_"
	EndTag   = "__DSH_END_"
)

// RunLine is the line typed to run the command file named nonce.
func RunLine(d Dialect, nonce string) string {
	if d == Pwsh {
		return ". __dsh_run " + nonce + "\r"
	}
	return "__dsh_run " + nonce + "\r"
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
		args = b.launchArgs()
	}
	return append([]string{path}, args...), nil
}

// launchArgs: no profile, no rc, interactive; pwsh's bootstrap uses core types
// only, so it works whatever modules are installed.
func (b *Backend) launchArgs() []string {
	if b.cfg.Dialect == Bash {
		return []string{"--noprofile", "--norc", "-i"}
	}
	boot := pwshBootstrap
	if b.cfg.RunDir != "" {
		boot += "; " + pwshRun
	}
	return []string{"-NoLogo", "-NoProfile", "-NoExit", "-Command", boot}
}

const pwshBootstrap = `[Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); ` +
	`Remove-Module PSReadLine -ErrorAction SilentlyContinue; ` +
	pwshCtrlC + pwshPromptFn

// pwshPromptFn is the controlled prompt. __dsh_run defines it again after each
// command, so a command that redefines prompt does not hide completion
// (DH-ADR-EXEC-6).
const pwshPromptFn = `function global:prompt { "$([char]27)]133;D$([char]7)` + PwshPrompt + `" }`

// pwshCtrlC clears the "ignore Ctrl+C" flag pwsh is started with (a process
// group of its own, Spec.IgnoreCtrlC), so the Ctrl-C byte interrupts a command
// (DH-ADR-EXEC-6). pwsh must start with the flag set and clear it here: started
// with Ctrl+C handled, as it would inherit from a host that handles it (one
// started by a service or WMI), a Ctrl-C on its console ends the shell with
// STATUS_CONTROL_C_EXIT instead of stopping the command, and clearing the flag
// later does not change that. The P/Invoke is declared with core types
// (System.Reflection.Emit), not Add-Type: Add-Type loads a module and compiles
// C# with Roslyn in every new shell, seconds of CPU that on a loaded host
// pushed the first prompt past the open bound. It runs in a child scope, so
// the shell's variables are untouched; where it is refused
// (ConstrainedLanguage) it is skipped.
const pwshCtrlC = `if ([Environment]::OSVersion.Platform -eq 'Win32NT') { try { & { ` +
	`$t = [Reflection.Emit.AssemblyBuilder]::DefineDynamicAssembly([Reflection.AssemblyName]::new('DshConsole'), 'Run').DefineDynamicModule('DshConsole').DefineType('DshConsole.Ctrl', 'Public, Sealed, Abstract'); ` +
	`[void]$t.DefinePInvokeMethod('SetConsoleCtrlHandler', 'kernel32.dll', 'Public, Static, PinvokeImpl', 'Standard', [bool], [Type[]]@([IntPtr], [bool]), 'Winapi', 'Auto'); ` +
	`[void]($t.CreateType())::SetConsoleCtrlHandler([IntPtr]::Zero, $false) } } catch { } }; `

// pwshRun is dot-sourced, so the command runs in the global scope and its
// variables and functions persist; its own variables are removed at the end.
// The status is pwsh -Command's: the native exit code when the last statement
// failed and set one, else 1 when it failed ($? false, as after Write-Error or
// a non-terminating cmdlet error) or threw, else 0.
const pwshRun = `function global:__dsh_run([string]$__dsh_n) { ` +
	`$__dsh_f = Join-Path $env:DSH_RUN_DIR $__dsh_n; $__dsh_v = @(); $__dsh_s = 0; ` +
	`Write-Host ('` + StartTag + `' + $__dsh_n); ` +
	`if (Test-Path -LiteralPath "$__dsh_f.env") { foreach ($__dsh_l in [IO.File]::ReadAllLines("$__dsh_f.env")) { ` +
	`$__dsh_p = $__dsh_l.Split([char]61, 2); [Environment]::SetEnvironmentVariable($__dsh_p[0], $__dsh_p[1]); $__dsh_v += $__dsh_p[0] }; ` +
	`try { [IO.File]::Delete("$__dsh_f.env") } catch { } }; ` +
	`$global:LASTEXITCODE = 0; $global:__dsh_ok = $true; ` +
	`try { Invoke-Expression ([IO.File]::ReadAllText($__dsh_f) + [Environment]::NewLine + '$global:__dsh_ok = $?') | Out-Host; ` +
	`if (-not $global:__dsh_ok) { $__dsh_s = if ($global:LASTEXITCODE) { $global:LASTEXITCODE } else { 1 } } } ` +
	`catch { $_ | Out-Host; $__dsh_s = 1 }; ` +
	`try { [IO.File]::Delete($__dsh_f) } catch { }; foreach ($__dsh_k in $__dsh_v) { [Environment]::SetEnvironmentVariable($__dsh_k, $null) }; ` +
	`Write-Host ([Environment]::NewLine + '` + EndTag + `' + $__dsh_n + ' ' + $__dsh_s + ' ' + (Get-Location).ProviderPath); ` +
	`Remove-Variable __dsh_* -ErrorAction SilentlyContinue; Remove-Variable __dsh_ok -Scope Global -ErrorAction SilentlyContinue; ` +
	pwshPromptFn + ` }`

// bashRun is exported to bash as a function (BASH_FUNC___dsh_run%%), which
// --norc does not stop. The file is sourced, so cd, exports and functions persist.
const bashRun = `() { local __dsh_f="$DSH_RUN_DIR/$1" __dsh_s; __dsh_vars=; ` +
	`printf '%s%s\n' ` + StartTag + ` "$1"; ` +
	`if [ -f "$__dsh_f.env" ]; then . "$__dsh_f.env"; rm -f "$__dsh_f.env" 2>/dev/null; fi; ` +
	`. "$__dsh_f"; __dsh_s=$?; rm -f "$__dsh_f" 2>/dev/null; ` +
	`[ -n "$__dsh_vars" ] && unset $__dsh_vars; unset __dsh_vars; ` +
	`printf '\n%s%s %d %s\n' ` + EndTag + ` "$1" "$__dsh_s" "$PWD"; }`

// env is the shell's environment: TERM, and for bash the controlled prompt.
func (b *Backend) env() subprocess.Env {
	e := b.cfg.Env.With("TERM", TermType)
	if b.cfg.RunDir != "" {
		e = e.With("DSH_RUN_DIR", b.cfg.RunDir)
	}
	if b.cfg.Dialect == Bash {
		e = e.With("PS1", `\[\e]133;D\a\]`+BashPrompt).With("PS2", "").With("PROMPT_COMMAND", "").With("HISTFILE", "")
		if b.cfg.RunDir != "" {
			e = e.With("BASH_FUNC___dsh_run%%", bashRun)
		}
	}
	return e
}

// Start runs the shell in a PTY of req.Size, in req.Dir when set.
func (b *Backend) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	argv, err := b.Argv()
	if err != nil {
		return nil, err
	}
	launch := b.cfg.Launch
	if b.cfg.Plan != nil {
		if launch, err = b.cfg.Plan(ctx, req, argv); err != nil {
			return nil, err
		}
	}
	dir := req.Dir
	if dir == "" {
		dir = b.cfg.Dir
	}
	t, err := subprocess.StartTerminal(ctx, subprocess.Spec{Argv: argv, Env: b.env(), Dir: dir, Launch: launch, IgnoreCtrlC: b.cfg.Dialect == Pwsh}, req.Size)
	if err != nil {
		return nil, err
	}
	return t, nil
}
