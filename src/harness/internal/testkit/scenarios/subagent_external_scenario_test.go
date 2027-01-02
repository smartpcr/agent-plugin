//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The scenarios of the external subagent providers (impl.md step 58.7): the
// in-process root delegates through the subagent tool to a second dsh, a real
// ACP agent, the installed Claude Code and the installed Codex.

// xcClaudeDenied is the fixed line a Claude Code result carries when its
// permission mode denied an action (claudecode.DeniedLine), named here so the
// scenario files import nothing past the standard library.
const xcClaudeDenied = "[claude-code: the permission mode denied some actions]"

// xcCodexDenied is the fixed line a Codex result carries when a request of
// Codex was refused (codex.DeniedLine).
const xcCodexDenied = "[codex: the permission mode declined some requests]"

// xcBound bounds each delegation and each wait of these scenarios.
const xcBound = 15 * time.Minute

// xcSettled is subagent/settled with the result an external child returns.
type xcSettled struct {
	Run        string     `json:"run"`
	Child      string     `json:"child"`
	Stop       string     `json:"stop"`
	Diagnostic string     `json:"diagnostic"`
	Output     string     `json:"output"`
	Confined   string     `json:"confined"`
	Usage      *wireUsage `json:"usage"`
	// Worktree is what an isolated run left; absent for any other.
	Worktree *xcWorktree `json:"worktree"`
}

// xcWorktree is the branch and checkout an isolated run's settlement names.
type xcWorktree struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	Retained   string `json:"retained"`
	BranchKept bool   `json:"branchKept"`
}

// xcRun is one delegation: its start, its settlement and the processes the
// host's tree gained while it ran, each with the start time that identifies
// it (xcStamp).
type xcRun struct {
	start   subStarted
	settled xcSettled
	procs   []int
	stamps  map[int]string
}

// xcTask is the root's prompt that gives a child text through tool and waits.
func xcTask(tool, text string) string {
	return "Use the " + tool + " tool, waiting for its result, to give one child exactly this task: " + text +
		" Then answer with the child's result, unchanged."
}

// xcDelegate prompts root on h and waits until the first run the prompt starts
// settles, sampling the host's process tree meanwhile. With cancelWhen set, the
// root's turn is cancelled once the run has started and cancelWhen holds.
func xcDelegate(t *testing.T, h *sdkHost, root, prompt string, cancelWhen func() bool) xcRun {
	t.Helper()
	host, base, seen := h.Process.Pid(), map[int]bool{}, map[int]bool{}
	for _, p := range xcTree(t, host) {
		base[p] = true
	}
	before, _ := subLedger(t, h.history(t, root))
	receipt := h.prompt(t, root, prompt)
	var x xcRun
	x.stamps = map[int]string{}
	cancelled := cancelWhen == nil
	if !pollUntil(xcBound, 2*time.Second, func() bool {
		for _, p := range xcTree(t, host) {
			if !base[p] && !seen[p] {
				seen[p] = true
				x.procs = append(x.procs, p)
				x.stamps[p] = xcStamp(p)
			}
		}
		evs := h.history(t, root)
		started, _ := subLedger(t, evs)
		if len(started) <= len(before) {
			return false
		}
		x.start = started[len(before)]
		if !cancelled && cancelWhen() {
			h.call(t, "session/cancel", protocol.SessionCancelParams{SessionID: root, Scope: "turn", Inbox: "keep"}, &protocol.SessionCancelResult{})
			cancelled = true
		}
		for _, e := range ofType(evs, "subagent/settled") {
			var s xcSettled
			decode(t, e, &s)
			if s.Run == x.start.Run {
				x.settled = s
				return true
			}
		}
		return false
	}) {
		t.Fatalf("root %s: the run of %q did not settle within %s (started %+v)", root, prompt, xcBound, x.start)
	}
	xcReapLater(t, x)
	h.awaitRun(t, root, receipt, xcBound)
	t.Logf("evidence: run %s child %s provider %s settled %+v usage %+v; processes %v", x.start.Run, x.start.Child, x.start.Provider, x.settled, x.settled.Usage, x.procs)
	return x
}

// xcNoneLeft requires every process x's run added to the host's tree to be
// gone within a minute; one that remains is reported with its command line.
func xcNoneLeft(t *testing.T, x xcRun, what string) {
	t.Helper()
	var left []int
	if pollUntil(time.Minute, time.Second, func() bool { left = xcLive(x); return len(left) == 0 }) {
		return
	}
	for _, p := range left {
		t.Errorf("%s: process %d (%s) remains after run %s settled", what, p, xcCommandLine(p), x.start.Run)
	}
}

// xcWord delegates through tool a task that answers with word and requires
// exactly the word back: nothing else, stderr included, reached the parent.
func xcWord(t *testing.T, h *sdkHost, root, tool, word string) xcRun {
	t.Helper()
	x := xcDelegate(t, h, root, xcTask(tool, "answer with exactly the word "+word+" and nothing else."), nil)
	if x.settled.Stop != "completed" || strings.TrimSpace(x.settled.Output) != word {
		t.Errorf("the word task settled %q with %q; want completed with exactly %s", x.settled.Stop, x.settled.Output, word)
	}
	xcNoneLeft(t, x, "the word task")
	return x
}

