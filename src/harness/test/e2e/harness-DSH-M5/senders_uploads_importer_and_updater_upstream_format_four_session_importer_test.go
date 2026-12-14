//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// The e2e suite of Stage 3.4 (DH-D-STORE-10, C178): the built dsh runs
// "import upstream" on a temp home (DSH_HOME) and the steps read that home's
// store and blob objects back in process. The importer package itself is never
// imported here: the scenarios drive it only through the built dsh.

var (
	ufiOuterT *testing.T
	ufiBG     = context.Background()
)

const (
	// ufiAttachment is the digest of the one attachment of the fixture's sess-a.
	ufiAttachment = "9f53a393e528fdbe12274d43223ec83480f91f39c49c9c69344ef1b26ad1196b"
	// ufiKillWithin bounds the wait for the first session's attachment.
	ufiKillWithin = 60 * time.Second
)

// ufiModuleRoot is src/harness, three levels above this package's directory.
func ufiModuleRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }

// ufiImporterDir is the importer package, whose testdata holds the committed
// synthetic format-4 fixture and its event dump golden (M5-TC-11).
func ufiImporterDir() (string, error) {
	root, err := ufiModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "internal", "session", "upstreamimport"), nil
}

func ufiFixture() (string, error) {
	dir, err := ufiImporterDir()
	if err != nil {
		return "", err
	}
	fx := filepath.Join(dir, "testdata", "format4")
	if _, err := os.Stat(filepath.Join(fx, "--work-demo--")); err != nil {
		return "", fmt.Errorf("the committed format-4 fixture %s is missing (Stage 3.4's importer has not landed): %w", fx, err)
	}
	return fx, nil
}

type ufiState struct {
	w *m5World

	dir    string   // the upstream directory dsh imports
	before []string // the session list before the import
	dbHash [32]byte

	// The archtest scenario.
	mod, repo string
	testOut   string
	testCode  int
	diffOut   string
}

// ---- the home's store, read in process ----

func (s *ufiState) open() (*sqlite.Store, error) {
	return sqlite.OpenHome(ufiBG, s.w.home(), sqlite.WithKind("e2e-ufi"))
}

// sessions is "id:events" for every session of the home, in id order.
func (s *ufiState) sessions() ([]string, error) {
	st, err := s.open()
	if err != nil {
		return nil, err
	}
	defer st.Close(ufiBG)
	p, err := st.List(ufiBG, store.Query{Limit: store.MaxPage})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, sum := range p.Summaries {
		out = append(out, fmt.Sprintf("%s:%d", sum.Header.ID, sum.Durable))
	}
	slices.Sort(out)
	return out, nil
}

// dump is the export of each of ids, or of every session in id order when ids
// is empty: the form of expected.golden.
func (s *ufiState) dump(ids ...string) ([]byte, error) {
	st, err := s.open()
	if err != nil {
		return nil, err
	}
	defer st.Close(ufiBG)
	if len(ids) == 0 {
		p, err := st.List(ufiBG, store.Query{Limit: store.MaxPage})
		if err != nil {
			return nil, err
		}
		for _, sum := range p.Summaries {
			ids = append(ids, sum.Header.ID)
		}
		slices.Sort(ids)
	}
	var out bytes.Buffer
	for _, id := range ids {
		if err := st.Export(ufiBG, &out, id, sqlite.ExportOptions{}); err != nil {
			return nil, fmt.Errorf("export %s: %w", id, err)
		}
	}
	return out.Bytes(), nil
}

// goldenDump reads the committed golden and splits it into one export per
// session id.
func ufiGoldenDump() ([]byte, map[string][]byte, error) {
	dir, err := ufiImporterDir()
	if err != nil {
		return nil, nil, err
	}
	whole, err := os.ReadFile(filepath.Join(dir, golden.Path("format4/expected")))
	if err != nil {
		return nil, nil, fmt.Errorf("the committed golden (Stage 3.4's importer has not landed?): %w", err)
	}
	parts := map[string][]byte{}
	var id string
	for _, line := range bytes.SplitAfter(whole, []byte("\n")) {
		if bytes.HasPrefix(line, []byte(`{"dsh_export":`)) {
			var h struct {
				Session struct {
					ID string `json:"id"`
				} `json:"session"`
			}
			if err := json.Unmarshal(line, &h); err != nil || h.Session.ID == "" {
				return nil, nil, fmt.Errorf("golden export header %q names no session: %v", line, err)
			}
			id = h.Session.ID
		}
		if id == "" && len(line) > 0 {
			return nil, nil, fmt.Errorf("the golden does not start with an export header: %q", line)
		}
		parts[id] = append(parts[id], line...)
	}
	return whole, parts, nil
}

