// Package webhook starts sessions from verified deliveries of other services
// (DH-D-XHOOKS-4, C216, x-hooks-mods-terminal.md §6.2). An adapter such as
// x/webhook/github verifies a delivery and hands it to Runtime.Dispatch; a rule of
// the operator's configuration that matches it starts one ordinary, unattended
// session. Each delivery is recorded in the webhook.deliveries namespace before
// it is acknowledged, so a redelivery never starts a second session.
//
// The payload is text a stranger may control. It reaches a prompt only inside a
// block labelled as untrusted data, and no answerer is bound to the session, so
// it cannot ask its way to more access (DH-ADR-XHOOKS-5).
package webhook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
)

// Name is the component's catalogue name.
const Name = "x.webhook"

// The limits a zero field of Config takes.
const (
	DefaultMaxActive   = 4
	DefaultMaxPerHour  = 60
	DefaultDedupWindow = 72 * time.Hour
	DefaultRuleTimeout = 30 * time.Second
)

// readTimeout bounds how long a request to the ingress may take to arrive, its body
// included: a signature is checked over the whole body, so until then the sender is
// a stranger. GitHub itself gives a delivery up after 10 s. Only tests change it.
var readTimeout = 10 * time.Second

// Config is x.webhook's entry config. Zero limits take the defaults.
type Config struct {
	// Listen is the ingress: a listener of its own that serves the adapters'
	// routes and nothing else.
	Listen Listen `json:"listen"`
	Rules  []Rule `json:"rules,omitempty"`
	// AllowedPresets are the permission presets a rule may name; read-only and
	// workspace-write when empty.
	AllowedPresets []string `json:"allowedPresets,omitempty"`
	// MaxActive bounds the webhook sessions running at once; a further one is
	// recorded as failed (capacity).
	MaxActive int `json:"maxActive,omitempty"`
	// MaxPerHour bounds the deliveries that match a rule in any hour; a further one
	// is refused without a record, so it can be redelivered.
	MaxPerHour int `json:"maxPerHour,omitempty"`
	// DedupWindow is how long a delivery's record is kept.
	DedupWindow time.Duration `json:"dedupWindow,omitempty"`
	// RuleTimeout bounds one rule up to its session's first prompt.
	RuleTimeout time.Duration `json:"ruleTimeout,omitempty"`
}

// Listen is the ingress address. A bind that is not loopback needs TLS.
type Listen struct {
	// Addr is an IP literal with a port, such as 127.0.0.1:3081; required.
	Addr string     `json:"addr"`
	TLS  listen.TLS `json:"tls,omitzero"`
	// TrustedHosts are the public names a tunnel or proxy forwards in Host.
	TrustedHosts []string `json:"trustedHosts,omitempty"`
	// AllowedPeers are the addresses, besides loopback, that may connect: each an
	// IP literal or a CIDR prefix.
	AllowedPeers []string `json:"allowedPeers,omitempty"`
}

func (l Listen) config() (listen.Config, error) {
	ap, err := listen.ParseBind(l.Addr)
	if err != nil {
		return listen.Config{}, fmt.Errorf("listen.addr: %w", err)
	}
	port := ap.Port()
	return listen.Config{Bind: ap.Addr().String(), Port: &port, TLS: l.TLS, TrustedHosts: l.TrustedHosts, AllowedPeers: l.AllowedPeers, ReadTimeout: readTimeout, NoExchange: true}, nil
}

// Rule starts one session for a delivery it matches, unless a rule before it did
// or failed. Exactly one of Session and Command is set.
type Rule struct {
	ID string `json:"id"`
	// Kind and Source name the adapter and its configured source.
	Kind   string `json:"kind"`
	Source string `json:"source"`
	// Events are the event names matched, at least one.
	Events []string `json:"events"`
	// Where are conditions on the payload; all of them must hold.
	Where   []Condition `json:"where,omitempty"`
	Session *Session    `json:"session,omitempty"`
	// Command is a program and its arguments. It runs as the user, outside any
	// sandbox, with the delivery as JSON on standard input, and prints one session
	// request as JSON, or nothing. It needs the x.hooks component.
	Command []string `json:"command,omitempty"`
}

// Condition holds when the payload's value at Pointer equals one of In. A missing
// field does not hold.
type Condition struct {
	Pointer string `json:"pointer"`
	// In are strings, numbers or booleans.
	In Values `json:"in"`
}

// Values are JSON scalars whose numbers keep their text: a float64 would round an
// integer above 2^53 to its neighbour.
type Values []any