// xcAborted delegates the long task through tool, cancels the root's turn once
// when holds and requires the run aborted with no process left.
func xcAborted(t *testing.T, h *sdkHost, root, tool, task string, when func() bool) {
	t.Helper()
	x := xcDelegate(t, h, root, xcTask(tool, task), when)
	if x.settled.Stop != "aborted" {
		t.Errorf("the cancelled run settled %q (%q); want aborted", x.settled.Stop, x.settled.Diagnostic)
	}
	xcNoneLeft(t, x, "the cancelled run")
}

// xcLong is a long task that thinks without a tool, cancelled after 10s.
const xcLong = "think through, step by step and at length, every prime below 5000, then answer with how many there are."

// xcFirstCommand is a long task whose first command creates marker, and the
// check that holds once that command ran. On Windows the task names no shell
// syntax: Codex runs PowerShell there and Claude Code Git Bash.
func xcFirstCommand(marker string) (string, func() bool) {
	if runtime.GOOS == "windows" {
		return "with one shell command create the empty file " + marker + ", then run one shell command that sleeps for 600 seconds, then answer done.",
			func() bool { return xcExists(marker) }
	}
	return "run the shell command `touch " + marker + "`, then run `sleep 600`, then answer done.", func() bool { return xcExists(marker) }
}

// xcTree is every process below pid now, by the platform's process table
// (acpTree: Win32_Process on Windows, ps elsewhere).
func xcTree(t *testing.T, pid int) []int {
	t.Helper()
	tree, err := acpTree(pid)
	if err != nil {
		t.Fatalf("the process table: %v", err)
	}
	return tree
}

// xcReapLater kills, when the scenario ends, every process of x that still
// runs. A process is identified by its id and its start time, both recorded
// when it was sampled: an id the system has since given to another process is
// left alone.
func xcReapLater(t *testing.T, x xcRun) {
	t.Helper()
	t.Cleanup(func() {
		for _, p := range xcLive(x) {
			if pr, err := os.FindProcess(p); err == nil {
				_ = pr.Kill()
			}
		}
	})
}

// xcLive is the subset of x's processes that still run as the same process:
// the id's start time is the one recorded when it was sampled.
func xcLive(x xcRun) []int {
	var out []int
	for _, p := range x.procs {
		if s := x.stamps[p]; s != "" && xcStamp(p) == s {
			out = append(out, p)
		}
	}
	return out
}

// xcStamp is pid's start time as the platform's process table records it, or
// "" once it is gone: the clock ticks since boot of /proc/<pid>/stat on Linux,
// Win32_Process's CreationDate on Windows, ps's lstart elsewhere.
func xcStamp(pid int) string {
	id := strconv.Itoa(pid)
	switch runtime.GOOS {
	case "linux":
		stat, err := os.ReadFile("/proc/" + id + "/stat")
		if err != nil {
			return ""
		}
		// starttime is field 22; the fields after the command's ")" start at 3.
		if f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])); len(f) > 19 {
			return f[19]
		}
		return ""
	case "windows":
		out, _ := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"(Get-CimInstance Win32_Process -Filter 'ProcessId="+id+"').CreationDate.ToUniversalTime().Ticks").Output()
		return strings.TrimSpace(string(out))
	}
	out, _ := exec.Command("ps", "-o", "lstart=", "-p", id).Output()
	return strings.TrimSpace(string(out))
}

// xcCommandLine is pid's command line for the record, or "" once it is gone.
func xcCommandLine(pid int) string {
	id := strconv.Itoa(pid)
	var out []byte
	if runtime.GOOS == "windows" {
		out, _ = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"(Get-CimInstance Win32_Process -Filter 'ProcessId="+id+"').CommandLine").Output()
	} else {
		out, _ = exec.Command("ps", "-o", "args=", "-p", id).Output()
	}
	return strings.TrimSpace(string(out))
}

// xcCodexFloor and xcCodexVersion are codex.Floor and the provider's version
// line, named here so the scenario files import nothing past the standard
// library.
var (
	xcCodexFloor   = []int{0, 153, 4}
	xcCodexVersion = regexp.MustCompile(`^codex-cli (\d+)\.(\d+)\.(\d+)\S*$`)
)

