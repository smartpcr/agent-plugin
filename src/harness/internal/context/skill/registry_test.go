package skill_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func def(name, desc, body string) skill.Definition {
	return skill.Definition{Entry: skill.Entry{Candidate: skill.Candidate{Name: name, Description: desc, ModelInvocable: true, UserInvocable: true}}, Body: skill.Body{Text: body}}
}

// scripted lists what next returns, counting calls.
type scripted struct {
	calls atomic.Int32
	next  func() (skill.Observation, error)
}

func (s *scripted) List(context.Context, skill.Lookup) (skill.Observation, error) {
	s.calls.Add(1)
	return s.next()
}

func (s *scripted) Load(context.Context, skill.Lookup, skill.Candidate) (skill.Body, error) {
	return skill.Body{Text: "scripted"}, nil
}

func listed(c skill.Candidate) func() (skill.Observation, error) {
	return func() (skill.Observation, error) { return skill.Observation{Candidates: []skill.Candidate{c}}, nil }
}

func register(t *testing.T, c *cordis.Context, r *skill.Service, p skill.Provider, o skill.ProviderOptions) *cordis.EffectHandle {
	t.Helper()
	h, err := r.RegisterProvider(c, p, o)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func snapshot(t *testing.T, r *skill.Service) skill.Catalogue {
	t.Helper()
	cat, err := r.Snapshot(context.Background(), skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// Precedence is class, then rank, then registration order, whatever order the
// providers register in; every loser is listed as shadowed with its winner's
// class; an invalid definition is skipped and hides nothing.
//
//dsh:test DH-T-CONTEXT-19
func TestPrecedenceAndShadowed(t *testing.T) {
	c := cordis.New()
	t.Cleanup(c.Dispose)
	r := skill.New(skill.Default(), nil)
	register(t, c, r, skill.Static(def("review", "embedded review", "e"), def("lint", "embedded lint", "l")), skill.ProviderOptions{Name: "bin", Class: skill.ClassEmbedded})
	register(t, c, r, skill.Static(def("review", "user review", "u")), skill.ProviderOptions{Name: "user", Class: skill.ClassUser})
	register(t, c, r, skill.Static(def("review", "plugin b", "b")), skill.ProviderOptions{Name: "plugin-b", Class: skill.ClassPlugin, Rank: 2})
	register(t, c, r, skill.Static(def("review", "plugin a", "a"), def("Bad Name", "x", "x"), def("nodesc", "", "x")), skill.ProviderOptions{Name: "plugin-a", Class: skill.ClassPlugin, Rank: 1})
	register(t, c, r, skill.Static(def("review", "project review", "p")), skill.ProviderOptions{Name: "project", Class: skill.ClassProject})

	cat := snapshot(t, r)
	var names []string
	for _, e := range cat.Entries {
		names = append(names, e.Name+"@"+e.Provider)
	}
	if !slices.Equal(names, []string{"lint@bin", "review@project"}) {
		t.Fatalf("entries = %v", names)
	}
	var shadowed []string
	for _, e := range cat.Shadowed {
		if e.ShadowedBy != skill.ClassProject {
			t.Errorf("%s shadowed by %q", e.Provider, e.ShadowedBy)
		}
		shadowed = append(shadowed, e.Provider)
	}
	if !slices.Equal(shadowed, []string{"user", "plugin-a", "plugin-b", "bin"}) {
		t.Fatalf("shadowed = %v, want precedence order", shadowed)
	}
	var skipped []string
	for _, s := range cat.Skipped {
		skipped = append(skipped, s.Name+":"+s.Reason)
	}
	if !slices.Equal(skipped, []string{"Bad Name:skill/invalid-name", "nodesc:skill/missing-description"}) {
		t.Fatalf("skipped = %v", skipped)
	}
	if cat.Incomplete || len(cat.Providers) != 5 {
		t.Fatalf("incomplete %v, providers %v", cat.Incomplete, cat.Providers)
	}
	d, err := r.Load(context.Background(), skill.View{}, "review", skill.ByModel)
	if err != nil || d.Body.Text != "p" || d.Class != skill.ClassProject {
		t.Fatalf("load review = %+v, %v", d, err)
	}
}

// Providers are asked concurrently under their deadline; a failed call keeps
// the last-good listing as stale, so a lower class never takes the name, and
// one with no last-good listing is failed; both make the catalogue incomplete.
// A listing is reused within MaxAge and asked again after it or Invalidate.
//
//dsh:test DH-T-CONTEXT-19
func TestDeadlineLastGoodAndMaxAge(t *testing.T) {
	c := cordis.New()
	t.Cleanup(c.Dispose)
	now := time.Unix(1000, 0)
	r := skill.New(skill.Config{ProviderTimeout: 50 * time.Millisecond}, func() time.Time { return now })
	proj := &scripted{next: listed(skill.Candidate{Name: "review", Description: "project", ModelInvocable: true})}
	register(t, c, r, proj, skill.ProviderOptions{Name: "project", Class: skill.ClassProject, MaxAge: time.Minute})
	register(t, c, r, skill.Static(def("review", "user", "u")), skill.ProviderOptions{Name: "user", Class: skill.ClassUser})
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	hang := &scripted{next: func() (skill.Observation, error) { <-block; return skill.Observation{}, nil }}
	register(t, c, r, hang, skill.ProviderOptions{Name: "hang", Class: skill.ClassPlugin})

	start := time.Now()
	cat := snapshot(t, r)
	if time.Since(start) > 2*time.Second {
		t.Fatal("a provider that never answers held the snapshot")
	}
	if !cat.Incomplete || cat.Providers[2].State != skill.StateFailed {
		t.Fatalf("hang: incomplete %v, %+v", cat.Incomplete, cat.Providers)
	}
	snapshot(t, r)
	if n := proj.calls.Load(); n != 1 {
		t.Fatalf("within MaxAge the project provider was asked %d times", n)
	}

	proj.next = func() (skill.Observation, error) { return skill.Observation{}, errors.New("disk gone") }
	now = now.Add(2 * time.Minute)
	cat = snapshot(t, r)
	e, ok := cat.Lookup("review")
	if !ok || e.Provider != "project" || cat.Providers[0].State != skill.StateStale || !cat.Incomplete {
		t.Fatalf("after a failed call: %+v %+v", e, cat.Providers[0])
	}

	proj.next = listed(skill.Candidate{Name: "review", Description: "edited", ModelInvocable: true})
	r.Invalidate(c, "project")
	if e, _ := snapshot(t, r).Lookup("review"); e.Description != "edited" {
		t.Fatalf("after Invalidate: %+v", e)
	}
}

// A known name the invoker may not use is refused, not hidden; a disabled
// skill is left out and listed as disabled; a provider that leaves takes its
// names with it.
//
//dsh:test DH-T-CONTEXT-19
func TestLoadPolicyDisabledAndLeaving(t *testing.T) {
	c := cordis.New()
	t.Cleanup(c.Dispose)
	r := skill.New(skill.Config{Disabled: []string{"off"}}, nil)
	human := def("human", "for people", "h")
	human.ModelInvocable = false
	robot := def("robot", "for the model", "r")
	robot.UserInvocable = false
	register(t, c, r, skill.Static(human, robot, def("off", "disabled", "o")), skill.ProviderOptions{Name: "user", Class: skill.ClassUser})
	h := register(t, c, r, skill.Static(def("extra", "leaves", "x")), skill.ProviderOptions{Name: "plugin", Class: skill.ClassPlugin})
	ctx, v := context.Background(), skill.View{}

	for _, tc := range []struct {
		name string
		by   skill.Invoker
		code herr.Reason
	}{
		{"human", skill.ByModel, skill.CodeNotModelInvocable},
		{"robot", skill.ByUser, skill.CodeNotUserInvocable},
		{"off", skill.ByModel, skill.CodeNotFound},
		{"absent", skill.ByModel, skill.CodeNotFound},
		{"../x", skill.ByModel, skill.CodeInvalidName},
	} {
		if _, err := r.Load(ctx, v, tc.name, tc.by); herr.Kind(err) != tc.code {
			t.Errorf("load %s by %s: %v, want %s", tc.name, tc.by, err, tc.code)
		}
	}
	if d, err := r.Load(ctx, v, "human", skill.ByUser); err != nil || d.Body.Text != "h" {
		t.Fatalf("human by user: %+v %v", d, err)
	}
	cat := snapshot(t, r)
	if len(cat.Disabled) != 1 || cat.Disabled[0].Name != "off" {
		t.Fatalf("disabled = %+v", cat.Disabled)
	}
	if _, ok := cat.Lookup("extra"); !ok {
		t.Fatal("extra is not listed")
	}
	before := r.Revision()
	h.Dispose()
	if _, ok := snapshot(t, r).Lookup("extra"); ok || r.Revision() == before {
		t.Fatal("a provider that left still lists its skill")
	}
	if _, err := r.RegisterProvider(c, skill.NoPlugins{}, skill.ProviderOptions{Name: "user", Class: skill.ClassPlugin}); err == nil {
		t.Fatal("a second provider named user was registered")
	}
}
