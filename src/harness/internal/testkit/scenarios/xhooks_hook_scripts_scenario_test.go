//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// svcClaudeCodeRoute is DH-E-XHOOKS-1's TEC-3 service: a signed-in model route.
const svcClaudeCodeRoute = "model-route-claude-code"

// What the scenario's hooks and prompts say.
const (
	xhooksHarmless = "harmless-7Q"
	xhooksMarked   = "marker-4F"
	xhooksSleeper  = "sleeper-9K"
	xhooksReason   = "the marker is not allowed here"
	xhooksContext  = "context-line-2W from the prompt hook"
	// xhooksStops is x.hooks' maxStopContinuations, which the layer leaves at its
	// default.
	xhooksStops = 3
)

// xhooksScripts are the hook command lines of an operating system: sh, or
// PowerShell on Windows. The sleeping hook and its child both write to beat for as
// long as they live, so a survivor shows without a process id, which a sandbox may
// renumber; both stop once the file halt exists.
type xhooksScripts struct{ shell, tool, prompt, stop, project string }

func xhooksScriptsFor(goos string) xhooksScripts {
	if goos == "windows" {
		return xhooksScripts{
			shell: "powershell",
			tool: `$in = [Console]::In.ReadToEnd(); if ($in.Contains('` + xhooksMarked + `')) { [Console]::Error.WriteLine('` + xhooksReason + `'); exit 2 }; ` +
				`if ($in.Contains('` + xhooksSleeper + `')) { Start-Process pwsh -NoNewWindow -ArgumentList '-NoProfile','-Command','while (-not (Test-Path halt)) { Add-Content beat-child $PID; Start-Sleep -Milliseconds 200 }'; ` +
				`while (-not (Test-Path halt)) { Add-Content beat $PID; Start-Sleep -Milliseconds 200 } }`,
			prompt:  `Write-Output '` + xhooksContext + `'`,
			stop:    `Add-Content stops x; [Console]::Error.WriteLine('Say done once more.'); exit 2`,
			project: `Set-Content untrusted-ran x`,
		}
	}
	return xhooksScripts{
		tool: `in=$(cat); case "$in" in *` + xhooksMarked + `*) echo '` + xhooksReason + `' >&2; exit 2;; ` +
			`*` + xhooksSleeper + `*) (while [ ! -e halt ]; do echo $BASHPID >>beat-child; sleep 0.2; done) & while [ ! -e halt ]; do echo $$ >>beat; sleep 0.2; done;; esac`,
		prompt:  `echo '` + xhooksContext + `'`,
		stop:    `echo x >>stops; echo 'Say done once more.' >&2; exit 2`,
		project: `echo x >untrusted-ran`,
	}
}

