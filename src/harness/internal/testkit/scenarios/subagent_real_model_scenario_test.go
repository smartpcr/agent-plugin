//go:build scenario

package scenarios

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// subStarted and subSettled are the parts of the ledger records
// subagent/started and subagent/settled (subagent-team.md sec. 6.2) the
// scenarios read.
type (
	subStarted struct {
		Run      string `json:"run"`
		Child    string `json:"child"`
		Creator  string `json:"creator"`
		Name     string `json:"name"`
		Provider string `json:"provider"`
		Kind     string `json:"kind"`
		Depth    int    `json:"depth"`
	}
	subSettled struct {
		Run        string `json:"run"`
		Child      string `json:"child"`
		Stop       string `json:"stop"`
		Diagnostic string `json:"diagnostic"`
	}
)

// subLedger reads the ledger records of a root's log evs.
func subLedger(t *testing.T, evs []protocol.Event) (started []subStarted, settled []subSettled) {
	t.Helper()
	for _, e := range ofType(evs, "subagent/started", "subagent/settled") {
		if e.Type == "subagent/started" {
			var s subStarted
			decode(t, e, &s)
			started = append(started, s)
			continue
		}
		var s subSettled
		decode(t, e, &s)
		settled = append(settled, s)
	}
	return started, settled
}

// unsettled are the runs of started with no settlement in settled.
func unsettled(started []subStarted, settled []subSettled) []string {
	done := map[string]bool{}
	for _, s := range settled {
		done[s.Run] = true
	}
	var open []string
	for _, s := range started {
		if !done[s.Run] {
			open = append(open, s.Run)
		}
	}
	return open
}

// descendants lists the process ids below pid from the platform's process table
// (ps), deepest last.
func descendants(t *testing.T, pid int) []int {
	t.Helper()
	children := map[int][]int{}
	for _, line := range strings.Split(mustShell(t, "ps -eo pid=,ppid="), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		c, err1 := strconv.Atoi(f[0])
		p, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			children[p] = append(children[p], c)
		}
	}
	var out []int
	for queue := children[pid]; len(queue) > 0; queue = queue[1:] {
		out = append(out, queue[0])
		queue = append(queue, children[queue[0]]...)
	}
	return out
}

// markerProcs is the process listing (pid and arguments) of every process whose
// command line holds marker; the bracket keeps the listing's own shell out.
func markerProcs(t *testing.T, marker string) []string {
	t.Helper()
	out, _ := shell(t, "pgrep -af '["+marker[:1]+"]"+marker[1:]+"' || true")
	var procs []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l != "" {
			procs = append(procs, l)
		}
	}
	return procs
}

// sleepProcs is the listing of the processes whose executable is sleep and
// whose command line is exactly marker ("sleep 60.N"): one per child running
// it, since wrappers such as sh -c or a sandbox launcher that also carry the
// marker in their arguments are not sleep and are left out.
func sleepProcs(t *testing.T, marker string) []string {
	t.Helper()
	out, _ := shell(t, "pgrep -x sleep -a || true")
	var procs []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if f := strings.Fields(l); len(f) > 1 && strings.Join(f[1:], " ") == marker {
			procs = append(procs, l)
		}
	}
	return procs
}

// alive is the subset of pids that still run.
func alive(t *testing.T, pids []int) []int {
	t.Helper()
	var out []int
	for _, p := range pids {
		if pidAlive(t, p) {
			out = append(out, p)
		}
	}
	return out
}

// reapLater kills, when the scenario ends, every pid that still runs: the
// cleanup by recorded process id.
func reapLater(t *testing.T, pids []int) {
	t.Helper()
	t.Cleanup(func() {
		for _, p := range alive(t, pids) {
			_, _ = shell(t, "kill -KILL "+strconv.Itoa(p))
		}
	})
}

