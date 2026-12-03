package ui

import (
	"html/template"
	"time"
)

// The M3-C-1 guard: the home page and the completion lists render through these
// placeholders, whose data types carry a session's id, count and time and a
// candidate's path, never a body: no model or tool text, no title. The session
// pages draw through ui/transcript (Stage 4.3), which replaced the events
// placeholder.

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
// workspace path, a skill name), never model or tool text. Sources, when set,
// is where each item comes from, in Items' order (a skill's source class).
type Completions struct {
	Kind    string
	Items   []string
	Sources []string
	Notice  string
}

var placeholders = template.Must(Template("placeholders").Funcs(template.FuncMap{
	"stamp": func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) },
	"sourceOf": func(s []string, i int) string {
		if i < len(s) {
			return s[i]
		}
		return ""
	},
}).Parse(`{{define "sessions"}}<section class="sessions"><ol>{{range .Sessions}}<li><a href="/sessions/{{.ID}}">{{.ID}}</a> <span>{{.Events}}</span> <time datetime="{{stamp .Last}}">{{stamp .Last}}</time></li>{{end}}</ol></section>{{end}}` +
	`{{define "completions"}}<ul class="completions" data-kind="{{.Kind}}"{{if .Notice}} data-notice="{{.Notice}}"{{end}}>{{range $i, $it := .Items}}<li{{with sourceOf $.Sources $i}} data-source="{{.}}"{{end}}>{{$it}}</li>{{end}}</ul>{{end}}`))

var (
	sessionsView    = Register[SessionMarks]("sessions", placeholders)
	completionsView = Register[Completions]("completions", placeholders)
)

// SessionsPlaceholder draws the listed sessions by id, event count and time only.
func SessionsPlaceholder() View[SessionMarks] { return sessionsView }

// CompletionsPlaceholder draws a completion list.
func CompletionsPlaceholder() View[Completions] { return completionsView }
