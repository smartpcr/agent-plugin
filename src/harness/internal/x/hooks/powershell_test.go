package hooks_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

func needPwsh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("pwsh"); err != nil {
		t.Skipf("no pwsh on this lane: %v", err)
	}
}

// Whether a PowerShell line's exit code is the hook's own answer or stands for a
// program that did not start; pwsh -Command gives 1 for both.
func TestPowerShellLineOutcome(t *testing.T) {
	needPwsh(t)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"guard": "[Console]::Error.WriteLine('not that')\nexit 2\n", "own1": "exit 1\n", "own7": "exit 7\n",
		// A script goes on after a command it did not find.
		"lacks": "no-such-helper\nexit 7\n", "lacks2": "no-such-helper\nexit 2\n",
		"garbled": "if (\n", "newer": "#requires -Version 99\n",
	} {
		must(0, os.WriteFile(filepath.Join(dir, name+".ps1"), []byte(body), 0o600))
	}
	stub := "& '" + stubhook.Build(t) + "'"
	const stop = "$ErrorActionPreference = 'Stop'; "
	for _, c := range []struct {
		line   string
		exit   int // the hook's own answer, when want is ""
		want   hooks.Failure
		notice string
	}{
		{line: "& ./guard.ps1", exit: 2},
		{line: "$input | & ./guard.ps1", exit: 2},
		{line: stop + "& ./guard.ps1", exit: 2},
		{line: "Set-StrictMode -Version Latest; & ./guard.ps1 # why", exit: 2},
		{line: "function f { & ./guard.ps1 }; f", exit: 2},
		{line: "param($a) & ./guard.ps1", exit: 2},
		{line: stub + " -exit=2", exit: 2},
		{line: stub + " -exit=7", exit: 7},
		{line: "& ./own1.ps1", exit: 1},
		{line: "exit 2", exit: 2},
		{line: "& ./guard.ps1; exit 0", exit: 0},
		{line: "Get-Item no-such-file", exit: 1},
		{line: "Get-Command no-such-program", exit: 1},
		{line: "throw 'x'", exit: 1},
		// An earlier command's code does not hide the line's answer.
		{line: "& ./own1.ps1; '{\"systemMessage\":\"seen\"}'", exit: 0, notice: "seen"},
		{line: "$m = [Console]::In.ReadToEnd() | ConvertFrom-Json; @{systemMessage = $m.say} | ConvertTo-Json", exit: 0, notice: "hello"},

		{line: "& ./no-such-guard.ps1", want: hooks.FailureStart},
		{line: "no-such-program", want: hooks.FailureStart},
		{line: "& ./own7.ps1; no-such-program", want: hooks.FailureStart},
		{line: "param($a) no-such-program", want: hooks.FailureStart},
		{line: "Set-StrictMode -Version Latest; no-such-program", want: hooks.FailureStart},
		{line: stop + "& ./no-such-guard.ps1", want: hooks.FailureStart},
		{line: "& ./garbled.ps1", want: hooks.FailureStart},
		{line: "& ./newer.ps1", want: hooks.FailureStart},
		// The line, or a script, that goes on without the program answers itself.
		{line: "no-such-program; exit 7", exit: 7},
		{line: "no-such-program; 'on'", exit: 0},
		{line: stop + "try { no-such-program } catch { exit 1 }", exit: 1},
		{line: "& ./lacks.ps1", exit: 7},
		{line: "& ./lacks2.ps1", exit: 2},
		// No report can be written in this language mode: the line still blocks.
		{line: "$ExecutionContext.SessionState.LanguageMode = 'ConstrainedLanguage'; no-such-program", exit: 2},
	} {
		t.Run(c.line, func(t *testing.T) {
			t.Parallel()
			out, _ := new(hooks.Runner).Run(t.Context(), hooks.Command{PowerShell: c.line, Dir: dir, Unconfined: true}, []byte(`{"say":"hello"}`+"\n"),
				hooks.RunOptions{Point: hooks.PreToolUse})
			if out.Failure != c.want || c.want == "" && (out.Exit == nil || *out.Exit != c.exit) || out.Notice != c.notice {
				t.Errorf("%+v", out)
			}
			if strings.Contains(out.Stderr+out.Detail, "dsh-hook-") {
				t.Errorf("a report shows: %+v", out)
			}
		})
	}
}

// A guard of a hook file with shell: powershell blocks the call when its script
// exits 2, and when the script is gone.
func TestPowerShellGuardOfAHookFileBlocks(t *testing.T) {
	needPwsh(t)
	dir := t.TempDir()
	must(0, os.WriteFile(filepath.Join(dir, "guard.ps1"), []byte("[Console]::Error.WriteLine('not that')\nexit 2\n"), 0o600))
	for script, want := range map[string]string{"guard.ps1": "not that", "gone.ps1": "hooks/start-failed"} {
		t.Run(script, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hooks.json")
			must(0, os.WriteFile(path, must(json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
				"hooks": []any{map[string]any{"type": "command", "shell": "powershell", "command": "& './" + script + "'"}}}}}})), 0o600))
			p := newPlant(t, dir, refusing{}, hooks.Config{Sources: []hooks.Source{{Dialect: dialect.ClaudeCode, Path: path, Confine: hooks.ConfineNone}}}, calls(1)...)
			p.ask("go")
			if p.bodies.Load() != 0 || !strings.Contains(p.sent(1), want) {
				t.Errorf("the tool ran %d times; the model was told %s", p.bodies.Load(), p.sent(1))
			}
		})
	}
}

// The path placeholders of a shell: powershell command name the environment's
// values, and a path with a space, a quote or a $ is not parsed as code.
func TestPowerShellPathPlaceholders(t *testing.T) {
	needPwsh(t)
	project, plugin := filepath.Join(t.TempDir(), "it's my $HOME project"), filepath.Join(t.TempDir(), "it's my $HOME plugin")
	for dir, says := range map[string]string{project: "project says no", plugin: "plugin says no"} {
		must(0, os.Mkdir(dir, 0o700))
		must(0, os.WriteFile(filepath.Join(dir, "guard.ps1"), []byte("[Console]::Error.WriteLine('"+says+"')\nexit 2\n"), 0o600))
	}
	for name, want := range map[string]string{"CLAUDE_PROJECT_DIR": "project says no", "CLAUDE_PLUGIN_ROOT": "plugin says no"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hooks.json")
			must(0, os.WriteFile(path, must(json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
				"hooks": []any{map[string]any{"type": "command", "shell": "powershell", "command": `& "${` + name + `}/guard.ps1"`}}}}}})), 0o600))
			p := newPlant(t, project, refusing{}, hooks.Config{Sources: []hooks.Source{{Dialect: dialect.ClaudeCode, Path: path, PluginRoot: plugin, Confine: hooks.ConfineNone}}}, calls(1)...)
			p.ask("go")
			if p.bodies.Load() != 0 || !strings.Contains(p.sent(1), want) {
				t.Errorf("the tool ran %d times; the model was told %s", p.bodies.Load(), p.sent(1))
			}
		})
	}
}
