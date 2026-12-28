// Package github reads GitHub pull requests through the user's own gh
// (DH-D-XFORGE-4, C210). It runs only reads of archtest.CodeHostReads.
package github

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
)

// Name is the component's catalogue name, Family the family it serves.
const (
	Name                = "x.forge.github"
	Family forge.Family = "github"
)

// Component is x.forge.github: it registers the provider with the registry.
var Component = cli.Component(Name, New)

type provider struct{ *cli.Client }

// New is the provider.
func New(cfg cli.Config, eg *egress.Service, secrets subprocess.SecretNames) (forge.Provider, error) {
	c, err := cli.New(cli.Tool{Family: Family, Program: "gh",
		Aliases: map[string]string{"ssh.github.com": "github.com"},
		Drop:    []string{"GH_HOST", "GH_REPO", "GH_DEBUG", "GH_FORCE_TTY", "CLICOLOR_FORCE"},
		Set:     []string{"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_TELEMETRY=false", "NO_COLOR=1"},
	}, "github.com", cfg, eg, secrets)
	if err != nil {
		return nil, err
	}
	return provider{c}, nil
}

func (p provider) Describe() forge.Description {
	return forge.Description{Family: Family, Label: "GitHub", Noun: forge.PullRequest, Hosts: p.Hosts}
}

func (p provider) RepositoryFromRemote(raw string) (forge.Repository, bool) {
	host, path, ok := p.Remote(raw)
	if !ok || len(path) != 2 {
		return forge.Repository{}, false
	}
	return forge.Repository{Family: Family, Host: host, Path: strings.Join(path, "/")}, true
}

// ChangeRequestFromURL reads a pull request's page or any page under it.
func (p provider) ChangeRequestFromURL(raw string) (forge.Ref, bool) {
	host, path, ok := p.Page(raw)
	if !ok || len(path) < 4 || path[2] != "pull" {
		return forge.Ref{}, false
	}
	n, err := strconv.Atoi(path[3])
	return forge.Ref{Repository: forge.Repository{Family: Family, Host: host, Path: path[0] + "/" + path[1]}, Number: n}, err == nil && n > 0
}

func (p provider) URL(r forge.Ref) string {
	return fmt.Sprintf("https://%s/%s/pull/%d", r.Host, r.Path, r.Number)
}

// gh runs one read. Its first two arguments are constant at every call, which
// harness-gate's surface check reads. It is a function, not a method: a method of a
// provider also has a compiler-made wrapper that nothing calls, whose arguments
// that check reads as not constant.
func gh(ctx context.Context, p provider, host string, args ...string) (subprocess.Result, *forge.Failure) {
	env := p.Env()
	path, err := subprocess.Lookup("gh", env)
	if err != nil {
		return subprocess.Result{}, p.Missing(err)
	}
	return p.Run(ctx, host, subprocess.Spec{Argv: append([]string{path}, args...), Env: env, Launch: sandbox.Trusted("forge provider CLI")})
}

func (p provider) Fetch(ctx context.Context, refs []forge.Ref) map[forge.RefKey]forge.Result {
	return p.Each(ctx, refs, func(ctx context.Context, r forge.Ref) (s forge.Snapshot, f *forge.Failure) {
		res, f := gh(ctx, p, r.Host, "pr", "view", p.URL(r), "--json",
			"title,state,isDraft,statusCheckRollup,reviewDecision,mergeable,additions,deletions,closingIssuesReferences")
		if f != nil {
			return s, f
		}
		var pr pull
		if f := p.Decode(res.Stdout.Bytes, &pr); f != nil {
			return s, f
		}
		state, f := p.State(pr.Title, pr.State, states)
		if f != nil {
			return s, f
		}
		if state == forge.StateOpen && pr.IsDraft {
			state = forge.StateDraft
		}
		return pr.snapshot(state, r.Path), nil
	})
}

