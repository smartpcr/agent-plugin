package sessions_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
)

// DH-T-UICHAT-9 over the host's own sources: completions/command is the "/"
// menu of the skills a user may invoke, completions/mention the "@" menu of the
// session's files, then the other sessions as canonical session links; a
// failed source is a named, empty group and the others are still listed.
func TestCompletionMenus(t *testing.T) {
	r := root(t)
	st, svc := seed(t, r, "reply")
	h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s2", Cwd: t.TempDir()}}))
	msg := must(vocab.RestoreMessage("u2", vocab.RoleUser, nil, vocab.TextBlock("Fix the login flow")))
	must(h.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	child := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s3", Origin: "subagent", Creator: "s1"}}))
	task := must(vocab.RestoreMessage("u3", vocab.RoleUser, nil, vocab.TextBlock("Read the logs")))
	must(child.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: task}))))
	if err := child.Close(bg); err != nil {
		t.Fatal(err)
	}
	reg := skill.New(skill.Config{}, nil)
	must(reg.RegisterProvider(r, skill.Static(userSkill("compact", true), userSkill("commit", true), userSkill("review", true), userSkill("config", false)),
		skill.ProviderOptions{Name: "test.user", Class: skill.ClassUser}))
	skills := func() (sessions.SkillSource, bool) {
		return sessions.CatalogueSkills(func() (session.Service, bool) { return svc, true }, func() (skill.Registry, bool) { return reg, true }), true
	}
	// Registered commands: "commit" takes the skill's name, "compose" is owner-only.
	cmdReg := command.NewRegistry(scope.NewTable(r))
	run := func(context.Context, command.Call) (string, error) { return "", nil }
	for _, c := range []command.Command{{Name: "commit", Summary: "Commit the work", Run: run}, {Name: "compose", OwnerOnly: true, Run: run}, {Name: "status", Run: run}} {
		if _, err := cmdReg.Register(r, c); err != nil {
			t.Fatal(err)
		}
	}
	cmds := func(session.ID) ([]command.Command, bool) { return cmdReg.List(scope.Key{}), true }
	files := &fakeFiles{}
	q := func() (*query.Service, bool) { return query.New(st), true }
	cr := complete.New(complete.Config{})
	for _, s := range sessions.CompletionSources(cmds, skills, func() (sessions.FileSource, bool) { return files, true }, q) {
		must0(cr.Register(r, s))
	}
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return fakeCommands{}, true },
		Complete: func() (*complete.Registry, bool) { return cr, true },
	}
	routes := table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	kinds := map[string]string{}
	menu := func(path string) (int, map[string][]string, []string) {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var m struct {
			Groups []struct {
				Name       string
				Failed     bool
				Candidates []struct{ Token, Kind string }
			}
		}
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
				t.Fatalf("%s: %v in %s", path, err, rec.Body)
			}
		}
		tokens, order := map[string][]string{}, []string{}
		for _, g := range m.Groups {
			order = append(order, g.Name)
			if g.Failed {
				tokens[g.Name] = nil
				continue
			}
			for _, c := range g.Candidates {
				tokens[g.Name] = append(tokens[g.Name], c.Token)
				kinds[c.Token] = c.Kind
			}
		}
		return rec.Code, tokens, order
	}

	code, got, order := menu("/sessions/s1/completions/command?q=com")
	if code != http.StatusOK || !slices.Equal(order, []string{complete.GroupCommands}) ||
		!slices.Equal(got[complete.GroupCommands], []string{"/commit", "/compact", "/compose"}) ||
		kinds["/commit"] != string(complete.KindCommand) || kinds["/compact"] != string(complete.KindSkill) {
		t.Fatalf("/com: %d %v %v %v", code, order, got, kinds)
	}
	// An owner-only command is not offered to anyone else.
	guest, err := sessions.CompletionSources(cmds, skills, nil, nil)[0].Candidates(bg, complete.Query{Principal: access.Principal{Kind: "guest"}, Session: "s1", Text: "com"})
	if err != nil || slices.ContainsFunc(guest, func(c complete.Candidate) bool { return c.Token == "/compose" }) || len(guest) != 2 {
		t.Fatalf("guest /com: %v %v", guest, err)
	}
	code, got, order = menu("/sessions/s1/completions/mention?q=a/ma")
	if code != http.StatusOK || files.prefix != "a/ma" || !slices.Equal(order, []string{complete.GroupFiles}) ||
		!slices.Equal(got[complete.GroupFiles], []string{"@a/main.go", "@a/main_test.go"}) {
		t.Fatalf("@a/ma: %d %v %v (prefix %q)", code, order, got, files.prefix)
	}
	// The session's own subagent comes before the other sessions; s1 is not
	// offered to itself; a session link names its id, never a rebuilt title.
	code, got, order = menu("/sessions/s1/completions/mention?q=s")
	if code != http.StatusOK || !slices.Equal(order, []string{complete.GroupFiles, complete.GroupSubagents, complete.GroupSessions}) ||
		!slices.Equal(got[complete.GroupSubagents], []string{"@[s3](dsh-session:s3)"}) ||
		len(got[complete.GroupSessions]) != 1 || !strings.HasSuffix(got[complete.GroupSessions][0], "](dsh-session:s2)") {
		t.Fatalf("@s: %d %v %v", code, order, got)
	}

	// The skill catalogue gone: its group fails by name, the files still answer.
	failed := complete.New(complete.Config{})
	for _, s := range sessions.CompletionSources(nil, func() (sessions.SkillSource, bool) { return nil, false },
		func() (sessions.FileSource, bool) { return files, true }, func() (*query.Service, bool) { return nil, false }) {
		must0(failed.Register(r, s))
	}
	d.Complete = func() (*complete.Registry, bool) { return failed, true }
	routes = table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	if code, got, order = menu("/sessions/s1/completions/command?q="); code != http.StatusOK || !slices.Equal(order, []string{complete.GroupCommands}) || got[complete.GroupCommands] != nil {
		t.Fatalf("failed skills: %d %v %v", code, order, got)
	}
	if code, got, order = menu("/sessions/s1/completions/mention?q=a/"); code != http.StatusOK ||
		!slices.Equal(order, []string{complete.GroupFiles, complete.GroupSessions}) || len(got[complete.GroupFiles]) != 2 || got[complete.GroupSessions] != nil {
		t.Fatalf("failed sessions: %d %v %v", code, order, got)
	}

	// Without the registry both menus are 503.
	d.Complete = nil
	routes = table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	if code, _, _ = menu("/sessions/s1/completions/mention?q="); code != http.StatusServiceUnavailable {
		t.Fatalf("no registry: %d, want 503", code)
	}
}

