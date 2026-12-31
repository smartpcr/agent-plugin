package timelineui

import (
	"encoding/json"
	"fmt"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
)

// CardKind is the transcript node kind of the progress cards: one node per
// timeline/tree, by its seq.
const CardKind = "timeline"

// cardState is what a card keeps of the tree that was written: its progress
// then. The tasks stay in the event, since a turn may write a large tree often.
type cardState struct {
	Title   string `json:"title"`
	Percent string `json:"percent"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Active  string `json:"active,omitempty"`
}

type cardData struct {
	cardState
	Count kit.Text
}

var cardView = ui.Register[cardData]("timeline/card", template.Must(kit.Template("timeline-card").Parse(
	`{{define "timeline/card"}}<section class="tl-card"><p><strong class="tl-title">{{.Title}}</strong> <progress max="100" value="{{.Percent}}" aria-label="{{.Title}}"></progress> `+
		`<span class="tl-percent">{{t "timeline.percent" .Percent}}</span> <span class="tl-count">{{template "kit/text" .Count}}</span>`+
		`{{with .Active}} <span class="tl-active">{{t "timeline.active" .}}</span>{{end}}</p></section>{{end}}`)))

// CardDef is the "timeline" node definition: each write of a tree is drawn as
// the progress it recorded. It is part of the conversation, so whoever reads the
// session sees it; the person's comments, priorities and controls are not on it.
func CardDef() transcript.NodeDef {
	return transcript.NodeDef{
		Kind:    CardKind,
		Version: 1,
		Types:   []string{timeline.TreeType.Name()},
		Match: func(ev event.Event) (string, transcript.Role, bool, bool) {
			return fmt.Sprint(ev.Seq()), transcript.Start, false, true
		},
		Fold: func(_ transcript.State, ev event.Event) transcript.State {
			p, err := timeline.TreeType.As(ev)
			if err != nil {
				panic(err)
			}
			total, shares := p.Tree.Progress()
			d := build(Place{}, timeline.View{Trees: []timeline.TreeView{{Tree: p.Tree, Progress: total, Shares: shares}}}).Trees[0]
			s := cardState{Title: d.Title, Percent: d.Percent, Total: len(p.Tree.Tasks), Active: d.Active}
			for _, k := range p.Tree.Tasks {
				if k.Status == timeline.Done {
					s.Done++
				}
			}
			b, err := json.Marshal(s)
			if err != nil {
				panic(err)
			}
			return b
		},
		View: func(s transcript.State, env ui.Req) transcript.Node {
			var c cardState
			if err := json.Unmarshal(s, &c); err != nil {
				panic(fmt.Sprintf("timelineui: card state: %v", err))
			}
			h, err := cardView.HTML(env, cardData{cardState: c, Count: kit.Msg(msg.ToolcardTodo, c.Done, c.Total)})
			if err != nil {
				panic(err)
			}
			return transcript.Node{Shell: h}
		},
	}
}
