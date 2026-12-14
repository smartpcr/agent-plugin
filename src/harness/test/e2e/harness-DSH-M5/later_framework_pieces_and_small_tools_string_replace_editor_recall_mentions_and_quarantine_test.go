//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/recall"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	sessionroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments/quarantine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/observe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
)

// The e2e suite of Stage 2.2: str_replace_editor over the file operation
// service and its fence in a temp workspace (service:tempfs, DH-D-FS-8);
// history_read through the real tool pipeline on a temp home's modernc SQLite
// store (service:sqlite-embedded, DH-D-CONTEXT-10); "@" session mentions over
// the session routes and the store's FTS5 index (DH-D-CONTEXT-12); and the
// quarantine of an image whose object was deleted from the home's blob
// directory (DH-D-STORAGE-10). Every service is started in-process by the
// scenario and closed when it ends; nothing is skipped.

const srqFeature = "later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine.feature"

// srqSuite is the suite's *testing.T, set by the TestE2E entrypoint: temp
// homes and workspaces are made on it.
var srqSuite *testing.T

var bgSRQ = context.Background()

type srqState struct {
	closers []func() // run in reverse after the sessions are closed

	root     *cordis.Context
	svc      htools.Service
	home     home.Layout
	st       *sqlite.Store
	sessions session.Service

	mu      sync.Mutex
	handles map[session.ID]session.Handle
	turned  map[session.ID]bool
	steps   map[session.ID]int
	said    map[session.ID][]event.Seq
	n       int

	res htools.Result

	// Editor.
	base, ws  string
	editID    session.ID
	cwdBefore map[string]bool

	// Recall.
	opened map[session.ID]bool

	// Mentions.
	mentions []string

	// Quarantine.
	store    *attachments.Store
	img      attachments.ImageRef
	ref      string
	raw      []byte
	q        *quarantine.Quarantiner
	resolved []quarantine.Resolved
	before   string
}

func newSRQState() *srqState {
	return &srqState{
		handles: map[session.ID]session.Handle{}, turned: map[session.ID]bool{}, steps: map[session.ID]int{},
		said: map[session.ID][]event.Seq{}, cwdBefore: map[string]bool{}, opened: map[session.ID]bool{},
	}
}

// dispose closes the scenario's sessions, then its store, routes and cordis
// root, so no service outlives its scenario.
func (s *srqState) dispose() {
	s.mu.Lock()
	hs := s.handles
	s.handles = map[session.ID]session.Handle{}
	s.mu.Unlock()
	for _, h := range hs {
		_ = h.Close(context.Background())
	}
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

// ---- Services --------------------------------------------------------------

func (s *srqState) newRoot() error {
	if srqSuite == nil {
		return errors.New("the suite's testing.T is not set: run through TestE2E_later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine")
	}
	if s.root != nil {
		return errors.New("the scenario already has its services")
	}
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	s.root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.closers = append(s.closers, s.root.Dispose)
	return nil
}

// openStore starts service:sqlite-embedded: a fresh temp home and its modernc
// SQLite session store.
func (s *srqState) openStore() error {
	s.home = temphome.New(srqSuite)
	st, err := sqlite.OpenHome(bgSRQ, s.home)
	if err != nil {
		return fmt.Errorf("open the temp home's SQLite store: %w", err)
	}
	s.st = st
	s.closers = append(s.closers, func() { _ = st.Close(context.Background()) })
	// The builtin stored folds, as boot registers them: the list summary a
	// session's title (its first prompt) is listed by is stored on append.
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		return fmt.Errorf("register the builtin views: %w", err)
	}
	s.sessions = session.NewService(s.root, st, session.Config{Folder: reg})
	return nil
}

// pipeline is the real tool pipeline: session.scope and tools/core.
func (s *srqState) pipeline() error {
	f, err := s.root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("mount session.scope: %w", err)
	}
	var tab scope.Table
	g, err := s.root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) error {
		var err error
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return fmt.Errorf("inject the scope table: %w", err)
	}
	s.svc = core.NewWith(s.root, tab, core.Config{Checkpoint: checkpoint.Default{}})
	return nil
}

func (s *srqState) handle(id session.ID) (session.Handle, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handles[id]
	return h, ok
}

