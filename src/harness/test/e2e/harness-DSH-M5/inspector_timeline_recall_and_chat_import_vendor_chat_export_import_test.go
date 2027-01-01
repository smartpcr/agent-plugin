//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/chatimport"
)

// The e2e suite of Stage 9.5 (DH-D-XINSPECT-7, C227; M5-TC-40): x/chatimport with
// its default limits over the SQLite store of a temp home, and the built
// "dsh import chat" on the same homes. The step trace is mcrTrace's and the
// scenario's testing.TB is pfoTB.

const (
	vciFeature = "inspector_timeline_recall_and_chat_import_vendor_chat_export_import.feature"
	vciPkg     = "../../../internal/x/chatimport"
	vciExport  = vciPkg + "/testdata/export"
	vciCount   = 3 // the conversations of the fixture

	// vciLarge is the entry scenario 3's ZIP lies about.
	vciLarge = "chat_sessions/conv-search.json"
	// vciImage is the digest of the one image of the fixture, in conv-files.
	vciImage     = "b1ff9c8ea3a780bad09b346c423d2d0e46815926879b18e841d928376a946640"
	vciImageFile = "chat_sessions/conv-files_files/f1_dot.png"
	vciImageFrom = "deepseek-chat/conv-files@2025-03-01T08:30:00Z"
)

var (
	vciSuiteT *testing.T
	vciKW     map[string][]string
)

// vciHome is a temp home with one workspace.
type vciHome struct {
	tb     *pfoTB
	layout home.Layout
	ws     workspace.Workspace

	st  *sqlite.Store
	reg *workspace.Registry
}

func vciNewHome(tb *pfoTB) *vciHome {
	h := &vciHome{tb: tb, layout: temphome.New(tb)}
	tb.Cleanup(h.close)
	h.open()
	h.ws = lssMust(h.reg.Add(context.Background(), tb.TempDir()))
	return h
}

func (h *vciHome) open() {
	h.st = lssMust(sqlite.OpenHome(context.Background(), h.layout))
	h.reg = lssMust(workspace.Open(context.Background(), h.st))
}

func (h *vciHome) close() {
	if h.st == nil {
		return
	}
	st := h.st
	h.st, h.reg = nil, nil
	if err := st.Close(context.Background()); err != nil {
		h.tb.Errorf("close the store: %v", err)
	}
}

// reopen closes the store and opens it again, so what is read next is on disk.
func (h *vciHome) reopen() {
	h.close()
	h.open()
}

func (h *vciHome) importer() chatimport.Importer {
	return chatimport.New(chatimport.Config{}, chatimport.Deps{
		Store: h.st, Blobs: lssMust(blob.New(h.layout)), Workspaces: h.reg})
}

func (h *vciHome) run(src fs.FS) chatimport.Result {
	return lssMust(h.importer().Run(context.Background(), src, chatimport.Options{Workspace: h.ws.ID}, nil))
}

// vciCLI is what one run of the built dsh gave.
type vciCLI struct {
	code        int
	stdout, all string
}

// dsh has the built program import export into the home while this process has the
// home's store closed.
func (h *vciHome) dsh(export string) vciCLI {
	h.close()
	defer h.open()
	p, err := launcher.Run(h.tb, 2*time.Minute, launcher.Program{
		Argv: []string{dshbin.Path(h.tb), "--home", h.layout.Root(), "import", "chat", export, "--workspace", h.ws.ID},
		Dir:  h.tb.TempDir(),
	})
	if err != nil {
		h.tb.Fatalf("dsh import chat: %v\n%s", err, p.Stderr.String())
	}
	out := p.Stdout.String()
	return vciCLI{code: p.Process.ExitCode(), stdout: out, all: out + p.Stderr.String()}
}

func (h *vciHome) list() []store.Summary {
	page := lssMust(h.st.List(context.Background(), store.Query{Limit: store.MaxPage}))
	if page.Next != "" {
		h.tb.Fatalf("the home holds more than %d sessions", store.MaxPage)
	}
	return page.Summaries
}

