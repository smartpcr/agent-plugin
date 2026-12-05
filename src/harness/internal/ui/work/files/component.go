// Package files is ui.files (DH-D-UIWORK-8): the Files section of the session
// panel, the files the session's recent turns changed (workspace/changes) and
// the files the model presented (deliver/present), each read from the
// session's own log. A changed turn opens its patch for review; a presented
// file opens a text preview or downloads its stored copy. Each route reads the
// event it names from the session's log, so it serves only what that session
// recorded.
package files

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/deliver/present"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// Name is the component's catalogue name.
const Name = "ui.files"

// SectionOrder places the section after Background jobs (40).
const SectionOrder = 45

// PollEvery is how often an open section asks whether the log moved.
const PollEvery = "5s"

var (
	// ScanEvents is how far back the section reads the session's log.
	ScanEvents = 2000
	// HistoryEvents bounds how far back one Earlier request reads, window by
	// window, past stretches with no file records.
	HistoryEvents = 20 * ScanEvents
	// KeepTurns is how many changed turns the section lists, newest first.
	KeepTurns = 5
	// ShowBytes is the most of a patch or a preview one answer shows.
	ShowBytes int64 = 256 << 10
)

// Deps are the services the views read, each looked up when used.
type Deps struct {
	Sessions    func() (session.Service, bool)
	Blobs       func() (*blob.Store, bool)
	Attachments func() (*attachments.Store, bool)
	// Mask hides the secret store's released values; nil leaves text alone.
	Mask func(string) string
	// Source reads a presented file's path now; without it a card offers only
	// the kept copy.
	Source func() (Source, bool)
	// Sums, when set, keeps the digest of each source by its metadata, so a
	// poll reads a file again only after it changed.
	Sums *Sums
}

// Source is the filesystem seam as the views use it: a stat, and a read that
// records no observation (ops.Service.Peek), since a person looking at a file
// is not the model reading it.
type Source interface {
	Stat(ctx context.Context, c ops.Call, r fs.Ref) (fs.Info, error)
	Peek(ctx context.Context, c ops.Call, r fs.Ref, limit int64) (io.ReadCloser, fs.Info, error)
}

// Sums is the digest of each source read, keyed by its target and metadata.
type Sums struct {
	mu sync.Mutex
	m  map[string]string
}

// maxSums bounds Sums; past it the map starts again.
const maxSums = 512

func (s *Sums) get(k string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok
}

func (s *Sums) put(k, v string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil || len(s.m) >= maxSums {
		s.m = map[string]string{}
	}
	s.m[k] = v
}

// Origin is how a presented file's source compares with what was presented.
type Origin string

// The origins. OriginSame serves the current file; every other one offers
// the kept copy.
const (
	OriginSame    Origin = "same"
	OriginChanged Origin = "changed"
	OriginMissing Origin = "missing"
	OriginNotFile Origin = "not-file"
	// OriginUnknown is a source that could not be read: no seam, or an error.
	OriginUnknown Origin = "unknown"
)

// ref is the presented path as present resolved it: the final link unfollowed.
func ref(f present.File) fs.Ref { return fs.Ref{Path: f.Path, NoFollowFinal: true} }

// origin compares f's source now with its recorded digest. A stat decides a
// missing file, a non-regular one and a size change; otherwise the content is
// read, once per metadata token when Sums is set.
func (d Deps) origin(ctx context.Context, sid session.ID, f present.File) Origin {
	if d.Source == nil {
		return OriginUnknown
	}
	src, ok := d.Source()
	if !ok || src == nil {
		return OriginUnknown
	}
	c := ops.Call{Session: sid}
	in, err := src.Stat(ctx, c, ref(f))
	switch {
	case err != nil:
		return OriginUnknown
	case !in.Exists:
		return OriginMissing
	case in.Type != fs.TypeFile:
		return OriginNotFile
	case in.Size != f.Size:
		return OriginChanged
	}
	key := string(in.Target.Key) + "\x00" + in.Version.Meta
	sum, ok := d.Sums.get(key)
	if !ok || in.Version.Meta == "" {
		rc, got, err := src.Peek(ctx, c, ref(f), f.Size)
		if err != nil {
			if herr.Kind(err) == fs.CodeNotFound {
				return OriginMissing
			}
			if herr.Kind(err) == fs.CodeNotRegularFile {
				return OriginNotFile
			}
			return OriginUnknown
		}
		_ = rc.Close()
		if !got.Version.HasDigest {
			return OriginUnknown
		}
		sum = hex.EncodeToString(got.Version.Digest[:])
		if got.Version.Meta == in.Version.Meta {
			d.Sums.put(key, sum)
		}
	}
	if sum != f.SHA256 {
		return OriginChanged
	}
	return OriginSame
}

