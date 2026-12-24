package gitlab_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/forgetest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/gitlab"
)

var bg = context.Background()

func ref(n int) forge.Ref {
	return forge.Ref{Repository: forge.Repository{Family: gitlab.Family, Host: "gitlab.com", Path: "g/sub/p"}, Number: n}
}

func mount(t *testing.T, cfg cli.Config) (*stubforge.Stub, forge.Service) {
	t.Helper()
	stub := stubforge.Install(t)
	stub.UsePath(t)
	return stub, forgetest.Mount(t, gitlab.Component, cfg)
}

// 9 MiB from glab passes the default 8 MiB cap: the read fails with its own
// reason and the CLI, which would stay running, is gone.
//
//dsh:test DH-T-XFORGE-8
func TestOutputCapEnforced(t *testing.T) {
	stub, svc := mount(t, cli.Config{})
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Flood: 9 << 20})
	if err := svc.Refresh(bg, ref(7)); !herr.Has(err, forge.ReasonOutputTooLarge) {
		t.Fatalf("Refresh = %v, want %s", err, forge.ReasonOutputTooLarge)
	}
	if u, ok := svc.Latest(ref(7)); !ok || u.Snapshot != nil || u.Failure == nil || u.Failure.Reason != forge.ReasonOutputTooLarge {
		t.Errorf("Latest = %+v, %v", u, ok)
	}
	calls := stub.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls %+v, want one", calls)
	}
	procwait.Until(bg, t, func() bool { return subprocesstest.Exited(calls[0].PID) })
}

func TestStatusFieldsMapToTheSnapshot(t *testing.T) {
	for _, name := range []string{"GITLAB_TOKEN", "GITLAB_HOST", "GITLAB_API_HOST"} {
		t.Setenv(name, "canary")
	}
	stub, svc := mount(t, cli.Config{})
	for i, c := range []struct {
		json string
		want forge.Snapshot
	}{
		{`{"title":"Add x","state":"opened","detailed_merge_status":"mergeable","head_pipeline":{"status":"success"},"pipeline":{"status":"failed"}}`,
			forge.Snapshot{Title: "Add x", State: forge.StateOpen, Checks: forge.ChecksPassing, Review: forge.ReviewNone, Mergeability: forge.MergeClean}},
		{`{"state":"opened","draft":true,"detailed_merge_status":"not_approved","pipeline":{"status":"running"}}`,
			forge.Snapshot{State: forge.StateDraft, Checks: forge.ChecksPending, Review: forge.ReviewRequired, Mergeability: forge.MergeClean}},
		{`{"state":"closed","has_conflicts":true,"detailed_merge_status":"requested_changes","head_pipeline":{"status":"failed"}}`,
			forge.Snapshot{State: forge.StateClosed, Checks: forge.ChecksFailing, Review: forge.ReviewChangesRequested, Mergeability: forge.MergeConflicting}},
		{`{"state":"merged","detailed_merge_status":"checking","head_pipeline":{"status":"manual"}}`,
			forge.Snapshot{State: forge.StateMerged, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeUnknown}},
		{`{"state":"opened","merge_status":"unchecked"}`,
			forge.Snapshot{State: forge.StateOpen, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeUnknown}},
		{`{"state":"opened","merge_status":"cannot_be_merged"}`,
			forge.Snapshot{State: forge.StateOpen, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeConflicting}},
	} {
		stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Contains: "https://gitlab.com/g/sub/p", Stdout: c.json})
		err := svc.Refresh(bg, ref(i+1))
		if u, _ := svc.Latest(ref(i + 1)); err != nil || u.Snapshot == nil || !reflect.DeepEqual(*u.Snapshot, c.want) {
			t.Errorf("%s\n= %+v, %v; want %+v", c.json, u.Snapshot, err, c.want)
		}
	}
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Stdout: "oops"})
	if err := svc.Refresh(bg, ref(9)); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("an answer that is not JSON = %v", err)
	}
	for _, c := range stub.Calls() {
		if c.Refused || slices.ContainsFunc(c.Env, func(n string) bool { return strings.HasPrefix(n, "GITLAB_") }) {
			t.Errorf("glab %v (refused %v) was given %v", c.Args, c.Refused, c.Env)
		}
	}
}

