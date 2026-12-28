package github_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/forgetest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
)

var bg = context.Background()

func ref(n int) forge.Ref {
	return forge.Ref{Repository: forge.Repository{Family: github.Family, Host: "github.com", Path: "o/r"}, Number: n}
}

func mount(t *testing.T, secrets ...secret.Ref) (*stubforge.Stub, forge.Service) {
	t.Helper()
	stub := stubforge.Install(t)
	stub.UsePath(t)
	return stub, forgetest.Mount(t, github.Component, cli.Config{}, secrets...)
}

const open = `{"title":"Add x","state":"OPEN","isDraft":false,"reviewDecision":"APPROVED","mergeable":"MERGEABLE","additions":12,"deletions":3,
"statusCheckRollup":[{"__typename":"CheckRun","status":"COMPLETED","conclusion":"SUCCESS"},{"__typename":"StatusContext","state":"SUCCESS"},
{"__typename":"CheckRun","status":"COMPLETED","conclusion":"SKIPPED"}],
"closingIssuesReferences":[{"number":4,"repository":{"name":"R","owner":{"login":"o"}}},{"number":5,"repository":{"name":"other","owner":{"login":"o"}}}]}`

// Refresh runs the user's gh and Latest gives what it said. The harness holds
// no token: gh gets none from the environment, though the harness has them, and
// no command that could print one is run.
//
//dsh:test DH-T-XFORGE-8
func TestStatusReadThroughTheStubCLI(t *testing.T) {
	// GITHUB_PAT looks like no credential; only the configured reference names it.
	credentials := []string{"GITHUB_PAT", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITLAB_TOKEN", "DSH_API_KEY"}
	for _, name := range append(credentials, "GH_HOST", "GH_REPO") {
		t.Setenv(name, "canary-"+name)
	}
	stub, svc := mount(t, secret.MustParse("secret://github/pat"))
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Contains: "https://github.com/o/r/pull/7", Stdout: open})

	if err := svc.Refresh(bg, ref(7)); err != nil {
		t.Fatal(err)
	}
	u, ok := svc.Latest(ref(7))
	want := forge.Snapshot{Title: "Add x", State: forge.StateOpen, Checks: forge.ChecksPassing, Review: forge.ReviewApproved,
		Mergeability: forge.MergeClean, Additions: 12, Deletions: 3, LinkedIssues: []string{"#4", "o/other#5"}}
	if !ok || u.Failure != nil || u.Snapshot == nil || !reflect.DeepEqual(*u.Snapshot, want) {
		t.Fatalf("Latest = %+v, %v; want %+v", u, ok, want)
	}
	calls := stub.Calls()
	if len(calls) != 1 || calls[0].Refused {
		t.Fatalf("calls %+v, want one read", calls)
	}
	for _, name := range calls[0].Env {
		if slices.Contains(credentials, name) || name == "GH_HOST" || name == "GH_REPO" {
			t.Errorf("gh was given %s", name)
		}
	}
	for _, name := range []string{"GH_PROMPT_DISABLED", "HTTPS_PROXY"} {
		if !slices.ContainsFunc(calls[0].Env, func(n string) bool { return strings.EqualFold(n, name) }) {
			t.Errorf("gh was not given %s", name)
		}
	}
	if args := strings.Join(calls[0].Args, " "); strings.Contains(args, "canary") || strings.Contains(args, "token") {
		t.Errorf("gh ran with %q", args)
	}
}

