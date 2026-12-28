// Package gitlab reads GitLab merge requests through the user's own glab
// (DH-D-XFORGE-4, C210). It runs only reads of archtest.CodeHostReads.
package gitlab

import (
	"context"
	"fmt"
	"slices"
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
	Name                = "x.forge.gitlab"
	Family forge.Family = "gitlab"
)

// Component is x.forge.gitlab: it registers the provider with the registry.
var Component = cli.Component(Name, New)

type provider struct{ *cli.Client }

// New is the provider.
func New(cfg cli.Config, eg *egress.Service, secrets subprocess.SecretNames) (forge.Provider, error) {
	c, err := cli.New(cli.Tool{Family: Family, Program: "glab",
		Aliases: map[string]string{"altssh.gitlab.com": "gitlab.com"},
		Drop:    []string{"GITLAB_HOST", "GITLAB_URI", "GITLAB_API_HOST", "GL_HOST", "GITLAB_REPO", "GITLAB_GROUP", "DEBUG", "CLICOLOR_FORCE"},
		Set:     []string{"NO_PROMPT=1", "GLAB_CHECK_UPDATE=false", "GLAB_SEND_TELEMETRY=false", "NO_COLOR=1"},
	}, "gitlab.com", cfg, eg, secrets)
	if err != nil {
		return nil, err
	}
	return provider{c}, nil
}

func (p provider) Describe() forge.Description {
	return forge.Description{Family: Family, Label: "GitLab", Noun: forge.MergeRequest, Hosts: p.Hosts}
}

// repository is a project's, whose path holds one group or more.
func repository(host string, path []string) (forge.Repository, bool) {
	return forge.Repository{Family: Family, Host: host, Path: strings.Join(path, "/")}, len(path) >= 2 && !slices.Contains(path, "-")
}

func (p provider) RepositoryFromRemote(raw string) (forge.Repository, bool) {
	host, path, ok := p.Remote(raw)
	if !ok {
		return forge.Repository{}, false
	}
	return repository(host, path)
}

// ChangeRequestFromURL reads a merge request's page or any page under it, with
// or without the "-" segment that older instances leave out.
func (p provider) ChangeRequestFromURL(raw string) (forge.Ref, bool) {
	host, path, ok := p.Page(raw)
	i := slices.Index(path, "merge_requests")
	if !ok || i < 0 || i+1 == len(path) {
		return forge.Ref{}, false
	}
	n, err := strconv.Atoi(path[i+1])
	project := path[:i]
	if i > 0 && project[i-1] == "-" {
		project = project[:i-1]
	}
	repo, ok := repository(host, project)
	return forge.Ref{Repository: repo, Number: n}, ok && err == nil && n > 0
}

func (p provider) URL(r forge.Ref) string {
	return fmt.Sprintf("%s/-/merge_requests/%d", project(r.Repository), r.Number)
}

func project(r forge.Repository) string { return "https://" + r.Host + "/" + r.Path }

// glab runs one read. Its first two arguments are constant at every call, which
// harness-gate's surface check reads. It is a function, not a method: a method of a
// provider also has a compiler-made wrapper that nothing calls, whose arguments
// that check reads as not constant.
func glab(ctx context.Context, p provider, host string, args ...string) (subprocess.Result, *forge.Failure) {
	env := p.Env()
	path, err := subprocess.Lookup("glab", env)
	if err != nil {
		return subprocess.Result{}, p.Missing(err)
	}
	return p.Run(ctx, host, subprocess.Spec{Argv: append([]string{path}, args...), Env: env, Launch: sandbox.Trusted("forge provider CLI")})
}

