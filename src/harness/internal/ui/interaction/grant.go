package interaction

import (
	"encoding/json"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// GrantKind is the transcript node kind of a grant notice; its ids are grant
// ids.
const GrantKind = "grant"

// GrantVersion is the grant notice definition's behaviour version.
const GrantVersion = 1

// GrantTypes are the journaled grant events a notice folds.
var GrantTypes = []string{approval.GrantCreatedType.Name(), approval.GrantEndedType.Name()}

// GrantFacts are one grant as its notice shows it. Ended is set by its
// grant/ended, with the reason it ended.
type GrantFacts struct {
	ID      string           `json:"id"`
	Subject approval.Subject `json:"subject"`
	Tool    string           `json:"tool,omitempty"`
	By      string           `json:"by,omitempty"`
	Ended   bool             `json:"ended,omitempty"`
	Reason  string           `json:"reason,omitempty"`
}

// FoldGrant is f moved by ev, a grant/created or grant/ended.
func FoldGrant(f GrantFacts, ev event.Event) (GrantFacts, error) {
	switch ev.Type() {
	case approval.GrantCreatedType.Name():
		c, err := approval.GrantCreatedType.As(ev)
		if err != nil {
			return f, err
		}
		f.ID, f.Subject, f.Tool, f.By = c.ID, c.Subject, c.Tool, c.By.Principal
	case approval.GrantEndedType.Name():
		e, err := approval.GrantEndedType.As(ev)
		if err != nil {
			return f, err
		}
		f.ID, f.Ended, f.Reason = e.ID, true, e.Reason
	default:
		return f, fmt.Errorf("interaction: %s is no grant event", ev.Type())
	}
	return f, nil
}

// endLabels say why a grant ended; an unknown reason is shown as it is.
var endLabels = map[string]msg.Key{
	approval.EndRevoked: msg.GrantEndRevoked, approval.EndSessionEnded: msg.GrantEndSessionEnded,
	approval.EndHostStopped: msg.GrantEndHostStopped, approval.EndPolicyChanged: msg.GrantEndPolicyChanged,
}

// Notice is f drawn as its transcript row.
func Notice(env ui.Req, f GrantFacts) (ui.SafeHTML, error) {
	label := ScopeLabel(f.Subject)
	d := noticeData{ID: f.ID, State: "live", Text: kit.Msg(msg.GrantCreated, label)}
	if f.Ended {
		why := f.Reason
		if k, ok := endLabels[why]; ok {
			why = env.T(k)
		}
		d.State, d.Text = "ended", kit.Msg(msg.GrantEnded, label, why)
	}
	return noticeView.HTML(env, d)
}

// GrantDef is the "grant" node definition: one notice per grant id, started by
// its grant/created and settled by its grant/ended. A grant/ended of a grant
// created before the projection's window is reported, not drawn.
func GrantDef() transcript.NodeDef {
	return transcript.NodeDef{
		Kind:    GrantKind,
		Version: GrantVersion,
		Types:   GrantTypes,
		Place:   transcript.InFlow,
		Match: func(ev event.Event) (string, transcript.Role, bool, bool) {
			switch ev.Type() {
			case approval.GrantCreatedType.Name():
				c, err := approval.GrantCreatedType.As(ev)
				return c.ID, transcript.Start, false, err == nil && c.ID != ""
			case approval.GrantEndedType.Name():
				e, err := approval.GrantEndedType.As(ev)
				return e.ID, transcript.Update, false, err == nil && e.ID != ""
			}
			return "", transcript.Update, false, false
		},
		Fold: func(prev transcript.State, ev event.Event) transcript.State {
			var f GrantFacts
			if prev != nil {
				if err := json.Unmarshal(prev, &f); err != nil {
					panic(fmt.Sprintf("interaction: grant state: %v", err))
				}
			}
			f, err := FoldGrant(f, ev)
			if err != nil {
				panic(err)
			}
			b, err := json.Marshal(f)
			if err != nil {
				panic(err)
			}
			return b
		},
		View: func(s transcript.State, env ui.Req) transcript.Node {
			var f GrantFacts
			if err := json.Unmarshal(s, &f); err != nil {
				panic(fmt.Sprintf("interaction: grant state: %v", err))
			}
			h, err := Notice(env, f)
			if err != nil {
				panic(err)
			}
			return transcript.Node{Shell: h}
		},
	}
}
