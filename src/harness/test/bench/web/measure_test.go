package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

const benchSession = session.ID("bench-240")

// seeded is the synthetic session written, turn by turn, into a session log on
// a sqlite store in a temp home: the server half of what a browser opens.
func seeded(t *testing.T) *query.Service {
	t.Helper()
	ctx := context.Background()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	h, err := session.NewService(r, st, session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(benchSession), Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	put := func(d event.Draft, err error) {
		t.Helper()
		if err == nil {
			_, err = h.Append(ctx, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(Session()))
	sc.Buffer(nil, 1<<20)
	turn := 0
	for sc.Scan() {
		var tn Turn
		if err := json.Unmarshal(sc.Bytes(), &tn); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("m%03d", tn.N)
		if tn.Role == "user" {
			turn++
			put(event.TurnStartType.Draft(event.TurnStart{Turn: turn}))
			m, err := vocab.RestoreMessage(id, vocab.RoleUser, nil, vocab.TextBlock(tn.Text))
			if err != nil {
				t.Fatal(err)
			}
			put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
			continue
		}
		// A tool result is drawn as the answer that quotes it: the page
		// measures the same bytes either way.
		m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.TextBlock(tn.Text))
		if err != nil {
			t.Fatal(err)
		}
		put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
		put(event.TurnEndType.Draft(event.TurnEnd{Turn: turn, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return query.New(st)
}

// fresh is a transcript service with nothing folded yet: every open folds the
// whole log, as the first open after a start does.
func fresh(q *query.Service) *transcript.Service {
	return transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
}

// measure runs step Samples times, each on a fresh service, and judges the
// samples against the compiled budget named name; a run that errs or a
// median above the limit fails t.
func measure(t *testing.T, q *query.Service, name string, step func(*transcript.Service) error) Report {
	t.Helper()
	b, ok := Find(name)
	if !ok {
		t.Fatalf("no compiled budget %q", name)
	}
	samples := make([]time.Duration, 0, Samples)
	for range Samples {
		s := fresh(q)
		start := time.Now()
		if err := step(s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		samples = append(samples, time.Since(start))
	}
	r, err := Judge(b, samples)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(r.String())
	if !r.Pass {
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
	if !earlier.MatchString(main) || !bytes.Contains([]byte(main), []byte("read_file src/pkg40/")) {
		t.Fatalf("the page of the 240-turn session lacks its newest node or its load-earlier control:\n%.400s", main)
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
	if got == "" || bytes.Contains([]byte(got), []byte("read_file src/pkg40/")) {
		t.Fatalf("the earlier window is empty or repeats the opening page:\n%.400s", got)
	}
}
