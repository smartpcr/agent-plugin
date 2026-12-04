package sessions

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
)

// The completion kinds the composer island asks (DH-D-UICHAT-3): the "/" menu
// and the "@" menu of complete.Registry.
const (
	CompletionCommand = "command"
	CompletionMention = "mention"
)

// menuJSON is a complete.Menu as the island reads it.
type menuJSON struct {
	Trigger string      `json:"trigger"`
	Groups  []groupJSON `json:"groups"`
}

type groupJSON struct {
	Name       string          `json:"name"`
	Failed     bool            `json:"failed,omitempty"`
	Candidates []candidateJSON `json:"candidates"`
}

type candidateJSON struct {
	Kind   string `json:"kind"`
	Token  string `json:"token"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Drill  bool   `json:"drill,omitempty"`
}

// menu answers the registry's menu of trigger for ?q= (and ?drill=), the
// session mentions cut to the sessions the principal may list.
func (h *handlers) completionMenu(rq *web.Request, trigger rune) web.Response {
	reg, bad := need(h.d.Complete, "completion registry")
	if bad != nil {
		return bad
	}
	m, err := reg.Menu(rq.Context(), trigger, complete.Query{
		Principal: rq.Principal(), Session: sessionOf(rq), Text: query1(rq, "q"), Drill: query1(rq, "drill"),
		Sessions: rq.Filter(access.ResourceSession),
	})
	if err != nil {
		if errors.Is(err, complete.ErrInvalid) {
			return &web.Problem{Status: http.StatusNotFound, Detail: "no completion trigger"}
		}
		return h.fail(rq, err)
	}
	out := menuJSON{Trigger: string(trigger), Groups: []groupJSON{}}
	for _, g := range m.Groups {
		gj := groupJSON{Name: g.Name, Failed: g.Failed, Candidates: []candidateJSON{}}
		for _, c := range g.Candidates {
			gj.Candidates = append(gj.Candidates, candidateJSON{Kind: string(c.Kind), Token: c.Token, Label: c.Label, Detail: c.Detail, Drill: c.Drill})
		}
		out.Groups = append(out.Groups, gj)
	}
	return answerJSON(out)
}

// CompletionSources are the host's "/" and "@" sources over the session
// routes' own backends, each looked up when asked: the skills a user may
// invoke (Commands), the files under the session's working directory (Files)
// and the other sessions the principal may list (Sessions; the session's own
// subagents under Subagents).
func CompletionSources(skills func() (SkillSource, bool), files func() (FileSource, bool), q func() (*query.Service, bool)) []complete.Source {
	return []complete.Source{skillSource{skills}, fileSource{files}, sessionSource{q}}
}

type skillSource struct{ get func() (SkillSource, bool) }

func (skillSource) Trigger() rune { return complete.Command }
func (skillSource) Group() string { return complete.GroupCommands }
func (s skillSource) Candidates(ctx context.Context, q complete.Query) ([]complete.Candidate, error) {
	src, ok := s.get()
	if !ok || src == nil {
		return nil, errors.New("routes/sessions: no skill catalogue")
	}
	found, err := src.Skills(ctx, q.Session, "")
	if err != nil {
		return nil, err
	}
	all := make([]complete.Candidate, 0, len(found))
	for _, c := range found {
		all = append(all, complete.Candidate{Kind: complete.KindSkill, Token: "/" + c.Name, Label: c.Name, Detail: string(c.Source)})
	}
	return complete.Rank(all, strings.TrimPrefix(q.Text, "/"), func(c complete.Candidate) string { return c.Label }), nil
}

type fileSource struct{ get func() (FileSource, bool) }

func (fileSource) Trigger() rune { return complete.Mention }
func (fileSource) Group() string { return complete.GroupFiles }
func (s fileSource) Candidates(ctx context.Context, q complete.Query) ([]complete.Candidate, error) {
	src, ok := s.get()
	if !ok || src == nil {
		return nil, errors.New("routes/sessions: no file source")
	}
	prefix := q.Text
	if q.Drill != "" {
		prefix = strings.TrimPrefix(q.Drill, "@")
	}
	items, err := src.Files(ctx, q.Session, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]complete.Candidate, 0, len(items))
	for _, p := range items {
		out = append(out, complete.Candidate{Kind: complete.KindFile, Token: "@" + p, Label: p, Drill: strings.HasSuffix(p, "/")})
	}
	return out, nil
}

type sessionSource struct{ get func() (*query.Service, bool) }

func (sessionSource) Trigger() rune { return complete.Mention }
func (sessionSource) Group() string { return complete.GroupSessions }
func (s sessionSource) Candidates(ctx context.Context, q complete.Query) ([]complete.Candidate, error) {
	if q.Drill != "" {
		return nil, nil
	}
	svc, ok := s.get()
	if !ok || svc == nil {
		return nil, errors.New("routes/sessions: no session query")
	}
	p, err := svc.List(ctx, query.ListOptions{})
	if err != nil {
		return nil, err
	}
	var all []complete.Candidate
	for _, e := range p.Entries {
		if e.ID == q.Session || !q.Sessions.Allows(string(e.ID)) {
			continue
		}
		label := sessionLabel(e.Summary.Preview, string(e.ID))
		c := complete.Candidate{Kind: complete.KindSession, Token: SessionLink(label, string(e.ID)), Label: label, Detail: string(e.ID)}
		if e.Header.Origin == "subagent" && e.Header.Creator == string(q.Session) {
			c.Kind, c.Group = complete.KindSubagent, complete.GroupSubagents
		}
		all = append(all, c)
	}
	return complete.Rank(all, q.Text, func(c complete.Candidate) string { return c.Label + " " + c.Detail }), nil
}

// maxSessionLabel bounds a session mention's label, in runes.
const maxSessionLabel = 40

// sessionLabel is the label of a session mention: its first prompt, on one
// line, cut to maxSessionLabel runes, with brackets dropped so the link stays
// one token; the id when the session has no prompt.
func sessionLabel(preview, id string) string {
	l := strings.Join(strings.Fields(strings.NewReplacer("[", " ", "]", " ").Replace(preview)), " ")
	if r := []rune(l); len(r) > maxSessionLabel {
		l = strings.TrimSpace(string(r[:maxSessionLabel])) + "…"
	}
	if l == "" {
		return id
	}
	return l
}

// SessionLink is the canonical token of a session mention: "@", the label in
// brackets and the dsh-session: address in parentheses (ui-chat.md §1).
func SessionLink(label, id string) string { return "@[" + label + "](dsh-session:" + id + ")" }