// Turn is one workspace/changes event: the turn's files and its patch.
type Turn struct {
	Seq event.Seq
	changes.Payload
}

// HasHunks reports whether the turn's patch can be reviewed.
func (t Turn) HasHunks() bool { _, ok := t.HunksRef(); return ok }

// Presented is one deliver/present event: the files of one present call.
type Presented struct {
	Seq   event.Seq
	Files []present.File
	// Origins is each file's source now, in Files' order.
	Origins []Origin
}

// Origin is file n's source now.
func (p Presented) Origin(n int) Origin {
	if n < len(p.Origins) {
		return p.Origins[n]
	}
	return OriginUnknown
}

// Section is the Files section of the page's session, or, with Before set, a
// page of its earlier records.
type Section struct {
	Session   session.ID
	Turns     []Turn
	Presented []Presented
	// Before is where an earlier page ends (exclusive); zero is the section.
	Before event.Seq
	// Earlier is where the next earlier page ends: records before it were not
	// read or not kept. Zero when the log's start was reached.
	Earlier event.Seq
	// Version fingerprints the log the section was drawn at.
	Version string
}

// Empty reports whether there is nothing to show, now or earlier.
func (s Section) Empty() bool { return len(s.Turns) == 0 && len(s.Presented) == 0 && s.Earlier == 0 }

func (s Section) base() string { return "/sessions/" + url.PathEscape(string(s.Session)) + "/files" }

// Read is files.read with the version the section was drawn at.
func (s Section) Read() string { return s.base() + "/section?since=" + s.Version }

// EarlierLink is files.read of the page before Earlier.
func (s Section) EarlierLink() string { return s.base() + "/section?before=" + seqString(s.Earlier) }

// Review is files.review of the turn recorded at seq.
func (s Section) Review(seq event.Seq) string { return s.base() + "/changes/" + seqString(seq) }

// ReviewFile is files.review of one path of the turn recorded at seq.
func (s Section) ReviewFile(seq event.Seq, path string) string {
	return s.Review(seq) + "?path=" + url.QueryEscape(path)
}

// Preview is files.preview of file n of the presentation at seq.
func (s Section) Preview(seq event.Seq, n int) string {
	return s.base() + "/presented/" + seqString(seq) + "/" + strconv.Itoa(n)
}

// Download is files.download of the current file n of the presentation at seq.
func (s Section) Download(seq event.Seq, n int) string { return s.Preview(seq, n) + "/download" }

// Copy is files.download of the kept copy of file n of the presentation at seq.
func (s Section) Copy(seq event.Seq, n int) string { return s.Download(seq, n) + "?copy=1" }

func seqString(seq event.Seq) string { return strconv.FormatUint(uint64(seq), 10) }

// read calls fn with id's log, held or opened for reading.
func (d Deps) read(ctx context.Context, id session.ID, fn func(session.ReadSession) error) error {
	s, ok := d.Sessions()
	if !ok || s == nil {
		return errors.New("no session service")
	}
	if h, ok := s.Get(id); ok {
		return fn(h)
	}
	r, done, err := s.OpenRead(ctx, id)
	if err != nil {
		return err
	}
	defer done()
	return fn(r)
}

// Load is sid's section from the last ScanEvents events of its log.
func (d Deps) Load(ctx context.Context, sid session.ID) (Section, error) { return d.load(ctx, sid, 0) }

