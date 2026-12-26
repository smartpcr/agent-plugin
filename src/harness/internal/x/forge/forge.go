// Package forge is the provider-neutral registry of change-request status
// (DH-D-XFORGE-3, C209; docs/harness/areas/x-forge-worktree.md §6): one
// Provider per code-host family reads pull and merge requests, and any number
// of viewers of one change request share one bounded poll.
//
// It is read-only (DH-ADR-38, DH-ADR-XFORGE-1): neither interface has a method
// that changes anything on a code host. Nothing is read unless somebody
// watches or asks for a refresh.
package forge

import (
	"context"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons a read fails with, and those Register refuses with.
const (
	// ReasonUnavailable: no provider, no CLI, no answer in time, or an answer
	// that cannot be read.
	ReasonUnavailable herr.Reason = "forge/unavailable"
	// ReasonUnauthenticated: the user's CLI is signed out of the host.
	ReasonUnauthenticated herr.Reason = "forge/unauthenticated"
	// ReasonRateLimited: the host refused the read for now.
	ReasonRateLimited herr.Reason = "forge/rate-limited"
	// ReasonNotFound: the host knows no such change request.
	ReasonNotFound herr.Reason = "forge/not-found"
	// ReasonOutputTooLarge: the CLI wrote past the output cap and was stopped.
	ReasonOutputTooLarge herr.Reason = "forge/output-too-large"
	// ReasonProviderInvalid and ReasonProviderConflict are Register's: a
	// provider with no family or host, and a family or host already served.
	ReasonProviderInvalid  herr.Reason = "forge/provider-invalid"
	ReasonProviderConflict herr.Reason = "forge/provider-conflict"
)

// Family names a kind of code host, such as "github".
type Family string

// Noun is what a family calls a change request.
type Noun string

// The nouns.
const (
	PullRequest  Noun = "pull-request"
	MergeRequest Noun = "merge-request"
)

// Description is what a provider serves.
type Description struct {
	Family Family
	Label  string
	Noun   Noun
	// Hosts are the host names it reads, in lower case; a host outside the list
	// is never contacted.
	Hosts []string
}

// Repository is one repository of a code host; Path is its canonical path
// ("owner/name").
type Repository struct {
	Family Family `json:"family"`
	Host   string `json:"host"`
	Path   string `json:"path"`
}

// Ref names one change request. A provider returns it in canonical form, so
// two addresses of one change request give equal Refs.
type Ref struct {
	Repository
	Number int `json:"number"`
}

// RefKey identifies a change request in results and in forge.snapshots.
type RefKey string

// Key is r's key.
func (r Ref) Key() RefKey {
	return RefKey(fmt.Sprintf("%s:%s/%s#%d", r.Family, r.Host, r.Path, r.Number))
}

// State is a change request's state.
type State string

// The states.
const (
	StateOpen   State = "open"
	StateDraft  State = "draft"
	StateClosed State = "closed"
	StateMerged State = "merged"
)

// Checks sums up a change request's checks.
type Checks string

// The check states.
const (
	ChecksNone    Checks = "none"
	ChecksPending Checks = "pending"
	ChecksPassing Checks = "passing"
	ChecksFailing Checks = "failing"
)

// Review is a change request's review decision.
type Review string

// The review decisions.
const (
	ReviewNone             Review = "none"
	ReviewRequired         Review = "required"
	ReviewApproved         Review = "approved"
	ReviewChangesRequested Review = "changes-requested"
)

// Mergeability says whether the host can merge a change request.
type Mergeability string

// The mergeabilities; MergeUnknown means the host is still working it out.
const (
	MergeUnknown     Mergeability = "unknown"
	MergeClean       Mergeability = "mergeable"
	MergeConflicting Mergeability = "conflicting"
)

// Snapshot is one change request's status. Its texts are data from a code host,
// to be escaped like any other.
type Snapshot struct {
	Title        string       `json:"title"`
	State        State        `json:"state"`
	Checks       Checks       `json:"checks"`
	Review       Review       `json:"review"`
	Mergeability Mergeability `json:"mergeability"`
	Additions    int          `json:"additions"`
	Deletions    int          `json:"deletions"`
	// UnresolvedThreads is nil when the provider's CLI does not report it.
	UnresolvedThreads *int     `json:"unresolved_threads,omitempty"`
	LinkedIssues      []string `json:"linked_issues,omitempty"`
}

// Failure is why a read gave no snapshot.
type Failure struct {
	Reason  herr.Reason
	Message string
	// RetryAt is when a rate limit ends; zero when the host did not say.
	RetryAt time.Time
	// SignIn is the command that signs the user in, for ReasonUnauthenticated.
	SignIn string
}

// Err is f as an error, nil for a nil f.
func (f *Failure) Err() error {
	if f == nil {
		return nil
	}
	return herr.New(f.Reason, f.Message)
}

// Result is a provider's answer for one Ref: Snapshot, or Failure when set.
type Result struct {
	Snapshot Snapshot
	Failure  *Failure
}

// Update is what is known of one change request.
type Update struct {
	Ref Ref
	// Snapshot is the last status read, nil when none ever was, and FetchedAt
	// when it was read. A failed read keeps both.
	Snapshot  *Snapshot
	FetchedAt time.Time
	// Failure is set while the last read failed.
	Failure *Failure
}

// ReadyState says whether a host can be read.
type ReadyState string

// The ready states.
const (
	Ready           ReadyState = "ready"
	Unauthenticated ReadyState = "unauthenticated"
	Unavailable     ReadyState = "unavailable"
)

// Readiness is a host's ready state: SignIn is the command to run when
// Unauthenticated, Reason why it is Unavailable.
type Readiness struct {
	State  ReadyState
	SignIn string
	Reason string
}

// Provider reads one family of code hosts. No method changes anything there.
type Provider interface {
	Describe() Description
	// RepositoryFromRemote reads a Git remote's URL, ChangeRequestFromURL a
	// change request's web address; both refuse a host that is not listed.
	RepositoryFromRemote(url string) (Repository, bool)
	ChangeRequestFromURL(url string) (Ref, bool)
	// URL is r's canonical web address.
	URL(r Ref) string
	// Fetch answers each ref on its own, so one slow or missing ref fails
	// alone, and returns soon after ctx ends.
	Fetch(ctx context.Context, refs []Ref) map[RefKey]Result
	// FindByHead lists the change requests whose head is branch of repo itself; one
	// from a fork's branch of the same name is left out.
	FindByHead(ctx context.Context, repo Repository, branch string) ([]Ref, error)
	Readiness(ctx context.Context, host string) Readiness
}

// Service is the registry consumers use, under Key. A Ref or Repository whose
// host no provider listed is ReasonUnavailable, and no provider is asked.
type Service interface {
	// Register serves p's family and hosts until owner unloads; its watchers
	// are then told the family is unavailable.
	Register(owner *cordis.Context, p Provider) error
	// Watch calls fn with every later Update of r until owner unloads; Latest
	// gives the present one. The first watcher of r has it read at once, and r
	// is polled only while watched. fn runs on the reading goroutine, must
	// neither block nor call Refresh, and may see one last call as owner
	// unloads.
	Watch(owner *cordis.Context, r Ref, fn func(Update)) error
	// Repository, Resolve and URL ask the registered providers; false when none
	// serves the address.
	Repository(remote string) (Repository, bool)
	Resolve(url string) (Ref, bool)
	URL(r Ref) (string, bool)
	// Latest is what memory holds of r, else the stored snapshot with its time.
	Latest(r Ref) (Update, bool)
	// Refresh reads r now and returns the read's failure. Callers waiting
	// together share one read, one that a Refresh already started included, and
	// a rate limit still in force fails without one.
	Refresh(ctx context.Context, r Ref) error
	FindByHead(ctx context.Context, repo Repository, branch string) ([]Ref, error)
	Readiness(ctx context.Context, repo Repository) Readiness
}

// Key is the service's key.
var Key = cordis.NewServiceKey[Service]("forge")

// ProvidersChanged is notified with the family whose provider came or went.
var ProvidersChanged = cordis.NewEvent[Family]("forge/providers-changed")
