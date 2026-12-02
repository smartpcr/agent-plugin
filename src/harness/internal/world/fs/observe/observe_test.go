package observe_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/observe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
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

// rig is the real tool pipeline with the file tools over the local provider in
// a t.TempDir() workspace, the observe service mounted on the context ops
// dispatches on, and one session in a SQLite home.
type rig struct {
	t    *testing.T
	ws   string
	home home.Layout
	root *cordis.Context
	tsvc htools.Service
	obs  *observe.Service
	ops  *ops.Service
	ss   session.Service
	st   *sqlite.Store
	h    session.Handle
	id   session.ID
	step int
}

func newRig(t *testing.T, cfg observe.Config) *rig {
	t.Helper()
	ws := t.TempDir()
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		ws = real
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var tab scope.Table
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) error {
		var err error
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, ws: ws, root: root, home: home.New(t.TempDir()), id: "s-observe"}
	r.tsvc = core.NewWith(root, tab, core.Config{Checkpoint: checkpoint.Default{}})
	provider := local.New()
	wd := dirs{ws}
	o := ops.New(root, provider, &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	r.ops = o
	if _, err := fstools.Mount(root, r.tsvc, o, nil, fstools.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := home.Ensure(r.home); err != nil {
		t.Fatal(err)
	}
	reg := views.New()
	r.openStore()
	r.ss = session.NewService(root, r.st, session.Config{Folder: reg})
	if r.obs, err = observe.New(reg, r.ss, provider, cfg); err != nil {
		t.Fatal(err)
	}
	if err := r.obs.Mount(root); err != nil {
		t.Fatal(err)
	}
	if r.h, err = r.ss.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(r.id)}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.h.Close(context.Background()) })
	return r
}

func (r *rig) openStore() {
	r.t.Helper()
	st, err := sqlite.OpenHome(bg, r.home)
	if err != nil {
		r.t.Fatal(err)
	}
	r.st = st
	r.t.Cleanup(func() { _ = st.Close(context.Background()) })
}

// call runs one model tool call in a new step of the session.
func (r *rig) call(name string, args map[string]any) htools.Result {
	r.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		r.t.Fatal(err)
	}
	r.step++
	c := htools.CallRequest{ID: fmt.Sprintf("c%d", r.step), Name: name, Arguments: string(raw)}
	asked, err := vocab.RestoreMessage(fmt.Sprintf("a%d", r.step), vocab.RoleAssistant, nil, vocab.ToolUseBlock(c.ID, c.Name, raw))
	if err != nil {
		r.t.Fatal(err)
	}
	var drafts []func() (event.Draft, error)
	if r.step == 1 {
		user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
		if err != nil {
			r.t.Fatal(err)
		}
		drafts = append(drafts,
			func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
			func() (event.Draft, error) {
				return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
			})
	}
	step := r.step
	drafts = append(drafts,
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: step}) },
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		})
	for _, mk := range drafts {
		d, err := mk()
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.h.Append(bg, d); err != nil {
			r.t.Fatal(err)
		}
	}
	v, err := r.tsvc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: r.id, Incarnation: 1}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer v.Release()
	res, err := r.tsvc.ExecuteBatch(bg, htools.Batch{View: v, Log: r.h, Calls: []htools.CallRequest{c}})
	if err != nil {
		r.t.Fatal(err)
	}
	if len(res.Results) != 1 {
		r.t.Fatalf("%d results", len(res.Results))
	}
	end, err := event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: step})
	if err == nil {
		_, err = r.h.Append(bg, end)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return res.Results[0]
}

func (r *rig) path(name string) string { return filepath.Join(r.ws, name) }

