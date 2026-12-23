package sessions

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/sessionref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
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

// CommandList is the registered commands (human/command.Registry.List) visible
// to a session: its live agent's scope, else the global layer; false while no
// command registry is mounted.
type CommandList func(sid session.ID) ([]command.Command, bool)

// CompletionSources are the host's "/" and "@" sources over the session
// routes' own backends, each looked up when asked: the registered commands and
// the skills a user may invoke (Commands), the files under the session's
// working directory (Files) and the other sessions the principal may list
// (Sessions; the session's own subagents under Subagents).
func CompletionSources(commands CommandList, skills func() (SkillSource, bool), files func() (FileSource, bool), q func() (*query.Service, bool)) []complete.Source {
	return []complete.Source{slashSource{commands, skills}, fileSource{files}, sessionSource{q}}
}

// slashSource is the "/" menu: the registered commands, then the skills a user
// may invoke under names no command takes, ranked together. It fails only when
// neither catalogue answers; an owner-only command is offered to the owner only.
type slashSource struct {
	commands CommandList
	skills   func() (SkillSource, bool)
}

func (slashSource) Trigger() rune { return complete.Command }
func (slashSource) Group() string { return complete.GroupCommands }
func (s slashSource) Candidates(ctx context.Context, q complete.Query) ([]complete.Candidate, error) {
	var all []complete.Candidate
	taken := map[string]bool{}
	var cmds []command.Command
	haveCmds := false
	if s.commands != nil {
		cmds, haveCmds = s.commands(q.Session)
	}
	for _, c := range cmds {
		if c.OwnerOnly && !q.Principal.IsOwner() {
			continue
		}
		taken[c.Name] = true
		all = append(all, complete.Candidate{Kind: complete.KindCommand, Token: "/" + c.Name, Label: c.Name, Detail: c.Summary})
	}
	src, ok := s.skills()
	if ok && src != nil {
		found, err := src.Skills(ctx, q.Session, "")
		if err != nil {
			return nil, err
		}
		for _, c := range found {
			if !taken[c.Name] {
				all = append(all, complete.Candidate{Kind: complete.KindSkill, Token: "/" + c.Name, Label: c.Name, Detail: string(c.Source)})
			}
		}
	} else if !haveCmds {
		return nil, errors.New("routes/sessions: no command registry and no skill catalogue")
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
	var all []complete.Candidate
	needle := strings.ToLower(q.Text)
	o := query.ListOptions{Limit: query.MaxLimit}
	// Page newest first until enough rows match, the listing ends or the
	// registry's deadline (ctx) cuts it: an older match is still offered when
	// the newer sessions do not match or may not be listed.
	for pages := 0; pages < maxSessionPages && len(all) < maxSessionMatches; pages++ {
		p, err := svc.List(ctx, o)
		if err != nil {
			if len(all) > 0 && ctx.Err() != nil {
				break
			}
			return nil, err
		}
		for _, e := range p.Entries {
			if e.ID == q.Session || !q.Sessions.Allows(string(e.ID)) {
				continue
			}
			label := sessionLabel(e.Summary.Preview, string(e.ID))
			if needle != "" && !strings.Contains(strings.ToLower(label+" "+string(e.ID)), needle) {
				continue
			}
			c := complete.Candidate{Kind: complete.KindSession, Token: SessionLink(label, string(e.ID)), Label: label, Detail: string(e.ID)}
			if e.Header.Origin == "subagent" && e.Header.Creator == string(q.Session) {
				c.Kind, c.Group = complete.KindSubagent, complete.GroupSubagents
			}
			all = append(all, c)
		}
		if p.Next == "" {
			break
		}
		o.Cursor = p.Next
	}
	titles := complete.Rank(all, q.Text, func(c complete.Candidate) string { return c.Label + " " + c.Detail })
	// Then the sessions found only by words of their messages (DH-D-CONTEXT-12),
	// below every title match.
	offered := map[session.ID]bool{q.Session: true}
	for _, c := range all {
		offered[session.ID(c.Detail)] = true
	}
	bodies, err := sessionref.BodyMatches(ctx, svc, q.Text, func(id session.ID) bool {
		return offered[id] || !q.Sessions.Allows(string(id))
	})
	if err != nil {
		if ctx.Err() != nil {
			return titles, nil
		}
		return nil, err
	}
	for _, b := range bodies {
		label := sessionLabel(b.Title, string(b.ID))
		titles = append(titles, complete.Candidate{Kind: complete.KindSession, Token: SessionLink(label, string(b.ID)), Label: label, Detail: string(b.ID)})
	}
	return titles, nil
}

// A session mention search reads at most maxSessionPages pages of
// query.MaxLimit and stops once maxSessionMatches sessions match.
const (
	maxSessionPages   = 50
	maxSessionMatches = 100
)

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