// session is the live session id, created on first use.
func (s *srqState) session(id session.ID) (session.Handle, error) {
	if h, ok := s.handle(id); ok {
		return h, nil
	}
	h, err := s.sessions.Create(bgSRQ, nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
	if err != nil {
		return nil, fmt.Errorf("create session %s: %w", id, err)
	}
	s.mu.Lock()
	s.handles[id] = h
	s.mu.Unlock()
	return h, nil
}

// srqLive finds the scenario's live sessions for the file record recorder.
type srqLive struct{ s *srqState }

func (l srqLive) Get(id session.ID) (session.Session, bool) { return l.s.handle(id) }

func (s *srqState) message(id session.ID, role vocab.Role, blocks ...vocab.Block) (event.Draft, error) {
	s.n++
	m, err := vocab.RestoreMessage(fmt.Sprintf("%s-m%d", id, s.n), role, nil, blocks...)
	if err != nil {
		return event.Draft{}, err
	}
	if role == vocab.RoleUser {
		return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	}
	return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
}

// call runs one model tool call through the pipeline as the next step of
// session id, as the agent loop does: the step's assistant message asks for
// the call, the batch runs it and logs its result, and the step ends.
func (s *srqState) call(id session.ID, name string, args map[string]any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	h, err := s.session(id)
	if err != nil {
		return err
	}
	s.n++
	c := htools.CallRequest{ID: fmt.Sprintf("c%d", s.n), Name: name, Arguments: string(raw)}
	var ds []func() (event.Draft, error)
	if !s.turned[id] {
		s.turned[id] = true
		ds = append(ds, func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) })
	}
	s.steps[id]++
	step := s.steps[id]
	ds = append(ds,
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: step}) },
		func() (event.Draft, error) {
			return s.message(id, vocab.RoleAssistant, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(raw)))
		})
	for _, mk := range ds {
		d, err := mk()
		if err == nil {
			_, err = h.Append(bgSRQ, d)
		}
		if err != nil {
			return fmt.Errorf("open step %d of %s: %w", step, id, err)
		}
	}
	v, err := s.svc.Resolve(bgSRQ, htools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}})
	if err != nil {
		return fmt.Errorf("resolve the tool view of %s: %w", id, err)
	}
	defer v.Release()
	res, err := s.svc.ExecuteBatch(bgSRQ, htools.Batch{View: v, Log: h, Calls: []htools.CallRequest{c}})
	if err != nil {
		return fmt.Errorf("execute %s: %w", name, err)
	}
	if len(res.Results) != 1 {
		return fmt.Errorf("execute %s: %d results, want 1", name, len(res.Results))
	}
	s.res = res.Results[0]
	end, err := event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: step})
	if err == nil {
		_, err = h.Append(bgSRQ, end)
	}
	return err
}

// events is every event of h's log.
func srqEvents(h interface {
	Read(context.Context, session.Offset, int, ...session.ReadOption) ([]event.Event, error)
}) ([]event.Event, error) {
	var out []event.Event
	for from := event.Seq(0); ; {
		evs, err := h.Read(bgSRQ, from, 256)
		if err != nil {
			return nil, err
		}
		out = append(out, evs...)
		if len(evs) < 256 {
			return out, nil
		}
		from = evs[len(evs)-1].Seq() + 1
	}
}

// ---- Shared outcome steps ----------------------------------------------------

func (s *srqState) failsWith(code string) error {
	if !s.res.IsError {
		return fmt.Errorf("the call succeeded, want %s:\n%s", code, s.res.Text)
	}
	if !strings.Contains(s.res.Text, code) {
		return fmt.Errorf("the call failed without %s:\n%s", code, s.res.Text)
	}
	return nil
}

func (s *srqState) failsWithSaying(code, words string) error {
	if err := s.failsWith(code); err != nil {
		return err
	}
	if !strings.Contains(s.res.Text, words) {
		return fmt.Errorf("the %s refusal does not say %q:\n%s", code, words, s.res.Text)
	}
	return nil
}

func (s *srqState) succeeds() error {
	if s.res.IsError {
		return fmt.Errorf("the call failed:\n%s", s.res.Text)
	}
	return nil
}

// ---- Editor --------------------------------------------------------------

// srqDirs is the session's working directory: the workspace root.
type srqDirs struct{ root string }

func (d srqDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d srqDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d srqDirs) Path() (string, error) { return d.root, nil }
func (d srqDirs) Root() (string, error) { return d.root, nil }

// editorWorkspace starts service:tempfs: a workspace directory alone in its
// own temp directory, so anything written beside it is seen, fenced at its root
// by the production policy resolver (world/sandbox/policy, wired as the
// sandbox.policy component wires it: the session service, the working
// directory and the fs seam) defaulting to workspace-write, with
// str_replace_editor mounted over the local provider and the file records
// written to each session's log.
func (s *srqState) editorWorkspace() error {
	if err := s.newRoot(); err != nil {
		return err
	}
	if err := s.pipeline(); err != nil {
		return err
	}
	if err := s.openStore(); err != nil {
		return err
	}
	base, err := filepath.EvalSymlinks(srqSuite.TempDir())
	if err != nil {
		return err
	}
	s.base, s.ws = base, filepath.Join(base, "workspace")
	if err := os.Mkdir(s.ws, 0o755); err != nil {
		return err
	}
	wd := srqDirs{s.ws}
	seam := local.New()
	res, err := policy.New(policy.Config{DefaultMode: sandbox.WorkspaceWrite},
		policy.Deps{Owner: s.root, Sessions: s.sessions, Workdir: wd, FS: seam})
	if err != nil {
		return fmt.Errorf("build the policy resolver: %w", err)
	}
	o := ops.New(s.root, seam, res, ops.Options{Workdir: wd})
	sp, err := spilllocal.New(s.home, spilllocal.DefaultConfig, spilllocal.WithLineage(spilllocal.ForkLineage(s.st)))
	if err != nil {
		return fmt.Errorf("open the spill store: %w", err)
	}
	if _, err := fstools.Mount(s.root, s.svc, o, sp, fstools.Config{Editor: fstools.EditorConfig{Enabled: true}}); err != nil {
		return fmt.Errorf("mount the file tools: %w", err)
	}
	obs, err := observe.New(views.New(), srqLive{s}, local.New(), observe.Config{})
	if err != nil {
		return err
	}
	if err := obs.Mount(s.root); err != nil {
		return fmt.Errorf("mount the file records: %w", err)
	}
	s.editID = "s-editor"
	return nil
}

