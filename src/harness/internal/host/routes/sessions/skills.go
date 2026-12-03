package sessions

import (
	"context"
	"errors"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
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
// user-invocable winners of the registry's snapshot at the session's current
// working directory -- the workingDirectory fold of its header and its
// workspace-root/change events, live or stored, the directory the skill tool
// resolves too -- in the catalogue's order, whose name starts with prefix. A
// session without a working directory sees the skills of every source but the
// project.
func CatalogueSkills(sess func() (session.Service, bool), reg func() (skill.Registry, bool)) SkillSource {
	return catalogueSkills{sess, reg}
}

type catalogueSkills struct {
	sess func() (session.Service, bool)
	reg  func() (skill.Registry, bool)
}

func (c catalogueSkills) Skills(ctx context.Context, id session.ID, prefix string) ([]SkillCandidate, error) {
	svc, ok := c.sess()
	if !ok || svc == nil {
		return nil, errors.New("routes/sessions: no session service")
	}
	reg, ok := c.reg()
	if !ok || reg == nil {
		return nil, errors.New("routes/sessions: no skill registry")
	}
	w, err := workdirOf(ctx, svc, id)
	if err != nil {
		return nil, err
	}
	dir := ""
	if w.State == workdir.Available {
		dir = w.Path
	}
	cat, err := reg.Snapshot(ctx, skill.View{Dir: dir})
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

// workdirOf folds the workingDirectory of session id as it is now.
func workdirOf(ctx context.Context, svc session.Service, id session.ID) (workdir.WorkingDirectory, error) {
	var r session.ReadSession
	if s, ok := svc.Get(id); ok {
		r = s
	} else {
		rs, done, err := svc.OpenRead(ctx, id)
		if err != nil {
			return workdir.WorkingDirectory{}, err
		}
		defer done()
		r = rs
	}
	def := workdir.FoldView()
	w := def.Init(r.Header())
	const page = 256
	for from := session.Offset(0); from < r.Len(); {
		evs, err := r.Read(ctx, from, page)
		if err != nil {
			return workdir.WorkingDirectory{}, err
		}
		if len(evs) == 0 {
			break
		}
		for _, ev := range evs {
			if ev.Type() == workdir.ChangeType.Name() {
				w, _ = def.Apply(w, ev)
			}
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	return w, nil
}
