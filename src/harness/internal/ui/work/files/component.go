// Package files is ui.files (DH-D-UIWORK-8): the Files section of the session
// panel, the files the session's recent turns changed (workspace/changes) and
// the files the model presented (deliver/present), each read from the
// session's own log. A changed turn opens its patch for review; a presented
// file opens a text preview or downloads its stored copy. Each route reads the
// event it names from the session's log, so it serves only what that session
// recorded.
package files

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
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
}

// Section is the Files section of the page's session.
type Section struct {
	Session   session.ID
	Turns     []Turn
	Presented []Presented
	// Version fingerprints the log the section was drawn at.
	Version string
}

// Empty reports whether there is nothing to show.
func (s Section) Empty() bool { return len(s.Turns) == 0 && len(s.Presented) == 0 }

func (s Section) base() string { return "/sessions/" + url.PathEscape(string(s.Session)) + "/files" }

// Read is files.read with the version the section was drawn at.
func (s Section) Read() string { return s.base() + "?since=" + s.Version }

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

// Download is files.download of file n of the presentation at seq.
func (s Section) Download(seq event.Seq, n int) string { return s.Preview(seq, n) + "/download" }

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
func (d Deps) Load(ctx context.Context, sid session.ID) (Section, error) {
	s := Section{Session: sid}
	var n session.Offset
	err := d.read(ctx, sid, func(r session.ReadSession) error {
		n = r.Len()
		at := session.Offset(0)
		if n > session.Offset(ScanEvents) {
			at = n - session.Offset(ScanEvents)
		}
		for at < n {
			evs, err := r.Read(ctx, at, 500)
			if err != nil || len(evs) == 0 {
				return err
			}
			for _, ev := range evs {
				switch ev.Type() {
				case changes.ChangesType.Name():
					if p, err := changes.ChangesType.As(ev); err == nil {
						s.Turns = append([]Turn{{Seq: ev.Seq(), Payload: p}}, s.Turns...)
					}
				case present.Type.Name():
					if p, err := present.Type.As(ev); err == nil {
						s.Presented = append([]Presented{{Seq: ev.Seq(), Files: p.Files}}, s.Presented...)
					}
				}
			}
			at = session.Offset(evs[len(evs)-1].Seq()) + 1
		}
		return nil
	})
	if len(s.Turns) > KeepTurns {
		s.Turns = s.Turns[:KeepTurns]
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
}

func (d Deps) text(rd io.Reader) (Text, error) {
	b, err := io.ReadAll(io.LimitReader(rd, ShowBytes+1))
	if err != nil {
		return Text{}, err
	}
	t := Text{Cut: int64(len(b)) > ShowBytes}
	if t.Cut {
		b = b[:ShowBytes]
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
			b = b[:len(b)-1]
		}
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

// PatchOf keeps the part of a unified patch that diffs path; "" keeps all.
func PatchOf(patch, path string) string {
	if path == "" {
		return patch
	}
	var out strings.Builder
	for _, part := range strings.SplitAfter("\n"+patch, "\ndiff --git ") {
		body := strings.TrimSuffix(part, "\ndiff --git ")
		if head, _, _ := strings.Cut(body, "\n"); strings.HasPrefix(head, "a/"+path+" b/") {
			out.WriteString("diff --git " + body + "\n")
		}
	}
	return out.String()
}

var statusKeys = map[string]msg.Key{"A": msg.WorkFilesAdded, "M": msg.WorkFilesModified, "D": msg.WorkFilesDeleted, "T": msg.WorkFilesTypeChanged}

const templates = `{{define "work/files/section"}}<section class="sp-section work-files" id="files-{{.Session}}" aria-label="{{t "work.files.title"}}"` +
	` hx-get="{{.Read}}" hx-trigger="every ` + PollEvery + `" hx-target="this" hx-swap="outerHTML" data-route="files.read"{{if .Empty}} hidden{{end}}>` +
	`<h3 class="sp-section-title">{{t "work.files.title"}}</h3>` +
	`{{range .Turns}}{{$t := .}}<div class="wf-turn" id="files-turn-{{.Seq}}" data-turn="{{.Turn}}" data-coverage="{{.Coverage}}"><p class="wf-turn-title">{{t "work.files.changed" .Turn (len .Files)}}` +
	`{{if .HasHunks}} <a class="wf-review" href="{{$.Review .Seq}}" hx-get="{{$.Review .Seq}}" hx-target="#files-view-{{$.Session}}" hx-swap="innerHTML">{{t "work.files.review"}}</a>` +
	`{{else if .HunksReason}} <span class="wf-unrecorded">{{t "work.files.unrecorded" .HunksReason}}</span>{{end}}</p>` +
	`<ul class="wf-changed">{{range .Files}}<li class="wf-file" data-status="{{.Status}}" data-source="{{.Source}}"><code>{{.Path}}</code> <span class="wf-status">{{t (status .Status)}}</span>` +
	`{{if not .Binary}} <span class="wf-lines">+{{.Added}} −{{.Deleted}}</span>{{end}}` +
	`{{if and $t.HasHunks (not .Uncompared)}} <a class="wf-review-file" href="{{$.ReviewFile $t.Seq .Path}}" hx-get="{{$.ReviewFile $t.Seq .Path}}" hx-target="#files-view-{{$.Session}}" hx-swap="innerHTML">{{t "work.files.review"}}</a>{{end}}</li>{{end}}</ul></div>{{end}}` +
	`{{if .Presented}}<h4 class="wf-presented-title">{{t "work.files.presented"}}</h4><ul class="wf-cards">{{range .Presented}}{{$p := .}}{{range $i, $f := .Files}}` +
	`<li class="wf-card" id="files-card-{{$p.Seq}}-{{$i}}"><span class="wf-name">{{$f.Name}}</span> <code class="wf-path">{{$f.Path}}</code> <span class="wf-size">{{$f.Size}} B</span>` +
	` <a class="wf-preview" href="{{$.Preview $p.Seq $i}}" hx-get="{{$.Preview $p.Seq $i}}" hx-target="#files-view-{{$.Session}}" hx-swap="innerHTML">{{t "work.files.preview"}}</a>` +
	` <a class="wf-download" href="{{$.Download $p.Seq $i}}" download="{{$f.Name}}">{{t "work.files.download"}}</a></li>{{end}}{{end}}</ul>{{end}}` +
	`<div class="wf-view" id="files-view-{{.Session}}" hx-preserve="true"></div></section>{{end}}` +
	`{{define "work/files/text"}}<div class="wf-text">{{with .Title}}<p class="wf-text-title"><code>{{.}}</code></p>{{end}}` +
	`{{if .Binary}}<p class="wf-binary">{{t "work.files.no-preview"}}{{with .Link}} <a href="{{.}}">{{t "work.files.download"}}</a>{{end}}</p>` +
	`{{else}}<pre class="wf-body">{{.Body}}</pre>{{if .Cut}}<p class="wf-cut" role="note">{{t "work.files.cut" (show)}}</p>{{end}}{{end}}</div>{{end}}`

var (
	set = template.Must(kit.Template("work/files").Funcs(template.FuncMap{
		"status": func(s string) msg.Key {
			if k, ok := statusKeys[s]; ok {
				return k
			}
			return msg.WorkFilesModified
		},
		"show": func() int64 { return ShowBytes },
	}).Parse(templates))
	sectionView = ui.Register[Section]("work/files/section", set)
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
		{Name: "files.read", Method: http.MethodGet, Pattern: "/sessions/{sid}/files", Kind: web.Fragment, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				s, err := d.Load(rq.Context(), r.sid)
				if err != nil {
					return fail(rq, log, err)
				}
				if u := rq.URL(); u.Query().Get("since") != "" && u.Query().Get("since") == s.Version {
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
				t, err := d.text(body)
				if err != nil {
					return fail(rq, log, err)
				}
				t.Body, t.Title = PatchOf(t.Body, path), path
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
				t.Link = Section{Session: r.sid}.Download(r.seq, mustAtoi(rq.Param("n")))
				return web.View(textView, t)
			}},
		{Name: "files.download", Method: http.MethodGet, Pattern: "/sessions/{sid}/files/presented/{seq}/{n}/download", Kind: web.Download, Access: card,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				_, body, bad := file(rq, r)
				if bad != nil {
					return bad
				}
				return web.Bytes("application/octet-stream", body, web.CacheControl("no-store"))
			}},
	}
}

func mustAtoi(s string) int { n, _ := strconv.Atoi(s); return n }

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
