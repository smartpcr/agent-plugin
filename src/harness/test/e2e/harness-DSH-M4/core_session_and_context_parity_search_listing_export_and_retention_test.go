//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

var slerBG = context.Background()

// slerChildEnv names the database process B opens; set only on the re-exec.
const slerChildEnv = "DSH_E2E_SLER_SEARCH_CHILD"

// slerGoldenDir holds the committed goldens of the transcript package.
var slerGoldenDir = filepath.Join("..", "..", "..", "internal", "session", "transcript", "testdata")

// slerFail aborts a step; slerTry turns it into the step's error.
type slerFail struct{ err error }

func slerCheck(err error) {
	if err != nil {
		panic(slerFail{err})
	}
}

func slerMust[T any](v T, err error) T {
	slerCheck(err)
	return v
}

func slerFailf(format string, args ...any) { panic(slerFail{fmt.Errorf(format, args...)}) }

func slerTry(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if f, ok := r.(slerFail); ok {
				err = f.err
				return
			}
			panic(r)
		}
	}()
	f()
	return nil
}

type slerState struct {
	cleanups []func()

	// Search scenario.
	childOut string

	// Export scenario.
	mem       *memstore.Store
	sq        *sqlite.Store
	draft     event.Draft
	archive   []byte
	transText string

	// Retention scenario.
	l       home.Layout
	db      string
	st      *sqlite.Store
	bs      *blob.Store
	now     time.Time
	a, p, x blob.Ref
	report  retention.Report

	// Listing scenario.
	entries []query.Entry
	asked   []int
	out     tools.SessionOut
}

func (s *slerState) cleanup(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *slerState) close() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// tempHome is a created, private home removed when the scenario ends.
func (s *slerState) tempHome() home.Layout {
	dir := slerMust(os.MkdirTemp("", "sler-e2e-*"))
	s.cleanup(func() {
		// Up to 40 tries 50 ms apart: a just-exited child may still hold a file.
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for range 40 {
			if os.RemoveAll(dir) == nil {
				return
			}
			<-tick.C
		}
	})
	l := home.New(filepath.Join(dir, "home"))
	slerCheck(home.Ensure(l))
	return l
}

// ---------------------------------------------------------------------------
// Scenario: FTS5 search finds CJK and Latin text in a second process.
// ---------------------------------------------------------------------------

func slerMessage(seq store.Seq, ms int64, role vocab.Role, text string) store.Record {
	m := slerMust(vocab.NewMessage(role, vocab.TextBlock(text)))
	var d event.Draft
	if role == vocab.RoleUser {
		d = slerMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
	} else {
		d = slerMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
	}
	return slerMust(d.Stamp(seq, ms))
}

func (s *slerState) processAAppends(cjk, latin string) error {
	return slerTry(func() {
		s.db = s.tempHome().DB()
		a := slerMust(sqlite.Open(slerBG, s.db))
		s.cleanup(func() { _ = a.Close(slerBG) })
		w := slerMust(a.Create(slerBG, store.Header{ID: "s1"}, store.CreateOptions{}))
		// Process A keeps the session open while process B searches.
		s.cleanup(func() { _ = w.Close(slerBG) })
		ms := time.Now().UnixMilli()
		slerCheck(w.Append(slerBG, store.Batch{First: 0, Records: []store.Record{
			slerMessage(0, ms, vocab.RoleUser, cjk),
			slerMessage(1, ms+1, vocab.RoleAssistant, latin),
		}}))
	})
}

func (s *slerState) processBSearches(q1, q2 string) error {
	return slerTry(func() {
		cmd := exec.Command(os.Args[0], "-test.run=^TestE2E_core_session_and_context_parity_search_listing_export_and_retention_searchChild$", "-test.count=1", "-test.v")
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(kv), "DSH_HOME=") {
				env = append(env, kv)
			}
		}
		cmd.Env = append(env, slerChildEnv+"="+s.db, "DSH_E2E_SLER_QUERIES="+q1+"\x1f"+q2)
		out, err := cmd.CombinedOutput()
		s.childOut = string(out)
		if err != nil {
			slerFailf("process B: %v\n%s", err, out)
		}
		if cmd.ProcessState.Pid() == os.Getpid() {
			slerFailf("process B ran in process A")
		}
	})
}

