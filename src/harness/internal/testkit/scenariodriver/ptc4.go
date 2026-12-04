//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// DH-E-PTC-4 (TestWorkflowHostKilledDuringRun): the serve of `--script ptc4`
// runs one workflow call (the ptc3 script: two members that each wait in a
// long shell sleep), ptc4-call returns once both members are in flight, the
// host is killed (kill), and a second `serve --script ptc4` on the same home
// answers only the resume's question: the run's ending is the host's to
// record.
const (
	// Ptc4Script is serve --script's value for DH-E-PTC-4.
	Ptc4Script = "ptc4"
	// Ptc4CallID is the workflow call's id, which ptc4-call prints as workflow=.
	Ptc4CallID = "p4-workflow"
	// ptc4Budget is the engine's default budget, 10 minutes in nanoseconds:
	// the run must still be going when the host is killed.
	ptc4Budget = "600000000000"
	// membersSettle is how long membersInFlight waits after the second member
	// starts, so that both are inside their sleep when it returns.
	membersSettle = 2 * time.Second
	// ptc4Resumed is the second serve's one reply, to the resume's question.
	ptc4Resumed = "The workflow run was interrupted when the host stopped; its outcome is unknown."
)

// ptc4Marker exists once a ptc4-call returned: a later serve of the home then
// serves the resume, not the run.
func ptc4Marker(root, proc string) string {
	return filepath.Join(StateDir(root), proc+".ptc4.ran")
}

// ptc4Replies are the serve's replies: the workflow call and each member's
// sleep, or, once a run was started on this home, the resume's one reply.
func ptc4Replies(root, proc, exe, dsh string) (replies [][]any, members [][][]any, err error) {
	switch _, err := os.Stat(ptc4Marker(root, proc)); {
	case err == nil:
		return [][]any{textReply(ptc4Resumed)}, nil, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, err
	}
	wf, member := workflowReplies(Ptc4CallID, "ptc4", exe, tools3PidsFile(root, proc), dsh)
	return [][]any{wf}, [][][]any{member, member}, nil
}

// ptc4Call creates a session, starts the workflow turn and returns once both
// members are in flight (membersInFlight); the turn goes on until the host is
// killed. It prints session= and workflow=.
func (s *server) ptc4Call(ctx context.Context, c Call) ([]string, error) {
	if s.script != Ptc4Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Ptc4Script)
	}
	pids, err := filepath.Abs(c.Pids)
	if err != nil {
		return nil, err
	}
	if err := writeFile(tools3PidsFile(s.state.Home, s.state.Proc), []byte(pids)); err != nil {
		return nil, err
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	lines := []string{"session=" + ses.ID, "workflow=" + Ptc4CallID}
	if _, err := ses.Prompt(ctx, sdk.Input{Text: "Run the workflow."}); err != nil {
		return lines, err
	}
	if err := membersInFlight(ctx, ses); err != nil {
		return lines, err
	}
	return lines, writeFile(ptc4Marker(s.state.Home, s.state.Proc), []byte(ses.ID))
}

// membersInFlight is a fixtureTurn ready: it returns once ses's log holds both
// members' workflow/member-start, plus membersSettle so that both are inside
// their sleep; a run that ends first is refused.
func membersInFlight(ctx context.Context, ses *sdk.Session) error {
	if err := membersStarted(ctx, ses, 2); err != nil {
		return err
	}
	return sleepFor(membersSettle)(ctx, ses)
}

// membersStarted returns once ses's log holds n workflow/member-start records;
// a run that ends first is refused.
func membersStarted(ctx context.Context, ses *sdk.Session, n int) error {
	for started := 0; started < n; {
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("%d of %d members started: %w", started, n, ctx.Err())
		}
		evs, err := ses.History(ctx, -1, 0)
		if err != nil {
			return err
		}
		started = 0
		for _, e := range evs {
			if e.Type == "workflow/run-end" {
				return Refusef("driver/failed", "the run ended before %d members were in flight: %s", n, e.Data)
			}
			if e.Type == "workflow/member-start" {
				started++
			}
		}
	}
	return nil
}

// storeLog is session id's log read from the home's database, in the log
// verb's lines; it needs no host.
func storeLog(ctx context.Context, root, id string) ([]string, error) {
	s, err := openStore(ctx, root)
	if err != nil {
		return nil, err
	}
	defer s.Close(context.WithoutCancel(ctx))
	r, err := s.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	defer r.Close(ctx)
	recs, err := r.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(recs))
	for _, rec := range recs {
		raw, err := json.Marshal(logLine{Seq: int64(rec.Seq), Type: rec.Type, Time: rec.Time, Payload: rec.Payload})
		if err != nil {
			return nil, err
		}
		lines = append(lines, string(raw))
	}
	return lines, nil
}

// ptcLog prints the log ptc3-run saved for the session or, when there is
// none, storeLog's.
func ptcLog(root, session string, stdout io.Writer) error {
	raw, err := os.ReadFile(ptc3LogFile(root, session))
	if err == nil {
		_, err = stdout.Write(raw)
		return err
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), TurnWait)
	defer cancel()
	lines, err := storeLog(ctx, root, session)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	return err
}