// TestRealModelDelegatesAndForks is the DH-E-SUBAGENT-1 scenario (harness:DSH-M4
// e2e-scenarios.md; impl.md step 32.9): a real model delegates, is told the
// results, and a fork reuses the prefix.
//
// Given an empty home, a workspace with two small files and depth 2;
// When the root is asked to give one file to subagent, one to subagent_fork,
// and to have the first child delegate a check to a child of its own;
// Then the root's log holds three subagent/started, three subagent/settled and
// two notices; the intermediate child's log holds its child's notice after its
// own first turn end; the root's final answer cites both results; the fork
// child's first cached input is recorded.
//
// Inputs: DSH_SCENARIO_SUB1_LAYER, a layer template over {route}, {model} and
// {workspace} mounting the in-process subagent tool (depth 2, a fork target
// named fork) and a read tool.
//
//dsh:scenario DH-E-SUBAGENT-1
func TestRealModelDelegatesAndForks(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-1", scenario.Needs{
		OS: []string{"linux"}, Deadline: 40 * time.Minute, Env: []string{"DSH_SCENARIO_SUB1_LAYER"}, Bin: true,
	}, func(s *scenario.S) {
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			layer := s53Layer(t, r, "DSH_SCENARIO_SUB1_LAYER", "an sdk layer mounting the subagent tool with depth 2 and a fork target",
				map[string]string{"workspace": ws})
			nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
			codeA, codeB := "alpha-"+nonce, "beta-"+nonce
			writeFiles(t, ws, map[string]string{"alpha.txt": "the code is " + codeA + "\n", "beta.txt": "the code is " + codeB + "\n"})
			h := startSDK(t, s.Bin, nil, []string{"--home", home, "--layer", layer})
			root := h.createIn(t, nil, ws, "workspace-write")
			h.keepExport(t, root)
			h.runPrompt(t, root, "Use the subagent tool to have a child read alpha.txt and report the code in it; tell that child to use its own subagent tool to have a child of its own check that alpha.txt exists. "+
				"Use the subagent_fork tool to have a fork read beta.txt and report the code in it. Wait for both, then answer with both codes.", 30*time.Minute)
			var evs []protocol.Event
			var started []subStarted
			var settled []subSettled
			if !pollUntil(5*time.Minute, 5*time.Second, func() bool {
				evs = h.history(t, root)
				started, settled = subLedger(t, evs)
				return len(started) >= 3 && len(unsettled(started, settled)) == 0 && bracketed(t, evs) == ""
			}) {
				t.Fatalf("the tree of %s is not quiet: %d started, %d settled", root, len(started), len(settled))
			}
			notices := sourced(t, evs, "subagent-settled")
			t.Logf("evidence: DH-E-SUBAGENT-1 root %s: started %+v; settled %+v; %d notices", root, started, settled, len(notices))
			if len(started) != 3 || len(settled) != 3 || len(notices) != 2 {
				t.Errorf("root log: %d started, %d settled, %d notices; want 3, 3 and 2", len(started), len(settled), len(notices))
			}
			var fork, mid *subStarted
			deep := false
			for i := range started {
				switch r := &started[i]; {
				case r.Kind == "fork":
					fork = r
				case r.Depth == 2:
					deep = true
				case r.Depth == 1:
					mid = r
				}
			}
			if fork == nil || mid == nil || !deep {
				t.Fatalf("the ledger lacks a fork, a depth-1 spawn or a depth-2 run: %+v", started)
			}
			midEvs := h.history(t, mid.Child)
			ends := ofType(midEvs, "turn/end")
			midNotices := ofType(midEvs, "user/message")
			var noticeSeq int64 = -1
			for _, e := range midNotices {
				var m s53Message
				decode(t, e, &m)
				if m.Message.Source != nil && m.Message.Source.Kind == "subagent-settled" {
					noticeSeq = e.Seq
					break
				}
			}
			if noticeSeq < 0 || len(ends) == 0 || noticeSeq < ends[0].Seq {
				t.Errorf("the intermediate child %s holds its child's notice at seq %d; want one after its first turn end (%d turn ends)", mid.Child, noticeSeq, len(ends))
			}
			final := lastAssistantText(t, evs)
			if !strings.Contains(final, codeA) || !strings.Contains(final, codeB) {
				t.Errorf("the root's final answer does not cite both results (%s, %s): %q", codeA, codeB, final)
			}
			cached := "none reported"
			if msgs := ofType(h.history(t, fork.Child), "assistant/message"); len(msgs) > 0 {
				var m wireSettlement
				decode(t, msgs[0], &m)
				if m.Usage != nil {
					cached = strconv.Itoa(m.Usage.CacheRead)
				}
			}
			t.Logf("evidence: DH-E-SUBAGENT-1 fork child %s first request cached input tokens: %s (recorded, not asserted)", fork.Child, cached)
		})
	})
}

