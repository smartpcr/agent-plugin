//go:build scenario

package scenarios

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// xmisc3Title is one session/title event of the log.
type xmisc3Title struct {
	seq        int64
	Title      string `json:"title"`
	Source     string `json:"source"`
	RequestSeq *int64 `json:"request_seq"`
}

// xmisc3Attempt is one session/title-attempt event of the log.
type xmisc3Attempt struct {
	seq        int64
	RequestSeq int64  `json:"request_seq"`
	Outcome    string `json:"outcome"`
	Text       string `json:"text"`
}

// xmisc3Request is one session/title-request event with the attempts that name
// it.
type xmisc3Request struct {
	seq      int64
	Covers   []int64 `json:"message_seqs"`
	attempts []xmisc3Attempt
}

// accepted reports whether the request's one attempt was accepted.
func (r xmisc3Request) accepted() bool {
	return len(r.attempts) == 1 && r.attempts[0].Outcome == "accepted"
}

// from reports whether the accepted request r generated the title.
func (ti xmisc3Title) from(r xmisc3Request) bool {
	return ti.Source == "generated" && ti.RequestSeq != nil && *ti.RequestSeq == r.seq && r.accepted()
}

func xmisc3Titles(t *testing.T, evs []protocol.Event) []xmisc3Title {
	t.Helper()
	var out []xmisc3Title
	for _, ev := range ofType(evs, "session/title") {
		ti := xmisc3Title{seq: ev.Seq}
		decode(t, ev, &ti)
		out = append(out, ti)
	}
	return out
}

func xmisc3Requests(t *testing.T, evs []protocol.Event) []xmisc3Request {
	t.Helper()
	var out []xmisc3Request
	for _, ev := range ofType(evs, "session/title-request") {
		r := xmisc3Request{seq: ev.Seq}
		decode(t, ev, &r)
		for _, at := range ofType(evs, "session/title-attempt") {
			a := xmisc3Attempt{seq: at.Seq}
			decode(t, at, &a)
			if a.RequestSeq == r.seq {
				r.attempts = append(r.attempts, a)
			}
		}
		out = append(out, r)
	}
	return out
}

// xmisc3Prompt is the seq of the first user/message after seq from whose text
// is prompt, or -1.
func xmisc3Prompt(t *testing.T, evs []protocol.Event, from int64, prompt string) int64 {
	t.Helper()
	for _, ev := range ofType(evs, "user/message") {
		var m struct {
			Message struct {
				Blocks []struct {
					Text *struct {
						Text string `json:"text"`
					} `json:"text"`
				} `json:"blocks"`
			} `json:"message"`
		}
		decode(t, ev, &m)
		var parts []string
		for _, b := range m.Message.Blocks {
			if b.Text != nil {
				parts = append(parts, b.Text.Text)
			}
		}
		if ev.Seq > from && strings.TrimSpace(strings.Join(parts, "\n")) == prompt {
			return ev.Seq
		}
	}
	return -1
}

// xmisc3Settled is the prompt's own request, the first that covers it, once an
// attempt has settled it. A request for an earlier prompt never counts.
func xmisc3Settled(t *testing.T, evs []protocol.Event, prompt int64) (xmisc3Request, bool) {
	t.Helper()
	for _, r := range xmisc3Requests(t, evs) {
		if slices.Contains(r.Covers, prompt) {
			return r, len(r.attempts) > 0
		}
	}
	return xmisc3Request{}, false
}

