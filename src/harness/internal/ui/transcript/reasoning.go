package transcript

import (
	"context"
	"fmt"
	"html/template"
	"strconv"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// RegionReasoningBody is the Wrap region around each settled reasoning block's
// body (x-recommendations-misc.md "Routes and regions", P-43). Its scope's Key
// is "<seq>:<block>" and its Data a ReasoningBlock; what it wraps is the block
// drawn by Reasoning from the original text. The live tail is outside it.
const RegionReasoningBody = "conversation.reasoning-body"

// ReasoningBlock is the scope data of RegionReasoningBody: the settled
// reasoning block Block of the assistant message at Seq in Session, and its
// original text.
type ReasoningBlock struct {
	Session string
	Seq     int64
	Block   int
	Text    string
}

type (
	reasoningData struct{ Body ui.SafeHTML }
	settledData   struct {
		Block int
		Body  ui.SafeHTML
	}
)

var reasoningViews = template.Must(kit.Template("transcript.reasoning").Parse(
	`{{define "transcript/reasoning"}}<div class="t-reasoning-text">{{.Body.HTML}}</div>{{end}}` +
		`{{define "transcript/reasoning-block"}}<div class="t-reasoning" data-block="{{.Block}}">{{.Body.HTML}}</div>{{end}}`))

var (
	reasoningView = ui.Register[reasoningData]("transcript/reasoning", reasoningViews)
	settledView   = ui.Register[settledData]("transcript/reasoning-block", reasoningViews)
)

// Reasoning is the reasoning partial: a reasoning block's body drawn from text,
// the original or a replacement for it, as untrusted model text through the
// one sanitizer.
func Reasoning(env ui.Req, text string) (ui.SafeHTML, error) {
	return reasoningView.HTML(env, reasoningData{Body: render.Markdown(env, text)})
}

// reasonings is the indexes of m's settled, unredacted reasoning blocks. The
// node keeps only these; the text stays in the committed event and is read
// back only while something contributes to RegionReasoningBody.
func reasonings(m vocab.Message) []int {
	var out []int
	for i, b := range m.Blocks() {
		if _, ok := settledText(b); ok {
			out = append(out, i)
		}
	}
	return out
}

// settledText is b's text when b is a settled, unredacted reasoning block.
func settledText(b vocab.Block) (string, bool) {
	if b.Kind == vocab.KindReasoning && b.Reasoning != nil && !b.Reasoning.Redacted && b.Reasoning.Text != "" {
		return b.Reasoning.Text, true
	}
	return "", false
}

// assistantMessage is the assistant message committed at seq in sid.
func (s *Service) assistantMessage(ctx context.Context, sid session.ID, seq event.Seq) (vocab.Message, error) {
	q, err := s.query()
	if err != nil {
		return vocab.Message{}, err
	}
	o, err := q.Observe(ctx, sid, query.Window{From: seq, Limit: 1})
	if err != nil {
		return vocab.Message{}, err
	}
	if len(o.Events) != 1 || o.Events[0].Seq != seq {
		return vocab.Message{}, fmt.Errorf("transcript: no event at %d in %s", seq, sid)
	}
	p, err := event.AssistantMessage.As(event.Of(o.Events[0]))
	if err != nil {
		return vocab.Message{}, fmt.Errorf("transcript: event %d in %s: %w", seq, sid, err)
	}
	return p.Message, nil
}

// region tells whether anything contributes to RegionReasoningBody, read once
// per shell epoch so a page of nodes does not list the contributions per node.
type region struct {
	mu    sync.Mutex
	sh    shell.Shell // nil while the tree has no shell
	known bool
	epoch uint64
	on    bool
}

// use makes sh the shell the region is drawn on; nil is none.
func (r *region) use(sh shell.Shell) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sh, r.known = sh, false
}

// active is the shell to draw the region on, nil while nothing contributes to it.
func (r *region) active() shell.Shell {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sh == nil {
		return nil
	}
	e := r.sh.Epoch()
	if r.known && r.epoch == e {
		if r.on {
			return r.sh
		}
		return nil
	}
	on := false
	for _, p := range r.sh.Contributions() {
		if p.Region == RegionReasoningBody {
			on = true
			break
		}
	}
	r.known, r.epoch, r.on = true, e, on
	if !on {
		return nil
	}
	return r.sh
}

// reasoning draws the settled reasoning blocks of the assistant node r, each
// body inside RegionReasoningBody; nothing while no component contributes to
// the region, so the transcript is then drawn exactly as without it. The
// blocks' text is read from the committed message only then; a message that
// cannot be read is reported and the node is drawn as without the region. ctx
// is the render's, passed to each contribution through RenderRegion.
func (s *Service) reasoning(ctx context.Context, env ui.Req, r Row, st textState) ui.SafeHTML {
	if len(st.Reasoning) == 0 {
		return ui.SafeHTML{}
	}
	sh := s.region.active()
	if sh == nil {
		return ui.SafeHTML{}
	}
	m, err := s.assistantMessage(ctx, session.ID(r.Session), r.Seq)
	if err != nil {
		s.warn(fmt.Errorf("transcript: the reasoning of %s: %w", r.NodeKey, err))
		return ui.SafeHTML{}
	}
	blocks := m.Blocks()
	parts := make([]ui.SafeHTML, 0, len(st.Reasoning))
	for _, i := range st.Reasoning {
		if i < 0 || i >= len(blocks) {
			continue
		}
		t, ok := settledText(blocks[i])
		if !ok {
			continue
		}
		inner := viewOf(Reasoning(env, t))
		sc := shell.Scope{Session: r.Session, Key: strconv.FormatUint(uint64(r.Seq), 10) + ":" + strconv.Itoa(i),
			Data: ReasoningBlock{Session: r.Session, Seq: int64(r.Seq), Block: i, Text: t}}
		body := sh.RenderRegion(ctx, env, RegionReasoningBody, sc, inner)
		parts = append(parts, viewOf(settledView.HTML(env, settledData{Block: i, Body: body})))
	}
	return ui.Join(parts...)
}