// load reads the records before before (the log's end when zero), newest
// first: one ScanEvents window for the section; for an earlier page, windows
// back until one holds a record or HistoryEvents are read. More than KeepTurns
// changed turns are cut at the oldest kept one, with what precedes it left to
// the next earlier page.
func (d Deps) load(ctx context.Context, sid session.ID, before event.Seq) (Section, error) {
	s := Section{Session: sid, Before: before}
	var n session.Offset
	err := d.read(ctx, sid, func(r session.ReadSession) error {
		n = r.Len()
		end := n
		if before > 0 && session.Offset(before) < end {
			end = session.Offset(before)
		}
		limit := session.Offset(ScanEvents)
		if before > 0 {
			limit = session.Offset(HistoryEvents)
		}
		for read := session.Offset(0); end > 0 && read < limit; {
			at := session.Offset(0)
			if end > session.Offset(ScanEvents) {
				at = end - session.Offset(ScanEvents)
			}
			var turns []Turn
			var shown []Presented
			for next := at; next < end; {
				evs, err := r.Read(ctx, next, 500)
				if err != nil || len(evs) == 0 {
					return err
				}
				for _, ev := range evs {
					if session.Offset(ev.Seq()) >= end {
						break
					}
					switch ev.Type() {
					case changes.ChangesType.Name():
						if p, err := changes.ChangesType.As(ev); err == nil {
							turns = append([]Turn{{Seq: ev.Seq(), Payload: p}}, turns...)
						}
					case present.Type.Name():
						if p, err := present.Type.As(ev); err == nil {
							shown = append([]Presented{{Seq: ev.Seq(), Files: p.Files}}, shown...)
						}
					}
				}
				next = session.Offset(evs[len(evs)-1].Seq()) + 1
			}
			s.Turns, s.Presented = append(s.Turns, turns...), append(s.Presented, shown...)
			read += end - at
			end = at
			if before == 0 || len(s.Turns)+len(s.Presented) > 0 {
				break
			}
		}
		s.Earlier = event.Seq(end)
		return nil
	})
	if len(s.Turns) > KeepTurns {
		cut := s.Turns[KeepTurns-1].Seq
		s.Turns = s.Turns[:KeepTurns]
		s.Presented = slices.DeleteFunc(s.Presented, func(p Presented) bool { return p.Seq < cut })
		s.Earlier = cut
	}
	// The origins are in the version, so an edit outside the session redraws
	// its card at the next poll.
	for i := range s.Presented {
		p := &s.Presented[i]
		p.Origins = make([]Origin, len(p.Files))
		for n, f := range p.Files {
			p.Origins[n] = d.origin(ctx, sid, f)
		}
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%d|%+v|%+v", n, s.Turns, s.Presented)
	s.Version = strconv.FormatUint(h.Sum64(), 36)
	return s, err
}

// errGone is a seq that names no event of the wanted type in the log.
var errGone = errors.New("no such record")

// at is the event of type name recorded at seq in sid's log.
func (d Deps) at(ctx context.Context, sid session.ID, seq event.Seq, name string) (event.Event, error) {
	var found event.Event
	err := d.read(ctx, sid, func(r session.ReadSession) error {
		evs, err := r.Read(ctx, session.Offset(seq), 1)
		if err != nil {
			return err
		}
		if len(evs) == 0 || evs[0].Seq() != seq || evs[0].Type() != name {
			return errGone
		}
		found = evs[0]
		return nil
	})
	return found, err
}

// Text is a patch or a preview as shown: masked and cut at ShowBytes on a
// character boundary, or Binary when it is not text.
type Text struct {
	Title  string
	Body   string
	Cut    bool
	Binary bool
	Link   string
	// Next is the offset after Body when Cut, where the next page starts.
	Next int64
	// More asks for the next page; empty when there is none to ask for.
	More string
}

func (d Deps) text(rd io.Reader) (Text, error) { return d.page(rd, 0, false) }

// page is rd from byte from: at most ShowBytes, ended on a line when lines (a
// patch's pages split between whole lines, so they rejoin to the patch) or
// else on a character, and masked.
func (d Deps) page(rd io.Reader, from int64, lines bool) (Text, error) {
	if from > 0 {
		if _, err := io.CopyN(io.Discard, rd, from); err != nil && !errors.Is(err, io.EOF) {
			return Text{}, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(rd, ShowBytes+1))
	if err != nil {
		return Text{}, err
	}
	t := Text{Cut: int64(len(b)) > ShowBytes}
	if t.Cut {
		b = b[:ShowBytes]
		if i := bytes.LastIndexByte(b, '\n'); lines && i >= 0 {
			b = b[:i+1]
		}
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
			b = b[:len(b)-1]
		}
		t.Next = from + int64(len(b))
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return Text{Binary: true}, nil
	}
	t.Body = string(b)
	if d.Mask != nil {
		t.Body = d.Mask(t.Body)
	}
	return t, nil
}

// PatchOf streams the parts of a unified patch that diff path; "" keeps all.
// It reads the patch a line at a time, so a file whose diff starts past any
// page still pages from its own start.
func PatchOf(patch io.Reader, path string) io.Reader {
	return &pathFilter{br: bufio.NewReaderSize(patch, 64<<10), path: path, keep: path == ""}
}

type pathFilter struct {
	br   *bufio.Reader
	path string
	keep bool
	mid  bool // the last chunk ended inside a line
	buf  []byte
	err  error
}

func (f *pathFilter) Read(p []byte) (int, error) {
	for len(f.buf) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		chunk, err := f.br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			err = nil
		}
		if f.path != "" && !f.mid && bytes.HasPrefix(chunk, []byte("diff --git ")) {
			f.keep = bytes.HasPrefix(chunk, []byte("diff --git a/"+f.path+" b/"))
		}
		f.mid = len(chunk) > 0 && chunk[len(chunk)-1] != '\n'
		if f.keep {
			f.buf = append([]byte(nil), chunk...)
		}
		f.err = err
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	return n, nil
}

