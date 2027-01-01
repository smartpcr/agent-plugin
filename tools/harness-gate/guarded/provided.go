package guarded

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ProvidedService is an outside service of a batch: the run-time input that
// alone names it, the scenarios that need it, and the class of the account they
// run on, as their record rows name it.
type ProvidedService struct {
	Input   string
	IDs     []string
	Account string
	// Client is the code host's own command line, gh or glab, when Input names a
	// test repository there: its sign-in and its view of the repository are the
	// preflight (CodeHost). Empty means Input is an address Discover asks.
	Client string
	// Program is set when Input is the path of a program its scenario checks
	// itself before it does anything: the runner only asks that it is named.
	Program bool
}

// CodexInput names the native, signed-in Codex executable of DH-E-SUBAGENT-7.
const CodexInput = "DSH_SCENARIO_CODEX_PATH"

// The test repositories of batch 54.7, each as "<owner>/<name>" on its host.
const (
	GitHubRepoInput = "DSH_GITHUB_TEST_REPO"
	GitLabRepoInput = "DSH_GITLAB_TEST_REPO"
)

// HostedMCPInput names the hosted OAuth MCP service of the test account
// (harness:DSH-M5 e2e-scenarios.md "DH-S-52").
const HostedMCPInput = "DSH_HOSTED_OAUTH_MCP_URL"

// The listings of batch 52.14, as its scenarios log them.
const (
	ListPluginsBefore = "plugin dir before"
	ListPluginsAfter  = "plugin dir after"
	ListCopiesAfter   = "attached copies after"
	ListLinked        = "authorisations after link"
	ListUnlinked      = "authorisations after unlink"
)

// The listings of batch 54.7: what git worktree list and the branches of each
// scratch repository were before the scenario and are after its cleanup, and
// what each code host answers for the request and its branch once it is over.
const (
	ListWorktreesBefore = "worktrees before"
	ListWorktreesAfter  = "worktrees after"
	ListBranchesBefore  = "branches before"
	ListBranchesAfter   = "branches after"
	ListPullRequest     = "pull request after"
	ListMergeRequest    = "merge request after"
)

// ListVersions is the evidence line that names the external programs of a run,
// each as "<program> <version>": the Versions cell of its record row.
const ListVersions = "versions"

// AccountClass is the class of the account id runs on, never the account: the
// client's own sign-in, a provided test account, or acceptance.AccountClass's label
// of a scenario without a credential: the records gate reads a bare "none" as unnamed.
func (b Batch) AccountClass(id string) string {
	if _, ok := RoutePreflight[id]; ok {
		return "signed-in-route"
	}
	for _, svc := range b.Provided {
		if svc.Account != "" && slices.Contains(svc.IDs, id) {
			return svc.Account
		}
	}
	return "none (keyless)"
}

// Unprovided splits run into what starts and, by service name, the IDs whose
// service nobody provided: its input is unset in lookup.
func (b Batch) Unprovided(run []string, lookup func(string) (string, bool)) (start []string, dropped map[string][]string) {
	start, dropped = slices.Clone(run), map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(b.Provided)) {
		svc := b.Provided[name]
		if v, _ := lookup(svc.Input); strings.TrimSpace(v) != "" {
			continue
		}
		for _, id := range svc.IDs {
			if i := slices.Index(start, id); i >= 0 {
				start = slices.Delete(start, i, i+1)
				dropped[name] = append(dropped[name], id)
			}
		}
	}
	return start, dropped
}

// Logged is the evidence of line, an evidence line of a run ("<test>:
// <evidence>"), when test or a subtest of it logged it: a scenario that runs once
// per route logs from its route's subtest.
func Logged(line, test string) (string, bool) {
	by, ev, ok := strings.Cut(line, ": ")
	return ev, ok && (by == test || strings.HasPrefix(by, test+"/"))
}

// perRepository pairs the listings a scenario logs once for each scratch
// repository, "<listing>: <repository>: <what it lists>", before and after.
var perRepository = [][2]string{{ListWorktreesBefore, ListWorktreesAfter}, {ListBranchesBefore, ListBranchesAfter}}