func (s *slerState) processBFinds(q string, seq int, id string) error {
	return slerTry(func() {
		for _, mode := range []search.Mode{search.Ranked, search.Literal} {
			want := fmt.Sprintf("hit %s %s %s %d\n", mode, strings.ReplaceAll(q, " ", "_"), id, seq)
			if !strings.Contains(s.childOut, want) {
				slerFailf("process B did not report %q:\n%s", strings.TrimSpace(want), s.childOut)
			}
		}
	})
}

func (s *slerState) processBSawStockFTS5(decl string) error {
	return slerTry(func() {
		if !strings.Contains(s.childOut, "decl "+decl) {
			slerFailf("event_fts is not declared %q:\n%s", decl, s.childOut)
		}
		// FTS5 comes compiled into the SQLite build; no extension is loaded.
		if !strings.Contains(s.childOut, "fts5 compiled 1\n") {
			slerFailf("FTS5 is not compiled into the SQLite build:\n%s", s.childOut)
		}
	})
}

// TestE2E_core_session_and_context_parity_search_listing_export_and_retention_searchChild
// is process B of the search scenario: it opens the home named by
// slerChildEnv as its own store instance, reports how event_fts was declared
// and whether FTS5 is compiled in, and prints one line per hit of each query
// in each mode. It does nothing outside that scenario.
func TestE2E_core_session_and_context_parity_search_listing_export_and_retention_searchChild(t *testing.T) {
	path := os.Getenv(slerChildEnv)
	if path == "" {
		return
	}
	st, err := sqlite.Open(slerBG, path, sqlite.WithKind("searcher"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(slerBG)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var decl string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name = 'event_fts'`).Scan(&decl); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("decl %s\n", decl)
	var fts5 int
	if err := db.QueryRow(`SELECT sqlite_compileoption_used('ENABLE_FTS5')`).Scan(&fts5); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("fts5 compiled %d\n", fts5)
	for _, q := range strings.Split(os.Getenv("DSH_E2E_SLER_QUERIES"), "\x1f") {
		for _, m := range []search.Mode{search.Ranked, search.Literal} {
			p, err := st.Search(slerBG, search.Query{Text: q, Mode: m})
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range p.Hits {
				fmt.Printf("hit %s %s %s %d\n", m, strings.ReplaceAll(q, " ", "_"), h.Session, h.Seq)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Scenario: Export bytes stable. The fixture is the one the committed goldens
// of internal/session/transcript were recorded from.
//
// KEEP IN SYNC: this fixture is a deliberate copy of the unit-test fixture
// that records those goldens. slerSeedTranscript mirrors seed() and
// slerBase/slerDraftText mirror its constants in
// internal/session/transcript/transcript_test.go; writeArchiveAndTranscript
// mirrors archive() in archive_test.go and write() in transcript_test.go.
// Any change to those helpers (followed by re-recording with -update) must be
// applied here in the same change, or this scenario fails for reasons
// unrelated to the product. Moving the fixture into a shared non-test
// package (for example internal/session/transcript/transcripttest) would
// remove the copy.
// ---------------------------------------------------------------------------

const (
	slerBase      = int64(1704164645000)
	slerDraftText = "half-written answer that is still streaming"
)

var errSlerGone = errors.New("object is gone")

type slerSeeder interface {
	Seed(ctx context.Context, h store.Header, recs []store.Record) error
}

func slerStamp(d event.Draft, err error, seq store.Seq) store.Record {
	slerCheck(err)
	return slerMust(d.Stamp(seq, slerBase+int64(seq)*1000))
}

func slerSeedTranscript(s slerSeeder) event.Draft {
	created := time.UnixMilli(slerBase).UTC()
	n := 0
	m := func(role vocab.Role, blocks ...vocab.Block) vocab.Message {
		n++
		return slerMust(vocab.RestoreMessage(fmt.Sprintf("msg_%02d", n), role, nil, blocks...))
	}
	var recs []store.Record
	add := func(d event.Draft, err error) {
		recs = append(recs, slerStamp(d, err, store.Seq(len(recs))))
	}
	args := json.RawMessage(`{"path":"notes.md"}`)
	add(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	add(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser,
		vocab.TextBlock(transcript.Quote("ship it on Friday")+"\nRead notes.md and summarise it."))}))
	add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m(vocab.RoleAssistant,
		vocab.ToolUseBlock("c1", "read_file", args))}))
	add(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "read_file", Arguments: string(args)}))
	add(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1", Message: m(vocab.RoleTool,
		vocab.ToolResultBlock("c1", false, vocab.Part{Text: &vocab.Text{Text: "# Notes\n```\ncode\n```"}}))}))
	add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m(vocab.RoleAssistant,
		vocab.TextBlock("The notes hold one code block."))}))
	add(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	add(event.TurnStartType.Draft(event.TurnStart{Turn: 2}))
	add(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser,
		vocab.TextBlock("And the second file?"))}))
	first := func(d event.Draft, err error) []store.Record { return []store.Record{slerStamp(d, err, 0)} }
	slerCheck(s.Seed(slerBG, store.Header{ID: "s", CreatedAt: created}, recs))
	slerCheck(s.Seed(slerBG, store.Header{ID: "s.child", CreatedAt: created, Origin: "subagent", Creator: "s"},
		first(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser, vocab.TextBlock("child task"))}))))
	slerCheck(s.Seed(slerBG, store.Header{ID: "s.hidden", CreatedAt: created},
		first(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser, vocab.TextBlock("secret"))}))))
	return slerMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m(vocab.RoleAssistant,
		vocab.TextBlock(slerDraftText))}))
}

func slerExcept(hidden ...string) transcript.Visible {
	return func(_ context.Context, id string) (bool, error) {
		for _, h := range hidden {
			if h == id {
				return false, nil
			}
		}
		return true, nil
	}
}

func (s *slerState) recordedSession() error {
	return slerTry(func() {
		s.mem = memstore.New()
		s.draft = slerSeedTranscript(s.mem)
		dir := s.tempHome().Root()
		s.sq = slerMust(sqlite.Open(slerBG, filepath.Join(dir, "sessions.db")))
		s.cleanup(func() { _ = s.sq.Close(slerBG) })
		slerSeedTranscript(s.sq)
		draft := slerMust(s.draft.Stamp(9, slerBase+9000))
		if !strings.Contains(draft.Payload, slerDraftText) {
			slerFailf("the fixture's draft does not hold the draft text")
		}
	})
}

func (s *slerState) writeArchiveAndTranscript() error {
	return slerTry(func() {
		export := func(id string) func(context.Context, io.Writer) error {
			return func(ctx context.Context, w io.Writer) error { return s.sq.Export(ctx, w, id, sqlite.ExportOptions{}) }
		}
		object := func(text string) func(context.Context) (io.ReadCloser, error) {
			return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }
		}
		gone := func(context.Context) (io.ReadCloser, error) { return nil, errSlerGone }
		a := transcript.Archive{
			Sessions: []transcript.ArchiveSession{
				{ID: "s", Export: export("s")},
				{ID: "s.child", Parent: "s", Export: export("s.child")},
				{ID: "s.hidden", Parent: "s", Export: export("s.hidden")},
			},
			Attachments: []transcript.Attachment{
				{Session: "s", Name: "notes.md", Open: object("# Notes\n")},
				{Session: "s", Name: "img/missing.png", Open: gone},
				{Session: "s.child", Name: "out.txt", Open: object("child output\n")},
				{Session: "s.hidden", Name: "secret.txt", Open: object("secret\n")},
			},
		}
		var buf bytes.Buffer
		m := slerMust(transcript.WriteArchive(slerBG, &buf, a, transcript.ArchiveOptions{Visible: slerExcept("s.hidden")}))
		if len(m.Omitted) != 1 || m.Omitted[0].Name != "img/missing.png" {
			slerFailf("omitted = %+v, want the missing image only", m.Omitted)
		}
		s.archive = buf.Bytes()

		scratch := func(ctx context.Context) (transcript.Scratch, error) { return sqlite.OpenScratch(ctx, "") }
		write := func(scope transcript.Scope) string {
			var rs []store.Reader
			for _, id := range []string{"s", "s.child", "s.hidden"} {
				r := slerMust(s.mem.OpenRead(slerBG, id))
				defer r.Close(slerBG)
				rs = append(rs, r)
			}
			var out bytes.Buffer
			slerCheck(transcript.WriteTranscript(slerBG, &out, rs, transcript.TranscriptOptions{
				Scope: scope, Visible: slerExcept("s.hidden"), Cut: transcript.StatCut(s.mem), Scratch: scratch}))
			return out.String()
		}
		s.transText = "<!-- scope log -->\n" + write(transcript.Log) + "<!-- scope surface -->\n" + write(transcript.Surface)
	})
}

func slerAssertGolden(name string, got []byte) {
	file := filepath.Join(slerGoldenDir, filepath.FromSlash(name)+".golden")
	want := slerMust(os.ReadFile(file))
	if !bytes.Equal(want, got) {
		slerFailf("%s differs from the committed golden (%d bytes, got %d)", filepath.ToSlash(file), len(want), len(got))
	}
}

func (s *slerState) archiveEqualsGolden(name string) error {
	return slerTry(func() { slerAssertGolden(name, s.archive) })
}

func (s *slerState) transcriptEqualsGolden(name string) error {
	return slerTry(func() { slerAssertGolden(name, []byte(s.transText)) })
}

func (s *slerState) draftAbsent() error {
	return slerTry(func() {
		for name, out := range map[string]string{"archive": string(s.archive), "transcript": s.transText} {
			if strings.Contains(out, slerDraftText) {
				slerFailf("the %s holds the uncommitted draft", name)
			}
			if strings.Contains(out, "secret") {
				slerFailf("the %s holds a session the caller does not see", name)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Scenario: Retention keeps referenced blobs only.
// ---------------------------------------------------------------------------

func slerAttach(seq store.Seq, at time.Time, ref blob.Ref) store.Record {
	b := vocab.ImageBlock("image/png", ref.String())
	if ref.Kind == blob.KindFile {
		b = vocab.TextBlock("attached " + ref.String())
	}
	msg := slerMust(vocab.RestoreMessage("m", vocab.RoleUser, nil, vocab.TextBlock("see"), b))
	d := slerMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))
	return slerMust(d.Stamp(seq, at.UnixMilli()))
}

func (s *slerState) openStore() {
	s.st = slerMust(sqlite.Open(slerBG, s.db, sqlite.WithClock(func() time.Time { return s.now })))
	st := s.st
	s.cleanup(func() { _ = st.Close(slerBG) })
}

func (s *slerState) blobPath(ref blob.Ref) string {
	p, ok := s.bs.Path(ref)
	if !ok {
		slerFailf("no path for %s", ref)
	}
	return p
}

func slerExists(path string) bool { _, err := os.Lstat(path); return err == nil }

func (s *slerState) retentionHome() error {
	return slerTry(func() {
		s.l = s.tempHome()
		s.db = s.l.DB()
		s.now = time.Now().Add(48 * time.Hour)
		s.bs = slerMust(blob.New(s.l))
		s.openStore()
		put := func(text string) blob.Ref {
			return slerMust(s.bs.Put(slerBG, blob.KindImage, strings.NewReader(text), 1<<20))
		}
		s.a, s.p = put("attachment"), put("fork parent")
		as := slerMust(attachments.New(s.bs, attachments.Config{}))
		s.x = slerMust(as.SaveFile(slerBG, "notes.txt", strings.NewReader("expired"))).Ref
		fresh, old := s.now.Add(-time.Hour), s.now.Add(-30*24*time.Hour)
		slerCheck(s.st.Seed(slerBG, store.Header{ID: "live", CreatedAt: fresh}, []store.Record{slerAttach(0, fresh, s.a)}))
		slerCheck(s.st.Seed(slerBG, store.Header{ID: "parent", CreatedAt: old}, []store.Record{slerAttach(0, old, s.p)}))
		slerCheck(s.st.Seed(slerBG, store.Header{ID: "gone", CreatedAt: old}, []store.Record{slerAttach(0, old, s.x)}))
		w := slerMust(s.st.Create(slerBG, store.Header{ID: "fork"}, store.CreateOptions{ForkOf: &store.ForkOf{ID: "parent", Through: 0}}))
		slerCheck(w.Append(slerBG, store.Batch{First: 1, Records: []store.Record{slerMessage(1, fresh.UnixMilli(), vocab.RoleUser, "go on")}}))
		slerCheck(w.Close(slerBG))
		gone := slerMust(s.st.Retire(slerBG, 7*24*time.Hour))
		if j := strings.Join(gone, ","); j != "gone,parent" && j != "parent,gone" {
			slerFailf("Retire = %v; want the expired gone and parent", gone)
		}
		if ref := slerMust(s.st.Referenced(slerBG, s.x.String())); ref {
			slerFailf("the expired blob is still referenced after retirement")
		}
		for _, r := range []blob.Ref{s.a, s.p} {
			if ok := slerMust(s.st.Referenced(slerBG, r.String())); !ok {
				slerFailf("blob %s is not referenced before retention runs", r)
			}
		}
	})
}

func (s *slerState) retentionRuns() error {
	return slerTry(func() {
		c := slerMust(retention.New(s.l, s.bs, retention.DefaultConfig(), []retention.Source{s.st},
			retention.WithClock(func() time.Time { return s.now })))
		s.report = slerMust(c.Run(slerBG))
	})
}

func (s *slerState) onlyUnreferencedRemoved() error {
	return slerTry(func() {
		if s.report.Objects != 1 {
			slerFailf("Report.Objects = %d; want 1 (%+v)", s.report.Objects, s.report)
		}
		if !slerExists(s.blobPath(s.a)) {
			slerFailf("the blob an attachment references was removed")
		}
		if !slerExists(s.blobPath(s.p)) {
			slerFailf("the blob a fork parent references was removed")
		}
		if slerExists(s.blobPath(s.x)) {
			slerFailf("the unreferenced expired blob is still on disk")
		}
		if slerExists(filepath.Join(s.bs.Dir(), attachments.NamesDir, s.x.Digest[:2], s.x.Digest)) {
			slerFailf("the removed blob's name links are left")
		}
		if ok := slerMust(s.st.Referenced(slerBG, s.x.String())); ok {
			slerFailf("a row still names the collected blob")
		}
	})
}

func (s *slerState) reopensConsistent() error {
	return slerTry(func() {
		slerCheck(s.st.Close(slerBG))
		s.openStore()
		chk := slerMust(s.st.Check(slerBG))
		if !chk.Clean() {
			slerFailf("Check after retention = %+v", chk)
		}
		for _, r := range []blob.Ref{s.a, s.p} {
			if ok := slerMust(s.st.Referenced(slerBG, r.String())); !ok {
				slerFailf("Referenced(%s) after reopen = false", r)
			}
			rc := slerMust(s.bs.Open(slerBG, r))
			_ = rc.Close()
		}
		if ok := slerMust(s.st.Referenced(slerBG, s.x.String())); ok {
			slerFailf("the collected blob is referenced after reopen")
		}
		c := slerMust(retention.New(s.l, s.bs, retention.DefaultConfig(), []retention.Source{s.st},
			retention.WithClock(func() time.Time { return s.now })))
		if again := slerMust(c.Run(slerBG)); again.Objects != 0 {
			slerFailf("a second run removed %d objects; want 0", again.Objects)
		}
	})
}

// ---------------------------------------------------------------------------
// Scenario: Listing is bounded and scoped.
// ---------------------------------------------------------------------------

// list answers with every session, whoever asks: the tool alone must keep a
// caller to its principal.
func (s *slerState) list(_ context.Context, _ query.Caller, o query.ListOptions) (query.Page, error) {
	from := 0
	if o.Cursor != "" {
		from, _ = strconv.Atoi(o.Cursor)
	}
	s.asked = append(s.asked, o.Limit)
	to := min(from+o.Limit, len(s.entries))
	p := query.Page{Entries: s.entries[from:to]}
	if to < len(s.entries) {
		p.Next = strconv.Itoa(to)
	}
	return p, nil
}

func slerPrincipals(_ context.Context, run htools.Run) (query.Caller, error) {
	switch run.Agent.Session {
	case "A":
		return query.Caller{Projects: []string{"wsA"}}, nil
	case "B":
		return query.Caller{Projects: []string{"wsB"}}, nil
	}
	return query.Caller{}, nil
}

func (s *slerState) queryFake(n int) error {
	for i := range n {
		ws := []string{"wsA", "wsB"}[i%2]
		s.entries = append(s.entries, query.Entry{ID: session.ID(fmt.Sprintf("%s-%03d", ws, i)), Workspace: ws,
			Summary: views.ListSummary{Preview: "p"}})
	}
	return nil
}

func (s *slerState) listSessionRuns(principal string, limit int) error {
	out, err := tools.RunSessions(slerBG, s.list, slerPrincipals, func() time.Time { return time.Unix(1_700_000_000, 0) },
		tools.SessionIn{Limit: limit}, htools.Run{Agent: agent.Ref{Session: session.ID(principal)}})
	s.out = out
	return err
}

func (s *slerState) returnsPageAndCursor(n int) error {
	if len(s.out.Items) != n || s.out.NextCursor == "" {
		return fmt.Errorf("list_session returned %d items, cursor %q; want %d and a cursor", len(s.out.Items), s.out.NextCursor, n)
	}
	for _, q := range s.asked {
		if q > n {
			return fmt.Errorf("asked the query for %d, more than the page of %d", q, n)
		}
	}
	return nil
}

func (s *slerState) noneOfB() error {
	seen := map[string]bool{}
	for _, it := range s.out.Items {
		if it.WorkspaceID != "wsA" || strings.HasPrefix(it.ID, "wsB") {
			return fmt.Errorf("list_session for A returned %s of %s", it.ID, it.WorkspaceID)
		}
		if seen[it.ID] {
			return fmt.Errorf("list_session returned %s twice", it.ID)
		}
		seen[it.ID] = true
	}
	return nil
}

func InitializeScenario_core_session_and_context_parity_search_listing_export_and_retention(ctx *godog.ScenarioContext) {
	s := &slerState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = slerState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^a temp home where process A appends events containing "([^"]*)" and "([^"]*)"$`, s.processAAppends)
	ctx.Step(`^process B opens the same home and searches "([^"]*)" and "([^"]*)" in ranked and literal mode$`, s.processBSearches)
	ctx.Step(`^process B finds "([^"]*)" at event (\d+) of session "([^"]*)" in ranked and literal mode$`, s.processBFinds)
	ctx.Step(`^process B saw event_fts declared as "([^"]*)" with no extension loaded$`, s.processBSawStockFTS5)

	ctx.Step(`^a recorded session with a tool call, a quoted message and an uncommitted draft$`, s.recordedSession)
	ctx.Step(`^WriteArchive and WriteTranscript run over it$`, s.writeArchiveAndTranscript)
	ctx.Step(`^the archive bytes equal the committed golden "([^"]*)"$`, s.archiveEqualsGolden)
	ctx.Step(`^the transcript bytes equal the committed golden "([^"]*)"$`, s.transcriptEqualsGolden)
	ctx.Step(`^neither output holds the uncommitted draft$`, s.draftAbsent)

	ctx.Step(`^a temp home with one blob referenced by an attachment, one by a fork parent and one unreferenced past expiry$`, s.retentionHome)
	ctx.Step(`^retention runs$`, s.retentionRuns)
	ctx.Step(`^only the unreferenced blob file and row are removed$`, s.onlyUnreferencedRemoved)
	ctx.Step(`^the store reopens consistent and still references the other two blobs$`, s.reopensConsistent)

	ctx.Step(`^an in-memory query fake holding (\d+) sessions for principals A and B$`, s.queryFake)
	ctx.Step(`^list_session runs for principal (\w+) with page size (\d+)$`, s.listSessionRuns)
	ctx.Step(`^it returns (\d+) of A's sessions and a cursor$`, s.returnsPageAndCursor)
	ctx.Step(`^none of the returned sessions belong to B$`, s.noneOfB)
}

func TestE2E_core_session_and_context_parity_search_listing_export_and_retention(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_search_listing_export_and_retention,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_search_listing_export_and_retention.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
