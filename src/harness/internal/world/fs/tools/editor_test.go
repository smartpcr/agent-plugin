package tools_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/observe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
)

// liveHandles finds the rig's sessions for the observation recorder.
type liveHandles struct{ r *rig }

func (l liveHandles) Get(id session.ID) (session.Session, bool) {
	h, ok := l.r.handles[id]
	return h, ok
}

// editorRig is the rig with str_replace_editor enabled and the file records
// (fs/observed, world/fs/observe) written to each session's log.
func editorRig(t *testing.T) *rig {
	t.Helper()
	return editorRigWith(t, fstools.EditorConfig{Enabled: true})
}

func editorRigWith(t *testing.T, cfg fstools.EditorConfig) *rig {
	t.Helper()
	r := newRigWith(t, rigOptions{cfg: fstools.Config{Editor: cfg}})
	obs, err := observe.New(views.New(), liveHandles{r}, local.New(), observe.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := obs.Mount(r.root); err != nil {
		t.Fatal(err)
	}
	return r
}

// edit runs one str_replace_editor call as the next step of session id (the
// first call opens it), so undo_edit sees the session's earlier calls.
func (r *rig) edit(id session.ID, args map[string]any) htools.Result {
	r.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		r.t.Fatal(err)
	}
	r.n++
	c := htools.CallRequest{ID: fmt.Sprintf("c%d", r.n), Name: fstools.EditorName, Arguments: string(raw)}
	h, ok := r.handles[id]
	step := 1
	if !ok {
		h = r.openStep(id, c)
	} else {
		step = r.steps(h) + 1
		asked, err := vocab.RestoreMessage(fmt.Sprintf("a%d", r.n), vocab.RoleAssistant, nil, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(raw)))
		if err != nil {
			r.t.Fatal(err)
		}
		for _, mk := range []func() (event.Draft, error){
			func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: step}) },
			func() (event.Draft, error) {
				return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
			},
		} {
			d, err := mk()
			if err != nil {
				r.t.Fatal(err)
			}
			if _, err := h.Append(bg, d); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	v, err := r.svc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer v.Release()
	res, err := r.svc.ExecuteBatch(bg, htools.Batch{View: v, Log: h, Calls: []htools.CallRequest{c}})
	if err != nil {
		r.t.Fatal(err)
	}
	if len(res.Results) != 1 {
		r.t.Fatalf("%d results", len(res.Results))
	}
	end, err := event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: step})
	if err == nil {
		_, err = h.Append(bg, end)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return res.Results[0]
}

// steps counts the steps h's log has started.
func (r *rig) steps(h session.Handle) int {
	r.t.Helper()
	evs, err := h.Read(bg, 0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Type() == event.StepStartType.Name() {
			n++
		}
	}
	return n
}

// writeRecords counts the file records of writes in session id's log.
func (r *rig) writeRecords(id session.ID) int {
	r.t.Helper()
	evs, err := r.handles[id].Read(bg, 0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Type() == observe.ObservedType.Name() && strings.Contains(ev.Raw(), `"op":"write"`) {
			n++
		}
	}
	return n
}

func wantError(t *testing.T, what string, res htools.Result, code string, words ...string) {
	t.Helper()
	if !res.IsError || !strings.Contains(res.Text, code) {
		t.Fatalf("%s: %+v, want %s", what, res, code)
	}
	for _, w := range words {
		if !strings.Contains(res.Text, w) {
			t.Fatalf("%s: %q does not say %q", what, res.Text, w)
		}
	}
}

// Scenario: Replace needs exactly one match (M5-TC-02). Given a temp workspace
// file containing foo twice, When str_replace_editor str_replace replaces foo,
// Then it fails with fs/match-count naming 2 and the file bytes are unchanged;
// with one occurrence the file changes and one file record is appended.
func TestEditorReplaceNeedsExactlyOneMatch(t *testing.T) {
	r := editorRig(t)
	const id = session.ID("s-editor-match")
	r.put("twice.txt", "foo\nbar foo\n")
	res := r.edit(id, map[string]any{"command": "str_replace", "path": r.path("twice.txt"), "old_str": "foo", "new_str": "baz"})
	wantError(t, "two matches", res, "fs/match-count", "occurs 2 times")
	if got := r.disk("twice.txt"); got != "foo\nbar foo\n" {
		t.Fatalf("a refused replace changed the file: %q", got)
	}
	res = r.edit(id, map[string]any{"command": "str_replace", "path": r.path("twice.txt"), "old_str": "qux", "new_str": "baz"})
	wantError(t, "no match", res, "fs/match-count", "occurs 0 times")
	if n := r.writeRecords(id); n != 0 {
		t.Fatalf("refused replaces appended %d file records", n)
	}

	r.put("once.txt", "one\r\nfoo\r\nthree\r\n")
	res = r.edit(id, map[string]any{"command": "str_replace", "path": r.path("once.txt"), "old_str": "foo", "new_str": "f\no"})
	if res.IsError {
		t.Fatalf("one match: %s", res.Text)
	}
	if got := r.disk("once.txt"); got != "one\r\nf\r\no\r\nthree\r\n" {
		t.Fatalf("once.txt is %q", got)
	}
	if line := r.path("once.txt") + " has been edited (version " + digest(r.disk("once.txt")) + ")"; !strings.Contains(res.Text, line) {
		t.Fatalf("the result does not name %q:\n%s", line, res.Text)
	}
	if !strings.Contains(res.Text, "     2\tf\n     3\to\n") {
		t.Fatalf("the snippet does not show the change:\n%s", res.Text)
	}
	if n := r.writeRecords(id); n != 1 {
		t.Fatalf("one replace appended %d file records, want 1", n)
	}
}

