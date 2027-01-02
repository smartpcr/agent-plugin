package chatimport

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// fixture is the committed synthetic export, extracted.
const fixture = "testdata/export"

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// place is a temp home with one workspace.
type place struct {
	home  home.Layout
	store *sqlite.Store
	blobs *blob.Store
	reg   *workspace.Registry
	ws    workspace.Workspace
}

func newPlace(t *testing.T) *place {
	t.Helper()
	l := temphome.New(t)
	s := must(sqlite.OpenHome(t.Context(), l))
	t.Cleanup(func() { s.Close(context.Background()) })
	reg := must(workspace.Open(t.Context(), s))
	return &place{home: l, store: s, blobs: must(blob.New(l)), reg: reg, ws: must(reg.Add(t.Context(), t.TempDir()))}
}

func (p *place) importer(cfg Config) Importer {
	return New(cfg, Deps{Store: p.store, Blobs: p.blobs, Workspaces: p.reg})
}

func (p *place) options() Options { return Options{Workspace: p.ws.ID} }

// sessions is every session row of the home with its events, by id. The path of
// the workspace, which differs between runs, is replaced.
func (p *place) sessions(t *testing.T) string {
	t.Helper()
	page := must(p.store.List(t.Context(), store.Query{}))
	slices.SortFunc(page.Summaries, func(a, b store.Summary) int { return cmp.Compare(a.Header.ID, b.Header.ID) })
	var b strings.Builder
	for _, s := range page.Summaries {
		_, from, err := p.store.Provenance(t.Context(), s.Header.ID)
		if err != nil {
			t.Fatal(err)
		}
		wsID, _, err := p.reg.WorkspaceOf(t.Context(), session.ID(s.Header.ID))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "session %s from %s created %s, in the workspace: %t, works there: %t\n", s.Header.ID, from,
			s.Header.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), wsID == p.ws.ID, s.Header.Cwd == p.ws.Path)
		var file bytes.Buffer
		if err := p.store.Export(t.Context(), &file, s.Header.ID, sqlite.ExportOptions{}); err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(file.String(), "\n")
		b.WriteString(strings.Join(lines[1:len(lines)-2], ""))
	}
	return b.String()
}

