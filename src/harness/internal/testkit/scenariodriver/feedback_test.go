//go:build testhook && e2e

package scenariodriver

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
)

// The feedback verb records through human.feedback from a process that does
// not drive the session: nobody holds it, so the remark is applied once and
// its request settles applied.
func TestFeedbackVerbRecordsThroughTheComponent(t *testing.T) {
	root := newHome(t)
	id := emptySession(t, root)
	lines, err := run(t.Context(), "feedback", root, "", id, "the list wraps", "", "", "", "", "", nil, 0, nil, false, false, nil)
	if err != nil || len(lines) != 3 || lines[0] != "outcome="+string(feedback.Applied) || !strings.HasPrefix(lines[1], "request=req_") || !strings.HasPrefix(lines[2], "item=remark-") {
		t.Fatalf("feedback = %q, %v", lines, err)
	}
	recs, err := readLog(t.Context(), root, id)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if r.Type == feedback.RecordType.Name() && strings.Contains(string(r.Payload), "the list wraps") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d feedback/record events of the remark, want 1: %+v", n, recs)
	}
	if _, err := run(t.Context(), "feedback", root, "", id, "", "", "", "", "", "", nil, 0, nil, false, false, nil); err == nil {
		t.Error("feedback with no --text was accepted")
	}
}
