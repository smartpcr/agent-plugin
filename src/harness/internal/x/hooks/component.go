package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

// Name is the component's catalogue name.
const Name = By

// CodeTrust refuses an approval: the file is no discovered project file, its bytes
// are not the approved ones, or the approval could not be stored.
const CodeTrust herr.Reason = "hooks/trust-refused"

// The time bounds of a hook whose file sets none, beside DefaultTimeout.
const (
	DefaultPromptTimeout = 30 * time.Second
	DefaultStartTimeout  = 60 * time.Second
)

// Timeouts bound the hooks whose file sets no timeout.
type Timeouts struct {
	Default      time.Duration `json:"default,omitempty"`
	Prompt       time.Duration `json:"prompt,omitempty"`
	SessionStart time.Duration `json:"sessionStart,omitempty"`
}

// Config configures x.hooks (x-hooks-mods-terminal.md §6.2). Zero bounds take the
// defaults; without a source, and with discoverProject off, nothing runs.
type Config struct {
	Sources []Source `json:"sources,omitempty"`
	// DiscoverProject reads the hook files of a session's project. One runs only
	// while Trusted holds the digest of its bytes, under the session's sandbox.
	DiscoverProject bool      `json:"discoverProject,omitempty"`
	Trusted         []Trusted `json:"trusted,omitempty" dsh:"live"`
	Timeouts        Timeouts  `json:"timeouts,omitzero"`
	// OnFailure is what a prompt or a tool call does when a hook could not
	// answer: "deny" (the default) or "proceed".
	OnFailure            OnFailure `json:"onFailure,omitempty"`
	MaxStopContinuations int       `json:"maxStopContinuations,omitempty"`
	MaxParallel          int       `json:"maxParallel,omitempty"`
	MaxOutputBytes       int       `json:"maxOutputBytes,omitempty"`
	MaxContextBytes      int       `json:"maxContextBytes,omitempty"`
	StderrSummaryBytes   int       `json:"stderrSummaryBytes,omitempty"`
	// ToolAliases adds to, or replaces, Claude Code's names of this harness's
	// tools: tool name to alias, "" for none.
	ToolAliases map[string]string `json:"toolAliases,omitempty"`
	// Bash is the bash program command lines run in; "" finds the installed one.
	Bash string `json:"bash,omitempty"`
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Validate refuses a configuration that would not guard as written.
func (c Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(Name+": "+format, args...)) }
	for i, s := range c.Sources {
		if !s.Dialect.Valid() {
			bad("sources[%d]: dialect %q is not %q or %q", i, s.Dialect, dialect.ClaudeCode, dialect.Codex)
		}
		if !filepath.IsAbs(s.Path) {
			bad("sources[%d]: path %q is not absolute", i, s.Path)
		}
		if s.Confine != "" && s.Confine != ConfineSession && s.Confine != ConfineNone {
			bad("sources[%d]: confine %q is not %q or %q", i, s.Confine, ConfineSession, ConfineNone)
		}
	}
	for i, t := range c.Trusted {
		if !filepath.IsAbs(t.Path) || !sha256Hex.MatchString(string(t.SHA256)) {
			bad("trusted[%d]: it needs an absolute path and a lower-case hexadecimal SHA-256", i)
		}
	}
	if c.OnFailure != "" && c.OnFailure != FailDeny && c.OnFailure != FailProceed {
		bad("onFailure %q is not %q or %q", c.OnFailure, FailDeny, FailProceed)
	}
	if min(c.MaxStopContinuations, c.MaxParallel, c.MaxOutputBytes, c.MaxContextBytes, c.StderrSummaryBytes) < 0 ||
		min(c.Timeouts.Default, c.Timeouts.Prompt, c.Timeouts.SessionStart) < 0 {
		bad("a limit is negative")
	}
	return errors.Join(errs...)
}

func (c Config) aliases() map[string]string {
	a := dialect.Aliases()
	maps.Copy(a, c.ToolAliases)
	return a
}

// confines reports whether a hook may run under its session's sandbox policy.
func (c Config) confines() bool {
	return c.DiscoverProject || slices.ContainsFunc(c.Sources, func(s Source) bool { return s.Confine != ConfineNone })
}

// Service is what x.hooks offers in the process.
type Service interface {
	// Sources lists the hook files read, with why one does not run.
	Sources() []SourceStatus
	// Trust approves the exact bytes of a discovered project file. It is an
	// owner's action, never a model's: it writes one entry to the writable
	// configuration layer.
	Trust(ctx context.Context, path string, digest Digest) error
	// Run runs one command as a hook runs.
	Run(ctx context.Context, c Command, stdin []byte, o RunOptions) (Output, time.Duration)
}

// Key is the service x.hooks provides.
var Key = cordis.NewServiceKey[Service](Name)

type service struct {
	*sources
	run   *Runner
	store func(ctx context.Context, trusted []Trusted) error
}

func (s *service) Sources() []SourceStatus { return s.status() }

func (s *service) Run(ctx context.Context, c Command, stdin []byte, o RunOptions) (Output, time.Duration) {
	if o.MaxOutput <= 0 {
		o.MaxOutput = s.config().MaxOutputBytes
	}
	return s.run.Run(ctx, c, stdin, o)
}

