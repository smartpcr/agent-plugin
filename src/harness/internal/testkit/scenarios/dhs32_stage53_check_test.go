//go:build scenario

package scenarios

import (
	"encoding/json"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The DH-E-SUBAGENT-6 board oracle accepts a release with a cause followed by a
// claim by another member and the blocked task claimed after the first
// completes, and refuses a second owner, an early claim of the blocked task and
// a release that is never claimed again.
func TestBoardFaults(t *testing.T) {
	good := []teamTask{
		{ID: "1", Revision: 1, Status: "pending"},
		{ID: "2", Revision: 1, Status: "pending"},
		{ID: "1", Revision: 2, Status: "in_progress", Owner: "m1"},
		{ID: "1", Revision: 3, Status: "pending", Cause: "owner-aborted"},
		{ID: "1", Revision: 4, Status: "in_progress", Owner: "m3"},
		{ID: "1", Revision: 5, Status: "completed", Owner: "m3"},
		{ID: "2", Revision: 2, Status: "in_progress", Owner: "m2"},
	}
	if bad := boardFaults(good, "1", "2"); len(bad) > 0 {
		t.Errorf("a good board was refused: %v", bad)
	}
	for name, tasks := range map[string][]teamTask{
		"two owners":   {good[0], good[1], good[2], {ID: "1", Revision: 3, Status: "in_progress", Owner: "m2"}, good[5]},
		"early claim":  {good[0], good[1], good[2], good[6], good[3], good[4], good[5]},
		"no reclaim":   {good[0], good[1], good[2], good[3], {ID: "1", Revision: 4, Status: "completed"}},
		"no release":   {good[0], good[1], good[2], {ID: "1", Revision: 3, Status: "completed", Owner: "m1"}, good[6]},
		"no completed": good[:5],
	} {
		if bad := boardFaults(tasks, "1", "2"); len(bad) == 0 {
			t.Errorf("%s: the board oracle accepted %+v", name, tasks)
		}
	}
}

// DH-E-JOBS-3's rows must each deliver a distinct occurrence and reach ran.
func TestDeliveryFaults(t *testing.T) {
	if bad := deliveryFaults([]string{"s1 t1 sch:1 ran", "s1 t2 sch:2 ran"}); len(bad) > 0 {
		t.Errorf("good rows refused: %v", bad)
	}
	for _, rows := range [][]string{
		{"s1 t1 sch:1 ran", "s1 t1 sch:2 ran"},
		{"s1 t1 sch:1 enqueued"},
		{"s1 t1 ran"},
	} {
		if bad := deliveryFaults(rows); len(bad) == 0 {
			t.Errorf("rows %q accepted", rows)
		}
	}
}

// The reminder fields DH-E-JOBS-3 reads come from their own lines.
func TestReminderField(t *testing.T) {
	text := "[SCHEDULE REMINDER] notes\nschedule_id: s1\noccurrence_at: 2026-01-01T00:05:00Z\nlate_by: 4m0s\nmissed: 4\n"
	if got := reminderField(text, "missed"); got != "4" {
		t.Errorf("missed = %q", got)
	}
	if got := reminderField(text, "late_by"); got != "4m0s" {
		t.Errorf("late_by = %q", got)
	}
	if got := reminderField(text, "absent"); got != "" {
		t.Errorf("absent = %q", got)
	}
}

// Rounds count as numbered only from 1 without a gap.
func TestNumbered(t *testing.T) {
	for rounds, want := range map[string]bool{"1,2,3": true, "": false, "2,3": false, "1,3": false} {
		var rs []int
		for _, c := range rounds {
			if c != ',' {
				rs = append(rs, int(c-'0'))
			}
		}
		if got := numbered(rs); got != want {
			t.Errorf("numbered(%v) = %v, want %v", rs, got, want)
		}
	}
}

// DH-E-SUBAGENT-2 run B settles each run the kill left open once, interrupted,
// with one notice naming it, and nothing else.
func TestRecoveryFaults(t *testing.T) {
	started := []subStarted{{Run: "r1"}, {Run: "r2"}, {Run: "r3"}}
	since := []subSettled{{Run: "r1", Stop: "interrupted"}, {Run: "r2", Stop: "interrupted"}, {Run: "r3", Stop: "interrupted"}}
	notice := func(run string) string { return `Subagent "c" (run ` + run + `, session s) settled: interrupted.` }
	notices := []string{notice("r1"), notice("r2"), notice("r3")}
	if bad := recoveryFaults(started, nil, since, notices); len(bad) > 0 {
		t.Errorf("a good recovery was refused: %v", bad)
	}
	for name, c := range map[string]struct {
		before, since []subSettled
		notices       []string
	}{
		"settled before resume": {before: since[:1], since: since[1:], notices: notices},
		"missing settlement":    {since: since[:2], notices: notices},
		"twice settled":         {since: append(since[:3:3], since[0]), notices: notices},
		"not interrupted":       {since: []subSettled{since[0], since[1], {Run: "r3", Stop: "completed"}}, notices: notices},
		"foreign settlement":    {since: append(since[:3:3], subSettled{Run: "r9", Stop: "interrupted"}), notices: notices},
		"missing notice":        {since: since, notices: notices[:2]},
		"notice of a prefix":    {since: since, notices: []string{notice("r1"), notice("r2"), notice("r33")}},
	} {
		if bad := recoveryFaults(started, c.before, c.since, c.notices); len(bad) == 0 {
			t.Errorf("%s: the recovery oracle accepted it", name)
		}
	}
}

// DH-E-JOBS-4 run C stops the host only inside a round of an active goal. The
// cases follow the product's order: turn/start (the claim), then the admission
// system/message, user/messages (prompt-context among them), request/header.
func TestRoundOpen(t *testing.T) {
	ev := func(typ, data string) protocol.Event { return protocol.Event{Type: typ, Data: json.RawMessage(data)} }
	active := ev("goal/change", `{"id":"g","phase":"active"}`)
	round := ev("user/message", `{"message":{"id":"m","role":"user","source":{"kind":"goal","producers":["goal:g:1:1"]}}}`)
	prompt := ev("user/message", `{"message":{"id":"p","role":"user"}}`)
	ctxMsg := ev("user/message", `{"message":{"id":"c","role":"user","source":{"kind":"prompt-context"}}}`)
	sys, header := ev("system/message", `{}`), ev("request/header", `{}`)
	start, end := ev("turn/start", `{"turn":2}`), ev("turn/end", `{"turn":2}`)
	start3, end3 := ev("turn/start", `{"turn":3}`), ev("turn/end", `{"turn":3}`)
	for name, c := range map[string]struct {
		evs  []protocol.Event
		want bool
	}{
		"running round":              {[]protocol.Event{active, start, sys, round, header}, true},
		"context before goal":        {[]protocol.Event{active, start, sys, ctxMsg, round, header}, true},
		"context after goal":         {[]protocol.Event{active, start, sys, round, ctxMsg, header}, true},
		"claimed, not yet admitted":  {[]protocol.Event{active, start}, false},
		"round ended":                {[]protocol.Event{active, start, sys, round, header, end}, false},
		"user turn":                  {[]protocol.Event{active, start, sys, ctxMsg, prompt, header}, false},
		"goal complete":              {[]protocol.Event{active, start, sys, round, header, ev("goal/change", `{"id":"g","phase":"complete"}`)}, false},
		"no goal":                    {[]protocol.Event{start, sys, round, header}, false},
		"user turn after round":      {[]protocol.Event{active, start, sys, round, header, end, start3, sys, prompt, header}, false},
		"round after user turn":      {[]protocol.Event{active, start, sys, prompt, header, end, start3, sys, round, header}, true},
		"goal message outside turns": {[]protocol.Event{active, start, sys, prompt, header, end, round, start3, sys, prompt, header, end3}, false},
	} {
		if got := roundOpen(t, c.evs); got != c.want {
			t.Errorf("%s: roundOpen = %v, want %v", name, got, c.want)
		}
	}
}
