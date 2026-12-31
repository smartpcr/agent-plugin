// Package timelineui is the web surface of the task tree (DH-D-XINSPECT-4,
// DH-D-XINSPECT-5, C225): a progress strip and a session-panel section with the
// person's controls, the export and import of a tree, and the saved reports of
// one day, all the owner's only; and in the transcript a card per written tree.
package timelineui

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"html/template"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/report"
)

// Place is where a region's controls post.
type Place struct {
	Session session.ID
	Token   string
}

func (p Place) path(suffix string) string {
	return "/x/timeline/" + url.PathEscape(string(p.Session)) + suffix
}

// Edit, Import and Reports are the paths of the controls.
func (p Place) Edit() string    { return p.path("/edit") }
func (p Place) Import() string  { return p.path("/import") }
func (p Place) Reports() string { return p.path("/reports") }

// Comment is the comment form of one task. Keep makes a redraw leave a form the
// person has open as it is.
type Comment struct {
	Place
	Tree timeline.TreeID
	Task string
	Keep bool
}

// ID is the form's element id: the model's ids are free text.
func (c Comment) ID() string {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%q %q", c.Tree, c.Task)
	return "timeline-comment-" + strconv.FormatUint(h.Sum64(), 16)
}

// Node is one drawn task with its children.
type Node struct {
	timeline.Task
	Comment  Comment
	Percent  string
	Children []*Node
}

// Open reports whether there is still work to steer.
func (n Node) Open() bool { return n.Status != timeline.Done }

// Note is one discussion with the title of its task.
type Note struct {
	timeline.Discussion
	On string
}

// Tree is one drawn tree.
type Tree struct {
	Place
	ID       timeline.TreeID
	Title    string
	Percent  string
	Selected bool
	Active   string
	Tasks    []*Node
	Notes    []Note
}

// Export is the path of the tree's file.
func (t Tree) Export() string {
	return t.path("/export?" + url.Values{"tree": {string(t.ID)}}.Encode())
}

// Panel is the section; with no tree it still takes an import.
type Panel struct {
	Place
	Trees []Tree
	OOB   bool
}

// Strip is the progress strip of the selected tree; with none it is a hidden place
// for a redraw.
type Strip struct {
	Tree *Tree
	OOB  bool
}

func (p Panel) strip() Strip {
	for i := range p.Trees {
		if p.Trees[i].Selected {
			return Strip{Tree: &p.Trees[i], OOB: p.OOB}
		}
	}
	return Strip{OOB: p.OOB}
}

// percent rounds down, so 100 is only drawn for a finished tree.
func percent(share float64) string { return strconv.Itoa(int(math.Floor(share*100 + 1e-9))) }

func build(at Place, v timeline.View) Panel {
	p := Panel{Place: at}
	for _, t := range v.Trees {
		d := Tree{Place: at, ID: t.ID, Title: t.Title, Percent: percent(t.Progress), Selected: t.ID == v.Selected}
		nodes := map[string]*Node{}
		active := ""
		for _, k := range t.Tasks {
			n := &Node{Task: k, Percent: percent(t.Shares[k.ID]), Comment: Comment{Place: at, Tree: t.ID, Task: k.ID, Keep: true}}
			nodes[k.ID] = n
			if up := nodes[k.Parent]; up != nil {
				up.Children = append(up.Children, n)
			} else {
				d.Tasks = append(d.Tasks, n)
			}
			// The deepest task of the first active branch.
			if k.Status == timeline.Active && (active == "" || k.Parent == active) {
				active, d.Active = k.ID, k.Title
			}
		}
		for _, n := range v.Discussions {
			if n.Tree != t.ID {
				continue
			}
			note := Note{Discussion: n}
			if k := nodes[n.Task]; k != nil {
				note.On = k.Title
			}
			d.Notes = append(d.Notes, note)
		}
		p.Trees = append(p.Trees, d)
	}
	return p
}

// Saved is one saved report.
type Saved struct {
	Level      string
	Start, End time.Time
	Body       string
}

