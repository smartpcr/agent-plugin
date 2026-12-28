// Package allprompts is the all-prompts title provider (DH-D-XMISC-4, C232,
// x-recommendations-misc.md §6.1): a title.Provider that titles a session again
// after every own human prompt, from all of them. Once the session has a
// generated title the prompt is anchored on it and asks the model to keep it
// while it still fits; a reply equal to it after normalisation appends no
// session/title (title.ChangeOnly). A06's generator makes the call, logs it,
// reduces over-limit input and settles the attempt. Its instruction texts are
// written for this project.
package allprompts

import (
	"encoding/json"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ID is the provider id title.Config.Provider selects; Name is the component.
const (
	ID   = title.AllPromptsID
	Name = "title.all-prompts"
)

// Provider is the all-prompts provider over a generator's targets.
type Provider struct{ g title.GeneratorConfig }

// New is the provider over g's target words and characters.
func New(g title.GeneratorConfig) *Provider { return &Provider{g: g} }

// ID is "all-prompts".
func (*Provider) ID() string { return ID }

// Cadence is after every own human prompt.
func (*Provider) Cadence() title.Cadence { return title.EveryPrompt }

// ChangeOnly is true: a regenerated title equal to the current one is kept
// without a session/title event.
func (*Provider) ChangeOnly() bool { return true }

// Prompt is every eligible own prompt, in order, with the initial instruction,
// or the anchored one once the current title is a generated one.
func (p *Provider) Prompt(in title.Input) (title.Prompt, error) {
	if len(in.Prompts) == 0 {
		return title.Prompt{}, herr.New(title.CodeNoInput, "title: the session has no prompt to title")
	}
	limits := fmt.Sprintf("at most %d words, or %d characters in Chinese, Japanese or Korean, in the language of the messages", p.g.TargetWords, p.g.TargetCJKCharacters)
	const reply = "Reply with the title only, on one line, with no quotes and no final full stop."
	system := "Write a title for a conversation from all of the user's messages below, which are in the order they were sent. " +
		"Name what the conversation is about as a whole, not only its latest message: " + limits + ". " + reply
	if in.Current.Source == title.SourceGenerated && in.Current.Text != "" {
		cur, err := json.Marshal(in.Current.Text)
		if err != nil {
			return title.Prompt{}, err
		}
		system = "The conversation below has the title " + string(cur) + ". Read all of the user's messages, which are in the order they were sent. " +
			"If the title still fits the conversation as a whole, reply with it unchanged. If the conversation has moved on and it no longer fits, write a new title: " +
			limits + ". " + reply
	}
	return title.Prompt{System: system, Messages: in.Prompts}, nil
}

// Component is title.all-prompts: it registers the provider with session.title
// for its own lifetime, so title.Config.Provider "all-prompts" selects it.
// Mounted and not selected, it costs nothing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ struct{}) error {
	s, err := title.Key.Get(ctx)
	if err != nil {
		return err
	}
	p := New(s.Generator())
	if err := s.Providers().Register(p); err != nil {
		return err
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		return func() error { s.Providers().Unregister(p); return nil }, nil
	})
	if err != nil {
		s.Providers().Unregister(p)
	}
	return err
}, cordis.WithInject(title.Key.Name()))