// MissingListings names the listings of id absent from lines, the evidence
// lines of a run; test is id's scenario test. Each route's subtest that logged
// any listing owes them all, and each repository it lists before or after owes
// both listings of both pairs (perRepository), the after ones equal to the before
// ones but for what a ListLeftBehind line explains: one repository's cleanup never
// stands for another's. The lists of a twice-imported export are held to each other
// too (importFaults).
func (b Batch) MissingListings(id, test string, lines []string) []string {
	want := b.Listings[id]
	got := map[string]map[string][]string{} // what each test logged, by listing
	for _, s := range lines {
		ev, ok := Logged(s, test)
		if !ok {
			continue
		}
		l, v, ok := strings.Cut(ev, ": ")
		if !ok || !slices.Contains(want, l) && l != ListLeftBehind {
			continue
		}
		by, _, _ := strings.Cut(s, ": ")
		if got[by] == nil {
			got[by] = map[string][]string{}
		}
		got[by][l] = append(got[by][l], v)
	}
	if len(got) == 0 {
		return slices.Clone(want)
	}
	var missing []string
	for _, by := range slices.Sorted(maps.Keys(got)) {
		of := ""
		if by != test {
			of = " of " + strings.TrimPrefix(by, test+"/")
		}
		for _, l := range want {
			if len(got[by][l]) == 0 {
				missing = append(missing, l+of)
			}
		}
		missing = append(missing, unpaired(want, got[by], of)...)
		missing = append(missing, importFaults(want, got[by], of)...)
	}
	return missing
}

// ListLeftBehind names a checkout a cleanup could not remove because it holds
// uncommitted files: "<repository>: "<path>" on "<branch>" with ["<file>" ...]".
// It is no listing a batch asks for: it is the only thing that explains an after
// listing that differs from the before one.
const ListLeftBehind = "checkout left behind"

// repoBase is the directory name a scenario gives a scratch repository.
var repoBase = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// leftBehind reads what a ListLeftBehind line says after its repository.
var leftBehind = regexp.MustCompile(`^("(?:[^"\\]|\\.)+") on ("(?:[^"\\]|\\.)+") with (\[.*\])$`)

// quotedList reads a list as %q prints one, or one quoted string, as its lines.
func quotedList(s string) (items []string, ok bool) {
	if one, err := strconv.Unquote(s); err == nil {
		return strings.Split(one, "\n"), one != ""
	}
	s, open := strings.CutPrefix(s, "[")
	s, shut := strings.CutSuffix(s, "]")
	for open && shut && s != "" {
		q, err := strconv.QuotedPrefix(s)
		if err != nil {
			return nil, false
		}
		s = strings.TrimPrefix(s[len(q):], " ")
		item, _ := strconv.Unquote(q)
		if strings.TrimSpace(item) == "" {
			return nil, false
		}
		items = append(items, item)
	}
	return items, open && shut && len(items) > 0
}

// unpaired names the per-repository listings of want that logged, one test's
// listings, lacks for a repository it names, those that name no repository or
// list nothing, those logged twice with different contents, and the after
// listings that differ from the before ones by more than the checkouts, and their
// branches, a ListLeftBehind line names.
func unpaired(want []string, logged map[string][]string, of string) []string {
	var missing []string
	repos := map[string]bool{}
	listed := map[string]map[string]string{}
	for _, pair := range perRepository {
		for _, l := range pair {
			listed[l] = map[string]string{}
			if !slices.Contains(want, l) {
				continue
			}
			for _, v := range logged[l] {
				repo, what, ok := strings.Cut(v, ": ")
				if ok = ok && repoBase.MatchString(repo); ok {
					_, ok = quotedList(what)
				}
				if !ok {
					missing = append(missing, l+of+" (malformed)")
					continue
				}
				if was, twice := listed[l][repo]; twice && was != what {
					missing = append(missing, l+": "+repo+of+" (listed twice, differently)")
				}
				repos[repo], listed[l][repo] = true, what
			}
		}
	}
	left := map[string][][2]string{} // by repository, each one's path and branch
	for _, v := range logged[ListLeftBehind] {
		repo, what, _ := strings.Cut(v, ": ")
		m := leftBehind.FindStringSubmatch(what)
		if m == nil || !repos[repo] {
			missing = append(missing, ListLeftBehind+of+" (malformed)")
			continue
		}
		path, errPath := strconv.Unquote(m[1])
		branch, errBranch := strconv.Unquote(m[2])
		if _, ok := quotedList(m[3]); !ok || errPath != nil || errBranch != nil {
			missing = append(missing, ListLeftBehind+": "+repo+of+" (names no file)")
			continue
		}
		left[repo] = append(left[repo], [2]string{path, branch})
	}
	for _, repo := range slices.Sorted(maps.Keys(repos)) {
		for _, pair := range perRepository {
			before, was := listed[pair[0]][repo]
			after, is := listed[pair[1]][repo]
			// A listing no repository has is named once, by the caller.
			if !was && len(logged[pair[0]]) > 0 {
				missing = append(missing, pair[0]+": "+repo+of)
			}
			if !is && len(logged[pair[1]]) > 0 {
				missing = append(missing, pair[1]+": "+repo+of)
			}
			if was && is && !explained(before, after, left[repo], pair[1] == ListWorktreesAfter) {
				missing = append(missing, pair[1]+": "+repo+of+" (differs from before)")
			}
		}
	}
	return missing
}