// Reports is the reports of one day, newest first. Previous and Next are the
// nearest days that have any.
type Reports struct {
	Place
	Day, Previous, Next string
	Items               []Saved
}

// On is the path of day's reports.
func (r Reports) On(day string) string {
	return r.Place.Reports() + "?" + url.Values{"day": {day}}.Encode()
}

// normal is how a form names timeline.Normal, whose own value is empty.
const normal = "normal"

func priorityName(p timeline.Priority) string { return cmp.Or(string(p), normal) }

var texts = map[string]msg.Key{
	string(timeline.Pending): msg.TimelineStatusPending, string(timeline.Active): msg.TimelineStatusActive,
	string(timeline.Paused): msg.TimelineStatusPaused, string(timeline.Blocked): msg.TimelineStatusBlocked,
	string(timeline.Done): msg.TimelineStatusDone, normal: msg.TimelinePriorityNormal,
	string(timeline.High): msg.TimelinePriorityHigh, string(timeline.Top): msg.TimelinePriorityTop,
}

// Titles, notes, comments, replies and reports are model or person text: the
// templates escape them.
const (
	strip = `{{define "timeline/strip"}}<section class="tl-strip dock" id="timeline-strip" aria-label="{{t "timeline.title"}}"{{if .OOB}} hx-swap-oob="true"{{end}}{{with .Tree}}>` +
		`<p><strong class="tl-title">{{.Title}}</strong> <progress max="100" value="{{.Percent}}" aria-label="{{.Title}}"></progress> <span class="tl-percent">{{t "timeline.percent" .Percent}}</span>` +
		`{{with .Active}} <span class="tl-active">{{t "timeline.active" .}}</span>{{end}}</p></section>{{else}} hidden></section>{{end}}{{end}}`

	comment = `{{define "timeline/comment"}}<details class="tl-comment" id="{{.ID}}"{{if .Keep}} hx-preserve="true"{{end}}><summary>{{t "timeline.comment"}}</summary>` +
		`<form method="post" action="{{.Edit}}" hx-post="{{.Edit}}" hx-target="#{{.ID}}" hx-swap="outerHTML">{{template "timeline/fields" .}}<input type="hidden" name="kind" value="discuss">` +
		`<div class="k-field"><label class="k-field-label" for="{{.ID}}-text">{{t "timeline.comment.text"}}</label><textarea class="k-input" id="{{.ID}}-text" name="text" maxlength="8192" required></textarea></div>` +
		`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "timeline.comment.send"}}</span></button></form></details>{{end}}` +
		`{{define "timeline/fields"}}<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="tree" value="{{.Tree}}"><input type="hidden" name="task" value="{{.Task}}">{{end}}`

	task = `{{define "timeline/task"}}<li class="tl-task" data-task="{{.ID}}" data-status="{{.Status}}" data-priority="{{priority .Priority}}">` +
		`<p><span class="tl-title">{{.Title}}</span> <span class="tl-status">{{t (text .Status)}}</span> <span class="tl-weight">{{t "timeline.weight" (string .Weight)}}</span> <span class="tl-percent">{{t "timeline.percent" .Percent}}</span></p>` +
		`{{with .Note}}<p class="tl-note">{{.}}</p>{{end}}` +
		`{{$now := priority .Priority}}<form class="tl-priority" method="post" action="{{.Comment.Edit}}" hx-post="{{.Comment.Edit}}" hx-swap="none">{{template "timeline/fields" .Comment}}<input type="hidden" name="kind" value="priority">` +
		`<span>{{t "timeline.priority"}}</span>{{range priorities}} <button type="submit" class="k-button" data-size="sm" name="priority" value="{{.}}" aria-pressed="{{eq . $now}}"><span class="k-button-label">{{t (text .)}}</span></button>{{end}}</form>` +
		`{{if .Open}}<form class="tl-steer" method="post" action="{{.Comment.Edit}}" hx-post="{{.Comment.Edit}}" hx-swap="none">{{template "timeline/fields" .Comment}}` +
		`<button type="submit" class="k-button" data-size="sm" name="kind" value="pause"><span class="k-button-label">{{t "timeline.pause"}}</span></button> ` +
		`<button type="submit" class="k-button" data-size="sm" name="kind" value="continue"><span class="k-button-label">{{t "timeline.continue"}}</span></button></form>{{end}}` +
		`{{template "timeline/comment" .Comment}}{{with .Children}}<ul class="tl-tasks">{{range .}}{{template "timeline/task" .}}{{end}}</ul>{{end}}</li>{{end}}`

	section = `{{define "timeline/section"}}<section class="sp-section timeline-panel" id="sp-timeline" aria-label="{{t "timeline.title"}}"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`<h3 class="sp-section-title">{{t "timeline.title"}}</h3>{{if .Trees}}<p class="tl-pause-note">{{t "timeline.pause.note"}}</p>{{end}}` +
		`{{range .Trees}}<article class="tl-tree" data-tree="{{.ID}}"><h4><span class="tl-title">{{.Title}}</span>{{if .Selected}} <small>{{t "timeline.selected"}}</small>{{end}} <span class="tl-percent">{{t "timeline.percent" .Percent}}</span></h4>` +
		`<ul class="tl-tasks">{{range .Tasks}}{{template "timeline/task" .}}{{end}}</ul>` +
		`{{with .Notes}}<h5>{{t "timeline.discussions"}}</h5><ul class="tl-notes">{{range .}}<li data-kind="{{.Kind}}">{{with .On}}<strong>{{.}}</strong> {{end}}` +
		`{{if eq .Kind "pause"}}{{t "timeline.asked.pause"}} {{else if eq .Kind "continue"}}{{t "timeline.asked.continue"}} {{end}}{{.Text}}{{if not .Delivered}} <small>{{t "timeline.unread"}}</small>{{end}}` +
		`{{with .Replies}}<ul class="tl-replies">{{range .}}<li>{{t "timeline.reply"}} {{.}}</li>{{end}}</ul>{{end}}</li>{{end}}</ul>{{end}}` +
		`<p><a class="tl-export" href="{{.Export}}" download>{{t "timeline.export"}}</a></p></article>{{end}}` +
		// The upload reads the form in order: the token is its first field.
		`<form class="tl-import" id="timeline-import" hx-preserve="true" method="post" action="{{.Import}}" enctype="multipart/form-data" hx-post="{{.Import}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<div class="k-field"><label class="k-field-label" for="timeline-import-file">{{t "timeline.import.file"}}</label><input type="file" id="timeline-import-file" name="file" accept="application/json,.json" required></div>` +
		`<label><input type="checkbox" name="copy" value="true"> {{t "timeline.import.copy"}}</label> <button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "timeline.import"}}</span></button></form>` +
		`<p><a class="tl-reports-link" href="{{.Reports}}" hx-get="{{.Reports}}" hx-target="#timeline-reports" hx-swap="outerHTML">{{t "timeline.reports"}}</a></p><div id="timeline-reports" hx-preserve="true"></div></section>{{end}}`

	reports = `{{define "timeline/reports"}}<div class="tl-reports" id="timeline-reports"><h4>{{t "timeline.reports"}}{{with .Day}} <time datetime="{{.}}">{{.}}</time>{{end}}</h4>` +
		`{{range .Items}}<article class="tl-report" data-level="{{.Level}}"><h5>{{t "timeline.reports.level" .Level}} · {{t "timeline.reports.period" (minute .Start) (minute .End)}}</h5><p>{{range $i, $l := lines .Body}}{{if $i}}<br>{{end}}{{$l}}{{end}}</p></article>` +
		`{{else}}<p>{{t "timeline.reports.none"}}</p>{{end}}` +
		`<nav aria-label="{{t "timeline.reports"}}">{{with .Previous}}<a rel="prev" href="{{$.On .}}" hx-get="{{$.On .}}" hx-target="#timeline-reports" hx-swap="outerHTML">{{t "timeline.reports.previous" .}}</a>{{end}}` +
		`{{with .Next}} <a rel="next" href="{{$.On .}}" hx-get="{{$.On .}}" hx-target="#timeline-reports" hx-swap="outerHTML">{{t "timeline.reports.next" .}}</a>{{end}}</nav></div>{{end}}`
)