func (s *ufiState) objectPath(kind blob.Kind, digest string) string {
	return filepath.Join(s.w.home().Blobs(), blob.VersionDir, string(kind), digest[:2], digest)
}

// ---- upstream directories ----

func ufiWrite(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

// copyFixture copies the committed fixture to a fresh directory, so nothing the
// import does can touch the committed files.
func (s *ufiState) copyFixture() error {
	fx, err := ufiFixture()
	if err != nil {
		return err
	}
	s.dir = filepath.Join(ufiOuterT.TempDir(), "upstream")
	return os.CopyFS(s.dir, os.DirFS(fx))
}

// olderFile is the session directory "old" holding a session.v<n>.jsonl of
// format n, whose header names version n.
func (s *ufiState) olderFile(n int) error {
	text := fmt.Sprintf(`{"type":"session","version":%d,"id":"old-v%d","createdAt":"2025-01-01T00:00:00Z","isSeeded":false,"delegationDepth":0}`, n, n) + "\n" +
		`{"type":"turn/start","seq":0,"time":1735689600000,"data":{"turn":1}}` + "\n"
	return ufiWrite(filepath.Join(s.dir, "--work-old--", "old", fmt.Sprintf("session.v%d.jsonl", n)), text)
}

func (s *ufiState) formatNFile(n int) error {
	s.dir = filepath.Join(ufiOuterT.TempDir(), "upstream")
	return s.olderFile(n)
}

// fixtureSessionAnd copies the fixture keeping only session keep (and the
// attachments), the other fixture session removed.
func (s *ufiState) keepOnly(keep string) error {
	if err := s.copyFixture(); err != nil {
		return err
	}
	sessions := filepath.Join(s.dir, "--work-demo--")
	ents, err := os.ReadDir(sessions)
	if err != nil {
		return err
	}
	found := false
	for _, e := range ents {
		if e.Name() == keep {
			found = true
			continue
		}
		if err := os.RemoveAll(filepath.Join(sessions, e.Name())); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("the fixture has no session directory %q", keep)
	}
	return nil
}

func (s *ufiState) fixtureSessionAndOlder(keep string, n int) error {
	if err := s.keepOnly(keep); err != nil {
		return err
	}
	return s.olderFile(n)
}

// fixtureSessionAndLong adds after sess-a (in path order) a well-formed
// format-4 session of the given number of turns, so the import of the second
// session takes long enough to be killed in.
func (s *ufiState) fixtureSessionAndLong(keep string, turns int) error {
	if err := s.keepOnly(keep); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(`{"type":"session","version":4,"id":"sess-z","createdAt":"2026-01-01T00:10:00Z","isSeeded":false,"delegationDepth":0,"cwd":"/work/demo"}` + "\n")
	seq, at := 0, int64(1767226200000)
	ev := func(typ, data, op string) {
		fmt.Fprintf(&b, `{"type":%q,"seq":%d,"time":%d,"data":%s%s}`+"\n", typ, seq, at, data, op)
		seq++
		at += 1000
	}
	const appendOp = `,"surfaceOp":{"kind":"append"}`
	for t := 1; t <= turns; t++ {
		ev("turn/start", fmt.Sprintf(`{"turn":%d}`, t), "")
		ev("user/message", fmt.Sprintf(`{"content":[{"type":"text","text":"Question %d."}]}`, t), appendOp)
		ev("step/start", fmt.Sprintf(`{"turn":%d,"step":1}`, t), "")
		ev("assistant/message", fmt.Sprintf(`{"provider":"deepseek","model":"deepseek-chat","content":[{"type":"text","text":"Answer %d."}]}`, t), appendOp)
		ev("step/end", fmt.Sprintf(`{"turn":%d,"step":1}`, t), "")
		ev("turn/end", fmt.Sprintf(`{"turn":%d,"reason":"completed"}`, t), "")
	}
	return ufiWrite(filepath.Join(s.dir, "--work-demo--", "sess-z", "session.v4.jsonl"), b.String())
}

// ---- running dsh ----

func (s *ufiState) importRuns() error { return s.importRunsWith("") }

func (s *ufiState) importRunsWith(flags string) error {
	if s.dir == "" {
		return errors.New("no upstream directory: a Given step makes one")
	}
	return s.w.start(append([]string{"import", "upstream", s.dir}, strings.Fields(flags)...)...)
}

func (s *ufiState) output() string {
	return "stdout:\n" + s.w.host.Stdout.String() + "\nstderr:\n" + s.w.host.Stderr.String()
}

func (s *ufiState) exitsNonZeroNaming(reason string) error {
	code, err := s.w.exited()
	if err != nil {
		return err
	}
	if code == 0 {
		return fmt.Errorf("dsh exited 0, want a refusal naming %s; %s", reason, s.output())
	}
	if !strings.Contains(s.w.host.Stdout.String()+s.w.host.Stderr.String(), reason) {
		return fmt.Errorf("dsh exited %d without naming %s; %s", code, reason, s.output())
	}
	return nil
}

// killOnceStored waits for the first session's attachment object, then kills
// the dsh tree through the launcher: the blobs of sess-a are written and the
// import of sess-z, thousands of events long, has not been committed.
func (s *ufiState) killOnceStored() error {
	if s.w.host == nil {
		return errors.New("dsh is not started")
	}
	obj := s.objectPath(blob.KindImage, ufiAttachment)
	deadline := time.NewTimer(ufiKillWithin)
	defer deadline.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(obj); err == nil {
			break
		}
		select {
		case <-s.w.host.Process.Exited():
			return fmt.Errorf("dsh exited %d before the first session's attachment %s was stored; %s",
				s.w.host.Process.ExitCode(), obj, s.output())
		case <-deadline.C:
			return fmt.Errorf("the first session's attachment %s was not stored within %s; %s", obj, ufiKillWithin, s.output())
		case <-poll.C:
		}
	}
	select {
	case <-s.w.host.Process.Exited():
		return fmt.Errorf("dsh exited %d by itself before the kill: the second session did not keep the import busy; %s",
			s.w.host.Process.ExitCode(), s.output())
	default:
	}
	return s.w.kill()
}