// rows is the home's sessions by id, each with its provenance, its membership and
// every event, in the form of chatimport.golden. Whether a session joined and
// works in the workspace stands for its path and id, which differ between homes.
func (h *vciHome) rows() string {
	ctx := context.Background()
	list := h.list()
	slices.SortFunc(list, func(a, b store.Summary) int { return strings.Compare(a.Header.ID, b.Header.ID) })
	var b strings.Builder
	for _, s := range list {
		_, from, err := h.st.Provenance(ctx, s.Header.ID)
		lssOK(err)
		ws, _, err := h.reg.WorkspaceOf(ctx, session.ID(s.Header.ID))
		lssOK(err)
		fmt.Fprintf(&b, "session %s from %s created %s, in the workspace: %t, works there: %t\n", s.Header.ID, from,
			s.Header.CreatedAt.UTC().Format(time.RFC3339), ws == h.ws.ID, s.Header.Cwd == h.ws.Path)
		var file bytes.Buffer
		lssOK(h.st.Export(ctx, &file, s.Header.ID, sqlite.ExportOptions{}))
		// The first line is the export's header and the last its trailer.
		lines := strings.SplitAfter(file.String(), "\n")
		b.WriteString(strings.Join(lines[1:len(lines)-2], ""))
	}
	return b.String()
}

// vciArchive is a ZIP on disk that counts the bytes read of it.
type vciArchive struct {
	io.ReaderAt
	path string
	read atomic.Int64
}

func (a *vciArchive) ReadAt(p []byte, off int64) (int, error) {
	n, err := a.ReaderAt.ReadAt(p, off)
	a.read.Add(int64(n))
	return n, err
}

type vciState struct {
	tb   *pfoTB
	src  fs.FS
	home *vciHome

	rows   string // after the first import
	list   []store.Summary
	second chatimport.Result

	lying *vciArchive
	err   error
	after int64 // bytes Plan read of the lying ZIP
}

// step registers f, whose failures on s.tb are the step's error.
func (s *vciState) step(ctx *godog.ScenarioContext, text string, f func()) {
	ctx.Step("^"+text+"$", func() error { return s.tb.run(f) })
}

func (s *vciState) fixture() {
	s.src = os.DirFS(filepath.FromSlash(vciExport))
	lssMust(fs.Stat(s.src, "manifest.json"))
}

func (s *vciState) imported() {
	s.home = vciNewHome(s.tb)
	res := s.home.run(s.src)
	if len(res.Sessions) != vciCount || len(res.Skipped) != 0 || res.OmittedByLimit != 0 || res.AlreadyImported != 0 {
		s.tb.Fatalf("the import gave %+v, want %d sessions and nothing left out", res, vciCount)
	}
	s.home.reopen()
	s.rows, s.list = s.home.rows(), s.home.list()
}

func (s *vciState) equalGolden(path string) error {
	return s.tb.run(func() {
		want := string(lssMust(os.ReadFile(filepath.Join(filepath.FromSlash(vciPkg), filepath.FromSlash(path)))))
		if want == "" || s.rows != want {
			s.tb.Errorf("the session rows differ from %s:\n%s", path, golden.Diff(want, s.rows))
		}
	})
}

func (s *vciState) holdsImage() {
	_, row, ok := strings.Cut(s.rows, " from "+vciImageFrom+" ")
	row, _, _ = strings.Cut(row, "\nsession ")
	if !ok || !strings.Contains(row, "image:"+vciImage) {
		s.tb.Fatalf("the session of %s does not cite image:%s", vciImageFrom, vciImage)
	}
	want := lssMust(fs.ReadFile(s.src, vciImageFile))
	f := lssMust(lssMust(blob.New(s.home.layout)).Open(context.Background(), blob.Ref{Kind: blob.KindImage, Digest: vciImage, Size: int64(len(want))}))
	defer f.Close()
	if got := lssMust(io.ReadAll(f)); !bytes.Equal(got, want) {
		s.tb.Errorf("the home holds %d bytes as the image, not the %d of the export", len(got), len(want))
	}
}

func (s *vciState) commandSameRows() {
	other := vciNewHome(s.tb)
	r := other.dsh(s.zip("export.zip", 0))
	if r.code != output.OK || strings.Count(r.stdout, "imported ses_") != vciCount {
		s.tb.Fatalf("dsh import chat exited %d:\n%s", r.code, r.all)
	}
	if got := other.rows(); got != s.rows {
		s.tb.Errorf("the command stored other rows:\n%s", golden.Diff(s.rows, got))
	}
}

func (s *vciState) importedAgain() {
	s.second = s.home.run(s.src)
	s.home.reopen()
}