func (s *srqState) wsPath(name string) string { return filepath.Join(s.ws, filepath.FromSlash(name)) }

// unescape reads a step's quoted text, where \n is a line ending.
func unescape(text string) (string, error) {
	out, err := strconv.Unquote(`"` + text + `"`)
	if err != nil {
		return "", fmt.Errorf("the step's text %q is not a quoted string: %w", text, err)
	}
	return out, nil
}

func (s *srqState) putFile(name, text string) error {
	content, err := unescape(text)
	if err != nil {
		return err
	}
	return os.WriteFile(s.wsPath(name), []byte(content), 0o644)
}

func (s *srqState) fileHolds(name, text string) error {
	want, err := unescape(text)
	if err != nil {
		return err
	}
	got, err := os.ReadFile(s.wsPath(name))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, []byte(want)) {
		return fmt.Errorf("%s holds %q, want %q", name, got, want)
	}
	return nil
}

func (s *srqState) strReplace(name, oldStr, newStr string) error {
	return s.call(s.editID, fstools.EditorName, map[string]any{"command": "str_replace", "path": s.wsPath(name), "old_str": oldStr, "new_str": newStr})
}

func (s *srqState) namesNewVersion(name string) error {
	if err := s.succeeds(); err != nil {
		return err
	}
	b, err := os.ReadFile(s.wsPath(name))
	if err != nil {
		return err
	}
	d := sha256.Sum256(b)
	if line := s.wsPath(name) + " has been edited (version sha256:" + hex.EncodeToString(d[:]) + ")"; !strings.Contains(s.res.Text, line) {
		return fmt.Errorf("the result does not say %q:\n%s", line, s.res.Text)
	}
	return nil
}

// writeRecords is the number of file records of writes (fs/observed, op
// write) in the editor session's log.
func (s *srqState) writeRecords(want int) error {
	h, ok := s.handle(s.editID)
	if !ok {
		return errors.New("the editor session was never opened: no call ran")
	}
	evs, err := srqEvents(h)
	if err != nil {
		return err
	}
	n := 0
	for _, ev := range evs {
		if ev.Type() == observe.ObservedType.Name() && strings.Contains(ev.Raw(), `"op":"write"`) {
			n++
		}
	}
	if n != want {
		return fmt.Errorf("the session log holds %d file write records, want %d", n, want)
	}
	return nil
}

// create targets path as the model wrote it. A relative path's existence
// beside the process is noted first, so a write resolved against the process
// rather than the workspace is seen.
func (s *srqState) create(path, text string) error {
	if !filepath.IsAbs(path) {
		_, err := os.Stat(path)
		s.cwdBefore[path] = err == nil
	}
	return s.call(s.editID, fstools.EditorName, map[string]any{"command": "create", "path": path, "file_text": text})
}

func (s *srqState) createAbs(rel, text string) error {
	return s.create(filepath.Clean(s.wsPath(rel)), text)
}

func (s *srqState) suggests(rel string) error {
	want := "Maybe you meant " + filepath.Clean(s.wsPath(rel)) + "?"
	if !strings.Contains(s.res.Text, want) {
		return fmt.Errorf("the refusal does not say %q:\n%s", want, s.res.Text)
	}
	return nil
}

func (s *srqState) nothingOutside() error {
	es, err := os.ReadDir(s.base)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"workspace"}) {
		return fmt.Errorf("the workspace's parent holds %v, want only the workspace", names)
	}
	return nil
}

func (s *srqState) workspaceEmpty() error {
	es, err := os.ReadDir(s.ws)
	if err != nil {
		return err
	}
	if len(es) != 0 {
		var names []string
		for _, e := range es {
			names = append(names, e.Name())
		}
		return fmt.Errorf("the workspace holds %v, want nothing", names)
	}
	return nil
}

func (s *srqState) notBesideProcess(a, b string) error {
	for _, p := range []string{a, b} {
		before, ok := s.cwdBefore[p]
		if !ok {
			return fmt.Errorf("no create targeted %q", p)
		}
		if _, err := os.Stat(p); err == nil && !before {
			abs, _ := filepath.Abs(p)
			return fmt.Errorf("%s was written beside the process", abs)
		}
	}
	return nil
}

