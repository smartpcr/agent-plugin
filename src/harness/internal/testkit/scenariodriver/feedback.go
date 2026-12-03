//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// FeedbackBy attributes the remarks the feedback verb records.
var FeedbackBy = feedback.By{Principal: "scenario", Channel: "driver"}

// Feedback records a remark of text on session id through human.feedback, as
// a process of its own that does not drive the session (DH-E-STORE-1, feedback
// form, M4-I-7): applied when nobody holds it, pending when a live process
// does. It prints outcome=, request= and item=; the request settles in the
// home's request table, where the scenario follows it.
func Feedback(ctx context.Context, root, id, text string) ([]string, error) {
	st, err := openStore(ctx, root)
	if err != nil {
		return nil, err
	}
	defer st.Close(context.WithoutCancel(ctx))
	app := cordis.New()
	defer app.Dispose()
	reg := views.New()
	svc, err := feedback.New(reg, session.NewService(app, st, session.Config{Folder: reg}), feedback.Config{})
	if err != nil {
		return nil, err
	}
	res, err := svc.Record(ctx, session.ID(id), FeedbackBy, feedback.Remark{Text: text})
	if res.Request == "" && err != nil {
		return nil, err
	}
	return []string{"outcome=" + string(res.Outcome), "request=" + res.Request, "item=" + res.Item.ID}, err
}

// FeedbackLog prints session id's log as the feedback form reads it, from the
// home's database: records=<n>, epoch=<lease epoch>, holder_pid=<pid, 0 when
// none>, then feedback=<payload> for each feedback event in log order. It
// refuses a log whose seqs are not 0 to n-1, a gap or a duplicate.
func FeedbackLog(ctx context.Context, root, id string) ([]string, error) {
	s, err := openStore(ctx, root)
	if err != nil {
		return nil, err
	}
	defer s.Close(context.WithoutCancel(ctx))
	sum, err := s.Stat(ctx, id)
	if err != nil {
		return nil, err
	}
	r, err := s.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	defer r.Close(ctx)
	recs, err := r.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		return nil, err
	}
	pid := 0
	if sum.Holder != nil {
		pid = sum.Holder.PID
	}
	lines := []string{fmt.Sprintf("records=%d", len(recs)), fmt.Sprintf("epoch=%d", sum.LeaseEpoch), fmt.Sprintf("holder_pid=%d", pid)}
	for i, rec := range recs {
		if rec.Seq != store.Seq(i) {
			return lines, fmt.Errorf("record %d of %s has seq %d: the log has a gap or a duplicate", i, id, rec.Seq)
		}
		if strings.HasPrefix(rec.Type, "feedback/") {
			lines = append(lines, "feedback="+rec.Type+" "+string(rec.Payload))
		}
	}
	return lines, nil
}
