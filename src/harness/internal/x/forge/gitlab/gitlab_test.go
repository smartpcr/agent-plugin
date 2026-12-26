package gitlab_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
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

func mount(t *testing.T, cfg cli.Config, secrets ...secret.Ref) (*stubforge.Stub, forge.Service) {
	t.Helper()
	stub := stubforge.Install(t)
	stub.UsePath(t)
	return stub, forgetest.Mount(t, gitlab.Component, cfg, secrets...)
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
	for _, name := range []string{"GITLAB_PAT", "GITLAB_TOKEN", "GITLAB_HOST", "GITLAB_API_HOST"} {
		t.Setenv(name, "canary")
	}
	stub, svc := mount(t, cli.Config{}, secret.MustParse("secret://gitlab/pat"))
	for i, c := range []struct {
		json string
		want forge.Snapshot
	}{
		{`{"title":"Add x","state":"opened","detailed_merge_status":"mergeable","head_pipeline":{"status":"success"},"pipeline":{"status":"failed"}}`,
			forge.Snapshot{Title: "Add x", State: forge.StateOpen, Checks: forge.ChecksPassing, Review: forge.ReviewNone, Mergeability: forge.MergeClean}},
		{`{"title":"T","state":"opened","draft":true,"detailed_merge_status":"not_approved","pipeline":{"status":"running"}}`,
			forge.Snapshot{Title: "T", State: forge.StateDraft, Checks: forge.ChecksPending, Review: forge.ReviewRequired, Mergeability: forge.MergeClean}},
		{`{"title":"T","state":"closed","has_conflicts":true,"detailed_merge_status":"requested_changes","head_pipeline":{"status":"failed"}}`,
			forge.Snapshot{Title: "T", State: forge.StateClosed, Checks: forge.ChecksFailing, Review: forge.ReviewChangesRequested, Mergeability: forge.MergeConflicting}},
		{`{"title":"T","state":"merged","detailed_merge_status":"checking","head_pipeline":{"status":"manual"}}`,
			forge.Snapshot{Title: "T", State: forge.StateMerged, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeUnknown}},
		{`{"title":"T","state":"opened","merge_status":"unchecked"}`,
			forge.Snapshot{Title: "T", State: forge.StateOpen, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeUnknown}},
		{`{"title":"T","state":"opened","merge_status":"cannot_be_merged"}`,
			forge.Snapshot{Title: "T", State: forge.StateOpen, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeConflicting}},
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

// An answer that is JSON but no status is a failure, and the last status read
// stays; a branch lookup never makes a change request of one either.
func TestAnAnswerWithoutAStatusIsRefused(t *testing.T) {
	stub, svc := mount(t, cli.Config{})
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Stdout: `{"title":"T","state":"opened"}`})
	if err := svc.Refresh(bg, ref(7)); err != nil {
		t.Fatal(err)
	}
	before, _ := svc.Latest(ref(7))
	for _, answer := range []string{`{}`, `null`, `{"title":"T"}`, `{"title":"T","state":"OPEN"}`} {
		stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Stdout: answer}, stubforge.Reply{Verb: "mr list", Stdout: "[" + answer + "]"})
		if err := svc.Refresh(bg, ref(7)); !herr.Has(err, forge.ReasonUnavailable) {
			t.Errorf("Refresh of %s = %v", answer, err)
		}
		if u, ok := svc.Latest(ref(7)); !ok || u.Failure == nil || !reflect.DeepEqual(u.Snapshot, before.Snapshot) || !u.FetchedAt.Equal(before.FetchedAt) {
			t.Errorf("after %s: Latest = %+v, want the snapshot of %+v", answer, u, before)
		}
		if refs, err := svc.FindByHead(bg, ref(7).Repository, "b"); !herr.Has(err, forge.ReasonUnavailable) {
			t.Errorf("FindByHead of [%s] = %v, %v", answer, refs, err)
		}
	}
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr list", Stdout: "null"})
	if refs, err := svc.FindByHead(bg, ref(7).Repository, "b"); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("FindByHead of null = %v, %v", refs, err)
	}
}

// One slow merge request fails alone.
func TestASlowMergeRequestFailsAlone(t *testing.T) {
	stub := stubforge.Install(t)
	stub.UsePath(t)
	p, err := gitlab.New(cli.Config{Timeout: 10 * time.Second}, egress.New(egress.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr view", Contains: "slow", Slow: time.Hour}, stubforge.Reply{Verb: "mr view", Stdout: `{"title":"T","state":"merged"}`})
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
	stub.Script(stubforge.GLab, stubforge.Reply{Verb: "mr list", Contains: "fix/a",
		Stdout: `[{"iid":9,"id":902,"source_project_id":2,"target_project_id":1},{"iid":7,"id":900,"source_project_id":1,"target_project_id":1},{"iid":5,"id":899,"source_project_id":null,"target_project_id":1}]`},
		stubforge.Reply{Verb: "mr list", Contains: "forks", Stdout: `[{"iid":9,"source_project_id":2,"target_project_id":1}]`},
		stubforge.Reply{Verb: "mr list", Contains: "unsaid", Stdout: `[{"iid":7,"source_project_id":1,"target_project_id":1},{"iid":9}]`},
		stubforge.Reply{Verb: "mr list", Contains: "unnumbered", Stdout: `[{"source_project_id":1,"target_project_id":1}]`},
		stubforge.Reply{Verb: "mr list", Contains: "odd", Stdout: `{}`},
		stubforge.Reply{Verb: "mr list", Stderr: "GET https://gitlab.com/api/v4/projects/g: 401 {message: 401 Unauthorized}", Exit: 1})
	if refs, err := svc.FindByHead(bg, repo, "fix/a"); err != nil || !slices.Equal(refs, []forge.Ref{ref(7)}) {
		t.Errorf("FindByHead = %v, %v", refs, err)
	}
	if refs, err := svc.FindByHead(bg, repo, "forks"); err != nil || len(refs) != 0 {
		t.Errorf("FindByHead of a branch only forks have = %v, %v", refs, err)
	}
	for _, branch := range []string{"odd", "unsaid", "unnumbered"} {
		if refs, err := svc.FindByHead(bg, repo, branch); !herr.Has(err, forge.ReasonUnavailable) {
			t.Errorf("FindByHead of an %s answer = %v, %v", branch, refs, err)
		}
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
	p, err := gitlab.New(cli.Config{}, egress.New(egress.Config{}), nil)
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
