package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

// Route names and paths (x-cua-browser-voice.md §6.1).
const (
	RouteTranscribe = "speech.transcribe"
	RouteView       = "speech.view"
	RouteSelect     = "speech.select"
	ViewPath        = "/speech"
	SelectionPath   = "/speech/selection"
	// AudioPart is the multipart part of POST /sessions/{sid}/speech that
	// carries the recording (audio/wav).
	AudioPart = "audio"
	// formSlack is what the multipart framing and the token may add to a body.
	formSlack = 64 << 10
	// transcribeTimeout bounds a transcription request: a full queue of the
	// command provider (4 recordings of up to 120 s each by default) and a
	// minute for the upload. The web layer's own default (60 s) would answer 503
	// before a provider's deadline could.
	transcribeTimeout = 9 * time.Minute
)

// RouteDeps are what the routes call: the registry, and the live settings form
// (nil, or not provided: the selection is kept in memory only) that stores a
// selection in the writable layer.
type RouteDeps struct {
	Registry *Registry
	Settings func() (*settings.Service, bool)
	Log      func(format string, args ...any)
}

type selectForm struct {
	Provider string `json:"provider,omitempty"`
	Language string `json:"language,omitempty"`
}

// Routes are speech.transcribe, speech.view and speech.select. A transcription
// is a streamed multipart POST (the recording as the AudioPart part) on a
// session, admitted for a principal that may prompt the session; it writes no
// session event. The view is any admitted principal's; the selection the owner's.
func Routes(d RouteDeps) []web.Route {
	return []web.Route{
		{Name: RouteTranscribe, Method: http.MethodPost, Pattern: "/sessions/{sid}/speech", Kind: web.Upload,
			Access: access.On(access.Session("sid")), Limits: web.Limits{MaxFormBytes: d.Registry.MaxAudioBytes() + formSlack, HandlerTimeout: transcribeTimeout},
			Handle: d.transcribe},
		{Name: RouteView, Method: http.MethodGet, Pattern: ViewPath, Kind: web.Fragment, Access: access.Admitted(), Handle: d.view},
		{Name: RouteSelect, Method: http.MethodPut, Pattern: SelectionPath, Kind: web.Action, Access: access.Owner(),
			Form: &selectForm{}, Handle: d.choose},
	}
}

// transcribe answers the transcript as a fragment carrying the draft revision
// the client sent, so the composer inserts it only into that revision; nothing
// is sent and nothing is written to the session.
func (d RouteDeps) transcribe(rq *web.Request) web.Response {
	u := rq.URL()
	q := u.Query()
	req := speech.Request{Provider: q.Get("provider"), Language: q.Get("language")}
	wav, err := audioOf(rq.Multipart(), d.Registry.MaxAudioBytes())
	if err != nil {
		return d.problemOf(err, req.Provider, req.Language)
	}
	req.WAV = wav
	t, err := d.Registry.Transcribe(rq.Context(), req)
	if err != nil {
		return d.problemOf(err, req.Provider, req.Language)
	}
	return web.View(transcriptView, transcriptData{Text: t.Text, Revision: q.Get("revision")})
}

// audioOf reads the AudioPart part, at most limit bytes; any other part is
// skipped. A missing part is speech/invalid-audio, a longer one speech/too-large.
// A body that cannot be read is reported without the reader's own text, which
// quotes the body, so a piece of the recording never reaches the log.
func audioOf(mr *multipart.Reader, limit int64) ([]byte, error) {
	if mr == nil {
		return nil, herr.New(speech.ReasonInvalidAudio, "the request carries no recording")
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, herr.New(speech.ReasonInvalidAudio, "the request carries no recording")
		}
		if err != nil {
			return nil, unreadable(err)
		}
		if part.FormName() != AudioPart {
			part.Close()
			continue
		}
		b, err := io.ReadAll(io.LimitReader(part, limit+1))
		part.Close()
		switch {
		case err != nil:
			return nil, unreadable(err)
		case int64(len(b)) > limit:
			return nil, herr.Newf(speech.ReasonTooLarge, "the recording is over the limit of %d bytes", limit)
		}
		return b, nil
	}
}

func unreadable(err error) error {
	for _, end := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF} {
		if errors.Is(err, end) {
			return herr.Wrap(speech.ReasonInvalidAudio, end, "the recording could not be read")
		}
	}
	return herr.New(speech.ReasonInvalidAudio, "the recording could not be read: the upload is not well-formed multipart")
}

func (d RouteDeps) view(*web.Request) web.Response {
	return web.View(settingsView, settingsData{Catalog: d.Registry.Catalog(), Language: d.Registry.Language()})
}

// choose checks the selection against the registry, stores it in the writable
// layer through the settings form when one is mounted, then applies it.
func (d RouteDeps) choose(rq *web.Request) web.Response {
	f, bad := web.FormAs[*selectForm](rq)
	if bad != nil {
		return bad
	}
	if err := d.Registry.Check(f.Provider, f.Language); err != nil {
		return d.problemOf(err, f.Provider, f.Language)
	}
	if p := d.store(rq.Context(), f); p != nil {
		return p
	}
	if err := d.Registry.Configure(f.Provider, f.Language); err != nil {
		return d.problemOf(err, f.Provider, f.Language)
	}
	return d.view(rq)
}