// ---- Recall ----------------------------------------------------------------

// recallHome starts service:sqlite-embedded under the tool pipeline and
// registers the recall tools, whose session reader is the caller's live
// session; every session it is asked for is noted.
func (s *srqState) recallHome() error {
	if err := s.newRoot(); err != nil {
		return err
	}
	if err := s.pipeline(); err != nil {
		return err
	}
	if err := s.openStore(); err != nil {
		return err
	}
	rc, err := recall.New(func(_ context.Context, caller agent.Ref) (recall.Log, error) {
		s.mu.Lock()
		s.opened[caller.Session] = true
		h, ok := s.handles[caller.Session]
		s.mu.Unlock()
		if !ok {
			return nil, fmt.Errorf("no live session %s", caller.Session)
		}
		return h, nil
	}, recall.Config{})
	if err != nil {
		return err
	}
	if _, err := s.svc.RegisterSet(s.root, rc.Declarations()); err != nil {
		return fmt.Errorf("register the recall tools: %w", err)
	}
	return nil
}

var srqQuoted = regexp.MustCompile(`"([^"]*)"`)

func srqTexts(list string) []string {
	var out []string
	for _, m := range srqQuoted.FindAllStringSubmatch(list, -1) {
		out = append(out, m[1])
	}
	return out
}

// says appends texts to session id as alternating user and assistant
// messages, starting with the user, and notes their seqs.
func (s *srqState) says(id, list string) error {
	texts := srqTexts(list)
	if len(texts) == 0 {
		return fmt.Errorf("no quoted message in %q", list)
	}
	sid := session.ID(id)
	h, err := s.session(sid)
	if err != nil {
		return err
	}
	var ds []event.Draft
	for i, text := range texts {
		role := vocab.RoleUser
		if i%2 == 1 {
			role = vocab.RoleAssistant
		}
		d, err := s.message(sid, role, vocab.TextBlock(text))
		if err != nil {
			return err
		}
		ds = append(ds, d)
	}
	rs, err := h.AppendGroup(bgSRQ, ds)
	if err != nil {
		return err
	}
	for _, r := range rs {
		s.said[sid] = append(s.said[sid], r.Seq)
	}
	return nil
}

// compacts appends a compaction's events as compact/basic does: start, the
// summary naming the replaced seqs, the checkpoint message replacing them,
// end.
func (s *srqState) compacts(id, sess string, from, to int) error {
	sid := session.ID(sess)
	said := s.said[sid]
	if from < 1 || to < from || to > len(said) {
		return fmt.Errorf("session %s has %d messages; cannot replace %d to %d", sess, len(said), from, to)
	}
	seqs := slices.Clone(said[from-1 : to])
	h, err := s.session(sid)
	if err != nil {
		return err
	}
	d, err := compact.StartType.Draft(compact.Start{ID: id, Trigger: "manual"})
	if err == nil {
		_, err = h.Append(bgSRQ, d)
	}
	if err != nil {
		return err
	}
	text := "summary " + id
	cp, err := vocab.RestoreMessage(id+"-checkpoint", vocab.RoleUser,
		&vocab.Source{Kind: compact.CheckpointKind, Producers: []string{"e2e"}, Data: []byte(fmt.Sprintf(`{"id":%q}`, id))},
		vocab.TextBlock(text+compact.Footer(id, len(seqs))))
	if err != nil {
		return err
	}
	var ds []event.Draft
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) {
			return compact.SummaryType.Draft(compact.Summary{ID: id, Text: text, Shadowed: seqs, Route: "e2e"})
		},
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Replace(seqs[0], seqs[len(seqs)-1]), event.UserMessagePayload{Message: cp}, seqs...)
		},
		func() (event.Draft, error) {
			return compact.EndType.Draft(compact.End{ID: id, Outcome: compact.OutcomeSummarized})
		},
	} {
		d, err := mk()
		if err != nil {
			return err
		}
		ds = append(ds, d)
	}
	_, err = h.AppendGroup(bgSRQ, ds)
	return err
}

func (s *srqState) readPage(id string, page int) error {
	return s.call(session.ID(id), recall.ReadName, map[string]any{"page": page})
}

func (s *srqState) readEventOf(id string, n int, other string) error {
	said := s.said[session.ID(other)]
	if n < 1 || n > len(said) {
		return fmt.Errorf("session %s has %d messages, not %d", other, len(said), n)
	}
	return s.call(session.ID(id), recall.ReadName, map[string]any{"event": fmt.Sprintf("%s:%d", other, said[n-1])})
}

