//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeForge answers the client calls of xfForge from memory.
type fakeForge struct {
	reqs     []xfRequest
	branches []string
	refuse   map[string]int // how often a method fails before it works; -1 is always
	calls    []string
}

func (h *fakeForge) run(_ context.Context, _, client string, args ...string) (string, error) {
	method, path := args[4], args[5]
	h.calls = append(h.calls, client+" "+method+" "+path+" "+strings.Join(args[6:], " "))
	if n := h.refuse[method]; n != 0 {
		h.refuse[method] = max(n-1, -1)
		return "", errors.New("HTTP 502")
	}
	var answer any
	switch {
	case method == "GET" && strings.Contains(path, "state=all"):
		answer = h.reqs
	case method == "GET":
		named := []map[string]string{}
		for _, b := range h.branches {
			if client == "gh" {
				named = append(named, map[string]string{"ref": "refs/heads/" + b})
			} else {
				named = append(named, map[string]string{"name": b})
			}
		}
		answer = named
	case method == "DELETE":
		h.branches = slices.DeleteFunc(h.branches, func(b string) bool { return strings.HasSuffix(path, "/"+b) })
	default:
		for i := range h.reqs {
			h.reqs[i].State = "closed"
		}
	}
	out, err := json.Marshal(answer)
	return string(out), err
}

func TestCodeHostCleanupSettlesWhatARunLeft(t *testing.T) {
	for _, client := range []string{"gh", "glab"} {
		opened := xfRequest{Number: 7, State: "open"}
		if client == "glab" {
			opened = xfRequest{IID: 7, State: "opened"}
		}
		in := func(state string) []xfRequest {
			r := opened
			r.State = state
			return []xfRequest{r}
		}
		when := "2026-12-29T00:00:00Z"
		merged := in("closed") // as GitHub lists it
		merged[0].Merged = &when
		for _, c := range []struct {
			name   string
			reqs   []xfRequest
			branch bool
			made   int
			refuse map[string]int
			want   string
			err    bool
		}{
			{name: "request and branch", reqs: []xfRequest{opened}, branch: true, want: "#7 closed; branch b deleted"},
			{name: "a push without a request", branch: true},
			{name: "nothing was made"},
			{name: "a failure that passes", reqs: []xfRequest{opened}, branch: true, refuse: map[string]int{"GET": 1, "DELETE": 1}, want: "#7 closed; branch b deleted"},
			{name: "the request stays open", reqs: []xfRequest{opened}, branch: true, refuse: map[string]int{"PATCH": -1, "PUT": -1}, err: true},
			{name: "the branch stays", reqs: []xfRequest{opened}, branch: true, refuse: map[string]int{"DELETE": -1}, err: true},
			{name: "the request the run opened", reqs: []xfRequest{opened}, branch: true, made: 7, want: "#7 closed; branch b deleted"},
			{name: "the request the run opened is not listed", branch: true, made: 7, err: true},
			{name: "another request is listed in its place", reqs: []xfRequest{opened}, branch: true, made: 8, err: true},
			{name: "GitLab's merged", reqs: in("merged"), made: 7, err: true},
			{name: "GitHub's merged", reqs: merged, made: 7, err: true},
			{name: "an unknown state", reqs: in("locked"), made: 7, err: true},
			{name: "no state", reqs: in(""), made: 7, err: true},
			{name: "the host cannot be read", refuse: map[string]int{"GET": -1}, err: true},
		} {
			t.Run(client+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				h := &fakeForge{reqs: slices.Clone(c.reqs), branches: []string{"b-other", "main"}, refuse: c.refuse}
				if c.branch {
					h.branches = append(h.branches, "b")
				}
				f := xfForge{client: client, host: "h", repo: "o/r", branch: "b", made: c.made, within: 5 * time.Second, run: h.run}
				got, err := f.settle()
				if got != c.want || (err != nil) != c.err {
					t.Fatalf("settle = %q, %v; want %q, an error: %v\n%s", got, err, c.want, c.err, strings.Join(h.calls, "\n"))
				}
				if !slices.Equal(h.branches[:2], []string{"b-other", "main"}) {
					t.Errorf("another branch was deleted: %q", h.branches)
				}
				if c.err && c.refuse["DELETE"] == 0 && c.branch && slices.Contains(h.branches, "b") {
					t.Error("the branch was not deleted after the request could not be closed")
				}
			})
		}
	}
}

