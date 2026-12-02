package webtools

import (
	"context"
	"io"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name.
const Name = "tool.web"

// Component is tool.web: web_search and web_fetch over web.service, registered
// in the tool registry with web_fetch's policy listener (Policy). The sandbox
// resolver and the attachment store are looked up at each call: with no
// resolver mounted a fetch is refused web/network-denied (fail closed), and with
// no store a fetched PDF is refused. Config.FetchApproval selects when a fetch
// asks (private by default, or always).
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	svc, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	set := NewWith(svc, Options{
		Files:         liveFiles{ctx},
		FetchApproval: cfg.FetchApproval,
		Network: func(c context.Context, s session.ID) (bool, error) {
			r, ok := sandbox.ResolverKey.Lookup(ctx)
			if !ok || r == nil {
				return false, nil
			}
			return SandboxNetwork(r)(c, s)
		},
	})
	for _, d := range set.Declarations() {
		if _, err := reg.Register(ctx, d); err != nil {
			return err
		}
	}
	_, err = reg.Decide(ctx, PolicyName, set.Policy)
	return err
}, cordis.WithInject(web.Key.Name(), tools.Key.Name()))

// liveFiles is the attachment store mounted at call time.
type liveFiles struct{ ctx *cordis.Context }

func (f liveFiles) SaveFile(c context.Context, name string, r io.Reader) (attachments.FileRef, error) {
	s, ok := attachments.Key.Lookup(f.ctx)
	if !ok || s == nil {
		return attachments.FileRef{}, herr.New(ReasonNoAttachments, "no attachment store is mounted to keep the file")
	}
	return s.SaveFile(c, name, r)
}

// Item is the tool.web catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