// zipOf is the files of src as a ZIP.
func zipOf(t *testing.T, src fs.FS) *zip.ReadCloser {
	t.Helper()
	path := filepath.Join(t.TempDir(), "export.zip")
	f := must(os.Create(path))
	w := zip.NewWriter(f)
	if err := errors.Join(w.AddFS(src), w.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	z := must(zip.OpenReader(path))
	t.Cleanup(func() { z.Close() })
	return z
}

// The fixture, extracted or as the ZIP it came in, imports as the sessions of the
// golden: the branch the site shows, without the round the vendor withdrew, with
// an error code for each question whose reply is left out.
//
//dsh:test DH-T-XINSPECT-12
func TestImportMatchesGolden(t *testing.T) {
	for name, src := range map[string]fs.FS{"directory": os.DirFS(fixture), "zip": zipOf(t, os.DirFS(fixture))} {
		t.Run(name, func(t *testing.T) {
			p := newPlace(t)
			res, err := p.importer(Config{}).Run(t.Context(), src, p.options(), nil)
			if err != nil || len(res.Sessions) != 3 || len(res.Skipped) != 0 {
				t.Fatalf("Run = %+v, %v", res, err)
			}
			golden.Assert(t, "chatimport", p.sessions(t))
			// The image the golden cites is in the home.
			img := must(os.ReadFile(filepath.Join(fixture, "chat_sessions", "conv-files_files", "f1_dot.png")))
			ref := imageRef(attachments.AdmittedImage{Data: img})
			if !strings.Contains(p.sessions(t), ref.String()) {
				t.Errorf("no session cites the image %s", ref)
			}
			stored := must(p.blobs.Open(t.Context(), ref))
			defer stored.Close()
			if got := must(io.ReadAll(stored)); !bytes.Equal(got, img) {
				t.Errorf("the home holds %d other bytes as the image", len(got))
			}
		})
	}
}

// An imported session has its title before anything opens it: in the stored row
// the navigation reads, which is up to the end of the log. A conversation without
// a title of its own shows its first question.
func TestImportStoresTheTitle(t *testing.T) {
	p := newPlace(t)
	res := must(p.importer(Config{}).Run(t.Context(), os.DirFS(fixture), p.options(), nil))
	var titles []string
	for _, id := range res.Sessions {
		r := must(p.store.OpenRead(t.Context(), string(id)))
		head := event.Seq(len(must(r.Read(t.Context(), 0, 0, store.ReadOptions{}))))
		st, v := views.StoredState(title.TitleFold(title.Config{}), r.Header(), must(r.Checkpoints(t.Context())), head)
		if v.State != views.Current {
			t.Errorf("the title of %s is %v", id, v.State)
		}
		titles = append(titles, st.Text)
		if err := r.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}
	slices.Sort(titles)
	if want := []string{"Four questions", "Tides in Lisbon", "What do these show? [file:"}; !slices.Equal(titles, want) {
		t.Errorf("titles = %q; want %q", titles, want)
	}
}

// A second import adds nothing, even below a limit the first one reached, and the
// plan names every conversation as imported. A copy imports them once more.
//
//dsh:test DH-T-XINSPECT-13
func TestSecondImportAddsNothing(t *testing.T) {
	p := newPlace(t)
	im, src := p.importer(Config{}), os.DirFS(fixture)
	o := p.options()
	o.MaxSessions = 2
	res, err := im.Run(t.Context(), src, o, nil)
	if err != nil || len(res.Sessions) != 2 || res.OmittedByLimit != 1 {
		t.Fatalf("first Run = %+v, %v", res, err)
	}
	before := p.sessions(t)
	res, err = im.Run(t.Context(), src, o, nil)
	if err != nil || len(res.Sessions) != 0 || res.AlreadyImported != 2 || res.OmittedByLimit != 1 {
		t.Fatalf("second Run = %+v, %v", res, err)
	}
	if got := p.sessions(t); got != before {
		t.Errorf("the second import changed the sessions:\n%s", golden.Diff(before, got))
	}
	plan := must(im.Plan(t.Context(), src, o))
	if len(plan.Conversations) != 2 || plan.OmittedByLimit != 1 {
		t.Fatalf("Plan = %+v", plan)
	}
	for _, c := range plan.Conversations {
		if c.Status != StatusImported {
			t.Errorf("Plan says %s for %s", c.Status, c.Conversation)
		}
	}
	o.Copy = true
	if res, err = im.Run(t.Context(), src, o, nil); err != nil || len(res.Sessions) != 2 {
		t.Fatalf("Run with Copy = %+v, %v", res, err)
	}
}

// Plan converts what Run would and writes nothing, also without any store.
func TestPlanWritesNothing(t *testing.T) {
	plan, err := New(Config{}, Deps{}).Plan(t.Context(), os.DirFS(fixture), Options{})
	if err != nil || len(plan.Conversations) != 3 {
		t.Fatalf("Plan without a store = %+v, %v", plan, err)
	}
	if c := plan.Conversations[0]; c.Conversation != "conv-search" || c.Status != StatusImport || c.Title != "Tides in Lisbon" || c.Events == 0 {
		t.Errorf("the newest conversation is planned as %+v", c)
	}
	if c := plan.Conversations[2]; c.Images != 1 {
		t.Errorf("the conversation with an image is planned as %+v", c)
	}
	p := newPlace(t)
	must(p.importer(Config{}).Plan(t.Context(), os.DirFS(fixture), p.options()))
	if got := p.sessions(t); got != "" {
		t.Errorf("Plan stored:\n%s", got)
	}
}

// sealed fails the test when it is read after it was closed off.
type sealed struct {
	io.ReaderAt
	t      *testing.T
	closed bool
}

func (s *sealed) ReadAt(p []byte, off int64) (int, error) {
	if s.closed {
		s.t.Errorf("the archive was read at %d", off)
	}
	return s.ReaderAt.ReadAt(p, off)
}

// An entry that declares 300 MiB is refused from the archive's directory alone:
// not one byte of the archive is read once its directory is.
func TestOversizedEntryRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "export.zip")
	out := must(os.Create(path))
	w := zip.NewWriter(out)
	must(must(w.Create(manifestEntry)).Write([]byte(`{"export_format_version":3}`)))
	must(must(w.CreateRaw(&zip.FileHeader{Name: indexEntry, Method: zip.Deflate, CompressedSize64: 4, UncompressedSize64: 300 << 20})).Write([]byte("tiny")))
	if err := errors.Join(w.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	f := must(os.Open(path))
	defer f.Close()
	r := &sealed{ReaderAt: f, t: t}
	zr := must(zip.NewReader(r, must(f.Stat()).Size()))
	r.closed = true
	_, err := New(Config{}, Deps{}).Plan(t.Context(), zr, Options{})
	if got, _ := herr.ReasonOf(err); got != ReasonEntryTooLarge {
		t.Errorf("Plan = %v; want %s", err, ReasonEntryTooLarge)
	}
}

