// Package cli is what x/forge's providers share (DH-D-XFORGE-4, C210): it runs
// a code host's own CLI under the time and output caps, turns how a run failed
// into a forge.Failure, and reads remote addresses.
//
// The harness holds no code-host credential (DH-ADR-XFORGE-2): the CLI signs in
// from its own store, and its environment is BuildEnv's, which drops every
// variable named like a credential, GH_TOKEN and GITLAB_TOKEN included, and
// every one that a configured secret reference names, GITHUB_PAT for example.
package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
)

// Config is a provider component's configuration; a zero field takes its default.
type Config struct {
	// Hosts are the hosts read, by default the family's public one. No other
	// host is ever contacted.
	Hosts []string `json:"hosts,omitempty"`
	// Timeout and MaxOutputBytes bound one run of the CLI; their defaults, 30s
	// and 8 MiB, are also the most they may be. MaxConcurrentRequests (4) bounds
	// the provider's runs open at once: status reads, branch lookups and sign-in
	// checks together.
	Timeout               time.Duration `json:"timeout,omitempty"`
	MaxOutputBytes        int           `json:"maxOutputBytes,omitempty"`
	MaxConcurrentRequests int           `json:"maxConcurrentRequests,omitempty"`
}

// The caps of one run.
const (
	maxTimeout     = 30 * time.Second
	maxOutputBytes = 8 << 20
)

// Tool is one family's CLI.
type Tool struct {
	Family forge.Family
	// Program is its bare name, looked up on PATH.
	Program string
	// Aliases maps a host name used only in SSH remotes to the host it serves.
	Aliases map[string]string
	// Drop are the variables, beside credentials, that would point the CLI at
	// another host or change its output; Set are the entries added.
	Drop, Set []string
}

// Component is the component name: it registers the provider New makes with the
// registry until it unloads.
func Component(name string, New func(Config, *egress.Service, subprocess.SecretNames) (forge.Provider, error)) *cordis.Component {
	return cordis.Define(name, func(ctx *cordis.Context, cfg Config) error {
		reg, err := forge.Key.Get(ctx)
		if err != nil {
			return err
		}
		eg, err := egress.Key.Get(ctx)
		if err != nil {
			return err
		}
		secrets, err := secret.Key.Get(ctx)
		if err != nil {
			return err
		}
		p, err := New(cfg, eg, secrets)
		if err != nil {
			return err
		}
		return reg.Register(ctx, p)
	}, cordis.WithInject(forge.Key.Name(), egress.Key.Name(), secret.Key.Name()))
}

// Client runs one Tool.
type Client struct {
	Tool
	Hosts   []string
	cfg     Config
	eg      *egress.Service
	secrets subprocess.SecretNames
	slots   chan struct{} // one is held by each run
}

var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

// New checks cfg, whose Hosts default to host. secrets names the variables that
// hold configured secrets; no value is resolved.
func New(t Tool, host string, cfg Config, eg *egress.Service, secrets subprocess.SecretNames) (*Client, error) {
	if cfg.Timeout < 0 || cfg.MaxOutputBytes < 0 || cfg.MaxConcurrentRequests < 0 {
		return nil, fmt.Errorf("x.forge.%s: a limit is negative", t.Family)
	}
	if cfg.Timeout > maxTimeout || cfg.MaxOutputBytes > maxOutputBytes {
		return nil, fmt.Errorf("x.forge.%s: timeout may be at most %s and maxOutputBytes at most %d", t.Family, maxTimeout, maxOutputBytes)
	}
	cfg.Timeout = cmp.Or(cfg.Timeout, maxTimeout)
	cfg.MaxOutputBytes = cmp.Or(cfg.MaxOutputBytes, maxOutputBytes)
	cfg.MaxConcurrentRequests = cmp.Or(cfg.MaxConcurrentRequests, 4)
	c := &Client{Tool: t, cfg: cfg, eg: eg, secrets: secrets, slots: make(chan struct{}, cfg.MaxConcurrentRequests)}
	for _, h := range cfg.Hosts {
		h = strings.ToLower(h)
		if !hostName.MatchString(h) {
			return nil, fmt.Errorf("x.forge.%s: %q is not a host name", t.Family, h)
		}
		c.Hosts = append(c.Hosts, h)
	}
	if len(c.Hosts) == 0 {
		c.Hosts = []string{host}
	}
	return c, nil
}

// Env is the environment the CLI is looked up and run in.
func (c *Client) Env() subprocess.Env {
	proxy, _ := c.eg.ChildEnv(egress.Trusted) // Trusted omits nothing, so it reports nothing
	return subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Deny: c.Drop, Secrets: c.secrets, Entries: c.Set, Managed: proxy})
}

