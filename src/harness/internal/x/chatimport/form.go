package chatimport

import (
	"context"
	"errors"
	"html/template"
	"io"
	"net/http"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	// Path is the import page; the form posts to it.
	Path = "/x/chat-import"
	// navOrder places the entry after the chooser (10) and the schedules (20).
	navOrder = 30
	// uploadTime is how long an upload may take; the import itself has no limit.
	uploadTime = 30 * time.Minute
	// formRoom is what the body may hold beside the file.
	formRoom = 64 << 10
	// maxWorkspaceID bounds the workspace field.
	maxWorkspaceID = 256
)

// errBadForm is a form whose fields are not the page's: the workspace, then the
// file, then nothing.
var errBadForm = errors.New("the form is not the import form")

// registry is what the form needs of the workspace registry.
type registry interface {
	Get(ctx context.Context, id string) (workspace.Workspace, error)
	List(ctx context.Context) ([]workspace.Workspace, error)
}

// uploadForm is the owner's import page.
type uploadForm struct {
	ops        *operations
	workspaces registry
	log        func(format string, args ...any)
	// source, when set, sees the file part's reader (tests count its reads).
	source func(io.Reader) io.Reader
}

// routes are the page with its status region, which polls it, and the upload.
func (f *uploadForm) routes() []web.Route {
	limits := web.Limits{MaxFormBytes: f.ops.im.Limits().MaxArchiveBytes + formRoom, HandlerTimeout: uploadTime}
	return []web.Route{
		{Name: "chatimport.status", Method: http.MethodGet, Pattern: Path, Kind: web.Page, Access: access.Owner(), Handle: f.show},
		{Name: "chatimport.upload", Method: http.MethodPost, Pattern: Path, Kind: web.Upload, Access: access.Owner(), Limits: limits, Handle: f.upload},
	}
}

func (f *uploadForm) show(rq *web.Request) web.Response {
	list, err := f.workspaces.List(rq.Context())
	if err != nil {
		return f.refuse(err)
	}
	p := page{Token: rq.Env().FormToken, Workspaces: list, Run: f.run()}
	return web.PageView(pageView, p, ui.Page{Title: rq.Env().T(msg.ChatImportTitle)})
}

// upload stores the file and starts its import, which outlives the request. The
// start comes last: after it the answer can no longer become a refusal.
func (f *uploadForm) upload(rq *web.Request) web.Response {
	u, err := f.ops.begin()
	if err != nil {
		return f.refuse(err)
	}
	defer u.abandon()
	var opts Options
	var refusal error
	if p := rq.ReadBody(func() (err error) {
		opts, refusal, err = f.read(rq, u)
		return err
	}); p != nil {
		return p
	}
	if refusal == nil {
		refusal = u.start(opts)
	}
	if refusal != nil {
		return f.refuse(refusal)
	}
	if rq.Header("HX-Request") == "true" {
		return web.View(statusView, f.run())
	}
	return web.Go(Path)
}

// read reads the form and stores its file. A refusal is a reason of its own; err
// is a body that cannot be read.
func (f *uploadForm) read(rq *web.Request, u *upload) (opts Options, refusal, err error) {
	// The pipeline has checked the token. It takes the form's own field only when
	// no header brought one, and the page's script sends both.
	tokenLeft := rq.Header(web.HeaderToken) != ""
	for first := true; ; first = false {
		part, err := rq.Multipart().NextPart()
		// Exactly io.EOF: a form that breaks off ends with another error, which can
		// wrap it.
		if err == io.EOF {
			if u.file == nil {
				return opts, errBadForm, nil
			}
			return opts, nil, nil
		}
		if err != nil {
			return opts, nil, err
		}
		switch name := part.FormName(); {
		case first && tokenLeft && name == web.TokenField && part.FileName() == "":
		case name == "workspace" && opts.Workspace == "":
			id, err := io.ReadAll(io.LimitReader(part, maxWorkspaceID))
			if err != nil {
				return opts, nil, err
			}
			ws, err := f.workspaces.Get(rq.Context(), string(id))
			if err != nil {
				return opts, err, nil
			}
			opts.Workspace = ws.ID
		case name == "file" && part.FileName() != "" && opts.Workspace != "" && u.file == nil:
			if err := u.stage(rq.Context()); err != nil {
				return opts, err, nil
			}
			var src io.Reader = part
			if f.source != nil {
				src = f.source(src)
			}
			err := u.file.write(src, f.ops.im.Limits().MaxArchiveBytes)
			if broken, ok := errors.AsType[*uploadError](err); ok {
				return opts, nil, broken
			}
			if err != nil {
				return opts, err, nil
			}
		default:
			return opts, errBadForm, nil
		}
	}
}