// UnmarshalJSON reads a JSON array.
func (v *Values) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode((*[]any)(v))
}

// Session is a session request.
type Session struct {
	// Workspace is a registered workspace: its folder's absolute path or its id.
	Workspace string `json:"workspace"`
	Title     string `json:"title,omitempty"`
	// Preset is the agent preset; "" is the default one.
	Preset string `json:"preset,omitempty"`
	// Permission is the permission preset, one of allowedPresets; "" is read-only.
	Permission string `json:"permission,omitempty"`
	// Model is the model route and model; empty is the launch's own selection.
	Model  agent.ModelSelection `json:"model,omitzero"`
	Prompt string               `json:"prompt"`
	// Include are payload pointers copied after the prompt as untrusted data; an
	// absent one fails the rule.
	Include []string `json:"include,omitempty"`
}

func (s Session) permission() string {
	if s.Permission == "" {
		return permission.PresetReadOnly
	}
	return s.Permission
}

// check validates s against the permission presets a rule may name.
func (s Session) check(allowed []string) error {
	var errs []error
	if strings.TrimSpace(s.Workspace) == "" {
		errs = append(errs, errors.New("a session needs a workspace"))
	}
	if strings.TrimSpace(s.Prompt) == "" {
		errs = append(errs, errors.New("a session needs a prompt"))
	}
	if p := s.permission(); !slices.Contains(allowed, p) {
		errs = append(errs, fmt.Errorf("%w: %q is none of %s", errPermission, p, strings.Join(allowed, ", ")))
	}
	for _, p := range s.Include {
		if _, err := steps(p); err != nil {
			errs = append(errs, fmt.Errorf("include: %w", err))
		}
	}
	return errors.Join(errs...)
}

var errPermission = errors.New("the permission preset is not in allowedPresets")

// word is a kind, source or rule id. It has no "/", which joins a record's key.
var word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidName reports whether s can name a kind or a source.
func ValidName(s string) bool { return word.MatchString(s) }

func (c Config) resolved() Config {
	if len(c.AllowedPresets) == 0 {
		c.AllowedPresets = []string{permission.PresetReadOnly, permission.PresetWorkspaceWrite}
	}
	if c.MaxActive == 0 {
		c.MaxActive = DefaultMaxActive
	}
	if c.MaxPerHour == 0 {
		c.MaxPerHour = DefaultMaxPerHour
	}
	if c.DedupWindow == 0 {
		c.DedupWindow = DefaultDedupWindow
	}
	if c.RuleTimeout == 0 {
		c.RuleTimeout = DefaultRuleTimeout
	}
	return c
}

// Validate refuses a configuration that could not run as written.
func (c Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(Name+": "+format, args...)) }
	if _, err := c.Listen.config(); err != nil {
		bad("%w", err)
	}
	if min(c.MaxActive, c.MaxPerHour) < 0 || min(c.DedupWindow, c.RuleTimeout) < 0 {
		bad("a limit is negative")
	}
	if c.DedupWindow != 0 && c.DedupWindow < time.Hour {
		bad("dedupWindow %s is shorter than the hour maxPerHour counts", c.DedupWindow)
	}
	allowed := c.resolved().AllowedPresets
	seen := map[string]bool{}
	for i, r := range c.Rules {
		at := fmt.Sprintf("rules[%d]", i)
		if !ValidName(r.ID) || !ValidName(r.Kind) || !ValidName(r.Source) {
			bad("%s: id, kind and source are 1 to 64 letters, digits, '.', '_' or '-'", at)
		}
		if seen[r.ID] {
			bad("%s: id %q is used twice", at, r.ID)
		}
		seen[r.ID] = true
		if len(r.Events) == 0 || slices.Contains(r.Events, "") {
			bad("%s: events names no event", at)
		}
		for j, w := range r.Where {
			if _, err := steps(w.Pointer); err != nil {
				bad("%s.where[%d]: %w", at, j, err)
			}
			if len(w.In) == 0 || slices.ContainsFunc(w.In, func(v any) bool { return !scalar(v) }) {
				bad("%s.where[%d]: in is a list of strings, numbers or booleans", at, j)
			}
		}
		switch {
		case (r.Session == nil) == (len(r.Command) == 0):
			bad("%s: exactly one of session and command is set", at)
		case r.Session != nil:
			if err := r.Session.check(allowed); err != nil {
				bad("%s.session: %w", at, err)
			}
		case r.Command[0] == "":
			bad("%s: command names no program", at)
		}
	}
	return errors.Join(errs...)
}