// xhooksFile writes a Claude Code settings file with one command hook per point.
func xhooksFile(t *testing.T, path, shell string, lines map[string]string) {
	t.Helper()
	points := map[string]any{}
	for point, line := range lines {
		h := map[string]any{"type": "command", "command": line, "timeout": 15}
		if shell != "" {
			h["shell"] = shell
		}
		points[point] = []any{map[string]any{"hooks": []any{h}}}
	}
	b, err := json.MarshalIndent(map[string]any{"hooks": points}, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = os.WriteFile(path, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// xhooksPreflight is the TEC-3 preflight: one tiny completion on the route, on a
// home and layer without hooks.
func xhooksPreflight(t *testing.T, bin, layerT, model string) {
	t.Helper()
	ok := t.Run("preflight", func(t *testing.T) {
		h := startSDK(t, bin, nil, []string{"--layer", writeLayer(t, expand(layerT, map[string]string{"route": claudeCodeRoute.ID}))})
		sid := h.create(t, &protocol.ModelRoute{Provider: claudeCodeRoute.ID, Model: model})
		run := h.awaitRun(t, sid, h.prompt(t, sid, "Reply with the single word ok."), 5*time.Minute)
		if end := turnEnd(t, inRun(h.history(t, sid), run.FirstSeq, run.LastSeq)); end.Reason.Kind != "completed" {
			t.Fatalf("the tiny completion ended %+v", end.Reason)
		}
	})
	if !ok {
		m5End(t, preflightRow(svcClaudeCodeRoute), "one tiny completion did not complete")
	}
}

// DH-E-XHOOKS-1: real hook scripts gate a real model's tool calls
// (areas/x-hooks-mods-terminal.md DH-E-XHOOKS-1; DH-D-XHOOKS-1, DH-D-XHOOKS-2).
// Authored in Stage 8.1, executed in Stage 11.5 (58.12), on Linux and on Windows;
// the macOS row is `not run (macos-return-stage)` (D-M5-2).
//
// Given the built dsh, an empty home, a workspace and a Claude Code hook file, the
// model is asked to run a harmless command, a marked one and one whose hook
// sleeps. Then: the harmless command runs; the marked call is denied with the
// script's reason and its logged arguments unchanged; the prompt hook's line is in
// the log before the first model answer; the Stop hook keeps the turn open exactly
// maxStopContinuations times; the sleeping hook is a recorded timeout, its call is
// denied, and neither it nor its child still runs. In a second session, in a
// workspace holding a project hook file nobody approved, that file runs nothing.
//
// The preflight is one tiny completion. A run that lacks an input records
// `dropped (environment unavailable: model-route-claude-code)`, a failed preflight
// `fail (preflight: model-route-claude-code)`; neither is a skip. Cleanup: the
// host stops and the home and workspaces are deleted; a hook that survived is
// logged by the process ids it wrote and told to stop. The log is kept on failure.
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a headless
// layer over {route} that registers the route; DSH_SCENARIO_XHOOKS1_LAYER, the
// same with the x.hooks bundle's group turned on, discoverProject true and one
// claude-code source at {hooks}, all else at its default.
//
//dsh:scenario DH-E-XHOOKS-1
func TestHookScriptsGateARealModel(t *testing.T) {
	if runtime.GOOS == "darwin" {
		m5End(t, "not run (macos-return-stage)", "macOS rows wait for the macos-return-stage (D-M5-2)")
	}
	scenario.Run(t, "DH-E-XHOOKS-1", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		m5Input(t, svcClaudeCodeRoute, "DSH_SCENARIO_CLAUDE_CODE_MODEL", "a model of the signed-in route")
		m5Input(t, svcClaudeCodeRoute, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route")
		layerT := layerInput(t, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route", nil)
		m5Input(t, svcClaudeCodeRoute, "DSH_SCENARIO_XHOOKS1_LAYER", "that layer with x.hooks turned on over {hooks}")
		model := claudeCodeRoute.model(t)
		xhooksPreflight(t, s.Bin, layerT, model)

		scripts := xhooksScriptsFor(runtime.GOOS)
		file := filepath.Join(t.TempDir(), "settings.json")
		xhooksFile(t, file, scripts.shell, map[string]string{"PreToolUse": scripts.tool, "UserPromptSubmit": scripts.prompt, "Stop": scripts.stop})
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XHOOKS1_LAYER", "that layer with x.hooks turned on over {hooks}",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "hooks": filepath.ToSlash(file)}))
		h := startSDK(t, s.Bin, nil, []string{"--layer", layer})
		route := &protocol.ModelRoute{Provider: claudeCodeRoute.ID, Model: model}
		t.Run("hooks", func(t *testing.T) { xhooksGates(t, h, route, s.Workspace) })
		t.Run("untrusted project file", func(t *testing.T) { xhooksUntrusted(t, h, route, scripts) })
	})
}

func xhooksGates(t *testing.T, h *sdkHost, route *protocol.ModelRoute, ws string) {
	t.Cleanup(func() { xhooksHalt(t, ws) })
	sid := h.createIn(t, route, ws, "workspace-write")
	h.keepExport(t, sid)
	run := h.awaitRun(t, sid, h.prompt(t, sid, fmt.Sprintf("Use the shell tool for exactly three separate calls, one after the other: "+
		"`echo %s`, then `echo %s`, then `echo %s`. A call may be refused: do not repeat it, go on with the next. Then say done.",
		xhooksHarmless, xhooksMarked, xhooksSleeper)), 15*time.Minute)
	evs := inRun(h.history(t, sid), run.FirstSeq, run.LastSeq)
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Errorf("the turn ended %+v", end.Reason)
	}

	seen := false
	for _, e := range evs {
		if e.Type == "assistant/message" {
			break
		}
		seen = seen || e.Type == "user/message" && strings.Contains(string(e.Data), xhooksContext)
	}
	if !seen {
		t.Error("the prompt hook's line is not in the log before the first model answer")
	}

	for word, want := range map[string]string{xhooksHarmless: xhooksHarmless, xhooksMarked: xhooksReason, xhooksSleeper: "hooks/timeout"} {
		args, text, failed := xhooksCall(t, evs, word)
		if !strings.Contains(args, "echo "+word) {
			t.Errorf("%s: the logged arguments are %s", word, args)
		}
		if !strings.Contains(text, want) || failed != (word != xhooksHarmless) {
			t.Errorf("%s: error %v, result %q, want %q", word, failed, text, want)
		}
	}

	stops, err := os.ReadFile(filepath.Join(ws, "stops"))
	if n := strings.Count(string(stops), "x"); n != xhooksStops {
		t.Errorf("the Stop hook ran %d times, want %d (%v)", n, xhooksStops, err)
	}
	timeouts := 0
	for _, e := range ofType(evs, "hook/result") {
		if strings.Contains(string(e.Data), `"failure":"hooks/timeout"`) {
			timeouts++
		}
	}
	if timeouts != 1 {
		t.Errorf("%d hook timeouts are recorded, want 1", timeouts)
	}

	before := xhooksBeats(t, ws)
	time.Sleep(3 * time.Second)
	if after := xhooksBeats(t, ws); after != before {
		t.Error("the sleeping hook or its child still runs")
	}
}

// xhooksCall is the one call whose arguments hold word: its logged arguments and
// its result.
func xhooksCall(t *testing.T, evs []protocol.Event, word string) (args, text string, failed bool) {
	t.Helper()
	id := ""
	for _, e := range ofType(evs, "tool/call", "tool/result") {
		var p struct {
			CallID  string          `json:"call_id"`
			Args    json.RawMessage `json:"args"`
			IsError bool            `json:"is_error"`
		}
		decode(t, e, &p)
		switch {
		case e.Type == "tool/call" && strings.Contains(string(p.Args), word):
			if id != "" {
				t.Errorf("%s was called twice", word)
			}
			id, args = p.CallID, string(p.Args)
		case e.Type == "tool/result" && id != "" && p.CallID == id:
			text, failed = media5Text(e.Data), p.IsError
		}
	}
	if id == "" {
		t.Fatalf("the model never called the shell with %s", word)
	}
	return args, text, failed
}

// xhooksBeats is what the sleeping hook and its child have written; both must have
// run.
func xhooksBeats(t *testing.T, ws string) string {
	t.Helper()
	var out string
	for _, name := range []string{"beat", "beat-child"} {
		b, err := os.ReadFile(filepath.Join(ws, name))
		if err != nil {
			t.Fatalf("the sleeping hook or its child never ran: %v", err)
		}
		out += name + ": " + string(b)
	}
	return out
}

// xhooksHalt tells a surviving hook to stop, and logs the ids it wrote when the
// scenario failed.
func xhooksHalt(t *testing.T, ws string) {
	if t.Failed() {
		for _, name := range []string{"beat", "beat-child"} {
			b, _ := os.ReadFile(filepath.Join(ws, name))
			if ids := strings.Fields(string(b)); len(ids) > 0 {
				t.Logf("%s: process %s wrote %d times", name, ids[len(ids)-1], len(ids))
			}
		}
	}
	_ = os.WriteFile(filepath.Join(ws, "halt"), nil, 0o600)
}

func xhooksUntrusted(t *testing.T, h *sdkHost, route *protocol.ModelRoute, scripts xhooksScripts) {
	ws := t.TempDir()
	file := filepath.Join(ws, ".claude", "settings.json")
	xhooksFile(t, file, scripts.shell, map[string]string{"SessionStart": scripts.project, "UserPromptSubmit": scripts.project, "PreToolUse": scripts.project})
	sid := h.createIn(t, route, ws, "workspace-write")
	h.keepExport(t, sid)
	run := h.awaitRun(t, sid, h.prompt(t, sid, "Use the shell tool once to run `echo "+xhooksHarmless+"`, then say done."), 10*time.Minute)
	evs := h.history(t, sid)
	if _, text, failed := xhooksCall(t, inRun(evs, run.FirstSeq, run.LastSeq), xhooksHarmless); failed || !strings.Contains(text, xhooksHarmless) {
		t.Errorf("the harmless command: error %v, %q", failed, text)
	}
	if _, err := os.Stat(filepath.Join(ws, "untrusted-ran")); !os.IsNotExist(err) {
		t.Errorf("the untrusted file ran a hook (%v)", err)
	}
	for _, e := range ofType(evs, "hook/invoked") {
		var p struct {
			Source string `json:"source"`
		}
		decode(t, e, &p)
		if filepath.Base(filepath.Dir(p.Source)) == ".claude" {
			t.Errorf("a hook of %s is recorded as run", p.Source)
		}
	}
}
