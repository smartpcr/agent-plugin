package timeline_test

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// process is one process over the sqlite home at path.
type process struct {
	svc  session.Service
	tl   *timeline.Service
	stop func()
}

func boot(t *testing.T, path string, cfg timeline.Config) process {
	t.Helper()
	root := cordis.New()
	reg := views.New()
	st := must(sqlite.Open(bg, path))
	return process{svc: session.NewService(root, st, session.Config{Folder: reg}), tl: must(timeline.New(reg, cfg, nil)), stop: func() {
		root.Dispose()
		if err := st.Close(bg); err != nil {
			t.Error(err)
		}
	}}
}

func (p process) create() session.Handle {
	return must(p.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
}

func (p process) view(t *testing.T, s session.ReadSession) timeline.View {
	t.Helper()
	v, _, err := p.tl.View(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// plan has three levels: build (3) of code (1: api, ui) and tests (1), and ship (1).
func plan() timeline.Tree {
	return timeline.Tree{ID: "plan", Title: "The plan", Tasks: []timeline.Task{
		{ID: "build", Title: "Build", Weight: 3, Status: timeline.Active},
		{ID: "code", Parent: "build", Title: "Code", Weight: 1, Status: timeline.Active, Note: "in \"two\" parts"},
		{ID: "api", Parent: "code", Title: "API", Weight: 1, Status: timeline.Done},
		{ID: "ui", Parent: "code", Title: "UI", Weight: 3, Status: timeline.Pending},
		{ID: "tests", Parent: "build", Title: "Tests", Weight: 1, Status: timeline.Done},
		{ID: "ship", Title: "Ship", Weight: 1, Status: timeline.Blocked},
	}}
}

func treeRecords(t *testing.T, s session.ReadSession) []string {
	t.Helper()
	var out []string
	for _, ev := range must(s.Read(bg, 0, 0)) {
		out = append(out, ev.Type()+" "+string(ev.Raw()))
	}
	return out
}

// Scenario: Export then import is lossless across sessions.
//
//dsh:test DH-T-XINSPECT-8
func TestExportThenImportIsLosslessAcrossSessions(t *testing.T) {
	path := temphome.New(t).DB()
	p := boot(t, path, timeline.Config{})
	s1, s2 := p.create(), p.create()
	must(p.tl.Write(bg, s1, "c1", plan()))
	if err := p.tl.Edit(bg, s1, access.OwnerPrincipal(), timeline.Edit{Kind: timeline.EditPriority, Task: "ui", Priority: timeline.High}); err != nil {
		t.Fatal(err)
	}
	before, want := treeRecords(t, s1), p.view(t, s1)
	var file bytes.Buffer
	if err := p.tl.Export(bg, s1, "", &file); err != nil {
		t.Fatal(err)
	}
	if id, err := p.tl.Import(bg, s2, &file, timeline.ImportOptions{}); err != nil || id != "plan" {
		t.Fatalf("Import = %q, %v", id, err)
	}
	for _, h := range []session.Handle{s1, s2} {
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
	}
	p.stop()

	p = boot(t, path, timeline.Config{})
	defer p.stop()
	r1, _, err := p.svc.Open(bg, nil, s1.ID(), session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close(bg)
	r2, _, err := p.svc.Open(bg, nil, s2.ID(), session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close(bg)
	n := 0
	for _, ev := range must(r2.Read(bg, 0, 0)) {
		if ev.Type() == timeline.TreeType.Name() {
			n++
		}
	}
	if n != 1 {
		t.Errorf("S2 holds %d timeline/tree records, want 1", n)
	}
	got := p.view(t, r2)
	if len(got.Trees) != 1 || got.Trees[0].Origin != timeline.OriginImport || got.Selected != "plan" {
		t.Fatalf("S2's view = %+v", got)
	}
	got.Trees[0].Origin = want.Trees[0].Origin
	if !reflect.DeepEqual(got, want) {
		t.Errorf("S2's view = %+v\nwant S1's %+v", got, want)
	}
	if after := treeRecords(t, r1); !reflect.DeepEqual(after[:len(before)], before) || strings.Contains(strings.Join(after[len(before):], "\n"), "timeline/") {
		t.Errorf("S1's records changed:\n%q\nwant\n%q", after, before)
	}
}

// A parent's share is divided among its children by weight, so splitting a task
// moves no other task's share.
//
//dsh:test DH-T-XINSPECT-8
func TestProgressIsWeighted(t *testing.T) {
	task := func(id, parent string, w int, s timeline.Status) timeline.Task {
		return timeline.Task{ID: id, Parent: parent, Title: id, Weight: w, Status: s}
	}
	for _, c := range []struct {
		name  string
		tasks []timeline.Task
		want  float64
	}{
		{"nothing done", []timeline.Task{task("a", "", 1, timeline.Active)}, 0},
		{"three of four", []timeline.Task{task("a", "", 3, timeline.Done), task("b", "", 1, timeline.Pending)}, .75},
		{"a split keeps the other's share", []timeline.Task{task("a", "", 3, timeline.Done), task("b", "", 1, timeline.Active),
			task("b1", "b", 90, timeline.Done), task("b2", "b", 10, timeline.Pending)}, .975},
		{"a done parent counts whole", []timeline.Task{task("a", "", 1, timeline.Done), task("a1", "a", 1, timeline.Pending)}, 1},
	} {
		if got, _ := (timeline.Tree{Tasks: c.tasks}).Progress(); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: progress %v, want %v", c.name, got, c.want)
		}
	}
	if got, by := plan().Progress(); math.Abs(got-.75*.625) > 1e-9 || by["code"] != .25 || by["build"] != .625 {
		t.Errorf("the plan's progress = %v, %v", got, by)
	}
}

func reason(err error) herr.Reason {
	r, _ := herr.ReasonOf(err)
	return r
}

// A refused tree, edit or file appends nothing.
func TestRefusalsAppendNothing(t *testing.T) {
	p := boot(t, temphome.New(t).DB(), timeline.Config{MaxTasks: 6, MaxTrees: 1})
	defer p.stop()
	h := p.create()
	defer h.Close(bg)
	must(p.tl.Write(bg, h, "", plan()))
	at := h.Len()
	write := func(f func(*timeline.Tree)) func() error {
		return func() error {
			tr := plan()
			f(&tr)
			_, err := p.tl.Write(bg, h, "", tr)
			return err
		}
	}
	for name, c := range map[string]struct {
		do   func() error
		want herr.Reason
	}{
		"a parent after its child": {write(func(t *timeline.Tree) { t.Tasks[0].Parent = "ship" }), timeline.CodeInvalid},
		"a repeated id":            {write(func(t *timeline.Tree) { t.Tasks[5].ID = "api" }), timeline.CodeInvalid},
		"a weight above the bound": {write(func(t *timeline.Tree) { t.Tasks[0].Weight = timeline.MaxWeight + 1 }), timeline.CodeInvalid},
		"too many tasks": {write(func(t *timeline.Tree) {
			t.Tasks = append(t.Tasks, timeline.Task{ID: "x", Title: "x", Weight: 1, Status: timeline.Pending})
		}), timeline.CodeLimit},
		"too many trees": {write(func(t *timeline.Tree) { t.ID = "other" }), timeline.CodeLimit},
		"an edit by another principal": {func() error {
			return p.tl.Edit(bg, h, access.Principal{Kind: "guest", ID: "g"}, timeline.Edit{Kind: timeline.EditPause, Task: "ui"})
		}, timeline.CodeDenied},
		"an edit of no task": {func() error {
			return p.tl.Edit(bg, h, access.OwnerPrincipal(), timeline.Edit{Kind: timeline.EditPriority, Task: "none", Priority: timeline.Top})
		}, timeline.CodeNotFound},
		"a file of another format": {func() error {
			_, err := p.tl.Import(bg, h, strings.NewReader(`{"format":"other/1","tree":{}}`), timeline.ImportOptions{})
			return err
		}, timeline.CodeInvalid},
		"a file too large": {func() error {
			_, err := p.tl.Import(bg, h, strings.NewReader(strings.Repeat(" ", 9<<20)), timeline.ImportOptions{})
			return err
		}, timeline.CodeLimit},
	} {
		if err := c.do(); reason(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if n := h.Len(); n != at {
		t.Errorf("the refusals appended %d events", n-at)
	}
}

// A model rewrite keeps the person's priorities, a comment reaches the model
// once, and a second import of the same file only selects its tree unless a copy
// is asked for.
//
//dsh:test DH-T-XINSPECT-8
func TestEditsSurviveARewriteAndImportsDoNotDuplicate(t *testing.T) {
	p := boot(t, temphome.New(t).DB(), timeline.Config{})
	defer p.stop()
	h := p.create()
	defer h.Close(bg)
	owner := access.OwnerPrincipal()
	must(p.tl.Write(bg, h, "", plan()))
	for _, e := range []timeline.Edit{{Kind: timeline.EditPriority, Task: "ui", Priority: timeline.Top},
		{Kind: timeline.EditDiscuss, Task: "ui", Text: "Use the new kit"}} {
		if err := p.tl.Edit(bg, h, owner, e); err != nil {
			t.Fatal(err)
		}
	}
	rewrite := plan()
	rewrite.Tasks[0].Priority = timeline.High
	v := must(p.tl.Write(bg, h, "", rewrite))
	if ts := v.Trees[0].Tasks; ts[3].Priority != timeline.Top || ts[0].Priority != timeline.Normal {
		t.Errorf("after a rewrite the priorities are %+v", ts)
	}
	notes := must(p.tl.Pull(bg, h))
	if len(notes) != 1 || notes[0].Text != "Use the new kit" || len(must(p.tl.Pull(bg, h))) != 0 {
		t.Fatalf("pulled %+v, want the comment once", notes)
	}
	if err := p.tl.Reply(bg, h, "", notes[0].ID, "Done"); err != nil {
		t.Fatal(err)
	}
	if d := p.view(t, h).Discussions; len(d) != 1 || !d[0].Delivered || !reflect.DeepEqual(d[0].Replies, []string{"Done"}) {
		t.Errorf("discussions = %+v", d)
	}

	var file bytes.Buffer
	if err := p.tl.Export(bg, h, "plan", &file); err != nil {
		t.Fatal(err)
	}
	text := file.String()
	other := plan()
	other.ID = "other"
	must(p.tl.Write(bg, h, "", other))
	must(p.tl.Import(bg, h, strings.NewReader(text), timeline.ImportOptions{}))
	if v := p.view(t, h); len(v.Trees) != 2 || v.Selected != "plan" {
		t.Errorf("importing a tree the session has: %d trees, %q selected", len(v.Trees), v.Selected)
	}
	id := must(p.tl.Import(bg, h, strings.NewReader(text), timeline.ImportOptions{Copy: true}))
	if v := p.view(t, h); len(v.Trees) != 3 || v.Selected != id || id == "plan" || v.Trees[2].Origin != timeline.OriginCopy {
		t.Errorf("a copy: %+v", v)
	}
}

// A fork keeps the trees and comments and drops the pause asked of the source.
//
//dsh:test DH-T-XINSPECT-8
func TestAForkKeepsTreesAndDropsPendingRequests(t *testing.T) {
	p := boot(t, temphome.New(t).DB(), timeline.Config{})
	defer p.stop()
	h := p.create()
	defer h.Close(bg)
	must(p.tl.Write(bg, h, "", plan()))
	for _, k := range []timeline.EditKind{timeline.EditDiscuss, timeline.EditPause} {
		if err := p.tl.Edit(bg, h, access.OwnerPrincipal(), timeline.Edit{Kind: k, Task: "ui", Text: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	f, _, err := p.svc.Fork(bg, nil, session.ForkOptions{Source: h.ID(), Through: event.Seq(h.Len()) - 1})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close(bg)
	v := p.view(t, f)
	if len(v.Trees) != 1 || !reflect.DeepEqual(v.Trees[0].Tree, plan()) {
		t.Errorf("the fork's trees = %+v", v.Trees)
	}
	if len(v.Discussions) != 1 || v.Discussions[0].Kind != timeline.NoteDiscuss {
		t.Errorf("the fork's discussions = %+v", v.Discussions)
	}
	if n := len(p.view(t, h).Discussions); n != 2 {
		t.Errorf("the source holds %d discussions, want 2", n)
	}
}

// The largest tree a session takes, of text that JSON must escape, exports to a
// file another session imports; a larger one is refused when it is written.
//
//dsh:test DH-T-XINSPECT-8
func TestTheLargestTreeRoundTrips(t *testing.T) {
	p := boot(t, temphome.New(t).DB(), timeline.Config{})
	defer p.stop()
	s1, s2 := p.create(), p.create()
	defer s1.Close(bg)
	defer s2.Close(bg)
	long := strings.Repeat("\"", 8<<10)
	big := func(n int) timeline.Tree {
		tr := timeline.Tree{ID: "big", Title: "Big"}
		for i := range n {
			tr.Tasks = append(tr.Tasks, timeline.Task{ID: fmt.Sprint("t", i), Title: long, Note: long, Weight: 1, Status: timeline.Pending})
		}
		return tr
	}
	n := 100
	for ; ; n += 20 {
		if _, err := p.tl.Write(bg, s1, "", big(n+20)); err != nil {
			if reason(err) != timeline.CodeLimit {
				t.Fatalf("%d tasks: %v, want %s", n+20, err, timeline.CodeLimit)
			}
			break
		}
	}
	var file bytes.Buffer
	if err := p.tl.Export(bg, s1, "", &file); err != nil {
		t.Fatal(err)
	}
	if file.Len() < 5<<20 {
		t.Fatalf("the largest tree has %d tasks in %d bytes; want a file above 5 MiB", n, file.Len())
	}
	if _, err := p.tl.Import(bg, s2, &file, timeline.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := p.view(t, s2).Trees[0].Tree; !reflect.DeepEqual(got, p.view(t, s1).Trees[0].Tree) {
		t.Error("the imported tree differs")
	}
}

var _ event.Seq