// store writes defaultProvider and language to the x.speech entry of the
// writable layer as one edit, so a refusal leaves both as they were; without a
// settings form nothing is stored.
func (d RouteDeps) store(ctx context.Context, f *selectForm) *web.Problem {
	if d.Settings == nil {
		return nil
	}
	s, ok := d.Settings()
	if !ok || s == nil {
		return nil
	}
	form, err := s.Describe()
	if err != nil {
		return d.internal("read the settings", err)
	}
	id := ""
	for _, e := range form.Entries {
		if e.Name == Name {
			id = e.ID
		}
	}
	if id == "" {
		return d.internal("find the x.speech entry", errors.New("no live x.speech entry"))
	}
	res := s.ApplyAll(ctx, form.Revision, id, []settings.Change{
		{Path: "config.defaultProvider", Value: orNull(f.Provider)},
		{Path: "config.language", Value: orNull(f.Language)},
	})
	switch res.Status {
	case settings.Applied:
		return nil
	case settings.Stale:
		return &web.Problem{Status: http.StatusConflict, Code: web.CodeSettingsConflict, Version: res.Revision}
	}
	return d.internal("store the selection", res.Err)
}

// orNull is v as JSON, or null (reset the setting) when it is empty.
func orNull(v string) json.RawMessage {
	if v == "" {
		return json.RawMessage("null")
	}
	b, _ := json.Marshal(v)
	return b
}

func (d RouteDeps) internal(what string, err error) *web.Problem {
	if d.Log != nil {
		d.Log("x.speech: %s: %v", what, err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

// problemOf answers a speech error: the status of its own (outermost) reason,
// the reason named for a client and the reason's message in the request's
// language; the error's detail goes only to the log.
func (d RouteDeps) problemOf(err error, provider, language string) *web.Problem {
	reason := speech.ReasonFailed
	var e *herr.Error
	if errors.As(err, &e) && slices.Contains(speech.Reasons, herr.Reason(e.Reason())) {
		reason = herr.Reason(e.Reason())
	}
	if d.Log != nil {
		d.Log("x.speech: %v", err)
	}
	p := &web.Problem{Status: http.StatusInternalServerError, Reason: string(reason),
		Key: msg.Key(strings.Replace(string(reason), "/", ".", 1))}
	switch reason {
	case speech.ReasonUnavailable:
		p.Status, p.RetryAfter, p.Args = http.StatusServiceUnavailable, 5, []any{cmp.Or(provider, d.Registry.Catalog().Selected, "-")}
	case speech.ReasonBusy, speech.ReasonTimeout:
		p.Status, p.RetryAfter = http.StatusServiceUnavailable, 1
	case speech.ReasonUnknownProvider:
		p.Status, p.Args = http.StatusNotFound, []any{cmp.Or(provider, d.Registry.Catalog().Selected, "-")}
	case speech.ReasonUnsupportedLanguage:
		p.Status, p.Args = http.StatusUnprocessableEntity, []any{cmp.Or(language, speech.AutoLanguage)}
	case speech.ReasonInvalidAudio:
		p.Status = http.StatusUnprocessableEntity
	case speech.ReasonTooLarge:
		p.Status = http.StatusRequestEntityTooLarge
	case speech.ReasonSharingOff:
		p.Status = http.StatusForbidden
	}
	return p
}

type transcriptData struct {
	Text     string
	Revision string
}

type settingsData struct {
	Catalog  speech.Catalog
	Language string
}

var views = template.Must(ui.Template("speech").Parse(
	`{{define "speech/transcript"}}<output class="speech-transcript" id="speech-transcript" data-revision="{{.Revision}}">{{.Text}}</output>{{end}}` +
		`{{define "speech/settings"}}<section class="speech-settings" id="speech-settings" data-language="{{.Language}}">` +
		`<h2>{{t "speech.providers"}}</h2>` +
		`{{if not .Catalog.Providers}}<p class="speech-none">{{t "speech.none"}}</p>{{end}}` +
		`<ul>{{range .Catalog.Providers}}<li data-provider="{{.Info.ID}}" data-location="{{.Info.Location}}" data-state="{{.Status.State}}"{{if .Selected}} aria-current="true"{{end}}>` +
		`{{.Info.Name}}{{if .Info.Endpoint}} <span class="speech-endpoint">{{.Info.Endpoint}}</span>{{end}}` +
		`{{if .Selected}} <span class="speech-selected">{{t "speech.selected"}}</span>{{end}}` +
		`<dl class="speech-info"><dt>{{t "speech.location"}}</dt><dd class="speech-location">{{.Info.Location}}</dd>` +
		`<dt>{{t "speech.languages"}}</dt><dd class="speech-languages">{{range $i, $l := .Info.Languages}}{{if $i}}, {{end}}{{$l}}{{end}}</dd>` +
		`{{with .Status.Confinement}}<dt>{{t "speech.confinement"}}</dt><dd class="speech-confinement">{{.}}</dd>{{end}}</dl>` +
		`<p class="speech-status">{{.Status.State}}{{with .Status.Reason}}: <span class="speech-reason">{{.}}</span>{{end}}</p></li>{{end}}</ul></section>{{end}}`))

var (
	transcriptView = ui.Register[transcriptData]("speech/transcript", views)
	settingsView   = ui.Register[settingsData]("speech/settings", views)
)
