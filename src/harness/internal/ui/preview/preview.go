// Package preview is the document preview of a session's workspace files
// (DH-D-UISIDE-6, C154, ui-sidebar-workspace.md §6.2 "Preview"): one renderer
// per kind picked by extension, each drawn on the host. Text pages come from
// host/wsfiles under the same per-session fence as the 40.3 file routes;
// images and PDFs load their bytes from the file.download route; spreadsheets
// (CSV, TSV, XLSX) are tables read on the host; office documents are converted
// to PDF by the office service (C142) and, when no usable LibreOffice is
// installed, the body says so with the service's reason and nothing else is
// tried (DH-ADR-20).
package preview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// The routes: the preview fragment of one file, and the PDF the office
// service made of an office document.
const (
	RouteShow = "preview.show"
	RoutePDF  = "preview.pdf"
)

// Kind is how a file is shown.
type Kind string

// The kinds, picked by extension (KindOf); a file of no known extension is text.
const (
	KindText     Kind = "text"
	KindMarkdown Kind = "markdown"
	KindImage    Kind = "image"
	KindPDF      Kind = "pdf"
	KindSheet    Kind = "sheet"
	KindOffice   Kind = "office"
)

// Kinds are every kind.
var Kinds = []Kind{KindText, KindMarkdown, KindImage, KindPDF, KindSheet, KindOffice}

var byExt = map[string]Kind{
	".md": KindMarkdown, ".markdown": KindMarkdown,
	".png": KindImage, ".jpg": KindImage, ".jpeg": KindImage, ".gif": KindImage,
	".webp": KindImage, ".bmp": KindImage, ".ico": KindImage, ".svg": KindImage,
	".pdf": KindPDF,
	".csv": KindSheet, ".tsv": KindSheet, ".xlsx": KindSheet,
	".docx": KindOffice, ".doc": KindOffice, ".odt": KindOffice, ".rtf": KindOffice,
	".pptx": KindOffice, ".ppt": KindOffice, ".odp": KindOffice,
	".xls": KindOffice, ".ods": KindOffice,
}

func slashed(p string) string { return strings.ReplaceAll(p, "\\", "/") }

func ext(p string) string { return strings.ToLower(path.Ext(slashed(p))) }

// KindOf is the kind a file named name is shown as; text when its extension
// names none.
func KindOf(name string) Kind {
	if k, ok := byExt[ext(name)]; ok {
		return k
	}
	return KindText
}

// Limits bound a preview; a zero field takes its default.
type Limits struct {
	// MarkdownMaxBytes: a larger Markdown file is shown as text.
	MarkdownMaxBytes int64
	// SheetMaxBytes: a larger spreadsheet is "too large" before it is parsed.
	SheetMaxBytes int64
	// SheetMaxCells: a sheet stops being read at this many cells.
	SheetMaxCells int
	// PageRows is the most rows one sheet draws.
	PageRows int
}

func (l Limits) withDefaults() Limits {
	if l.MarkdownMaxBytes <= 0 {
		l.MarkdownMaxBytes = 1 << 20
	}
	if l.SheetMaxBytes <= 0 {
		l.SheetMaxBytes = 8 << 20
	}
	if l.SheetMaxCells <= 0 {
		l.SheetMaxCells = 50_000
	}
	if l.PageRows <= 0 {
		l.PageRows = 200
	}
	return l
}

// Deps are what the routes read on each request.
type Deps struct {
	// Files is the file reader; false answers 503.
	Files func() (*wsfiles.Service, bool)
	// Dir is the working directory of a session; an error answers 404.
	Dir func(session.ID) (string, error)
	// Office is the office service; false reads as no LibreOffice.
	Office func() (office.Service, bool)
	Limits Limits
	// Beside, optional, is the path side.open posts to for a session (ui/side):
	// a file row of the browser then opens the file in a side tab. An empty
	// path draws no such control.
	Beside func(sid string) string
	// OpenIn, optional, is the address of the session's "Open in" items for who,
	// drawn in the file browser's header; "" draws none (entries.OpenInSlot).
	OpenIn func(who ui.Principal, sid string) string
	// Log reports a failure answered 500.
	Log func(format string, args ...any)
}