// The "@" session search reads past the first page of the listing: with more
// than a page (query.MaxLimit) of newer sessions that do not match, the one
// older session that does is still offered.
func TestSessionMentionsSearchPastThePage(t *testing.T) {
	r := root(t)
	st, svc := seed(t, r, "reply")
	prompt := func(id string) {
		h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
		m := must(vocab.RestoreMessage("u-"+id, vocab.RoleUser, nil, vocab.TextBlock("note")))
		must(h.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))))
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
	}
	prompt("deploy-old")
	for i := range query.MaxLimit + 5 {
		prompt(fmt.Sprintf("n%03d", i))
	}
	cr := complete.New(complete.Config{})
	must0(cr.Register(r, sessions.CompletionSources(nil, nil, nil, func() (*query.Service, bool) { return query.New(st), true })[2]))
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return fakeCommands{}, true },
		Complete: func() (*complete.Registry, bool) { return cr, true },
	}
	rec := httptest.NewRecorder()
	table(t, r, d, access.Stores{Sessions: query.New(st)}, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/s1/completions/mention?q=deploy", nil))
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Count(body, `"token"`) != 1 || !strings.Contains(body, "(dsh-session:deploy-old)") {
		t.Fatalf("@deploy: %d %s, want only deploy-old", rec.Code, body)
	}
}

// Scenario: Body words rank below titles (DH-S-49 step 49.10). Given a store
// where session A is titled "deploy" and session B mentions "deploy" only in a
// message body, When @deploy candidates are listed, Then A is first and B
// second, each once.
func TestSessionMentionsRankBodyWordsBelowTitles(t *testing.T) {
	r := root(t)
	st, svc := seed(t, r, "reply")
	talk := func(id string, texts ...string) {
		h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
		for i, s := range texts {
			role, d := vocab.RoleUser, func(m vocab.Message) (event.Draft, error) {
				return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
			}
			if i%2 == 1 {
				role, d = vocab.RoleAssistant, func(m vocab.Message) (event.Draft, error) {
					return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
				}
			}
			must(h.Append(bg, must(d(must(vocab.RestoreMessage(fmt.Sprintf("%s-%d", id, i), role, nil, vocab.TextBlock(s)))))))
		}
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
	}
	talk("sb", "check the logs", "we deploy on friday", "the deploy failed")
	talk("sa", "deploy", "done")
	cr := complete.New(complete.Config{})
	must0(cr.Register(r, sessions.CompletionSources(nil, nil, nil, func() (*query.Service, bool) { return query.New(st), true })[2]))
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return fakeCommands{}, true },
		Complete: func() (*complete.Registry, bool) { return cr, true },
	}
	rec := httptest.NewRecorder()
	table(t, r, d, access.Stores{Sessions: query.New(st)}, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/s1/completions/mention?q=deploy", nil))
	var menu struct {
		Groups []struct{ Candidates []struct{ Token string } }
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &menu) != nil {
		t.Fatalf("@deploy: %d %s", rec.Code, rec.Body)
	}
	var got []string
	for _, g := range menu.Groups {
		for _, c := range g.Candidates {
			got = append(got, c.Token)
		}
	}
	if want := []string{"@[deploy](dsh-session:sa)", "@[check the logs](dsh-session:sb)"}; !slices.Equal(got, want) {
		t.Fatalf("@deploy: %v, want %v", got, want)
	}
}

func must0(err error) {
	if err != nil {
		panic(err)
	}
}