// originKeys label a card whose source differs; the same or unknown source has none.
var originKeys = map[Origin]msg.Key{OriginChanged: msg.WorkFilesSourceChanged, OriginMissing: msg.WorkFilesSourceMissing, OriginNotFile: msg.WorkFilesSourceNotFile}

var statusKeys = map[string]msg.Key{"A": msg.WorkFilesAdded, "M": msg.WorkFilesModified, "D": msg.WorkFilesDeleted, "T": msg.WorkFilesTypeChanged}

const templates = `{{define "work/files/section"}}<section class="sp-section work-files" id="files-{{.Session}}" aria-label="{{t "work.files.title"}}"` +
	` hx-get="{{.Read}}" hx-trigger="every ` + PollEvery + `" hx-target="this" hx-swap="outerHTML" data-route="files.read"{{if .Empty}} hidden{{end}}>` +
	`<h3 class="sp-section-title">{{t "work.files.title"}}</h3>{{template "work/files/list" .}}` +
	`<div class="wf-view" id="files-view-{{.Session}}" hx-preserve="true"></div></section>{{end}}` +
	// An earlier page opens in the view, which the section's poll keeps.
	`{{define "work/files/earlier"}}<div class="wf-history" data-before="{{.Before}}">{{template "work/files/list" .}}</div>{{end}}` +
	`{{define "work/files/list"}}` +
	`{{range .Turns}}{{$t := .}}<div class="wf-turn" id="files-turn-{{.Seq}}" data-turn="{{.Turn}}" data-coverage="{{.Coverage}}"><p class="wf-turn-title">{{t "work.files.changed" .Turn (len .Files)}}` +
	`{{if .HasHunks}} <a class="wf-review" href="{{$.Review .Seq}}" hx-get="{{$.Review .Seq}}" hx-target="#files-view-{{$.Session}}" hx-swap="innerHTML">{{t "work.files.review"}}</a>` +
	`{{else if .HunksReason}} <span class="wf-unrecorded">{{t "work.files.unrecorded" .HunksReason}}</span>{{end}}</p>` +
	`<ul class="wf-changed">{{range .Files}}<li class="wf-file" data-status="{{.Status}}" data-source="{{.Source}}"><code>{{.Path}}</code> <span class="wf-status">{{t (status .Status)}}</span>` +
	`{{if not .Binary}} <span class="wf-lines">+{{.Added}} −{{.Deleted}}</span>{{end}}` +
	`{{if and $t.HasHunks (not .Uncompared)}} <a class="wf-review-file" href="{{$.ReviewFile $t.Seq .Path}}" hx-get="{{$.ReviewFile $t.Seq .Path}}" hx-target="#files-view-{{$.Session}}" hx-swap="innerHTML">{{t "work.files.review"}}</a>{{end}}</li>{{end}}</ul></div>{{end}}` +
	`{{if .Presented}}<h4 class="wf-presented-title">{{t "work.files.presented"}}</h4><ul class="wf-cards">{{range .Presented}}{{$p := .}}{{range $i, $f := .Files}}` +
	`{{$o := print ($p.Origin $i)}}<li class="wf-card" id="files-card-{{$p.Seq}}-{{$i}}" data-origin="{{$o}}"><span class="wf-name">{{$f.Name}}</span> <code class="wf-path">{{$f.Path}}</code> <span class="wf-size">{{$f.Size}} B</span>` +
	` <a class="wf-preview" href="{{$.Preview $p.Seq $i}}" hx-get="{{$.Preview $p.Seq $i}}" hx-target="#files-view-{{$.Session}}" hx-swap="innerHTML">{{t "work.files.preview"}}</a>` +
	`{{with origin $o}} <span class="wf-source" role="status">{{t .}}</span>{{end}}` +
	`{{if or (eq $o "same") (eq $o "changed")}} <a class="wf-download" href="{{$.Download $p.Seq $i}}" download="{{$f.Name}}">{{t "work.files.download"}}</a>{{end}}` +
	`{{if ne $o "same"}} <a class="wf-copy" href="{{$.Copy $p.Seq $i}}" download="{{$f.Name}}">{{t "work.files.kept-copy"}}</a>{{end}}</li>{{end}}{{end}}</ul>{{end}}` +
	`{{if .Earlier}}<a class="wf-earlier" href="{{.EarlierLink}}" hx-get="{{.EarlierLink}}" hx-target="#files-view-{{.Session}}" hx-swap="innerHTML">{{t "work.files.earlier"}}</a>{{end}}{{end}}` +
	`{{define "work/files/text"}}<div class="wf-text">{{with .Title}}<p class="wf-text-title"><code>{{.}}</code></p>{{end}}` +
	`{{if .Binary}}<p class="wf-binary">{{t "work.files.no-preview"}}{{with .Link}} <a href="{{.}}">{{t "work.files.download"}}</a>{{end}}</p>` +
	`{{else}}<pre class="wf-body">{{.Body}}</pre>{{if .More}}<a class="wf-more" href="{{.More}}" hx-get="{{.More}}" hx-target="closest .wf-view" hx-swap="innerHTML">{{t "work.files.more"}}</a>{{else if .Cut}}<p class="wf-cut" role="note">{{t "work.files.cut" (show)}}</p>{{end}}{{end}}</div>{{end}}`

