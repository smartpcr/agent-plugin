package upstreamimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

const fixture = "testdata/format4"

// copyFixture is a writable copy of the committed format-4 fixture.
func copyFixture(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "upstream")
	if err := os.CopyFS(dst, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	return dst
}

func openHome(t *testing.T) (home.Layout, *sqlite.Store, *blob.Store) {
	t.Helper()
	l := temphome.New(t)
	s, err := sqlite.OpenHome(bg, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(bg) })
	b, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	return l, s, b
}

// dump is every session of s exported, in id order.
func dump(t *testing.T, s *sqlite.Store) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, sum := range list(t, s) {
		if err := s.Export(bg, &out, sum.Header.ID, sqlite.ExportOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func list(t *testing.T, s *sqlite.Store) []store.Summary {
	t.Helper()
	p, err := s.List(bg, store.Query{Limit: store.MaxPage})
	if err != nil {
		t.Fatal(err)
	}
	return p.Summaries
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// M5-TC-11: the committed synthetic fixture imports to the committed dump.
func TestFormat4FixtureImportsToTheCommittedDump(t *testing.T) {
	_, s, blobs := openHome(t)
	plan, err := Scan(bg, fixture, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Refusals) != 0 || len(plan.Sessions) != 2 {
		t.Fatalf("plan = %+v, want two sessions and no refusal", plan)
	}
	a := plan.Sessions[0]
	if a.ID != "sess-a" || a.Upstream != 14 || a.Events != 13 || a.Blobs != 1 || a.SeqMap[6] != -1 || a.SeqMap[13] != 12 {
		t.Fatalf("sess-a = %+v: want the retired schedule/change dropped and the seq map kept", a)
	}
	if plan.Sessions[1].SeqMap != nil {
		t.Fatalf("sess-b kept every event but has a seq map %v", plan.Sessions[1].SeqMap)
	}
	res, err := Run(bg, plan, event.Default(), blobs, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Imported) != 2 {
		t.Fatalf("imported %+v", res.Imported)
	}
	rc, err := blobs.Open(bg, blob.Ref{Kind: blob.KindImage, Digest: "9f53a393e528fdbe12274d43223ec83480f91f39c49c9c69344ef1b26ad1196b", Size: 70})
	if err != nil {
		t.Fatalf("the attachment was not stored: %v", err)
	}
	_ = rc.Close()
	golden.Assert(t, "format4/expected", dump(t, s))
}

// frames compresses text as one Zstandard frame per line, concatenated.
func frames(t *testing.T, text []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, line := range bytes.SplitAfter(text, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		w, err := zstd.NewWriter(&out)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(line); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func exported(t *testing.T, root, path string) []byte {
	t.Helper()
	tr, err := translateFile(root, sessionFile{path: path, format: Format}, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := tr.export(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestZstdFramesTranslateAsThePlainFile(t *testing.T) {
	root := copyFixture(t)
	plain := filepath.Join(root, "--work-demo--", "sess-a", "session.v4.jsonl")
	text, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	z := filepath.Join(t.TempDir(), "session.v4.jsonl.zstd")
	writeFile(t, z, string(frames(t, text)))
	if !bytes.Equal(exported(t, root, z), exported(t, root, plain)) {
		t.Fatal("the multi-frame Zstandard file translates differently from the plain one")
	}
}

func TestFirstLineReadsPlainAndCompressedFiles(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "session.v4.jsonl")
	if _, err := FirstLine(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	for name, c := range map[string]struct {
		file, want string
		err        error
	}{
		"plain":      {"{\"version\":3}\r\nrest\n", `{"version":3}`, nil},
		"compressed": {string(frames(t, []byte("{\"version\":4}\nrest\n"))), `{"version":4}`, nil},
		"torn":       {`{"version":4}`, "", io.EOF},
	} {
		p := filepath.Join(t.TempDir(), "session.v4.jsonl")
		writeFile(t, p, c.file)
		if got, err := FirstLine(p); string(got) != c.want || !errors.Is(err, c.err) {
			t.Errorf("%s: %q, %v; want %q, %v", name, got, err, c.want, c.err)
		}
	}
}

func TestTornZstdFrameIsRefused(t *testing.T) {
	root := copyFixture(t)
	text, err := os.ReadFile(filepath.Join(root, "--work-demo--", "sess-b", "session.v4.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	z := frames(t, text)
	dir := filepath.Join(t.TempDir(), "up")
	writeFile(t, filepath.Join(dir, "s", "session.v4.jsonl.zstd"), string(z[:len(z)-5]))
	plan, err := Scan(bg, dir, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Sessions) != 0 || len(plan.Refusals) != 1 || plan.Refusals[0].Reason != ReasonMalformed {
		t.Fatalf("plan = %+v, want the torn file refused as malformed", plan)
	}
}

const headerV3 = `{"type":"session","version":3,"id":"old","createdAt":"2025-01-01T00:00:00Z","isSeeded":false,"delegationDepth":0}` + "\n"

// An older format is refused whole and the store is left unchanged.
func TestOlderFormatIsRefusedWhole(t *testing.T) {
	for name, file := range map[string]string{"generation": "session.v3.jsonl", "header": "session.v4.jsonl"} {
		t.Run(name, func(t *testing.T) {
			_, s, blobs := openHome(t)
			dir := filepath.Join(t.TempDir(), "up")
			writeFile(t, filepath.Join(dir, "old", file), headerV3+`{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}`+"\n")
			plan, err := Scan(bg, dir, event.Default())
			if err != nil {
				t.Fatal(err)
			}
			res, err := Run(bg, plan, event.Default(), blobs, s)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Imported) != 0 || len(res.Refusals) != 1 {
				t.Fatalf("result = %+v, want one refusal", res)
			}
			if got, _ := herr.ReasonOf(res.Refusals[0].Err()); got != ReasonFormatUnsupported {
				t.Fatalf("reason = %q, want %q", got, ReasonFormatUnsupported)
			}
			if !strings.Contains(res.Refusals[0].Message, "format 3") {
				t.Fatalf("message %q does not name the format", res.Refusals[0].Message)
			}
			if n := len(list(t, s)); n != 0 {
				t.Fatalf("the store holds %d sessions after a refused import", n)
			}
		})
	}
}

// INV-M5-4: a dry run lists the import and the refusal and writes nothing.
func TestDryRunWritesNothing(t *testing.T) {
	l, s, _ := openHome(t)
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	root := copyFixture(t)
	if err := os.RemoveAll(filepath.Join(root, "--work-demo--", "sess-a")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "--work-demo--", "old", "session.v2.jsonl"), "{}\n")
	before := hashFile(t, l.DB())
	plan, err := Scan(bg, root, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Sessions) != 1 || plan.Sessions[0].ID != "sess-b" || len(plan.Refusals) != 1 ||
		plan.Refusals[0].Reason != ReasonFormatUnsupported {
		t.Fatalf("plan = %+v, want one import and one format refusal", plan)
	}
	if b := plan.Sessions[0]; b.Parent != "" || b.Unlinked != "sess-a" {
		t.Fatalf("sess-b = %+v: its parent is not imported with it, so the link must be listed as dropped", b)
	}
	if hashFile(t, l.DB()) != before {
		t.Fatal("the dry run changed the database file")
	}
}

const headerV4 = `{"type":"session","version":4,"id":"s","createdAt":"2026-01-01T00:00:00Z","isSeeded":false,"delegationDepth":0}` + "\n"

func TestRefusals(t *testing.T) {
	start := `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}` + "\n"
	cases := []struct {
		name   string
		events string
		want   herr.Reason
	}{
		{"unknown ignorable type", start + `{"type":"usage/update","seq":1,"time":1,"data":{},"ignorable":true}` + "\n", ReasonUnmapped},
		{"unknown field", `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1,"mood":"good"}}` + "\n", ReasonUnmapped},
		{"unknown event field", `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1},"lane":2}` + "\n", ReasonUnmapped},
		{"seq gap", start + `{"type":"step/start","seq":2,"time":1,"data":{"turn":1,"step":1}}` + "\n", ReasonMalformed},
		{"not json", start + "nope\n", ReasonMalformed},
		{"missing blob", start + `{"type":"user/message","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"content":[{"type":"image","mimeType":"image/png","attachment":"` +
			strings.Repeat("ab", 32) + `"}]}}` + "\n", ReasonMissingBlob},
		{"surface op on a log event", `{"type":"turn/start","seq":0,"time":1,"surfaceOp":{"kind":"append"},"data":{"turn":1}}` + "\n", ReasonMalformed},
		{"unanswered call", start +
			`{"type":"step/start","seq":1,"time":1,"data":{"turn":1,"step":1}}` + "\n" +
			`{"type":"assistant/message","seq":2,"time":1,"surfaceOp":{"kind":"append"},"data":{"provider":"p","model":"m","content":[{"type":"toolCall","id":"c","name":"read","arguments":{}}]}}` + "\n" +
			`{"type":"step/end","seq":3,"time":1,"data":{"turn":1,"step":1}}` + "\n", ReasonUnbalanced},
		{"negative source", start + citing(`[-1]`), ReasonMalformed},
		{"negative range start", start + citing(`[[-1,0]]`), ReasonMalformed},
		{"future source", start + citing(`[1]`), ReasonMalformed},
		{"future range end", start + citing(`[[0,1]]`), ReasonMalformed},
		{"range to the largest seq", start + citing(`[[0,9223372036854775807]]`), ReasonMalformed},
		{"more cited seqs than precede", start + citing(`[0,[0,0]]`), ReasonMalformed},
		{"null source", start + citing(`[null]`), ReasonMalformed},
		{"null range start", start + citing(`[[null,0]]`), ReasonMalformed},
		{"null range end", start + citing(`[[0,null]]`), ReasonMalformed},
		{"fractional source", start + citing(`[0.5]`), ReasonMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "up")
			writeFile(t, filepath.Join(dir, "s", "session.v4.jsonl"), headerV4+c.events)
			_, err := translateFile(dir, sessionFile{path: filepath.Join(dir, "s", "session.v4.jsonl"), format: Format}, event.Default())
			var rf *refusal
			if !errors.As(err, &rf) || rf.reason != c.want {
				t.Fatalf("err = %v, want a %s refusal", err, c.want)
			}
		})
	}
}

// A stray closing delimiter after a line's value makes the line malformed: the
// whole file is refused and the store is left unchanged, whether the delimiter
// follows the header or an event after a good one.
func TestTrailingDelimiterRefusesTheFileWhole(t *testing.T) {
	start := `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}`
	end := `{"type":"turn/end","seq":1,"time":2,"data":{"turn":1}}`
	for _, d := range []string{"]", "}"} {
		for name, text := range map[string]string{
			"header": strings.TrimSuffix(headerV4, "\n") + d + "\n" + start + "\n",
			"event":  headerV4 + start + d + "\n",
			"later":  headerV4 + start + "\n" + end + d + "\n",
		} {
			t.Run(name+" "+d, func(t *testing.T) {
				_, s, blobs := openHome(t)
				dir := filepath.Join(t.TempDir(), "up")
				writeFile(t, filepath.Join(dir, "s", "session.v4.jsonl"), text)
				plan, err := Scan(bg, dir, event.Default())
				if err != nil {
					t.Fatal(err)
				}
				res, err := Run(bg, plan, event.Default(), blobs, s)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Imported) != 0 || len(res.Refusals) != 1 || res.Refusals[0].Reason != ReasonMalformed {
					t.Fatalf("result = %+v, want one %s refusal", res, ReasonMalformed)
				}
				if n := len(list(t, s)); n != 0 {
					t.Fatalf("the store holds %d sessions after a refused import", n)
				}
			})
		}
	}
}

// A null source entry or range endpoint is not seq 0: it refuses the whole
// file, and the store is left unchanged.
func TestNullSourcesRefuseTheFileWhole(t *testing.T) {
	start := `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}` + "\n"
	for _, src := range []string{`[null]`, `[[null,0]]`, `[[0,null]]`} {
		t.Run(src, func(t *testing.T) {
			_, s, blobs := openHome(t)
			dir := filepath.Join(t.TempDir(), "up")
			writeFile(t, filepath.Join(dir, "s", "session.v4.jsonl"), headerV4+start+citing(src))
			plan, err := Scan(bg, dir, event.Default())
			if err != nil {
				t.Fatal(err)
			}
			res, err := Run(bg, plan, event.Default(), blobs, s)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Imported) != 0 || len(res.Refusals) != 1 || res.Refusals[0].Reason != ReasonMalformed {
				t.Fatalf("result = %+v, want one %s refusal", res, ReasonMalformed)
			}
			if n := len(list(t, s)); n != 0 {
				t.Fatalf("the store holds %d sessions after a refused import", n)
			}
		})
	}
}

// A torn last line, one without its newline, is discarded as upstream does.
func TestTornLastLineIsDiscarded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "up")
	path := filepath.Join(dir, "s", "session.v4.jsonl")
	writeFile(t, path, headerV4+`{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}`+"\n"+`{"type":"turn/end","seq":1,`)
	tr, err := translateFile(dir, sessionFile{path: path, format: Format}, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.recs) != 1 {
		t.Fatalf("translated %d events, want the torn line dropped", len(tr.recs))
	}
}

// citing is a tool call at seq 1 citing the given sourceEventSeqs.
func citing(sources string) string {
	return `{"type":"tool/call","seq":1,"time":1,"sourceEventSeqs":` + sources +
		`,"data":{"callId":"c","name":"read","arguments":"{}"}}` + "\n"
}

// A bad source list refuses its file in the scan a dry run makes, instead of
// panicking or expanding the range before the check, and the scan goes on.
func TestScanRefusesBadSourcesAndContinues(t *testing.T) {
	root := copyFixture(t)
	start := `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}` + "\n"
	writeFile(t, filepath.Join(root, "x", "neg", "session.v4.jsonl"), headerV4+start+citing(`[-1]`))
	writeFile(t, filepath.Join(root, "x", "wide", "session.v4.jsonl"),
		strings.Replace(headerV4, `"id":"s"`, `"id":"w"`, 1)+start+citing(`[[0,9223372036854775807]]`))
	plan, err := Scan(bg, root, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Sessions) != 2 || len(plan.Refusals) != 2 {
		t.Fatalf("plan = %+v, want the two fixture sessions and two refusals", plan)
	}
	for _, r := range plan.Refusals {
		if r.Reason != ReasonMalformed {
			t.Fatalf("refusal %+v, want %s", r, ReasonMalformed)
		}
	}
}

func setLimit(t *testing.T, n int64) {
	t.Helper()
	old := sessionLimit
	sessionLimit = n
	t.Cleanup(func() { sessionLimit = old })
}

// The working set of a translation is bounded: a session whose export lines
// pass the limit is refused whole, and so is a file of events translated to
// nothing, whose seq map alone would grow without bound.
func TestSessionPastTheLimitIsRefused(t *testing.T) {
	setLimit(t, 2048)
	plan, err := Scan(bg, fixture, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Refusals) != 1 || plan.Refusals[0].Reason != ReasonTooLarge || !strings.Contains(plan.Refusals[0].File, "sess-a") {
		t.Fatalf("plan = %+v, want sess-a refused as %s", plan, ReasonTooLarge)
	}
	dir := filepath.Join(t.TempDir(), "up")
	path := filepath.Join(dir, "s", "session.v4.jsonl")
	var b strings.Builder
	b.WriteString(headerV4)
	for i := range 1000 {
		b.WriteString(`{"type":"schedule/change","seq":` + strconv.Itoa(i) + `,"time":1,"data":{}}` + "\n")
	}
	writeFile(t, path, b.String())
	_, err = translateFile(dir, sessionFile{path: path, format: Format}, event.Default())
	var rf *refusal
	if !errors.As(err, &rf) || rf.reason != ReasonTooLarge {
		t.Fatalf("err = %v, want a %s refusal", err, ReasonTooLarge)
	}
}

// Parents are imported before their children; a link is kept only to a parent
// of the plan, and one outside it (or in a cycle) is listed as dropped.
func TestLineageOrdersParentsFirst(t *testing.T) {
	got := lineage([]Session{{ID: "a", Parent: "b"}, {ID: "b"}, {ID: "c", Parent: "c"}, {ID: "d", Parent: "x"}})
	want := []Session{{ID: "b"}, {ID: "c", Unlinked: "c"}, {ID: "d", Unlinked: "x"}, {ID: "a", Parent: "b"}}
	if !slices.EqualFunc(got, want, func(a, b Session) bool { return a.ID == b.ID && a.Parent == b.Parent && a.Unlinked == b.Unlinked }) {
		t.Fatalf("lineage = %+v, want %+v", got, want)
	}
}

// The child keeps its parent imported in the same run (the golden holds the
// creator); a home whose own native session has the parent's id never becomes
// the child's creator, by the importer or by the store's KeepCreator check.
func TestParentLinkBindsOnlyToTheImportedParent(t *testing.T) {
	_, s, blobs := openHome(t)
	plan, err := Scan(bg, fixture, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(bg, plan, event.Default(), blobs, s); err != nil {
		t.Fatal(err)
	}
	if h := storedHeader(t, s, "sess-b"); h.Creator != "sess-a" {
		t.Fatalf("sess-b creator = %q, want sess-a", h.Creator)
	}

	_, s2, blobs2 := openHome(t)
	if _, err := s2.Create(bg, store.Header{ID: "sess-a", CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}, store.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(fixture, "--work-demo--", "sess-b", "session.v4.jsonl")
	tr, err := translateFile(fixture, sessionFile{path: child, format: Format}, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	err = tr.importInto(bg, s2, sqlite.ImportOptions{KeepCreator: true})
	if se := (*store.Error)(nil); !errors.As(err, &se) || se.Code != sqlite.CodeInvalidExport || !strings.Contains(se.Msg, "not a session imported") {
		t.Fatalf("KeepCreator to a native session: err = %v, want it refused", err)
	}
	only := Plan{Root: fixture, Sessions: lineage([]Session{plan.Sessions[1]}), Refusals: []Refusal{}}
	res, err := Run(bg, only, event.Default(), blobs2, s2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Imported) != 1 || res.Imported[0].Unlinked != "sess-a" {
		t.Fatalf("imported %+v, want sess-b with its link dropped", res.Imported)
	}
	if h := storedHeader(t, s2, "sess-b"); h.Creator != "" {
		t.Fatalf("sess-b bound to the home's native sess-a (creator %q)", h.Creator)
	}
}

// A run after one that stored only the parent (a crash before the child, or a
// root that gained the child since) leaves the parent as it is, imports the
// child linked to it, and ends with the dump of one whole import; a further
// run imports nothing and refuses nothing.
func TestRerunImportsTheChildOfAParentStoredBefore(t *testing.T) {
	_, s, blobs := openHome(t)
	plan, err := Scan(bg, fixture, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	if plan.Sessions[0].ID != "sess-a" || plan.Sessions[1].Parent != "sess-a" {
		t.Fatalf("plan = %+v, want sess-a then its child sess-b", plan.Sessions)
	}
	first := Plan{Root: fixture, Sessions: plan.Sessions[:1], Refusals: []Refusal{}}
	if _, err := Run(bg, first, event.Default(), blobs, s); err != nil {
		t.Fatal(err)
	}
	res, err := Run(bg, plan, event.Default(), blobs, s)
	if err != nil {
		t.Fatalf("the rerun stopped: %v", err)
	}
	if len(res.Existing) != 1 || res.Existing[0].ID != "sess-a" || len(res.Refusals) != 0 ||
		len(res.Imported) != 1 || res.Imported[0].ID != "sess-b" || res.Imported[0].Parent != "sess-a" || res.Imported[0].Unlinked != "" {
		t.Fatalf("rerun = %+v, want sess-a already imported and sess-b imported linked to it", res)
	}
	if h := storedHeader(t, s, "sess-b"); h.Creator != "sess-a" {
		t.Fatalf("sess-b creator = %q, want sess-a", h.Creator)
	}
	golden.Assert(t, "format4/expected", dump(t, s))

	res, err = Run(bg, plan, event.Default(), blobs, s)
	if err != nil || len(res.Imported) != 0 || len(res.Existing) != 2 || len(res.Refusals) != 0 {
		t.Fatalf("third run = %+v, %v; want both sessions already imported", res, err)
	}
}

// A native session holding a planned id refuses that file (session/exists)
// without stopping the run: the next session is still imported, its link to
// the refused id dropped.
func TestNativeSessionOfThePlannedIDIsRefusedAndTheRunGoesOn(t *testing.T) {
	_, s, blobs := openHome(t)
	if _, err := s.Create(bg, store.Header{ID: "sess-a", CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}, store.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	plan, err := Scan(bg, fixture, event.Default())
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(bg, plan, event.Default(), blobs, s)
	if err != nil {
		t.Fatalf("Run stopped at the native sess-a: %v", err)
	}
	if len(res.Refusals) != 1 || res.Refusals[0].Reason != ReasonExists || !strings.HasSuffix(filepath.ToSlash(res.Refusals[0].File), "sess-a/session.v4.jsonl") ||
		len(res.Existing) != 0 || len(res.Imported) != 1 || res.Imported[0].ID != "sess-b" || res.Imported[0].Unlinked != "sess-a" {
		t.Fatalf("result = %+v, want sess-a refused and sess-b imported unlinked", res)
	}
	if h := storedHeader(t, s, "sess-b"); h.Creator != "" {
		t.Fatalf("sess-b bound to the native sess-a (creator %q)", h.Creator)
	}
}

func storedHeader(t *testing.T, s *sqlite.Store, id string) store.Header {
	t.Helper()
	for _, sum := range list(t, s) {
		if sum.Header.ID == id {
			return sum.Header
		}
	}
	t.Fatalf("no session %s", id)
	return store.Header{}
}
