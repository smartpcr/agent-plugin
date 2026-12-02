package present_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/deliver/present"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

var bg = context.Background()

type dirs struct{ root string }

func (d dirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d dirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d dirs) Path() (string, error) { return d.root, nil }
func (d dirs) Root() (string, error) { return d.root, nil }

type rig struct {
	t      *testing.T
	ws     string
	root   *cordis.Context
	tools  tools.Service
	prompt *prompt.Service
	att    *attachments.Store
	h      session.Handle
	n      int
	block  bool
}

func use(t *testing.T, root *cordis.Context, c *cordis.Component, cfg any) {
	t.Helper()
	f, err := root.Use(c, cfg)
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatalf("%s: %v", c.Name(), err)
	}
}

// newRig mounts tool.present as a component over the real tool pipeline, the
// local provider fenced to a temp workspace, an attachment store and a SQLite
// session log; a shaper blocks every present result while r.block is set.
func newRig(t *testing.T, cfg present.Config) *rig {
	t.Helper()
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	use(t, root, scope.Component, cordis.None{})
	use(t, root, core.Component, cordis.None{})
	use(t, root, prompt.Component, prompt.Config{})
	r := &rig{t: t, ws: ws, root: root}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.OpenHome(bg, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	blobs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	if r.att, err = attachments.New(blobs, attachments.Config{}); err != nil {
		t.Fatal(err)
	}
	ss := session.NewService(root, st, session.Config{})
	wd := dirs{ws}
	o := ops.New(root, local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	g, err := root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if r.tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		r.prompt, err = prompt.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []error{
		provide(root, ops.Key, o), provide(root, attachments.Key, r.att), provide(root, session.Key, ss),
	} {
		if p != nil {
			t.Fatal(p)
		}
	}
	use(t, root, present.Component, cfg)
	if _, err := r.tools.Shape(root, "test/block", func(c tools.Call, o tools.Outcome) tools.PostDecision {
		if r.block {
			return tools.Block("blocked by the test")
		}
		return tools.Accept()
	}); err != nil {
		t.Fatal(err)
	}
	if r.h, err = ss.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-present"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.h.Close(context.Background()) })
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err == nil {
		r.append(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
		r.append(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))
	}
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func provide[V any](root *cordis.Context, k cordis.ServiceKey[V], v V) error {
	_, err := k.Provide(root, v)
	return err
}

func (r *rig) append(d event.Draft, err error) {
	r.t.Helper()
	if err == nil {
		_, err = r.h.Append(bg, d)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) present(paths ...string) tools.Result {
	r.t.Helper()
	r.n++
	raw, _ := json.Marshal(map[string]any{"paths": paths})
	c := tools.CallRequest{ID: fmt.Sprintf("c%d", r.n), Name: present.ToolName, Arguments: string(raw)}
	asked, err := vocab.RestoreMessage(fmt.Sprintf("a%d", r.n), vocab.RoleAssistant, nil, vocab.ToolUseBlock(c.ID, c.Name, raw))
	if err != nil {
		r.t.Fatal(err)
	}
	r.append(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: r.n}))
	r.append(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked}))
	v, err := r.tools.Resolve(bg, tools.Target{Agent: agent.Ref{Session: "s-present", Incarnation: 1}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer v.Release()
	res, err := r.tools.ExecuteBatch(bg, tools.Batch{View: v, Log: r.h, Calls: []tools.CallRequest{c}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.append(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: r.n}))
	return res.Results[0]
}

// presented is every deliver/present in the log, with the type of the event
// before it.
func (r *rig) presented() (out []present.Payload, before []string) {
	r.t.Helper()
	evs, err := r.h.Read(bg, 0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	for i, ev := range evs {
		if ev.Type() == present.Type.Name() {
			var p present.Payload
			if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
				r.t.Fatal(err)
			}
			out, before = append(out, p), append(before, evs[i-1].Type())
		}
	}
	return out, before
}

// DH-T-FS-25: only regular files; the digest is recorded; the copy is stored
// before the event and outlives the file; no event for an error or a blocked
// result.
func TestPresentRecordsOnlyFinalResults(t *testing.T) {
	r := newRig(t, present.Config{MaxFiles: 2})
	body := "quarterly report\n"
	if err := os.WriteFile(filepath.Join(r.ws, "report.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(r.ws, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	refused := [][]string{{"missing.md"}, {"out"}, {"report.md", "report.md", "report.md"}}
	if err := os.Symlink(filepath.Join(r.ws, "report.md"), filepath.Join(r.ws, "link.md")); err == nil {
		refused = append(refused, []string{"link.md"})
	} else {
		t.Logf("no symlink on this host: %v", err)
	}
	for _, paths := range refused {
		if res := r.present(paths...); !res.IsError {
			t.Fatalf("present %v accepted: %s", paths, res.Text)
		}
	}
	r.block = true
	if res := r.present("report.md"); !res.IsError || res.Code != tools.CodeBlocked {
		t.Fatalf("a blocked present: %+v", res)
	}
	r.block = false
	if got, _ := r.presented(); len(got) != 0 {
		t.Fatalf("refused or blocked calls appended %+v", got)
	}

	res := r.present("report.md")
	if res.IsError || !strings.Contains(res.Text, "Presented report.md") {
		t.Fatalf("present: %+v", res)
	}
	got, before := r.presented()
	sum := sha256.Sum256([]byte(body))
	if len(got) != 1 || len(got[0].Files) != 1 || got[0].CallID != res.CallID || got[0].Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("deliver/present %+v", got)
	}
	if before[0] != "tool/result" {
		t.Fatalf("deliver/present follows %s, not the call's tool/result", before[0])
	}
	if err := os.Remove(filepath.Join(r.ws, "report.md")); err != nil {
		t.Fatal(err)
	}
	ref, ok := attachments.ParseRef(got[0].Files[0].Copy)
	if !ok {
		t.Fatalf("copy %q", got[0].Files[0].Copy)
	}
	host, ok := r.att.HostPath(attachments.FileRef{Ref: ref, Name: got[0].Files[0].Name})
	if b, err := os.ReadFile(host); !ok || err != nil || string(b) != body {
		t.Fatalf("the stored copy after deletion: %q, %v", b, err)
	}
}

// The file-reference guidance is in the prompt only for a carrier that shows
// links, and its card sentences only when it also shows cards.
func TestFileReferenceGuidanceFollowsTheCarrier(t *testing.T) {
	cases := []struct {
		cfg          present.Config
		links, cards bool
	}{
		{present.Config{}, false, false},
		{present.Config{ShowsLinks: true}, true, false},
		{present.Config{ShowsLinks: true, ShowsCards: true}, true, true},
	}
	for _, c := range cases {
		r := newRig(t, c.cfg)
		v, err := r.tools.Resolve(bg, tools.Target{Agent: agent.Ref{Session: "s-present", Incarnation: 1}})
		if err != nil {
			t.Fatal(err)
		}
		a, err := r.prompt.Assemble(bg, prompt.Input{View: v})
		v.Release()
		if err != nil {
			t.Fatal(err)
		}
		text, err := r.prompt.Render(a)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(text, "Markdown link"); got != c.links {
			t.Errorf("%+v: link guidance %v, want %v", c.cfg, got, c.links)
		}
		if got := strings.Contains(text, "call present"); got != c.cards {
			t.Errorf("%+v: card guidance %v, want %v", c.cfg, got, c.cards)
		}
	}
	if prompt.FileReferences(true, true) == prompt.FileReferences(true, false) || prompt.FileReferences(false, true) != "" {
		t.Fatal("FileReferences ignores its flags")
	}
}
