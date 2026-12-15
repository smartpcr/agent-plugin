// Package cliaccount holds vendor command-line tools that compiled-in
// registrants register (DH-D-CONNECT-9). For each registration it:
//   - tells the model the tool's absolute path, rendered for a shell dialect;
//   - runs its account commands one at a time, through the host starter,
//     under a deadline and a stdout cap;
//   - offers only links whose host matches the registration's patterns;
//   - hints at the absolute path after a bare-name command the shell could
//     not find.
package cliaccount

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
)

// Error codes.
const (
	// ReasonBadRegistration: a name, path or host pattern is invalid, or the
	// name is taken.
	ReasonBadRegistration herr.Reason = "connector/bad-registration"
	// ReasonUnknownCLI: no registration has the name.
	ReasonUnknownCLI herr.Reason = "connector/unknown-cli"
	// ReasonTimeout: an account command passed its deadline and was stopped.
	ReasonTimeout herr.Reason = "connector/command-timeout"
	// ReasonOutputTooLarge: an account command wrote more than its stdout cap.
	ReasonOutputTooLarge herr.Reason = "connector/output-too-large"
	// ReasonCommandFailed: an account command failed.
	ReasonCommandFailed herr.Reason = "connector/command-failed"
	// ReasonTreeSurvivors: an account command's process tree was not
	// confirmed gone, so no other command of the CLI starts until it is.
	ReasonTreeSurvivors herr.Reason = "connector/tree-survivors"
)

// Unconfirmed is a Runner's error when the command's process tree was not
// confirmed gone after it ended; Retry stops the tree again.
type Unconfirmed struct {
	Err   error
	Retry func(context.Context) error
}

func (u *Unconfirmed) Error() string { return "process tree not confirmed gone: " + u.Err.Error() }
func (u *Unconfirmed) Unwrap() error { return u.Err }

// Limits of an account command (connector.cli); a zero field is the default.
type Limits struct {
	CommandTimeout     time.Duration `json:"commandTimeout,omitempty"`
	InteractiveTimeout time.Duration `json:"interactiveTimeout,omitempty"`
	MaxStdoutBytes     int64         `json:"maxStdoutBytes,omitempty"`
}

// Defaults of connector.cli.
var Defaults = Limits{CommandTimeout: 30 * time.Second, InteractiveTimeout: 10 * time.Minute, MaxStdoutBytes: 1 << 20}

func (l Limits) or(d Limits) Limits {
	return Limits{cmp.Or(l.CommandTimeout, d.CommandTimeout), cmp.Or(l.InteractiveTimeout, d.InteractiveTimeout),
		cmp.Or(l.MaxStdoutBytes, d.MaxStdoutBytes)}
}

// Registration is one vendor CLI.
type Registration struct {
	Name string
	// Path is the tool's absolute path.
	Path string
	// Hosts are the host patterns of the links the tool may offer: an exact
	// host, or "*." and a domain for any host under it.
	Hosts []string
	// WriteRoots are the absolute directories the tool may write, such as its
	// own sign-in store; everything else is read-only to it.
	WriteRoots []string
	// Limits override the service's for this registration.
	Limits Limits
}

// Command is one account command: the tool's path and arguments, and the
// directories it may write.
type Command struct {
	Argv       []string
	WriteRoots []string
}

// Runner starts c through the host starter, writes its stdout to stdout, and
// returns when it exits or ctx ends.
type Runner func(ctx context.Context, c Command, stdout io.Writer) error

// Service is cliaccount.Key.
type Service struct {
	limits Limits
	run    Runner

	mu   sync.Mutex
	regs map[string]*reg
}

type reg struct {
	Registration
	op chan struct{} // one account operation at a time; a waiter can give up
	// cleanup, read and written only while holding op, stops a previous
	// command's tree that was not confirmed gone.
	cleanup  func(context.Context) error
	mu       sync.Mutex
	lastFail string
}

// New is a Service with the configured limits over run.
func New(l Limits, run Runner) *Service {
	return &Service{limits: l.or(Defaults), run: run, regs: map[string]*reg{}}
}