func (s *srqState) rendersExactly(table *godog.Table) error {
	if len(table.Rows) < 2 {
		return errors.New("the table lists no event")
	}
	var want []string
	for _, row := range table.Rows[1:] {
		c := func(i int) string { return row.Cells[i].Value }
		n, err := strconv.Atoi(c(1))
		if err != nil {
			return err
		}
		said := s.said[session.ID(c(0))]
		if n < 1 || n > len(said) {
			return fmt.Errorf("session %s has %d messages, not %d", c(0), len(said), n)
		}
		want = append(want, fmt.Sprintf("[%s:%d] (%s) %s: %s", c(0), said[n-1], c(2), c(3), c(4)))
	}
	lines := strings.Split(strings.TrimSuffix(s.res.Text, "\n"), "\n")
	if len(lines) > 0 {
		lines = lines[:len(lines)-1] // the page footer
	}
	if !slices.Equal(lines, want) {
		return fmt.Errorf("the result renders:\n%s\nwant exactly:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	return nil
}

func (s *srqState) endsWith(text string) error {
	if !strings.HasSuffix(strings.TrimSuffix(s.res.Text, "\n"), text) {
		return fmt.Errorf("the result does not end with %q:\n%s", text, s.res.Text)
	}
	return nil
}

func (s *srqState) lacks(text string) error {
	if strings.Contains(s.res.Text, text) {
		return fmt.Errorf("the result contains %q:\n%s", text, s.res.Text)
	}
	return nil
}

func (s *srqState) openedOnly(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var got []string
	for k := range s.opened {
		got = append(got, string(k))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{id}) {
		return fmt.Errorf("the recall tools opened sessions %v, want only %s", got, id)
	}
	return nil
}

// ---- Mentions --------------------------------------------------------------

func (s *srqState) indexedHome() error {
	if err := s.newRoot(); err != nil {
		return err
	}
	return s.openStore()
}

// closedSession writes a session's messages and closes it, as a finished
// conversation is: its messages are in the full-text index.
func (s *srqState) closedSession(id, list string) error {
	if err := s.says(id, list); err != nil {
		return err
	}
	sid := session.ID(id)
	s.mu.Lock()
	h := s.handles[sid]
	delete(s.handles, sid)
	s.mu.Unlock()
	return h.Close(bgSRQ)
}

func (s *srqState) indexRanks(above, below, text string) error {
	p, err := query.New(s.st).As(query.Viewer()).Search(bgSRQ, search.Query{Text: text, Mode: search.Ranked, Limit: search.MaxLimit})
	if err != nil {
		return fmt.Errorf("search the FTS5 index: %w", err)
	}
	var order []string
	for _, h := range p.Hits {
		if id := string(h.Session); !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	a, b := slices.Index(order, above), slices.Index(order, below)
	if a < 0 || b < 0 || a > b {
		return fmt.Errorf("the index ranks the sessions %v for %q; want %s above %s", order, text, above, below)
	}
	return nil
}

// listTitles checks the session list (the title source of "@" completions)
// titles each session by its first prompt, read from its stored list summary.
func (s *srqState) listTitles(a, at, b, bt string) error {
	p, err := query.New(s.st).List(bgSRQ, query.ListOptions{Limit: query.MaxLimit})
	if err != nil {
		return fmt.Errorf("list the sessions: %w", err)
	}
	got := map[string]string{}
	for _, e := range p.Entries {
		got[string(e.ID)] = e.Summary.Preview
	}
	for id, want := range map[string]string{a: at, b: bt} {
		if got[id] != want {
			return fmt.Errorf("the session list titles session %s %q, want %q (all: %q)", id, got[id], want, got)
		}
	}
	return nil
}

// srqOwner is the owner's peer on every request.
type srqOwner struct{}

func (srqOwner) ID() string                  { return "e2e-owner" }
func (srqOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (srqOwner) Context() context.Context    { return bgSRQ }
func (srqOwner) FormToken() string           { return "form-e2e-owner" }

// listMentions asks the session routes' completions/mention for text, as the
// composer does on "@", with the host's session source over the SQLite store.
func (s *srqState) listMentions(trigger, text, sess string) error {
	if trigger != "@" {
		return fmt.Errorf("trigger %q is not the mention trigger", trigger)
	}
	q := query.New(s.st)
	cr := complete.New(complete.Config{})
	for _, src := range sessionroutes.CompletionSources(nil, nil, nil, func() (*query.Service, bool) { return q, true }) {
		if src.Group() != complete.GroupSessions {
			continue
		}
		if err := cr.Register(s.root, src); err != nil {
			return err
		}
	}
	d := sessionroutes.Deps{Complete: func() (*complete.Registry, bool) { return cr, true }}
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return srqOwner{}, true }})
	f, err := s.root.Apply("e2e-routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessionroutes.Routes(d)...)
		return err
	})
	if err == nil {
		s.closers = append(s.closers, f.Dispose)
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("register the session routes: %w", err)
	}
	rec := httptest.NewRecorder()
	path := "/sessions/" + url.PathEscape(sess) + "/completions/" + sessionroutes.CompletionMention + "?q=" + url.QueryEscape(text)
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		return fmt.Errorf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	var menu struct {
		Groups []struct {
			Name       string
			Failed     bool
			Candidates []struct{ Token string }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &menu); err != nil {
		return fmt.Errorf("GET %s: %v in %s", path, err, rec.Body)
	}
	s.mentions = nil
	for _, g := range menu.Groups {
		if g.Failed {
			return fmt.Errorf("GET %s: the %s group failed", path, g.Name)
		}
		for _, c := range g.Candidates {
			s.mentions = append(s.mentions, c.Token)
		}
	}
	return nil
}

func (s *srqState) mentionsExactly(table *godog.Table) error {
	var want []string
	for _, row := range table.Rows {
		want = append(want, row.Cells[0].Value)
	}
	if !slices.Equal(s.mentions, want) {
		return fmt.Errorf("the session mentions are %q, want exactly %q", s.mentions, want)
	}
	return nil
}

// ---- Quarantine --------------------------------------------------------------

func (s *srqState) attachmentHome() error {
	if err := s.newRoot(); err != nil {
		return err
	}
	if err := s.openStore(); err != nil {
		return err
	}
	b, err := blob.New(s.home)
	if err != nil {
		return fmt.Errorf("open the blob directory: %w", err)
	}
	s.store, err = attachments.New(b, attachments.Config{})
	if err != nil {
		return err
	}
	s.q = quarantine.New(s.store)
	return nil
}

func (s *srqState) saveImage(name string) error {
	m := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		m.Set(x, x, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		return err
	}
	s.raw = b.Bytes()
	img, err := s.store.SaveImage(bgSRQ, name, bytes.NewReader(s.raw), attachments.DefaultImageLimits)
	if err != nil {
		return fmt.Errorf("save %s: %w", name, err)
	}
	s.img, s.ref = img, img.Ref.String()
	return nil
}

func (s *srqState) carriesImageTwice(id string) error {
	sid := session.ID(id)
	h, err := s.session(sid)
	if err != nil {
		return err
	}
	for _, m := range []struct {
		role   vocab.Role
		blocks []vocab.Block
	}{
		{vocab.RoleUser, []vocab.Block{vocab.TextBlock("what is in this diagram?"), vocab.ImageBlock(s.img.MediaType, s.ref)}},
		{vocab.RoleAssistant, []vocab.Block{vocab.TextBlock("a red diagonal")}},
		{vocab.RoleUser, []vocab.Block{vocab.TextBlock("and again:"), vocab.ImageBlock(s.img.MediaType, s.ref)}},
	} {
		d, err := s.message(sid, m.role, m.blocks...)
		if err == nil {
			_, err = h.Append(bgSRQ, d)
		}
		if err != nil {
			return err
		}
	}
	if _, carries, err := srqHistory(h, s.ref); err != nil || !carries {
		return fmt.Errorf("the history does not carry the image: %v", err)
	}
	return nil
}

func (s *srqState) readsBytes(id string) error {
	h, ok := s.handle(session.ID(id))
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	got, err := s.q.Resolve(bgSRQ, h, s.ref)
	if err != nil {
		return err
	}
	if got.Quarantined || !bytes.Equal(got.Data, s.raw) {
		return fmt.Errorf("a reader of the stored image got %+v; want its %d saved bytes", got, len(s.raw))
	}
	return nil
}

func (s *srqState) deleteObject() error {
	object, ok := s.store.HostPath(attachments.FileRef{Ref: s.img.Ref})
	if !ok {
		return errors.New("the image has no object in the blob directory")
	}
	_ = os.Chmod(object, 0o600)
	if err := os.Remove(object); err != nil {
		return err
	}
	if _, err := os.Stat(object); !os.IsNotExist(err) {
		return fmt.Errorf("%s is still on disk: %v", object, err)
	}
	return nil
}

// resolveConcurrently starts n readers of the image together.
func (s *srqState) resolveConcurrently(id string) error {
	h, ok := s.handle(session.ID(id))
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	const readers = 2
	res := make([]quarantine.Resolved, readers)
	errs := make([]error, readers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res[i], errs[i] = s.q.Resolve(bgSRQ, h, s.ref)
		}()
	}
	close(start)
	wg.Wait()
	s.resolved = res
	return errors.Join(errs...)
}

