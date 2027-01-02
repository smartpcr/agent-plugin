package chatimport

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// zipBytes is the files of src as an uploaded ZIP.
func zipBytes(t *testing.T, src fs.FS) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := errors.Join(w.AddFS(src), w.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// form is the operations of a home whose store fails as f says.
type form struct {
	*operations
	place *place
	log   *logged
	moved chan struct{}
}

func newForm(t *testing.T, f faulty) *form {
	t.Helper()
	return newLimitedForm(t, f, Config{})
}

func newLimitedForm(t *testing.T, f faulty, cfg Config) *form {
	t.Helper()
	p := newPlace(t)
	f.Store, f.Registry = p.store, p.reg
	log, moved := &logged{}, make(chan struct{}, 1)
	im := New(cfg, Deps{Store: f, Blobs: p.blobs, Workspaces: f})
	o := newOperations(t.Context(), im, newStaging(p.home, log.printf), log.printf, func() {
		select {
		case moved <- struct{}{}:
		default:
		}
	})
	t.Cleanup(o.close)
	return &form{operations: o, place: p, log: log, moved: moved}
}

// staged is an upload of body that is not started.
func (f *form) staged(t *testing.T, body []byte) *upload {
	t.Helper()
	u, err := f.begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(u.abandon)
	if err := u.stage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := u.file.write(bytes.NewReader(body), 1<<30); err != nil {
		t.Fatal(err)
	}
	return u
}

// end waits for the end of the run. Its limit only bounds a hang: a busy machine
// does not reach it.
func (f *form) end(t *testing.T) Operation {
	t.Helper()
	late := time.After(5 * time.Minute)
	for {
		if op, ok := f.current(); ok && op.Ended() {
			return op
		}
		select {
		case <-f.moved:
		case <-late:
			op, known := f.current()
			t.Fatalf("the import did not end: known %t, state %q, %d of %d conversations", known, op.State, op.Done, op.Total)
		}
	}
}

// free checks that no staging file is left and that the slot is free.
func (f *form) free(t *testing.T) {
	t.Helper()
	if got := f.staging.files(t); len(got) != 0 {
		t.Errorf("the staging folder holds %q", got)
	}
	slot, err := f.im.Reserve()
	if err != nil {
		t.Errorf("the slot is not free: %v", err)
		return
	}
	slot.Release()
}

// Every way an upload or its import ends removes the staging file and frees the
// slot, with the same result whether or not another host holds the guard.
//
//dsh:test DH-T-XINSPECT-13
func TestEveryExitRemovesTheStagingFile(t *testing.T) {
	export := exportOf("a", chat("a", question), "b", chat("b", question), "c", chat("c", question))
	diskFull := errors.New("disk full")
	for _, held := range []bool{false, true} {
		run := func(name string, f faulty, body []byte, check func(t *testing.T, f *form, u *upload)) {
			if held {
				name += " while the guard is held"
			}
			t.Run(name, func(t *testing.T) {
				form := newForm(t, f)
				u := form.staged(t, body)
				if held {
					form.staging.holdGuard(t)
				}
				check(t, form, u)
				form.free(t)
				form.log.want(t, form.staging, 0)
			})
		}
		started := func(want State, reason error, sessions int) func(*testing.T, *form, *upload) {
			return func(t *testing.T, f *form, u *upload) {
				if err := u.start(f.place.options()); err != nil {
					t.Fatal(err)
				}
				u.abandon() // does nothing after a start
				op := f.end(t)
				if op.State != want || len(op.Result.Sessions) != sessions || op.CopyLeft || op.Workspace != f.place.ws.ID {
					t.Errorf("the import ended as %+v, want %s with %d sessions", op, want, sessions)
				}
				if (op.Err == nil) != (want == StateDone) || reason != nil && !errors.Is(op.Err, reason) {
					t.Errorf("the import ended with %v, want %v", op.Err, reason)
				}
				page, err := f.place.store.List(t.Context(), store.Query{})
				if err != nil || len(page.Summaries) != sessions {
					t.Errorf("the home holds %d sessions, %v; want %d", len(page.Summaries), err, sessions)
				}
			}
		}
		run("finished", faulty{}, zipBytes(t, export), started(StateDone, nil, 3))
		n := 0
		run("failed store", faulty{importErr: func() error {
			if n++; n == 3 {
				return diskFull
			}
			return nil
		}}, zipBytes(t, export), started(StateFailed, diskFull, 2))
		m := 0
		run("panic in the store", faulty{importErr: func() error {
			if m++; m == 3 {
				panic("a private title")
			}
			return nil
		}}, zipBytes(t, export), func(t *testing.T, f *form, u *upload) {
			started(StateFailed, nil, 2)(t, f, u)
			op, _ := f.current()
			for _, id := range op.Result.Sessions {
				if held, _, err := f.place.store.Provenance(t.Context(), string(id)); err != nil || !held {
					t.Errorf("the result names %s, which the home does not hold: %v", id, err)
				}
			}
			f.log.want(t, f.staging, 1, "private title")
		})
		run("unreadable archive", faulty{}, []byte("no zip"), func(t *testing.T, f *form, u *upload) {
			started(StateFailed, nil, 0)(t, f, u)
			if op, _ := f.current(); reasonOf(op.Err) != ReasonBadArchive {
				t.Errorf("the error is %v", op.Err)
			}
		})
		run("refused upload", faulty{}, nil, func(t *testing.T, f *form, u *upload) {
			if op, ok := f.current(); !ok || op.State != StateUploading {
				t.Errorf("during the upload the operation is %+v, %t", op, ok)
			}
			u.abandon()
			u.abandon()
			if op, ok := f.current(); ok {
				t.Errorf("a refused upload left the operation %+v", op)
			}
		})
		entered, stop := make(chan struct{}), make(chan struct{})
		run("stopped component", faulty{importErr: func() error {
			close(entered)
			<-stop
			return context.Canceled
		}}, zipBytes(t, export), func(t *testing.T, f *form, u *upload) {
			context.AfterFunc(f.ctx, func() { close(stop) })
			if err := u.start(f.place.options()); err != nil {
				t.Fatal(err)
			}
			<-entered
			f.close()
			if op, _ := f.current(); op.State != StateFailed || !errors.Is(op.Err, context.Canceled) {
				t.Errorf("close returned with the operation %+v", op)
			}
			if _, err := f.begin(); !errors.Is(err, errStopped) {
				t.Errorf("an upload after close = %v", err)
			}
		})
	}
}

// A run shows its progress, excludes every other import, and its result stays
// until the next one starts; an upload refused meanwhile does not replace it.
//
//dsh:test DH-T-XINSPECT-13
func TestOperationHoldsTheSlot(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	n := 0
	f := newForm(t, faulty{importErr: func() error {
		if n++; n == 2 {
			close(entered)
			<-resume
		}
		return nil
	}})
	if err := f.staged(t, zipBytes(t, os.DirFS(fixture))).start(f.place.options()); err != nil {
		t.Fatal(err)
	}
	<-entered
	if op, _ := f.current(); op.State != StateImporting || op.Done != 1 || op.Total != 3 {
		t.Errorf("inside the second conversation the operation is %+v", op)
	}
	if _, err := f.begin(); reasonOf(err) != ReasonBusy {
		t.Errorf("a second upload = %v", err)
	}
	if _, err := f.im.Run(t.Context(), exportOf(), f.place.options(), nil); reasonOf(err) != ReasonBusy {
		t.Errorf("an import beside the form's = %v", err)
	}
	if got := f.staging.files(t); len(got) != 1 {
		t.Errorf("the staging folder holds %q, want the one upload", got)
	}
	close(resume)
	if op := f.end(t); op.State != StateDone || len(op.Result.Sessions) != 3 || op.Done != 3 {
		t.Errorf("the import ended as %+v", op)
	}
	f.staged(t, nil).abandon()
	if op, _ := f.current(); op.State != StateDone || len(op.Result.Sessions) != 3 {
		t.Errorf("after a refused upload the last result is %+v", op)
	}
	f.free(t)
}

// An import whose staging file cannot be removed is done all the same and says
// that the copy is left; the slot is free and the next upload sweeps the file.
//
//dsh:test DH-T-XINSPECT-13
func TestImportWithACopyLeft(t *testing.T) {
	f := newForm(t, faulty{})
	remove := f.staging.remove
	f.staging.removeWait = 0
	f.staging.remove = func(path string) error { return &fs.PathError{Op: "remove", Path: path, Err: errors.New("in use")} }
	if err := f.staged(t, zipBytes(t, os.DirFS(fixture))).start(f.place.options()); err != nil {
		t.Fatal(err)
	}
	op := f.end(t)
	if op.State != StateDone || !op.CopyLeft || len(op.Result.Sessions) != 3 {
		t.Errorf("the import ended as %+v", op)
	}
	page := serve(t, f, 0).page(t)
	for _, want := range []string{`data-state="done"`, "The temporary copy of the uploaded file could not be removed.", "Conversations imported: 3"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q: %s", want, page)
		}
	}
	for _, id := range op.Result.Sessions {
		if !strings.Contains(page, string(id)) {
			t.Errorf("the page does not list %s: %s", id, page)
		}
	}
	f.log.want(t, f.staging, 1)
	f.staging.remove = remove
	u := f.staged(t, nil)
	if got := f.staging.files(t); len(got) != 1 {
		t.Errorf("the next upload left %q", got)
	}
	u.abandon()
	f.free(t)
}

