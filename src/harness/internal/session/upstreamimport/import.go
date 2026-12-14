package upstreamimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Session is one session a plan imports.
type Session struct {
	File   string `json:"file"`
	ID     string `json:"id"`
	Format int    `json:"format"`
	// Upstream and Events are the number of events read and written.
	Upstream int `json:"upstreamEvents"`
	Events   int `json:"events"`
	Blobs    int `json:"blobs"`
	// Parent is the session this one was delegated from, stored from the same
	// root before it (by this run or an earlier one), so the import keeps the
	// link (KeepCreator).
	Parent string `json:"parent,omitempty"`
	// Unlinked is a parent the header names that this import does not store
	// with it: the link is dropped, as the export importer drops a creator,
	// rather than bound to whatever session of the home has that id.
	Unlinked string `json:"unlinkedParent,omitempty"`
	// SeqMap maps each upstream seq to its Go seq, -1 for an event translated to
	// nothing; nil when the translation kept the number of events.
	SeqMap map[int64]int64 `json:"seqMap,omitempty"`
}

// Refusal is one file refused whole.
type Refusal struct {
	File    string      `json:"file"`
	Reason  herr.Reason `json:"reason"`
	Message string      `json:"message"`
}

// Err is the refusal as a coded error.
func (r Refusal) Err() error { return herr.Newf(r.Reason, "%s: %s", r.File, r.Message) }

// Plan is what an import of a root would do (ImportPlan): the sessions it
// imports and every file it refuses. A dry run returns it and writes nothing.
type Plan struct {
	Root     string    `json:"root"`
	Sessions []Session `json:"sessions"`
	Refusals []Refusal `json:"refusals"`
}

// Result is what Run did (ImportResult).
type Result struct {
	Imported []Session `json:"imported"`
	// Existing are the sessions an earlier import already stored under their
	// id, left as they are: a rerun resumes an interrupted import, or adds the
	// sessions a root gained, without refusing the ones it holds.
	Existing []Session `json:"alreadyImported"`
	Refusals []Refusal `json:"refusals"`
}

// ReasonExists: the home holds a session of the id that no import stored under
// it (a native session, or one imported under another id). The file is
// refused, never written over it or bound to it as a parent.
const ReasonExists = herr.Reason(store.CodeExists)

// Target is the store the sessions are written to: the export importer, which
// writes one session in one transaction, and the provenance of a session the
// home already holds (imported_from).
type Target interface {
	Import(ctx context.Context, r io.Reader, o sqlite.ImportOptions) (store.Header, error)
	Provenance(ctx context.Context, id string) (held bool, from string, err error)
}

// Scan translates every session under root and returns the plan. It writes
// nothing. An error is one that stops the scan (the root is unreadable); a file
// it cannot import is a refusal of the plan.
func Scan(ctx context.Context, root string, reg *event.Registry) (Plan, error) {
	p := Plan{Root: root, Sessions: []Session{}, Refusals: []Refusal{}}
	files, err := sessionFiles(root)
	if err != nil {
		return Plan{}, err
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		tr, err := translateFile(root, f, reg)
		if rf := (*refusal)(nil); errors.As(err, &rf) {
			p.Refusals = append(p.Refusals, Refusal{File: f.path, Reason: rf.reason, Message: rf.msg})
			continue
		}
		if err != nil {
			return Plan{}, err
		}
		p.Sessions = append(p.Sessions, tr.summary(f))
	}
	p.Sessions = lineage(p.Sessions)
	return p, nil
}

// lineage orders sessions so that each parent precedes its children and keeps
// a parent link only to a session of the plan; a parent outside it (absent
// from the root, refused, or in a cycle) moves to Unlinked.
func lineage(ss []Session) []Session {
	inPlan := map[string]bool{}
	for _, s := range ss {
		inPlan[s.ID] = true
	}
	out := make([]Session, 0, len(ss))
	placed := map[string]bool{}
	unlink := func(s Session) Session {
		s.Unlinked, s.Parent = s.Parent, ""
		return s
	}
	for rest := ss; len(rest) > 0; {
		var wait []Session
		moved := false
		for _, s := range rest {
			switch {
			case s.Parent == "" || placed[s.Parent]:
			case inPlan[s.Parent] && s.Parent != s.ID:
				wait = append(wait, s)
				continue
			default:
				s = unlink(s)
			}
			out = append(out, s)
			placed[s.ID], moved = true, true
		}
		if !moved {
			for _, s := range wait {
				out = append(out, unlink(s))
			}
			break
		}
		rest = wait
	}
	return out
}

