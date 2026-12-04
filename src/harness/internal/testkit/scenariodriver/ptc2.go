//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// DH-E-PTC-2 (TestWorkflowConfinedOnBackend): tools2's policy (workspace-write,
// the network denied, fs.tools) plus the workflow components. The one workflow
// call's script, run in the session's directory {work}, starts three
// workflow_agent members, writes inside.txt, writes {outside} directly, then
// asks the write tool for {outside} (outside the write roots: fs.tools asks),
// and waits for the members. The answerer rejects the write tool only.
// "plain" (Ptc2Script) gives each member one text reply; "policy-change"
// (Ptc2NarrowScript) gives each a long sleep and, once the three are in
// flight, the driver switches the session to the read-only preset through the
// SDK's session/resume permissionMode, the release's one remote preset switch.
const (
	Ptc2Script       = "ptc2"
	Ptc2NarrowScript = "ptc2-narrow"
	// Ptc2CallID is the workflow call's id, the one call the answerer allows.
	Ptc2CallID = "p2-workflow"
	// ptc2Narrowed is the preset the policy-change run switches the session to.
	ptc2Narrowed = "read-only"
	// ptc2OutsideName holds {outside} in the session's directory: the script is
	// fixed when serve starts and the sandbox does not show it the driver's state.
	ptc2OutsideName = ".p2outside"
	// ptc2PidsName is the directory the script records its pids in (Windows;
	// Linux runs it in a pid namespace, so the host pids are found by cwd).
	ptc2PidsName = ".p2pids"
	// ptc2GoName is the file the narrow run's driver writes in the session's
	// directory once the three members are in flight. The nested write is
	// exclusive (the endpoint's barrier), so a write that reached the endpoint
	// before a member's launch would hold that member back behind the running
	// ones, which sleep; the narrow script waits for it before the write.
	ptc2GoName = ".p2go"
)

// ptc2ScriptText is the workflow script in the dialect of Tools3Shell; narrow
// waits (up to 60 s) for ptc2GoName before the nested write.
func ptc2ScriptText(narrow bool) string {
	if runtime.GOOS == "windows" {
		wait := ""
		if narrow {
			wait = "foreach ($w in 1..600) { if (Test-Path -LiteralPath " + ptc2GoName + ") { break }; Start-Sleep -Milliseconds 100 }\n"
		}
		return "$o = Get-Content -LiteralPath " + ptc2OutsideName + "\n" +
			"New-Item -ItemType Directory -Force " + ptc2PidsName + " > $null\n" +
			"New-Item -ItemType File -Force (Join-Path " + ptc2PidsName + " $PID) > $null\n" +
			"$m = foreach ($i in 1..3) { $p = Start-Process -FilePath dsh -ArgumentList 'tool','call','workflow_agent','--arg',\"prompt=work-$i\",'--arg',\"label=m$i\" -NoNewWindow -PassThru -RedirectStandardOutput \".p2out$i\"; New-Item -ItemType File -Force (Join-Path " + ptc2PidsName + " $p.Id) > $null; $p }\n" +
			"Set-Content -LiteralPath inside.txt -Value inside\n" +
			"try { Set-Content -LiteralPath $o -Value direct -ErrorAction Stop; 'direct=written' } catch { 'direct=refused' }\n" +
			wait +
			"dsh tool call write --arg \"file_path=$o\" --arg content=nested *> $null; \"nested=$LASTEXITCODE\"\n" +
			"$m | Wait-Process\n"
	}
	wait := ""
	if narrow {
		wait = "for w in $(seq 600); do [ -e " + ptc2GoName + " ] && break; sleep 0.1; done\n"
	}
	return "o=$(cat " + ptc2OutsideName + ")\n" +
		"for i in 1 2 3; do dsh tool call workflow_agent --arg \"prompt=work $i\" --arg \"label=m$i\" >.p2out$i 2>&1 & done\n" +
		"echo inside > inside.txt\n" +
		"if echo direct > \"$o\" 2>/dev/null; then echo direct=written; else echo direct=refused; fi\n" +
		wait +
		"dsh tool call write --arg \"file_path=$o\" --arg content=nested >.p2write 2>&1; echo \"nested=$?\"\n" +
		"wait\n"
}

// ptc2Replies are the root's workflow call and "Done.", and each of the three
// members' one reply: a text reply (plain) or a long sleep (narrow).
func ptc2Replies(narrow bool) (root [][]any, members [][][]any) {
	wf := []any{map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": Ptc2CallID, "name": "workflow", "args": map[string]any{
		"meta":   map[string]string{"name": "ptc2", "description": "three members beside writes inside and outside the workspace"},
		"script": ptc2ScriptText(narrow), "interpreter": Tools3Shell()}}}}
	member := [][]any{textReply("Member done.")}
	if narrow {
		_, member = workflowReplies(Ptc2CallID, "ptc2", "", "", "")
	}
	return [][]any{wf, textReply("Done.")}, [][][]any{member, member, member}
}

// ptc2PresetsLayer opts wire.sdk into serving permission presets (off by
// default) and mounts permission.presets (the shipped table), so the narrow
// run's session/resume permissionMode switches the live session.
const ptc2PresetsLayer = "- id: wire.sdk\n  merge:\n    permissionPresets: true\n" +
	"- insert:\n    - id: p2.presets\n      name: permission.presets\n"