// ---- assertions on the home ----

func (s *ufiState) dumpEqualsGolden(rel string) error {
	if rel != "testdata/format4/expected.golden" {
		return fmt.Errorf("unknown golden %q", rel)
	}
	want, _, err := ufiGoldenDump()
	if err != nil {
		return err
	}
	got, err := s.dump()
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("the event dump of the imported home differs from %s (-want +got):\n%s", rel, golden.Diff(string(want), string(got)))
	}
	return nil
}

func (s *ufiState) holdsAttachment() error {
	b, err := os.ReadFile(s.objectPath(blob.KindImage, ufiAttachment))
	if err != nil {
		return fmt.Errorf("the fixture's attachment is not in the home's blob store: %w", err)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != ufiAttachment {
		return fmt.Errorf("the stored attachment hashes to %x, not its name %s", sum, ufiAttachment)
	}
	return nil
}

func (s *ufiState) seedSession(id string, n int) error {
	st, err := s.open()
	if err != nil {
		return err
	}
	w, err := st.Create(ufiBG, store.Header{ID: id, CreatedAt: time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC)}, store.CreateOptions{})
	if err != nil {
		_ = st.Close(ufiBG)
		return err
	}
	for seq := store.Seq(0); seq < store.Seq(n); seq++ {
		d, err := event.ToolCall.Draft(event.ToolCallPayload{CallID: fmt.Sprintf("c%d", seq), Name: "grep", Arguments: `{}`})
		if err == nil {
			var rec store.Record
			if rec, err = d.Stamp(seq, int64(1751371200000)+int64(seq)); err == nil {
				err = w.Append(ufiBG, store.Batch{First: seq, Records: []store.Record{rec}})
			}
		}
		if err != nil {
			_ = st.Close(ufiBG)
			return err
		}
	}
	if err := st.Close(ufiBG); err != nil {
		return err
	}
	if s.before, err = s.sessions(); err != nil {
		return err
	}
	if want := fmt.Sprintf("%s:%d", id, n); !slices.Equal(s.before, []string{want}) {
		return fmt.Errorf("the seeded home lists %q, want [%s]", s.before, want)
	}
	return nil
}

func (s *ufiState) listUnchanged() error {
	got, err := s.sessions()
	if err != nil {
		return err
	}
	if !slices.Equal(got, s.before) {
		return fmt.Errorf("the home's sessions are %q after the refused import, were %q", got, s.before)
	}
	return nil
}