// Run runs spec about host once fewer than MaxConcurrentRequests runs are open;
// a run that failed also gives its failure. Its time limit starts with the
// program. The CLI runs in an empty directory of its own, so no checkout's
// configuration redirects it.
func (c *Client) Run(ctx context.Context, host string, spec subprocess.Spec) (subprocess.Result, *forge.Failure) {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return subprocess.Result{}, unavailable("%s was not asked about %s: other requests were still running", c.Program, host)
	}
	dir, err := os.MkdirTemp("", "dsh-forge-")
	if err != nil {
		return subprocess.Result{}, unavailable("%s could not run: %v", c.Program, err)
	}
	defer func() { _ = os.RemoveAll(dir) }() // empty; one left behind holds nothing
	spec.Dir = dir
	r, err := subprocess.Run(ctx, spec, subprocess.RunOptions{Timeout: c.cfg.Timeout, MaxOutput: c.cfg.MaxOutputBytes})
	switch {
	case herr.Has(err, subprocess.ReasonOutputLimit):
		return r, &forge.Failure{Reason: forge.ReasonOutputTooLarge, Message: fmt.Sprintf("%s wrote more than %d bytes and was stopped", c.Program, c.cfg.MaxOutputBytes)}
	case herr.Has(err, subprocess.ReasonDeadline):
		return r, unavailable("%s did not answer about %s in time (limit %s)", c.Program, host, c.cfg.Timeout)
	case err != nil:
		return r, unavailable("%s could not run: %v", c.Program, err)
	case r.ExitCode != 0:
		return r, c.failure(host, r)
	}
	return r, nil
}

// State reads a change request's state from word, the host's name for it. An
// answer without a title or with a state not in known says nothing about the
// change request, so it is a failure and never a guess.
func (c *Client) State(title, word string, known map[string]forge.State) (forge.State, *forge.Failure) {
	s, ok := known[word]
	if !ok || title == "" {
		return "", unavailable("%s gave no status: title %t, state %.40q", c.Program, title != "", word)
	}
	return s, nil
}

// HeadLimit is the most change requests one branch lookup lists, newest first.
// The CLIs' own 30 is soon filled by forks that share a common branch name.
const HeadLimit = "100"

// Head is one change request a branch lookup listed.
type Head struct {
	Number int
	// Fork reports a head branch in another repository than the change request;
	// nil when the answer does not say.
	Fork *bool
}

// Refs are the change requests of heads whose branch is in repo itself: a fork's
// branch of the same name is another branch. An answer that is no list, or does
// not say where a head branch is, is a failure and never a guess.
func (c *Client) Refs(repo forge.Repository, heads []Head, isList bool) ([]forge.Ref, error) {
	if !isList || slices.ContainsFunc(heads, func(h Head) bool { return h.Number <= 0 || h.Fork == nil }) {
		return nil, unavailable("%s gave no list of change requests", c.Program).Err()
	}
	var refs []forge.Ref
	for _, h := range heads {
		if !*h.Fork {
			refs = append(refs, forge.Ref{Repository: repo, Number: h.Number})
		}
	}
	return refs, nil
}

// Missing is the failure of a CLI that Lookup did not find.
func (c *Client) Missing(err error) *forge.Failure {
	return unavailable("%s is not usable: %v", c.Program, err)
}

func unavailable(format string, a ...any) *forge.Failure {
	return &forge.Failure{Reason: forge.ReasonUnavailable, Message: fmt.Sprintf(format, a...)}
}

// causes are the CLIs' own words for the failures that have a reason, tried in
// order.
var causes = []struct {
	reason herr.Reason
	words  []string
}{
	{forge.ReasonRateLimited, []string{"rate limit", "429 too many", "http 429"}},
	{forge.ReasonUnauthenticated, []string{"auth login", "not logged in", "401 unauthorized", "http 401", "bad credentials", "no token"}},
	{forge.ReasonNotFound, []string{"could not resolve to a", "http 404", "not found"}},
}

// failure reads why a run failed from its standard error.
func (c *Client) failure(host string, r subprocess.Result) *forge.Failure {
	text := strings.TrimSpace(string(r.Stderr.Bytes))
	line, _, _ := strings.Cut(text, "\n")
	if rs := []rune(line); len(rs) > 300 {
		line = string(rs[:300])
	}
	f := unavailable("%s failed (exit %d): %s", c.Program, r.ExitCode, strings.TrimSpace(line))
	text = strings.ToLower(text)
	for _, k := range causes {
		if slices.ContainsFunc(k.words, func(w string) bool { return strings.Contains(text, w) }) {
			f.Reason = k.reason
			break
		}
	}
	if f.Reason == forge.ReasonUnauthenticated {
		f.SignIn = c.Program + " auth login --hostname " + host
	}
	return f
}