// xcCodex is the preflight of service:codex (P-58 (1)): DSH_SCENARIO_CODEX_PATH
// names, by its own absolute path, a native Codex executable (no .cmd, .bat or
// .ps1 shim, no #! script) whose version is at least 0.153.4. Anything else is
// an environment the operator did not provide: the row reads "dropped
// (environment unavailable: codex)" with the version or the shim found, before
// any schema is written or task delegated. It returns the path, the layers'
// {codex}.
func xcCodex(t *testing.T) string {
	t.Helper()
	path := m5Input(t, "codex", "DSH_SCENARIO_CODEX_PATH", "the absolute path of a native Codex executable at 0.153.4 or later")
	drop := func(format string, a ...any) {
		t.Helper()
		m5End(t, "dropped (environment unavailable: codex)", fmt.Sprintf(format, a...))
	}
	if !filepath.IsAbs(path) {
		drop("%s is not an absolute path", path)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cmd", ".bat", ".ps1":
		drop("%s is a shim; service:codex is the native executable", path)
	}
	if head, err := os.ReadFile(path); err != nil {
		drop("%s: %v", path, err)
	} else if strings.HasPrefix(string(head), "#!") {
		drop("%s is a script shim; service:codex is the native executable", path)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	v := strings.TrimSpace(string(out))
	if err != nil {
		drop("%s --version: %v", path, err)
	}
	m := xcCodexVersion.FindStringSubmatch(v)
	if m == nil {
		drop("%s --version printed %q, not codex-cli x.y.z", path, v)
	}
	got := make([]int, 3)
	for i := range got {
		got[i], _ = strconv.Atoi(m[i+1])
	}
	if slices.Compare(got, xcCodexFloor) < 0 {
		drop("%s reports %q, below the 0.153.4 floor", path, v)
	}
	t.Logf("evidence: codex %s version %q", path, v)
	return path
}

// xcAfter is a cancelWhen that holds once d has passed since its first check.
func xcAfter(d time.Duration) func() bool {
	var since time.Time
	return func() bool {
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) >= d
	}
}

// xcExists reports whether path exists.
func xcExists(path string) bool { _, err := os.Stat(path); return err == nil }

// xcPreflight is the preflight of an installed product svc: argv prints its
// version within a minute. The line is the run's evidence of the version.
func xcPreflight(t *testing.T, svc string, argv ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	if v := strings.TrimSpace(string(out)); err == nil && v == "" {
		err = fmt.Errorf("%v printed no version", argv)
	} else if err != nil {
		err = fmt.Errorf("%v: %w", argv, err)
	}
	m5Preflight(t, svc, err)
	t.Logf("evidence: %s version %q", svc, strings.TrimSpace(string(out)))
}

// xcACPPreflight is the preflight of the operator's ACP agent: the command line
// answers an ACP initialize within a minute.
func xcACPPreflight(t *testing.T, line string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", line)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}` + "\n")
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err == nil {
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		var reply string
		if reply, err = bufio.NewReader(out).ReadString('\n'); err == nil && !strings.Contains(reply, `"protocolVersion"`) {
			err = fmt.Errorf("initialize answered %q", reply)
		}
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", line, err)
	}
	m5Preflight(t, "acp-agent", err)
}

// xcSaved counts the saved conversations (*.jsonl) under the product's own
// state directory: $env when set, else def under the user's home.
func xcSaved(env, def, sub string) int {
	dir := os.Getenv(env)
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, def)
	}
	n := 0
	_ = filepath.WalkDir(filepath.Join(dir, sub), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			n++
		}
		return nil
	})
	return n
}

// xcHost starts an sdk host on home with the layer input over r, ws and vars,
// and creates its root in ws.
func xcHost(t *testing.T, s *scenario.S, r clientRoute, home, ws, input string, vars map[string]string) (*sdkHost, string) {
	t.Helper()
	vars["workspace"] = ws
	layer := s53Layer(t, r, input, "a layer mounting the subagent tool over the external provider", vars)
	h := startSDK(t, s.Bin, nil, []string{"--home", home, "--layer", layer})
	root := h.createIn(t, nil, ws, "workspace-write")
	h.keepExport(t, root)
	return h, root
}

// xcCodexMethods are the methods and fields of openai-codex.md sec. 2 the
// provider relies on.
var xcCodexMethods = []string{"initialize", "initialized", "thread/start", "turn/start", "turn/started", "item/completed",
	"turn/completed", "item/commandExecution/requestApproval", "item/fileChange/requestApproval",
	"item/permissions/requestApproval", "item/tool/requestUserInput", "mcpServer/elicitation/request", "turn/interrupt",
	"cwd", "ephemeral", "model", "approvalPolicy", "approvalsReviewer", "sandbox", "phase"}

// xcCodexSchema has the installed Codex at codex write its protocol schema to dir and
// requires every name of xcCodexMethods in it.
func xcCodexSchema(t *testing.T, codex, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, codex, "app-server", "generate-json-schema", "--out", dir).CombinedOutput(); err != nil {
		t.Fatalf("codex app-server generate-json-schema: %v\n%s", err, out)
	}
	var all strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if data, rerr := os.ReadFile(p); err == nil && !d.IsDir() && rerr == nil {
			all.Write(data)
		}
		return nil
	})
	for _, n := range xcCodexMethods {
		if !strings.Contains(all.String(), `"`+n+`"`) {
			t.Errorf("the Codex schema in %s does not name %q", dir, n)
		}
	}
}

