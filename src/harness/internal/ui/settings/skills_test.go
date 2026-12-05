package settings_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

func skillDef(name, desc string) skill.Definition {
	return skill.Definition{Entry: skill.Entry{Candidate: skill.Candidate{Name: name, Description: desc, ModelInvocable: true, UserInvocable: true}},
		Body: skill.Body{Text: desc}}
}

// projectSkills lists a skill named after the session's folder: the project
// class is per working directory.
type projectSkills struct{}

func (projectSkills) List(_ context.Context, l skill.Lookup) (skill.Observation, error) {
	cs := []skill.Candidate{{Name: "review", Description: "project review", ModelInvocable: true}}
	if l.Dir == "/w/alpha" {
		cs = append(cs, skill.Candidate{Name: "alpha-only", Description: "alpha's own", ModelInvocable: true})
	}
	return skill.Observation{Candidates: cs}, nil
}

func (projectSkills) Load(context.Context, skill.Lookup, skill.Candidate) (skill.Body, error) {
	return skill.Body{Text: "x"}, nil
}

type brokenSkills struct{}

func (brokenSkills) List(context.Context, skill.Lookup) (skill.Observation, error) {
	return skill.Observation{}, errors.New("index unreadable")
}

func (brokenSkills) Load(context.Context, skill.Lookup, skill.Candidate) (skill.Body, error) {
	return skill.Body{}, errors.New("index unreadable")
}

// TestSkillsSectionShowsSourcesAndWhy is DH-D-UISET-9: each running session
// lists the skills its folder resolves to with class and provider, then the
// unusable ones and why (shadowed by which class, disabled in settings, a
// refused definition), then each source's state; the folders differ, so the
// lists differ.
func TestSkillsSectionShowsSourcesAndWhy(t *testing.T) {
	c := cordis.New()
	c.Loggers().ClearExporters()
	t.Cleanup(c.Dispose)
	cfg := skill.Default()
	cfg.Disabled = []string{"lint"}
	r := skill.New(cfg, nil)
	for _, p := range []struct {
		p skill.Provider
		o skill.ProviderOptions
	}{
		{projectSkills{}, skill.ProviderOptions{Name: "project", Class: skill.ClassProject}},
		{skill.Static(skillDef("review", "user review"), skillDef("lint", "user lint"), skillDef("Bad Name", "x")), skill.ProviderOptions{Name: "user", Class: skill.ClassUser}},
		{skill.Static(skillDef("deploy", "plugin deploy")), skill.ProviderOptions{Name: "plugin-ops", Class: skill.ClassPlugin}},
		{brokenSkills{}, skill.ProviderOptions{Name: "plugin-broken", Class: skill.ClassPlugin}},
	} {
		if _, err := r.RegisterProvider(c, p.p, p.o); err != nil {
			t.Fatal(err)
		}
	}
	dirs := map[session.ID]string{"s-alpha": "/w/alpha", "s-beta": "/w/beta"}
	d := settings.Deps{
		Skills: func() (skill.Registry, bool) { return r, true },
		Agents: func() []agent.Ref {
			return []agent.Ref{{Session: "s-alpha", Incarnation: 1}, {Session: "s-beta", Incarnation: 1}, {Session: "s-lost", Incarnation: 1}}
		},
		Folder: func(_ context.Context, id session.ID) (string, error) {
			if dir, ok := dirs[id]; ok {
				return dir, nil
			}
			return "", errors.New("no folder for " + string(id))
		},
	}
	for _, lang := range []string{"en", "zh"} {
		h, err := settings.SkillCards(context.Background(), ui.Req{Lang: lang}, d)
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, "skills-"+lang, h.String())
	}
	h, _ := settings.SkillCards(context.Background(), ui.Req{Lang: "en"}, d)
	s := h.String()
	for _, want := range []string{
		`id="skill-s-alpha-ok-review" data-skill="review" data-class="project" data-provider="project" data-state="ok"`,
		`id="skill-s-alpha-ok-alpha-only"`,
		`id="skill-s-alpha-ok-deploy" data-skill="deploy" data-class="plugin" data-provider="plugin-ops"`,
		`id="skill-s-alpha-shadowed-review" data-skill="review" data-class="user"`,
		`id="skill-s-alpha-disabled-lint"`,
		`id="skill-s-alpha-skipped-0" data-skill="Bad Name" data-class="" data-provider="user" data-state="skipped"`,
		`data-source="plugin-broken" data-state="failed"`,
		`id="skill-s-beta-ok-review"`,
		`id="skills-s-lost-problem"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in:\n%s", want, s)
		}
	}
	if strings.Contains(s, `id="skill-s-beta-ok-alpha-only"`) {
		t.Errorf("beta lists alpha's project skill:\n%s", s)
	}
	off, _ := settings.SkillCards(context.Background(), ui.Req{Lang: "en"}, settings.Deps{})
	if !strings.Contains(off.String(), `id="skills-off"`) {
		t.Errorf("without the registry:\n%s", off)
	}
}