func (s *srqState) placeholders() error {
	if len(s.resolved) != 2 {
		return fmt.Errorf("%d readers resolved, want 2", len(s.resolved))
	}
	for i, r := range s.resolved {
		if !r.Quarantined || r.Data != nil || r.Placeholder == "" {
			return fmt.Errorf("reader %d got %+v; want a placeholder and no bytes", i+1, r)
		}
	}
	return nil
}

func (s *srqState) samePlaceholder(name, class string) error {
	a, b := s.resolved[0], s.resolved[1]
	if !bytes.Equal([]byte(a.Placeholder), []byte(b.Placeholder)) || a.Seq != b.Seq {
		return fmt.Errorf("the readers differ: %q at %d vs %q at %d", a.Placeholder, a.Seq, b.Placeholder, b.Seq)
	}
	want := quarantine.Placeholder(quarantine.Quarantined{Ref: s.ref, Class: class, Name: name})
	if a.Placeholder != want {
		return fmt.Errorf("the placeholder is %q, want %q", a.Placeholder, want)
	}
	if !strings.Contains(a.Placeholder, name) || !strings.Contains(a.Placeholder, class) || strings.Contains(a.Placeholder, s.img.Ref.Digest) {
		return fmt.Errorf("the placeholder %q does not name %s and %s with only a prefix of the digest", a.Placeholder, name, class)
	}
	return nil
}

