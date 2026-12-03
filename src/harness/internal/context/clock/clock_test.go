package clock_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

var t0 = time.Date(2026, 3, 8, 6, 59, 30, 250e6, time.UTC)

// user is a claimed user message whose carrier supplied zone ("" for none).
func user(zone string) vocab.Message {
	return must(agent.InboxMessage{ID: "u-" + zone, Source: agent.SourceUser, By: "owner", Client: agent.ClientRecord{TimeZone: zone}, Text: "hi"}.Message())
}

func reading(t *testing.T, m vocab.Message) clock.Reading {
	t.Helper()
	r, ok := clock.Latest([]vocab.Message{m})
	if !ok {
		t.Fatalf("message %s carries no clock reading", m.ID())
	}
	return r
}

func text(m vocab.Message) string { return m.Blocks()[0].Text.Text }

// DH-T-CONTEXT-7: under virtual time the reading follows the interval, states
// the elapsed time and takes its zone from the carrier, then the setting; mixed
// and missing zones tell the model to ask, and the host zone is never used.
//
//dsh:test DH-T-CONTEXT-7
func TestReadingUnderVirtualTime(t *testing.T) {
	c := clock.Default()

	first, ok, err := clock.Observe(c, t0, []vocab.Message{user("America/New_York")}, nil)
	if err != nil || !ok {
		t.Fatalf("first step: ok=%v err=%v, want a reading", ok, err)
	}
	r := reading(t, first)
	if r.At != "2026-03-08T06:59:30Z" || r.Policy != clock.PolicyClient || r.Zone != "America/New_York" || r.ElapsedMs != 0 {
		t.Fatalf("first reading %+v", r)
	}
	if !strings.Contains(text(first), "01:59:30 EST") {
		t.Fatalf("first text %q does not read the carrier's zone", text(first))
	}
	if src, _ := first.Source(); src.Kind != request.KindClock || src.Producers[0] != clock.Producer {
		t.Fatalf("source %+v", src)
	}
	visible := []vocab.Message{user("America/New_York"), first}

	// Within the interval, with no new carrier message (a later step) and with
	// the same zone, nothing is added.
	for _, claimed := range [][]vocab.Message{nil, {user("America/New_York")}} {
		if _, ok, _ := clock.Observe(c, t0.Add(9*time.Minute), claimed, visible); ok {
			t.Fatalf("a reading within the interval was added (claimed %d)", len(claimed))
		}
	}
	// After the interval: a new reading with the elapsed time; across the DST
	// change the same zone reads EDT.
	next, ok, _ := clock.Observe(c, t0.Add(10*time.Minute), nil, visible)
	if r := reading(t, next); !ok || r.ElapsedMs != 600_000 || r.Zone != "America/New_York" {
		t.Fatalf("after the interval: ok=%v reading %+v", ok, r)
	}
	if !strings.Contains(text(next), "EDT") || !strings.Contains(text(next), "10m0s have passed") {
		t.Fatalf("after the interval: text %q", text(next))
	}
	// A changed zone adds a reading at once.
	if moved, ok, _ := clock.Observe(c, t0.Add(time.Minute), []vocab.Message{user("Asia/Tokyo")}, visible); !ok || reading(t, moved).Zone != "Asia/Tokyo" {
		t.Fatalf("a changed zone added nothing")
	}
	// Interval zero reads at every step.
	every := c
	every.RefreshInterval = 0
	if _, ok, _ := clock.Observe(every, t0.Add(time.Second), nil, visible); !ok {
		t.Fatal("interval 0 skipped a step")
	}
}

//dsh:test DH-T-CONTEXT-7
func TestZonePolicies(t *testing.T) {
	set := clock.Default()
	set.TimeZone = "Europe/Berlin"
	for _, tc := range []struct {
		name    string
		c       clock.Config
		claimed []vocab.Message
		want    clock.Reading
		says    string
	}{
		{"unique", clock.Default(), []vocab.Message{user("Asia/Tokyo"), user("")}, clock.Reading{Zone: "Asia/Tokyo", Policy: clock.PolicyClient}, "(Asia/Tokyo)"},
		{"mixed", set, []vocab.Message{user("Asia/Tokyo"), user("Europe/Paris")}, clock.Reading{Zones: []string{"Asia/Tokyo", "Europe/Paris"}, Policy: clock.PolicyMixed}, "ask the user which one"},
		{"user setting", set, []vocab.Message{user("")}, clock.Reading{Zone: "Europe/Berlin", Policy: clock.PolicySetting}, "(Europe/Berlin)"},
		{"missing", clock.Default(), []vocab.Message{user("")}, clock.Reading{Policy: clock.PolicyUnavailable}, "time zone is unknown"},
		{"invalid carrier zone", clock.Default(), []vocab.Message{user("Local")}, clock.Reading{Policy: clock.PolicyUnavailable}, "time zone is unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ok, err := clock.Observe(tc.c, t0, tc.claimed, nil)
			if err != nil || !ok {
				t.Fatalf("ok=%v err=%v", ok, err)
			}
			got := reading(t, m)
			got.At = ""
			if g, w := must(json.Marshal(got)), must(json.Marshal(tc.want)); string(g) != string(w) {
				t.Fatalf("reading %s, want %s", g, w)
			}
			if !strings.Contains(text(m), tc.says) {
				t.Fatalf("text %q does not say %q", text(m), tc.says)
			}
		})
	}
	bound := clock.Default()
	bound.MaxZonesPerTurn = 2
	m, _, _ := clock.Observe(bound, t0, []vocab.Message{user("Asia/Tokyo"), user("Europe/Paris"), user("America/Chicago")}, nil)
	if got := reading(t, m).Zones; len(got) != 2 {
		t.Fatalf("zones %q, want the first 2", got)
	}
}

// DH-T-CONTEXT-7: the contributor's state is the latest reading on the surface,
// not a fold of every reading, and a bad configuration fails validation.
//
//dsh:test DH-T-CONTEXT-7
func TestStateIsTheLatestReading(t *testing.T) {
	c := clock.Default()
	var visible []vocab.Message
	now := t0
	for i := range 50 {
		m, ok, _ := clock.Observe(c, now, []vocab.Message{user([]string{"Asia/Tokyo", "Europe/Paris"}[i%2])}, visible)
		if !ok {
			t.Fatalf("step %d: a changed zone added nothing", i)
		}
		visible = append(visible, m)
		now = now.Add(time.Minute)
	}
	if r, _ := clock.Latest(visible); r.Zone != "Europe/Paris" || r.ElapsedMs != 60_000 {
		t.Fatalf("latest %+v", r)
	}
	out, err := clock.Contributor{Config: c, Now: func() time.Time { return t0 }}.Contribute(context.Background(), request.Input{Claimed: []vocab.Message{user("UTC")}})
	if err != nil || len(out.Messages) != 1 {
		t.Fatalf("Contribute on an empty surface: %d messages, %v", len(out.Messages), err)
	}
	for _, bad := range []clock.Config{{RefreshInterval: -1, MaxZonesPerTurn: 1}, {MaxZonesPerTurn: 0}, {MaxZonesPerTurn: 1, TimeZone: "Mars/Olympus"}} {
		if bad.Validate() == nil {
			t.Fatalf("config %+v validated", bad)
		}
	}
	if err := clock.Default().Validate(); err != nil {
		t.Fatal(err)
	}
}
