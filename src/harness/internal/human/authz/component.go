package authz

import (
	"context"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonBadReply is a reply that does not answer its prompt: a selection
// outside the prompt's choices.
const ReasonBadReply herr.Reason = "authz/bad-reply"

// Config is human.authorization's config.
type Config struct {
	// Owners are the record owners (first reference segment) Records lists
	// even when no flow claims them.
	Owners []string `json:"owners,omitempty"`
}

// Component is human.authorization (DH-D-HUMAN-8, DH-ADR-HUMAN-10): a Service
// over the process's secret store, provided under Key, whose prompts are
// authorization items of the interaction registry (human.Key) addressed to the
// peer that began the attempt. The registry is looked up per prompt, so one
// provided after this component loaded is used, and with none the attempt
// settles cancelled. It registers no flow: vendor sign-in stays off at M4
// (M4-DIS-1) until a flow registers on the service. Unloading it cancels the
// running attempts.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	store, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc := New(Options{
		Store:  store,
		Asker:  RegistryAsker{Registry: func() (human.Registry, bool) { return human.Key.Lookup(ctx) }},
		Owners: slices.Clone(cfg.Owners),
	})
	if _, err := ctx.Effect(Name+" attempts", func() (cordis.Disposer, error) {
		return func() error {
			for _, k := range svc.Pending() {
				svc.Cancel(k)
			}
			return nil
		}, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(secret.Key.Name()))

// Peer is the peer string of Authorize for a carrier's admitted peer p on
// channel ch: RegistryAsker addresses the attempt's prompts to it.
func Peer(ch human.Channel, p human.PeerRef) string { return string(ch) + ":" + string(p) }

func splitPeer(s string) (human.Channel, human.PeerRef, bool) {
	ch, p, ok := strings.Cut(s, ":")
	return human.Channel(ch), human.PeerRef(p), ok && ch != "" && p != ""
}

// RegistryAsker is the Asker over the interaction registry: each prompt is one
// human.KindAuthorization item with the Prompt as payload, addressed to the
// attempt's peer (Peer), which alone may answer it. A decline is ErrDeclined; no
// registry, a peer naming no carrier peer, or an item the registry settles
// unavailable is authz/no-answerer; a cancelled item is the context's error.
type RegistryAsker struct {
	Registry func() (human.Registry, bool)
}

// Ask puts p to peer and waits for its answer.
func (r RegistryAsker) Ask(ctx context.Context, peer string, p Prompt) (Reply, error) {
	reg, ok := r.Registry()
	if !ok || reg == nil {
		return Reply{}, herr.New(ReasonNoAnswerer, "no interaction registry is mounted to ask the sign-in")
	}
	ch, pr, ok := splitPeer(peer)
	if !ok {
		return Reply{}, herr.Newf(ReasonNoAnswerer, "the sign-in was begun by %q, which names no carrier peer", peer)
	}
	ans, _, err := reg.Ask(ctx, human.Item{Kind: human.KindAuthorization, To: human.Audience{Channel: ch, Peer: pr}, Payload: p})
	if err != nil {
		return Reply{}, err
	}
	switch ans.Outcome {
	case human.OutcomeAnswered:
		switch p.Kind {
		case PromptSecret:
			return Reply{Secret: secret.NewValue(ans.Text)}, nil
		case PromptSelect:
			if !slices.Contains(p.Choices, ans.Text) {
				return Reply{}, herr.Newf(ReasonBadReply, "%q is not one of the choices of %q", ans.Text, p.Label)
			}
		}
		return Reply{Text: ans.Text}, nil
	case human.OutcomeDenied:
		return Reply{}, ErrDeclined
	case human.OutcomeCancelled:
		if err := ctx.Err(); err != nil {
			return Reply{}, err
		}
		return Reply{}, context.Canceled
	}
	return Reply{}, herr.Newf(ReasonNoAnswerer, "nobody answered the sign-in (%s)", ans.Detail)
}
