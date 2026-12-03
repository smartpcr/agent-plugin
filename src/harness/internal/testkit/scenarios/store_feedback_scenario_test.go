//go:build scenario

package scenarios

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

var (
	feedbackOutcomeLine = regexp.MustCompile(`(?m)^outcome=(applied|pending)\s*$`)
	feedbackRequestLine = regexp.MustCompile(`(?m)^request=(req_\S+)\s*$`)
	feedbackItemLine    = regexp.MustCompile(`(?m)^item=(remark-\S+)\s*$`)
	feedbackLogHead     = regexp.MustCompile(`(?m)^records=(\d+)\s*\r?\nepoch=(\d+)\s*\r?\nholder_pid=(\d+)\s*$`)
	feedbackLogLine     = regexp.MustCompile(`(?m)^feedback=(\S+) (.*?)\s*$`)
)

// feedbackLog is the log as DSH_SCENARIO_STORE1_LOG prints it.
type feedbackLog struct {
	records, epoch, holder int
	events                 [][2]string // type and payload of each feedback event
}

// TestTwoProcessesFileFeedbackAcrossATakeover is DH-E-STORE-1 in its feedback
// form (M4-I-7, impl.md U-K1-5): a third real process files feedback through
// human.feedback on a session another dsh process holds, while that holder
// lives and across its death and a takeover, and each remark lands exactly
// once. Guarded; executed in DH-S-35 (batch 35.7) on scratch homes; the
// takeover form TestTwoProcessesShareOneHomeWithOneWriter runs in DH-S-16.
//
// Given an empty home and processes A and B each started as a headless host on
// it with the replay model provider, when (1) A creates a session and runs a
// turn, (2) a feedback process files remark R1 on it, (3) A starts a long turn
// and is killed by the operating system, (4) the feedback process files R2,
// and (5) B resumes the session and runs a turn, then at (2) and (4) the filing
// process reports applied or pending with a request id and never writes past
// the holder; R1 is in the log once while A still holds it; after (5) the lease
// epoch has risen by one, B holds the session, and R1 and R2 are each in the
// log exactly once as feedback/record under the item the filer was given, with
// seq 0 to n and no gap or duplicate. Each process step has a 60 second timeout.
//
// Inputs are the DH-E-STORE-1 command templates (START, PID, CREATE, RESUME,
// BEGIN, KILL) and DSH_SCENARIO_STORE1_FEEDBACK, a command line over {home},
// {session} and {text} that records remark {text} on {session} through
// human.feedback from a process of its own and prints outcome=, request= and
// item=, and DSH_SCENARIO_STORE1_LOG, a command line over {home} and {session}
// that reads the log from the home's database, refuses a seq gap or duplicate,
// and prints records=, epoch=, holder_pid= and feedback=<type> <payload> for
// each feedback event.
//
// It is a form of DH-E-STORE-1, not its scenario test: only a batch that names
// it (guarded.Batch.Forms) runs it.
//
//dsh:scenario-form DH-E-STORE-1
func TestTwoProcessesFileFeedbackAcrossATakeover(t *testing.T) {
	root := scenario.Home(t)
	startT := need(t, "DSH_SCENARIO_STORE1_START", "command starting {proc} as a headless host on {home}")
	pidT := need(t, "DSH_SCENARIO_STORE1_PID", "command printing pid=<n> for {proc}")
	createT := need(t, "DSH_SCENARIO_STORE1_CREATE", "command making {proc} create a session and run a turn")
	resumeT := need(t, "DSH_SCENARIO_STORE1_RESUME", "command making {proc} resume {session} and run a turn")
	beginT := need(t, "DSH_SCENARIO_STORE1_BEGIN", "command making {proc} start a long turn on {session}")
	killT := need(t, "DSH_SCENARIO_STORE1_KILL", "command killing {proc} without a clean stop")
	feedbackT := need(t, "DSH_SCENARIO_STORE1_FEEDBACK", "command recording remark {text} on {session} through human.feedback")
	logT := need(t, "DSH_SCENARIO_STORE1_LOG", "command printing the feedback events, lease epoch and holder of {session}")
	var id string
	with := func(proc string) map[string]string {
		return map[string]string{"home": root, "proc": proc, "session": id}
	}
	pidOf := func(proc string) int {
		out, err := storeStep(t, proc+" pid", expand(pidT, with(proc)))
		m := storePIDLine.FindStringSubmatch(out)
		if err != nil || m == nil {
			t.Fatalf("no pid for %s: %v\n%s", proc, err, out)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	// file records text and returns the item the filer was given.
	file := func(text string) string {
		out, err := storeStep(t, "file "+text, expand(feedbackT, map[string]string{"home": root, "session": id, "text": text}))
		o, rq, it := feedbackOutcomeLine.FindStringSubmatch(out), feedbackRequestLine.FindStringSubmatch(out), feedbackItemLine.FindStringSubmatch(out)
		if err != nil || o == nil || rq == nil || it == nil {
			t.Fatalf("filing %q: want outcome applied or pending, a request and an item: %v\n%s", text, err, out)
		}
		t.Logf("evidence: %q filed %s under %s as %s", text, o[1], rq[1], it[1])
		return it[1]
	}
	readLog := func() feedbackLog {
		out, err := storeStep(t, "read the log", expand(logT, with("")))
		h := feedbackLogHead.FindStringSubmatch(out)
		if err != nil || h == nil {
			t.Fatalf("reading the log of %s: %v\n%s", id, err, out)
		}
		var l feedbackLog
		l.records, _ = strconv.Atoi(h[1])
		l.epoch, _ = strconv.Atoi(h[2])
		l.holder, _ = strconv.Atoi(h[3])
		for _, m := range feedbackLogLine.FindAllStringSubmatch(out, -1) {
			l.events = append(l.events, [2]string{m[1], m[2]})
		}
		return l
	}
	// count is how often the log holds text as feedback/record of item.
	count := func(text, item string) int {
		n := 0
		for _, e := range readLog().events {
			if e[0] == "feedback/record" && strings.Contains(e[1], text) && strings.Contains(e[1], item) {
				n++
			}
		}
		return n
	}

	a := startShell(t, expand(startT, with("a")))
	b := startShell(t, expand(startT, with("b")))
	pidA, pidB := pidOf("a"), pidOf("b")

	// (1)
	out, err := storeStep(t, "A creates", expand(createT, with("a")))
	m := storeSessionLine.FindStringSubmatch(out)
	if err != nil || m == nil {
		t.Fatalf("A could not create a session: %v\n%s", err, out)
	}
	id = m[1]
	sum1 := readLog()

	// (2) A holds the session: the change is filed for it and A applies it.
	r1 := file("R1 filed while A holds the session")
	scenario.Until(t, storeStepTimeout, func() bool { return count("R1 filed", r1) == 1 })
	if sum := readLog(); sum.holder != pidA {
		t.Fatalf("holder pid = %d after the filing, want A (pid %d): the filer wrote past the holder", sum.holder, pidA)
	}

	// (3)
	if out, err := storeStep(t, "A begins a long turn", expand(beginT, with("a"))); err != nil {
		t.Fatalf("A could not begin a long turn: %v\n%s", err, out)
	}
	if out, err := storeStep(t, "kill A", expand(killT, with("a"))); err != nil {
		t.Fatalf("killing A: %v\n%s", err, out)
	}
	select {
	case <-a.done:
	case <-time.After(storeStepTimeout):
		t.Fatal("A did not exit after the kill")
	}

	// (4) and (5)
	r2 := file("R2 filed across the takeover")
	if out, err := storeStep(t, "B resumes", expand(resumeT, with("b"))); err != nil {
		t.Fatalf("B's resume after A died failed: %v\n%s", err, out)
	}
	scenario.Until(t, storeStepTimeout, func() bool { return count("R2 filed", r2) >= 1 })
	sum5 := readLog()
	if sum5.holder != pidB || sum5.epoch < sum1.epoch+1 {
		t.Fatalf("after the takeover: holder pid %d epoch %d, want B (pid %d) and epoch past %d", sum5.holder, sum5.epoch, pidB, sum1.epoch)
	}
	for text, item := range map[string]string{"R1 filed": r1, "R2 filed": r2} {
		if n := count(text, item); n != 1 {
			t.Fatalf("%s (%s) is in the log %d times, want exactly once", text, item, n)
		}
	}
	t.Logf("evidence: log of %s read from the database: seq 0 to %d (%d records), no gap; R1 and R2 once each; lease epoch %d -> %d", id, sum5.records-1, sum5.records, sum1.epoch, sum5.epoch)

	_, _ = storeStep(t, "stop b", expand(killT, with("b")))
	_ = b
}