// Run imports the sessions of p, each one's attachments first and then its
// events in one transaction (INV-M5-4). A file that changed since the scan so
// that it is now refused is added to the refusals and skipped. A session an
// earlier import stored under its id is left as it is and listed as existing,
// and its children still link to it; one whose id a session not imported
// under it holds is refused (ReasonExists). Either way Run goes on with the
// next session, so it can be run again over the same root after a crash or
// after the root gained sessions. It stops at the first other write the target
// refuses, returning what it imported before it.
func Run(ctx context.Context, p Plan, reg *event.Registry, blobs *blob.Store, dst Target) (Result, error) {
	res := Result{Imported: []Session{}, Existing: []Session{}, Refusals: append([]Refusal{}, p.Refusals...)}
	// stored holds the sessions of this root the home has under their id, by
	// this run or an earlier one: the parents a child keeps its link to.
	stored := map[string]bool{}
	for _, s := range p.Sessions {
		held, from, err := dst.Provenance(ctx, s.ID)
		if err != nil {
			return res, fmt.Errorf("import %s: %w", s.File, err)
		}
		if held && from == s.ID {
			stored[s.ID] = true
			res.Existing = append(res.Existing, Session{File: s.File, ID: s.ID, Format: s.Format})
			continue
		}
		if held {
			res.Refusals = append(res.Refusals, Refusal{File: s.File, Reason: ReasonExists,
				Message: fmt.Sprintf("the home holds a session %q that was not imported under that id", s.ID)})
			continue
		}
		f := sessionFile{path: s.File, format: s.Format}
		tr, err := translateFile(p.Root, f, reg)
		if rf := (*refusal)(nil); errors.As(err, &rf) {
			res.Refusals = append(res.Refusals, Refusal{File: f.path, Reason: rf.reason, Message: rf.msg})
			continue
		}
		if err != nil {
			return res, err
		}
		for _, a := range tr.blobs {
			if err := putBlob(ctx, blobs, a); err != nil {
				return res, fmt.Errorf("import %s: %w", s.File, err)
			}
		}
		if afterBlobs != nil {
			afterBlobs(tr.header.ID)
		}
		// The link is kept only to a parent of the same root the home holds
		// under its id, stored by this run or an earlier one.
		done := tr.summary(f)
		if parent := tr.header.Creator; parent != "" && !stored[parent] {
			tr.header.Creator = ""
			done.Parent, done.Unlinked = "", parent
		}
		if err := tr.importInto(ctx, dst, sqlite.ImportOptions{Limit: sessionLimit, KeepCreator: tr.header.Creator != ""}); err != nil {
			return res, fmt.Errorf("import %s: %w", s.File, err)
		}
		stored[tr.header.ID] = true
		res.Imported = append(res.Imported, done)
	}
	return res, nil
}

// importInto streams the export of t into dst through a pipe, so the session
// is not held a second time as one buffer before the store reads it.
func (t *translated) importInto(ctx context.Context, dst Target, o sqlite.ImportOptions) error {
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(t.export(pw))
	}()
	_, err := dst.Import(ctx, pr, o)
	pr.CloseWithError(errImportEnded)
	<-done
	return err
}

var errImportEnded = errors.New("the store's import ended")

// sessionLimit bounds a translated session: its export lines, its seq map and
// its cited seqs. It is the limit the store's import reads a file to, so a
// session it passes would be refused there after being held whole.
var sessionLimit = sqlite.DefaultImportLimit

// trailerReserve is kept out of the working set for the export's trailer line.
const trailerReserve = 256

// CrashAfterBlobsEnv, in a testhook build, names the session after whose
// attachments Run stops for good, before its events, to be killed there.
const CrashAfterBlobsEnv = "DSH_TESTHOOK_UPSTREAM_CRASH_AFTER_BLOBS"

// afterBlobs runs between a session's attachments and its events: nil, but a
// testhook build sets it (testhook.go) for the crash fault of INV-M5-4.
var afterBlobs func(id string)

func putBlob(ctx context.Context, blobs *blob.Store, a attachment) error {
	f, err := os.Open(a.path)
	if err != nil {
		return herr.Newf(ReasonMissingBlob, "attachment %s: %v", a.digest, err)
	}
	defer f.Close()
	ref, err := blobs.Put(ctx, blob.KindImage, f, 0)
	if err != nil {
		return err
	}
	if ref.Digest != a.digest {
		return herr.Newf(ReasonMissingBlob, "attachment %s changed during the import: it hashes to %s", a.digest, ref.Digest)
	}
	return nil
}

// translated is one upstream file translated whole.
type translated struct {
	header store.Header
	translator
}

