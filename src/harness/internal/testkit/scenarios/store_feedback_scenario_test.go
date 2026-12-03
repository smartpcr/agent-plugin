//go:build scenario

package scenarios

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	// The feedback event types, so storeLog decodes the log the filer wrote.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

var (
	feedbackOutcomeLine = regexp.MustCompile(`(?m)^outcome=(applied|pending)\s*$`)
	feedbackRequestLine = regexp.MustCompile(`(?m)^request=(req_\S+)\s*$`)
	feedbackItemLine    = regexp.MustCompile(`(?m)^item=(remark-\S+)\s*$`)
)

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
// item=.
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
	// count is how often the log holds text as feedback/record of item.
	count := func(text, item string) int {
		recs, _ := storeLog(t, root, id)
		n := 0
		for _, r := range recs {
			if r.Type == "feedback/record" && strings.Contains(string(r.Payload), text) && strings.Contains(string(r.Payload), item) {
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
	_, sum1 := storeLog(t, root, id)

	// (2) A holds the session: the change is filed for it and A applies it.
	r1 := file("R1 filed while A holds the session")
	scenario.Until(t, storeStepTimeout, func() bool { return count("R1 filed", r1) == 1 })
	if _, sum := storeLog(t, root, id); sum.Holder == nil || sum.Holder.PID != pidA {
		t.Fatalf("holder = %+v after the filing, want A (pid %d): the filer wrote past the holder", sum.Holder, pidA)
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
	recs, sum5 := storeLog(t, root, id)
	if sum5.Holder == nil || sum5.Holder.PID != pidB || sum5.LeaseEpoch < sum1.LeaseEpoch+1 {
		t.Fatalf("after the takeover: holder %+v epoch %d, want B (pid %d) and epoch past %d", sum5.Holder, sum5.LeaseEpoch, pidB, sum1.LeaseEpoch)
	}
	for text, item := range map[string]string{"R1 filed": r1, "R2 filed": r2} {
		if n := count(text, item); n != 1 {
			t.Fatalf("%s (%s) is in the log %d times, want exactly once", text, item, n)
		}
	}
	t.Logf("evidence: log of %s read from the database: seq 0 to %d (%d records), no gap; R1 and R2 once each; lease epoch %d -> %d", id, len(recs)-1, len(recs), sum1.LeaseEpoch, sum5.LeaseEpoch)

	_, _ = storeStep(t, "stop b", expand(killT, with("b")))
	_ = b
}
