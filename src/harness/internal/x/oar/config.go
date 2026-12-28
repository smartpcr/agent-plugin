package oar

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
)

// MaxDurationCap is the longest a run may last, and what it has when its instance
// sets no shorter time. A run always has one: OAR may swallow a native request,
// which would hang it.
const MaxDurationCap = time.Hour

// Config is one named OAR instance (UP-CFG-dsh-subagent-oar): one runtime and
// everything about how it is started. The model cannot change any of it.
type Config struct {
	// Name is the provider name a delegation target's runner names; "oar" when
	// empty.
	Name string `json:"name,omitempty"`
	// Runtime is the OAR runtime id, such as claude or codex; required. Only
	// those two were ever tested.
	Runtime string `json:"runtime"`
	// Node is the absolute path of Node.js 24 or later; "" finds node on the
	// PATH of the child's environment.
	Node string `json:"node,omitempty"`
	// Package is the absolute directory of the installed @botiverse/oar; "" looks
	// in the global packages beside Node.
	Package string `json:"package,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	// LaunchArgs are passed to the native agent. They must select its permission
	// mode (claude: --permission-mode; codex: -c sandbox_mode=...) unless
	// AllowPermissionBypass is set, because OAR's own default skips every check.
	LaunchArgs []string `json:"launchArgs,omitempty"`
	// AllowPermissionBypass lets the native agent run with no permission checks.
	AllowPermissionBypass bool `json:"allowPermissionBypass,omitempty"`
	// Env is laid over the scrubbed host environment; null removes a name.
	Env map[string]*string `json:"env,omitempty"`
	// MaxDuration ends a run that has not finished, its start included: 1 h, which
	// is also the most it may be.
	MaxDuration time.Duration `json:"maxDuration,omitempty"`
	// StopGrace is the stop ladder's wait after each step (2 s).
	StopGrace time.Duration `json:"stopGrace,omitempty"`
}

type configJSON Config

// MarshalJSON writes each duration as its text, such as "4h".
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON reads each duration from its text; a number there is refused.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	envNamePattern = regexp.MustCompile(`^[^=\x00]+$`)
)

// validate fills the defaults of c and refuses what cannot run.
func (c *Config) validate() error {
	if c.Name == "" {
		c.Name = "oar"
	}
	if c.MaxDuration == 0 {
		c.MaxDuration = MaxDurationCap
	}
	switch {
	case !namePattern.MatchString(c.Name):
		return fmt.Errorf("oar: name %q is not a provider name", c.Name)
	case !namePattern.MatchString(c.Runtime):
		return fmt.Errorf("oar: runtime %q is not a runtime id, such as claude or codex", c.Runtime)
	case c.MaxDuration < 0 || c.StopGrace < 0:
		return errors.New("oar: maxDuration and stopGrace must not be negative")
	case c.MaxDuration > MaxDurationCap:
		return fmt.Errorf("oar: maxDuration %s is longer than the cap of %s", c.MaxDuration, MaxDurationCap)
	case c.Node != "" && !filepath.IsAbs(c.Node):
		return fmt.Errorf("oar: node %q is not an absolute path", c.Node)
	case c.Package != "" && !filepath.IsAbs(c.Package):
		return fmt.Errorf("oar: package %q is not an absolute path", c.Package)
	}
	for name, v := range c.Env {
		if !envNamePattern.MatchString(name) || v != nil && strings.ContainsRune(*v, 0) {
			return fmt.Errorf("oar: env has a name or value no environment can hold (%q)", name)
		}
	}
	p := postureOf(c.Runtime, c.LaunchArgs)
	if p == postureOpen && !c.AllowPermissionBypass {
		return fmt.Errorf("oar: the launchArgs of runtime %s do not restrict it, and OAR then skips every permission check: "+
			"select a permission mode (claude: --permission-mode dontAsk; codex: -c sandbox_mode=workspace-write) or set allowPermissionBypass: true", c.Runtime)
	}
	return nil
}

// posture is how far launch arguments restrict the native agent.
type posture int

const (
	// postureOpen: nothing known restricts it.
	postureOpen posture = iota
	postureRestricted
	// postureReadOnly: it may not change files.
	postureReadOnly
)

// selector is how one runtime's native permission mode is chosen: by flags,
// whose value names the mode, or key=mode when key is set.
type selector struct {
	flags []string
	key   string
	modes map[string]posture
}

// postures is the table of DH-LIB-OAR-R1. A runtime without an entry has no
// known restriction, so it needs allowPermissionBypass.
var postures = map[string]selector{
	"claude": {flags: []string{"--permission-mode"}, modes: map[string]posture{
		"default": postureRestricted, "dontAsk": postureRestricted, "acceptEdits": postureRestricted, "auto": postureRestricted, "plan": postureReadOnly}},
	"codex": {flags: []string{"-c", "--config"}, key: "sandbox_mode", modes: map[string]posture{
		"workspace-write": postureRestricted, "read-only": postureReadOnly}},
}

// bypassFlags turn a native agent's checks off, or name its sandbox a second way
// that would compete with the table's, so none of them counts as a restriction.
var bypassFlags = []string{"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions",
	"--dangerously-bypass-approvals-and-sandbox", "--full-auto", "--yolo", "--sandbox", "-s"}

// postureOf reads args for runtime. The weakest selection wins, so a later or
// repeated flag cannot widen what an earlier one restricted.
func postureOf(runtime string, args []string) posture {
	sel, found := postures[runtime], postureOpen
	for i := 0; i < len(args); i++ {
		flag, value, joined := strings.Cut(args[i], "=")
		// A short flag may have its value attached, as in -sdanger-full-access.
		if slices.ContainsFunc(bypassFlags, func(f string) bool { return f == flag || len(f) == 2 && strings.HasPrefix(args[i], f) }) {
			return postureOpen
		}
		if !slices.Contains(sel.flags, flag) {
			// -csandbox_mode=x is the attached form of a short flag.
			short := slices.IndexFunc(sel.flags, func(f string) bool { return len(f) == 2 && strings.HasPrefix(args[i], f) })
			if short < 0 {
				continue
			}
			value, joined = args[i][2:], true
		}
		if !joined {
			if i++; i == len(args) {
				return postureOpen
			}
			value = args[i]
		}
		if sel.key != "" {
			k, v, _ := strings.Cut(value, "=")
			if strings.TrimSpace(k) != sel.key {
				continue
			}
			value = strings.Trim(strings.TrimSpace(v), `"'`)
		}
		p := sel.modes[value]
		if p == postureOpen {
			return postureOpen
		}
		if found == postureOpen || p < found {
			found = p
		}
	}
	return found
}
