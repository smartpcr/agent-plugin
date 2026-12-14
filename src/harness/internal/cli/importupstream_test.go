package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upstreamimport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// The committed synthetic format-4 fixture of session/upstreamimport and its
// event dump golden (M5-TC-11).
var (
	upstreamFixture = filepath.Join("..", "session", "upstreamimport", "testdata", "format4")
	upstreamGolden  = filepath.Join(upstreamFixture, "expected.golden")
)

// upstreamAttachment is the fixture's one stored image, which sess-a cites.
var upstreamAttachment = blob.Ref{Kind: blob.KindImage, Digest: "9f53a393e528fdbe12274d43223ec83480f91f39c49c9c69344ef1b26ad1196b", Size: 70}

func absFixture(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(upstreamFixture)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// treeHash is the digest of every file name and its bytes under dir.
func treeHash(t *testing.T, dir string) [32]byte {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		h.Write([]byte(filepath.ToSlash(rel) + "\x00"))
		h.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return [32]byte(h.Sum(nil))
}

// upstreamDump exports every session of the home at root, in id order.
func upstreamDump(t *testing.T, root string) []byte {
	t.Helper()
	ctx := context.Background()
	s, err := sqlite.InspectHome(ctx, home.New(root))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	p, err := s.List(ctx, store.Query{Limit: store.MaxPage})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(p.Summaries))
	for _, sum := range p.Summaries {
		ids = append(ids, sum.Header.ID)
	}
	slices.Sort(ids)
	var out bytes.Buffer
	for _, id := range ids {
		if err := s.Export(ctx, &out, id, sqlite.ExportOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func wantUpstreamGolden(t *testing.T, got []byte) {
	t.Helper()
	want, err := os.ReadFile(upstreamGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the imported dump differs from %s:\n%s", filepath.ToSlash(upstreamGolden), got)
	}
}

// M5-TC-11: `dsh import upstream` of the committed fixture stores the dump of
// the golden, with the attachment, and leaves the fixture's bytes as they were.
func TestImportUpstreamFixtureEqualsTheGolden(t *testing.T) {
	root, fixture := t.TempDir(), absFixture(t)
	before := treeHash(t, fixture)
	r := adminRun(t, "", "--home", root, "import", "upstream", fixture, "--json")
	var doc importUpstreamDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &doc) != nil {
		t.Fatalf("import: %+v", r)
	}
	if len(doc.Sessions) != 2 || len(doc.Refusals) != 0 || doc.DryRun {
		t.Fatalf("import result = %+v, want two sessions and no refusal", doc)
	}
	wantUpstreamGolden(t, upstreamDump(t, root))
	blobs, err := blob.New(home.New(root))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := blobs.Open(context.Background(), upstreamAttachment)
	if err != nil {
		t.Fatalf("the attachment was not stored: %v", err)
	}
	_ = rc.Close()
	if treeHash(t, fixture) != before {
		t.Fatal("the import changed the fixture's bytes")
	}
}

// writeUpstream writes one upstream session file under dir.
func writeUpstream(t *testing.T, dir, rel, text string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

const upstreamV3 = `{"type":"session","version":3,"id":"old","createdAt":"2025-01-01T00:00:00Z","isSeeded":false,"delegationDepth":0}` + "\n" +
	`{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}` + "\n"

// An older format is refused whole: the command exits non-zero naming
// upstream/format-unsupported and the home's session list is unchanged.
func TestImportUpstreamRefusesAnOlderFormatWhole(t *testing.T) {
	root := t.TempDir()
	holdSession(t, root, "S1", 1)()
	list := func() string {
		r := adminRun(t, "", "--home", root, "session", "list", "--json")
		if r.status != output.OK {
			t.Fatalf("session list: %+v", r)
		}
		return r.stdout
	}
	before := list()
	dir := t.TempDir()
	writeUpstream(t, dir, "--work--/old/session.v3.jsonl", upstreamV3)

	r := adminRun(t, "", "--home", root, "import", "upstream", dir)
	if r.status != output.Invalid || !strings.Contains(r.stderr, "dsh import upstream: upstream/format-unsupported: ") ||
		!strings.Contains(r.stdout, "refused ") {
		t.Fatalf("import of a format-3 file: %+v", r)
	}
	r = adminRun(t, "", "--home", root, "import", "upstream", dir, "--json")
	var doc importUpstreamDoc
	if r.status != output.Invalid || json.Unmarshal([]byte(r.stdout), &doc) != nil || len(doc.Refusals) != 1 ||
		doc.Refusals[0].Reason != upstreamimport.ReasonFormatUnsupported || !strings.Contains(r.stderr, "upstream/format-unsupported") {
		t.Fatalf("import --json of a format-3 file: %+v", r)
	}
	if after := list(); after != before {
		t.Fatalf("the refused import changed the session list:\n%s\nwant\n%s", after, before)
	}
}

// INV-M5-4: a dry run over one good and one format-2 file lists one import and
// one refusal, exits as the import would (non-zero, naming the refusal) and
// leaves the database file as it was; under --json its stdout is that one plan.
// The real import then stores the good session and refuses the other whole.
func TestImportUpstreamDryRunWritesNothing(t *testing.T) {
	root := t.TempDir()
	holdSession(t, root, "S1", 1)()
	db := home.New(root).DB()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(absFixture(t))); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "--work-demo--", "sess-a")); err != nil {
		t.Fatal(err)
	}
	writeUpstream(t, dir, "--work-demo--/old/session.v2.jsonl", "{}\n")
	before := hashFileBytes(t, db)

	r := adminRun(t, "", "--home", root, "import", "upstream", "--dry-run", dir)
	if r.status != output.Invalid || strings.Count(r.stdout, "would import ") != 1 || !strings.Contains(r.stdout, "would import sess-b ") ||
		strings.Count(r.stdout, "refused ") != 1 || !strings.Contains(r.stderr, "upstream/format-unsupported") ||
		!strings.Contains(r.stdout, "parent sess-a is not imported with it") {
		t.Fatalf("dry run: %+v", r)
	}
	r = adminRun(t, "", "--home", root, "import", "upstream", "--dry-run", "--json", dir)
	doc := oneJSONValue(t, r.stdout)
	if r.status != output.Invalid || !doc.DryRun || len(doc.Sessions) != 1 || doc.Sessions[0].ID != "sess-b" ||
		doc.Sessions[0].Unlinked != "sess-a" || len(doc.Refusals) != 1 ||
		doc.Refusals[0].Reason != upstreamimport.ReasonFormatUnsupported || !strings.Contains(r.stderr, "upstream/format-unsupported") {
		t.Fatalf("dry run --json: %+v", r)
	}
	if traceLine(t, r.stderr) != readTrace {
		t.Errorf("dry run trace = %q, want the read-only tree %s", traceLine(t, r.stderr), readTrace)
	}
	if hashFileBytes(t, db) != before {
		t.Fatal("the dry run changed the database file")
	}

	r = adminRun(t, "", "--home", root, "import", "upstream", dir)
	if r.status != output.Invalid || !strings.Contains(r.stdout, "imported sess-b ") || !strings.Contains(r.stderr, "upstream/format-unsupported") {
		t.Fatalf("import: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "show", "sess-b"); r.status != output.OK {
		t.Fatalf("sess-b was not stored: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "show", "old"); r.status != output.Invalid {
		t.Fatalf("the refused session was stored: %+v", r)
	}
}

// oneJSONValue decodes stdout, which must hold exactly one JSON value.
func oneJSONValue(t *testing.T, stdout string) importUpstreamDoc {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var doc importUpstreamDoc
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout is not a JSON result: %v\n%s", err, stdout)
	}
	var more json.RawMessage
	if err := dec.Decode(&more); err != io.EOF {
		t.Fatalf("stdout holds a second value after the result (%v): %s", err, more)
	}
	return doc
}

// Importing the fixture again stores nothing and fails nothing: both sessions
// are listed as already imported and the dump is the golden's.
func TestImportUpstreamRerunListsTheSessionsAlreadyImported(t *testing.T) {
	root, fixture := t.TempDir(), absFixture(t)
	if r := adminRun(t, "", "--home", root, "import", "upstream", fixture, "--json"); r.status != output.OK {
		t.Fatalf("first import: %+v", r)
	}
	r := adminRun(t, "", "--home", root, "import", "upstream", fixture, "--json")
	doc := oneJSONValue(t, r.stdout)
	if r.status != output.OK || len(doc.Sessions) != 0 || len(doc.Existing) != 2 || len(doc.Refusals) != 0 {
		t.Fatalf("second import: %+v", r)
	}
	r = adminRun(t, "", "--home", root, "import", "upstream", fixture)
	if r.status != output.OK || strings.Count(r.stdout, "already imported ") != 2 {
		t.Fatalf("third import: %+v", r)
	}
	wantUpstreamGolden(t, upstreamDump(t, root))
}

// A native session holding a planned id refuses that file with session/exists
// after the other session is stored: under --json stdout is still the one
// result document, listing what was stored, and the failure goes to stderr.
func TestImportUpstreamNativeIDIsRefusedAndKeepsOneJSONValue(t *testing.T) {
	root, fixture := t.TempDir(), absFixture(t)
	holdSession(t, root, "sess-a", 1)()
	r := adminRun(t, "", "--home", root, "import", "upstream", fixture, "--json")
	doc := oneJSONValue(t, r.stdout)
	if r.status != output.Busy || len(doc.Sessions) != 1 || doc.Sessions[0].ID != "sess-b" || doc.Sessions[0].Unlinked != "sess-a" ||
		len(doc.Refusals) != 1 || doc.Refusals[0].Reason != upstreamimport.ReasonExists || !strings.Contains(r.stderr, "session/exists") {
		t.Fatalf("import over a native sess-a: %+v", r)
	}
}

func hashFileBytes(t *testing.T, p string) [32]byte {
	t.Helper()
	h := sha256.New()
	// A write may sit in the write-ahead log, leaving the main file as it was.
	for _, f := range []string{p, p + "-wal"} {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) && f != p {
			h.Write([]byte("absent\x00"))
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		h.Write(b)
		h.Write([]byte{0})
	}
	return [32]byte(h.Sum(nil))
}

// INV-M5-4: a two-session import killed by launcher after a session's
// attachments leaves no event without its session and no session short of its
// events: killed at the first session, the store holds no session (the
// attachment it stored is only an unreferenced object); killed at the second,
// it holds exactly the first one whole. The import run again resumes, listing
// what the killed run stored as already imported, and stores the golden's dump.
func TestImportUpstreamCrashLeavesNoPartialSession(t *testing.T) {
	bin := dshbin.Path(t, "testhook")
	fixture := absFixture(t)
	for _, c := range []struct {
		at   string
		want []string
	}{{"sess-a", nil}, {"sess-b", []string{"sess-a"}}} {
		t.Run(c.at, func(t *testing.T) {
			shared := launcher.SharedHome(t)
			root := shared.Home.Root()
			h := shared.Spawn(t, launcher.Program{
				Argv: []string{bin, "--home", root, "import", "upstream", fixture},
				Env:  []string{upstreamimport.CrashAfterBlobsEnv + "=" + c.at},
			})
			mark := "upstreamimport: testhook crash after blobs " + c.at
			deadline := time.Now().Add(2 * time.Minute)
			for !strings.Contains(h.Stderr.String(), mark) {
				select {
				case <-h.Process.Exited():
					t.Fatalf("dsh exited (status %d) before %s's attachments:\n%s%s", h.Process.ExitCode(), c.at, h.Stdout.String(), h.Stderr.String())
				case <-time.After(50 * time.Millisecond):
				}
				if time.Now().After(deadline) {
					t.Fatalf("dsh never reached %s's attachments:\n%s", c.at, h.Stderr.String())
				}
			}
			if err := h.Stop(); err != nil {
				t.Fatalf("killing dsh: %v", err)
			}

			ctx := context.Background()
			blobs, err := blob.New(shared.Home)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := blobs.Open(ctx, upstreamAttachment)
			if err != nil {
				t.Fatalf("the kill came before the first session's attachment was stored: %v", err)
			}
			_ = rc.Close()

			db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(shared.Home.DB())+"?mode=ro&_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var ids []string
			rows, err := db.QueryContext(ctx, `SELECT id FROM sessions ORDER BY id`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			var orphans, short int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE session NOT IN (SELECT uid FROM sessions)`).Scan(&orphans); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sessions s WHERE s.next_seq <> (SELECT count(*) FROM events e WHERE e.session = s.uid)`).Scan(&short); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ids, c.want) || orphans != 0 || short != 0 {
				t.Fatalf("after the kill: sessions %v, %d orphan events, %d sessions short of events; want %v whole", ids, orphans, short, c.want)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			r := adminRun(t, "", "--home", root, "import", "upstream", fixture, "--json")
			doc := oneJSONValue(t, r.stdout)
			var existing []string
			for _, s := range doc.Existing {
				existing = append(existing, s.ID)
			}
			if r.status != output.OK || !slices.Equal(existing, c.want) || len(doc.Sessions) != 2-len(c.want) {
				t.Fatalf("the import run again: %+v", r)
			}
			wantUpstreamGolden(t, upstreamDump(t, root))
		})
	}
}