func (p provider) FindByHead(ctx context.Context, repo forge.Repository, branch string) ([]forge.Ref, error) {
	if !p.Listed(repo.Host) {
		return nil, p.Unlisted(repo.Host).Err()
	}
	res, f := gh(ctx, p, repo.Host, "pr", "list", "--repo", repo.Host+"/"+repo.Path, "--head", branch, "--state", "all",
		"--limit", cli.HeadLimit, "--json", "number,isCrossRepository")
	if f != nil {
		return nil, f.Err()
	}
	var prs []struct {
		Number            int
		IsCrossRepository *bool
	}
	if f := p.Decode(res.Stdout.Bytes, &prs); f != nil {
		return nil, f.Err()
	}
	var heads []cli.Head
	for _, pr := range prs {
		heads = append(heads, cli.Head{Number: pr.Number, Fork: pr.IsCrossRepository})
	}
	return p.Refs(repo, heads, prs != nil)
}

// Readiness checks the active account only, and does not let gh rotate its
// token: a refresh cut off by the timeout can lose the user's sign-in. A gh too
// old for either flag has neither behaviour.
func (p provider) Readiness(ctx context.Context, host string) forge.Readiness {
	if !p.Listed(host) {
		return forge.Readiness{State: forge.Unavailable, Reason: p.Unlisted(host).Message}
	}
	res, f := gh(ctx, p, host, "auth", "status", "--hostname", host, "--active", "--no-refresh")
	if f != nil && strings.Contains(string(res.Stderr.Bytes), "unknown flag") {
		res, f = gh(ctx, p, host, "auth", "status", "--hostname", host)
	}
	return p.Client.Readiness(host, res, f)
}

// pull is the part of `gh pr view --json` read here.
type pull struct {
	Title, State, ReviewDecision, Mergeable string
	IsDraft                                 bool
	Additions, Deletions                    int
	// A check run has a Status and, once completed, a Conclusion; a commit
	// status has a State.
	StatusCheckRollup       []struct{ Status, Conclusion, State string }
	ClosingIssuesReferences []struct {
		Number     int
		Repository struct {
			Name  string
			Owner struct{ Login string }
		}
	}
}

var states = map[string]forge.State{"OPEN": forge.StateOpen, "CLOSED": forge.StateClosed, "MERGED": forge.StateMerged}

func (pr pull) snapshot(state forge.State, path string) forge.Snapshot {
	s := forge.Snapshot{Title: pr.Title, State: state, Checks: forge.ChecksNone, Review: forge.ReviewNone,
		Mergeability: forge.MergeUnknown, Additions: pr.Additions, Deletions: pr.Deletions}
	for _, c := range pr.StatusCheckRollup {
		result := c.State
		if result == "" && c.Status == "COMPLETED" {
			result = c.Conclusion
		}
		switch result {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			if s.Checks == forge.ChecksNone {
				s.Checks = forge.ChecksPassing
			}
		case "", "PENDING", "EXPECTED":
			if s.Checks != forge.ChecksFailing {
				s.Checks = forge.ChecksPending
			}
		default:
			s.Checks = forge.ChecksFailing
		}
	}
	switch pr.ReviewDecision {
	case "APPROVED":
		s.Review = forge.ReviewApproved
	case "CHANGES_REQUESTED":
		s.Review = forge.ReviewChangesRequested
	case "REVIEW_REQUIRED":
		s.Review = forge.ReviewRequired
	}
	switch pr.Mergeable {
	case "MERGEABLE":
		s.Mergeability = forge.MergeClean
	case "CONFLICTING":
		s.Mergeability = forge.MergeConflicting
	}
	for _, i := range pr.ClosingIssuesReferences {
		id := "#" + strconv.Itoa(i.Number)
		if repo := i.Repository.Owner.Login + "/" + i.Repository.Name; repo != "/" && !strings.EqualFold(repo, path) {
			id = repo + id
		}
		s.LinkedIssues = append(s.LinkedIssues, id)
	}
	return s
}