// A panic while the staged file is opened fails the import too.
//
//dsh:test DH-T-XINSPECT-13
func TestPanicWhileOpeningFailsTheImport(t *testing.T) {
	f := newForm(t, faulty{})
	if _, err := f.run(&upload{}, Options{}); err == nil { // it has no staged file, so opening it panics
		t.Error("the import did not fail")
	}
	f.log.want(t, f.staging, 1)
}

// panicky is a store that panics inside an import and keeps what it read from.
type panicky struct {
	Store
	export io.Reader
}

func (p *panicky) Import(_ context.Context, r io.Reader, _ sqlite.ImportOptions) (store.Header, error) {
	p.export = r
	panic("the store broke")
}

// A panic of the store closes the export it was reading, so that the writer ends.
func TestPanicEndsTheExportWriter(t *testing.T) {
	p := newPlace(t)
	st := &panicky{Store: p.store}
	im := New(Config{}, Deps{Store: st, Blobs: p.blobs, Workspaces: p.reg})
	func() {
		defer func() {
			if v := recover(); v != "the store broke" {
				t.Errorf("the import panicked with %v", v)
			}
		}()
		_, err := im.Run(t.Context(), exportOf("a", chat("a", question)), p.options(), nil)
		t.Errorf("the import returned %v", err)
	}()
	if n, err := st.export.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("the export is still open: read %d bytes, %v", n, err)
	}
	must(im.Reserve()).Release()
}

