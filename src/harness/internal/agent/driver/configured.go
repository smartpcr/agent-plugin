package driver

// This file is the configured (standing) agents (DH-D-AGENT-9, DH-ADR-AGENT-12):
// agent.driver's agents[] declares agents the profile has at start-up, each
// with a required start mode, and the driver starts each one in its own
// goroutine through the registry's Create and Resume, as any caller does.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// StartMode is how a configured agent starts. It is required and has no
// default, so a new session at every start is a written choice.
type StartMode string

// The start modes.
const (
	// StartFresh creates a new session on every start, its id the label and a
	// random suffix.
	StartFresh StartMode = "fresh"
	// StartResumeOrCreate resumes the agent's session, creating it on the
	// first start; its id is Session, or the label when none is given.
	StartResumeOrCreate StartMode = "resume-or-create"
	// StartResume resumes the stored session Session names; a session that is
	// not stored is a failed start.
	StartResume StartMode = "resume"
)

// AgentConfig is one entry of Config.Agents: a standing agent.
type AgentConfig struct {
	// Label names the agent in notices and derives its session id; required,
	// unique among the entries.
	Label string `json:"label"`
	// Start is how it starts; required.
	Start StartMode `json:"start"`
	// Session is the session id: required for resume, optional for
	// resume-or-create, refused for fresh.
	Session session.ID `json:"session,omitempty"`
	// Preset is the preset a created agent is bound to, "" for the registry's
	// default. A resumed agent keeps the preset its session records.
	Preset string `json:"preset,omitempty"`
	// Dir is the absolute directory a created session starts in.
	Dir string `json:"dir,omitempty"`
	// Model is the agent's initial model selection; nil leaves it to the
	// default-model service.
	Model *ModelConfig `json:"model,omitempty"`
}

// ModelConfig is a configured agent's initial model.
type ModelConfig struct {
	Route vocab.RouteID `json:"route"`
	Model string        `json:"model,omitempty"`
}

// Config is agent.driver's configuration (UP-CFG-dsh-agent-loop, in part).
type Config struct {
	// Agents are the standing agents, started when the driver loads and owned
	// by its fiber.
	Agents []AgentConfig `json:"agents,omitempty"`
}

var labelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Validate is the static check of the config: a malformed entry, or two
// entries with one label or one session id, is a load error.
func (c Config) Validate() error {
	var issues []cordis.ConfigIssue
	add := func(at, format string, args ...any) {
		issues = append(issues, cordis.ConfigIssue{Path: at, Message: fmt.Sprintf(format, args...)})
	}
	labels := map[string]int{}
	sessions := map[session.ID]int{}
	for i, a := range c.Agents {
		at := fmt.Sprintf("agents[%d]", i)
		if !labelPattern.MatchString(a.Label) {
			add(at+".label", "%q is not a label: lower-case letters, digits, '.', '_' and '-', at most 64", a.Label)
		} else if j, dup := labels[a.Label]; dup {
			add(at+".label", "%q is also agents[%d]'s label", a.Label, j)
		} else {
			labels[a.Label] = i
		}
		switch a.Start {
		case StartFresh:
			if a.Session != "" {
				add(at+".session", "a fresh agent gets a new session at every start and names none")
			}
		case StartResume:
			if a.Session == "" {
				add(at+".session", "a resumed agent names its session")
			}
		case StartResumeOrCreate:
		default:
			add(at+".start", "%q is not a start mode: fresh, resume-or-create or resume", a.Start)
		}
		if a.Start != StartFresh {
			if id := a.sessionID(); id != "" {
				if j, dup := sessions[id]; dup {
					add(at+".session", "session %q is also agents[%d]'s", id, j)
				} else {
					sessions[id] = i
				}
			}
		}
		if a.Dir != "" && !filepath.IsAbs(a.Dir) {
			add(at+".dir", "%q is not an absolute directory", a.Dir)
		}
		if a.Model != nil {
			if err := a.Model.Route.Validate(); err != nil {
				add(at+".model.route", "%v", err)
			}
		}
	}
	if len(issues) > 0 {
		return &cordis.ConfigError{Issues: issues}
	}
	return nil
}

// sessionID is the entry's stable session id; "" for a fresh agent, whose id
// is drawn at each start.
func (a AgentConfig) sessionID() session.ID {
	switch {
	case a.Start == StartFresh:
		return ""
	case a.Session != "":
		return a.Session
	default:
		return session.ID(a.Label)
	}
}

// StartFailedNotice is a configured agent that did not start.
type StartFailedNotice struct {
	Label   string
	Session session.ID
	Err     error
}