func (s *vciState) unchanged() {
	if got := s.home.list(); !reflect.DeepEqual(got, s.list) {
		s.tb.Errorf("the session list is\n%+v\nand was\n%+v", got, s.list)
	}
	if got := s.home.rows(); got != s.rows {
		s.tb.Errorf("the session rows changed:\n%s", golden.Diff(s.rows, got))
	}
}

func (s *vciState) planAll(status string) error {
	return s.tb.run(func() {
		plan := lssMust(s.home.importer().Plan(context.Background(), s.src, chatimport.Options{}))
		got := []string{}
		for _, c := range plan.Conversations {
			got = append(got, c.Conversation+" "+string(c.Status))
		}
		slices.Sort(got)
		want := []string{"conv-files " + status, "conv-search " + status, "conv-turns " + status}
		if !slices.Equal(got, want) || len(plan.Skipped) != 0 || plan.OmittedByLimit != 0 {
			s.tb.Errorf("Plan gave %+v, want %q", plan, want)
		}
	})
}

func (s *vciState) secondStoredNone(n int) error {
	if len(s.second.Sessions) != 0 || s.second.AlreadyImported != n || len(s.second.Skipped) != 0 {
		return fmt.Errorf("the second import gave %+v", s.second)
	}
	return nil
}

func (s *vciState) commandAddsNone() {
	r := s.home.dsh(s.zip("export.zip", 0))
	if want := fmt.Sprintf("%d conversations were already imported\n", vciCount); r.code != output.OK || r.stdout != want {
		s.tb.Fatalf("dsh import chat exited %d, want the output %q:\n%s", r.code, want, r.all)
	}
	s.unchanged()
}

// zip writes the fixture as a ZIP in a new temp directory and is its path. With
// declared set, the header of vciLarge gives that size in place of the true one.
func (s *vciState) zip(name string, declared uint64) string {
	path := filepath.Join(s.tb.TempDir(), name)
	f := lssMust(os.Create(path))
	defer f.Close()
	w := zip.NewWriter(f)
	lssOK(fs.WalkDir(s.src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(s.src, p)
		if err != nil {
			return err
		}
		if p == vciLarge && declared != 0 {
			return vciLyingEntry(w, p, b, declared)
		}
		e, err := w.Create(p)
		if err == nil {
			_, err = e.Write(b)
		}
		return err
	}))
	lssOK(errors.Join(w.Close(), f.Close()))
	return path
}

// vciLyingEntry adds b as the entry name whose header declares another size.
func vciLyingEntry(w *zip.Writer, name string, b []byte, declared uint64) error {
	var packed bytes.Buffer
	c, err := flate.NewWriter(&packed, flate.DefaultCompression)
	if err != nil {
		return err
	}
	if _, err = c.Write(b); err != nil {
		return err
	}
	if err = c.Close(); err != nil {
		return err
	}
	e, err := w.CreateRaw(&zip.FileHeader{Name: name, Method: zip.Deflate, CRC32: crc32.ChecksumIEEE(b),
		CompressedSize64: uint64(packed.Len()), UncompressedSize64: declared})
	if err != nil {
		return err
	}
	_, err = e.Write(packed.Bytes())
	return err
}

// plan runs Plan on the ZIP at path. Its directory is read before the count
// starts, so what is counted is what Plan itself reads.
func (s *vciState) plan(path string) (*vciArchive, chatimport.Plan, error) {
	f := lssMust(os.Open(path))
	defer f.Close()
	a := &vciArchive{ReaderAt: f, path: path}
	zr := lssMust(zip.NewReader(a, lssMust(f.Stat()).Size()))
	a.read.Store(0)
	p, err := chatimport.New(chatimport.Config{}, chatimport.Deps{}).Plan(context.Background(), zr, chatimport.Options{})
	return a, p, err
}

func (s *vciState) lyingZIP(mib int) error {
	return s.tb.run(func() {
		s.fixture()
		path := s.zip("large.zip", uint64(mib)<<20)
		z := lssMust(zip.OpenReader(path))
		defer z.Close()
		i := slices.IndexFunc(z.File, func(f *zip.File) bool { return f.Name == vciLarge })
		if i < 0 || z.File[i].UncompressedSize64 != uint64(mib)<<20 {
			s.tb.Fatalf("no entry %s of the ZIP declares %d MiB", vciLarge, mib)
		}
		if size := lssMust(os.Stat(path)).Size(); size > 1<<20 {
			s.tb.Fatalf("the ZIP holds %d bytes, want a lying header and not its data", size)
		}
		s.lying = &vciArchive{path: path}
	})
}