// refuse is the answer for err. Only the cause of an unexpected one is logged.
func (f *uploadForm) refuse(err error) *web.Problem {
	switch reason := herr.Kind(err); {
	case reason == ReasonBusy:
		return &web.Problem{Status: http.StatusConflict, Key: msg.ChatImportBusy, Reason: string(reason)}
	case reason == ReasonArchiveTooLarge:
		return &web.Problem{Status: http.StatusRequestEntityTooLarge, Key: msg.ChatImportTooLarge,
			Args: []any{f.ops.im.Limits().MaxArchiveBytes}, Reason: string(reason)}
	case reason == workspace.ReasonNotFound:
		return &web.Problem{Status: http.StatusNotFound, Key: msg.ChatImportNoWorkspace, Reason: string(reason)}
	case errors.Is(err, errBadForm):
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Key: msg.ChatImportBadForm}
	case errors.Is(err, errStopped):
		return &web.Problem{Status: http.StatusServiceUnavailable, Key: msg.ChatImportStopping, RetryAfter: 1}
	}
	f.log("chat import: the form was not answered: %v", pathless(err))
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

// causes are the texts for the reasons of an import or of a skipped conversation.
// Their errors can quote an entry's name, so the page never shows one.
var causes = map[herr.Reason]msg.Key{
	ReasonBadArchive:         msg.ChatImportCauseArchive,
	ReasonUnsupportedVersion: msg.ChatImportCauseVersion,
	ReasonBadIndex:           msg.ChatImportCauseIndex,
	ReasonArchiveTooLarge:    msg.ChatImportCauseArchiveSize,
	ReasonEntryTooLarge:      msg.ChatImportCauseEntrySize,
	ReasonMissingEntry:       msg.ChatImportCauseMissing,
	ReasonMalformed:          msg.ChatImportCauseMalformed,
	ReasonNotStored:          msg.ChatImportCauseNotStored,
}

// cause is the text for reason; one it does not know is the host's.
func cause(reason herr.Reason) msg.Key {
	if key, ok := causes[reason]; ok {
		return key
	}
	return msg.ChatImportCauseHost
}

// page is the import page.
type page struct {
	Token      string
	Workspaces []workspace.Workspace
	Run        run
}

// run is the status region: the import under way or the last one.
type run struct {
	Known bool
	Operation
}

// Cause is the text for the error that ended the import.
func (r run) Cause() msg.Key {
	if errors.Is(r.Err, context.Canceled) {
		return msg.ChatImportCauseStopped
	}
	return cause(herr.Kind(r.Err))
}

// Code names that error: its reason, or the session store's code.
func (r run) Code() string {
	if reason := herr.Kind(r.Err); reason != "" {
		return string(reason)
	}
	if e, ok := errors.AsType[*store.Error](r.Err); ok {
		return string(e.Code)
	}
	return ""
}

func (f *uploadForm) run() run {
	op, known := f.ops.current()
	return run{Known: known, Operation: op}
}