func (s *srqState) holdsEvents(id string, want int, typ string) error {
	h, ok := s.handle(session.ID(id))
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	evs, err := srqEvents(h)
	if err != nil {
		return err
	}
	n := 0
	for _, e := range evs {
		if e.Type() == typ {
			n++
		}
	}
	if n != want {
		return fmt.Errorf("session %s holds %d %s events, want %d", id, n, typ, want)
	}
	return nil
}

// srqHistory is h's model history as JSON, and whether an image carrying ref
// is still on it.
func srqHistory(h quarantine.Log, ref string) (string, bool, error) {
	hist := h.History()
	msgs := make([]vocab.Message, hist.Len())
	carries := false
	for i := range msgs {
		m, err := hist.At(i).Message()
		if err != nil {
			return "", false, err
		}
		for _, b := range m.Blocks() {
			if b.Image != nil && b.Image.Ref == ref {
				carries = true
			}
			if b.ToolResult != nil {
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil && p.Image.Ref == ref {
						carries = true
					}
				}
			}
		}
		msgs[i] = m
	}
	b, err := json.Marshal(msgs)
	return string(b), carries, err
}

func (s *srqState) placeholderInHistory(id string) error {
	h, ok := s.handle(session.ID(id))
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	live, carries, err := srqHistory(h, s.ref)
	if err != nil {
		return err
	}
	quoted, _ := json.Marshal(s.resolved[0].Placeholder)
	if carries || strings.Count(live, string(quoted[1:len(quoted)-1])) != 2 {
		return fmt.Errorf("the history after the quarantine is %s; want both images replaced by %q", live, s.resolved[0].Placeholder)
	}
	s.before = live
	return nil
}

func (s *srqState) reopen(id string) error {
	sid := session.ID(id)
	s.mu.Lock()
	h, ok := s.handles[sid]
	delete(s.handles, sid)
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	if err := h.Close(bgSRQ); err != nil {
		return err
	}
	h2, _, err := s.sessions.Open(bgSRQ, nil, sid, session.OpenOptions{})
	if err != nil {
		return fmt.Errorf("reopen %s: %w", id, err)
	}
	s.mu.Lock()
	s.handles[sid] = h2
	s.mu.Unlock()
	return nil
}

func (s *srqState) reopenedSame() error {
	for id := range s.handles {
		h, _ := s.handle(id)
		got, _, err := srqHistory(h, s.ref)
		if err != nil {
			return err
		}
		if got != s.before {
			return fmt.Errorf("the history rebuilt from the log:\n%s\nbefore:\n%s", got, s.before)
		}
	}
	return nil
}

func (s *srqState) thirdReader(id string) error {
	h, ok := s.handle(session.ID(id))
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	r, err := s.q.Resolve(bgSRQ, h, s.ref)
	if err != nil {
		return err
	}
	s.resolved = append(s.resolved, r)
	return nil
}

func (s *srqState) samePlaceholderAgain() error {
	first, last := s.resolved[0], s.resolved[len(s.resolved)-1]
	if !last.Quarantined || last.Data != nil || !bytes.Equal([]byte(last.Placeholder), []byte(first.Placeholder)) || last.Seq != first.Seq {
		return fmt.Errorf("the third reader got %+v; want %q from the quarantine at %d", last, first.Placeholder, first.Seq)
	}
	return nil
}

// ---- Step trace ------------------------------------------------------------

type srqTraced struct {
	id, text string
	done     bool
}

// srqTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type srqTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []srqTraced
	start   time.Time
	failed  bool
}

// srqKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var srqKW map[string][]string

func srqKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(srqFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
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

func (tr *srqTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = srqTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(srqKW[tr.name]) {
			kw = srqKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, srqTraced{id: st.Id, text: st.Text})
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
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := srqKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine(ctx *godog.ScenarioContext) {
	s := newSRQState()
	(&srqTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^the call fails with "([^"]+)" saying "([^"]+)"$`, s.failsWithSaying)
	ctx.Step(`^the call fails with "([^"]+)"$`, s.failsWith)
	ctx.Step(`^the call succeeds$`, s.succeeds)

	ctx.Step(`^a temp workspace fenced at its root, with str_replace_editor enabled and file records on$`, s.editorWorkspace)
	ctx.Step(`^the workspace file "([^"]+)" holds "([^"]*)"$`, s.putFile)
	ctx.Step(`^the workspace file "([^"]+)" (?:still|now) holds "([^"]*)"(?: byte for byte)?$`, s.fileHolds)
	ctx.Step(`^str_replace_editor str_replace in "([^"]+)" replaces "([^"]+)" with "([^"]*)"$`, s.strReplace)
	ctx.Step(`^the call succeeds and names "([^"]+)" with the version of its new bytes$`, s.namesNewVersion)
	ctx.Step(`^the session log holds (\d+) file write records?$`, s.writeRecords)
	ctx.Step(`^str_replace_editor create targets the absolute path of "([^"]+)" with the text "([^"]*)"$`, s.createAbs)
	ctx.Step(`^str_replace_editor create targets "([^"]+)" with the text "([^"]*)"$`, s.create)
	ctx.Step(`^the refusal suggests the absolute path of "([^"]+)" from the workspace$`, s.suggests)
	ctx.Step(`^no file exists outside the workspace root$`, s.nothingOutside)
	ctx.Step(`^the workspace is still empty$`, s.workspaceEmpty)
	ctx.Step(`^neither "([^"]+)" nor "([^"]+)" was written relative to the process's working directory$`, s.notBesideProcess)

	ctx.Step(`^a temp home whose SQLite session store backs the tool pipeline, with history_read registered$`, s.recallHome)
	ctx.Step(`^session "([^"]+)" says (.+)$`, s.says)
	ctx.Step(`^compaction "([^"]+)" of session "([^"]+)" replaces its messages (\d+) to (\d+)$`, s.compacts)
	ctx.Step(`^history_read runs in session "([^"]+)" asking for page (\d+)$`, s.readPage)
	ctx.Step(`^history_read runs in session "([^"]+)" asking for the event of message (\d+) of session "([^"]+)"$`, s.readEventOf)
	ctx.Step(`^the result renders exactly, in order:$`, s.rendersExactly)
	ctx.Step(`^the result ends with "([^"]+)"$`, s.endsWith)
	ctx.Step(`^the result does not contain "([^"]+)"$`, s.lacks)
	ctx.Step(`^the recall tools opened no session but "([^"]+)"$`, s.openedOnly)

	ctx.Step(`^a temp home with a SQLite session store and its FTS5 index$`, s.indexedHome)
	ctx.Step(`^session "([^"]+)" whose messages are (.+)$`, s.closedSession)
	ctx.Step(`^the full-text index alone ranks session "([^"]+)" above session "([^"]+)" for "([^"]+)"$`, s.indexRanks)
	ctx.Step(`^the session list titles session "([^"]+)" "([^"]+)" and session "([^"]+)" "([^"]+)"$`, s.listTitles)
	ctx.Step(`^the owner lists the "([^"]+)" completions for "([^"]+)" in session "([^"]+)" through the session routes$`, s.listMentions)
	ctx.Step(`^the session mentions are exactly, in order:$`, s.mentionsExactly)

	ctx.Step(`^a temp home with a SQLite session store and an attachment store on its blob directory$`, s.attachmentHome)
	ctx.Step(`^the image "([^"]+)" is saved in the attachment store$`, s.saveImage)
	ctx.Step(`^session "([^"]+)" carries the image in two user messages$`, s.carriesImageTwice)
	ctx.Step(`^a reader of the image in session "([^"]+)" gets its saved bytes$`, s.readsBytes)
	ctx.Step(`^the image's object is deleted from the blob directory$`, s.deleteObject)
	ctx.Step(`^two readers resolve the image in session "([^"]+)" at the same time$`, s.resolveConcurrently)
	ctx.Step(`^both readers get a placeholder and no image bytes$`, s.placeholders)
	ctx.Step(`^both readers get the same placeholder bytes, naming "([^"]+)" and the class "([^"]+)"$`, s.samePlaceholder)
	ctx.Step(`^session "([^"]+)" holds exactly (\d+) "([^"]+)" events?$`, s.holdsEvents)
	ctx.Step(`^the history of session "([^"]+)" carries the placeholder in place of both images$`, s.placeholderInHistory)
	ctx.Step(`^session "([^"]+)" is reopened from its log$`, s.reopen)
	ctx.Step(`^the reopened history is the history before it was reopened$`, s.reopenedSame)
	ctx.Step(`^a third reader resolves the image in the reopened session "([^"]+)"$`, s.thirdReader)
	ctx.Step(`^it gets the same placeholder bytes$`, s.samePlaceholderAgain)
}

func TestE2E_later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine(t *testing.T) {
	srqSuite = t
	t.Cleanup(func() { srqSuite = nil })
	var err error
	if srqKW, err = srqKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine",
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{srqFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the string replace editor, recall, mentions and quarantine scenarios failed")
	}
}
