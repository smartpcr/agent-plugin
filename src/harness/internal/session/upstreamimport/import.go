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
	Refusals []Refusal `json:"refusals"`
}

// Target is the store the sessions are written to: the export importer, which
// writes one session in one transaction.
type Target interface {
	Import(ctx context.Context, r io.Reader, o sqlite.ImportOptions) (store.Header, error)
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
	return p, nil
}

// Run imports the sessions of p, each one's attachments first and then its
// events in one transaction (INV-M5-4). A file that changed since the scan so
// that it is now refused is added to the refusals and skipped. It stops at the
// first write the target refuses, returning what it imported before it.
func Run(ctx context.Context, p Plan, reg *event.Registry, blobs *blob.Store, dst Target) (Result, error) {
	res := Result{Imported: []Session{}, Refusals: append([]Refusal{}, p.Refusals...)}
	for _, s := range p.Sessions {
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
		var buf bytes.Buffer
		if err := tr.export(&buf); err != nil {
			return res, err
		}
		if _, err := dst.Import(ctx, &buf, sqlite.ImportOptions{}); err != nil {
			return res, fmt.Errorf("import %s: %w", s.File, err)
		}
		res.Imported = append(res.Imported, tr.summary(f))
	}
	return res, nil
}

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
	t := &translated{header: sh, translator: translator{root: root, reg: reg, seen: map[string]bool{}}}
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
	s := Session{File: f.path, ID: t.header.ID, Format: f.format, Upstream: len(t.seqs), Events: len(t.recs), Blobs: len(t.blobs)}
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

// export writes the translated session as an export file: header, one line per
// event, and the trailer with the count and the digest of the lines before it.
func (t *translated) export(w io.Writer) error {
	sum := sha256.New()
	line := func(v any, hashed bool) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		if hashed {
			sum.Write(b)
		}
		_, err = w.Write(b)
		return err
	}
	h := t.header
	if err := line(struct {
		Format    int           `json:"dsh_export"`
		Session   *store.Header `json:"session"`
		Inherited int           `json:"inherited"`
	}{sqlite.ExportFormat, &h, 0}, true); err != nil {
		return err
	}
	for _, r := range t.recs {
		if err := line(exportEvent{Seq: r.Seq, Time: r.Time, Type: r.Type, PV: r.Version, Ignorable: r.Ignorable, Op: r.Op,
			Start: r.Start, End: r.End, Sources: r.Sources, Data: r.Payload, Aux: r.Cold}, true); err != nil {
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