// TestStopAndKillLeaveNoChild is the DH-E-SUBAGENT-2 scenario (harness:DSH-M4
// e2e-scenarios.md; impl.md step 32.9, in-process spawn provider only under
// M4-I-4): stopping and killing the host leave no child and an honest ledger.
//
// Given an empty home on the SQLite store, the shell tool under the real
// sandbox and the in-process subagent tool; a root that starts three children
// each running a 60-second command;
// When run A asks the host to stop (SIGTERM) while they run, and run B kills
// the host process alone (SIGKILL), after which a second dsh resumes root B;
// Then run A: before any resume the root's log settles every start and no
// process the host started remains; run B: no child process remains, the resume
// appends three interrupted settlements and one notice each, and nothing is
// continued.
//
// Inputs: DSH_SCENARIO_SUB2_LAYER, a layer template over {route}, {model} and
// {workspace} with the SQLite store, the sandboxed shell tool and the in-process
// subagent tool (spawn only) allowing three active children.
//
//dsh:scenario DH-E-SUBAGENT-2
func TestStopAndKillLeaveNoChild(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-2", scenario.Needs{
		OS: []string{"linux"}, Deadline: 40 * time.Minute, Env: []string{"DSH_SCENARIO_SUB2_LAYER"}, Bin: true,
	}, func(s *scenario.S) {
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			layer := s53Layer(t, r, "DSH_SCENARIO_SUB2_LAYER", "an sdk layer with the SQLite store, the sandboxed shell and the in-process subagent tool",
				map[string]string{"workspace": ws})
			args := []string{"--home", home, "--layer", layer}
			// fanOut starts a root on a fresh host whose three children each run a
			// marked 60-second command, and returns them once all three run.
			fanOut := func(run string) (*sdkHost, string, string, []int) {
				marker := "sleep 60." + strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
				h := startSDK(t, s.Bin, nil, args)
				root := h.createIn(t, nil, ws, "workspace-write")
				h.keepExport(t, root)
				h.prompt(t, root, fmt.Sprintf("Use the subagent tool three times with wait false to start three children named c1, c2 and c3. "+
					"Each child must run exactly this shell command and nothing else: %s; echo done. Then wait for all three with wait_agent.", marker))
				if !pollUntil(10*time.Minute, time.Second, func() bool { return len(sleepProcs(t, marker)) >= 3 }) {
					t.Fatalf("run %s: three children never ran %q at once: sleep processes %q, listing %q", run, marker, sleepProcs(t, marker), markerProcs(t, marker))
				}
				tree := descendants(t, h.Process.Pid())
				reapLater(t, tree)
				t.Logf("evidence: DH-E-SUBAGENT-2 run %s root %s: host pid %d, descendants %v, sleep processes %q, listing %q", run, root, h.Process.Pid(), tree, sleepProcs(t, marker), markerProcs(t, marker))
				return h, root, marker, tree
			}
			// stored reads root's log on a host of its own started with the
			// scenario's layer: storedHistory's bare host has no --layer and would
			// open the default store, not the SQLite store the layer selects.
			stored := func(root string) []protocol.Event {
				h := startSDK(t, s.Bin, nil, args)
				defer termSDK(t, h)
				return h.history(t, root)
			}

			a, rootA, markA, treeA := fanOut("A")
			termSDK(t, a)
			pollUntil(10*time.Second, 500*time.Millisecond, func() bool { return len(alive(t, treeA)) == 0 })
			if left := alive(t, treeA); len(left) > 0 || len(markerProcs(t, markA)) > 0 {
				t.Errorf("run A: processes the host started remain after its stop: pids %v, listing %q", left, markerProcs(t, markA))
			}
			startedA, settledA := subLedger(t, stored(rootA))
			t.Logf("evidence: DH-E-SUBAGENT-2 run A before resume: started %+v; settled %+v", startedA, settledA)
			if open := unsettled(startedA, settledA); len(startedA) != 3 || len(open) > 0 {
				t.Errorf("run A: %d starts, runs %v unsettled before any resume; want three starts all settled", len(startedA), open)
			}

			b, rootB, markB, treeB := fanOut("B")
			// SIGKILL the recorded host pid alone. launcher's Process.Kill kills
			// every member of the tree it owns, which would remove the very
			// orphans this run must detect; its exit alone stops nobody else.
			hostB := b.Process.Pid()
			mustShell(t, "kill -KILL "+strconv.Itoa(hostB))
			select {
			case <-b.Process.Exited():
			case <-time.After(time.Minute):
				t.Fatalf("the host (pid %d) outlived its SIGKILL", hostB)
			}
			// Observed before any cleanup: reapLater's kills run only when the
			// scenario ends.
			pollUntil(10*time.Second, 500*time.Millisecond, func() bool { return len(alive(t, treeB)) == 0 })
			leftB, listingB := alive(t, treeB), markerProcs(t, markB)
			t.Logf("evidence: DH-E-SUBAGENT-2 run B after SIGKILL of host pid %d alone: descendants before %v, still alive %v, listing %q", hostB, treeB, leftB, listingB)
			if len(leftB) > 0 || len(listingB) > 0 {
				t.Errorf("run B: child processes remain after the host's kill: pids %v, listing %q", leftB, listingB)
			}
			pre := stored(rootB)
			startedB, settledPre := subLedger(t, pre)
			h2 := startSDK(t, s.Bin, nil, args)
			var res protocol.SessionResumeResult
			h2.call(t, "session/resume", protocol.SessionResumeParams{SessionID: rootB}, &res)
			time.Sleep(30 * time.Second)
			evs := h2.history(t, rootB)
			after := evs[min(len(pre), len(evs)):]
			restarted, settled := subLedger(t, after)
			var notices []string
			for _, m := range sourced(t, after, "subagent-settled") {
				notices = append(notices, m.text())
			}
			t.Logf("evidence: DH-E-SUBAGENT-2 run B: %d events before the resume (started %+v, settled %+v); since (closedInterruptedTurn %v): settled %+v, notices %q, restarts %+v",
				len(pre), startedB, settledPre, res.ClosedInterruptedTurn, settled, notices, restarted)
			for _, f := range recoveryFaults(startedB, settledPre, settled, notices) {
				t.Errorf("run B: %s", f)
			}
			if len(restarted) > 0 || len(markerProcs(t, markB)) > 0 {
				t.Errorf("run B: a run was continued across the resume: %+v, listing %q", restarted, markerProcs(t, markB))
			}
		})
	})
}

