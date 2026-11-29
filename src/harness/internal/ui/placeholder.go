package ui

import (
	"bytes"
	"html/template"
	"time"
)

// The M3-C-1 guard: until Stage 4.1 brings the one sanitizer, the session pages
// render through these placeholders, whose data types carry an event's kind, seq
// and time and a session's id, count and time, never a body: no model or tool
// text, no title, can reach a page before safe rendering exists.

// EventMark is one event as the placeholder draws it.
type EventMark struct {
	Kind string
	Seq  int64
	Time time.Time
}

// EventMarks is a window of one session's events; Next is the seq after the
// window and More reports a later window.
type EventMarks struct {
	Session string
	Events  []EventMark
	Next    int64
	More    bool
}

// SessionMark is one listed session as the placeholder draws it.
type SessionMark struct {
	ID     string
	Events int64
	Last   time.Time
}

// SessionMarks is the home page's sessions.
type SessionMarks struct {
	Sessions []SessionMark
}

// Completions is a completion list: its kind, its items and, for a kind not
// served yet, the key of its notice. An item is a candidate the user picks (a
// workspace path), never model or tool text.
type Completions struct {
	Kind   string
	Items  []string
	Notice string
}

var placeholders = template.Must(template.New("placeholders").Funcs(template.FuncMap{
	"stamp": func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) },
}).Parse(`{{define "events"}}<section class="session-events" data-session="{{.Session}}" data-next="{{.Next}}"{{if .More}} data-more="true"{{end}}><ol>{{range .Events}}<li data-seq="{{.Seq}}"><code>{{.Kind}}</code> <span>{{.Seq}}</span> <time datetime="{{stamp .Time}}">{{stamp .Time}}</time></li>{{end}}</ol></section>{{end}}` +
	`{{define "sessions"}}<section class="sessions"><ol>{{range .Sessions}}<li><a href="/sessions/{{.ID}}">{{.ID}}</a> <span>{{.Events}}</span> <time datetime="{{stamp .Last}}">{{stamp .Last}}</time></li>{{end}}</ol></section>{{end}}` +
	`{{define "completions"}}<ul class="completions" data-kind="{{.Kind}}"{{if .Notice}} data-notice="{{.Notice}}"{{end}}>{{range .Items}}<li>{{.}}</li>{{end}}</ul>{{end}}`))

func placeholder[T any](name string) View[T] {
	return newView(name, func(_ Req, data T) (string, error) {
		var b bytes.Buffer
		if err := placeholders.ExecuteTemplate(&b, name, data); err != nil {
			return "", err
		}
		return b.String(), nil
	})
}

// EventsPlaceholder draws a session's events by kind, seq and time only.
func EventsPlaceholder() View[EventMarks] { return placeholder[EventMarks]("events") }

// SessionsPlaceholder draws the listed sessions by id, event count and time only.
func SessionsPlaceholder() View[SessionMarks] { return placeholder[SessionMarks]("sessions") }

// CompletionsPlaceholder draws a completion list.
func CompletionsPlaceholder() View[Completions] { return placeholder[Completions]("completions") }
