package builtin

import (
	"errors"
	"reflect"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/instructions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/fsprovider"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/harnessdocs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/office"
	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/homedir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// The catalogue names of the skill components (DH-D-CONTEXT-8, C106;
// DH-D-CONTEXT-9, C107).
const (
	SkillRegistryName    = "skill.registry"
	SkillFilesystemName  = "skill.filesystem"
	SkillOfficeName      = "skill.office"
	SkillHarnessDocsName = harnessdocs.Name
	SkillToolName        = "skill.tool"
)

// skillRegistry is skill.registry: the one skill.Service of the host,
// provided under skill.Key, with the binary's skills (skill.embedded, the
// embedded class; the binary ships none yet, so a shipped skill is one
// argument to its Static) registered. Plugin skills (class plugin, H-12)
// register while their plugin runs, as the provider plugin:<id>
// (wire/plugin/host).
// Its entries are top-level in base.yml, so host routes (completions/skill)
// and every preset's agents share the one catalogue.
var skillRegistry = cordis.Define(SkillRegistryName, func(ctx *cordis.Context, cfg skill.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	reg := skill.New(cfg, nil)
	if _, err := reg.RegisterProvider(ctx, skill.Static(), skill.ProviderOptions{Name: "skill.embedded", Class: skill.ClassEmbedded}); err != nil {
		return err
	}
	_, err := skill.Key.Provide(ctx, reg)
	return err
}, cordis.WithDefaults(skill.Default))

// skillFilesystem is skill.filesystem: the project, custom and user skill
// directories, read through the seam under fs.Key once the fenced plane
// (fs.ops) is up, registered in skill.registry for as long as it is mounted.
// The user roots default to the launch's home and ~/.agents, as the
// instruction files' do (userHomes).
var skillFilesystem = cordis.Define(SkillFilesystemName, func(ctx *cordis.Context, cfg fsprovider.Config) error {
	reg, err := skill.Key.Get(ctx)
	if err != nil {
		return err
	}
	seam, err := fs.Key.Get(ctx)
	if err != nil {
		return err
	}
	var launch string
	if l, ok := home.Key.Lookup(ctx); ok {
		launch = l.Root()
	}
	homes, err := userHomes(instructions.Config{HarnessHome: cfg.HarnessHome, AgentsHome: cfg.AgentsHome}, launch, homedir.ExpandTilde)
	if err != nil {
		return err
	}
	cfg.HarnessHome, cfg.AgentsHome = homes.HarnessHome, homes.AgentsHome
	f, err := fsprovider.New(seam, cfg)
	if err != nil {
		return err
	}
	for _, r := range f.Registrations() {
		if _, err := reg.RegisterProvider(ctx, r.Provider, r.Options); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithDefaults(fsprovider.Default), cordis.WithInject(skill.Key.Name(), fs.Key.Name(), ops.Key.Name()))

// skillOffice is skill.office: the four embedded Office skills, registered in
// skill.registry (H-11).
var skillOffice = cordis.Define(SkillOfficeName, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := skill.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.RegisterProvider(ctx, office.Provider{}, office.Options())
	return err
}, cordis.WithInject(skill.Key.Name()))

// skillHarnessDocs is skill.harness-docs, a child of the creator preset
// (creator.yml, DH-D-BUNDLE-10): the embedded harness-docs skill, registered in
// skill.registry while the preset is mounted.
var skillHarnessDocs = cordis.Define(SkillHarnessDocsName, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := skill.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := docsJoin(ctx, reg); err != nil {
		return err
	}
	_, err = ctx.Effect("skill.harness-docs.share", func() (cordis.Disposer, error) {
		return func() error { return docsLeave(ctx, reg) }, nil
	})
	if err != nil {
		_ = docsLeave(ctx, reg)
	}
	return err
}, cordis.WithInject(skill.Key.Name()))

// docsShare is the one harness-docs provider registration of a skill registry,
// shared by every mounted creator revision: agentpreset builds a replacement
// revision before it retires the one replaced, and the registry refuses a second
// provider of one name. holder's context owns the registration; when it leaves
// while other owners remain, the registration moves to one of them.
type docsShare struct {
	owners []*cordis.Context
	holder *cordis.Context
	h      *cordis.EffectHandle
}

var (
	docsMu     sync.Mutex
	docsShares = map[skill.Registry]*docsShare{}
)

func docsJoin(ctx *cordis.Context, reg skill.Registry) error {
	docsMu.Lock()
	defer docsMu.Unlock()
	s := docsShares[reg]
	if s == nil {
		s = &docsShare{}
	}
	if s.h == nil {
		h, err := reg.RegisterProvider(ctx, harnessdocs.Provider{}, harnessdocs.Options())
		if err != nil {
			return err
		}
		s.h, s.holder = h, ctx
	}
	s.owners = append(s.owners, ctx)
	docsShares[reg] = s
	return nil
}

func docsLeave(ctx *cordis.Context, reg skill.Registry) error {
	docsMu.Lock()
	defer docsMu.Unlock()
	s := docsShares[reg]
	if s == nil {
		return nil
	}
	s.owners = slices.DeleteFunc(s.owners, func(c *cordis.Context) bool { return c == ctx })
	if s.holder != ctx {
		return nil
	}
	s.h.Dispose()
	s.h, s.holder = nil, nil
	var errs []error
	for _, next := range s.owners {
		h, err := reg.RegisterProvider(next, harnessdocs.Provider{}, harnessdocs.Options())
		if err == nil {
			s.h, s.holder = h, next
			return nil
		}
		errs = append(errs, err)
	}
	if len(s.owners) == 0 {
		delete(docsShares, reg)
	}
	return errors.Join(errs...)
}

// skillTool is skill.tool, a child of an agent preset (standard.yml): the
// skill-catalog and skill-invocation contributors of its agents' request
// pipeline and their skill tool, both over the top-level skill.registry, looked up from each agent's
// session working directory.
var skillTool = cordis.Define(SkillToolName, func(ctx *cordis.Context, cfg skilltool.Config) error {
	reg, err := skill.Key.Get(ctx)
	if err != nil {
		return err
	}
	pipe, err := request.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	sk, err := skilltool.New(reg, func(a agent.Ref) (string, error) {
		acc, err := wd.Access(a.Session)
		if err != nil {
			return "", err
		}
		return acc.Path()
	}, cfg)
	if err != nil {
		return err
	}
	if _, err := svc.Register(ctx, sk.Declaration()); err != nil {
		return err
	}
	if _, err := pipe.Register(ctx, sk); err != nil {
		return err
	}
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	cmds := func() (*command.Registry, bool) { return command.Key.Lookup(ctx) }
	_, err = pipe.Register(ctx, sk.Invocations(agentCommands(cmds, request.LiveScopes(agents))))
	return err
}, cordis.WithDefaults(skilltool.Default), cordis.WithInject(skill.Key.Name(), request.Key.Name(), tools.Key.Name(), workdir.Key.Name(), agent.Agents.Name()))

// agentCommands is the command check of the invocation contributor: a command
// registered where the invoking agent sees it -- in its own scope or one
// enclosing it, such as its preset's or the global one -- wins over a skill of
// the same name. The agent's scope, not skill.tool's, is the one asked: two
// agents mounted from one preset can see different commands. A host without a
// command registry has no commands.
func agentCommands(registry func() (*command.Registry, bool), scopes func(agent.Ref) (scope.Key, error)) skilltool.IsCommand {
	return func(a agent.Ref, name string) (bool, error) {
		cmds, ok := registry()
		if !ok || cmds == nil {
			return false, nil
		}
		k, err := scopes(a)
		if err != nil {
			return false, err
		}
		_, ok = cmds.Lookup(k, name)
		return ok, nil
	}
}

// Skill is the skill family's items: skill.tool is a preset child, the rest
// are top-level entries of base.yml.
func Skill() []catalog.Item {
	return []catalog.Item{
		{Name: SkillRegistryName, Component: skillRegistry, Config: reflect.TypeFor[skill.Config](), Provides: []string{skill.Key.Name()}},
		{Name: SkillFilesystemName, Component: skillFilesystem, Config: reflect.TypeFor[fsprovider.Config]()},
		{Name: SkillOfficeName, Component: skillOffice},
		{Name: SkillHarnessDocsName, Component: skillHarnessDocs},
		{Name: SkillToolName, Component: skillTool, Config: reflect.TypeFor[skilltool.Config]()},
	}
}