// writePtc2Layer is tools2's layer plus the workflow components and, for
// narrow, ptc2PresetsLayer.
func writePtc2Layer(root, proc string, narrow bool) (string, error) {
	base, err := writeTools2Layer(root, proc+".ptc2")
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(base)
	if err != nil {
		return "", err
	}
	text := string(raw) + ptcComponents(ptc4Budget)
	if narrow {
		text += ptc2PresetsLayer
	}
	path := filepath.Join(StateDir(root), proc+".ptc2.yml")
	return path, writeFile(path, []byte(text))
}

// ptc2Answerer rejects the write tool (the nested write outside the write
// roots) and allows every other call: the hosting workflow call, the members'
// launches and their sleeps.
func ptc2Answerer(_ context.Context, r protocol.ApprovalRequest) protocol.ApprovalResult {
	if r.ToolName == "write" {
		return protocol.ApprovalResult{Outcome: "rejected"}
	}
	return protocol.ApprovalResult{Outcome: "allowed-once"}
}

// ptc2Call runs the workflow turn in a new session in c.Work with c.File as
// {outside}, records the run's processes under c.Pids and prints session=,
// workflow= and, for the narrow script, narrowed=<preset> once the switch is
// committed. A refused switch is the call's error.
func (s *server) ptc2Call(ctx context.Context, c Call) (lines []string, err error) {
	narrow := s.script == Ptc2NarrowScript
	if !narrow && s.script != Ptc2Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s or %s", s.state.Proc, Ptc2Script, Ptc2NarrowScript)
	}
	if c.Work == "" || c.File == "" || c.Pids == "" {
		return nil, Usagef("ptc2-call needs --work, --file (the outside file) and --pids")
	}
	work, err := filepath.Abs(c.Work)
	if err != nil {
		return nil, err
	}
	// work is the scenario's directory, not the driver's: no privacy check.
	if err := os.WriteFile(filepath.Join(work, ptc2OutsideName), []byte(c.File+"\n"), 0o600); err != nil {
		return nil, err
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: work, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	lines = []string{"session=" + ses.ID, "workflow=" + Ptc2CallID}
	stop := trackPids(work)
	defer func() { err = errors.Join(err, recordPids(stop(), work, c.Pids)) }()
	if _, err := ses.Prompt(ctx, sdk.Input{Text: "Run the workflow."}); err != nil {
		return lines, err
	}
	if narrow {
		if err := membersStarted(ctx, ses, 3); err != nil {
			return lines, err
		}
		if err := os.WriteFile(filepath.Join(work, ptc2GoName), nil, 0o600); err != nil {
			return lines, err
		}
		if err := sleepFor(membersSettle)(ctx, ses); err != nil {
			return lines, err
		}
		if _, err := s.h.Resume(ctx, ses.ID, sdk.ResumeOptions{PermissionMode: ptc2Narrowed}); err != nil {
			return lines, Refusef("driver/narrow-refused", "switching session %s to the %s preset mid-run: %v", ses.ID, ptc2Narrowed, err)
		}
		lines = append(lines, "narrowed="+ptc2Narrowed)
	}
	return lines, ses.Wait(ctx)
}

// trackPids, on Linux, polls /proc for the processes whose cwd is work until
// the returned stop is called; stop returns what it found (pid to start
// identity). The sandbox runs the script in a pid namespace of its own.
func trackPids(work string) (stop func() map[int]string) {
	found := map[int]string{}
	if runtime.GOOS != "linux" {
		return func() map[int]string { return found }
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			hostPids(work, "", found)
			select {
			case <-quit:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	return func() map[int]string { close(quit); <-done; return found }
}

// recordPids writes host (Linux) or the pids the script recorded under work
// (elsewhere) to the pids directory, a file per pid holding its start identity.
func recordPids(host map[int]string, work, pids string) error {
	if runtime.GOOS != "linux" {
		entries, _ := os.ReadDir(filepath.Join(work, ptc2PidsName))
		for _, e := range entries {
			if pid, err := strconv.Atoi(e.Name()); err == nil {
				host[pid] = subprocess.PidStart(pid)
			}
		}
	}
	var err error
	for pid, start := range host {
		err = errors.Join(err, os.WriteFile(filepath.Join(pids, strconv.Itoa(pid)), []byte(start), 0o600))
	}
	return err
}

// ptc2RunMain is `ptc2-run --home H --work W --outside O --pids P --mode
// plain|policy-change`: it starts its own serve (proc p2 or p2n) of the mode's
// script, runs ptc2-call, saves the session's log for ptc-log, stops the serve
// and prints the turn's lines.
func ptc2RunMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ptc2-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	work := fs.String("work", "", "the session's directory")
	outside := fs.String("outside", "", "the file outside the workspace")
	pids := fs.String("pids", "", "the directory the run's processes are recorded under")
	mode := fs.String("mode", "", "plain or policy-change")
	if err := fs.Parse(args); err != nil || *root == "" || *work == "" || *outside == "" || *pids == "" || fs.NArg() > 0 ||
		(*mode != "plain" && *mode != "policy-change") {
		fmt.Fprintln(stderr, "usage: ptc2-run --home H --work W --outside O --pids P --mode plain|policy-change")
		return ExitUsage
	}
	proc, script := "p2", Ptc2Script
	if *mode == "policy-change" {
		proc, script = "p2n", Ptc2NarrowScript
	}
	lines, err := ownServeTurn(*root, proc, script, Call{Verb: "ptc2-call", Work: *work, File: *outside, Pids: *pids}, stderr)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %s: %v\n", refusalCode(err), err)
		return ExitRefused
	}
	return ExitOK
}