func TestSignOutRegistersTheSignInFirst(t *testing.T) {
	var calls []string
	var again func()
	run := func(_ context.Context, stdin, _ string, args ...string) (string, error) {
		calls = append(calls, args[1])
		if args[1] == "logout" && again == nil {
			t.Error("gh was signed out before anything would sign it in again")
		}
		if slices.Contains(args, "secret") || (args[1] == "login" && stdin != "secret\n") {
			t.Errorf("gh %q was given %d bytes; want the token on its input only", args[1], len(stdin))
		}
		return "secret\n", nil
	}
	xfSignOut(t, func(f func()) { again = f }, run)
	again()
	if want := []string{"token", "logout", "login", "status"}; !slices.Equal(calls, want) {
		t.Errorf("gh was called for %q, want %q", calls, want)
	}
}

func TestProviderWritesInACapture(t *testing.T) {
	forges := []xfForge{{client: "gh", host: "github.com", repo: "o/r", branch: "b"}, {client: "glab", host: "gitlab.com", repo: "g/r", branch: "b"}}
	const (
		pushes  = "POST https://github.com/o/r.git/git-receive-pack\nPOST https://gitlab.com/g/r.git/git-receive-pack\n"
		pull    = "POST https://api.github.com/graphql\n{\"query\":\"mutation X{createPullRequest(input: $i){id}}\",\"variables\":{\"headRefName\":\"b\"}}\n"
		merge   = "POST https://gitlab.com/api/v4/projects/g%2Fr/merge_requests {\"source_branch\":\"b\"}\n"
		fixture = pushes + pull + merge
	)
	for _, c := range []struct {
		name, capture    string
		unasked, missing []string
	}{
		{name: "the agent's own", capture: fixture},
		{name: "reads", capture: "CONNECT https://api.github.com:443\nGET https://gitlab.com/api/v4/projects/1\nPOST https://api.github.com/graphql {\"query\":\"query X{}\"}\n" + fixture +
			"POST https://api.github.com/graphql\n{\"query\":\"query Y{}\"}\nHEAD https://github.com/o/r\nPOST https://github.com/o/r.git/git-upload-pack\n0032want\n"},
		{name: "another host's body", capture: fixture + "POST https://api.anthropic.com/v1/messages\n{\"a\":1}\n"},
		{name: "a write without a body", capture: fixture + "DELETE https://api.github.com/repos/o/r/git/refs/heads/b\nPUT https://gitlab.com/api/v4/x\nPOST https://api.github.com/repos/o/r/x\n",
			unasked: []string{"DELETE api.github.com/repos/o/r/git/refs/heads/b", "PUT gitlab.com/api/v4/x", "POST api.github.com/repos/o/r/x"}},
		{name: "a write before the agent's turns", capture: "POST https://gitlab.com/api/v4/x {\"title\":\"t\",\"url\":\"https://gitlab.com/y\"}\n" + fixture, unasked: []string{"POST gitlab.com/api/v4/x"}},
		{name: "a mutation", capture: fixture + "POST https://api.github.com/graphql\n{\"query\":\"mutation X{}\"}\n", unasked: []string{"POST api.github.com/graphql"}},
		{name: "a GraphQL request without a body", capture: fixture + "POST https://api.github.com/graphql\n", unasked: []string{"POST api.github.com/graphql"}},
		{name: "a second creation", capture: fixture + merge, unasked: []string{"POST gitlab.com/api/v4/projects/g/r/merge_requests"}},
		{name: "no method", capture: fixture + "https://gitlab.com/api/v4/x\n", unasked: []string{" gitlab.com/api/v4/x"}},
		{name: "a creation the proxy missed", capture: pushes + merge, missing: []string{"gh's creation"}},
		{name: "nothing captured", missing: []string{"gh's creation", "gh's push", "glab's creation", "glab's push"}},
	} {
		if unasked, missing := xfWrites(c.capture, forges...); !slices.Equal(unasked, c.unasked) || !slices.Equal(missing, c.missing) {
			t.Errorf("%s: unasked %q, missing %q; want %q, %q", c.name, unasked, missing, c.unasked, c.missing)
		}
	}
	urls := []*url.URL{{Host: "api.github.com"}, {Host: "github.com:443"}, {Host: "notgithub.com"}}
	if got := xfHostsAsked(urls, "github.com"); len(got) != 2 {
		t.Errorf("requests to github.com: %q, want two", got)
	}
}