// Readiness is what an `auth status` run about host says.
func (c *Client) Readiness(host string, r subprocess.Result, f *forge.Failure) forge.Readiness {
	if f == nil {
		// glab has reported a missing sign-in with exit code 0.
		if f = c.failure(host, r); f.Reason != forge.ReasonUnauthenticated {
			return forge.Readiness{State: forge.Ready}
		}
	}
	if f.Reason == forge.ReasonUnauthenticated {
		return forge.Readiness{State: forge.Unauthenticated, SignIn: f.SignIn}
	}
	return forge.Readiness{State: forge.Unavailable, Reason: f.Message}
}

// Listed reports whether host may be contacted.
func (c *Client) Listed(host string) bool { return slices.Contains(c.Hosts, host) }

// Unlisted is the failure of a read about any other host.
func (c *Client) Unlisted(host string) *forge.Failure {
	return unavailable("host %q is not one x.forge.%s may contact", host, c.Family)
}

// Each reads refs side by side, as far as Run lets them; each gets an answer of
// its own, and one for an unlisted host starts no run.
func (c *Client) Each(ctx context.Context, refs []forge.Ref, read func(context.Context, forge.Ref) (forge.Snapshot, *forge.Failure)) map[forge.RefKey]forge.Result {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = make(map[forge.RefKey]forge.Result, len(refs))
	)
	for _, r := range refs {
		wg.Go(func() {
			var res forge.Result
			if c.Listed(r.Host) {
				res.Snapshot, res.Failure = read(ctx, r)
			} else {
				res.Failure = c.Unlisted(r.Host)
			}
			mu.Lock()
			defer mu.Unlock()
			out[r.Key()] = res
		})
	}
	wg.Wait()
	return out
}

// Decode reads the CLI's JSON answer into v.
func (c *Client) Decode(b []byte, v any) *forge.Failure {
	if err := json.Unmarshal(b, v); err != nil {
		return unavailable("the answer of %s is not the JSON expected: %v", c.Program, err)
	}
	return nil
}

var (
	// scp is Git's short SSH form, user@host:path.
	scp     = regexp.MustCompile(`^(?:[^@/:\s]+@)?([^@/:\s]+):([^/\s].*)$`)
	segment = regexp.MustCompile(`^[a-z0-9_.][a-z0-9_.-]*$`)
)

// Remote reads a Git remote's URL on a listed host: its host and the lower-case
// segments of its path. A user name or password in it is dropped.
func (c *Client) Remote(raw string) (host string, path []string, ok bool) {
	raw = strings.TrimSpace(raw)
	var rest string
	if m := scp.FindStringSubmatch(raw); m != nil && !strings.Contains(raw, "://") {
		host, rest = m[1], m[2]
	} else {
		u, err := url.Parse(raw)
		if err != nil {
			return "", nil, false
		}
		rest = u.Path
		switch u.Scheme {
		case "https", "http":
			host = webHost(u)
		case "ssh", "git", "git+ssh":
			host = u.Hostname() // the port is the SSH server's, not the site's
		default:
			return "", nil, false
		}
	}
	host = strings.ToLower(host)
	if to := c.Aliases[host]; to != "" {
		host = to
	}
	path, ok = segments(strings.TrimSuffix(strings.TrimRight(rest, "/"), ".git"))
	return host, path, ok && c.Listed(host)
}

// Page reads a web address on a listed host the same way; it may hold no user.
func (c *Client) Page(raw string) (host string, path []string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return "", nil, false
	}
	host = strings.ToLower(webHost(u))
	path, ok = segments(u.Path)
	return host, path, ok && c.Listed(host)
}

func webHost(u *url.URL) string {
	if p := u.Port(); p == "443" && u.Scheme == "https" || p == "80" && u.Scheme == "http" {
		return u.Hostname()
	}
	return u.Host
}

// segments splits path; code hosts ignore its case, so lower case is canonical.
func segments(path string) ([]string, bool) {
	segs := strings.Split(strings.ToLower(strings.Trim(path, "/")), "/")
	for _, s := range segs {
		if s != "-" && (!segment.MatchString(s) || strings.Trim(s, ".") == "") {
			return nil, false
		}
	}
	return segs, true
}