func (s *ufiState) listEmpty() error {
	got, err := s.sessions()
	if err != nil {
		return err
	}
	if len(got) != 0 {
		return fmt.Errorf("the home holds sessions %q, want none", got)
	}
	return nil
}

func (s *ufiState) zeroOrComplete(first string) error {
	got, err := s.sessions()
	if err != nil {
		return fmt.Errorf("reopen the home after the kill: %w", err)
	}
	ufiOuterT.Logf("after the kill the home holds %q", got)
	switch {
	case len(got) == 0:
		return nil
	case len(got) == 1 && strings.HasPrefix(got[0], first+":"):
	default:
		return fmt.Errorf("after the kill the home holds %q, want no session or exactly %s", got, first)
	}
	_, parts, err := ufiGoldenDump()
	if err != nil {
		return err
	}
	want, ok := parts[first]
	if !ok {
		return fmt.Errorf("the golden holds no export of %s", first)
	}
	have, err := s.dump(first)
	if err != nil {
		return err
	}
	if !bytes.Equal(have, want) {
		return fmt.Errorf("%s survived the kill incomplete (-golden +stored):\n%s", first, golden.Diff(string(want), string(have)))
	}
	return nil
}

func ufiCount(db *sql.DB, q string) (int64, error) {
	var n int64
	err := db.QueryRow(q).Scan(&n)
	return n, err
}

// noOrphans opens the database read-only and checks that no event or blob
// reference belongs to a session row that is not there, SQLite's foreign key
// check passes, and every object a stored event cites exists (INV-M5-4).
func (s *ufiState) noOrphans() error {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(s.w.home().DB())+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	for _, q := range []string{
		`SELECT count(*) FROM events WHERE session NOT IN (SELECT uid FROM sessions)`,
		`SELECT count(*) FROM blob_refs WHERE session NOT IN (SELECT uid FROM sessions)`,
		`SELECT count(*) FROM pragma_foreign_key_check`,
	} {
		n, err := ufiCount(db, q)
		if err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
		if n != 0 {
			return fmt.Errorf("%d orphan rows after the kill: %s", n, q)
		}
	}
	rows, err := db.Query(`SELECT DISTINCT ref FROM blob_refs`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return err
		}
		kind, digest, ok := strings.Cut(ref, ":")
		if !ok || kind == "spill" {
			continue
		}
		r := blob.Ref{Kind: blob.Kind(kind), Digest: digest}
		if !r.Valid() {
			return fmt.Errorf("a stored event cites the malformed reference %q", ref)
		}
		if _, err := os.Stat(s.objectPath(r.Kind, digest)); err != nil {
			return fmt.Errorf("a stored event cites %s, which is not in the blob store: %w", ref, err)
		}
	}
	return rows.Err()
}

func (s *ufiState) recordDBHash() error {
	st, err := s.open()
	if err != nil {
		return err
	}
	if err := st.Close(ufiBG); err != nil {
		return err
	}
	b, err := os.ReadFile(s.w.home().DB())
	if err != nil {
		return err
	}
	s.dbHash = sha256.Sum256(b)
	// Close checkpointed with TRUNCATE, so the baseline log holds no frames.
	return ufiNoWALFrames(s.w.home().DB(), "before the dry run")
}

// ufiWALHeader is the size of a SQLite write-ahead log header; every frame
// (one committed page) follows it.
const ufiWALHeader = 32

