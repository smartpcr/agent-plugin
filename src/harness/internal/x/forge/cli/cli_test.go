package cli_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
)

func client(t *testing.T, cfg cli.Config) *cli.Client {
	t.Helper()
	c, err := cli.New(cli.Tool{Family: "github", Program: "gh", Aliases: map[string]string{"ssh.github.com": "github.com"},
		Drop: []string{"GH_HOST"}, Set: []string{"NO_COLOR=1"}}, "github.com", cfg, egress.New(egress.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Each way a run fails has its reason; a number in the text is not taken for an
// HTTP status.
//
//dsh:test DH-T-XFORGE-8
func TestFailuresHaveTheirReason(t *testing.T) {
	stub := stubforge.Install(t)
	stub.UsePath(t)
	run := func(c *cli.Client) (subprocess.Result, *forge.Failure) {
		env := c.Env()
		path, err := subprocess.Lookup("gh", env)
		if err != nil {
			t.Fatal(err)
		}
		return c.Run(context.Background(), "github.com", subprocess.Spec{Argv: []string{path, "pr", "view"}, Env: env, Launch: sandbox.Trusted("cli test")})
	}
	c := client(t, cli.Config{})
	for _, tc := range []struct {
		stderr string
		want   herr.Reason
		signIn string
	}{
		{"GraphQL: API rate limit exceeded for user ID 1.", forge.ReasonRateLimited, ""},
		{"GET https://gitlab.com/api/v4/projects: 429 Too Many Requests", forge.ReasonRateLimited, ""},
		{"To get started with GitHub CLI, please run:  gh auth login", forge.ReasonUnauthenticated, "gh auth login --hostname github.com"},
		{"HTTP 401: Bad credentials (https://api.github.com/graphql)", forge.ReasonUnauthenticated, "gh auth login --hostname github.com"},
		{"GraphQL: Could not resolve to a PullRequest with the number of 401. (repository.pullRequest)", forge.ReasonNotFound, ""},
		{"404 Not Found", forge.ReasonNotFound, ""},
		{"error connecting to api.github.com\ncheck your internet connection" + strings.Repeat("x", 400), forge.ReasonUnavailable, ""},
		{strings.Repeat("é", 400), forge.ReasonUnavailable, ""},
	} {
		stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stderr: tc.stderr, Exit: 1})
		_, f := run(c)
		first, _, _ := strings.Cut(tc.stderr, "\n")
		if f == nil || f.Reason != tc.want || f.SignIn != tc.signIn || len([]rune(f.Message)) > 330 || !strings.Contains(f.Message, string([]rune(first)[:10])) {
			t.Errorf("%.60q: %+v, want %s", tc.stderr, f, tc.want)
		}
	}

	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Slow: time.Hour})
	if _, f := run(client(t, cli.Config{Timeout: time.Second})); f == nil || f.Reason != forge.ReasonUnavailable || !strings.Contains(f.Message, "in time") {
		t.Errorf("a run past its limit: %+v", f)
	}
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: "12345"})
	if _, f := run(client(t, cli.Config{MaxOutputBytes: 4})); f == nil || f.Reason != forge.ReasonOutputTooLarge {
		t.Errorf("a run past its cap: %+v", f)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, f := c.Run(ended, "github.com", subprocess.Spec{Argv: []string{os.Args[0]}, Launch: sandbox.Trusted("cli test")}); f == nil || f.Reason != forge.ReasonUnavailable {
		t.Errorf("a run that could not start: %+v", f)
	}
	if f := c.Decode([]byte("not JSON"), &struct{}{}); f == nil || f.Reason != forge.ReasonUnavailable {
		t.Errorf("an answer that is not JSON: %+v", f)
	}
}