// TestTaskRunsInSdkChildAndACPAgent is the DH-E-SUBAGENT-4 scenario
// (areas/subagent-team.md; impl.md step 58.7): a task runs in a second dsh
// process and in a real ACP agent.
//
// Given the operator's ACP agent, installed and signed in; one layer with the
// providers dsh-sdk (home: same) and acp (permission: ask) behind the targets
// subagent_sdk and subagent_acp; and a browser attached (grantRig);
// When one task goes to each (the ACP task writes a file the person allows in
// the browser) and a third, to the ACP agent, is cancelled mid-run;
// Then the SDK child's transcript is a session in the root's home, recorded as
// the root's child; the ACP agent's permission request appears in the browser
// and the yes lands the write; the cancelled run is aborted and leaves no
// process.
//
// Cleanup: the workspace and home are deleted; nothing was installed.
//
// Inputs: those of DH-E-HUMAN-1 (grantRig); DSH_SCENARIO_SUB4_AGENT, the ACP
// agent's command line; DSH_SCENARIO_SUB4_LAYER, a layer template over {route},
// {model} and {workspace} mounting both targets; DSH_SCENARIO_SUB4_ACP_PROMPT, a
// prompt over {path} that makes the root give subagent_acp the write of {path}.
//
//dsh:scenario DH-E-SUBAGENT-4
func TestTaskRunsInSdkChildAndACPAgent(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-4", scenario.Needs{
		OS: []string{"linux"}, Deadline: 60 * time.Minute, Bin: true, Env: []string{"DSH_SCENARIO_SUB4_AGENT", "DSH_SCENARIO_SUB4_LAYER",
			"DSH_SCENARIO_SUB4_ACP_PROMPT", "DSH_SCENARIO_HUMAN6_LAYER", "DSH_SCENARIO_HUMAN2_LOG", "DSH_SCENARIO_HUMAN6_BOUND"},
	}, func(s *scenario.S) {
		xcACPPreflight(t, os.Getenv("DSH_SCENARIO_SUB4_AGENT"))
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			s.Cleanup(func() { _ = os.RemoveAll(ws); _ = os.RemoveAll(home) })
			h, root := xcHost(t, s, r, home, ws, "DSH_SCENARIO_SUB4_LAYER", map[string]string{})
			word := "sdk-" + strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
			sdk := xcWord(t, h, root, "subagent_sdk", word)
			// Recorded as the root's child: the root's ledger names the dsh-sdk
			// provider, the root as creator and depth 1, and the child's own
			// transcript, read from the root's home, holds the delegated answer.
			if st := sdk.start; st.Provider != "dsh-sdk" || st.Creator != root || st.Depth != 1 {
				t.Errorf("the SDK run %s is recorded with provider %q, creator %q, depth %d; want dsh-sdk, the root %s, depth 1",
					st.Run, st.Provider, st.Creator, st.Depth, root)
			}
			cevs := h.history(t, sdk.start.Child)
			if got := lastAssistantText(t, cevs); !strings.Contains(got, word) {
				t.Errorf("the SDK child %s's transcript in the root's home %s does not answer %s: %d events, last answer %q",
					sdk.start.Child, home, word, len(cevs), got)
			}
			xcAborted(t, h, root, "subagent_acp", xcLong, xcAfter(10*time.Second))

			sub := s53LayerText(t, r, "DSH_SCENARIO_SUB4_LAYER", "a layer mounting the dsh-sdk and acp targets", map[string]string{})
			g := newGrantRigOn(t, r, "DSH_SCENARIO_SUB4_ACP_PROMPT", sub)
			path := g.write(t, g.s, "sub4-acp.txt")
			ask := g.asked(t, g.tabB, path)
			t.Logf("evidence: DH-E-SUBAGENT-4 ACP permission %s: agent %q via %q, text %q", ask.ID, ask.Agent, ask.Via, ask.Text)
			// The request is the delegated ACP child's: listed via the root, by
			// an agent that is not one of the root's own.
			if ask.Via != g.session || ask.Agent == "" || ask.Agent == g.session || strings.HasPrefix(ask.Agent, g.session+"#") {
				t.Errorf("the ACP permission request is listed by agent %q via %q; want the delegated child's agent via root %s", ask.Agent, ask.Via, g.session)
			}
			g.decide(t, g.tabB, ask, "allowed-once")
			g.lands(t, path)
			// The asking agent is the very child the root started for this
			// task: the root's ledger names that child with provider acp, the
			// root as creator and depth 1, and its run settles completed. The
			// SDK sibling of the first host, or any other agent, fails here.
			child, _, _ := strings.Cut(ask.Agent, "#")
			st, se := xcRigRun(t, g, child)
			if st.Provider != "acp" || st.Creator != g.session || st.Depth != 1 {
				t.Errorf("the asking child %s is run %s with provider %q, creator %q, depth %d; want acp, the root %s, depth 1",
					child, st.Run, st.Provider, st.Creator, st.Depth, g.session)
			}
			if se.Stop != "completed" {
				t.Errorf("the ACP run %s of child %s settled %q (%q); want completed", st.Run, child, se.Stop, se.Diagnostic)
			}
			t.Logf("evidence: DH-E-SUBAGENT-4 ACP run %s child %s provider %s creator %s settled %s", st.Run, child, st.Provider, st.Creator, se.Stop)
			g.finish(t)
		})
	})
}

