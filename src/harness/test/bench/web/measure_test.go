package web

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

const benchSession = session.ID("bench-240")

// seeded is the synthetic session written, turn by turn, into a session log on
// a sqlite store in a temp home: the server half of what a browser opens.
func seeded(t *testing.T) *query.Service {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	if err := bench.Seed(ctx, testkit.Tree(t), st, string(benchSession), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return query.New(st)
}

// fresh is a transcript service with nothing folded yet: every open folds the
// whole log, as the first open after a start does.
func fresh(q *query.Service) *transcript.Service {
	s := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	// The assembled host's ui.toolcard registers these: a tool entry is
	// measured as the card it is drawn as.
	for _, d := range []transcript.NodeDef{toolcard.Def(), toolcard.TodoDef()} {
		if _, err := s.Define(d); err != nil {
			panic(err)
		}
	}
	return s
}

// measure runs step Samples times, each on a fresh service, and judges the
// samples against the compiled budget named name; a run that errs or a
// median above the limit fails t. Under -race (the test gate's run, kept to
// catch races in the measured code) the steps and every content check still
// run, but the median is only logged: the race detector slows the code several
// times, so the ceiling is enforced by the uninstrumented budget gate alone.
func measure(t *testing.T, q *query.Service, name string, step func(*transcript.Service) error) bench.Report {
	t.Helper()
	b, ok := bench.Find(name)
	if !ok {
		t.Fatalf("no compiled budget %q", name)
	}
	samples := make([]time.Duration, 0, bench.Samples)
	for range bench.Samples {
		s := fresh(q)
		start := time.Now()
		if err := step(s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		samples = append(samples, time.Since(start))
	}
	r, err := bench.Judge(b, samples)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(r.String())
	if !r.Pass && !raceEnabled {
		t.Fatalf("over budget: %s", r)
	}
	return r
}

var earlier = regexp.MustCompile(`events\?before=(\d+)`)

// TestBudgetOpenSessionPage measures the server half of open-session: the
// transcript page of the 240-turn session, folded from its log, judged on
// the median of three fresh opens against the compiled ceiling. A slowdown
// of the fold or the page past the ceiling fails here before any browser
// run (DH-D-WEBAPP-7; the browser measurement is DH-E-WEBAPP-6).
func TestBudgetOpenSessionPage(t *testing.T) {
	q := seeded(t)
	var main string
	measure(t, q, "open-session", func(s *transcript.Service) error {
		p, err := s.Page(context.Background(), ui.Req{Lang: "en"}, benchSession)
		main = p.Main.String()
		return err
	})
	if !earlier.MatchString(main) || !strings.Contains(main, `data-call="`+bench.Call(bench.Turns)+`"`) {
		t.Fatalf("the page of the 240-turn session lacks its newest tool card or its load-earlier control:\n%.400s", main)
	}
}

// TestBudgetLoadEarlierPage measures the server half of load-earlier-page: the
// window before the opening page, as the page's own "load earlier" link asks
// for it, folded fresh and judged against the compiled ceiling.
func TestBudgetLoadEarlierPage(t *testing.T) {
	q := seeded(t)
	p, err := fresh(q).Page(context.Background(), ui.Req{Lang: "en"}, benchSession)
	if err != nil {
		t.Fatal(err)
	}
	m := earlier.FindStringSubmatch(p.Main.String())
	if m == nil {
		t.Fatal("the opening page has no load-earlier control")
	}
	before, _ := strconv.ParseInt(m[1], 10, 64)
	var got string
	measure(t, q, "load-earlier-page", func(s *transcript.Service) error {
		h, err := s.History(context.Background(), ui.Req{Lang: "en"}, benchSession,
			transcript.Window{Mode: transcript.Before, Seq: event.Seq(before), Limit: query.DefaultWindow})
		got = h.String()
		return err
	})
	if !strings.Contains(got, `data-call="`) || strings.Contains(got, `data-call="`+bench.Call(bench.Turns)+`"`) {
		t.Fatalf("the earlier window draws no tool card or repeats the opening page:\n%.400s", got)
	}
}

var nodeSeq = regexp.MustCompile(`data-seq="(\d+)"`)

// TestBudgetSlowestEarlierPage walks every earlier window of the 240-turn
// session back to its first turn, as repeated "load earlier" clicks ask for
// them, finds the slowest to draw, and judges that window on the median of
// three fresh draws against the load-earlier-page ceiling: the budget holds for
// every page, not only the one before the opening page.
func TestBudgetSlowestEarlierPage(t *testing.T) {
	q := seeded(t)
	ctx, en := context.Background(), ui.Req{Lang: "en"}
	p, err := fresh(q).Page(ctx, en, benchSession)
	if err != nil {
		t.Fatal(err)
	}
	m := earlier.FindStringSubmatch(p.Main.String())
	if m == nil {
		t.Fatal("the opening page has no load-earlier control")
	}
	window := func(before int64) transcript.Window {
		return transcript.Window{Mode: transcript.Before, Seq: event.Seq(before), Limit: query.DefaultWindow}
	}
	before, _ := strconv.ParseInt(m[1], 10, 64)
	var slowest int64
	var worst time.Duration
	pages := 0
	for {
		s := fresh(q)
		start := time.Now()
		h, err := s.History(ctx, en, benchSession, window(before))
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > worst {
			worst, slowest = d, before
		}
		pages++
		got := h.String()
		next := before
		for _, sm := range nodeSeq.FindAllStringSubmatch(got, -1) {
			if n, _ := strconv.ParseInt(sm[1], 10, 64); n < next {
				next = n
			}
		}
		if !strings.Contains(got, `data-more="true"`) {
			break
		}
		if next >= before || pages > bench.Turns {
			t.Fatalf("load earlier before=%d does not move back (next %d)", before, next)
		}
		before = next
	}
	if pages < 2 {
		t.Fatalf("the 240-turn session has %d earlier page(s); want the walk to cross several", pages)
	}
	t.Logf("walked %d earlier pages; slowest before=%d took %s", pages, slowest, worst)
	measure(t, q, "load-earlier-page", func(s *transcript.Service) error {
		_, err := s.History(ctx, en, benchSession, window(slowest))
		return err
	})
}

// ResumeDeltas is the unfinished message a reconnect rebuilds in the resume
// budget: upstream's active-stream-reconnect gate (DH-ADR-WEBAPP-7).
const ResumeDeltas = 100_000

// TestBudgetResumeBaseline measures resume-baseline: the host rendering the
// live baseline a reconnecting tab is sent while a message of ResumeDeltas
// deltas is still streaming, each time for a tab the service has never drawn,
// judged on the median of three against the compiled ceiling. The baseline
// must hold the whole message so far, its last delta included.
func TestBudgetResumeBaseline(t *testing.T) {
	frames := make([]agent.StreamFrame, ResumeDeltas)
	for i := range frames {
		frames[i] = agent.StreamFrame{Session: benchSession, Turn: bench.Turns + 1, Kind: agent.FrameChunk, Seq: i, Text: fmt.Sprintf("d%d ", i)}
	}
	tail := stream.LiveTail{Session: benchSession, Turn: bench.Turns + 1, Frames: frames, Baseline: true}
	var got string
	tab := 0
	measure(t, seeded(t), "resume-baseline", func(s *transcript.Service) error {
		tab++
		got = s.Live(ui.Req{Lang: "en", Tab: "resume-" + strconv.Itoa(tab)}, benchSession, tail).String()
		return nil
	})
	if last := fmt.Sprintf("d%d ", ResumeDeltas-1); !strings.Contains(got, strings.TrimSpace(last)) || !strings.Contains(got, "d0 ") {
		t.Fatalf("the baseline lacks the first or the last delta (%d bytes):\n%.300s", len(got), got)
	}
	c, ok := bench.FindCap("resume-baseline-bytes")
	if !ok || c.Over(int64(len(got))) {
		t.Fatalf("the baseline of %d deltas is %d bytes, over the %d-byte cap", ResumeDeltas, len(got), c.Max)
	}
	t.Logf("the baseline of %d deltas is %d bytes (cap %d)", ResumeDeltas, len(got), c.Max)
}
