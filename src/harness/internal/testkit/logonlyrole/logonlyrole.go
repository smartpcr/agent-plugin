// Package logonlyrole runs the processes of the TC-02 scenario "Log-only change
// applied exactly once across processes" (DH-D-SESSION-9, DH-D-STORE-11): a
// holder that is killed in the middle of applying a queued change, a submitter
// that queues three changes while the holder is alive, and a restart that
// applies what is left. A process plays a role when started with Mode and the
// role's name; a testhook build of dsh dispatches them as a hidden mode, and a
// package test can re-execute its own binary the same way. Run drives the
// whole scenario on one shared home.
package logonlyrole

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Mode is the first argument that makes a process play a role.
const Mode = "__logonly-role"

// SessionID is the session the scenario holds.
const SessionID = "S"

// Note is the payload of a Feedback change.
type Note struct {
	N int `json:"n"`
}

// Feedback is the queueable log-only change the submitter records. It is a
// test-kit type that no release build carries, so it is declared on first use
// rather than at package load: the persisted-type inventory (store/allevents)
// lists the release program's durable types and must not grow with it.
var Feedback = sync.OnceValue(func() *event.Type[Note] {
	return event.MustDefine(registry(), event.Spec[Note]{Name: "ext/testkit-log-feedback", Version: 1, Detached: true, Queueable: true, NoSources: true})
})

// registry is the vocabulary the scenario's sessions use.
var registry = event.Default

// ServeIfAsked plays the role args name when args[0] is Mode, on the session
// database of DSH_HOME, and reports the exit status; ok is false otherwise.
func ServeIfAsked(args []string, stdout, stderr io.Writer) (code int, ok bool) {
	if len(args) == 0 || args[0] != Mode {
		return 0, false
	}
	if len(args) != 2 {
		fmt.Fprintf(stderr, "%s: want one role\n", Mode)
		return 2, true
	}
	if err := Play(context.Background(), args[1], os.Getenv("DSH_HOME"), stdout); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", args[1], err)
		return 1, true
	}
	return 0, true
}

// Play runs one role on the session database of the home at root:
//   - holder creates S and holds it; it appends its second request application
//     and then stalls mid-apply, printing "mid-apply", until killed;
//   - submitter records changes 1..3 as requests r1..r3, each of which must be
//     queued, printing "queued rN";
//   - restart opens S without forcing a takeover, waits until no request is
//     pending, closes S and prints "drained".
func Play(ctx context.Context, role, root string, out io.Writer) error {
	if root == "" {
		return fmt.Errorf("no DSH_HOME")
	}
	Feedback()
	st, err := sqlite.Open(ctx, home.New(root).DB())
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(ctx) }()
	base := cordis.New()
	base.Loggers().ClearExporters()
	defer base.Dispose()
	switch role {
	case "holder":
		svc := session.NewService(base, &stallStore{Store: st, requestTable: st, out: out}, session.Config{RequestPoll: 10 * time.Millisecond})
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: SessionID}})
		if err != nil {
			return err
		}
		if _, err := h.Flush(ctx); err != nil {
			return err
		}
		fmt.Fprintln(out, "holding")
		select {}
	case "submitter":
		svc := session.NewService(base, st, session.Config{})
		for n := 1; n <= 3; n++ {
			d, err := Feedback().Draft(Note{N: n})
			if err != nil {
				return err
			}
			id := fmt.Sprintf("r%d", n)
			got, err := svc.RecordLogOnly(ctx, SessionID, []event.Draft{d}, session.LogOnlyOptions{Request: id})
			if err != nil || got.Route != session.LogOnlyQueued || got.Request != id {
				return fmt.Errorf("change %d = %+v, %v; want queued as %s", n, got, err, id)
			}
			fmt.Fprintln(out, "queued", id)
		}
		return nil
	case "restart":
		svc := session.NewService(base, st, session.Config{RequestPoll: 10 * time.Millisecond})
		h, _, err := svc.Open(ctx, nil, SessionID, session.OpenOptions{})
		if err != nil {
			return err
		}
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			pending, err := st.Requests(ctx, SessionID, store.RequestPending)
			if err != nil {
				return err
			}
			if len(pending) == 0 {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%d requests still pending", len(pending))
			}
		}
		if err := h.Close(ctx); err != nil {
			return err
		}
		fmt.Fprintln(out, "drained")
		return nil
	}
	return fmt.Errorf("unknown role %q", role)
}

