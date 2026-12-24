//go:build scenario

package scenarios

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// svcClaudeCodeRoute is DH-E-XHOOKS-1's TEC-3 service: a signed-in model route.
const svcClaudeCodeRoute = "model-route-claude-code"

// xhooksLogRequest is the program that rebuilds a session's first model request
// from its export (testkit/logrequest).
const xhooksLogRequest = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logrequest/cmd/log-request"

// What the scenario's hooks and prompts say.
const (
	xhooksHarmless = "harmless-7Q"
	xhooksMarked   = "marker-4F"
	xhooksSleeper  = "sleeper-9K"
	xhooksReason   = "the marker is not allowed here"
	xhooksContext  = "context-line-2W from the prompt hook"
	xhooksPrompt   = "Use the shell tool for exactly three separate calls"
	xhooksAgain    = "Say done once more."
	// xhooksStops is x.hooks' maxStopContinuations, which the layer leaves at its
	// default.
	xhooksStops = 3
)

// xhooksScripts are the hook command lines of an operating system: sh, or
// PowerShell on Windows. The sleeping hook and its child each write their process
// id to a beat file for as long as they live, and stop once the file halt exists.
// The beat files are named after marker, which no other run on the host has, so
// both processes can be found by their command line.
type xhooksScripts struct{ shell, tool, prompt, stop, project string }

// xhooksBeats are the beat files of the sleeping hook and of its child.
func xhooksBeats(marker string) []string { return []string{marker + "-hook", marker + "-child"} }

func xhooksScriptsFor(goos, marker string) xhooksScripts {
	if goos == "windows" {
		return xhooksScripts{
			shell: "powershell",
			tool: `$in = [Console]::In.ReadToEnd(); if ($in.Contains('` + xhooksMarked + `')) { [Console]::Error.WriteLine('` + xhooksReason + `'); exit 2 }; ` +
				`if ($in.Contains('` + xhooksSleeper + `')) { Start-Process pwsh -NoNewWindow -ArgumentList '-NoProfile','-Command','while (-not (Test-Path halt)) { Add-Content ` + marker + `-child $PID; Start-Sleep -Milliseconds 200 }'; ` +
				`while (-not (Test-Path halt)) { Add-Content ` + marker + `-hook $PID; Start-Sleep -Milliseconds 200 } }`,
			prompt:  `Write-Output '` + xhooksContext + `'`,
			stop:    `Add-Content stops x; [Console]::Error.WriteLine('` + xhooksAgain + `'); exit 2`,
			project: `Set-Content untrusted-ran x`,
		}
	}
	return xhooksScripts{
		tool: `in=$(cat); case "$in" in *` + xhooksMarked + `*) echo '` + xhooksReason + `' >&2; exit 2;; ` +
			`*` + xhooksSleeper + `*) (while [ ! -e halt ]; do echo $BASHPID >>` + marker + `-child; sleep 0.2; done) & while [ ! -e halt ]; do echo $$ >>` + marker + `-hook; sleep 0.2; done;; esac`,
		prompt:  `echo '` + xhooksContext + `'`,
		stop:    `echo x >>stops; echo '` + xhooksAgain + `' >&2; exit 2`,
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
// the first model request, rebuilt from the session's export and checked against
// the digest of what was sent; the Stop hook denies exactly maxStopContinuations
// times, each denial continuing the turn, and is not asked again; the sleeping
// hook is a recorded timeout, its call is denied, and neither it nor its child
// still runs. In a second session, in a workspace holding a project hook file
// nobody approved, that file runs nothing.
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

		marker := "beat-" + rand.Text()
		scripts := xhooksScriptsFor(runtime.GOOS, marker)
		file := filepath.Join(t.TempDir(), "settings.json")
		xhooksFile(t, file, scripts.shell, map[string]string{"PreToolUse": scripts.tool, "UserPromptSubmit": scripts.prompt, "Stop": scripts.stop})
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XHOOKS1_LAYER", "that layer with x.hooks turned on over {hooks}",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "hooks": filepath.ToSlash(file)}))
		h := startSDK(t, s.Bin, nil, []string{"--layer", layer})
		route := &protocol.ModelRoute{Provider: claudeCodeRoute.ID, Model: model}
		t.Run("hooks", func(t *testing.T) { xhooksGates(t, h, s.Bin, route, s.Workspace, marker) })
		t.Run("untrusted project file", func(t *testing.T) { xhooksUntrusted(t, h, route, scripts) })
	})
}

