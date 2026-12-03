package plan

import (
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// NoticeSource is the source kind of a plan transition notice.
const NoticeSource = "plan"

// Described reports the plan state the last request header of session id
// described: plan mode when its prompt manifest names the plan section (the
// section renders only while plan mode is on). ok is false with no header or
// one that names no prompt assembly, which describes neither state; at is
// the header's seq, which names the notice (one per header it answers).
func (c *Controller) Described(id session.ID) (active bool, at event.Seq, ok bool) {
	sess, live := c.sessions.Get(id)
	if !live || sess == nil {
		return false, 0, false
	}
	h, has := sess.RequestHeader()
	if !has || h.Fingerprint == "" {
		return false, 0, false
	}
	return slices.ContainsFunc(h.Manifest, func(e event.ManifestEntry) bool { return e.Name == SectionName }), h.Seq, true
}

// Notice is the PreStep listener after Capture: one message of source kind
// plan joins the step's batch when the captured plan state differs from the
// state the last request header described, so a step entered in the other
// state hears of the change once; the header the step writes then describes
// it. A state that cannot be read, or no header, adds nothing.
func (c *Controller) Notice(_ *cordis.Context, req agent.PreStepRequest,
	next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	st, err := c.State(req.Ctx, req.Agent.Session)
	if err != nil {
		return next(req)
	}
	described, at, ok := c.Described(req.Agent.Session)
	if !ok || described == st.Active {
		return next(req)
	}
	m, err := noticeMessage(req.Agent.Session, at, st)
	if err != nil {
		return nil, err
	}
	req.Messages = append(req.Messages, m)
	return next(req)
}

func noticeMessage(id session.ID, at event.Seq, st State) (vocab.Message, error) {
	text := "Plan mode has ended: you may change files and run commands again."
	if st.Active {
		text = fmt.Sprintf("Plan mode is now active (by %s): investigate and plan without changing state, then submit the plan with %s.", st.By, ExitTool)
	}
	nid := fmt.Sprintf("plan-notice:%s:%d", id, at)
	return vocab.RestoreMessage(nid, vocab.RoleUser, &vocab.Source{Kind: NoticeSource, Producers: []string{Name}}, vocab.TextBlock(text))
}