// recoveryFaults checks DH-E-SUBAGENT-2 run B: the kill left exactly the three
// started runs open (none settled before), and everything appended since the
// pre-resume cursor settles each of them once, interrupted, with one notice
// naming its run.
func recoveryFaults(started []subStarted, before, since []subSettled, notices []string) []string {
	var bad []string
	if len(started) != 3 {
		bad = append(bad, fmt.Sprintf("%d runs started before the kill; want 3", len(started)))
	}
	if len(before) > 0 {
		bad = append(bad, fmt.Sprintf("runs settled before the resume: %+v", before))
	}
	ours := map[string]bool{}
	for _, st := range started {
		ours[st.Run] = true
		n := 0
		for _, s := range since {
			if s.Run == st.Run {
				n++
				if s.Stop != "interrupted" {
					bad = append(bad, fmt.Sprintf("run %s settled %s; want interrupted", st.Run, s.Stop))
				}
			}
		}
		if n != 1 {
			bad = append(bad, fmt.Sprintf("run %s has %d settlements since the resume; want 1", st.Run, n))
		}
		n = 0
		for _, text := range notices {
			if strings.Contains(text, "run "+st.Run+",") {
				n++
			}
		}
		if n != 1 {
			bad = append(bad, fmt.Sprintf("run %s has %d notices since the resume; want 1", st.Run, n))
		}
	}
	for _, s := range since {
		if !ours[s.Run] {
			bad = append(bad, fmt.Sprintf("settlement of run %s that did not start before the kill", s.Run))
		}
	}
	if len(notices) != len(started) {
		bad = append(bad, fmt.Sprintf("%d notices since the resume; want one per run", len(notices)))
	}
	return bad
}

// teamTask is the part of a team/task payload the board check reads.
type teamTask struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Status   string `json:"status"`
	Owner    string `json:"owner"`
	Cause    string `json:"cause"`
	Seq      int64  `json:"-"`
}