const pageTemplates = `{{define "chatimport/page"}}<section class="chat-import" id="chat-import" aria-labelledby="chat-import-title">` +
	`<h1 id="chat-import-title">{{t "x.chatimport.title"}}</h1><p>{{t "x.chatimport.help"}}</p>` +
	`{{if .Workspaces}}<form id="chat-import-form" method="post" enctype="multipart/form-data" action="` + Path + `"` +
	` hx-post="` + Path + `" hx-target="#chat-import-status" hx-swap="outerHTML" data-route="chatimport.upload">` +
	`<input type="hidden" name="_token" value="{{.Token}}">` +
	`<label class="k-field"><span class="k-field-label">{{t "x.chatimport.workspace"}}</span>` +
	`<select class="k-input" name="workspace" required>{{range .Workspaces}}<option value="{{.ID}}">{{.Title}}</option>{{end}}</select></label>` +
	`<label class="k-field"><span class="k-field-label">{{t "x.chatimport.file"}}</span>` +
	`<input class="k-input" type="file" name="file" accept=".zip,application/zip" required></label>` +
	`<button type="submit" class="k-button"><span class="k-button-label">{{t "x.chatimport.submit"}}</span></button></form>` +
	`{{else}}<p>{{t "x.chatimport.workspace.none"}}</p>{{end}}{{template "chatimport/status" .Run}}</section>{{end}}` +
	`{{define "chatimport/status"}}<section id="chat-import-status" aria-live="polite" data-state="{{.State}}"` +
	`{{if and .Known (not .Ended)}} hx-get="` + Path + `" hx-trigger="every 1s" ` + web.RefreshAttr + ` hx-select="#chat-import-status" hx-swap="outerHTML" data-route="chatimport.status"{{end}}>` +
	`{{if not .Known}}<p>{{t "x.chatimport.none"}}</p>` +
	`{{else if eq .State "uploading"}}<p>{{t "x.chatimport.uploading"}}</p>` +
	`{{else if eq .State "importing"}}<p>{{t "x.chatimport.importing" .Done .Total}}</p>{{if .Total}}<progress max="{{.Total}}" value="{{.Done}}"></progress>{{end}}` +
	`{{else}}{{if .Err}}<p role="alert">{{t "x.chatimport.failed" (t .Cause)}}{{with .Code}} ({{.}}){{end}}</p>{{else}}<p>{{t "x.chatimport.done"}}</p>{{end}}` +
	`<p>{{t "x.chatimport.sessions" (len .Result.Sessions)}}</p>` +
	`{{with .Result.Sessions}}<ul>{{range .}}<li><a href="{{link .}}">{{.}}</a></li>{{end}}</ul>{{end}}` +
	`{{with .Result.AlreadyImported}}<p>{{t "x.chatimport.already" .}}</p>{{end}}` +
	`{{with .Result.Skipped}}<p>{{t "x.chatimport.skipped" (len .)}}</p>` +
	`<ul>{{range .}}<li>{{or .Title .Conversation}}: {{t (cause .Reason)}} ({{.Reason}})</li>{{end}}</ul>{{end}}` +
	`{{with .Result.OmittedByLimit}}<p>{{t "x.chatimport.omitted" .}}</p>{{end}}` +
	`{{if .CopyLeft}}<p role="alert">{{t "x.chatimport.copy-left"}}</p>{{end}}{{end}}` +
	`{{if and .Known (not .Ended)}}<p><a href="` + Path + `">{{t "x.chatimport.refresh"}}</a></p>{{end}}</section>{{end}}` +
	`{{define "chatimport/nav"}}<p class="chat-import-open"><a id="chat-import-open" href="` + Path + `" data-route="chatimport.status">{{t "x.chatimport.open"}}</a></p>{{end}}`

type navLink struct{}

var (
	viewSet    = template.Must(ui.Template("chatimport").Funcs(template.FuncMap{"link": work.SessionLink, "cause": cause}).Parse(pageTemplates))
	pageView   = ui.Register[page]("chatimport/page", viewSet)
	statusView = ui.Register[run]("chatimport/status", viewSet)
	navView    = ui.Register[navLink]("chatimport/nav", viewSet)
)

// navEntry is the page's link in the navigation, the owner's only.
func navEntry() shell.Contribution {
	return shell.Contribution{Region: shell.RegionNav, ID: Name, Label: msg.ChatImportOpen, Order: navOrder,
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if !(access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).IsOwner() {
				return ui.SafeHTML{}, nil
			}
			return navView.HTML(rq, navLink{})
		}}
}
