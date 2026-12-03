package driver_test

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	secretfile "github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
)

// memWriter is a writable secret source holding nothing; Unset only succeeds.
type memWriter struct{}

func (memWriter) Origin() string { return "file" }
func (memWriter) Lookup(context.Context, secret.Ref) (secret.Value, bool, error) {
	return secret.Value{}, false, nil
}
func (memWriter) Set(context.Context, secret.Ref, secret.Value, string) (string, error) {
	return "1", nil
}
func (memWriter) Unset(context.Context, secret.Ref) error { return nil }
func (memWriter) Stat(context.Context, secret.Ref) (secret.Stat, error) {
	return secret.Stat{Revision: secret.RevisionAbsent}, nil
}
func (memWriter) Stored(context.Context) ([]secret.Ref, error) { return nil, nil }

// mapSource is a writable secret source over a map that two stores share, as
// two processes share the home's store.
type mapSource struct {
	mu sync.Mutex
	m  map[secret.Ref]string
}

func (*mapSource) Origin() string { return "file" }
func (s *mapSource) Lookup(_ context.Context, r secret.Ref) (secret.Value, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[r]
	return secret.NewValue(v), ok, nil
}
func (s *mapSource) Set(_ context.Context, r secret.Ref, v secret.Value, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[r] = v.Reveal()
	return "1", nil
}
func (s *mapSource) Unset(_ context.Context, r secret.Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, r)
	return nil
}
func (*mapSource) Stat(context.Context, secret.Ref) (secret.Stat, error) {
	return secret.Stat{Revision: secret.RevisionAbsent}, nil
}
func (*mapSource) Stored(context.Context) ([]secret.Ref, error) { return nil, nil }

// DH-T-LLM-14: unsetting an account credential cancels the turn of every agent
// whose request header in force names it, mid tool call and with the model
// provider already removed, and the agent keeps its parked input; an agent
// whose header names the same reference as an API key runs on. The watch is
// set before human.secrets is provided, as a tree that loads it later does.
func TestSignOutCancelsAgentsByTheirLoggedCredential(t *testing.T) {
	testSignOut(t, signOutLocal)
}

// DH-T-LLM-14, another process: the account grant is deleted through a second
// store over the same source between model attempts, while no lease is held
// on it; the driver's store sees it on Refresh and the same cancel follows.
func TestSignOutByAnotherProcessCancelsOnRefresh(t *testing.T) {
	testSignOut(t, signOutRefresh)
}

// DH-T-LLM-14, another process, as mounted: the driver's store and the other
// process's are file stores over one secrets directory, and human.secrets'
// RefreshOnChange follows it through a real util.watch service. The other
// process deleting the grant cancels the account agent with no Refresh called
// by the test.
func TestSignOutByAnotherProcessReachesTheDriverThroughTheStoreWatch(t *testing.T) {
	testSignOut(t, signOutWatched)
}

type signOutMode int

const (
	signOutLocal   signOutMode = iota // the driver's own store unsets
	signOutRefresh                    // another store unsets; the test calls Refresh
	signOutWatched                    // another file store unsets; the directory watch refreshes
)

