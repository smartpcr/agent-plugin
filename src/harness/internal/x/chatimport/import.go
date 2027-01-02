package chatimport

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type importer struct {
	cfg  Config
	deps Deps
	busy atomic.Bool
}

func (im *importer) Limits() Limits { return im.cfg }

func (im *importer) Plan(ctx context.Context, src fs.FS, o Options) (Plan, error) {
	p := Plan{Conversations: []Planned{}}
	rest, err := im.each(ctx, src, o, func(_ *archive, r row, c *converted) error {
		n := Planned{Conversation: r.id, Status: StatusImported, UpdatedAt: r.updated.UTC()}
		if c != nil {
			n.Status, n.Title, n.Events, n.Images = StatusImport, c.title, len(c.recs), len(c.images)
		}
		p.Conversations = append(p.Conversations, n)
		return nil
	}, nil)
	if err != nil {
		return Plan{}, err
	}
	p.Skipped, p.OmittedByLimit = rest.skipped, rest.omitted
	return p, nil
}

func (im *importer) Run(ctx context.Context, src fs.FS, o Options, progress func(done, total int)) (Result, error) {
	slot, err := im.Reserve()
	if err != nil {
		return noResult(), err
	}
	defer slot.Release()
	return slot.Run(ctx, src, o, progress)
}

func noResult() Result { return Result{Sessions: []session.ID{}, Skipped: []Skip{}} }

// Slot is the import slot of one importer, held from Reserve until Release. It
// runs one import at a time.
type Slot struct {
	im *importer

	mu       sync.Mutex
	running  bool
	released bool
}

func (im *importer) Reserve() (*Slot, error) {
	if !im.busy.CompareAndSwap(false, true) {
		return nil, herr.New(ReasonBusy, "another chat import is running")
	}
	return &Slot{im: im}, nil
}

// Release frees the slot, during a run at the end of that run. Only the first
// call does anything, so a late one never frees the slot of the next holder.
func (s *Slot) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.released {
		s.released = true
		s.freeIfOver()
	}
}

// freeIfOver frees the importer once the slot is released and runs nothing.
func (s *Slot) freeIfOver() {
	if s.released && !s.running {
		s.im.busy.Store(false)
	}
}

// Run is Importer.Run in the slot, which stays held. During another run of the
// slot, and after its release, it is ReasonBusy.
func (s *Slot) Run(ctx context.Context, src fs.FS, o Options, progress func(done, total int)) (Result, error) {
	res := noResult()
	err := s.runInto(ctx, &res, src, o, progress)
	return res, err
}

// runInto is Run with the result kept in res as it grows, so that one that
// panics leaves the sessions it stored there.
func (s *Slot) runInto(ctx context.Context, res *Result, src fs.FS, o Options, progress func(done, total int)) error {
	s.mu.Lock()
	refused := s.released || s.running
	s.running = s.running || !refused
	s.mu.Unlock()
	if refused {
		return herr.New(ReasonBusy, "the import slot is in use or was released")
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.running = false
		s.freeIfOver()
	}()
	return s.im.run(ctx, res, src, o, progress)
}

func (im *importer) run(ctx context.Context, res *Result, src fs.FS, o Options, progress func(done, total int)) error {
	ws, err := im.deps.Workspaces.Get(ctx, o.Workspace)
	if err != nil {
		return err
	}
	rest, err := im.each(ctx, src, o, func(ar *archive, r row, c *converted) error {
		if c == nil {
			res.AlreadyImported++
			return nil
		}
		id, err := im.store(ctx, ar, r, c, ws, o.Copy)
		if errors.Is(err, errAlreadyImported) {
			res.AlreadyImported++
			return nil
		}
		if err == nil {
			res.Sessions = append(res.Sessions, id)
		}
		return err
	}, progress)
	res.Skipped, res.OmittedByLimit = rest.skipped, rest.omitted
	return err
}

