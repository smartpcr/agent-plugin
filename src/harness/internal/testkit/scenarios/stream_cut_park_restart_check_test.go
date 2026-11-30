//go:build scenario

package scenarios

import (
	"strconv"
	"strings"
	"testing"

	//lint:ignore scenarioimport checks the TC-20s id oracle over the browser lane driver's recorded messages (browser.Message); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// TestStreamIDProblems checks the TC-20s exactly-once oracle (streamIDProblems)
// on recorded streams: it passes consecutive delivery across a reset at the
// high-water mark and rejects a gap, a duplicate, a reset past what the tab
// received and a reset that moves back and replays events already received.
func TestStreamIDProblems(t *testing.T) {
	const sid = "s1"
	ev := func(spec string) []browser.Message {
		var out []browser.Message
		for f := range strings.FieldsSeq(spec) {
			name, seq, _ := strings.Cut(f, ":")
			out = append(out, browser.Message{Event: name, ID: sid + ":" + seq})
		}
		return out
	}
	seqs := func(name string, from, to int) string {
		var b strings.Builder
		for i := from; i <= to; i++ {
			b.WriteString(name + ":" + strconv.Itoa(i) + " ")
		}
		return b.String()
	}
	for name, tc := range map[string]struct {
		spec string
		want string // a fragment of the one problem; "" for none
	}{
		"consecutive":                  {seqs("session", 3, 9), ""},
		"reset at the high-water mark": {seqs("session", 1, 5) + "reset:5 " + seqs("session", 6, 8), ""},
		"gap":                          {"session:1 session:2 session:4", "3 to 3 are missing"},
		"duplicate":                    {"session:1 session:2 session:2 session:3", "repeats"},
		"reset past the tab":           {seqs("session", 1, 5) + "reset:7 session:8", "6 to 7 are missing"},
		"backward reset replays":       {seqs("session", 1, 10) + "reset:5 " + seqs("session", 6, 10), "repeats"},
	} {
		t.Run(name, func(t *testing.T) {
			got := streamIDProblems(sid, ev(tc.spec))
			switch {
			case tc.want == "" && len(got) != 0:
				t.Errorf("problems %q, want none", got)
			case tc.want != "" && (len(got) == 0 || !strings.Contains(got[0], tc.want)):
				t.Errorf("problems %q, want the first naming %q", got, tc.want)
			}
		})
	}
	if got := streamIDProblems(sid, ev("reset:4")); len(got) != 1 || !strings.Contains(got[0], "no session event") {
		t.Errorf("a stream of no session event: problems %q, want it named", got)
	}
}