// StartFailed is the observe-only notice of a configured agent that did not
// start (UP-EVT-agent-loop/config-start-failed), so a consumer that buffers
// work for the identity can reject it rather than wait. Its siblings still
// start.
var StartFailed = cordis.NewEvent[StartFailedNotice]("driver/start-failed")

// whenReady starts the configured agents once the launch is ready (boot.app's
// Ready, after the boot audit), so every agent.preset declaration of the tree
// has loaded before a preset is bound; a tree with no launch app starts them at
// once. It binds through the preset registry (agent.presets) when one is
// provided. Nothing starts if the launch stops or the driver unloads first.
func whenReady(owner *cordis.Context, reg agent.Registry, sessions session.Service, agents []AgentConfig) {
	if len(agents) == 0 {
		return
	}
	go func() {
		if app, ok := launch.AppKey.Lookup(owner); ok && app != nil {
			select {
			case <-app.Ready():
			case <-app.Stopping():
				return
			case <-owner.Lifetime().Done():
				return
			}
		}
		var b *Binder
		if p, ok := agentpreset.Key.Lookup(owner); ok && p != nil {
			b = &Binder{Presets: p, Sessions: sessions}
		}
		startConfigured(owner, reg, agents, b)
	}()
}

// Binder binds a configured agent to its preset in the agent's Setup, before
// it goes live, as headless binds its run's agent: a created agent to its
// configured preset ("" is the default), a resumed one to the preset its
// session records. A preset that is unknown or broken fails the start.
type Binder struct {
	Presets  *agentpreset.Registry
	Sessions session.Service
}

func (b *Binder) setup(ctx context.Context, preset string, resume bool) agent.SetupFunc {
	return func(sc *cordis.Context, a agent.Agent) (func() error, error) {
		own, ok := a.(interface{ OwnScope() *scope.Scope })
		s, live := b.Sessions.Get(a.Ref().Session)
		if !ok || !live {
			return nil, errors.New("agent.driver: the agent's scope or session cannot be bound to a preset")
		}
		id, cause := preset, agentpreset.CauseCreate
		if resume {
			cause = agentpreset.CauseResume
			rec, err := agentpreset.BindingOf(ctx, a.Session())
			if err != nil {
				return nil, err
			}
			if id = rec.Preset; id == "" {
				id = a.Session().Header().Preset
			}
		}
		if _, err := b.Presets.Bind(ctx, agentpreset.Target{Session: s, Scope: own.OwnScope(), Owner: sc}, id, cause); err != nil {
			return nil, fmt.Errorf("agent preset %q: %w", id, err)
		}
		return nil, nil
	}
}

// startConfigured starts each configured agent in its own goroutine, owned by
// owner's fiber, and returns at once; the channel closes when every start has
// ended. b binds each agent's preset; nil binds none. A failure is logged and
// notified; it does not stop the others or the driver.
func startConfigured(owner *cordis.Context, reg agent.Registry, agents []AgentConfig, b *Binder) <-chan struct{} {
	var wg sync.WaitGroup
	for _, a := range agents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := startOne(owner, reg, a, b)
			if err == nil {
				return
			}
			if owner.Lifetime().Err() != nil {
				return // the driver is unloading; nothing waits for the agent
			}
			owner.Logger().Errorf("agent.driver: the configured agent %q (session %s) did not start: %v", a.Label, id, err)
			StartFailed.Notify(owner, StartFailedNotice{Label: a.Label, Session: id, Err: err})
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	return done
}

func startOne(owner *cordis.Context, reg agent.Registry, a AgentConfig, b *Binder) (session.ID, error) {
	o := agent.CreateOptions{Session: a.sessionID(), Preset: a.Preset, Cwd: a.Dir}
	if a.Model != nil {
		o.Model = agent.ModelSelection{Route: a.Model.Route, Model: a.Model.Model}
	}
	if b != nil && o.Preset == "" {
		o.Preset = b.Presets.Default()
	}
	create := func() error {
		if b != nil {
			o.Setup = b.setup(owner.Lifetime(), o.Preset, false)
		}
		_, err := reg.Create(owner, o)
		return err
	}
	resume := func() error {
		if b != nil {
			o.Setup = b.setup(owner.Lifetime(), "", true)
		}
		_, err := reg.Resume(owner, o)
		return err
	}
	switch a.Start {
	case StartFresh:
		var r [6]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		o.Session = session.ID(a.Label + "-" + hex.EncodeToString(r[:]))
		return o.Session, create()
	case StartResume:
		return o.Session, resume()
	default:
		err := resume()
		if errors.Is(err, store.ErrNotFound) {
			err = create()
		}
		return o.Session, err
	}
}