func xhooksGates(t *testing.T, h *sdkHost, bin string, route *protocol.ModelRoute, ws, marker string) {
	t.Cleanup(func() { xhooksHalt(t, ws, marker) })
	sid := h.createIn(t, route, ws, "workspace-write")
	h.keepExport(t, sid)
	watch := xhooksWatchFor(t, marker)
	run := h.awaitRun(t, sid, h.prompt(t, sid, fmt.Sprintf(xhooksPrompt+", one after the other: "+
		"`echo %s`, then `echo %s`, then `echo %s`. A call may be refused: do not repeat it, go on with the next. Then say done.",
		xhooksHarmless, xhooksMarked, xhooksSleeper)), 15*time.Minute)
	evs := inRun(h.history(t, sid), run.FirstSeq, run.LastSeq)
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Errorf("the turn ended %+v", end.Reason)
	}

	if err := xhooksSent(xhooksFirstRequest(t, h, bin, sid)); err != nil {
		t.Error(err)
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

	if err := xhooksStopRuns(evs); err != nil {
		t.Error(err)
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

	xhooksGone(t, ws, marker, watch)
}

// xhooksFirstRequest is the first model request of session as JSON, rebuilt from
// its export. The program fails unless its digest is the one the log stored when
// the request was sent.
func xhooksFirstRequest(t *testing.T, h *sdkHost, bin, session string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "session.dshx")
	env := []string{"DSH_HOME=" + h.Home.Root()}
	if r := runDsh(t, time.Minute, env, bin, "session", "export", session, "--out", file); r.code != 0 {
		t.Fatalf("dsh session export exited %d: %s", r.code, r.stderr)
	}
	r := runDsh(t, time.Minute, nil, launcher.Build(t, ".", xhooksLogRequest), file)
	if r.code != 0 {
		t.Fatalf("the first model request cannot be rebuilt: %s", r.stderr)
	}
	return r.stdout
}