func (s *service) Trust(ctx context.Context, path string, digest Digest) error {
	// One reading for both checks: the file may change or go away meanwhile.
	all := s.status()
	i := slices.IndexFunc(all, func(st SourceStatus) bool { return st.Project && samePath(st.Path, path) })
	if i < 0 {
		return herr.Newf(CodeTrust, "%s is not a hook file of an open project", path)
	}
	if st := all[i]; digest == "" || st.Digest != digest {
		return herr.Newf(CodeTrust, "%s has other bytes than the approved ones (sha256 %s)", path, st.Digest)
	}
	trusted := slices.DeleteFunc(slices.Clone(s.config().Trusted), func(t Trusted) bool { return samePath(t.Path, path) })
	if err := s.store(ctx, append(trusted, Trusted{Path: filepath.Clean(path), SHA256: digest})); err != nil {
		return herr.Wrap(CodeTrust, err, "store the approval of "+path)
	}
	return nil
}

// storeTrusted writes the approvals through the live settings form, which is the
// one writer of the writable layer.
func storeTrusted(c *cordis.Context) func(context.Context, []Trusted) error {
	return func(ctx context.Context, trusted []Trusted) error {
		form, ok := settings.Key.Lookup(c)
		if !ok {
			return errors.New("this process has no writable settings")
		}
		state, err := form.Describe()
		if err != nil {
			return err
		}
		i := slices.IndexFunc(state.Entries, func(e settings.Entry) bool { return e.Name == Name })
		if i < 0 {
			return errors.New(Name + " has no settings entry")
		}
		value, err := json.Marshal(trusted)
		if err != nil {
			return err
		}
		return form.Apply(ctx, state.Revision, state.Entries[i].ID, "config.trusted", value).Err
	}
}

// Component is x.hooks: it runs the configured hook files at the nine points.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	registry, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	dirs, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	resolver, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	box, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	kept := newPolicies(resolver)
	svc := &service{
		sources: newSources(cfg, liveFacts(ctx, sessions, agents, dirs)),
		run: &Runner{
			Confine: func(ctx context.Context, id session.ID, argv []string) (sandbox.Launch, error) {
				p, err := kept.resolve(ctx, id)
				if err != nil {
					return sandbox.Launch{}, err
				}
				return box.Prepare(ctx, p, argv)
			},
			Shell: func(h shellexec.Host) (shellexec.Program, error) { return bash.Find(cfg.Bash, h) },
		},
		store: storeTrusted(ctx),
	}
	svc.transcript = transcripts(ctx, sessions)
	// A new approval takes effect in place; any other change restarts.
	if _, err := ctx.OnUpdate(func(resolved any, next func() error) error {
		to, ok := resolved.(Config)
		same := svc.config()
		same.Trusted = to.Trusted
		if !ok || !reflect.DeepEqual(same, to) || to.Validate() != nil {
			return next()
		}
		svc.configure(to)
		return nil
	}, false); err != nil {
		return err
	}
	choose := func(ctx context.Context, ev Event) []Hook {
		if cfg.confines() {
			kept.note(ctx, ev)
		}
		return svc.hooks(ctx, ev)
	}
	if err := Mount(ctx, Options{Runner: svc.run, Select: choose, Forget: kept.forget, Tools: registry, Sessions: sessions, Agents: agents,
		MaxParallel: cfg.MaxParallel, MaxContext: cfg.MaxContextBytes, StderrSummary: cfg.StderrSummaryBytes,
		MaxStopContinuations: cfg.MaxStopContinuations}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(tools.Key.Name(), session.Key.Name(), agent.Agents.Name(), workdir.Key.Name(),
	sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()))

// liveFacts reads what the payloads tell of the session.
func liveFacts(c *cordis.Context, sessions session.Service, agents Agents, dirs workdir.Lookup) func(context.Context, Event) (facts, error) {
	return func(ctx context.Context, ev Event) (f facts, err error) {
		if a, ok := agents.Get(ev.Session); ok {
			if sel, _, err := agent.CurrentModel(ctx, a); err == nil {
				f.model = sel.Model
				if f.model == "" {
					f.model = string(sel.Route)
				}
			}
		}
		if p, ok := permission.Key.Lookup(c); ok && ev.Point != SessionEnd {
			if name, err := p.Current(ctx, ev.Session); err == nil {
				f.permission = name
			}
		}
		if s, ok := sessions.Get(ev.Session); ok && ev.Point == Stop {
			f.last = lastAnswer(s)
		}
		at, err := dirs.Access(ev.Session)
		if err != nil {
			return f, err
		}
		if f.cwd, err = at.Path(); err != nil {
			return f, err
		}
		f.root, err = at.Root()
		return f, err
	}
}

// lastAnswer is the text of the last assistant message of s.
func lastAnswer(s session.Session) string {
	ms, err := s.History().Messages()
	if err != nil {
		return ""
	}
	for _, m := range slices.Backward(ms) {
		if m.Role() != vocab.RoleAssistant {
			continue
		}
		var texts []string
		for _, b := range m.Blocks() {
			if b.Text != nil {
				texts = append(texts, b.Text.Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

// Item is the x.hooks catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