// boardFaults checks DH-E-SUBAGENT-6 on the board's records in log order: no
// task changes owner without being released first; blocked is claimed only
// after first completes; first is released by a recorded revision with a cause
// and claimed again by another owner.
func boardFaults(tasks []teamTask, first, blocked string) []string {
	var bad []string
	owner := map[string]string{}
	completed, released, reclaimed := false, "", false
	for _, k := range tasks {
		if prev := owner[k.ID]; prev != "" && k.Owner != "" && k.Owner != prev {
			bad = append(bad, fmt.Sprintf("task %s rev %d has owner %s while %s still owns it", k.ID, k.Revision, k.Owner, prev))
		}
		switch {
		case k.ID == first && k.Status == "completed":
			completed = true
		case k.ID == blocked && k.Owner != "" && !completed:
			bad = append(bad, fmt.Sprintf("blocked task %s claimed by %s at rev %d before %s completed", k.ID, k.Owner, k.Revision, first))
		case k.ID == first && k.Owner == "" && owner[k.ID] != "" && k.Cause != "":
			released = owner[k.ID]
		case k.ID == first && released != "" && k.Owner != "" && k.Owner != released:
			reclaimed = true
		}
		owner[k.ID] = k.Owner
	}
	if released == "" {
		bad = append(bad, fmt.Sprintf("task %s was never released by a recorded revision with a cause", first))
	} else if !reclaimed {
		bad = append(bad, fmt.Sprintf("task %s released from %s was never claimed again", first, released))
	}
	if !completed {
		bad = append(bad, fmt.Sprintf("task %s never completed", first))
	}
	return bad
}

// TestTwoAgentsShareATaskBoard is the DH-E-SUBAGENT-6 scenario (harness:DSH-M4
// e2e-scenarios.md; impl.md step 32.9): two real agents share a task board.
//
// Given Team mode on and two tasks, the second blocked by the first;
// When the root starts two members each told to claim what is ready, and the
// member owning the first task is interrupted and a fresh member started;
// Then no task has two owners, the blocked task is claimed only after the first
// completes, and the interrupted owner's task is released by a recorded
// revision and claimed again.
//
// Inputs: DSH_SCENARIO_SUB6_LAYER, a layer template over {route}, {model} and
// {workspace} with the team board on by default and the in-process subagent
// and shell tools.
//
//dsh:scenario DH-E-SUBAGENT-6
func TestTwoAgentsShareATaskBoard(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-6", scenario.Needs{
		OS: []string{"linux"}, Deadline: 60 * time.Minute, Env: []string{"DSH_SCENARIO_SUB6_LAYER"}, Bin: true,
	}, func(s *scenario.S) {
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			layer := s53Layer(t, r, "DSH_SCENARIO_SUB6_LAYER", "an sdk layer with the team board on and the subagent and shell tools",
				map[string]string{"workspace": ws})
			h := startSDK(t, s.Bin, nil, []string{"--home", home, "--layer", layer})
			root := h.createIn(t, nil, ws, "workspace-write")
			h.keepExport(t, root)
			member := "Repeat until team_task_list shows no pending task: claim a ready task with team_task_update op claim, do it, then complete it."
			h.runPrompt(t, root, "Create two team tasks with team_task_create: first, subject \"first\": run the shell command sleep 120 and then write first.txt; "+
				"second, subject \"second\": write second.txt, blocked_by the first task's id. Then use the subagent tool with wait false to start two members named m1 and m2, each told: "+
				strconv.Quote(member)+" Then answer with the first task's id.", 15*time.Minute)
			var tasks []teamTask
			read := func() []teamTask {
				tasks = nil
				for _, e := range ofType(h.history(t, root), "team/task") {
					var k teamTask
					decode(t, e, &k)
					k.Seq = e.Seq
					tasks = append(tasks, k)
				}
				return tasks
			}
			var first, blocked, owner string
			if !pollUntil(10*time.Minute, 2*time.Second, func() bool {
				for _, k := range read() {
					if first == "" {
						first = k.ID
					} else if blocked == "" && k.ID != first {
						blocked = k.ID
					}
					if k.ID == first {
						owner = k.Owner
					}
				}
				return owner != ""
			}) {
				t.Fatalf("no member claimed the first task within 10m: %+v", tasks)
			}
			h.runPrompt(t, root, fmt.Sprintf("Call interrupt_agent on the member that owns team task %s. Then start a member named m3 with the subagent tool and wait false, told: %q", first, member), 15*time.Minute)
			if !pollUntil(20*time.Minute, 5*time.Second, func() bool {
				done := 0
				for _, k := range read() {
					if k.Status == "completed" {
						done++
					}
				}
				return done >= 2
			}) {
				t.Errorf("the two tasks did not both complete within 20m: %+v", tasks)
			}
			t.Logf("evidence: DH-E-SUBAGENT-6 root %s: first %s (owner %s interrupted), blocked %s; board %+v", root, first, owner, blocked, tasks)
			if bad := boardFaults(tasks, first, blocked); len(bad) > 0 {
				t.Errorf("board: %s", strings.Join(bad, "; "))
			}
		})
	})
}
