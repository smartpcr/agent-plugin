package sessions_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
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
	files := &fakeFiles{}
	q := func() (*query.Service, bool) { return query.New(st), true }
	cr := complete.New(complete.Config{})
	for _, s := range sessions.CompletionSources(skills, func() (sessions.FileSource, bool) { return files, true }, q) {
		must0(cr.Register(r, s))
	}
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return fakeCommands{}, true },
		Complete: func() (*complete.Registry, bool) { return cr, true },
	}
	routes := table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	menu := func(path string) (int, map[string][]string, []string) {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var m struct {
			Groups []struct {
				Name       string
				Failed     bool
				Candidates []struct{ Token string }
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
			}
		}
		return rec.Code, tokens, order
	}

	code, got, order := menu("/sessions/s1/completions/command?q=com")
	if code != http.StatusOK || !slices.Equal(order, []string{complete.GroupCommands}) ||
		!slices.Equal(got[complete.GroupCommands], []string{"/commit", "/compact"}) {
		t.Fatalf("/com: %d %v %v", code, order, got)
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
	for _, s := range sessions.CompletionSources(func() (sessions.SkillSource, bool) { return nil, false },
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

func must0(err error) {
	if err != nil {
		panic(err)
	}
}
