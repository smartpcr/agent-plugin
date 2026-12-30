package composer

import (
	"html/template"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The commands the composer performs, bound through the keymap (ui.keys) in the
// composer scope. The element that performs each carries its id in data-command
// (a space-separated list), which keys.js reads. CommandSend is ui.keys' own
// composer.send (Ctrl+Enter); the send button performs it as well as
// CommandSubmit (Enter), so both bindings, and any rebinding of either, send.
const (
	Scope          = "composer"
	CommandSubmit  = "composer.submit"
	CommandSend    = "composer.send"
	CommandNewline = "composer.newline"
)

// Form is what the composer partial draws for one session.
type Form struct {
	Session session.ID
	// Token is the form token of the request's peer (web.TokenField).
	Token string
	Draft Draft
	// ContinueID is the request id of the continue form: minted once per
	// drawing, so a double click continues once.
	ContinueID string
	// Running is a turn in progress: the form shows Waiting, the message sent,
	// as waiting and offers session.cancel.
	Running bool
	Waiting string
	// Controls are composer.controls drawn in place (Controls); none loads
	// model.picker into the region.
	Controls ui.SafeHTML
}

// Upload is the upload control around the attachment form (DH-D-UICORE-8): a
// file dropped or pasted on the composer is sent to session.upload, and each
// stored file's chip joins the attachment list, drawn (hidden) even when empty
// so the first one has a place.
func (f Form) Upload() shell.Upload {
	return shell.Upload{For: "composer", Chips: "#composer-attachments"}
}

// Path is the session's route path with the given suffix.
func (f Form) Path(suffix string) string {
	return "/sessions/" + url.PathEscape(string(f.Session)) + "/" + suffix
}

var views = template.Must(kit.Template("composer").Parse(shell.UploadTemplate +
	`{{define "composer/form"}}<section class="composer" id="composer" data-key-scope="composer" aria-label="{{t "composer.label"}}">` +
	`{{if .Running}}<p class="composer-waiting" role="status"><span>{{t "composer.waiting"}}</span> <q class="composer-waiting-text">{{.Waiting}}</q></p>` +
	`<form class="composer-cancel" method="post" action="{{.Path "cancel"}}" data-route="session.cancel" hx-post="{{.Path "cancel"}}" hx-swap="none">` +
	`<input type="hidden" name="_token" value="{{.Token}}">` +
	`<button type="submit" id="composer-cancel" class="k-button" data-variant="danger" data-size="md"><span class="k-button-label">{{t "composer.cancel"}}</span></button></form>{{end}}` +
	`<form class="composer-form" id="composer-form" method="post" action="{{.Path "prompt"}}" enctype="multipart/form-data" data-route="session.prompt" data-rev="{{.Draft.Rev}}" data-draft="{{.Path "draft"}}" data-view="{{.Path "composer"}}">` +
	`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="requestId" value="{{.Draft.RequestID}}"><input type="hidden" name="rev" value="{{.Draft.Rev}}">` +
	`<div class="k-field"><label class="k-field-label" for="composer-text">{{t "composer.message"}}</label>` +
	`<textarea class="k-input" id="composer-text" name="text" data-command="composer.newline">{{.Draft.Text}}</textarea></div>` +
	`<ul class="composer-attachments" id="composer-attachments" aria-label="{{t "composer.attachments"}}"{{if not .Draft.Attachments}} hidden{{end}}>{{range .Draft.Attachments}}<li data-ref="{{.Ref}}">{{if .Name}}{{.Name}}{{else}}{{.Ref}}{{end}}</li>{{end}}</ul>` +
	`<p class="composer-strip" role="status" data-stale="{{t "composer.stale"}}" data-unsaved="{{t "composer.unsaved"}}" data-unsynced="{{t "composer.unsynced"}}"></p>` +
	`<button type="submit" id="composer-send" class="k-button" data-variant="primary" data-size="md" data-command="composer.submit composer.send"><span class="k-button-label">{{t "composer.send"}}</span></button></form>` +
	// composer.controls (ui-chat.md §3, RegionControls): the per-session
	// controls beside Send, outside the message form since each is a form of
	// its own, drawn in place from the region; with none drawn, the region
	// loads the model and effort picker (model.picker).
	`{{if .Controls.IsZero}}<div class="composer-controls" id="composer-controls" data-region="composer.controls" hx-get="{{.Path "model"}}" hx-trigger="load" hx-swap="innerHTML"></div>` +
	`{{else}}<div class="composer-controls" id="composer-controls" data-region="composer.controls">{{.Controls.HTML}}</div>{{end}}` +
	// A separate multipart form (forms do not nest): without script the
	// browser posts the files to session.upload, which lists them on the
	// draft and answers 303 back to the session page. With script the
	// <dsh-upload> around it takes picked, dropped and pasted files.
	`{{template "shell/upload-open" .Upload}}<form class="composer-upload" id="composer-upload" method="post" action="{{.Path "uploads"}}" enctype="multipart/form-data" data-route="session.upload">` +
	`<input type="hidden" name="_token" value="{{.Token}}">` +
	`<div class="k-field"><label class="k-field-label" for="composer-file">{{t "composer.attachments"}}</label>` +
	`<input class="k-input" type="file" id="composer-file" name="file" multiple></div>` +
	`<button type="submit" id="composer-attach" class="k-button" data-variant="ghost" data-size="md"><span class="k-button-label">{{t "composer.attachments"}}</span></button></form></dsh-upload>` +
	`{{if not .Running}}<form class="composer-continue" method="post" action="{{.Path "prompt"}}" enctype="multipart/form-data" data-route="session.prompt">` +
	`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="requestId" value="{{.ContinueID}}"><input type="hidden" name="continue" value="1">` +
	`<button type="submit" id="composer-continue" class="k-button" data-variant="ghost" data-size="md"><span class="k-button-label">{{t "composer.continue"}}</span></button></form>{{end}}` +
	`</section>{{end}}`))

var formView = ui.Register[Form]("composer/form", views)

// pickerLoad is the model picker left to load in composer.controls, in place.
var pickerLoad = ui.Register[Form]("composer/picker-load", template.Must(kit.Template("composer.picker").Parse(
	`{{define "composer/picker-load"}}<div hx-get="{{.Path "model"}}" hx-trigger="load" hx-swap="outerHTML"></div>{{end}}`)))

// HTML is f drawn for env: plain forms that work without script.
func HTML(env ui.Req, f Form) (ui.SafeHTML, error) { return formView.HTML(env, f) }
