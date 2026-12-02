package live

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
)

// A preparing call keeps its reader across flushes (DH-D-UTIL-12): fed one
// byte per flush through Tails.Apply, each argument value is read once over
// all the flushes, and what is shown after every byte equals what a call fed
// the same prefix at once shows, so the row never depends on where the chunks
// broke or when it was drawn. A repeated key whose new value has begun hides
// the field until that value closes, then shows the last value.
//
//dsh:test DH-T-UTIL-10
func TestCallShowsTheSameWhateverTheChunks(t *testing.T) {
	for _, full := range []string{
		`{"path":"/a.go","line":12,"opts":{"all":true}}`,
		`{"a":1,"a":2,"b":"x","a":{"c":[1]}}`,
		`{"a":"x\"y","b":[1,{"c":2}],"a":null}`,
	} {
		var ts Tails
		ts.Apply("t1", liveTail(0, agent.StreamFrame{Kind: agent.FrameStart}))
		for i := range len(full) {
			f := agent.StreamFrame{Kind: agent.FrameChunk, Call: "c1", Args: full[i : i+1]}
			if i == 0 {
				f.Tool = "edit"
			}
			shown, _ := ts.Apply("t1", liveTail(i+1, f))
			once := &call{id: "c1", name: "edit"}
			once.append(full[:i+1])
			if want := once.view(); len(shown.Calls) != 1 || shown.Calls[0] != want {
				t.Fatalf("%s after %d bytes shows %+v, want %+v", full, i+1, shown.Calls, want)
			}
		}
		c := ts.tails[key{"t1", "s1"}].calls[0]
		if full == `{"path":"/a.go","line":12,"opts":{"all":true}}` && c.raws != 3 {
			t.Errorf("%d values read over %d flushes, want each of the 3 read once", c.raws, len(full))
		}
	}

	c := &call{id: "c1", name: "edit"}
	for _, d := range []string{`{"a":1,`, `"a":`, `"x`} {
		c.append(d)
		c.view()
	}
	if got := c.view().Args; got != "" {
		t.Errorf(`{"a":1,"a":"x read in three chunks shows %s, want nothing until a's new value closes`, got)
	}
	c.append(`",`)
	c.view()
	c.append(`"b":2}`)
	if got := c.view().Args; got != `{"a":"x","b":2}` {
		t.Errorf(`repeated key: args %s, want {"a":"x","b":2}`, got)
	}
}

func liveTail(seq int, f agent.StreamFrame) stream.LiveTail {
	f.Session, f.Turn, f.Step, f.Attempt, f.Seq = "s1", 1, 1, 1, seq
	return stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Frames: []agent.StreamFrame{f}}
}