// ufiNoWALFrames fails when db's write-ahead log holds any frame. The store runs
// in WAL mode, so a write reaches the main file only at a checkpoint: a write
// left in dsh.db-wal would leave the main file's hash unchanged.
func ufiNoWALFrames(db, when string) error {
	wal := db + "-wal"
	fi, err := os.Stat(wal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Size() > ufiWALHeader {
		return fmt.Errorf("%s the write-ahead log %s holds frames (%d bytes): a write not yet checkpointed into %s", when, wal, fi.Size(), db)
	}
	return nil
}

func (s *ufiState) dbHashUnchanged() error {
	if s.w.host != nil {
		if _, err := s.w.exited(); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(s.w.home().DB())
	if err != nil {
		return err
	}
	if sha256.Sum256(b) != s.dbHash {
		return fmt.Errorf("the dry run changed the home's database file %s", s.w.home().DB())
	}
	return ufiNoWALFrames(s.w.home().DB(), "after the dry run")
}

// dryRunLists reads the plan dsh printed with --json: its sessions and its
// refusals, each exactly one. The plan is the first JSON value on stdout. Since
// a refusal makes dsh exit non-zero (the scenario asserts that separately),
// output.Result.Fail may then end stdout with one {"error":{...}} document;
// that is the only value allowed after the plan.
func (s *ufiState) dryRunLists(id, reason string, n int) error {
	if _, err := s.w.exited(); err != nil {
		return err
	}
	var plan struct {
		Sessions *[]struct {
			ID string `json:"id"`
		} `json:"sessions"`
		Refusals *[]struct {
			File   string `json:"file"`
			Reason string `json:"reason"`
		} `json:"refusals"`
	}
	dec := json.NewDecoder(strings.NewReader(s.w.host.Stdout.String()))
	if err := dec.Decode(&plan); err != nil {
		return fmt.Errorf("the dry run printed no JSON plan: %v; %s", err, s.output())
	}
	var tail struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	switch err := dec.Decode(&tail); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return fmt.Errorf("the dry run printed something other than JSON after its plan: %v; %s", err, s.output())
	case tail.Error == nil:
		return fmt.Errorf("the dry run printed a second JSON value that is not an error document; %s", s.output())
	default:
		if err := dec.Decode(&tail); !errors.Is(err, io.EOF) {
			return fmt.Errorf("the dry run printed more after its error document (%v); %s", err, s.output())
		}
	}
	if plan.Sessions == nil || plan.Refusals == nil {
		return fmt.Errorf("the dry run's plan has no \"sessions\" or no \"refusals\" list; %s", s.output())
	}
	if len(*plan.Sessions) != 1 || (*plan.Sessions)[0].ID != id {
		return fmt.Errorf("the dry run lists imports %+v, want only %s; %s", *plan.Sessions, id, s.output())
	}
	want := fmt.Sprintf("session.v%d.jsonl", n)
	if len(*plan.Refusals) != 1 || (*plan.Refusals)[0].Reason != reason || filepath.Base((*plan.Refusals)[0].File) != want {
		return fmt.Errorf("the dry run lists refusals %+v, want only %s of %s; %s", *plan.Refusals, reason, want, s.output())
	}
	return nil
}

// ---- the archtest scenario ----

// ufiEnv is the environment the harness gate runs the go command in: the
// workspace off and no inherited GOFLAGS.
func ufiEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

// ufiRun runs name with args in dir; err is set only when it could not run.
func ufiRun(dir, name string, args ...string) (string, int, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = ufiEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return out.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return "", -1, err
	}
	return out.String(), 0, nil
}

// ufiGo is the running test's toolchain, or the go on PATH; neither is a skip.
func ufiGo() (string, error) {
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if p := filepath.Join(runtime.GOROOT(), "bin", name); runtime.GOROOT() != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p, nil
	}
	return "", errors.New("fail (preflight: go-toolchain): no go tool in GOROOT or on PATH")
}

func (s *ufiState) headWithBase(base string) error {
	var err error
	if s.mod, err = ufiModuleRoot(); err != nil {
		return err
	}
	s.repo = filepath.Dir(filepath.Dir(s.mod))
	out, code, err := ufiRun(s.repo, "git", "rev-parse", "--verify", "--quiet", base+"^{commit}")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %w", err)
	}
	if code != 0 {
		return fmt.Errorf("fail (preflight: full-history checkout): %s does not resolve (fetch with fetch-depth: 0): %s", base, out)
	}
	return nil
}

func (s *ufiState) goTestRuns(cmdline string) error {
	tool, err := ufiGo()
	if err != nil {
		return err
	}
	args := strings.Fields(cmdline)
	if len(args) == 0 || args[0] != "go" {
		return fmt.Errorf("not a go command: %q", cmdline)
	}
	s.testOut, s.testCode, err = ufiRun(s.mod, tool, args[1:]...)
	return err
}

func (s *ufiState) gitRuns(cmdline string) error {
	args := strings.Fields(cmdline)
	if len(args) == 0 || args[0] != "git" {
		return fmt.Errorf("not a git command: %q", cmdline)
	}
	out, code, err := ufiRun(s.repo, "git", args[1:]...)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited %d:\n%s", cmdline, code, out)
	}
	s.diffOut = out
	return nil
}