// Routes are preview.show, preview.pdf and the file browser's (files.go), all
// on the session; looking at a file never wakes the session.
func Routes(d Deps) []web.Route {
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	d.Limits = d.Limits.withDefaults()
	sid := access.On(access.Session("sid"))
	return append([]web.Route{
		{Name: RouteShow, Method: http.MethodGet, Pattern: "/sessions/{sid}/preview", Kind: web.Fragment, Access: sid, Handle: d.show},
		{Name: RoutePDF, Method: http.MethodGet, Pattern: "/sessions/{sid}/preview/pdf", Kind: web.Download, Access: sid, Handle: d.pdf},
	}, fileRoutes(d)...)
}

type (
	pageData struct {
		Kind     Kind
		Name     string
		Download string
		Text     *textBody
		Markdown ui.SafeHTML
		Image    string
		OOB      bool
		PDF      string
		Sheet    *sheetBody
		Office   *officeBody
		Message  msg.Key
	}
	textBody struct {
		From  int
		Lines []wsfiles.Line
		More  string
	}
	officeBody struct {
		Reason, Code string
	}
)

var views = template.Must(kit.Template("preview").Parse(
	`{{define "preview/page"}}<section class="pv" id="pv" data-kind="{{.Kind}}"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`<header class="pv-head"><h2 class="pv-title">{{.Name}}</h2><a class="pv-download" id="pv-download" href="{{.Download}}" download>{{t "preview.download"}}</a>` +
		`<p class="pv-changed" id="pv-changed" role="status" hidden></p></header>` +
		`<div class="pv-body">` +
		`{{with .Message}}<p class="pv-message" role="status">{{t .}}</p>{{end}}` +
		`{{with .Text}}<ol class="pv-lines" start="{{.From}}">{{range .Lines}}<li value="{{.N}}"{{if .Cut}} data-cut{{end}}>{{.Text}}</li>{{end}}</ol>` +
		`{{with .More}}<a class="pv-more" id="pv-more" href="{{.}}" hx-get="{{.}}" hx-target="#pv" hx-swap="outerHTML">{{t "preview.more"}}</a>{{end}}{{end}}` +
		`{{if not .Markdown.IsZero}}<div class="pv-markdown">{{.Markdown.HTML}}</div>{{end}}` +
		`{{with .Image}}<img class="pv-image" src="{{.}}" alt="{{$.Name}}">{{end}}` +
		`{{with .PDF}}<dsh-pdf class="pv-pdf" src="{{.}}"><a href="{{.}}" download>{{t "preview.pdf.open"}}</a></dsh-pdf>{{end}}` +
		`{{with .Sheet}}{{template "preview/sheet" .}}{{end}}` +
		`{{with .Office}}<div class="pv-unavailable" role="status" data-reason="{{.Code}}"><p>{{t "preview.office.unavailable"}}</p>` +
		`{{with .Reason}}<p class="pv-reason">LibreOffice {{.}}</p>{{end}}<p class="pv-code">{{.Code}}</p></div>{{end}}` +
		`</div></section>{{end}}` +
		`{{define "preview/sheet"}}{{if gt (len .Sheets) 1}}<nav class="pv-sheets" aria-label="{{t "preview.sheets"}}">` +
		`{{range .Sheets}}<a id="{{.ID}}" href="{{.Href}}" hx-get="{{.Href}}" hx-target="#pv" hx-swap="outerHTML"{{if .Current}} aria-current="page"{{end}}>{{.Name}}</a>{{end}}</nav>{{end}}` +
		`<table class="pv-sheet"><tbody>{{range .Rows}}<tr>{{range .}}<td{{with .Formula}} title="={{.}}"{{end}}>{{.Value}}</td>{{end}}</tr>{{end}}</tbody></table>` +
		`{{if .Cut}}<p class="pv-cut" role="status">{{t "preview.sheet.cut" .Shown}}</p>{{end}}{{end}}` +
		`{{define "preview/changed"}}<p class="pv-changed" id="pv-changed" role="status" hx-swap-oob="true"` +
		`{{with .Problem}} data-problem="{{.}}"{{end}}{{if .Stale}} data-stale="true"{{end}}>` +
		`{{if .Stale}}{{t "preview.stale"}}{{else}}{{t "preview.changed"}}{{end}} ` +
		`<a class="pv-reload" id="pv-reload" href="{{.Reload}}" hx-get="{{.Reload}}" hx-target="#pv" hx-swap="outerHTML">{{t "preview.reload"}}</a></p>{{end}}`))

var (
	pageView    = ui.Register[pageData]("preview/page", views)
	changedView = ui.Register[changedData]("preview/changed", views)
)

func q(rq *web.Request, name string) string { u := rq.URL(); return u.Query().Get(name) }

// href is the address at p with the query v.
func href(p string, v url.Values) string {
	if len(v) == 0 {
		return p
	}
	return p + "?" + v.Encode()
}

// open is the file reader and the session's directory, fenced as the 40.3
// routes fence them: the owner's named reads follow the filesystem backend's
// read authority, any other principal reads only inside the directory.
func (d Deps) open(rq *web.Request) (*wsfiles.Service, string, web.Response) {
	var svc *wsfiles.Service
	if d.Files != nil {
		svc, _ = d.Files()
	}
	if svc == nil || d.Dir == nil {
		return nil, "", &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the file reader is not running", RetryAfter: 1}
	}
	root, err := d.Dir(session.ID(rq.Session("sid")))
	if err != nil || root == "" {
		return nil, "", &web.Problem{Status: http.StatusNotFound, Detail: "the session has no working directory now"}
	}
	if rq.Principal().IsOwner() {
		svc = svc.Outside()
	}
	return svc, root, nil
}

// stat is p's info, refused unless p names a regular file.
func (d Deps) stat(rq *web.Request, svc *wsfiles.Service, root, p string) (fs.Info, web.Response) {
	if p == "" {
		return fs.Info{}, &web.Problem{Status: http.StatusBadRequest, Detail: "path names the file to preview"}
	}
	info, err := svc.Stat(rq.Context(), root, p)
	if err == nil && info.Type != fs.TypeFile {
		err = herr.Newf(fs.CodeNotRegularFile, "%s is not a file", p)
	}
	if err != nil {
		return fs.Info{}, d.fail(rq, err)
	}
	return info, nil
}

func (d Deps) show(rq *web.Request) web.Response {
	svc, root, bad := d.open(rq)
	if bad != nil {
		return bad
	}
	sid, p := rq.Session("sid"), q(rq, "path")
	line, bad := number(q(rq, "line"), 1)
	if bad != nil {
		return bad
	}
	col, bad := number(q(rq, "col"), 0)
	if bad != nil {
		return bad
	}
	sheet, bad := number(q(rq, "sheet"), 0)
	if bad != nil {
		return bad
	}
	kind := KindOf(p)
	if as := Kind(q(rq, "as")); as != "" {
		if !slices.Contains(Kinds, as) {
			return &web.Problem{Status: http.StatusBadRequest, Detail: "as names no preview kind"}
		}
		kind = as
	}
	if p == "" {
		return &web.Problem{Status: http.StatusBadRequest, Detail: "path names the file to preview"}
	}
	pg, err := d.page(rq.Context(), rq.Env(), svc, root, sid, view{path: p, kind: kind, line: line, col: col, sheet: sheet})
	if err != nil {
		return d.fail(rq, err)
	}
	// The tab's stream redraws the preview, or offers to, when the file
	// changes (live.go); a request with no tab still gets its answer.
	key := ""
	if watchable(p) {
		key = InterestKeyAt(session.ID(sid), kind, p, line, col)
	}
	retarget(rq.Tab(), key)
	return web.View(pageView, pg)
}

// view is what one preview shows: the file, its kind, where a text page
// starts and which worksheet. nearest starts a text page that no longer
// reaches its line at the file's last line instead (a live redraw).
type view struct {
	path             string
	kind             Kind
	line, col, sheet int
	nearest          bool
}

// page is the preview of v in session sid, read from root through svc.
func (d Deps) page(ctx context.Context, env ui.Req, svc *wsfiles.Service, root, sid string, v view) (pageData, error) {
	p, kind := v.path, v.kind
	info, err := svc.Stat(ctx, root, p)
	if err == nil && info.Type != fs.TypeFile {
		err = herr.Newf(fs.CodeNotRegularFile, "%s is not a file", p)
	}
	if err != nil {
		return pageData{}, err
	}
	sp := "/sessions/" + url.PathEscape(sid)
	pg := pageData{Kind: kind, Name: path.Base(slashed(p)),
		Download: href("/api/files/"+url.PathEscape(sid)+"/download", url.Values{"path": {p}})}
	switch kind {
	case KindImage:
		// The version in the address makes a redrawn image load the new bytes.
		pg.Image = href("/api/files/"+url.PathEscape(sid)+"/download", url.Values{"path": {p}, "v": {stamp(info.Version)}})
	case KindPDF:
		pg.PDF = pg.Download
	case KindOffice:
		if pg.Office = d.unavailable(ctx); pg.Office == nil {
			pg.PDF = href(sp+"/preview/pdf", url.Values{"path": {p}})
		}
	case KindSheet:
		body, key, err := d.sheet(ctx, svc, root, p, v.sheet, func(i int) string {
			return href(sp+"/preview", url.Values{"path": {p}, "sheet": {strconv.Itoa(i)}})
		})
		if err != nil {
			return pageData{}, err
		}
		pg.Sheet, pg.Message = body, key
	case KindMarkdown:
		if info.Size <= d.Limits.MarkdownMaxBytes {
			if src, ok := d.whole(ctx, svc, root, p); ok {
				pg.Markdown = render.Markdown(env, src)
				break
			}
		}
		// Too large for one render, or not text: the source, paged as text.
		pg.Kind = KindText
		fallthrough
	default:
		t, err := svc.Text(ctx, root, p, max(v.line, 1), v.col)
		// An emptied file has no last line, so its page starts at the top. A
		// file is also empty for a moment while a writer truncates and
		// rewrites it, and a poll can read it then.
		if err == nil && v.nearest && len(t.Lines) == 0 && t.From > max(t.Total, 1) {
			t, err = svc.Text(ctx, root, p, max(t.Total, 1), 0)
		}
		switch {
		case herr.Has(err, fs.CodeNotText):
			pg.Message = msg.PreviewNotText
		case err != nil:
			return pageData{}, err
		default:
			pg.Text = &textBody{From: t.From, Lines: t.Lines}
			if t.More {
				v := url.Values{"path": {p}, "line": {strconv.Itoa(t.NextLine)}, "as": {string(KindText)}}
				if t.NextCol > 0 {
					v.Set("col", strconv.Itoa(t.NextCol))
				}
				pg.Text.More = href(sp+"/preview", v)
			}
		}
	}
	return pg, nil
}

// stamp is a short token of version v for a cache-busting address.
func stamp(v fs.Version) string {
	sum := sha256.Sum256(append([]byte(v.Meta), v.Digest[:]...))
	return hex.EncodeToString(sum[:6])
}

// whole is the file p read in one piece as UTF-8 text without NUL bytes;
// false when it cannot be read whole or is not text.
func (d Deps) whole(ctx context.Context, svc *wsfiles.Service, root, p string) (string, bool) {
	dl, err := svc.Open(ctx, root, p)
	if err != nil || dl.Changed || int64(dl.Body.Len()) > d.Limits.MarkdownMaxBytes {
		return "", false
	}
	b := make([]byte, dl.Body.Len())
	if _, err := io.ReadFull(dl.Body, b); err != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", false
	}
	return string(b), true
}

// office is the loaded office service, nil when none is.
func (d Deps) office() office.Service {
	if d.Office == nil {
		return nil
	}
	svc, _ := d.Office()
	return svc
}

// unavailable is the panel drawn while the office service cannot convert;
// nil when it can. It asks the current status: the engine starts nothing at
// boot, so before its first probe its status is only "not looked for yet".
func (d Deps) unavailable(ctx context.Context) *officeBody {
	svc := d.office()
	if svc == nil {
		return &officeBody{Code: string(office.ReasonUnavailable), Reason: "is not loaded in this build"}
	}
	if st := svc.Current(ctx); !st.Available() {
		return &officeBody{Code: string(office.ReasonUnavailable), Reason: st.Reason}
	}
	return nil
}

// pdf answers the PDF the office service made of an office document; while
// no usable LibreOffice is installed it is a 503 office/unavailable with the
// service's reason.
func (d Deps) pdf(rq *web.Request) web.Response {
	svc, root, bad := d.open(rq)
	if bad != nil {
		return bad
	}
	p := q(rq, "path")
	if KindOf(p) != KindOffice {
		return &web.Problem{Status: http.StatusBadRequest, Detail: "path names no office document"}
	}
	if u := d.unavailable(rq.Context()); u != nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, Reason: u.Code, Detail: "LibreOffice " + u.Reason, RetryAfter: 60}
	}
	info, bad := d.stat(rq, svc, root, p)
	if bad != nil {
		return bad
	}
	key := p
	if !path.IsAbs(slashed(p)) {
		key = slashed(root) + "/" + slashed(p)
	}
	src := office.Source{Key: key, Ext: office.Format(strings.TrimPrefix(ext(p), ".")), Size: info.Size, Version: info.Version,
		Open: func(ctx context.Context) (io.ReadCloser, fs.Version, error) {
			dl, err := svc.Open(ctx, root, p)
			if err != nil {
				return nil, fs.Version{}, err
			}
			if dl.Changed {
				return nil, fs.Version{}, herr.Newf(office.ReasonSourceChanged, "%s changed while it was read", p)
			}
			// The version of the bytes read, not the one resolved by the Stat
			// above: the service compares the two and refuses a replaced file
			// rather than caching new bytes under the old version.
			return io.NopCloser(dl.Body), dl.Version, nil
		}}
	res, err := d.office().PDF(rq.Context(), src)
	if err != nil {
		return d.fail(rq, err)
	}
	defer res.Release()
	rc, err := res.Open()
	if err != nil {
		return d.fail(rq, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return d.fail(rq, err)
	}
	return web.Bytes("application/pdf", bytes.NewReader(data), web.CacheControl("no-store"))
}

func number(s string, least int) (int, web.Response) {
	if s == "" {
		return least, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < least {
		return 0, &web.Problem{Status: http.StatusBadRequest, Detail: "line, col and sheet are whole numbers in range"}
	}
	return n, nil
}

func (d Deps) fail(rq *web.Request, err error) web.Response {
	k := herr.Kind(err)
	switch k {
	case fs.CodeInvalidPath:
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Reason: string(k), Detail: "the path is not one this reader may name"}
	case fs.CodeNotFound, fs.CodeNotDirectory:
		return &web.Problem{Status: http.StatusNotFound, Reason: string(k), Detail: "no such file or directory"}
	case fs.CodeNotRegularFile, fs.CodeNotText:
		return &web.Problem{Status: http.StatusUnprocessableEntity, Reason: string(k), Detail: "not a regular file"}
	case fs.CodeTooLarge, office.ReasonInputTooLarge, office.ReasonOutputTooLarge:
		return &web.Problem{Status: http.StatusRequestEntityTooLarge, Reason: string(k), Detail: "the file is over the preview bound"}
	case fs.CodePermission, fs.CodeSandboxDenied:
		return &web.Problem{Status: http.StatusForbidden, Reason: string(k), Detail: "the session cannot read it"}
	case office.ReasonUnavailable, office.ReasonBusy:
		return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(k), RetryAfter: 5}
	case office.ReasonInvalidDocument, office.ReasonUnsupportedFormat, office.ReasonSourceChanged, reasonBadSheet:
		return &web.Problem{Status: http.StatusUnprocessableEntity, Reason: string(k), Detail: "the document cannot be previewed"}
	case office.ReasonTimeout:
		return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(k), Detail: "the conversion timed out", RetryAfter: 5}
	}
	d.Log("ui/preview: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