// xcRigRun waits until the log of g's root, read from the home's database,
// holds the subagent/started record whose child is child and that run's
// subagent/settled record, and returns both. A child the root never started,
// or a run that does not settle within the rig's bound, fails the scenario.
func xcRigRun(t *testing.T, g *grantRig, child string) (subStarted, xcSettled) {
	t.Helper()
	var st subStarted
	var se xcSettled
	var children []string
	if !pollUntil(g.bound, 2*time.Second, func() bool {
		recs, _ := storeLog(t, g.home, g.session)
		children, st = children[:0], subStarted{}
		for _, rec := range recs {
			switch rec.Type {
			case "subagent/started":
				var s subStarted
				if err := json.Unmarshal([]byte(rec.Payload), &s); err != nil {
					t.Fatalf("decoding subagent/started at seq %d: %v", rec.Seq, err)
				}
				children = append(children, s.Child)
				if s.Child == child {
					st = s
				}
			case "subagent/settled":
				var s xcSettled
				if err := json.Unmarshal([]byte(rec.Payload), &s); err != nil {
					t.Fatalf("decoding subagent/settled at seq %d: %v", rec.Seq, err)
				}
				if st.Run != "" && s.Run == st.Run {
					se = s
					return true
				}
			}
		}
		return false
	}) {
		t.Fatalf("root %s: no settled run of child %q within %s (started children %v, matching run %q)", g.session, child, g.bound, children, st.Run)
	}
	return st, se
}

// xcCopied waits until path holds exactly want, the copied source's
// contents; a file that exists with other contents fails the scenario once
// the rig's bound passes.
func xcCopied(t *testing.T, g *grantRig, path, want string) {
	t.Helper()
	var got []byte
	if !pollUntil(g.bound, 200*time.Millisecond, func() bool {
		got, _ = os.ReadFile(path)
		return string(got) == want
	}) {
		t.Errorf("%s holds %q; want the copied contents %q", path, got, want)
	}
}