var (
	set = template.Must(kit.Template("work/files").Funcs(template.FuncMap{
		"status": func(s string) msg.Key {
			if k, ok := statusKeys[s]; ok {
				return k
			}
			return msg.WorkFilesModified
		},
		"show":   func() int64 { return ShowBytes },
		"origin": func(o string) msg.Key { return originKeys[Origin(o)] },
	}).Parse(templates))
	sectionView = ui.Register[Section]("work/files/section", set)
	earlierView = ui.Register[Section]("work/files/earlier", set)
	textView    = ui.Register[Text]("work/files/text", set)
)

func owner(p ui.Principal) bool { return access.Principal{Kind: p.Kind, ID: p.ID}.IsOwner() }

// Contributions is the section, drawn for the owner on a session page; with
// nothing to show it is a hidden placeholder that still polls, so the first
// change or presentation appears without a reload.
func Contributions(d Deps) []shell.Contribution {
	return []shell.Contribution{{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" || !owner(rq.Principal) {
				return ui.SafeHTML{}, nil
			}
			if s, ok := d.Sessions(); !ok || s == nil {
				return ui.SafeHTML{}, nil
			}
			s, err := d.Load(ctx, session.ID(sc.Session))
			if err != nil {
				return ui.SafeHTML{}, err
			}
			return sectionView.HTML(rq, s)
		}}}
}