// Scenario: Editor obeys the workspace fence (M5-TC-02). Given a fence rooted
// at a temp workspace, When create targets ../outside.txt and a relative path
// a.txt, Then both are refused before any write and no file exists outside the
// root; an absolute path outside the root is refused by the fence.
func TestEditorObeysTheWorkspaceFence(t *testing.T) {
	r := editorRig(t)
	const id = session.ID("s-editor-fence")
	outside := filepath.Join(filepath.Dir(r.ws), "outside.txt")
	res := r.edit(id, map[string]any{"command": "create", "path": "../outside.txt", "file_text": "x"})
	wantError(t, "create ../outside.txt", res, "fs/invalid-path", "not an absolute path", "Maybe you meant "+outside+"?")
	res = r.edit(id, map[string]any{"command": "create", "path": "a.txt", "file_text": "x"})
	wantError(t, "create a.txt", res, "fs/invalid-path", "Maybe you meant "+r.path("a.txt")+"?")
	res = r.edit(id, map[string]any{"command": "create", "path": outside, "file_text": "x"})
	wantError(t, "create "+outside, res, "fs/sandbox-denied")
	for _, p := range []string{outside, r.path("a.txt")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s was written: %v", p, err)
		}
	}
	if n := r.writeRecords(id); n != 0 {
		t.Fatalf("refused creates appended %d file records", n)
	}
}

// DH-T-FS-22: the command table with null placeholders; create refuses an
// existing file; insert and undo_edit; the tool is off by default.
//
//dsh:test DH-T-FS-22
func TestEditorCommandTable(t *testing.T) {
	r := editorRig(t)
	const id = session.ID("s-editor-table")
	nulls := map[string]any{"file_text": nil, "old_str": nil, "new_str": nil, "insert_line": nil, "view_range": nil}
	with := func(args map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range nulls {
			out[k] = v
		}
		for k, v := range args {
			out[k] = v
		}
		return out
	}
	p := r.path("notes.txt")
	steps := []struct {
		args map[string]any
		code string // "" for success
		disk string // the file after the step; "-" for absent
		says string
	}{
		{with(map[string]any{"command": "create", "path": p, "file_text": "a\nb\n"}), "", "a\nb\n", "File created successfully at " + p},
		{with(map[string]any{"command": "create", "path": p, "file_text": "other"}), "fs/already-exists", "a\nb\n", ""},
		{with(map[string]any{"command": "create", "path": r.path("empty.txt")}), "tools/invalid-arguments", "a\nb\n", "needs file_text"},
		{with(map[string]any{"command": "view", "path": p}), "", "a\nb\n", "on " + p + ":\n     1\ta\n     2\tb\n"},
		{with(map[string]any{"command": "view", "path": p, "view_range": []int{2, -1}}), "", "a\nb\n", ":\n     2\tb\n"},
		{with(map[string]any{"command": "view", "path": p, "view_range": []int{3, 3}}), "tools/invalid-arguments", "a\nb\n", ""},
		{with(map[string]any{"command": "insert", "path": p, "insert_line": 0, "new_str": "top"}), "", "top\na\nb\n", ""},
		{with(map[string]any{"command": "insert", "path": p, "insert_line": 3, "new_str": "end"}), "", "top\na\nb\nend\n", ""},
		{with(map[string]any{"command": "insert", "path": p, "insert_line": 9, "new_str": "x"}), "tools/invalid-arguments", "top\na\nb\nend\n", ""},
		{with(map[string]any{"command": "insert", "path": p, "new_str": "x"}), "tools/invalid-arguments", "top\na\nb\nend\n", "insert_line"},
		{with(map[string]any{"command": "str_replace", "path": p, "old_str": "a\n"}), "", "top\nb\nend\n", ""},
		{with(map[string]any{"command": "undo_edit", "path": p}), "", "top\na\nb\nend\n", "undone successfully"},
		{with(map[string]any{"command": "undo_edit", "path": p}), "", "top\na\nb\n", ""},
		{with(map[string]any{"command": "undo_edit", "path": p}), "", "a\nb\n", ""},
		{with(map[string]any{"command": "undo_edit", "path": p}), "", "-", "the file it created was removed"},
		{with(map[string]any{"command": "undo_edit", "path": p}), "fs/edit-not-found", "-", ""},
	}
	for i, s := range steps {
		res := r.edit(id, s.args)
		if s.code != "" {
			wantError(t, fmt.Sprintf("step %d %v", i, s.args["command"]), res, s.code, s.says)
		} else if res.IsError || !strings.Contains(res.Text, s.says) {
			t.Fatalf("step %d %v: %+v, want it to say %q", i, s.args["command"], res, s.says)
		}
		if _, err := os.Stat(p); s.disk == "-" && !os.IsNotExist(err) {
			t.Fatalf("step %d: notes.txt exists: %v", i, err)
		} else if s.disk != "-" && r.disk("notes.txt") != s.disk {
			t.Fatalf("step %d %v: notes.txt is %q, want %q", i, s.args["command"], r.disk("notes.txt"), s.disk)
		}
	}

	// undo_edit does not overwrite a change made since by something else.
	r.put("guarded.txt", "x\n")
	if res := r.edit(id, with(map[string]any{"command": "str_replace", "path": r.path("guarded.txt"), "old_str": "x", "new_str": "y"})); res.IsError {
		t.Fatal(res.Text)
	}
	r.put("guarded.txt", "outside\n")
	wantError(t, "undo over an outside change", r.edit(id, with(map[string]any{"command": "undo_edit", "path": r.path("guarded.txt")})), "fs/stale-version")
	if got := r.disk("guarded.txt"); got != "outside\n" {
		t.Fatalf("undo overwrote an outside change: %q", got)
	}

	// A directory is listed two levels deep, without hidden entries.
	for _, name := range []string{"tree/a/deep/x.txt", "tree/.hidden/y.txt", "tree/node_modules/z.txt", "tree/b.txt"} {
		r.put(name, "")
	}
	res := r.edit(id, with(map[string]any{"command": "view", "path": r.path("tree")}))
	for _, want := range []string{r.path("tree/a") + "\n", r.path("tree/a/deep") + "\n", r.path("tree/b.txt") + "\n"} {
		if res.IsError || !strings.Contains(res.Text, want) {
			t.Fatalf("the listing does not hold %q: %+v", want, res)
		}
	}
	for _, hidden := range []string{".hidden", "node_modules", "x.txt"} {
		if strings.Contains(res.Text, hidden) {
			t.Fatalf("the listing shows %s:\n%s", hidden, res.Text)
		}
	}

	ds, err := fstools.Declarations(ops.New(r.root, local.New(), nil, ops.Options{}), nil, fstools.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Name() == fstools.EditorName {
			t.Fatal("str_replace_editor is registered by default")
		}
	}
}