// A slot frees only its own hold.
func TestSlotReleasesOnce(t *testing.T) {
	im := New(Config{}, Deps{})
	first := must(im.Reserve())
	first.Release()
	second := must(im.Reserve())
	first.Release()
	if _, err := im.Reserve(); reasonOf(err) != ReasonBusy {
		t.Errorf("a late release freed the next holder's slot: %v", err)
	}
	if _, err := first.Run(t.Context(), exportOf(), Options{}, nil); reasonOf(err) != ReasonBusy {
		t.Errorf("a run in a released slot = %v", err)
	}
	second.Release()
}

// One slot runs one import at a time, and a release during a run frees the
// importer only when the run is over.
func TestSlotRunsOneImport(t *testing.T) {
	p := newPlace(t)
	entered, resume := make(chan struct{}), make(chan struct{})
	n := 0
	im := New(Config{}, Deps{Store: faulty{Store: p.store, importErr: func() error {
		if n++; n == 1 {
			close(entered)
			<-resume
		}
		return nil
	}}, Blobs: p.blobs, Workspaces: p.reg})
	slot := must(im.Reserve())
	var ranErr error
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		_, ranErr = slot.Run(t.Context(), os.DirFS(fixture), p.options(), nil)
	}()
	t.Cleanup(func() { <-ran })
	<-entered
	if _, err := slot.Run(t.Context(), exportOf(), p.options(), nil); reasonOf(err) != ReasonBusy {
		t.Errorf("a second run in the slot = %v", err)
	}
	slot.Release()
	if _, err := im.Reserve(); reasonOf(err) != ReasonBusy {
		t.Errorf("the slot was free during its run: %v", err)
	}
	close(resume)
	if <-ran; ranErr != nil {
		t.Errorf("the run ended with %v", ranErr)
	}
	must(im.Reserve()).Release()
}