func fail(rq *web.Request, log func(string, ...any), err error) web.Response {
	if errors.Is(err, errGone) || herr.Has(err, blob.ReasonNotFound) {
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such file record"}
	}
	if log != nil {
		log("ui/work/files: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

var errNoSessions = &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the session service is not running", RetryAfter: 1}

// Routes are the section's read, a changed turn's patch, and a presented
// file's preview and download; all are the owner's.
func Routes(d Deps, log func(string, ...any)) []web.Route {
	type ready struct {
		sid session.ID
		seq event.Seq
	}
	open := func(rq *web.Request) (ready, web.Response) {
		if !rq.Principal().IsOwner() {
			return ready{}, &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "the files are the owner's"}
		}
		if s, ok := d.Sessions(); !ok || s == nil {
			return ready{}, errNoSessions
		}
		r := ready{sid: session.ID(rq.Session("sid"))}
		if v := rq.Param("seq"); v != "" {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return ready{}, &web.Problem{Status: http.StatusNotFound, Detail: "no such file record"}
			}
			r.seq = event.Seq(n)
		}
		return r, nil
	}
	// file is file n of the presentation recorded at r.seq, opened.
	file := func(rq *web.Request, r ready) (present.File, io.ReadCloser, web.Response) {
		a, ok := d.Attachments()
		if !ok || a == nil {
			return present.File{}, nil, &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the attachment store is not running", RetryAfter: 1}
		}
		ev, err := d.at(rq.Context(), r.sid, r.seq, present.Type.Name())
		if err != nil {
			return present.File{}, nil, fail(rq, log, err)
		}
		p, err := present.Type.As(ev)
		if err != nil {
			return present.File{}, nil, fail(rq, log, err)
		}
		n, err := strconv.Atoi(rq.Param("n"))
		if err != nil || n < 0 || n >= len(p.Files) {
			return present.File{}, nil, fail(rq, log, errGone)
		}
		body, err := a.OpenRef(rq.Context(), p.Files[n].Copy)
		if err != nil {
			return present.File{}, nil, fail(rq, log, err)
		}
		return p.Files[n], body, nil
	}
	rule := access.On(access.Session("sid"))
	item := access.On(access.Session("sid"), access.Opaque("seq"))
	card := access.On(access.Session("sid"), access.Opaque("seq"), access.Opaque("n"))
	return []web.Route{
		{Name: "files.read", Method: http.MethodGet, Pattern: "/sessions/{sid}/files/section", Kind: web.Fragment, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				u := rq.URL()
				if b := u.Query().Get("before"); b != "" {
					n, err := strconv.ParseUint(b, 10, 64)
					if err != nil || n == 0 {
						return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "before is a positive log position"}
					}
					s, err := d.load(rq.Context(), r.sid, event.Seq(n))
					if err != nil {
						return fail(rq, log, err)
					}
					return web.View(earlierView, s)
				}
				s, err := d.Load(rq.Context(), r.sid)
				if err != nil {
					return fail(rq, log, err)
				}
				if u.Query().Get("since") != "" && u.Query().Get("since") == s.Version {
					return web.NoContent()
				}
				return web.View(sectionView, s)
			}},
		{Name: "files.review", Method: http.MethodGet, Pattern: "/sessions/{sid}/files/changes/{seq}", Kind: web.Fragment, Access: item,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				b, ok := d.Blobs()
				if !ok || b == nil {
					return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "no patch store", RetryAfter: 1}
				}
				ev, err := d.at(rq.Context(), r.sid, r.seq, changes.ChangesType.Name())
				if err != nil {
					return fail(rq, log, err)
				}
				p, err := changes.ChangesType.As(ev)
				if err != nil {
					return fail(rq, log, err)
				}
				ref, ok := p.HunksRef()
				if !ok {
					return fail(rq, log, errGone)
				}
				body, err := b.Open(rq.Context(), ref)
				if err != nil {
					return fail(rq, log, err)
				}
				defer body.Close()
				u := rq.URL()
				path := u.Query().Get("path")
				from, err := strconv.ParseInt(u.Query().Get("from"), 10, 64)
				if u.Query().Get("from") == "" {
					from, err = 0, nil
				}
				if err != nil || from < 0 {
					return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "from is a byte offset into the patch"}
				}
				t, err := d.page(PatchOf(body, path), from, true)
				if err != nil {
					return fail(rq, log, err)
				}
				t.Title = path
				if t.Cut {
					q := url.Values{"from": {strconv.FormatInt(t.Next, 10)}}
					if path != "" {
						q.Set("path", path)
					}
					t.More = Section{Session: r.sid}.Review(r.seq) + "?" + q.Encode()
				}
				return web.View(textView, t)
			}},
		{Name: "files.preview", Method: http.MethodGet, Pattern: "/sessions/{sid}/files/presented/{seq}/{n}", Kind: web.Fragment, Access: card,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				f, body, bad := file(rq, r)
				if bad != nil {
					return bad
				}
				defer body.Close()
				t, err := d.text(body)
				if err != nil {
					return fail(rq, log, err)
				}
				t.Title = f.Path
				t.Link = Section{Session: r.sid}.Copy(r.seq, mustAtoi(rq.Param("n")))
				return web.View(textView, t)
			}},
		{Name: "files.download", Method: http.MethodGet, Pattern: "/sessions/{sid}/files/presented/{seq}/{n}/download", Kind: web.Download, Access: card,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				f, body, bad := file(rq, r)
				if bad != nil {
					return bad
				}
				if u := rq.URL(); u.Query().Get("copy") != "" {
					return web.Bytes("application/octet-stream", body, web.CacheControl("no-store"))
				}
				_ = body.Close()
				return d.current(rq, r.sid, f, log)
			}},
	}
}