func testSignOut(t *testing.T, mode signOutMode) {
	started, ended := make(chan string, 4), make(chan string, 4)
	block := tools.Define(tools.Spec[textIn, string]{
		Name: "block", Description: "Tool block.",
		Run: func(ctx context.Context, in textIn, _ tools.Run) (string, error) {
			started <- in.Text
			<-ctx.Done()
			ended <- in.Text
			return "", ctx.Err()
		},
		Overlap: func(textIn) tools.Overlap { return tools.Free },
	})
	m := &credModels{}
	l := newLife(t, lifeOptions{
		tools:  []*tools.Declaration{block},
		models: func(d driver.Models) driver.Models { m.Models = d; return m },
		turns: []fakemodel.Turn{
			fakemodel.Calls(fakemodel.Tool("c1", "block", `{"text":"account"}`)),
			fakemodel.Calls(fakemodel.Tool("c2", "block", `{"text":"api-key"}`)),
		},
	})
	ref := secret.MustParse("secret://deepseek/account")
	shared := &mapSource{m: map[secret.Ref]string{ref: "acct-grant-FAKE"}}
	store, other := secret.NewStore(memWriter{}), secret.NewStore(shared)
	dir := ""
	switch mode {
	case signOutRefresh:
		store = secret.NewStore(shared)
	case signOutWatched:
		h := home.New(filepath.Join(t.TempDir(), "home"))
		must(0, home.Ensure(h))
		dir = h.Secrets()
		store, other = secret.NewStore(secretfile.New(dir, secretfile.Options{})), secret.NewStore(secretfile.New(dir, secretfile.Options{}))
		must(other.Set(bg, ref, secret.NewValue("acct-grant-FAKE"), secret.AnyRevision))
	}
	signOut := must(driver.WatchSignOut(l.drvCtx, l.reg))
	must(0, must(l.root.Apply("secrets", func(c *cordis.Context) error {
		if _, err := secret.Key.Provide(c, store); err != nil || dir == "" {
			return err
		}
		svc := watch.New(watch.Options{})
		t.Cleanup(func() { svc.Close() })
		if _, err := watch.Key.Provide(c, watch.Owned(svc)); err != nil {
			return err
		}
		_, err := secretfile.RefreshOnChange(c, dir, store)
		return err
	})).Wait())
	must(0, signOut.Wait())

	_, owner := l.fiber("owner")
	run := func(id, text string, cred vocab.Credential) agent.Agent {
		t.Helper()
		m.cred.Store(&cred)
		a := must(l.create(owner, id, nil)).Agent()
		must(agent.Send(bg, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}))
		select {
		case got := <-started:
			if got != text {
				t.Fatalf("%s started the tool of %s", id, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never reached its tool call", id)
		}
		return a
	}
	acct := run("acct", "account", vocab.Credential{Kind: "account", Ref: ref.String(), Origin: "https://api.deepseek.com"})
	key := run("key", "api-key", vocab.Credential{Kind: "api-key", Ref: ref.String(), Origin: "https://api.deepseek.com"})
	must(agent.Send(bg, acct, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "queued"}))

	l.route.Close()
	switch mode {
	case signOutRefresh:
		must(store.Refresh(bg))
		if st := acct.Status(); st == agent.StatusIdle {
			t.Fatalf("a Refresh with nothing changed stopped the account agent: %s", st)
		}
		must(0, other.Unset(bg, ref))
		must(store.Refresh(bg))
	case signOutWatched:
		must(0, other.Unset(bg, ref))
	default:
		must(0, store.Unset(bg, ref))
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	must(0, agent.WaitIdle(ctx, acct))
	evs := must(acct.Session().Read(bg, 0, 0))
	if got := turnEnds(t, evs); len(got) != 1 || got[0].Kind != event.ReasonAborted || got[0].Cause != string(agent.CauseExtension) {
		t.Fatalf("turn/end %+v, want one aborted{extension}", got)
	}
	in, _ := agent.InboxOf(acct)
	var parked []string
	for _, p := range in.Pending(agent.ListNextTurn) {
		parked = append(parked, p.Text)
	}
	if !slices.Equal(parked, []string{"queued"}) {
		t.Fatalf("parked input %v, want [queued]", parked)
	}
	select {
	case got := <-ended:
		if got != "account" {
			t.Fatalf("sign-out ended the tool call of %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the account agent's tool call was not cancelled")
	}
	select {
	case got := <-ended:
		t.Fatalf("the tool call of %s ended without a sign-out of its credential", got)
	case <-time.After(100 * time.Millisecond):
	}
	if st := key.Status(); st == agent.StatusIdle {
		t.Fatalf("the api-key agent is %s", st)
	}
}