var cliName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var hostPattern = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// Register adds r.
func (s *Service) Register(r Registration) error {
	if !cliName.MatchString(r.Name) {
		return herr.Newf(ReasonBadRegistration, "CLI name %q is not lower-case letters, digits and -", r.Name)
	}
	if !filepath.IsAbs(r.Path) {
		return herr.Newf(ReasonBadRegistration, "CLI %s: path %q is not absolute", r.Name, r.Path)
	}
	for _, h := range r.Hosts {
		if !hostPattern.MatchString(h) {
			return herr.Newf(ReasonBadRegistration, "CLI %s: host pattern %q is not a host or *.domain", r.Name, h)
		}
	}
	for _, w := range r.WriteRoots {
		if !filepath.IsAbs(w) {
			return herr.Newf(ReasonBadRegistration, "CLI %s: write root %q is not absolute", r.Name, w)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.regs[r.Name]; ok {
		return herr.Newf(ReasonBadRegistration, "CLI %s is registered twice", r.Name)
	}
	r.Limits = r.Limits.or(s.limits)
	s.regs[r.Name] = &reg{Registration: r, op: make(chan struct{}, 1)}
	return nil
}

func (s *Service) get(name string) (*reg, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.regs[name]
	if !ok {
		return nil, herr.Newf(ReasonUnknownCLI, "no CLI is registered as %q", name)
	}
	return r, nil
}

// Run runs one account command of CLI name, waiting for any other of the same
// CLI to end first. An interactive command (a sign-in) has the longer
// deadline. It returns the command's stdout.
func (s *Service) Run(ctx context.Context, name string, args []string, interactive bool) ([]byte, error) {
	r, err := s.get(name)
	if err != nil {
		return nil, err
	}
	// A command waiting for another of the same CLI gives up when ctx ends.
	select {
	case r.op <- struct{}{}:
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	defer func() { <-r.op }()
	if r.cleanup != nil {
		if err := r.cleanup(ctx); err != nil {
			err = herr.Newf(ReasonTreeSurvivors, "CLI %s: an earlier command's process tree is still not confirmed gone: %v", name, err)
			r.setFail(err)
			return nil, err
		}
		r.cleanup = nil
	}
	d := r.Limits.CommandTimeout
	if interactive {
		d = r.Limits.InteractiveTimeout
	}
	ctx, cancel := context.WithTimeoutCause(ctx, d, errDeadline)
	defer cancel()
	out := &capped{max: r.Limits.MaxStdoutBytes, cancel: cancel}
	err = s.run(ctx, Command{Argv: append([]string{r.Path}, args...), WriteRoots: r.WriteRoots}, out)
	var u *Unconfirmed
	switch {
	case errors.As(err, &u):
		r.cleanup = u.Retry
		err = herr.Newf(ReasonTreeSurvivors, "CLI %s: its process tree is not confirmed gone: %v", name, u.Err)
	case out.over:
		err = herr.Newf(ReasonOutputTooLarge, "CLI %s wrote more than %d bytes", name, r.Limits.MaxStdoutBytes)
	case errors.Is(context.Cause(ctx), errDeadline):
		err = herr.Newf(ReasonTimeout, "CLI %s did not finish within %s", name, d)
	case err != nil && herr.Kind(err) == "":
		err = herr.Newf(ReasonCommandFailed, "CLI %s failed: %v", name, err)
	}
	r.setFail(err)
	if err != nil {
		return nil, err
	}
	return out.buf, nil
}

func (r *reg) setFail(err error) {
	r.mu.Lock()
	r.lastFail = string(herr.Kind(err))
	r.mu.Unlock()
}

var errDeadline = errors.New("deadline")

// capped keeps at most max bytes and stops the command at the first byte
// over.
type capped struct {
	max    int64
	buf    []byte
	over   bool
	cancel func()
}

func (c *capped) Write(p []byte) (int, error) {
	if int64(len(c.buf)+len(p)) > c.max {
		c.over = true
		c.cancel()
		return 0, herr.New(ReasonOutputTooLarge, "stdout cap reached")
	}
	c.buf = append(c.buf, p...)
	return len(p), nil
}

// Links keeps the links whose host matches one of CLI name's patterns.
func (s *Service) Links(name string, links []string) ([]string, error) {
	r, err := s.get(name)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range links {
		u, err := url.Parse(l)
		if err != nil || u.Scheme != "https" {
			continue
		}
		if host := strings.ToLower(u.Hostname()); slices.ContainsFunc(r.Hosts, func(p string) bool { return matchHost(p, host) }) {
			out = append(out, l)
		}
	}
	return out, nil
}

func matchHost(pattern, host string) bool {
	if d, ok := strings.CutPrefix(pattern, "*."); ok {
		return strings.HasSuffix(host, "."+d)
	}
	return host == pattern
}

// PathText is the runtime-context line that tells the model how to call CLI
// name in the shell dialect d.
func (s *Service) PathText(name string, d shellexec.Dialect) (string, error) {
	r, err := s.get(name)
	if err != nil {
		return "", err
	}
	return pathText(r.Registration, d), nil
}

func pathText(r Registration, d shellexec.Dialect) string {
	call := "'" + strings.ReplaceAll(r.Path, "'", `'\''`) + "'"
	if d == shellexec.Pwsh {
		call = "& '" + strings.ReplaceAll(r.Path, "'", "''") + "'"
	}
	return fmt.Sprintf("In %s, the %s CLI is installed; run it as %s.", d, r.Name, call)
}

// RuntimeText is the runtime context of the registered CLIs: for each, sorted
// by name, its PathText in each of dialects, the shells the agent's tools
// provide. It is "" when either is empty.
func (s *Service) RuntimeText(dialects []shellexec.Dialect) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines []string
	for _, n := range slices.Sorted(maps.Keys(s.regs)) {
		for _, d := range dialects {
			lines = append(lines, pathText(s.regs[n].Registration, d))
		}
	}
	return strings.Join(lines, "\n")
}

// Hint is the note added after a shell command in dialect d that called a
// registered CLI by its bare name (its registration name or its file name)
// and that the shell could not find (notFound); "" otherwise, so a CLI that
// ran and failed gets no claim that it is missing.
func (s *Service) Hint(d shellexec.Dialect, command string, exitCode int, stderr string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 || !notFound(d, fields[0], exitCode, stderr) {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.regs {
		base := filepath.Base(r.Path)
		if fields[0] == r.Name || fields[0] == base || fields[0] == strings.TrimSuffix(base, filepath.Ext(base)) {
			return fmt.Sprintf("%s is not on PATH; call it by its absolute path %s.", r.Name, r.Path)
		}
	}
	return ""
}

// notFound says whether a dialect-d command failed because the shell found
// no program called name: bash exits 127 with "name: command not found";
// pwsh fails with a CommandNotFoundException, "The term 'name' is not
// recognized as ...".
func notFound(d shellexec.Dialect, name string, exitCode int, stderr string) bool {
	if exitCode == 0 {
		return false
	}
	switch d {
	case shellexec.Bash:
		return exitCode == 127 && strings.Contains(stderr, name+": ")
	case shellexec.Pwsh:
		return strings.Contains(stderr, "'"+name+"'") &&
			(strings.Contains(stderr, "CommandNotFoundException") || strings.Contains(stderr, "is not recognized as"))
	}
	return false
}

// Accounts is one view per registration: Failed with the last operation's
// error code, else Connected.
func (s *Service) Accounts(context.Context) []connector.AccountView {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []connector.AccountView
	for _, r := range s.regs {
		r.mu.Lock()
		v := connector.AccountView{Connector: r.Name, Kind: connector.CLIAccount, Phase: connector.Connected,
			Actions: []connector.Action{connector.Link, connector.Unlink}}
		if r.lastFail != "" {
			v.Phase, v.Problem = connector.Failed, r.lastFail
		}
		r.mu.Unlock()
		out = append(out, v)
	}
	return out
}