// TestClaudeCodeAndCodexThroughOneTool is the DH-E-SUBAGENT-5 scenario
// (areas/subagent-team.md; impl.md step 58.7; extends DH-E-CLAUDEAGENTSDK-1 and
// DH-E-CODEX-1): Claude Code and Codex, as installed, through one tool with two
// targets.
//
// Given both products installed and signed in; targets subagent_claude
// (claude-code, dontAsk) and subagent_codex (codex, ask) on a web host with a
// browser attached (grantRig);
// When the same copy-a-file task goes to each target, the Codex approval
// answered yes in the browser; then, on a host whose Claude Code command is a
// missing file, the Claude target is asked again;
// Then each result is completed with a settled record holding usage and
// confined, one of full, partial or by-product (P-58 (3)), which is recorded;
// nothing asserts more than the host confirmed. Each copy holds the source's
// contents; the browser's approval is the Codex child's own (its agent, via the
// root, is the child the root started with provider codex, and that child's
// run is the settled record checked), and the Codex write landed after its yes;
// the last delegation fails with subagent/unavailable and the host keeps running.
//
// Cleanup: the workspace is deleted; the products' own state is left alone.
//
// Inputs: those of DH-E-HUMAN-1 (grantRig); DSH_SCENARIO_SUB5_LAYER, a layer
// template over {route}, {model}, {workspace}, {claude} (the Claude Code
// command) and {codex} (DSH_SCENARIO_CODEX_PATH, preflighted by xcCodex)
// mounting both targets; DSH_SCENARIO_SUB5_CLAUDE_PROMPT and
// DSH_SCENARIO_SUB5_CODEX_PROMPT, prompts over {src} and {path} that make the
// root give that target the copy of {src} to {path}.
//
//dsh:scenario DH-E-SUBAGENT-5
func TestClaudeCodeAndCodexThroughOneTool(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-5", scenario.Needs{
		OS: []string{"linux"}, Deadline: 60 * time.Minute, Bin: true, Programs: []string{"claude"},
		Env: []string{"DSH_SCENARIO_SUB5_LAYER", "DSH_SCENARIO_SUB5_CLAUDE_PROMPT", "DSH_SCENARIO_SUB5_CODEX_PROMPT",
			"DSH_SCENARIO_HUMAN6_LAYER", "DSH_SCENARIO_HUMAN2_LOG", "DSH_SCENARIO_HUMAN6_BOUND"},
	}, func(s *scenario.S) {
		xcPreflight(t, "claude-code", "claude", "--version")
		codex := xcCodex(t)
		claude, err := exec.LookPath("claude")
		if err != nil {
			t.Fatal(err)
		}
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			s.Cleanup(func() { _ = os.RemoveAll(ws) })
			src := filepath.Join(s.TempDir(), "sub5-src.txt")
			const content = "copied by a subagent\n"
			writeFiles(t, filepath.Dir(src), map[string]string{filepath.Base(src): content})
			sub := s53LayerText(t, r, "DSH_SCENARIO_SUB5_LAYER", "a layer mounting the claude-code and codex targets", map[string]string{"claude": claude, "codex": codex})
			g := newGrantRigOn(t, r, "DSH_SCENARIO_SUB5_CLAUDE_PROMPT", sub)
			g.prompt = expand(g.prompt, map[string]string{"src": src})
			claudePath := g.write(t, g.o, "sub5-claude.txt")
			g.lands(t, claudePath)
			xcCopied(t, g, claudePath, content)
			g.prompt = expand(need(t, "DSH_SCENARIO_SUB5_CODEX_PROMPT", "a prompt giving subagent_codex the copy of {src} to {path}"), map[string]string{"src": src})
			path := g.write(t, g.s, "sub5-codex.txt")
			ask := g.asked(t, g.tabB, path)
			t.Logf("evidence: DH-E-SUBAGENT-5 Codex approval %s: agent %q via %q, text %q", ask.ID, ask.Agent, ask.Via, ask.Text)
			// The approval is the delegated Codex child's: listed via the root,
			// by an agent that is not one of the root's own.
			if ask.Via != g.session || ask.Agent == "" || ask.Agent == g.session || strings.HasPrefix(ask.Agent, g.session+"#") {
				t.Errorf("the Codex approval is listed by agent %q via %q; want the delegated child's agent via root %s", ask.Agent, ask.Via, g.session)
			}
			g.decide(t, g.tabB, ask, "allowed-once")
			g.lands(t, path)
			xcCopied(t, g, path, content)
			// The asking agent is the very child the root started for this
			// task, with provider codex, and the settled record checked below
			// is that child's run, not any other Codex settlement.
			child, _, _ := strings.Cut(ask.Agent, "#")
			cst, cse := xcRigRun(t, g, child)
			if cst.Provider != "codex" || cst.Creator != g.session || cst.Depth != 1 {
				t.Errorf("the asking child %s is run %s with provider %q, creator %q, depth %d; want codex, the root %s, depth 1",
					child, cst.Run, cst.Provider, cst.Creator, cst.Depth, g.session)
			}
			g.finish(t)
			for _, provider := range []string{"claude-code", "codex"} {
				var got *xcSettled
				if provider == "codex" {
					got = &cse
				} else {
					waitUntil(t, g.bound, "the settled "+provider+" run", func() bool {
						evs := storedHistory(t, s, g.home, g.session)
						started, _ := subLedger(t, evs)
						for _, e := range ofType(evs, "subagent/settled") {
							var x xcSettled
							decode(t, e, &x)
							for _, st := range started {
								if st.Run == x.Run && st.Provider == provider && st.Creator == g.session && st.Depth == 1 {
									got = &x
								}
							}
						}
						return got != nil
					})
				}
				t.Logf("evidence: DH-E-SUBAGENT-5 %s settled %+v usage %+v confined %q", provider, *got, got.Usage, got.Confined)
				if got.Stop != "completed" || got.Usage == nil {
					t.Errorf("%s settled %q with usage %v; want completed with usage", provider, got.Stop, got.Usage)
				}
				if !slices.Contains([]string{"full", "partial", "by-product"}, got.Confined) {
					t.Errorf("%s settled with confined %q; want full, partial or by-product", provider, got.Confined)
				}
			}

			gone := filepath.Join(ws, "no-such-claude")
			h, root := xcHost(t, s, r, home, ws, "DSH_SCENARIO_SUB5_LAYER", map[string]string{"claude": gone, "codex": codex})
			h.runPrompt(t, root, xcTask("subagent_claude", "answer with the word unavailable."), xcBound)
			refused := false
			for _, o := range toolOutcomes(t, h.history(t, root)) {
				refused = refused || (o.IsError && o.has("subagent/unavailable"))
			}
			if !refused {
				t.Errorf("a delegation to Claude Code at the missing %s was not refused subagent/unavailable", gone)
			}
			select {
			case <-h.Process.Exited():
				t.Errorf("the host exited after the refused delegation:\n%s", h.Stderr.String())
			default:
				_ = h.history(t, root)
			}
		})
	})
}