// Every form of a Git remote names its host and path, without its user.
//
//dsh:test DH-T-XFORGE-9
func TestRemoteAndPageAddresses(t *testing.T) {
	c := client(t, cli.Config{Hosts: []string{"github.com", "Git.Example:8443"}})
	for raw, want := range map[string]string{
		"https://github.com/Owner/Repo.git":          "github.com owner/repo",
		"https://user:pass@github.com:443/o/r/":      "github.com o/r",
		"http://github.com:80/o/r":                   "github.com o/r",
		"https://git.example:8443/o/r":               "git.example:8443 o/r",
		"git@github.com:o/r.git":                     "github.com o/r",
		"github.com:o/r":                             "github.com o/r",
		"ssh://git@github.com:22/o/r.git":            "github.com o/r",
		"ssh://git@ssh.github.com:443/o/.github.git": "github.com o/.github",
		"git://github.com/o/r":                       "github.com o/r",
		"https://git.example/o/r":                    "",
		"git@evil.example:github.com/o/r":            "",
		"https://github.com.evil.example/o/r":        "",
		"https://github.com/o/../r":                  "",
		"https://github.com/o/-r":                    "",
		"https://github.com/o/r%20x":                 "",
		"file:///github.com/o/r":                     "",
		"C:\\src\\repo":                              "",
		"https://github.com/%zz":                     "",
		"":                                           "",
	} {
		host, path, ok := c.Remote(raw)
		if got := host + " " + strings.Join(path, "/"); ok != (want != "") || ok && got != want {
			t.Errorf("Remote(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for raw, want := range map[string]bool{
		"https://github.com/o/r/pull/7?x=1#y": true,
		"https://user@github.com/o/r/pull/7":  false,
		"ssh://github.com/o/r/pull/7":         false,
		"https://other.example/o/r/pull/7":    false,
		"https://github.com/%zz":              false,
	} {
		if _, path, ok := c.Page(raw); ok != want || ok && !slices.Equal(path, []string{"o", "r", "pull", "7"}) {
			t.Errorf("Page(%q) = %v, %v; want %v", raw, path, ok, want)
		}
	}
}

// At most MaxConcurrentRequests programs are open at once over status reads and
// other runs; a run that gives up waiting starts none, nor does an unlisted host.
//
//dsh:test DH-T-XFORGE-8
func TestRunsOfAllKindsShareOneBound(t *testing.T) {
	stub := stubforge.Install(t)
	stub.UsePath(t)
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Slow: time.Hour}, stubforge.Reply{Verb: "pr list", Slow: time.Hour})
	c := client(t, cli.Config{MaxConcurrentRequests: 2})
	run := func(ctx context.Context, verb string) *forge.Failure {
		env := c.Env()
		path, err := subprocess.Lookup("gh", env)
		if err != nil {
			t.Error(err)
			return nil
		}
		_, f := c.Run(ctx, "github.com", subprocess.Spec{Argv: []string{path, "pr", verb}, Env: env, Launch: sandbox.Trusted("cli test")})
		return f
	}
	refs := []forge.Ref{{Repository: forge.Repository{Host: "unlisted.example"}}}
	for n := range 4 {
		refs = append(refs, forge.Ref{Repository: forge.Repository{Host: "github.com"}, Number: n})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	var got map[forge.RefKey]forge.Result
	wg.Go(func() {
		got = c.Each(ctx, refs, func(ctx context.Context, _ forge.Ref) (forge.Snapshot, *forge.Failure) {
			return forge.Snapshot{}, run(ctx, "view")
		})
	})
	for range 4 {
		wg.Go(func() { run(ctx, "list") })
	}
	procwait.Until(ctx, t, func() bool { return len(stub.Calls()) >= 2 })
	soon, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if f := run(soon, "list"); f == nil || f.Reason != forge.ReasonUnavailable || !strings.Contains(f.Message, "still running") {
		t.Errorf("a run without a slot: %+v", f)
	}
	cancel()
	wg.Wait()
	if n := len(stub.Calls()); n != 2 {
		t.Errorf("%d programs ran, want 2", n)
	}
	if len(got) != 5 || got[refs[0].Key()].Failure == nil {
		t.Errorf("answers %+v", got)
	}

	// The slots are free again.
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr list"})
	for range 3 {
		if f := run(context.Background(), "list"); f != nil {
			t.Errorf("a run after the others ended: %+v", f)
		}
	}
}

func TestConfigIsChecked(t *testing.T) {
	for _, cfg := range []cli.Config{{Timeout: -1}, {MaxOutputBytes: -1}, {MaxConcurrentRequests: -1},
		{Timeout: 30*time.Second + 1}, {MaxOutputBytes: 8<<20 + 1}, {Hosts: []string{"https://github.com"}}, {Hosts: []string{"-x"}}, {Hosts: []string{""}}} {
		if _, err := cli.New(cli.Tool{Family: "github"}, "github.com", cfg, egress.New(egress.Config{}), nil); err == nil {
			t.Errorf("config %+v accepted", cfg)
		}
	}
	client(t, cli.Config{Timeout: 30 * time.Second, MaxOutputBytes: 8 << 20})
	client(t, cli.Config{Timeout: 1, MaxOutputBytes: 1, MaxConcurrentRequests: 1})
}
