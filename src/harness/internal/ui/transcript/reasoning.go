package transcript

import (
	"context"
	"html/template"
	"strconv"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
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

// reasoningState is one settled, unredacted reasoning block of an assistant
// node's state.
type reasoningState struct {
	Block int    `json:"block"`
	Text  string `json:"text"`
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

// reasonings is m's settled, unredacted reasoning blocks with their indexes.
func reasonings(m vocab.Message) []reasoningState {
	var out []reasoningState
	for i, b := range m.Blocks() {
		if b.Kind == vocab.KindReasoning && b.Reasoning != nil && !b.Reasoning.Redacted && b.Reasoning.Text != "" {
			out = append(out, reasoningState{Block: i, Text: b.Reasoning.Text})
		}
	}
	return out
}

// region tells whether anything contributes to RegionReasoningBody, read once
// per shell epoch so a page of nodes does not list the contributions per node.
type region struct {
	sh shell.Shell

	mu    sync.Mutex
	known bool
	epoch uint64
	on    bool
}

func (r *region) active() bool {
	if r == nil || r.sh == nil {
		return false
	}
	e := r.sh.Epoch()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known && r.epoch == e {
		return r.on
	}
	on := false
	for _, p := range r.sh.Contributions() {
		if p.Region == RegionReasoningBody {
			on = true
			break
		}
	}
	r.known, r.epoch, r.on = true, e, on
	return on
}

// reasoning draws the settled reasoning blocks of the assistant node r, each
// body inside RegionReasoningBody; nothing while no component contributes to
// the region, so the transcript is then drawn exactly as without it.
func (s *Service) reasoning(env ui.Req, r Row, st textState) ui.SafeHTML {
	if len(st.Reasoning) == 0 || !s.region.active() {
		return ui.SafeHTML{}
	}
	parts := make([]ui.SafeHTML, 0, len(st.Reasoning))
	for _, b := range st.Reasoning {
		inner := viewOf(Reasoning(env, b.Text))
		sc := shell.Scope{Session: r.Session, Key: strconv.FormatUint(uint64(r.Seq), 10) + ":" + strconv.Itoa(b.Block),
			Data: ReasoningBlock{Session: r.Session, Seq: int64(r.Seq), Block: b.Block, Text: b.Text}}
		body := s.region.sh.RenderRegion(context.Background(), env, RegionReasoningBody, sc, inner)
		parts = append(parts, viewOf(settledView.HTML(env, settledData{Block: b.Block, Body: body})))
	}
	return ui.Join(parts...)
}