const (
	manifest3 = `{"export_format_version":3}`
	question  = `{"id":1,"parent_id":null,"role":"USER","status":"FINISHED","inserted_at":"2025-01-01T00:00:00Z","fragments":[{"type":"REQUEST","content":"q"}]}`
)

// exportOf is an export whose conversations, given as id and file text in turn,
// are listed from the newest to the oldest.
func exportOf(convs ...string) fstest.MapFS {
	src := fstest.MapFS{manifestEntry: {Data: []byte(manifest3)}}
	var rows []string
	for i := 0; i < len(convs); i += 2 {
		rows = append(rows, fmt.Sprintf(`{"id":%q,"inserted_at":"2025-01-01T00:00:00Z","updated_at":"2025-01-01T00:%02d:00Z"}`, convs[i], 59-i))
		src[conversationEntry(convs[i])] = &fstest.MapFile{Data: []byte(convs[i+1])}
	}
	src[indexEntry] = &fstest.MapFile{Data: []byte("[" + strings.Join(rows, ",") + "]")}
	return src
}

func chat(id string, messages ...string) string {
	return fmt.Sprintf(`{"id":%q,"title":"About %s","inserted_at":"2025-01-01T00:00:00Z","messages":[%s]}`, id, id, strings.Join(messages, ","))
}

// An export that is not whole, not of version 3 or over a limit is refused, and
// nothing of it is stored.
//
//dsh:test DH-T-XINSPECT-13
func TestExportRefused(t *testing.T) {
	good := func() fstest.MapFS { return exportOf("a", chat("a", question)) }
	with := func(name, text string) fs.FS {
		src := good()
		src[name] = &fstest.MapFile{Data: []byte(text)}
		return src
	}
	without := func(name string) fs.FS {
		src := good()
		delete(src, name)
		return src
	}
	zipped := func(names ...string) fs.FS {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		for _, n := range names {
			must(w.Create(n))
		}
		w.Close()
		return must(zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len())))
	}
	if got, want := New(Config{}, Deps{}).Limits(), (Limits{MaxSessions: 1000, MaxArchiveBytes: 512 << 20, MaxEntryBytes: 256 << 20}); got != want {
		t.Errorf("the default limits are %+v; want %+v", got, want)
	}
	p := newPlace(t)
	total := int64(0)
	for _, f := range good() {
		total += int64(len(f.Data))
	}
	for name, tc := range map[string]struct {
		src  fs.FS
		cfg  Config
		want herr.Reason
	}{
		"two entries of one name": {zipped("a.json", "a.json"), Config{}, ReasonBadArchive},
		"a name outside":          {zipped("../a.json"), Config{}, ReasonBadArchive},
		"a backslash":             {zipped(`..\a.json`), Config{}, ReasonBadArchive},
		"no manifest":             {without(manifestEntry), Config{}, ReasonBadArchive},
		"no such directory":       {os.DirFS("testdata/none"), Config{}, ReasonBadArchive},
		"another version":         {with(manifestEntry, `{"export_format_version":4}`), Config{}, ReasonUnsupportedVersion},
		"no version":              {with(manifestEntry, `{}`), Config{}, ReasonUnsupportedVersion},
		"no index":                {without(indexEntry), Config{}, ReasonBadIndex},
		"an index of no rows":     {with(indexEntry, `{}`), Config{}, ReasonBadIndex},
		"a row without times":     {with(indexEntry, `[{"id":"a"}]`), Config{}, ReasonBadIndex},
		"too much together":       {good(), Config{MaxArchiveBytes: total - 1}, ReasonArchiveTooLarge},
		"a large entry":           {good(), Config{MaxEntryBytes: 30}, ReasonEntryTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := p.importer(tc.cfg).Run(t.Context(), tc.src, p.options(), nil)
			if got, _ := herr.ReasonOf(err); got != tc.want {
				t.Errorf("Run = %v; want %s", err, tc.want)
			}
			if got := p.sessions(t); got != "" {
				t.Errorf("a refused export stored:\n%s", got)
			}
		})
	}
	if _, err := p.importer(Config{MaxArchiveBytes: total}).Run(t.Context(), good(), p.options(), nil); err != nil {
		t.Errorf("an export at the limit: %v", err)
	}
}