// A directory listing cut at the output bound says so, also when the names are
// not ASCII and take more bytes than characters.
func TestEditorDirectoryListingAnnouncesItsCut(t *testing.T) {
	const limit = 2000
	r := editorRigWith(t, fstools.EditorConfig{Enabled: true, MaxOutputChars: limit})
	const id = session.ID("s-editor-cut")
	for i := range 60 {
		r.put(fmt.Sprintf("wide/日本語のファイル名%02d.txt", i), "")
	}
	res := r.edit(id, map[string]any{"command": "view", "path": r.path("wide")})
	if res.IsError {
		t.Fatal(res.Text)
	}
	listed := strings.Count(res.Text, ".txt\n")
	if listed == 60 {
		t.Fatalf("the bound %d did not cut the listing:\n%s", limit, res.Text)
	}
	if !strings.HasSuffix(res.Text, fmt.Sprintf("<response clipped at %d characters: view a subdirectory to see the rest>", limit)) {
		t.Fatalf("a listing of %d of 60 files does not say it was cut:\n%s", listed, res.Text)
	}
}

// A subdirectory whose read fails is named as not listed, so the listing does
// not read as complete; its siblings are still listed.
func TestEditorDirectoryListingNamesAnUnreadableSubtree(t *testing.T) {
	r := newRigWith(t, rigOptions{
		cfg:  fstools.Config{Editor: fstools.EditorConfig{Enabled: true}},
		wrap: func(p fs.FS) fs.FS { return faults{FS: p, readDir: []string{"locked"}} },
	})
	for _, name := range []string{"tree/locked/secret.txt", "tree/open/x.txt"} {
		r.put(name, "")
	}
	res := r.edit("s-editor-unreadable", map[string]any{"command": "view", "path": r.path("tree")})
	if res.IsError {
		t.Fatal(res.Text)
	}
	for _, want := range []string{r.path("tree/locked") + ": not listed: ", "refused by the test provider", r.path("tree/open/x.txt") + "\n"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("the listing does not hold %q:\n%s", want, res.Text)
		}
	}
	if strings.Contains(res.Text, "secret.txt") {
		t.Fatalf("the listing shows the unreadable subtree's entries:\n%s", res.Text)
	}
}