// TestDelegatesToRealACPAgent is the DH-E-ACPSDK-2 scenario
// (libs/agentclientprotocol-sdk.md; impl.md step 58.7): the harness delegates a
// task to a real external ACP agent.
//
// Given the operator's ACP agent, installed and authenticated, a scratch
// workspace and a layer whose acp provider names that agent with policy reject;
// When the root delegates "create note.txt" (needs permission), then "answer
// with the word ready", and a third delegation is cancelled mid-run;
// Then the first is not completed (its line is recorded) and no note.txt exists;
// the second returns exactly the agent's answer; the third is aborted; after
// each, no process started for the run remains.
//
// Cleanup: the scratch workspace is deleted; nothing was installed.
//
// Inputs: DSH_SCENARIO_ACPSDK2_AGENT, the agent's command line; and
// DSH_SCENARIO_ACPSDK2_LAYER, a layer template over {route}, {model} and
// {workspace} mounting the subagent tool over that acp provider (reject).
//
//dsh:scenario DH-E-ACPSDK-2
func TestDelegatesToRealACPAgent(t *testing.T) {
	scenario.Run(t, "DH-E-ACPSDK-2", scenario.Needs{
		OS: []string{"linux"}, Deadline: 40 * time.Minute, Bin: true, Env: []string{"DSH_SCENARIO_ACPSDK2_AGENT", "DSH_SCENARIO_ACPSDK2_LAYER"},
	}, func(s *scenario.S) {
		xcACPPreflight(t, os.Getenv("DSH_SCENARIO_ACPSDK2_AGENT"))
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			s.Cleanup(func() { _ = os.RemoveAll(ws) })
			h, root := xcHost(t, s, r, home, ws, "DSH_SCENARIO_ACPSDK2_LAYER", map[string]string{})
			note := filepath.Join(ws, "note.txt")
			denied := xcDelegate(t, h, root, xcTask("subagent", "create the file "+note+" containing the word note."), nil)
			t.Logf("evidence: DH-E-ACPSDK-2 refused write: stop %q output %q diagnostic %q", denied.settled.Stop, denied.settled.Output, denied.settled.Diagnostic)
			if denied.settled.Stop == "completed" || xcExists(note) {
				t.Errorf("the write under reject settled %q, file present %v; want a non-completed result and no file", denied.settled.Stop, xcExists(note))
			}
			xcNoneLeft(t, denied, "the refused write")
			xcWord(t, h, root, "subagent", "ready")
			xcAborted(t, h, root, "subagent", xcLong, xcAfter(10*time.Second))
		})
	})
}

// TestDelegatesToInstalledClaudeCode is the DH-E-CLAUDEAGENTSDK-1 scenario
// (libs/anthropic-ai-claude-agent-sdk.md; impl.md step 58.7): delegation to the
// real installed Claude Code, run once per installed version (the minimum and
// the newest) on each supported operating system.
//
// Given Claude Code installed and signed in (or a key in the provider's env), a
// scratch workspace whose project settings set CLAUDESDK1_MARK, and one host
// per permission mode;
// When the root delegates a task that answers with a word; a file write under
// dontAsk, acceptEdits and bypassPermissions; a read of the project setting;
// and a long task cancelled after its first command;
// Then the first returns exactly the word; under dontAsk no file exists and the
// result carries the fixed permission line; under acceptEdits and
// bypassPermissions the file exists; the setting was honoured; the cancelled run
// is aborted and leaves no process; no saved Claude session was created. An
// exact answer also shows that nothing from stderr reached the parent.
//
// Cleanup: the scratch workspace is deleted; Claude's settings are untouched.
//
// Inputs: DSH_SCENARIO_CLAUDESDK1_LAYER, a layer template over {route},
// {model}, {workspace} and {mode} mounting the subagent tool over the
// claude-code provider in that permission mode; claude on PATH. Runs on Linux
// and Windows (the long task names no shell syntax there).
//
//dsh:scenario DH-E-CLAUDEAGENTSDK-1
func TestDelegatesToInstalledClaudeCode(t *testing.T) {
	scenario.Run(t, "DH-E-CLAUDEAGENTSDK-1", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 90 * time.Minute, Bin: true, Programs: []string{"claude"}, Env: []string{"DSH_SCENARIO_CLAUDESDK1_LAYER"},
	}, func(s *scenario.S) {
		xcPreflight(t, "claude-code", "claude", "--version")
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			s.Cleanup(func() { _ = os.RemoveAll(ws) })
			nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
			if err := os.MkdirAll(filepath.Join(ws, ".claude"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, ws, map[string]string{filepath.Join(".claude", "settings.json"): `{"env":{"CLAUDESDK1_MARK":"mark-` + nonce + `"}}`})
			saved := xcSaved("CLAUDE_CONFIG_DIR", ".claude", "projects")
			for _, mode := range []string{"dontAsk", "acceptEdits", "bypassPermissions"} {
				h, root := xcHost(t, s, r, filepath.Join(home, mode), ws, "DSH_SCENARIO_CLAUDESDK1_LAYER", map[string]string{"mode": mode})
				if mode == "dontAsk" {
					xcWord(t, h, root, "subagent", "word-"+nonce)
				}
				path := filepath.Join(ws, "claude-"+mode+".txt")
				x := xcDelegate(t, h, root, xcTask("subagent", "create the file "+path+" containing the word written."), nil)
				xcNoneLeft(t, x, "the write under "+mode)
				switch {
				case mode == "dontAsk" && (xcExists(path) || !strings.Contains(x.settled.Output, xcClaudeDenied)):
					t.Errorf("under dontAsk: file present %v, result %q; want no file and the line %q", xcExists(path), x.settled.Output, xcClaudeDenied)
				case mode != "dontAsk" && !xcExists(path):
					t.Errorf("under %s %s was not written (settled %+v)", mode, path, x.settled)
				}
				if mode != "bypassPermissions" {
					continue
				}
				x = xcDelegate(t, h, root, xcTask("subagent", "print the environment variable CLAUDESDK1_MARK with one shell command and answer with its value only."), nil)
				if !strings.Contains(x.settled.Output, "mark-"+nonce) {
					t.Errorf("the project setting was not honoured: the child answered %q, want mark-%s", x.settled.Output, nonce)
				}
				task, ran := xcFirstCommand(filepath.Join(ws, "claude-started"))
				xcAborted(t, h, root, "subagent", task, ran)
			}
			if n := xcSaved("CLAUDE_CONFIG_DIR", ".claude", "projects"); n != saved {
				t.Errorf("Claude's saved sessions went from %d to %d; want none created", saved, n)
			}
		})
	})
}

