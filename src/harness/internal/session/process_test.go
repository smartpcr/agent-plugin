package session_test

import (
	"context"
	"fmt"
	"os"
	"strings"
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

// roleEnv names the role a re-executed test binary plays in a process scenario.
const roleEnv = "DSH_SESSION_TEST_ROLE"

func TestMain(m *testing.M) {
	if role := os.Getenv(roleEnv); role != "" {
		if err := playRole(role); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", role, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// playRole runs one process of the TC-02 scenario on the session database of
// DSH_HOME:
//   - holder creates S and holds it; its second applied request is appended and
//     then the process stalls mid-apply, printing "mid-apply", until killed;
//   - submitter records changes 1..3 as requests r1..r3, each of which must be
//     queued, printing "queued rN";
//   - restart opens S, waits until no request is pending, closes and prints
//     "drained".
func playRole(role string) error {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, home.New(os.Getenv("DSH_HOME")).DB())
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(ctx) }()
	root := cordis.New()
	root.Loggers().ClearExporters()
	defer root.Dispose()
	switch role {
	case "holder":
		svc := session.NewService(root, &stallStore{Store: st, requestTable: st}, session.Config{RequestPoll: 10 * time.Millisecond})
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "S"}})
		if err != nil {
			return err
		}
		if _, err := h.Flush(ctx); err != nil {
			return err
		}
		fmt.Println("holding")
		for {
			time.Sleep(time.Hour)
		}
	case "submitter":
		svc := session.NewService(root, st, session.Config{})
		for n := 1; n <= 3; n++ {
			d, err := feedbackType.Draft(logNote{N: n})
			if err != nil {
				return err
			}
			id := fmt.Sprintf("r%d", n)
			out, err := svc.RecordLogOnly(ctx, "S", []event.Draft{d}, session.LogOnlyOptions{Request: id})
			if err != nil || out.Route != session.LogOnlyQueued || out.Request != id {
				return fmt.Errorf("change %d = %+v, %v; want queued as %s", n, out, err, id)
			}
			fmt.Println("queued", id)
		}
		return nil
	case "restart":
		svc := session.NewService(root, st, session.Config{RequestPoll: 10 * time.Millisecond})
		h, _, err := svc.Open(ctx, nil, "S", session.OpenOptions{})
		if err != nil {
			return err
		}
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			pending, err := st.Requests(ctx, "S", store.RequestPending)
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
		fmt.Println("drained")
		return nil
	}
	return fmt.Errorf("unknown role")
}

// stallStore hands out writers that stall the process inside its second
// request application: the batch is handed to the store, never flushed, and the
// process is killed with the outcome of that append unknown to it.
type stallStore struct {
	store.Store
	requestTable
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
	fmt.Println("mid-apply")
	for {
		time.Sleep(time.Hour)
	}
}

// Scenario: Log-only change applied exactly once across processes (TC-02).
// Two processes of this binary share one temp home: A holds S, B records
// three queueable changes, each queued under its request id. A applies the
// first and is killed in the middle of applying the second; a restarted A
// reopens S once the dead holder's lease is found free and applies what is
// left. S's log holds each change once, in submission order, and the table
// three applied rows.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyChangesSurviveHolderKilledMidApply(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	role := func(r string) launcher.Program {
		return launcher.Program{Argv: []string{exe}, Env: []string{roleEnv + "=" + r}}
	}
	shared := launcher.SharedHome(t)
	a := shared.Spawn(t, role("holder"))
	waitFor(t, a, "holding")
	b := shared.Spawn(t, role("submitter"))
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

	st := openSQLite(t, shared.Home.DB())
	if r := must(st.Request(bg, "r3")); r.State != store.RequestPending {
		t.Fatalf("r3 = %+v after the kill, want pending", r)
	}
	re := shared.Spawn(t, role("restart"))
	if !re.Await(60*time.Second) || re.Process.ExitCode() != 0 || !strings.Contains(re.Stdout.String(), "drained") {
		t.Fatalf("restart: stdout %q, stderr %q", re.Stdout.String(), re.Stderr.String())
	}

	recs := rows(t, st, "S")
	if got := feedbacks(t, recs); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("the log holds changes %v, want [1 2 3] once each", got)
	}
	reqs := must(st.Requests(bg, "S", ""))
	if len(reqs) != 3 {
		t.Fatalf("the table holds %d rows, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.ID != fmt.Sprintf("r%d", i+1) || r.State != store.RequestApplied || recs[r.Seq].Type != feedbackType.Name() || must(feedbackType.Decode(recs[r.Seq])).N != i+1 {
			t.Fatalf("row %d is %+v", i, r)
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
