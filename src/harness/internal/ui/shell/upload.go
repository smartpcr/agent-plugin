package shell

import (
	"context"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// UploadTag is the upload control's element (DH-D-UICORE-8).
const UploadTag = "dsh-upload"

// Upload is the upload control around a plain multipart form that posts to
// session.upload and works without script. For is the id of the element a
// drop or a paste is taken from, Chips selects the list each stored file's
// chip joins and MaxBytes is the per-file limit the module checks before it
// sends (0 for none; the host enforces its own). The row labels come from the
// catalogue in the request's language.
type Upload struct {
	For, Chips string
	MaxBytes   int64
	Form       ui.SafeHTML
}

// UploadTemplate defines "shell/upload-open", the control's opening tag for an
// Upload, for a view that draws its own form inside the element and closes it
// with </dsh-upload>: parse it into that view's template set.
const UploadTemplate = `{{define "shell/upload-open"}}<dsh-upload data-island=""{{with .For}} for="{{.}}"{{end}}{{with .Chips}} chips="{{.}}"{{end}}{{with .MaxBytes}} max-bytes="{{.}}"{{end}}` +
	` label-cancel="{{t "upload.cancel"}}" label-retry="{{t "upload.retry"}}" label-failed="{{t "upload.failed"}}"` +
	` label-cancelled="{{t "upload.cancelled"}}" label-too-large="{{t "upload.too-large"}}">{{end}}`

var uploadView = ui.Register[Upload]("shell/upload", template.Must(ui.Template("shell.upload").Parse(
	UploadTemplate+`{{define "shell/upload"}}{{template "shell/upload-open" .}}{{.Form.HTML}}</dsh-upload>{{end}}`)))

// UploadControl draws u: the <dsh-upload> element, marked for the island
// loader, holding u's form.
func UploadControl(rq ui.Req, u Upload) (ui.SafeHTML, error) { return uploadView.HTML(rq, u) }

// UploadIsland is <dsh-upload>'s island: unframed, its module the assets'
// upload.js. UploadControl draws the element around complete markup, so the
// island drawn bare holds nothing.
func UploadIsland() Island {
	return Island{Tag: UploadTag, Module: AssetModule(assets.Upload),
		Fallback: func(context.Context, ui.Req, Scope) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil }}
}