// sessionID is the id of the session that stores the conversation of key.
func sessionID(key string) string { return "ses_" + digest(key) }

// vacant is c when the home has no session of its id, and nil when another
// process stored the conversation meanwhile. An id that something else holds
// skips the conversation here, before it is taken, so that a plan sees it too.
func (im *importer) vacant(ctx context.Context, r row, c *converted) (*converted, error) {
	if im.deps.Store == nil {
		return c, nil
	}
	id := sessionID(r.key())
	taken, _, err := im.deps.Store.Provenance(ctx, id)
	if err != nil || !taken {
		return c, err
	}
	if err = im.conflict(ctx, r.key(), id); errors.Is(err, errAlreadyImported) {
		return nil, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	return nil, notStored(r, c, err)
}

// notStored is err, which kept the conversation of r out of the home: a skip when
// it is about this conversation, and otherwise an error that ends the import,
// since the home would fail the next conversation too.
func notStored(r row, c *converted, err error) error {
	if !refused(err) {
		return fmt.Errorf("store conversation %s: %w", r.id, err)
	}
	return &skipError{c.title, herr.Newf(ReasonNotStored, "the session was not stored: %v", err)}
}

// refusal is why this importer does not store a conversation.
type refusal string

func (r refusal) Error() string { return string(r) }

// refusals are the store's codes for a log or an export it does not take.
var refusals = []store.Code{sqlite.CodeInvalidExport, sqlite.CodeExportTooLarge, sqlite.CodeConstraint, store.CodeInvalidBatch}

// refused reports whether err is about the conversation and not about the home.
// An error it does not know is the home's. A damaged object under the digest of
// an image is the conversation's: the blob store never replaces it, so ending
// there would keep every later import from the older conversations.
func refused(err error) bool {
	if _, ok := errors.AsType[refusal](err); ok {
		return true
	}
	if _, ok := errors.AsType[*event.UnknownTypeError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*event.NewerPayloadError](err); ok {
		return true
	}
	if e, ok := errors.AsType[*store.Error](err); ok {
		return slices.Contains(refusals, e.Code)
	}
	return herr.Has(err, blob.ReasonCorrupt)
}

// remainder is what an import left out.
type remainder struct {
	skipped []Skip
	omitted int
}

// skipError is an error that costs one conversation, not the import.
type skipError struct {
	title string
	err   error
}

func (s *skipError) Error() string { return s.err.Error() }
func (s *skipError) Unwrap() error { return s.err }

// each converts the newest conversations of src up to the limit, one at a time,
// and hands each to take, with a nil conversation for one the home already
// holds. A conversation that fails gives its place to the next older one.
func (im *importer) each(ctx context.Context, src fs.FS, o Options, take func(*archive, row, *converted) error, progress func(done, total int)) (remainder, error) {
	rest := remainder{skipped: []Skip{}}
	ar, rows, err := im.open(ctx, src)
	if err != nil {
		return rest, err
	}
	var held map[string]string
	if im.deps.Store != nil && !o.Copy {
		if held, err = im.deps.Store.ImportedFrom(ctx, keyPrefix); err != nil {
			return rest, err
		}
	}
	limit := im.cfg.MaxSessions
	if o.MaxSessions > 0 {
		limit = min(limit, o.MaxSessions)
	}
	total := min(limit, len(rows))
	if progress == nil {
		progress = func(int, int) {}
	}
	progress(0, total)
	done, next := 0, 0
	for ; next < len(rows) && done < total; next++ {
		r := rows[next]
		err := ctx.Err()
		var c *converted
		if err == nil && held[r.key()] == "" {
			c, err = im.load(ctx, ar, r)
			if err == nil && !o.Copy {
				c, err = im.vacant(ctx, r, c)
			}
		}
		if err == nil {
			err = take(ar, r, c)
		}
		if skip, ok := errors.AsType[*skipError](err); ok {
			reason, _ := herr.ReasonOf(skip)
			rest.skipped = append(rest.skipped, Skip{Conversation: r.id, Title: skip.title, Reason: reason, Message: skip.Error()})
			continue
		}
		if err != nil {
			rest.omitted = len(rows) - next
			return rest, err
		}
		done++
		progress(done, total)
	}
	rest.omitted = len(rows) - next
	return rest, nil
}

// open checks src whole: its files against the limits, its version, its index.
func (im *importer) open(ctx context.Context, src fs.FS) (*archive, []row, error) {
	ar, err := openArchive(ctx, src, im.cfg)
	if err != nil {
		return nil, nil, err
	}
	b, err := ar.read(ctx, manifestEntry)
	if err != nil {
		return nil, nil, needed(err, ReasonBadArchive)
	}
	if err := checkManifest(b); err != nil {
		return nil, nil, err
	}
	if b, err = ar.read(ctx, indexEntry); err != nil {
		return nil, nil, needed(err, ReasonBadIndex)
	}
	rows, err := parseIndex(b)
	return ar, rows, err
}

// needed is err, under reason when it says the export lacks a file.
func needed(err error, reason herr.Reason) error {
	if r, _ := herr.ReasonOf(err); r == ReasonMissingEntry {
		return herr.Newf(reason, "not a chat export: %v", err)
	}
	return err
}

// idPattern is a conversation id that is safe in a file name and a provenance.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// load reads and converts the conversation of r. Everything but a cancellation
// costs only this conversation.
func (im *importer) load(ctx context.Context, ar *archive, r row) (*converted, error) {
	skip := func(title string, err error) error {
		if ctx.Err() != nil {
			return err
		}
		return &skipError{title, err}
	}
	if !idPattern.MatchString(r.id) {
		return nil, skip("", malformed("%q is no conversation id", r.id))
	}
	b, err := ar.read(ctx, conversationEntry(r.id))
	if err != nil {
		return nil, skip("", err)
	}
	file, err := parseConversation(b)
	if err != nil {
		return nil, skip("", err)
	}
	name := cleanTitle(file.Title)
	if file.ID != r.id {
		return nil, skip(name, malformed("the file is of the conversation %q", file.ID))
	}
	c, err := convert(r.key(), file, func(entry string) (blob.Ref, string, bool, error) {
		img, ok, err := readImage(ctx, ar, entry)
		return imageRef(img), img.MediaType, ok, err
	}, event.Default())
	if err != nil {
		if _, coded := herr.ReasonOf(err); !coded {
			err = malformed("%v", err)
		}
		return nil, skip(name, err)
	}
	return c, nil
}

// readImage is the stored form of an image of the export; ok is false when the
// export lacks it or it is not one the harness admits. Only a cancellation is an
// error.
func readImage(ctx context.Context, ar *archive, entry string) (img attachments.AdmittedImage, ok bool, err error) {
	lim := attachments.DefaultImageLimits
	if size, held := ar.sizes[entry]; !held || size > lim.MaxBytes {
		return img, false, nil
	}
	b, err := ar.read(ctx, entry)
	if err == nil {
		img, err = attachments.AdmitImage(ctx, b, lim)
	}
	return img, err == nil, ctx.Err()
}

// imageRef is the reference img is stored under.
func imageRef(img attachments.AdmittedImage) blob.Ref {
	sum := sha256.Sum256(img.Data)
	return blob.Ref{Kind: blob.KindImage, Digest: hex.EncodeToString(sum[:]), Size: int64(len(img.Data))}
}

// errAlreadyImported is a conversation another process stored since this import
// read which ones the home holds.
var errAlreadyImported = errors.New("the conversation is already imported")

// store writes c as a session of ws: its images, then its events and its
// membership in one transaction. A session that cannot join ws is not stored and
// ends the import, since the next one could not join it either; so does a home
// that cannot be written (notStored).
func (im *importer) store(ctx context.Context, ar *archive, r row, c *converted, ws workspace.Workspace, fresh bool) (session.ID, error) {
	id := sessionID(r.key())
	if fresh {
		id = sessionID(r.key() + "\x00" + rand.Text())
	}
	err := im.storeImages(ctx, ar, c.images)
	var joinErr error
	if err == nil {
		h := store.Header{ID: r.key(), CreatedAt: c.created, Cwd: ws.Path}
		err = im.storeEvents(ctx, h, c.recs, sqlite.ImportOptions{NewID: id, Derived: titleRow(h, c.recs), Also: func(ctx context.Context, tx *sql.Tx) error {
			joinErr = im.deps.Workspaces.AttachTx(ctx, tx, ws.ID, session.ID(id))
			return joinErr
		}})
	}
	if errors.Is(err, store.ErrExists) {
		err = im.conflict(ctx, r.key(), id)
	}
	switch {
	case err == nil:
		return session.ID(id), nil
	case ctx.Err() != nil, errors.Is(err, errAlreadyImported):
		return "", err
	case joinErr != nil:
		return "", fmt.Errorf("add conversation %s to the workspace: %w", r.id, err)
	}
	return "", notStored(r, c, err)
}

// titleRow is the title fold's row at the end of recs. The navigation reads a
// session's title there and never folds the log, so without the row an imported
// session has no title until it is opened.
func titleRow(h store.Header, recs []event.Record) []store.Checkpoint {
	if len(recs) == 0 {
		return nil
	}
	evs := make([]event.Event, len(recs))
	for i, r := range recs {
		evs[i] = event.Of(r)
	}
	fold := title.TitleFold(title.Config{})
	state, err := json.Marshal(views.Refold(fold, h, evs))
	if err != nil {
		return nil // opening the session writes the row
	}
	return []store.Checkpoint{{Key: fold.Key, StateVersion: fold.Version, Seq: recs[len(recs)-1].Seq, State: string(state)}}
}

// conflict is why the home already has a session id: it is this conversation
// only when it was imported under key. A session being deleted is not.
func (im *importer) conflict(ctx context.Context, key, id string) error {
	held, err := im.deps.Store.ImportedFrom(ctx, key)
	switch {
	case err != nil:
		return err
	case held[key] == id:
		return errAlreadyImported
	}
	return refusal(fmt.Sprintf("its id %s belongs to a session of another origin or one being deleted", id))
}

// storeImages reads each image again rather than keeping it from the conversion:
// a conversation may cite more of them than memory should hold. One that is no
// longer the image the records cite is not stored.
func (im *importer) storeImages(ctx context.Context, ar *archive, images []citedImage) error {
	for _, c := range images {
		img, ok, err := readImage(ctx, ar, c.entry)
		if err != nil {
			return err
		}
		if !ok || imageRef(img) != c.ref {
			return refusal(fmt.Sprintf("the image %q changed during the import", c.entry))
		}
		if _, err := im.deps.Blobs.Put(ctx, blob.KindImage, bytes.NewReader(img.Data), 0); err != nil {
			return err
		}
	}
	return nil
}

var errImportEnded = errors.New("the store's import ended")

// storeEvents hands the store an export file of h and recs. The id of h names the
// source: the store records it as imported_from and stores the session as o.NewID.
func (im *importer) storeEvents(ctx context.Context, h store.Header, recs []event.Record, o sqlite.ImportOptions) error {
	pr, pw := io.Pipe()
	written := make(chan struct{})
	go func() {
		defer close(written)
		pw.CloseWithError(sqlite.WriteExport(pw, h, recs))
	}()
	// Deferred, so that a panic of the store ends the writer too.
	defer func() {
		pr.CloseWithError(errImportEnded)
		<-written
	}()
	_, err := im.deps.Store.Import(ctx, pr, o)
	return err
}