// One slow merge request fails alone.
func TestASlowMergeRequestFailsAlone(t *testing.T) {
	stub := stubforge.Install(t)
	stub.UsePath(t)
	p, err := gitlab.New(cli.Config{Timeout: 10 * time.Second}, egress.New(egress.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Contains: "slow", Slow: time.Hour}, stubforge.Reply{Verb: "mr view", Stdout: `{"state":"merged"}`})
	slow := ref(1)
	slow.Path = "g/slow"
	got := p.Fetch(bg, []forge.Ref{slow, ref(2)})
	if f := got[slow.Key()].Failure; f == nil || f.Reason != forge.ReasonUnavailable {
		t.Errorf("the slow one: %+v", f)
	}
	if r := got[ref(2).Key()]; r.Failure != nil || r.Snapshot.State != forge.StateMerged {
		t.Errorf("the other: %+v, %+v", r.Snapshot, r.Failure)
	}
}

func TestBranchDiscoveryAndReadiness(t *testing.T) {
	stub, svc := mount(t, cli.Config{})
	repo := ref(0).Repository
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr list", Contains: "fix/a", Stdout: `[{"iid":7,"id":900}]`},
		stubforge.Reply{Verb: "mr list", Contains: "odd", Stdout: `{}`},
		stubforge.Reply{Verb: "mr list", Stderr: "GET https://gitlab.com/api/v4/projects/g: 401 {message: 401 Unauthorized}", Exit: 1})
	if refs, err := svc.FindByHead(bg, repo, "fix/a"); err != nil || !slices.Equal(refs, []forge.Ref{ref(7)}) {
		t.Errorf("FindByHead = %v, %v", refs, err)
	}
	if _, err := svc.FindByHead(bg, repo, "odd"); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("FindByHead of an odd answer = %v", err)
	}
	if _, err := svc.FindByHead(bg, repo, "b"); !herr.Has(err, forge.ReasonUnauthenticated) {
		t.Errorf("FindByHead signed out = %v", err)
	}
	for _, c := range []struct {
		stderr string
		exit   int
		want   forge.ReadyState
	}{
		{"Logged in to gitlab.com as x", 0, forge.Ready},
		{"No token found (checked config file, keyring, and environment variables).", 0, forge.Unauthenticated},
		{"could not reach gitlab.com", 1, forge.Unavailable},
	} {
		stub.Script(stubforge.GLab, stubforge.Reply{Verb: "auth status", Stderr: c.stderr, Exit: c.exit})
		if got := svc.Readiness(bg, repo); got.State != c.want || (got.SignIn != "") != (c.want == forge.Unauthenticated) {
			t.Errorf("Readiness after %q = %+v, want %s", c.stderr, got, c.want)
		}
	}
}

//dsh:test DH-T-XFORGE-9
func TestAddresses(t *testing.T) {
	stub, svc := mount(t, cli.Config{})
	for raw, want := range map[string]int{
		"https://gitlab.com/G/Sub/p/-/merge_requests/7":       7,
		"https://gitlab.com/g/sub/p/-/merge_requests/7/diffs": 7,
		"https://gitlab.com/g/sub/p/merge_requests/7":         7,
		"https://gitlab.com/g/sub/p/-/merge_requests":         0,
		"https://gitlab.com/g/sub/p/-/merge_requests/new":     0,
		"https://gitlab.com/g/-/merge_requests/7":             0,
		"https://gitlab.com/merge_requests/7":                 0,
		"https://gitlab.com/g/sub/p/-/issues/7":               0,
		"https://unlisted.example/g/sub/p/-/merge_requests/7": 0,
	} {
		r, ok := svc.Resolve(raw)
		if ok != (want > 0) || ok && r != ref(want) {
			t.Errorf("Resolve(%q) = %+v, %v", raw, r, ok)
		}
	}
	if u, ok := svc.URL(ref(7)); !ok || u != "https://gitlab.com/g/sub/p/-/merge_requests/7" {
		t.Errorf("URL = %q, %v", u, ok)
	}
	for remote, want := range map[string]bool{"git@gitlab.com:g/sub/p.git": true, "ssh://git@altssh.gitlab.com:443/g/sub/p.git": true,
		"https://gitlab.com/p": false, "https://unlisted.example/g/sub/p": false} {
		if r, ok := svc.Repository(remote); ok != want || ok && r != ref(0).Repository {
			t.Errorf("Repository(%q) = %+v, %v", remote, r, ok)
		}
	}
	p, err := gitlab.New(cli.Config{}, egress.New(egress.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	other := ref(1)
	other.Host = "unlisted.example"
	if _, err := p.FindByHead(bg, other.Repository, "b"); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("FindByHead = %v", err)
	}
	if r := p.Readiness(bg, other.Host); r.State != forge.Unavailable {
		t.Errorf("Readiness = %+v", r)
	}
	if f := p.Fetch(bg, []forge.Ref{other})[other.Key()].Failure; f == nil || len(stub.Calls()) != 0 {
		t.Errorf("Fetch = %+v after calls %+v", f, stub.Calls())
	}
}