// explained reports whether after is before with one more entry for each of left,
// and nothing else: its checkout on its branch when trees, else its branch.
func explained(before, after string, left [][2]string, trees bool) bool {
	was, _ := quotedList(before)
	is, _ := quotedList(after)
	for _, e := range was {
		i := slices.Index(is, e)
		if i < 0 {
			return false
		}
		is = slices.Delete(is, i, i+1)
	}
	for _, l := range left {
		i := slices.IndexFunc(is, func(e string) bool {
			if trees {
				return strings.HasPrefix(e, l[0]+" ") && strings.Contains(e[len(l[0]):], " ["+l[1]+"]")
			}
			return strings.HasPrefix(e, l[1]+" ")
		})
		if i < 0 {
			return false
		}
		is = slices.Delete(is, i, i+1)
	}
	return len(is) == 0
}

// codeHosts are the clients of CodeHost with the host each is asked about.
var codeHosts = map[string]string{"gh": "github.com", "glab": "gitlab.com"}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*)+$`)

// CodeHost asks client, through run, whether it is signed in and sees repo. It
// only reads, and its errors name the question, never the repository, the
// account or what the client printed.
func CodeHost(ctx context.Context, client, repo string, run func(ctx context.Context, name string, args ...string) error) error {
	host, ok := codeHosts[client]
	if !ok {
		return fmt.Errorf("no code host is asked with %q", client)
	}
	if repo = strings.TrimSpace(repo); !repoName.MatchString(repo) {
		return errors.New("the test repository is not named <owner>/<name>")
	}
	if err := run(ctx, client, "auth", "status", "--hostname", host); err != nil {
		return fmt.Errorf("%s auth status: %w", client, err)
	}
	if err := run(ctx, client, "repo", "view", "https://"+host+"/"+repo); err != nil {
		return fmt.Errorf("%s repo view: %w", client, err)
	}
	return nil
}

// discoveryTimeout bounds each discovery request.
const discoveryTimeout = 20 * time.Second

// Discover fetches the protected-resource document (RFC 9728) of the MCP
// server at raw and returns the address that served it. It sends no credential,
// and its errors name the document's place, never the address.
func Discover(ctx context.Context, client *http.Client, raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", errors.New("the service address is not an absolute URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return "", errors.New("the service address is not https")
	}
	if u.User != nil {
		return "", errors.New("the service address holds a credential")
	}
	base := u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"
	docs := []string{base}
	if p := strings.TrimRight(u.EscapedPath(), "/"); p != "" {
		docs = []string{base + p, base}
	}
	var errs []error
	for _, d := range docs {
		if err := discovered(ctx, client, d); err != nil {
			place := "the origin's discovery document"
			if d != base {
				place = "the server's own discovery document"
			}
			errs = append(errs, fmt.Errorf("%s: %w", place, err))
			continue
		}
		return d, nil
	}
	return "", errors.Join(errs...)
}

func discovered(ctx context.Context, client *http.Client, doc string) error {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doc, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		// The error's text can hold the address, so only its kind is told.
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return fmt.Errorf("the request failed (%T)", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %d", res.StatusCode)
	}
	var meta struct {
		Servers []string `json:"authorization_servers"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&meta); err != nil {
		return fmt.Errorf("not JSON: %w", err)
	}
	if len(meta.Servers) == 0 {
		return errors.New("names no authorization server")
	}
	return nil
}
