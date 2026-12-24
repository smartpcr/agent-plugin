package hooks

import (
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
)

// powershellFailed is what pwsh exits with when its last command failed or an
// error ended the line. A script may also choose it.
const powershellFailed = 1

// powershellNoStart matches the errors of a command that never ran: it is not
// there, is no program, may not run here, or requires another PowerShell.
const powershellNoStart = `'^(CommandNotFound|ApplicationFailed|PSSecurity|ScriptRequires)Exception$'`

// powershellPrologue reports <name>!absent when $ErrorActionPreference = 'Stop'
// made a missing program end the line, so that powershellEpilogue never ran. Only
// then is the newest error an exception and not the record of one. It watches the
// exit because a try or a trap around the line would change it: inside one,
// PowerShell stops at errors it otherwise goes on after.
const powershellPrologue = `$null = Register-EngineEvent PowerShell.Exiting -SupportEvent -Action { Set-StrictMode -Off; $e = $global:Error[0]; ` +
	`if ($e -is [Exception] -and -not $e.ErrorRecord.InvocationInfo.ScriptName -and $e.GetType().Name -match ` + powershellNoStart + `) ` +
	`{ [Console]::Error.Write('NAME!absent' + [char]10) } }; `

// powershellEpilogue ends a line that did not exit by itself with the exit code of
// its last command, which pwsh -Command turns into 1. An earlier command's code
// does not count, except the 2 of a guard: $? is true after a function or a script
// block that ran one, and its block must not be lost.
//
// A line whose last command failed, with a command of its own that did not start
// as its newest error, reports <name>!absent. One that a script did not find is the
// script's affair, as is a script's exit code after text it could not parse. Where
// the language mode forbids the report, 2 blocks in its place.
const powershellEpilogue = "\n\n" + `$__dsh_ok = $?; Set-StrictMode -Off; $ErrorActionPreference = 'Continue'; $__dsh_r = $global:LASTEXITCODE; ` +
	`if ($__dsh_r -eq 2) { exit 2 }; if ($__dsh_ok) { exit 0 }; $__dsh_e = $global:Error[0]; $__dsh_c = $__dsh_e.CategoryInfo; ` +
	`if (-not $__dsh_c.Activity -and (($__dsh_c.Reason -match ` + powershellNoStart + ` -and -not $__dsh_e.InvocationInfo.ScriptName) -or ` +
	`($__dsh_c.Reason -eq 'ParseException' -and -not $__dsh_r))) ` +
	`{ try { [Console]::Error.Write('NAME!absent' + [char]10) } catch { exit 2 }; exit 1 }; ` +
	`if ($__dsh_r) { exit $__dsh_r }; exit 1`

// powershellArgv runs line in pwsh, which reports under name. A line that must
// open its script, as one with param, gets no prologue.
func powershellArgv(line, name string) []string {
	text := line + strings.ReplaceAll(powershellEpilogue, "NAME", name)
	if !pwsh.FirstStatement(line) {
		text = strings.ReplaceAll(powershellPrologue, "NAME", name) + text
	}
	return []string{"pwsh", "-NoProfile", "-NonInteractive", "-Command", text}
}