func (r *rig) put(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(r.path(name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) disk(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(r.path(name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *rig) edit(name, from, to string) htools.Result {
	return r.call(fstools.EditName, map[string]any{"file_path": r.path(name), "old_string": from, "new_string": to})
}

func (r *rig) read(name string) htools.Result {
	r.t.Helper()
	res := r.call(fstools.ReadName, map[string]any{"file_path": r.path(name)})
	if res.IsError {
		r.t.Fatalf("read %s: %s", name, res.Text)
	}
	return res
}

// refused asserts res is the refusal code with marker in its text, and that
// it changed nothing.
func refused(t *testing.T, res htools.Result, code herr.Reason, marker string) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("not refused: %s", res.Text)
	}
	if !strings.Contains(res.Text, string(code)+": ") || !strings.Contains(res.Text, marker) {
		t.Fatalf("refusal %s %q, want %s and %q", res.Code, res.Text, code, marker)
	}
}

// observations is the session's fold, Files keyed by display path.
func (r *rig) observations() map[string]observe.Seen {
	r.t.Helper()
	o, err := r.obs.Observations(bg, r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]observe.Seen{}
	for _, s := range o.Files {
		out[filepath.Base(s.Path)] = s
	}
	return out
}

// Scenario: Edit refused without a fresh read (DH-S-24, 24.1). The edit of an
// unread file is refused not-observed; read, an outside writer, edit again is
// refused changed-since-read (fs/stale-version); a fresh read then an edit
// succeeds.
//
//dsh:test DH-T-FS-14
func TestEditRefusedWithoutAFreshRead(t *testing.T) {
	r := newRig(t, observe.Config{Enabled: true})
	r.put("a.txt", "one\n")

	refused(t, r.edit("a.txt", "one", "two"), fs.CodeNotObserved, "not-observed")
	if got := r.disk("a.txt"); got != "one\n" {
		t.Fatalf("refused edit wrote %q", got)
	}
	if _, ok := r.observations()["a.txt"]; ok {
		t.Fatal("the edit's own read was recorded as an observation")
	}

	r.read("a.txt")
	r.put("a.txt", "one, changed outside\n")
	refused(t, r.edit("a.txt", "one", "two"), fs.CodeStaleVersion, "changed-since-read")
	if got := r.disk("a.txt"); got != "one, changed outside\n" {
		t.Fatalf("refused edit wrote %q", got)
	}

	r.read("a.txt")
	if res := r.edit("a.txt", "one", "two"); res.IsError {
		t.Fatalf("edit after a fresh read: %s %s", res.Code, res.Text)
	}
	if got := r.disk("a.txt"); got != "two, changed outside\n" {
		t.Fatalf("disk %q", got)
	}
	// The edit's write is itself an observation: a second edit needs no read.
	if res := r.edit("a.txt", "two", "three"); res.IsError {
		t.Fatalf("edit after the model's own edit: %s %s", res.Code, res.Text)
	}
}

// A write over an existing unread file is refused; a new file is not; a rewrite
// with the same bytes (new metadata, same digest) is not stale.
//
//dsh:test DH-T-FS-15
func TestWriteAndDigestRules(t *testing.T) {
	r := newRig(t, observe.Config{Enabled: true})
	r.put("b.txt", "keep\n")
	write := func(name, content string) htools.Result {
		return r.call(fstools.WriteName, map[string]any{"file_path": r.path(name), "content": content})
	}
	refused(t, write("b.txt", "lost\n"), fs.CodeAlreadyExists, "read it before you overwrite it")
	if res := write("new.txt", "fresh\n"); res.IsError {
		t.Fatalf("write of a new file: %s %s", res.Code, res.Text)
	}

	r.read("b.txt")
	past := mustStat(t, r.path("b.txt"))
	r.put("b.txt", "keep\n")
	if err := os.Chtimes(r.path("b.txt"), past.Add(3e9), past.Add(3e9)); err != nil {
		t.Fatal(err)
	}
	if res := r.edit("b.txt", "keep", "kept"); res.IsError {
		t.Fatalf("same bytes rewritten outside counted as stale: %s %s", res.Code, res.Text)
	}
}

// The policy off (the default) refuses nothing, but every read is still
// logged, so turning it on mid-session judges by the whole history.
func TestPolicyOffStillRecords(t *testing.T) {
	r := newRig(t, observe.Config{})
	r.put("c.txt", "x\n")
	r.put("d.txt", "y\n")
	if res := r.edit("c.txt", "x", "z"); res.IsError {
		t.Fatalf("policy off refused: %s", res.Text)
	}
	r.read("d.txt")
	seen := r.observations()
	if !seen["d.txt"].Present || seen["d.txt"].Digest == "" {
		t.Fatalf("read not recorded: %+v", seen)
	}
	r.obs.SetEnabled(true)
	if res := r.edit("d.txt", "y", "w"); res.IsError {
		t.Fatalf("read before the policy was on is not honoured: %s", res.Text)
	}
}

// The observations are the log's: a reopened store folds the same ones.
func TestObservationsSurviveReopen(t *testing.T) {
	r := newRig(t, observe.Config{Enabled: true})
	r.put("e.txt", "e\n")
	r.read("e.txt")
	before := r.observations()
	got := r.reopened()
	if len(got) != 1 || got["e.txt"] != before["e.txt"] {
		t.Fatalf("reopened %+v, before %+v", got, before)
	}
}

// A model read of a missing file is a negative observation (Present=false)
// through the read tool itself, and it survives reopen: a later write that
// creates the file is allowed, being consistent with what the model saw.
func TestMissingReadRecordedAndSurvivesReopen(t *testing.T) {
	r := newRig(t, observe.Config{Enabled: true})
	res := r.call(fstools.ReadName, map[string]any{"file_path": r.path("gone.txt")})
	if !res.IsError || !strings.Contains(res.Text, "does not exist") {
		t.Fatalf("read of a missing file: %v %s", res.IsError, res.Text)
	}
	s, ok := r.observations()["gone.txt"]
	if !ok || s.Present || s.Digest != "" {
		t.Fatalf("missing read not recorded as absent: %+v %v", s, ok)
	}
	if got := r.reopened()["gone.txt"]; got != s {
		t.Fatalf("reopened %+v, before %+v", got, s)
	}
}

// reopened closes the session and store, reopens both with a fresh fold
// registry and returns the folded observations by base name.
func (r *rig) reopened() map[string]observe.Seen {
	t := r.t
	t.Helper()
	if err := r.h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if err := r.st.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.openStore()
	reg := views.New()
	ss := session.NewService(r.root, r.st, session.Config{Folder: reg})
	obs, err := observe.New(reg, ss, local.New(), observe.Config{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := ss.Open(bg, nil, r.id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	got, err := obs.Observations(bg, r.id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]observe.Seen{}
	for _, s := range got.Files {
		out[filepath.Base(s.Path)] = s
	}
	return out
}

// interloper changes name on disk exactly once, inside the mutation's window:
// after the policy approved it and before the provider publishes it.
func (r *rig) interloper(name, content string) {
	r.t.Helper()
	done := false
	if _, err := fs.BeforeMutation.On(r.root, func(_ *cordis.Context, m fs.Mutation) error {
		if done || filepath.Base(m.Target.Display) != name {
			return nil
		}
		done = true
		return os.WriteFile(r.path(name), []byte(content), 0o644)
	}); err != nil {
		r.t.Fatal(err)
	}
}

// The policy's approval is enforced at publication: the write tool passes no
// guard of its own, so an outside writer racing between the check and the
// write must lose to the guard the policy returns, not be overwritten.
func TestApprovedWriteCarriesAtomicGuard(t *testing.T) {
	write := func(r *rig, name, content string) htools.Result {
		return r.call(fstools.WriteName, map[string]any{"file_path": r.path(name), "content": content})
	}
	t.Run("unseen absent target created outside", func(t *testing.T) {
		r := newRig(t, observe.Config{Enabled: true})
		r.interloper("race.txt", "outside\n")
		refused(t, write(r, "race.txt", "model\n"), fs.CodeAlreadyExists, "")
		if got := r.disk("race.txt"); got != "outside\n" {
			t.Fatalf("outside creation overwritten: %q", got)
		}
	})
	t.Run("observed file replaced outside", func(t *testing.T) {
		r := newRig(t, observe.Config{Enabled: true})
		r.put("seen.txt", "seen\n")
		r.read("seen.txt")
		r.interloper("seen.txt", "replaced outside\n")
		refused(t, write(r, "seen.txt", "model\n"), fs.CodeStaleVersion, "")
		if got := r.disk("seen.txt"); got != "replaced outside\n" {
			t.Fatalf("outside replacement overwritten: %q", got)
		}
	})
	t.Run("policy off keeps the caller's guard", func(t *testing.T) {
		r := newRig(t, observe.Config{})
		r.put("free.txt", "old\n")
		r.interloper("free.txt", "outside\n")
		if res := write(r, "free.txt", "model\n"); res.IsError {
			t.Fatalf("policy off refused: %s", res.Text)
		}
		if got := r.disk("free.txt"); got != "model\n" {
			t.Fatalf("disk %q", got)
		}
	})
}

func TestObservedPayloadValidation(t *testing.T) {
	for name, p := range map[string]observe.ObservedPayload{
		"no key":        {Path: "p", Op: fs.OpRead},
		"edit op":       {Key: "k", Path: "p", Op: fs.OpEdit},
		"absent digest": {Key: "k", Path: "p", Op: fs.OpRead, Meta: "m"},
		"bad digest":    {Key: "k", Path: "p", Op: fs.OpRead, Present: true, Digest: "zz"},
	} {
		if _, err := observe.ObservedType.Draft(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func mustStat(t *testing.T, p string) time.Time {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

// A move judged by the policy carries both ends' guards to the provider: an
// outside writer replacing the observed source, or creating the unseen
// destination, between the check and the rename makes the move lose.
func TestApprovedMoveCarriesAtomicGuards(t *testing.T) {
	move := func(r *rig, src, dst string) error {
		_, err := r.ops.Move(bg, ops.Call{Session: r.id, CallID: "move-1"}, fs.Ref{Path: r.path(src)}, fs.Ref{Path: r.path(dst)}, fs.MoveOptions{Overwrite: true})
		return err
	}
	t.Run("observed source replaced outside", func(t *testing.T) {
		r := newRig(t, observe.Config{Enabled: true})
		r.put("src.txt", "seen\n")
		r.read("src.txt")
		r.interloper("src.txt", "replaced outside\n")
		if err := move(r, "src.txt", "dst.txt"); herr.Kind(err) != fs.CodeStaleVersion {
			t.Fatalf("move of a replaced source: %v (%s), want %s", err, herr.Kind(err), fs.CodeStaleVersion)
		}
		if got := r.disk("src.txt"); got != "replaced outside\n" {
			t.Fatalf("source %q", got)
		}
		if _, err := os.Stat(r.path("dst.txt")); !os.IsNotExist(err) {
			t.Fatalf("destination published: %v", err)
		}
	})
	t.Run("unseen destination created outside", func(t *testing.T) {
		r := newRig(t, observe.Config{Enabled: true})
		r.put("src.txt", "seen\n")
		r.read("src.txt")
		r.interloper("dst.txt", "outside\n")
		if err := move(r, "src.txt", "dst.txt"); herr.Kind(err) != fs.CodeAlreadyExists {
			t.Fatalf("move over an outside creation: %v (%s), want %s", err, herr.Kind(err), fs.CodeAlreadyExists)
		}
		if got := r.disk("dst.txt"); got != "outside\n" {
			t.Fatalf("outside destination overwritten: %q", got)
		}
	})
	t.Run("fresh ends move", func(t *testing.T) {
		r := newRig(t, observe.Config{Enabled: true})
		r.put("src.txt", "seen\n")
		r.read("src.txt")
		if err := move(r, "src.txt", "dst.txt"); err != nil {
			t.Fatal(err)
		}
		if got := r.disk("dst.txt"); got != "seen\n" {
			t.Fatalf("destination %q", got)
		}
	})
}