func (s *ufiState) archtestPasses() error {
	if s.testCode != 0 || !strings.Contains(s.testOut, "ok ") {
		return fmt.Errorf("TestImportDirection exited %d:\n%s", s.testCode, s.testOut)
	}
	if strings.Contains(s.testOut, "no tests to run") {
		return fmt.Errorf("TestImportDirection did not run:\n%s", s.testOut)
	}
	// The test's go list subprocess walks sources the test cache does not
	// track, so a cached pass can hide a new violation.
	if strings.Contains(s.testOut, "(cached)") {
		return fmt.Errorf("TestImportDirection result came from the test cache; run with -count=1:\n%s", s.testOut)
	}
	return nil
}

func (s *ufiState) pkgImports(rel, imp string) error {
	tool, err := ufiGo()
	if err != nil {
		return err
	}
	out, code, err := ufiRun(s.mod, tool, "list", "-f", `{{join .Imports "\n"}}`, "./"+rel)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("go list ./%s exited %d:\n%s", rel, code, out)
	}
	if !slices.Contains(strings.Fields(out), imp) {
		return fmt.Errorf("%s imports:\n%s\nnot %s", rel, out, imp)
	}
	return nil
}

// ufiRule4 is every default-graph entry of archtest.Rules whose name starts
// with prefix, looked up by name so a missing rule fails the step.
func ufiRule4(prefix string) []archtest.Rule {
	var out []archtest.Rule
	for _, r := range archtest.Rules {
		if r.Module == archtest.HarnessModule && strings.HasPrefix(r.Name, prefix) && !strings.Contains(r.Name, "(-tags") {
			out = append(out, r)
		}
	}
	return out
}

func (s *ufiState) rulesHold(file, prefix, naming string) error {
	text, err := os.ReadFile(filepath.Join(s.mod, filepath.FromSlash(file)))
	if err != nil {
		return err
	}
	if !strings.Contains(string(text), `"`+prefix) {
		return fmt.Errorf("%s holds no %q entry", file, prefix)
	}
	rules := ufiRule4(prefix)
	if len(rules) != 1 || !strings.Contains(rules[0].Name, naming) {
		var names []string
		for _, r := range rules {
			names = append(names, r.Name)
		}
		return fmt.Errorf("archtest.Rules has %d default-graph %q entries %q, want one naming %q", len(rules), prefix, names, naming)
	}
	return nil
}

// ruleOverRealGraph runs the M5 rule 4 entry over `go list -deps -json ./...`
// of the harness module: nothing on the real graph, where upstreamimport
// imports zstd; exactly one violation once a third harness package does.
func (s *ufiState) ruleOverRealGraph(thief string) error {
	tool, err := ufiGo()
	if err != nil {
		return err
	}
	cmd := exec.Command(tool, "list", "-deps", "-json", "./...")
	cmd.Dir, cmd.Env = s.mod, ufiEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list -deps -json ./...: %v\n%s", err, stderr.String())
	}
	graph, err := archtest.Parse(bytes.NewReader(out))
	if err != nil {
		return err
	}
	const zstd = "github.com/klauspost/compress/zstd"
	importer := archtest.HarnessModule + "/internal/session/upstreamimport"
	if i := slices.IndexFunc(graph, func(p archtest.Package) bool { return p.ImportPath == importer }); i < 0 || !slices.Contains(graph[i].Imports, zstd) {
		return fmt.Errorf("the real graph has no %s importing %s", importer, zstd)
	}
	rules := ufiRule4("M5 rule 4: single importer")
	if len(rules) != 1 {
		return fmt.Errorf("archtest.Rules has %d default-graph M5 rule 4 entries, want 1", len(rules))
	}
	if v := rules[0].Check(graph); len(v) != 0 {
		return fmt.Errorf("M5 rule 4 over the real graph:\n%s", strings.Join(v, "\n"))
	}
	bad := archtest.HarnessModule + "/" + thief
	graph = append(graph, archtest.Package{ImportPath: bad, Name: filepath.Base(thief), Imports: []string{"fmt", zstd},
		Module: &struct{ Path string }{archtest.HarnessModule}})
	v := rules[0].Check(graph)
	if len(v) != 1 || !strings.Contains(v[0], bad) {
		return fmt.Errorf("M5 rule 4 with %s importing zstd reported:\n%s\nwant exactly one violation naming it", bad, strings.Join(v, "\n"))
	}
	return nil
}

func (s *ufiState) diffEmpty() error {
	if strings.TrimSpace(s.diffOut) != "" {
		return fmt.Errorf("this branch changes archtest files:\n%s", s.diffOut)
	}
	return nil
}

