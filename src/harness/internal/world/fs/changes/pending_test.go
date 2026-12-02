package changes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// flaky is a session whose first fail appends fail; it keeps the payloads of
// the ones that succeed.
type flaky struct {
	session.Session
	fail int
	got  []Payload
}

func (f *flaky) ID() session.ID { return "s-flaky" }

func (f *flaky) Get(id session.ID) (session.Session, bool) { return f, id == f.ID() }

func (f *flaky) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	if f.fail > 0 {
		f.fail--
		return event.Receipt{}, errors.New("disk full")
	}
	rec, err := d.Stamp(1, 0)
	if err != nil {
		return event.Receipt{}, err
	}
	p, err := ChangesType.Decode(rec)
	if err != nil {
		return event.Receipt{}, err
	}
	f.got = append(f.got, p)
	return event.Receipt{}, nil
}

// A lagging turn that the next turn's begin ends and whose append fails is
// reported, not dropped: its summary is kept and appended, before the next
// turn's own, by the session's next finish.
func TestLaggingEndAppendFailureIsReportedAndKept(t *testing.T) {
	ctx := context.Background()
	s := &flaky{fail: 1}
	var warned []string
	r := &Recorder{GitErr: errors.New("no git"), warn: func(f string, a ...any) { warned = append(warned, fmt.Sprintf(f, a...)) }}

	r.begin(ctx, s.ID(), 1, "w", nil, s)
	r.begin(ctx, s.ID(), 2, "w", nil, s)
	if len(warned) != 1 || !strings.Contains(warned[0], "turn 1") || !strings.Contains(warned[0], "disk full") {
		t.Fatalf("warnings %q, want turn 1's failed append reported", warned)
	}
	if len(s.got) != 0 {
		t.Fatalf("appended %+v while the session failed", s.got)
	}
	if err := r.End(ctx, s, 2); err != nil {
		t.Fatal(err)
	}
	if len(s.got) != 2 || s.got[0].Turn != 1 || s.got[1].Turn != 2 || s.got[0].Coverage != CoverageNone {
		t.Fatalf("appended %+v, want turn 1 then turn 2", s.got)
	}
}