func TestStatusFieldsMapToTheSnapshot(t *testing.T) {
	stub, svc := mount(t)
	run := func(status, conclusion string) string {
		return `{"status":"` + status + `","conclusion":"` + conclusion + `"}`
	}
	for i, c := range []struct {
		json string
		want forge.Snapshot
	}{
		{`{"title":"T","state":"OPEN","isDraft":true,"mergeable":"UNKNOWN","reviewDecision":"REVIEW_REQUIRED","statusCheckRollup":[` + run("COMPLETED", "SUCCESS") + `,` + run("IN_PROGRESS", "") + `]}`,
			forge.Snapshot{Title: "T", State: forge.StateDraft, Checks: forge.ChecksPending, Review: forge.ReviewRequired, Mergeability: forge.MergeUnknown}},
		{`{"title":"T","state":"CLOSED","isDraft":true,"mergeable":"CONFLICTING","reviewDecision":"CHANGES_REQUESTED","statusCheckRollup":[` + run("COMPLETED", "TIMED_OUT") + `,` + run("QUEUED", "") + `,{"state":"SUCCESS"}]}`,
			forge.Snapshot{Title: "T", State: forge.StateClosed, Checks: forge.ChecksFailing, Review: forge.ReviewChangesRequested, Mergeability: forge.MergeConflicting}},
		{`{"title":"T","state":"MERGED","reviewDecision":"","statusCheckRollup":[{"state":"PENDING"},{"state":"ERROR"}]}`,
			forge.Snapshot{Title: "T", State: forge.StateMerged, Checks: forge.ChecksFailing, Review: forge.ReviewNone, Mergeability: forge.MergeUnknown}},
		{`{"title":"T","state":"OPEN","statusCheckRollup":null}`,
			forge.Snapshot{Title: "T", State: forge.StateOpen, Checks: forge.ChecksNone, Review: forge.ReviewNone, Mergeability: forge.MergeUnknown}},
	} {
		stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: c.json})
		err := svc.Refresh(bg, ref(i+1))
		if u, _ := svc.Latest(ref(i + 1)); err != nil || u.Snapshot == nil || !reflect.DeepEqual(*u.Snapshot, c.want) {
			t.Errorf("%s\n= %+v, %v; want %+v", c.json, u.Snapshot, err, c.want)
		}
	}
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: "<html>"})
	if err := svc.Refresh(bg, ref(9)); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("an answer that is not JSON = %v", err)
	}
}

// An answer that is JSON but no status is a failure, and the last status read
// stays; a branch lookup never makes a change request of one either.
func TestAnAnswerWithoutAStatusIsRefused(t *testing.T) {
	stub, svc := mount(t)
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: open})
	if err := svc.Refresh(bg, ref(7)); err != nil {
		t.Fatal(err)
	}
	before, _ := svc.Latest(ref(7))
	for _, answer := range []string{`{}`, `null`, `{"title":"T"}`, `{"title":"T","state":"DRAFTED"}`} {
		stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: answer}, stubforge.Reply{Verb: "pr list", Stdout: "[" + answer + "]"})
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
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr list", Stdout: "null"})
	if refs, err := svc.FindByHead(bg, ref(7).Repository, "b"); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("FindByHead of null = %v, %v", refs, err)
	}
}

