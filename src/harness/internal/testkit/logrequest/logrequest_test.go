package logrequest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin" // the event types of the recorded session
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logrequest"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type prompter struct{}

func (prompter) Assemble(context.Context, prompt.Input) (prompt.Assembly, error) {
	return prompt.Assembly{Fingerprint: "test"}, nil
}

func (prompter) Render(prompt.Assembly) (string, error) { return "", nil }

// export is the export of a session a scripted model answered once per prompt.
func export(t *testing.T, prompts ...string) string {
	t.Helper()
	root := cordis.New()
	defer root.Dispose()
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	var svc tools.Service
	must(0, must(root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	st := must(sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "s.db")))
	defer func() { must(0, st.Close(context.Background())) }()
	var turns []fakemodel.Turn
	for range prompts {
		turns = append(turns, fakemodel.Reply("the answer"))
	}
	models := llm.New()
	fakemodel.Register(t, models, "r/a", fakemodel.NewTransport(t, turns...))
	agents, sessions := agent.NewRegistry(root), session.NewService(root, st, session.Config{})
	must(agents.SetFactory(root, must(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root),
		Models: models, Tools: svc, Prompt: prompter{}, Sessions: sessions}))))
	h := must(agents.Create(root, agent.CreateOptions{Session: "s", Model: agent.ModelSelection{Route: "r/a"}}))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for _, p := range prompts {
		must(agent.Send(ctx, h.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: p}))
		must(0, agent.WaitIdle(ctx, h.Agent()))
	}
	must(0, h.Dispose(ctx))
	var b bytes.Buffer
	must(0, st.Export(ctx, &b, "s", sqlite.ExportOptions{}))
	return b.String()
}

// The first request of a real log is rebuilt with the digest it was sent with,
// and holds what came before it and nothing later.
func TestFirst(t *testing.T) {
	log := export(t, "the first prompt", "the second prompt")
	r, err := logrequest.First(t.Context(), strings.NewReader(log), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := string(must(json.Marshal(r)))
	if r.Digest == "" || !strings.Contains(b, "the first prompt") || strings.Contains(b, "the second prompt") || strings.Contains(b, "the answer") {
		t.Errorf("the request is %s", b)
	}
	for name, text := range map[string]string{"no request": export(t), "no export": "{}"} {
		if r, err := logrequest.First(t.Context(), strings.NewReader(text), t.TempDir()); err == nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// The program prints the same for an export file, and refuses a log whose request
// has another digest than the one sent: this fixture's texts were edited.
func TestProgram(t *testing.T) {
	file := filepath.Join(t.TempDir(), "s.dshx")
	must(0, os.WriteFile(file, []byte(export(t, "the first prompt")), 0o600))
	out, err := exec.CommandContext(t.Context(), launcher.Build(t, ".", logrequest.Package), file).Output()
	if err != nil || !strings.Contains(string(out), "the first prompt") {
		t.Errorf("%s (%v)", out, err)
	}
	var stdout, stderr bytes.Buffer
	if code := logrequest.Main([]string{file}, &stdout, &stderr); code != 0 || !bytes.Equal(stdout.Bytes(), out) {
		t.Errorf("%d: %s%s", code, stdout.String(), stderr.String())
	}
	for want, args := range map[string][]string{
		"has digest": {filepath.FromSlash("../../ui/work/run/testdata/background_session.dshx")},
		"absent":     {filepath.Join(t.TempDir(), "absent")},
		"usage":      nil,
	} {
		stdout.Reset()
		stderr.Reset()
		if code := logrequest.Main(args, &stdout, &stderr); code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%v: %d: %s%s", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestFirstWithoutAScratchDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	must(0, os.WriteFile(file, nil, 0o600))
	if r, err := logrequest.First(t.Context(), strings.NewReader(export(t, "the prompt")), file); err == nil {
		t.Errorf("%+v", r)
	}
}