// translateFile reads and translates f; a *refusal error refuses the file.
func translateFile(root string, f sessionFile, reg *event.Registry) (*translated, error) {
	if f.format != Format {
		return nil, unsupported(f.format)
	}
	lr, err := openLines(f.path)
	if err != nil {
		return nil, err
	}
	defer lr.close()
	first, err := lr.next()
	if errors.Is(err, io.EOF) {
		return nil, refuse(ReasonMalformed, "the file has no header line")
	}
	if err != nil {
		return nil, err
	}
	var v struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(first, &v); err != nil || v.Version == nil {
		return nil, refuse(ReasonMalformed, "the header line names no format version")
	}
	if *v.Version != Format {
		return nil, unsupported(*v.Version)
	}
	var h header
	if err := strict(first, &h, "header"); err != nil {
		return nil, err
	}
	sh, err := storeHeader(h)
	if err != nil {
		return nil, err
	}
	t := &translated{header: sh, translator: translator{root: root, reg: reg, seen: map[string]bool{}, limit: sessionLimit - trailerReserve}}
	if err := encodeLine(&t.line, t.exportHeader()); err != nil {
		return nil, err
	}
	if err := t.charge(int64(t.line.Len())); err != nil {
		return nil, err
	}
	for {
		line, err := lr.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := t.add(line); err != nil {
			return nil, err
		}
	}
	if err := t.finish(); err != nil {
		return nil, err
	}
	return t, nil
}

func unsupported(format int) error {
	if format < Format {
		return refuse(ReasonFormatUnsupported, fmt.Sprintf("format %d: this build reads format %d only; upgrade the session with upstream first", format, Format))
	}
	return refuse(ReasonFormatUnsupported, fmt.Sprintf("format %d is newer than format %d, the one this build reads", format, Format))
}

func (t *translated) summary(f sessionFile) Session {
	s := Session{File: f.path, ID: t.header.ID, Format: f.format, Upstream: len(t.seqs), Events: len(t.recs), Blobs: len(t.blobs),
		Parent: t.header.Creator}
	if len(t.seqs) != len(t.recs) {
		s.SeqMap = make(map[int64]int64, len(t.seqs))
		for up, g := range t.seqs {
			s.SeqMap[int64(up)] = g
		}
	}
	return s
}

// exportEvent is one event line of the export format sqlite.Store.Import reads.
type exportEvent struct {
	Seq       store.Seq    `json:"seq"`
	Time      int64        `json:"time"`
	Type      string       `json:"type"`
	PV        int          `json:"pv"`
	Ignorable bool         `json:"ignorable,omitempty"`
	Op        event.OpKind `json:"op,omitempty"`
	Start     store.Seq    `json:"start,omitempty"`
	End       store.Seq    `json:"end,omitempty"`
	Sources   []store.Seq  `json:"sources,omitempty"`
	Data      string       `json:"data"`
	Aux       string       `json:"aux,omitempty"`
}

// encodeLine appends v to buf as one JSON line, unescaped as the store's
// exporter writes it, so the working set counts the bytes the store reads.
func encodeLine(buf *bytes.Buffer, v any) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func eventLine(r event.Record) exportEvent {
	return exportEvent{Seq: r.Seq, Time: r.Time, Type: r.Type, PV: r.Version, Ignorable: r.Ignorable, Op: r.Op,
		Start: r.Start, End: r.End, Sources: r.Sources, Data: r.Payload, Aux: r.Cold}
}

type exportHead struct {
	Format    int           `json:"dsh_export"`
	Session   *store.Header `json:"session"`
	Inherited int           `json:"inherited"`
}

func (t *translated) exportHeader() exportHead {
	h := t.header
	return exportHead{sqlite.ExportFormat, &h, 0}
}

// export writes the translated session as an export file: header, one line per
// event, and the trailer with the count and the digest of the lines before it.
func (t *translated) export(w io.Writer) error {
	sum := sha256.New()
	var buf bytes.Buffer
	line := func(v any, hashed bool) error {
		buf.Reset()
		if err := encodeLine(&buf, v); err != nil {
			return err
		}
		if hashed {
			sum.Write(buf.Bytes())
		}
		_, err := w.Write(buf.Bytes())
		return err
	}
	if err := line(t.exportHeader(), true); err != nil {
		return err
	}
	for _, r := range t.recs {
		if err := line(eventLine(r), true); err != nil {
			return err
		}
	}
	type end struct {
		Events int64  `json:"events"`
		SHA256 string `json:"sha256"`
	}
	return line(struct {
		End end `json:"dsh_export_end"`
	}{end{int64(len(t.recs)), hex.EncodeToString(sum.Sum(nil))}}, false)
}