// xhooksSent checks that request, as xhooksFirstRequest gives it, holds the
// prompt and the prompt hook's line in user messages.
func xhooksSent(request string) error {
	var r struct {
		Messages []struct {
			Role   string          `json:"role"`
			Blocks json.RawMessage `json:"blocks"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(request), &r); err != nil {
		return fmt.Errorf("the first model request: %w", err)
	}
	for _, want := range []string{xhooksPrompt, xhooksContext} {
		found := false
		for _, m := range r.Messages {
			found = found || m.Role == "user" && strings.Contains(string(m.Blocks), want)
		}
		if !found {
			return fmt.Errorf("no user message of the first model request holds %q", want)
		}
	}
	return nil
}

// xhooksStopRuns checks the turn's Stop hook runs: exactly xhooksStops of them,
// each with its own denying result, then the message that continues the turn and
// the model's answer to it before the hook is asked again; the last answer is the
// end, with no run after the cap.
func xhooksStopRuns(evs []protocol.Event) error {
	runs, run, stage := 0, "", "continued"
	for _, e := range ofType(evs, "hook/invoked", "hook/result", "user/message", "assistant/message") {
		var p struct {
			Run      string `json:"run"`
			Point    string `json:"point"`
			Decision string `json:"decision"`
			ExitCode *int   `json:"exitCode"`
		}
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return fmt.Errorf("event %d %s: %w", e.Seq, e.Type, err)
		}
		switch {
		case e.Type == "hook/invoked" && p.Point == "Stop":
			if runs++; runs > xhooksStops {
				return fmt.Errorf("event %d: the Stop hook is asked again after %d continuations", e.Seq, xhooksStops)
			}
			if stage != "continued" {
				return fmt.Errorf("event %d: Stop run %d starts while the one before is only %s", e.Seq, runs, stage)
			}
			run, stage = p.Run, "invoked"
		case e.Type == "hook/result" && run != "" && p.Run == run:
			if stage != "invoked" || p.Decision != "deny" || p.ExitCode == nil || *p.ExitCode != 2 {
				return fmt.Errorf("event %d: Stop run %d has the result %s", e.Seq, runs, e.Data)
			}
			stage = "denied"
		case e.Type == "user/message" && stage == "denied" && strings.Contains(string(e.Data), xhooksAgain):
			stage = "told to go on"
		case e.Type == "assistant/message" && stage == "told to go on":
			stage = "continued"
		}
	}
	if runs != xhooksStops || stage != "continued" {
		return fmt.Errorf("the Stop hook ran %d times, the last one %s; want %d runs that each continued the turn", runs, stage, xhooksStops)
	}
	return nil
}

// xhooksCall is the one call whose arguments hold word: its logged arguments and
// its result.
func xhooksCall(t *testing.T, evs []protocol.Event, word string) (args, text string, failed bool) {
	t.Helper()
	calls := slices.DeleteFunc(toolOutcomes(t, evs), func(o *toolOutcome) bool { return !strings.Contains(string(o.Args), word) })
	if len(calls) != 1 {
		t.Fatalf("the model called the shell %d times with %s, want once", len(calls), word)
	}
	return string(calls[0].Args), media5Text(calls[0].Raw), calls[0].IsError
}

// xhooksGone checks that the sleeping hook and its child both ran, and that
// neither process still runs. On Linux the sandbox renumbers their process ids,
// so watch must have seen both by their command line while they ran, and then the
// host must have none; a host that cannot be asked fails the check.
func xhooksGone(t *testing.T, ws, marker string, watch *xhooksWatch) {
	t.Helper()
	for _, name := range xhooksBeats(marker) {
		b, err := os.ReadFile(filepath.Join(ws, name))
		ids := strings.Fields(string(b))
		if err != nil || len(ids) == 0 {
			t.Errorf("%s: the sleeping hook or its child never ran (%v)", name, err)
			continue
		}
		if runtime.GOOS != "linux" {
			pid, err := strconv.Atoi(ids[0])
			if err != nil {
				t.Errorf("%s holds %q, not a process id", name, ids[0])
				continue
			}
			goneWithin(t, pid, name, 10*time.Second)
		}
	}
	if runtime.GOOS == "linux" {
		if err := watch.gone(10 * time.Second); err != nil {
			t.Error(err)
		}
	}
}

// xhooksWatch looks in proc for the processes whose command line holds marker.
type xhooksWatch struct {
	proc, marker string
	stop         func()
	most         int   // the most seen at one time
	err          error // the first look that failed
}

// xhooksWatchFor watches this host until gone is asked or the test ends. Only
// Linux needs it: elsewhere the hooks' own process ids are the host's.
func xhooksWatchFor(t *testing.T, marker string) *xhooksWatch {
	w := &xhooksWatch{proc: "/proc", marker: marker, stop: func() {}}
	if runtime.GOOS != "linux" {
		return w
	}
	quit, ended := make(chan struct{}), make(chan struct{})
	w.stop = sync.OnceFunc(func() { close(quit); <-ended })
	t.Cleanup(w.stop)
	go func() {
		defer close(ended)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			w.look()
			select {
			case <-quit:
				return
			case <-tick.C:
			}
		}
	}()
	return w
}

func (w *xhooksWatch) look() []string {
	ids, err := xhooksRunning(w.proc, w.marker)
	w.most = max(w.most, len(ids))
	if w.err == nil {
		w.err = err
	}
	return ids
}

// gone ends the watch and waits for the processes to be gone. That they are not
// found counts only when both were found while they ran and every look succeeded.
func (w *xhooksWatch) gone(within time.Duration) error {
	w.stop()
	var left []string
	pollUntil(within, 200*time.Millisecond, func() bool { left = w.look(); return len(left) == 0 || w.err != nil })
	switch {
	case w.err != nil:
		return fmt.Errorf("whether the sleeping hook ended cannot be told: %w", w.err)
	case w.most < 2:
		return fmt.Errorf("whether the sleeping hook ended cannot be told: %d processes named %s were ever seen, want the hook and its child", w.most, w.marker)
	case len(left) > 0:
		return fmt.Errorf("the sleeping hook or its child still runs: %q", left)
	}
	return nil
}

// xhooksRunning are the processes in proc whose command line holds text. One that
// ends while it is looked at is not running; any other failure is returned.
func xhooksRunning(proc, text string) ([]string, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}
	var out []string
	readable := 0
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(proc, e.Name(), "cmdline"))
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH):
			continue
		case err != nil:
			return nil, err
		}
		readable++
		if strings.Contains(string(b), text) {
			out = append(out, e.Name())
		}
	}
	if readable == 0 {
		return nil, fmt.Errorf("%s lists no process, not even this one", proc)
	}
	return out, nil
}

// xhooksHalt tells a surviving hook to stop, and logs the ids it wrote when the
// scenario failed.
func xhooksHalt(t *testing.T, ws, marker string) {
	if t.Failed() {
		for _, name := range xhooksBeats(marker) {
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