func mustAtoi(s string) int { n, _ := strconv.Atoi(s); return n }

// current is the download of f's source as it is now: one bounded read through
// the seam, of a regular file only. A missing, non-regular or oversized source
// is refused, pointing at the kept copy.
func (d Deps) current(rq *web.Request, sid session.ID, f present.File, log func(string, ...any)) web.Response {
	var src Source
	if d.Source != nil {
		src, _ = d.Source()
	}
	if src == nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the filesystem is not running; download the kept copy", RetryAfter: 1}
	}
	limit := attachments.DefaultConfig.MaxFileBytes
	rc, in, err := src.Peek(rq.Context(), ops.Call{Session: sid}, ref(f), limit)
	switch {
	case herr.Kind(err) == fs.CodeNotFound:
		return &web.Problem{Status: http.StatusNotFound, Detail: "the source is missing; download the kept copy"}
	case herr.Kind(err) == fs.CodeNotRegularFile:
		return &web.Problem{Status: http.StatusConflict, Detail: "the source is no longer a regular file; download the kept copy"}
	case err != nil:
		return fail(rq, log, err)
	}
	if in.Type != fs.TypeFile || in.Size > limit {
		_ = rc.Close()
		return &web.Problem{Status: http.StatusConflict, Detail: "the source cannot be served; download the kept copy"}
	}
	return web.Bytes("application/octet-stream", rc, web.CacheControl("no-store"))
}

// Component is ui.files: the Files section of the session panel and its
// review, preview and download routes.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	d := Deps{
		Sessions: func() (session.Service, bool) { return session.Key.Lookup(ctx) },
		Blobs: func() (*blob.Store, bool) {
			if r, ok := changes.Key.Lookup(ctx); ok && r != nil && r.Blobs != nil {
				return r.Blobs, true
			}
			return nil, false
		},
		Attachments: func() (*attachments.Store, bool) { return attachments.Key.Lookup(ctx) },
		Source: func() (Source, bool) {
			if o, ok := ops.Key.Lookup(ctx); ok && o != nil {
				return o, true
			}
			return nil, false
		},
		Sums: &Sums{},
		Mask: func(s string) string {
			if st, ok := secret.Key.Lookup(ctx); ok && st != nil {
				return st.MaskString(s)
			}
			return s
		},
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := work.Contribute(ctx, sh, Contributions(d)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(d, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