func TestBranchDiscoveryAndReadiness(t *testing.T) {
	stub, svc := mount(t)
	repo, ok := svc.Repository("git@github.com:O/R.git")
	if !ok || repo != ref(0).Repository {
		t.Fatalf("Repository = %+v, %v", repo, ok)
	}
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "pr list", Contains: "fix/a",
		Stdout: `[{"number":9,"isCrossRepository":true},{"number":7,"isCrossRepository":false},{"number":5,"isCrossRepository":true},{"number":3,"isCrossRepository":false}]`},
		stubforge.Reply{Verb: "pr list", Contains: "forks", Stdout: `[{"number":9,"isCrossRepository":true}]`},
		stubforge.Reply{Verb: "pr list", Contains: "unsaid", Stdout: `[{"number":7,"isCrossRepository":false},{"number":9}]`},
		stubforge.Reply{Verb: "pr list", Contains: "unnumbered", Stdout: `[{"isCrossRepository":false}]`},
		stubforge.Reply{Verb: "pr list", Contains: "odd", Stdout: `{}`},
		stubforge.Reply{Verb: "pr list", Stderr: "HTTP 404: Not Found", Exit: 1})
	if refs, err := svc.FindByHead(bg, repo, "fix/a"); err != nil || !slices.Equal(refs, []forge.Ref{ref(7), ref(3)}) {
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
	if _, err := svc.FindByHead(bg, repo, "gone"); !herr.Has(err, forge.ReasonNotFound) {
		t.Errorf("FindByHead in a missing repository = %v", err)
	}

	signIn := "gh auth login --hostname github.com"
	for _, c := range []struct {
		replies []stubforge.Reply
		want    forge.Readiness
	}{
		{[]stubforge.Reply{{Verb: "auth status", Contains: "--no-refresh", Stdout: "Logged in to github.com"}}, forge.Readiness{State: forge.Ready}},
		{[]stubforge.Reply{{Verb: "auth status", Contains: "--no-refresh", Stderr: "unknown flag: --active", Exit: 1}, {Verb: "auth status"}}, forge.Readiness{State: forge.Ready}},
		{[]stubforge.Reply{{Verb: "auth status", Stderr: "You are not logged into any GitHub hosts. To log in, run: gh auth login", Exit: 1}},
			forge.Readiness{State: forge.Unauthenticated, SignIn: signIn}},
		{[]stubforge.Reply{{Verb: "auth status", Stderr: "Timeout trying to log in to github.com", Exit: 1}},
			forge.Readiness{State: forge.Unavailable, Reason: "gh failed (exit 1): Timeout trying to log in to github.com"}},
	} {
		stub.Script(stubforge.GH, c.replies...)
		if got := svc.Readiness(bg, repo); got != c.want {
			t.Errorf("Readiness = %+v, want %+v", got, c.want)
		}
	}
	for _, c := range stub.Calls() {
		if c.Refused {
			t.Errorf("gh %v is no read", c.Args)
		}
	}
}

//dsh:test DH-T-XFORGE-9
func TestAddresses(t *testing.T) {
	stub, svc := mount(t)
	for raw, want := range map[string]int{
		"https://github.com/O/R/pull/7":                    7,
		"https://github.com/o/r/pull/7/files?w=1#d":        7,
		"https://github.com/o/r/pull/0":                    0,
		"https://github.com/o/r/pull/x":                    0,
		"https://github.com/o/r/issues/7":                  0,
		"https://github.com/o/r/pull":                      0,
		"https://unlisted.example/o/r/pull/7":              0,
		"https://github.com/o/r/pull/99999999999999999999": 0,
	} {
		r, ok := svc.Resolve(raw)
		if ok != (want > 0) || ok && r != ref(want) {
			t.Errorf("Resolve(%q) = %+v, %v", raw, r, ok)
		}
	}
	if u, ok := svc.URL(ref(7)); !ok || u != "https://github.com/o/r/pull/7" {
		t.Errorf("URL = %q, %v", u, ok)
	}
	if _, ok := svc.Repository("https://github.com/o/r/x"); ok {
		t.Error("a path of three segments is a repository")
	}

	// The provider refuses an unlisted host too, whoever asks it.
	p, err := github.New(cli.Config{}, egress.New(egress.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	other := ref(1)
	other.Host = "unlisted.example"
	if f := p.Fetch(bg, []forge.Ref{other})[other.Key()].Failure; f == nil || f.Reason != forge.ReasonUnavailable {
		t.Errorf("Fetch = %+v", f)
	}
	if _, err := p.FindByHead(bg, other.Repository, "b"); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("FindByHead = %v", err)
	}
	if r := p.Readiness(bg, other.Host); r.State != forge.Unavailable {
		t.Errorf("Readiness = %+v", r)
	}
	if calls := stub.Calls(); len(calls) != 0 {
		t.Errorf("an unlisted host started %+v", calls)
	}
}

func TestWithoutGhTheHostIsUnavailable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	svc := forgetest.Mount(t, github.Component, cli.Config{})
	if err := svc.Refresh(bg, ref(1)); !herr.Has(err, forge.ReasonUnavailable) {
		t.Errorf("Refresh = %v", err)
	}
	if r := svc.Readiness(bg, ref(1).Repository); r.State != forge.Unavailable || !strings.Contains(r.Reason, "gh is not usable") {
		t.Errorf("Readiness = %+v", r)
	}
}
