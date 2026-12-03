//go:build testhook && e2e

package scenariodriver

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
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