// A file that holds more than it declares stops being read there.
func TestReadStopsAtDeclaredSize(t *testing.T) {
	a := &archive{src: fstest.MapFS{"f": {Data: []byte("12345")}}, sizes: map[string]int64{"f": 4}}
	if _, err := a.read(t.Context(), "f"); reasonOf(err) != ReasonEntryTooLarge {
		t.Errorf("read = %v", err)
	}
	a.sizes["f"] = 5
	if b, err := a.read(t.Context(), "f"); err != nil || string(b) != "12345" {
		t.Errorf("read = %q, %v", b, err)
	}
}

func reasonOf(err error) herr.Reason {
	r, _ := herr.ReasonOf(err)
	return r
}

// A conversation that fails leaves nothing behind, is listed with its reason, and
// the next older one takes its place under the limit.
//
//dsh:test DH-T-XINSPECT-13
func TestFailedConversationIsSkipped(t *testing.T) {
	src := exportOf("bad", chat("bad"), "gone", "", "../up", "", "other", chat("not-other", question), "text", "{",
		"good", chat("good", question), "old", chat("old", question))
	delete(src, conversationEntry("gone"))
	delete(src, conversationEntry("../up"))
	p := newPlace(t)
	o := p.options()
	o.MaxSessions = 1
	res, err := p.importer(Config{}).Run(t.Context(), src, o, nil)
	if err != nil || len(res.Sessions) != 1 || res.OmittedByLimit != 1 {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	var got []string
	for _, s := range res.Skipped {
		got = append(got, s.Conversation+" "+string(s.Reason))
	}
	want := []string{"bad chatimport/malformed", "gone chatimport/missing-entry", "../up chatimport/malformed",
		"other chatimport/malformed", "text chatimport/malformed"}
	if !slices.Equal(got, want) {
		t.Errorf("skipped %q; want %q", got, want)
	}
	if res.Skipped[0].Title != "About bad" {
		t.Errorf("the skipped conversation is titled %q", res.Skipped[0].Title)
	}
	if n := len(must(p.reg.Members(t.Context(), p.ws.ID))); n != 1 {
		t.Errorf("the workspace has %d members", n)
	}
}

// A cancelled import keeps what it stored and lists it.
//
//dsh:test DH-T-XINSPECT-13
func TestCancelledImportKeepsWhatItStored(t *testing.T) {
	p := newPlace(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	res, err := p.importer(Config{}).Run(ctx, os.DirFS(fixture), p.options(), func(done, total int) {
		if total != 3 {
			t.Errorf("progress says %d of %d", done, total)
		}
		if done == 1 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || len(res.Sessions) != 1 || res.OmittedByLimit != 2 {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if n := len(must(p.reg.Members(t.Context(), p.ws.ID))); n != 1 {
		t.Errorf("the workspace has %d members", n)
	}
}

// One importer runs one import at a time.
//
//dsh:test DH-T-XINSPECT-13
func TestSecondImportIsBusy(t *testing.T) {
	p := newPlace(t)
	im := p.importer(Config{})
	var inner error
	if _, err := im.Run(t.Context(), exportOf("a", chat("a", question)), p.options(), func(done, _ int) {
		if done == 0 {
			_, inner = im.Run(t.Context(), exportOf(), p.options(), nil)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if reasonOf(inner) != ReasonBusy {
		t.Errorf("an import during another = %v", inner)
	}
	if _, err := im.Run(t.Context(), exportOf(), p.options(), nil); err != nil {
		t.Errorf("an import after another = %v", err)
	}
	if _, err := im.Run(t.Context(), exportOf(), Options{Workspace: "ws_none"}, nil); err == nil {
		t.Error("an import into an unknown workspace succeeded")
	}
}

// faulty is a home whose store or registry fails where it is told to.
type faulty struct {
	*sqlite.Store
	*workspace.Registry
	importErr func() error
	attachErr error
}

func (f faulty) Import(ctx context.Context, r io.Reader, o sqlite.ImportOptions) (store.Header, error) {
	if f.importErr != nil {
		if err := f.importErr(); err != nil {
			return store.Header{}, err
		}
	}
	return f.Store.Import(ctx, r, o)
}

func (f faulty) AttachTx(ctx context.Context, tx *sql.Tx, id string, s session.ID) error {
	if f.attachErr != nil {
		return f.attachErr
	}
	return f.Registry.AttachTx(ctx, tx, id, s)
}

// A conversation the store refuses is skipped; a store that fails ends the import
// with its error, and the result lists what was stored before it.
//
//dsh:test DH-T-XINSPECT-13
func TestStoreFailures(t *testing.T) {
	src := exportOf("a", chat("a", question), "b", chat("b", question), "c", chat("c", question))
	run := func(t *testing.T, f faulty) (*place, Result, error) {
		p := newPlace(t)
		f.Store, f.Registry = p.store, p.reg
		res, err := New(Config{}, Deps{Store: f, Blobs: p.blobs, Workspaces: f}).Run(t.Context(), src, p.options(), nil)
		return p, res, err
	}
	// second fails the second import with err.
	second := func(err error) (func() error, *int) {
		n := new(int)
		return func() error {
			if *n++; *n == 2 {
				return err
			}
			return nil
		}, n
	}
	for name, refusal := range map[string]error{
		"an export":           store.Errorf(sqlite.CodeInvalidExport, "no"),
		"too large an export": store.Errorf(sqlite.CodeExportTooLarge, "no"),
		"a log":               fmt.Errorf("import: %w", store.Errorf(store.CodeInvalidBatch, "no")),
		"an event type":       fmt.Errorf("import: %w", &event.UnknownTypeError{}),
	} {
		t.Run("a refused session is skipped: "+name, func(t *testing.T) {
			fail, _ := second(refusal)
			_, res, err := run(t, faulty{importErr: fail})
			if err != nil || len(res.Sessions) != 2 || len(res.Skipped) != 1 || res.Skipped[0].Conversation != "b" || res.Skipped[0].Reason != ReasonNotStored {
				t.Errorf("Run = %+v, %v", res, err)
			}
		})
	}
	for name, failure := range map[string]error{
		"a full disk":      &store.Error{Code: sqlite.CodeFull},
		"a held lock":      &store.Error{Code: sqlite.CodeBusy},
		"a closed store":   store.ErrClosed,
		"an unknown error": errors.New("boom"),
	} {
		t.Run("a failing store ends the import: "+name, func(t *testing.T) {
			fail, tried := second(failure)
			_, res, err := run(t, faulty{importErr: fail})
			if !errors.Is(err, failure) || len(res.Sessions) != 1 || len(res.Skipped) != 0 || res.OmittedByLimit != 2 {
				t.Errorf("Run = %+v, %v", res, err)
			}
			if *tried != 2 {
				t.Errorf("%d conversations were tried", *tried)
			}
		})
	}
	t.Run("a session that cannot join the workspace is not stored", func(t *testing.T) {
		boom := errors.New("no such workspace")
		p, res, err := run(t, faulty{attachErr: boom})
		if !errors.Is(err, boom) || len(res.Sessions) != 0 || len(res.Skipped) != 0 {
			t.Errorf("Run = %+v, %v", res, err)
		}
		if got := p.sessions(t); got != "" {
			t.Errorf("left behind:\n%s", got)
		}
	})
}

// A home that cannot take an image ends the import; one whose object of that
// image is damaged costs only the conversation that cites it.
//
//dsh:test DH-T-XINSPECT-13
func TestImageStoreFailures(t *testing.T) {
	const entry = "chat_sessions/a_files/dot.png"
	dot := pixel(t, color.NRGBA{R: 1, A: 255})
	src := exportOf("a", chat("a", imageQuestion(entry)), "b", chat("b", question))
	src[entry] = &fstest.MapFile{Data: dot}
	setup := func(t *testing.T) (p *place, object string) {
		p = newPlace(t)
		must(p.blobs.Put(t.Context(), blob.KindImage, bytes.NewReader(dot), 0))
		object, _ = p.blobs.Path(imageRef(attachments.AdmittedImage{Data: dot}))
		if err := os.Chmod(object, 0o600); err != nil {
			t.Fatal(err)
		}
		return p, object
	}
	t.Run("no directory for images", func(t *testing.T) {
		p, object := setup(t)
		dir := filepath.Dir(filepath.Dir(object))
		if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		res, err := p.importer(Config{}).Run(t.Context(), src, p.options(), nil)
		if reasonOf(err) != home.ReasonNotDirectory || len(res.Sessions)+len(res.Skipped) != 0 {
			t.Errorf("Run = %+v, %v", res, err)
		}
	})
	t.Run("a damaged object", func(t *testing.T) {
		p, object := setup(t)
		if err := os.WriteFile(object, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := p.importer(Config{}).Run(t.Context(), src, p.options(), nil)
		if err != nil || len(res.Sessions) != 1 || len(res.Skipped) != 1 || res.Skipped[0].Conversation != "a" || res.Skipped[0].Reason != ReasonNotStored {
			t.Errorf("Run = %+v, %v", res, err)
		}
	})
}

const (
	cutOffHome      = "DSH_TEST_CHATIMPORT_HOME"
	cutOffWorkspace = "DSH_TEST_CHATIMPORT_WORKSPACE"
	cutOffStatus    = 73
)

// cutOff is a registry whose process dies once a session joined its workspace.
type cutOff struct{ *workspace.Registry }

func (c cutOff) AttachTx(ctx context.Context, tx *sql.Tx, id string, s session.ID) error {
	if err := c.Registry.AttachTx(ctx, tx, id, s); err != nil {
		return err
	}
	os.Exit(cutOffStatus)
	return nil
}

// TestCutOffChild is the process TestImportCutOffAtMembership starts.
func TestCutOffChild(t *testing.T) {
	root := os.Getenv(cutOffHome)
	if root == "" {
		t.Skip("run by TestImportCutOffAtMembership")
	}
	l := home.New(root)
	s := must(sqlite.OpenHome(t.Context(), l))
	d := Deps{Store: s, Blobs: must(blob.New(l)), Workspaces: cutOff{must(workspace.Open(t.Context(), s))}}
	res, err := New(Config{}, d).Run(t.Context(), os.DirFS(fixture), Options{Workspace: os.Getenv(cutOffWorkspace)}, nil)
	t.Fatalf("the import was not cut off: %+v, %v", res, err)
}

// An import whose process dies between a session's events and its membership
// leaves no session, so the next import stores it instead of skipping it.
//
//dsh:test DH-T-XINSPECT-13
func TestImportCutOffAtMembership(t *testing.T) {
	p := newPlace(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCutOffChild$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), cutOffHome+"="+p.home.Root(), cutOffWorkspace+"="+p.ws.ID)
	out, err := cmd.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != cutOffStatus {
		t.Fatalf("the child ended with %v:\n%s", err, out)
	}
	if got := p.sessions(t); got != "" {
		t.Fatalf("the cut off import left:\n%s", got)
	}
	res, err := p.importer(Config{}).Run(t.Context(), os.DirFS(fixture), p.options(), nil)
	if err != nil || len(res.Sessions) != 3 || res.AlreadyImported != 0 {
		t.Fatalf("the next Run = %+v, %v", res, err)
	}
	if n := len(must(p.reg.Members(t.Context(), p.ws.ID))); n != 3 {
		t.Errorf("the workspace has %d members", n)
	}
}

// A session that only has the id of an imported conversation is not taken for it,
// by the plan as by the import; one another import stored meanwhile is.
//
//dsh:test DH-T-XINSPECT-13
func TestSessionIDConflict(t *testing.T) {
	src := exportOf("a", chat("a", question), "b", chat("b", question))
	first := New(Config{}, Deps{}).(*importer)
	_, rows, err := first.open(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	taken := store.Header{ID: sessionID(rows[0].key()), CreatedAt: rows[0].updated}
	conflict := func(t *testing.T, p *place) {
		t.Helper()
		o := p.options()
		o.MaxSessions = 1
		plan, err := p.importer(Config{}).Plan(t.Context(), src, o)
		if err != nil || len(plan.Conversations) != 1 || plan.Conversations[0].Conversation != "b" || plan.Conversations[0].Status != StatusImport {
			t.Fatalf("Plan = %+v, %v", plan, err)
		}
		res, err := p.importer(Config{}).Run(t.Context(), src, o, nil)
		if err != nil || res.AlreadyImported != 0 || !slices.Equal(res.Sessions, []session.ID{session.ID(sessionID(rows[1].key()))}) || len(res.Skipped) != 1 {
			t.Fatalf("Run = %+v, %v", res, err)
		}
		if !slices.Equal(plan.Skipped, res.Skipped) || plan.OmittedByLimit != res.OmittedByLimit {
			t.Errorf("Plan left out %+v and %d, Run %+v and %d", plan.Skipped, plan.OmittedByLimit, res.Skipped, res.OmittedByLimit)
		}
		// A copy has an id of its own, so nothing is in its way.
		o.Copy = true
		if plan := must(p.importer(Config{}).Plan(t.Context(), src, o)); len(plan.Conversations) != 1 || plan.Conversations[0].Conversation != "a" {
			t.Errorf("Plan of a copy = %+v", plan)
		}
		if s := res.Skipped[0]; s.Conversation != "a" || s.Reason != ReasonNotStored || !strings.Contains(s.Message, taken.ID) {
			t.Errorf("skipped %+v", s)
		}
	}
	t.Run("a native session", func(t *testing.T) {
		p := newPlace(t)
		if err := p.store.Seed(t.Context(), taken, nil); err != nil {
			t.Fatal(err)
		}
		conflict(t, p)
	})
	t.Run("a session of another origin", func(t *testing.T) {
		p := newPlace(t)
		var file bytes.Buffer
		if err := sqlite.WriteExport(&file, store.Header{ID: rows[0].key() + "0", CreatedAt: taken.CreatedAt}, nil); err != nil {
			t.Fatal(err)
		}
		must(p.store.Import(t.Context(), &file, sqlite.ImportOptions{NewID: taken.ID}))
		conflict(t, p)
	})
	t.Run("the same conversation", func(t *testing.T) {
		p := newPlace(t)
		res, err := p.importer(Config{}).Run(t.Context(), src, p.options(), func(done, _ int) {
			if done == 0 {
				must(p.importer(Config{}).Run(t.Context(), src, p.options(), nil))
			}
		})
		if err != nil || res.AlreadyImported != 2 || len(res.Sessions)+len(res.Skipped) != 0 {
			t.Errorf("Run = %+v, %v", res, err)
		}
	})
	// The home changes after the check and before the import's transaction.
	for name, tc := range map[string]struct {
		from           string
		imported, skip int
	}{
		"the same conversation at the last moment": {rows[0].key(), 1, 0},
		"another session at the last moment":       {rows[0].key() + "0", 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlace(t)
			o := p.options()
			o.MaxSessions = 1
			s := &overtaken{Store: p.store, first: store.Header{ID: tc.from, CreatedAt: taken.CreatedAt}}
			res, err := New(Config{}, Deps{Store: s, Blobs: p.blobs, Workspaces: p.reg}).Run(t.Context(), src, o, nil)
			if err != nil || res.AlreadyImported != tc.imported || len(res.Skipped) != tc.skip || len(res.Sessions) != tc.skip {
				t.Errorf("Run = %+v, %v", res, err)
			}
		})
	}
}

// overtaken is a store in which another import stores a session of the header
// first under the id of the first session to be imported.
type overtaken struct {
	*sqlite.Store
	first store.Header
	done  bool
}

func (s *overtaken) Import(ctx context.Context, r io.Reader, o sqlite.ImportOptions) (store.Header, error) {
	if !s.done {
		s.done = true
		var file bytes.Buffer
		if err := sqlite.WriteExport(&file, s.first, nil); err != nil {
			return store.Header{}, err
		}
		if _, err := s.Store.Import(ctx, &file, sqlite.ImportOptions{NewID: o.NewID}); err != nil {
			return store.Header{}, err
		}
	}
	return s.Store.Import(ctx, r, o)
}

// changing is an export whose file name holds other bytes from its second read on.
type changing struct {
	fstest.MapFS
	name  string
	then  []byte
	opens int
}

func (c *changing) Open(name string) (fs.File, error) {
	if name == c.name {
		if c.opens++; c.opens == 2 {
			c.MapFS[name] = &fstest.MapFile{Data: c.then}
		}
	}
	return c.MapFS.Open(name)
}

// imageQuestion is question with the image entry of the export attached.
func imageQuestion(entry string) string {
	return strings.Replace(question, `"fragments":[`,
		`"fragments":[{"type":"FILE","files":[{"file_name":"dot.png","file_size":1,"is_image":true,"export_path":"`+entry+`"}]},`, 1)
}

func pixel(t *testing.T, c color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, c)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// An image that is another one when it is stored than when its conversation was
// converted costs the conversation: no session cites an image the home lacks.
//
//dsh:test DH-T-XINSPECT-13
func TestImageChangedDuringImport(t *testing.T) {
	const entry = "chat_sessions/a_files/dot.png"
	was, then := pixel(t, color.NRGBA{R: 1, A: 255}), pixel(t, color.NRGBA{R: 2, A: 255})
	if len(was) != len(then) {
		t.Fatalf("the images are %d and %d bytes", len(was), len(then))
	}
	src := &changing{name: entry, then: then, MapFS: exportOf("b", chat("b", question), "a", chat("a", imageQuestion(entry)))}
	src.MapFS[entry] = &fstest.MapFile{Data: was}
	p := newPlace(t)
	res, err := p.importer(Config{}).Run(t.Context(), src, p.options(), nil)
	if err != nil || len(res.Sessions) != 1 || len(res.Skipped) != 1 {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if s := res.Skipped[0]; s.Conversation != "a" || s.Reason != ReasonNotStored || !strings.Contains(s.Message, "changed during the import") {
		t.Errorf("skipped %+v", s)
	}
	for _, b := range [][]byte{was, then} {
		if f, err := p.blobs.Open(t.Context(), imageRef(attachments.AdmittedImage{Data: b})); err == nil {
			f.Close()
			t.Error("an image of the skipped conversation was stored")
		}
	}
}