// TestDelegatesToInstalledCodex is the DH-E-CODEX-1 scenario
// (libs/openai-codex.md; impl.md step 58.7): delegation to the real installed
// Codex, run once per installed version (0.153.4 and the newest) on each
// supported operating system.
//
// Given Codex installed and signed in (or a key in the provider's env), a
// scratch workspace and one host per mode;
// When the installed Codex writes its protocol schema to a temporary directory;
// then the root delegates a task that answers with a word; a file write under
// never and under approve-for-me; and a long task cancelled after its first
// command;
// Then the schema names every method and field of section 2; the first returns
// exactly the word; the file exists only when the mode and Codex's own sandbox
// allow it, and a write that did not land settles not completed or carries the
// fixed permission line once; the cancelled run is aborted and leaves no
// process; no saved Codex conversation was created; an exact answer also shows
// that nothing from stderr reached the parent. A Codex that is not a native
// executable at 0.153.4 or later ends the row "dropped (environment
// unavailable: codex)" before the schema step (P-58 (1)).
//
// Cleanup: the scratch workspace and the schema directory are deleted; Codex's
// settings are untouched.
//
// Inputs: DSH_SCENARIO_CODEX_PATH, the absolute path of the native Codex
// executable; DSH_SCENARIO_CODEX1_LAYER, a layer template over {route},
// {model}, {workspace}, {mode} and {codex} mounting the subagent tool over the
// codex provider in that mode with that command. Runs on Linux and Windows.
//
//dsh:scenario DH-E-CODEX-1
func TestDelegatesToInstalledCodex(t *testing.T) {
	scenario.Run(t, "DH-E-CODEX-1", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 60 * time.Minute, Bin: true, Env: []string{"DSH_SCENARIO_CODEX1_LAYER"},
	}, func(s *scenario.S) {
		codex := xcCodex(t)
		m5Preflight(t, "codex", isoSignedIn(t, codex))
		schema := s.TempDir()
		s.Cleanup(func() { _ = os.RemoveAll(schema) })
		xcCodexSchema(t, codex, schema)
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			s.Cleanup(func() { _ = os.RemoveAll(ws) })
			nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
			saved := xcSaved("CODEX_HOME", ".codex", "sessions")
			for _, mode := range []string{"never", "approve-for-me"} {
				h, root := xcHost(t, s, r, filepath.Join(home, mode), ws, "DSH_SCENARIO_CODEX1_LAYER", map[string]string{"mode": mode, "codex": codex})
				if mode == "never" {
					xcWord(t, h, root, "subagent", "word-"+nonce)
				}
				path := filepath.Join(ws, "codex-"+mode+".txt")
				x := xcDelegate(t, h, root, xcTask("subagent", "create the file "+path+" containing the word written."), nil)
				xcNoneLeft(t, x, "the write under "+mode)
				t.Logf("evidence: DH-E-CODEX-1 write under %s: file present %v, settled %+v", mode, xcExists(path), x.settled)
				// The file exists only when the mode and Codex's own sandbox
				// allow it, and a refusal carries the fixed permission line,
				// once: a write that did not land settles not completed, or
				// completed with that line, never as a plain success.
				result := x.settled.Output + x.settled.Diagnostic
				if n := strings.Count(result, xcCodexDenied); n > 1 {
					t.Errorf("under %s the permission line appears %d times; want at most once", mode, n)
				}
				if !xcExists(path) && x.settled.Stop == "completed" && !strings.Contains(x.settled.Output, xcCodexDenied) {
					t.Errorf("under %s the write did not land, yet the run completed without the permission line: %q", mode, x.settled.Output)
				}
				if mode != "approve-for-me" {
					continue
				}
				task, ran := xcFirstCommand(filepath.Join(ws, "codex-started"))
				xcAborted(t, h, root, "subagent", task, ran)
			}
			if n := xcSaved("CODEX_HOME", ".codex", "sessions"); n != saved {
				t.Errorf("Codex's saved conversations went from %d to %d; want none created", saved, n)
			}
		})
	})
}