// xmisc3Problems checks the title events against the prompts they belong to:
// each request is filed after the turn/end of the newest prompt it covers and
// covers a prompt no earlier one did; exactly one later attempt settles it; and
// each generated title follows its own request's accepted attempt, with that
// attempt's text, and is that request's only title.
func xmisc3Problems(t *testing.T, evs []protocol.Event) []string {
	t.Helper()
	var out []string
	bad := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	reqs := map[int64]xmisc3Request{}
	newest := int64(-1)
	for _, r := range xmisc3Requests(t, evs) {
		reqs[r.seq] = r
		if len(r.Covers) == 0 || slices.Max(r.Covers) <= newest {
			bad("title request %d covers no new prompt: %v", r.seq, r.Covers)
			continue
		}
		newest = slices.Max(r.Covers)
		end := int64(-1)
		for _, ev := range ofType(evs, "turn/end") {
			if ev.Seq > newest {
				end = ev.Seq
				break
			}
		}
		if end < 0 || end > r.seq {
			bad("title request %d precedes the turn/end (%d) of its prompt %d", r.seq, end, newest)
		}
		if len(r.attempts) != 1 || r.attempts[0].seq <= r.seq {
			bad("title request %d has attempts %+v, want one after it", r.seq, r.attempts)
		}
	}
	for _, ev := range ofType(evs, "session/title-attempt") {
		var a xmisc3Attempt
		decode(t, ev, &a)
		if _, ok := reqs[a.RequestSeq]; !ok {
			bad("title attempt %d settles %d, which is no title request", ev.Seq, a.RequestSeq)
		}
	}
	cited := map[int64]bool{}
	for _, ti := range xmisc3Titles(t, evs) {
		if ti.Source != "generated" {
			continue
		}
		if ti.RequestSeq == nil {
			bad("generated title %q at %d cites no request", ti.Title, ti.seq)
			continue
		}
		r := reqs[*ti.RequestSeq]
		if !r.accepted() || r.attempts[0].seq >= ti.seq || r.attempts[0].Text != ti.Title || cited[r.seq] {
			bad("generated title %q at %d cites request %d, which did not give it: %+v", ti.Title, ti.seq, *ti.RequestSeq, r.attempts)
		}
		cited[*ti.RequestSeq] = true
	}
	return out
}

// xmisc3Log is two turns, each with its title request, accepted attempt and
// generated title: prompts at 0 and 5, turn ends at 1 and 6, requests at 2 and
// 7, attempts at 3 and 8, titles at 4 and 9.
func xmisc3Log(t *testing.T) []protocol.Event {
	t.Helper()
	return jobs2Log(t,
		"user/message", sourcedMessage("a", "user", "one"),
		"turn/end", map[string]any{},
		"session/title-request", map[string]any{"message_seqs": []int{0}},
		"session/title-attempt", map[string]any{"request_seq": 2, "outcome": "accepted", "text": "One"},
		"session/title", map[string]any{"title": "One", "source": "generated", "request_seq": 2},
		"user/message", sourcedMessage("b", "user", "two"),
		"turn/end", map[string]any{},
		"session/title-request", map[string]any{"message_seqs": []int{0, 5}},
		"session/title-attempt", map[string]any{"request_seq": 7, "outcome": "accepted", "text": "Two"},
		"session/title", map[string]any{"title": "Two", "source": "generated", "request_seq": 7},
	)
}

func TestXmisc3SettledIsThePromptsOwnRequest(t *testing.T) {
	evs := xmisc3Log(t)
	second := xmisc3Prompt(t, evs, 0, "two")
	if second != 5 || xmisc3Prompt(t, evs, 0, "one") != -1 {
		t.Fatalf("the second prompt is at %d, want 5", second)
	}
	for n, want := range map[int]bool{7: false, 8: false, 9: true, 10: true} {
		if r, ok := xmisc3Settled(t, evs[:n], second); ok != want || (ok && r.seq != 7) {
			t.Errorf("after %d events the second prompt is settled by %d: %v, want %v by 7", n, r.seq, ok, want)
		}
	}
}

func TestXmisc3ProblemsCorrelate(t *testing.T) {
	if got := xmisc3Problems(t, xmisc3Log(t)); len(got) != 0 {
		t.Fatalf("a good log has problems: %q", got)
	}
	for name, c := range map[string]struct {
		at   int
		data any
	}{
		"a request covering no new prompt":     {7, map[string]any{"message_seqs": []int{0}}},
		"an attempt settling the other one":    {8, map[string]any{"request_seq": 2, "outcome": "accepted", "text": "Two"}},
		"a title from a rejected attempt":      {8, map[string]any{"request_seq": 7, "outcome": "rejected", "text": "Two"}},
		"a title citing the other request":     {9, map[string]any{"title": "Two", "source": "generated", "request_seq": 2}},
		"a title citing nothing":               {9, map[string]any{"title": "Two", "source": "generated"}},
		"a title that is not its reply's text": {9, map[string]any{"title": "Three", "source": "generated", "request_seq": 7}},
	} {
		evs := xmisc3Log(t)
		evs[c.at].Data = jobs2Log(t, "x", c.data)[0].Data
		if len(xmisc3Problems(t, evs)) == 0 {
			t.Errorf("%s is not reported", name)
		}
	}
	evs := xmisc3Log(t)
	evs[6].Type = "step/end"
	if len(xmisc3Problems(t, evs)) == 0 {
		t.Error("a second request before its own turn's end is not reported")
	}
}
