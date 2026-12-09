package command

import (
	"os"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

// Name is the component's catalogue name.
const Name = "x.speech.command"

// Component is x.speech.command: the operator's recogniser, run confined through
// the sandbox seam and registered in x.speech while mounted. Its run directory
// (one subdirectory per recording, removed after each call) is a fresh
// directory under the system temporary directory, never inside the harness
// home. On unload the admitted calls are cancelled and drained (their programs
// stopped, their recordings removed) before the directory is removed.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := speech.Key.Get(ctx)
	if err != nil {
		return err
	}
	res, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	seam, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "speech-")
	if err != nil {
		return err
	}
	p, err := New(Options{Config: cfg, RunDir: dir, Plan: SandboxPlanner(res, seam, cfg.Confinement)})
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		unregister, err := reg.Register(p)
		if err != nil {
			return nil, err
		}
		// Unregistered first, so no new call reaches it; Close then stops and
		// drains the admitted ones before their directory goes.
		return func() error { unregister(); p.Close(); return os.RemoveAll(dir) }, nil
	})
	if err != nil {
		os.RemoveAll(dir)
	}
	return err
}, cordis.WithInject(speech.Key.Name(), sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()))

// Item is the x.speech.command catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