// ---- the step trace Forge reads ----

const ufiFeature = "senders_uploads_importer_and_updater_upstream_format_four_session_importer.feature"

// ufiKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var ufiKW map[string][]string

func ufiKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(ufiFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur, doc := "", false
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, `"""`) || strings.HasPrefix(t, "```") {
			doc = !doc
			continue
		}
		if doc {
			continue
		}
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type ufiTraced struct {
	id, text string
	done     bool
}

// ufiTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type ufiTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []ufiTraced
	start   time.Time
	failed  bool
}

func (tr *ufiTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = ufiTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(ufiKW[tr.name]) {
			kw = ufiKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, ufiTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := ufiKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_senders_uploads_importer_and_updater_upstream_format_four_session_importer(ctx *godog.ScenarioContext) {
	// godog calls the initializer once per scenario: each scenario gets its own
	// world (temp home, dsh run) on the suite's *testing.T.
	s := &ufiState{w: newM5World(ufiOuterT)}
	(&ufiTrace{}).register(ctx)
	m5SharedSteps(ctx, s.w)

	ctx.Step(`^a copy of the committed format-4 fixture$`, s.copyFixture)
	ctx.Step(`^an upstream directory holding one format-(\d+) session file$`, s.formatNFile)
	ctx.Step(`^an upstream directory holding the fixture's "([^"]*)" and a second session of (\d+) turns$`, s.fixtureSessionAndLong)
	ctx.Step(`^an upstream directory holding the fixture's "([^"]*)" and one format-(\d+) session file$`, s.fixtureSessionAndOlder)
	ctx.Step(`^the home's store holds the session "([^"]*)" with (\d+) events$`, s.seedSession)
	ctx.Step(`^the home's database exists and its file hash is recorded$`, s.recordDBHash)

	ctx.Step(`^dsh import upstream runs on that directory$`, s.importRuns)
	ctx.Step(`^dsh import upstream runs on that directory with "([^"]*)"$`, s.importRunsWith)
	ctx.Step(`^the launcher kills dsh once the first session's attachment is in the blob store$`, s.killOnceStored)

	ctx.Step(`^the event dump of the home's sessions equals the committed "([^"]*)"$`, s.dumpEqualsGolden)
	ctx.Step(`^the home's blob store holds the fixture's attachment$`, s.holdsAttachment)
	ctx.Step(`^dsh exits non-zero naming "([^"]*)"$`, s.exitsNonZeroNaming)
	ctx.Step(`^the home's session list is unchanged$`, s.listUnchanged)
	ctx.Step(`^the home's session list is empty$`, s.listEmpty)
	ctx.Step(`^the reopened store holds either no session or exactly the complete "([^"]*)"$`, s.zeroOrComplete)
	ctx.Step(`^the reopened store holds no orphan event and no reference to a missing object$`, s.noOrphans)
	ctx.Step(`^the dry run lists the import of "([^"]*)" and the refusal "([^"]*)" of the format-(\d+) file, and nothing else$`, s.dryRunLists)
	ctx.Step(`^the home's database file hash is unchanged$`, s.dbHashUnchanged)

	ctx.Step(`^the harness module at HEAD with "([^"]*)" fetched$`, s.headWithBase)
	ctx.Step(`^"(go [^"]*)" runs in the harness module with the workspace off$`, s.goTestRuns)
	ctx.Step(`^"(git [^"]*)" runs$`, s.gitRuns)
	ctx.Step(`^the archtest run passes$`, s.archtestPasses)
	ctx.Step(`^"([^"]*)" imports "([^"]*)"$`, s.pkgImports)
	ctx.Step(`^"([^"]*)" holds the "([^"]*)" entry naming "([^"]*)"$`, s.rulesHold)
	ctx.Step(`^over the real package graph that rule reports nothing, and one violation for a third zstd importer "([^"]*)"$`, s.ruleOverRealGraph)
	ctx.Step(`^the archtest diff prints nothing$`, s.diffEmpty)
}

func TestE2E_senders_uploads_importer_and_updater_upstream_format_four_session_importer(t *testing.T) {
	ufiOuterT = t
	var err error
	if ufiKW, err = ufiKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_upstream_format_four_session_importer",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_upstream_format_four_session_importer,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ufiFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the upstream format-4 importer scenarios failed")
	}
}