var (
	set = template.Must(kit.Template("timeline").Funcs(template.FuncMap{
		"text":       func(v any) msg.Key { return texts[fmt.Sprint(v)] },
		"string":     func(v any) string { return fmt.Sprint(v) },
		"priority":   priorityName,
		"priorities": func() []string { return []string{normal, string(timeline.High), string(timeline.Top)} },
		"minute":     func(t time.Time) string { return t.Format("2006-01-02 15:04") },
		"lines":      func(s string) []string { return strings.Split(s, "\n") },
	}).Parse(strip + comment + task + section + reports))
	stripView   = ui.Register[Strip]("timeline/strip", set)
	sectionView = ui.Register[Panel]("timeline/section", set)
	commentView = ui.Register[Comment]("timeline/comment", set)
	reportsView = ui.Register[Reports]("timeline/reports", set)
)

// surface is the component's running state.
type surface struct {
	tree     *timeline.Service
	sessions session.Service
	folds    *views.Registry
	saved    views.Handle[report.State]
	wake     wakers
	log      func(string, ...any)
}

// read gives fn the live session, or the stored one.
func (s *surface) read(ctx context.Context, sid session.ID, fn func(session.ReadSession) error) error {
	if live, ok := s.sessions.Get(sid); ok {
		return fn(live)
	}
	rs, done, err := s.sessions.OpenRead(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	return fn(rs)
}

func (s *surface) panel(ctx context.Context, sid session.ID, token string) (p Panel, err error) {
	err = s.read(ctx, sid, func(rs session.ReadSession) error {
		v, _, err := s.tree.View(ctx, rs)
		p = build(Place{Session: sid, Token: token}, v)
		return err
	})
	return p, err
}

const dayFormat = "2006-01-02"

// reports reads the reports of day in zone, "" being the newest day with any. A
// report belongs to the day its period ended.
func (s *surface) reports(ctx context.Context, sid session.ID, day string, zone *time.Location) (Reports, error) {
	out := Reports{Place: Place{Session: sid}, Day: day}
	err := s.read(ctx, sid, func(rs session.ReadSession) error {
		snap, err := s.folds.Read(ctx, rs, report.FoldKey)
		if err != nil {
			return err
		}
		st, err := s.saved.Get(snap)
		if err != nil {
			return err
		}
		dayOf := func(r report.Row) string { return time.UnixMilli(r.End).In(zone).Format(dayFormat) }
		rows := slices.Clone(st.Reports)
		slices.SortFunc(rows, func(a, b report.Row) int { return cmp.Or(cmp.Compare(b.End, a.End), cmp.Compare(b.Seq, a.Seq)) })
		if out.Day == "" && len(rows) > 0 {
			out.Day = dayOf(rows[0])
		}
		for _, r := range rows {
			d := dayOf(r)
			if d > out.Day {
				out.Next = d
				continue
			}
			if d < out.Day {
				out.Previous = d
				break
			}
			body, err := bodyAt(ctx, rs, r.Seq)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, Saved{Level: strconv.Itoa(r.Level), Body: body,
				Start: time.UnixMilli(r.Start).In(zone), End: time.UnixMilli(r.End).In(zone)})
		}
		return nil
	})
	return out, err
}

func bodyAt(ctx context.Context, rs session.ReadSession, seq event.Seq) (string, error) {
	evs, err := rs.Read(ctx, session.Offset(seq), 1)
	if err != nil {
		return "", err
	}
	if len(evs) == 0 {
		return "", fmt.Errorf("the log has no event %d", seq)
	}
	r, err := timeline.ReportType.As(evs[0])
	return r.Body, err
}
