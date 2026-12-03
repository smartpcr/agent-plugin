package sessions

import (
	"context"
	"errors"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// SkillCandidate is one skill completion: the name the user types after "/"
// and the source class of the skill that answers it.
type SkillCandidate struct {
	Name   string
	Source skill.Class
}

// SkillSource is the candidates of completions/skill (H-6, DH-D-CONTEXT-9):
// the skills a user may invoke in a session whose name starts with prefix.
type SkillSource interface {
	Skills(ctx context.Context, id session.ID, prefix string) ([]SkillCandidate, error)
}

// CatalogueSkills is the SkillSource over the skill catalogue (C107): the
// user-invocable winners of the registry's snapshot at the session's working
// directory, in the catalogue's order, whose name starts with prefix. A
// session without a working directory sees the skills of every source but
// the project.
func CatalogueSkills(st func() (store.Store, bool), reg func() (skill.Registry, bool)) SkillSource {
	return catalogueSkills{st, reg}
}

type catalogueSkills struct {
	st  func() (store.Store, bool)
	reg func() (skill.Registry, bool)
}

func (c catalogueSkills) Skills(ctx context.Context, id session.ID, prefix string) ([]SkillCandidate, error) {
	st, ok := c.st()
	if !ok || st == nil {
		return nil, errors.New("routes/sessions: no session store")
	}
	reg, ok := c.reg()
	if !ok || reg == nil {
		return nil, errors.New("routes/sessions: no skill registry")
	}
	sum, err := st.Stat(ctx, string(id))
	if err != nil {
		return nil, err
	}
	cat, err := reg.Snapshot(ctx, skill.View{Dir: sum.Header.Cwd})
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimPrefix(prefix, "/")
	out := []SkillCandidate{}
	for _, e := range cat.Entries {
		if e.UserInvocable && strings.HasPrefix(e.Name, prefix) {
			out = append(out, SkillCandidate{Name: e.Name, Source: e.Class})
		}
	}
	return out, nil
}