// requestTable embeds store.Requests under a name that does not hide its
// Requests method.
type requestTable interface{ store.Requests }

// stallStore hands out writers that stall the process inside its second
// request application: the batch is handed to the store, never flushed, and the
// process is killed with the outcome of that append unknown to it.
type stallStore struct {
	store.Store
	requestTable
	out     io.Writer
	applies atomic.Int32
}

func (s *stallStore) Create(ctx context.Context, hd store.Header, o store.CreateOptions) (store.Writer, error) {
	w, err := s.Store.Create(ctx, hd, o)
	if err != nil {
		return nil, err
	}
	return &stallWriter{Writer: w, s: s}, nil
}

func (s *stallStore) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	w, err := s.Store.OpenWrite(ctx, id, o)
	if err != nil {
		return nil, err
	}
	return &stallWriter{Writer: w, s: s}, nil
}

type stallWriter struct {
	store.Writer
	s *stallStore
}

func (w *stallWriter) Append(ctx context.Context, b store.Batch) error {
	if len(b.Applies) == 0 || w.s.applies.Add(1) < 2 {
		return w.Writer.Append(ctx, b)
	}
	_ = w.Writer.Append(ctx, b)
	fmt.Fprintln(w.s.out, "mid-apply")
	select {}
}

// Run drives TC-02 on one shared home with program, which builds the Program
// that plays a role: A holds S, B queues three changes, A is killed in the
// middle of applying the second, and a restarted A applies what is left. It
// fails t unless S's log holds each change once in submission order and the
// table three applied rows r1..r3.
func Run(t *testing.T, program func(role string) launcher.Program) {
	t.Helper()
	Feedback()
	shared := launcher.SharedHome(t)
	a := shared.Spawn(t, program("holder"))
	waitFor(t, a, "holding")
	b := shared.Spawn(t, program("submitter"))
	if !b.Await(60*time.Second) || b.Process.ExitCode() != 0 {
		t.Fatalf("submitter: stdout %q, stderr %q", b.Stdout.String(), b.Stderr.String())
	}
	if got := b.Stdout.String(); !strings.Contains(got, "queued r1\nqueued r2\nqueued r3") {
		t.Fatalf("submitter printed %q", got)
	}
	waitFor(t, a, "mid-apply")
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, err := sqlite.Open(ctx, shared.Home.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	if r, err := st.Request(ctx, "r3"); err != nil || r.State != store.RequestPending {
		t.Fatalf("r3 = %+v, %v after the kill, want pending", r, err)
	}
	re := shared.Spawn(t, program("restart"))
	if !re.Await(60*time.Second) || re.Process.ExitCode() != 0 || !strings.Contains(re.Stdout.String(), "drained") {
		t.Fatalf("restart: stdout %q, stderr %q", re.Stdout.String(), re.Stderr.String())
	}

	rd, err := st.OpenRead(ctx, SessionID)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := rd.Read(ctx, 0, 1000, store.ReadOptions{})
	_ = rd.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, r := range recs {
		if r.Type == Feedback().Name() {
			n, err := Feedback().Decode(r)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, n.N)
		}
	}
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("the log holds changes %v, want [1 2 3] once each", got)
	}
	reqs, err := st.Requests(ctx, SessionID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 3 {
		t.Fatalf("the table holds %d rows, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.ID != fmt.Sprintf("r%d", i+1) || r.State != store.RequestApplied || int(r.Seq) >= len(recs) || recs[r.Seq].Type != Feedback().Name() {
			t.Fatalf("row %d is %+v", i, r)
		}
		if n, err := Feedback().Decode(recs[r.Seq]); err != nil || n.N != i+1 {
			t.Fatalf("row %d applied %+v, %v", i, n, err)
		}
	}
}

// waitFor waits until h has printed line.
func waitFor(t *testing.T, h *launcher.Host, line string) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(h.Stdout.String(), line+"\n"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) || h.Await(0) {
			t.Fatalf("no %q: stdout %q, stderr %q", line, h.Stdout.String(), h.Stderr.String())
		}
	}
}