func (s *vciState) planLying() {
	s.lying, _, s.err = s.plan(s.lying.path)
	s.after = s.lying.read.Load()
}

func (s *vciState) refusedUnread(reason string) error {
	if got, _ := herr.ReasonOf(s.err); string(got) != reason || !strings.Contains(s.err.Error(), vciLarge) {
		return fmt.Errorf("Plan gave %v, want %s for %s", s.err, reason, vciLarge)
	}
	if s.after != 0 {
		return fmt.Errorf("Plan read %d bytes of the archive, want none", s.after)
	}
	return nil
}

// trueSizePlanned shows that only the declared size refused the first ZIP, and
// that the count would have seen a read.
func (s *vciState) trueSizePlanned() {
	size := uint64(lssMust(fs.Stat(s.src, vciLarge)).Size())
	a, plan, err := s.plan(s.zip("true.zip", size))
	if err != nil || len(plan.Conversations) != vciCount || len(plan.Skipped) != 0 {
		s.tb.Fatalf("Plan of the ZIP with the true size gave %+v, %v", plan, err)
	}
	if a.read.Load() == 0 {
		s.tb.Error("no read of the planned ZIP was counted")
	}
}

func (s *vciState) commandRefuses(reason string) error {
	return s.tb.run(func() {
		h := vciNewHome(s.tb)
		r := h.dsh(s.lying.path)
		if r.code != output.Limit || r.stdout != "" || !strings.Contains(r.all, reason) {
			s.tb.Errorf("dsh import chat exited %d, want %d and %s:\n%s", r.code, output.Limit, reason, r.all)
		}
		if list := h.list(); len(list) != 0 {
			s.tb.Errorf("the refused export stored %d sessions", len(list))
		}
	})
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_vendor_chat_export_import(ctx *godog.ScenarioContext) {
	s := &vciState{tb: &pfoTB{TB: vciSuiteT}}
	lssTB = s.tb
	new(mcrTrace).register(ctx, vciKW)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, s.tb.end())
	})

	s.step(ctx, `the synthetic export fixture`, s.fixture)
	s.step(ctx, `it is imported into a temp home`, s.imported)
	ctx.Step(`^the session rows equal "([^"]*)"$`, s.equalGolden)
	s.step(ctx, `the home holds the image the session of "conv-files" cites`, s.holdsImage)
	s.step(ctx, `the built "dsh import chat" stores the same rows from the fixture's ZIP in another temp home`, s.commandSameRows)

	s.step(ctx, `the fixture imported once`, func() { s.fixture(); s.imported() })
	s.step(ctx, `it is imported again`, s.importedAgain)
	s.step(ctx, `the session list is unchanged`, s.unchanged)
	ctx.Step(`^"Plan" reports every conversation "([^"]*)"$`, s.planAll)
	ctx.Step(`^the second import stored no session and counted (\d+) conversations as already imported$`, s.secondStoredNone)
	s.step(ctx, `the built "dsh import chat" of the fixture's ZIP also leaves the session list unchanged`, s.commandAddsNone)

	ctx.Step(`^a ZIP whose entry declares (\d+) MiB$`, s.lyingZIP)
	s.step(ctx, `"Plan" runs`, s.planLying)
	ctx.Step(`^it fails "([^"]*)" without reading the entry$`, s.refusedUnread)
	s.step(ctx, `the same ZIP with the entry's true size is read and planned`, s.trueSizePlanned)
	ctx.Step(`^the built "dsh import chat" refuses the first ZIP with "([^"]*)" and stores no session$`, s.commandRefuses)
}

func TestE2E_inspector_timeline_recall_and_chat_import_vendor_chat_export_import(t *testing.T) {
	var err error
	if vciKW, err = mcrKeywords(vciFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	vciSuiteT = t
	suite := godog.TestSuite{
		Name:                "inspector_timeline_recall_and_chat_import_vendor_chat_export_import",
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_vendor_chat_export_import,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{vciFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the vendor chat export import scenarios failed")
	}
}