func (p provider) Fetch(ctx context.Context, refs []forge.Ref) map[forge.RefKey]forge.Result {
	return p.Each(ctx, refs, func(ctx context.Context, r forge.Ref) (s forge.Snapshot, f *forge.Failure) {
		res, f := glab(ctx, p, r.Host, "mr", "view", strconv.Itoa(r.Number), "-R", project(r.Repository), "-F", "json")
		if f != nil {
			return s, f
		}
		var mr merge
		if f := p.Decode(res.Stdout.Bytes, &mr); f != nil {
			return s, f
		}
		state, f := p.State(mr.Title, mr.State, states)
		if f != nil {
			return s, f
		}
		if state == forge.StateOpen && mr.Draft {
			state = forge.StateDraft
		}
		return mr.snapshot(state), nil
	})
}

func (p provider) FindByHead(ctx context.Context, repo forge.Repository, branch string) ([]forge.Ref, error) {
	if !p.Listed(repo.Host) {
		return nil, p.Unlisted(repo.Host).Err()
	}
	res, f := glab(ctx, p, repo.Host, "mr", "list", "-R", project(repo), "--source-branch", branch, "--all",
		"--per-page", cli.HeadLimit, "-F", "json")
	if f != nil {
		return nil, f.Err()
	}
	var mrs []struct {
		IID    int
		Source int `json:"source_project_id"` // null once the fork is deleted
		Target int `json:"target_project_id"`
	}
	if f := p.Decode(res.Stdout.Bytes, &mrs); f != nil {
		return nil, f.Err()
	}
	var heads []cli.Head
	for _, mr := range mrs {
		h := cli.Head{Number: mr.IID}
		if mr.Target > 0 {
			fork := mr.Source != mr.Target
			h.Fork = &fork
		}
		heads = append(heads, h)
	}
	return p.Refs(repo, heads, mrs != nil)
}

func (p provider) Readiness(ctx context.Context, host string) forge.Readiness {
	if !p.Listed(host) {
		return forge.Readiness{State: forge.Unavailable, Reason: p.Unlisted(host).Message}
	}
	res, f := glab(ctx, p, host, "auth", "status", "--hostname", host)
	return p.Client.Readiness(host, res, f)
}

type pipeline struct{ Status string }

// merge is the part of `glab mr view -F json`, GitLab's own merge request, read
// here. It counts no lines and no threads, so the snapshot has neither.
type merge struct {
	Title, State   string
	Draft          bool
	HasConflicts   bool      `json:"has_conflicts"`
	MergeStatus    string    `json:"merge_status"`
	DetailedStatus string    `json:"detailed_merge_status"`
	HeadPipeline   *pipeline `json:"head_pipeline"`
	Pipeline       *pipeline
}

// states are GitLab's; a locked merge request is one being merged.
var states = map[string]forge.State{"opened": forge.StateOpen, "locked": forge.StateOpen, "closed": forge.StateClosed, "merged": forge.StateMerged}

func (mr merge) snapshot(state forge.State) forge.Snapshot {
	s := forge.Snapshot{Title: mr.Title, State: state, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeClean}
	run := mr.HeadPipeline
	if run == nil {
		run = mr.Pipeline
	}
	if run != nil {
		switch run.Status {
		case "success":
			s.Checks = forge.ChecksPassing
		case "failed", "canceled":
			s.Checks = forge.ChecksFailing
		case "skipped", "manual": // nothing ran, or nothing will until a person starts it
		default:
			s.Checks = forge.ChecksPending
		}
	}
	switch mr.DetailedStatus {
	case "not_approved":
		s.Review = forge.ReviewRequired
	case "requested_changes":
		s.Review = forge.ReviewChangesRequested
	}
	switch {
	case mr.HasConflicts, mr.DetailedStatus == "conflict", mr.DetailedStatus == "broken_status":
		s.Mergeability = forge.MergeConflicting
	case slices.Contains([]string{"unchecked", "checking", "preparing", "approvals_syncing"}, mr.DetailedStatus),
		mr.DetailedStatus == "" && mr.MergeStatus != "can_be_merged" && mr.MergeStatus != "cannot_be_merged":
		s.Mergeability = forge.MergeUnknown
	case mr.DetailedStatus == "" && mr.MergeStatus == "cannot_be_merged":
		s.Mergeability = forge.MergeConflicting
	}
	return s
}
