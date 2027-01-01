package trajectory

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// OverviewMaxMarks is the most marks an overview draws one by one: above it those of
// one kind in a step are drawn as one, and if that is still too many, in a turn.
var OverviewMaxMarks = 2000

// Mark is one record, one model request that gave no message, or a run of merged ones,
// on the time axis, in unix ms. First is
// the first token of an assistant record, or 0; a running record has no To. Busy is
// the records' own time together and N how many they are.
type Mark struct {
	ID, Kind, State, Title string
	Turn, Step             int
	From, First, To        int64
	Busy                   int64
	N                      int
}

// Band is the time of a turn (Step 0) or a step.
type Band struct {
	Turn, Step int
	From, To   int64
}

// Overview is the part [From, To] of a session's time [Start, End]: its marks in log
// order, the bands of its turns and steps, and the model and tool time of the marks.
type Overview struct {
	Start, End, From, To int64
	Marks                []Mark
	Turns, Steps         []Band
	Model, Tools         int64
	// Head is the next event of the log this was read up to. Every event before it is
	// drawn; one that lands while it is read may not be.
	Head event.Seq
}

// Overview reads the turns, and the idle stretches around them, that touch [from, to],
// in unix ms, a bounded window at a time and keeps only their marks; a to of 0 is the
// session's end. The first look at the log says where it ends and what its turns are,
// and the later ones do not move that.
func (r Reader) Overview(ctx context.Context, sid session.ID, from, to int64) (Overview, error) {
	r.Limit = query.MaxWindow
	first, err := r.observe(ctx, sid, 0, 1)
	if err != nil || len(first.Events) == 0 {
		return Overview{Head: first.Head}, err
	}
	head, turns := first.Head, first.Views.Turns.Turns
	last, err := r.observe(ctx, sid, head-1, 1)
	if err != nil {
		return Overview{}, err
	}
	o := Overview{Start: first.Events[0].Time, End: first.Events[0].Time, Head: head}
	if len(last.Events) > 0 {
		o.End = max(o.End, last.Events[0].Time)
	}
	o.From, o.To = min(max(from, o.Start), o.End), o.End
	if to > 0 {
		o.To = min(to, o.End)
	}
	o.To = max(o.To, o.From)
	// What is read is one run of events, from the first stretch that touches the part to
	// the last: a call and its result are never read apart.
	at, stop := head, event.Seq(0)
	touch := func(first, next event.Seq, start, end int64) bool {
		if first >= next || end < o.From || start > o.To {
			return false
		}
		at, stop = min(at, first), max(stop, next)
		return true
	}
	idle, idleAt := event.Seq(0), o.Start
	for _, t := range turns {
		touch(idle, t.Start, idleAt, t.StartAt)
		next, end := head, o.End
		if t.Settled {
			next, end = t.End+1, t.EndAt
		}
		if touch(t.Start, next, t.StartAt, end) {
			o.Turns = append(o.Turns, Band{Turn: t.Turn, From: t.StartAt, To: end})
		}
		idle, idleAt = next, end
	}
	touch(idle, head, idleAt, o.End)
	opened := 0
	for at < stop {
		w, err := r.After(ctx, sid, at)
		if err != nil {
			return Overview{}, err
		}
		recs := append(w.Records, w.attempts...)
		slices.SortStableFunc(recs, func(a, b Record) int { return cmp.Compare(a.Seq, b.Seq) })
		for _, rec := range recs {
			if rec.Seq >= stop {
				break
			}
			for opened < len(turns) && turns[opened].Start <= rec.Seq {
				opened++
			}
			// A record logged after its turn settled is of that turn, as the list has it,
			// but of none of its steps: a step's band does not reach over idle time.
			if opened > 0 {
				if t := turns[opened-1]; t.Settled && rec.Seq > t.End {
					rec.Turn, rec.Step = t.Turn, 0
				}
			}
			o.add(rec)
		}
		if !w.More || w.Next <= at {
			break
		}
		at = w.Next
	}
	o.merge()
	return o, nil
}

func (o *Overview) add(r Record) {
	m := Mark{ID: r.ID, Kind: r.Kind, State: r.State, Title: r.Title, Turn: r.Turn, Step: r.Step,
		From: r.Start, First: r.First, To: r.Start + r.Dur, Busy: r.Dur, N: 1}
	if r.State == StateRunning {
		m.To = 0
	}
	if max(m.From, m.To) < o.From || m.From > o.To {
		return
	}
	switch r.Kind {
	case KindAssistant:
		o.Model += r.Dur
	case KindTool:
		o.Tools += r.Dur
	}
	o.Marks = append(o.Marks, m)
	if r.Step == 0 {
		return
	}
	if n := len(o.Steps); n == 0 || o.Steps[n-1].Turn != r.Turn || o.Steps[n-1].Step != r.Step {
		o.Steps = append(o.Steps, Band{Turn: r.Turn, Step: r.Step, From: m.From, To: max(m.From, m.To)})
		return
	}
	b := &o.Steps[len(o.Steps)-1]
	b.From, b.To = min(b.From, m.From), max(b.To, m.From, m.To)
}

// merge draws the marks of one kind in a step as one, then in a turn, while there are
// more than OverviewMaxMarks. A running call stays its own.
func (o *Overview) merge() {
	type key struct {
		turn, step int
		kind       string
	}
	for _, byStep := range []bool{true, false} {
		if len(o.Marks) <= OverviewMaxMarks {
			return
		}
		at, out := map[key]int{}, []Mark(nil)
		for _, m := range o.Marks {
			k := key{turn: m.Turn, kind: m.Kind}
			if byStep {
				k.step = m.Step
			}
			i, seen := at[k]
			if m.To == 0 || !seen {
				if m.To != 0 {
					at[k] = len(out)
				}
				out = append(out, m)
				continue
			}
			g := &out[i]
			g.From, g.To, g.First = min(g.From, m.From), max(g.To, m.To), 0
			g.Busy, g.N, g.Title = g.Busy+m.Busy, g.N+m.N, ""
			if m.State == StateFailed {
				g.State = StateFailed
			}
		}
		o.Marks = out
		if !byStep {
			o.Steps = nil
		}
	}
}

// The strip's units: the axis is stripWidth wide whatever time it shows.
const (
	stripWidth  = 1000
	stripHeight = 56
)

// lane is the height a kind's marks are drawn at.
func lane(kind string) int {
	switch kind {
	case KindAssistant:
		return 20
	case KindTool:
		return 32
	}
	return 44
}

type markView struct {
	Mark
	Link            string
	X, Width, Split string
	HasDur          bool
}

type bandView struct {
	Band
	Link, X, Width string
}

type overviewData struct {
	From, To     int64
	Model, Tools int64
	// Refresh is the part shown, asked for again every few seconds: a session at rest
	// may go on.
	Refresh                 string
	Marks                   []markView
	Turns, Steps            []bandView
	Earlier, Later, In, Out string
	Usage                   *meter.Usage
	Pending                 bool
	StripWidth, StripHeight int
}

func overviewPath(sid session.ID) string { return Path(sid) + "/overview" }

func part(sid session.ID, from, to int64) string {
	return overviewPath(sid) + "?" + url.Values{"from": {strconv.FormatInt(from, 10)}, "to": {strconv.FormatInt(to, 10)}}.Encode()
}

// selection is the part asked for as it was asked for: 0 is the session's own end.
// From seen on it answers nothing while the log's head is still there.
func selection(sid session.ID, from, to int64, seen *event.Seq) string {
	v := url.Values{}
	if from > 0 {
		v.Set("from", strconv.FormatInt(from, 10))
	}
	if to > 0 {
		v.Set("to", strconv.FormatInt(to, 10))
	}
	if seen != nil {
		v.Set("seen", strconv.FormatInt(int64(*seen), 10))
	}
	if len(v) == 0 {
		return overviewPath(sid)
	}
	return overviewPath(sid) + "?" + v.Encode()
}

func (o Overview) view(sid session.ID) overviewData {
	whole := overviewPath(sid)
	d := overviewData{From: o.From, To: o.To, Model: o.Model, Tools: o.Tools, StripWidth: stripWidth, StripHeight: stripHeight}
	width := o.To - o.From
	x := func(at int64) float64 {
		return stripWidth * float64(min(max(at, o.From), o.To)-o.From) / float64(max(width, 1))
	}
	num := func(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }
	// A mark is never narrower than a tick, and one at the end stays inside.
	place := func(from, to int64) (string, string) {
		a, b := x(from), x(to)
		w := max(b-a, 1)
		return num(min(a, stripWidth-w)), num(w)
	}
	for _, m := range o.Marks {
		seq, _ := SeqOf(m.ID)
		v := markView{Mark: m, Link: RecordLink(sid, Record{ID: m.ID, Seq: seq}), HasDur: m.To != 0 && m.Busy > 0}
		if strings.HasPrefix(m.ID, attemptID) {
			v.Link = Path(sid) + "?at=" + strconv.FormatInt(int64(seq), 10)
		}
		v.X, v.Width = place(m.From, max(m.From, m.To))
		if m.First > o.From && m.First < o.To {
			_, v.Split = place(m.From, m.First)
		}
		d.Marks = append(d.Marks, v)
	}
	band := func(bs []Band) []bandView {
		out := make([]bandView, 0, len(bs))
		for _, b := range bs {
			v := bandView{Band: b, Link: part(sid, b.From, b.To)}
			v.X, v.Width = place(b.From, b.To)
			out = append(out, v)
		}
		return out
	}
	d.Turns, d.Steps = band(o.Turns), band(o.Steps)
	half := max(width/2, 1)
	if o.From > o.Start {
		at := max(o.Start, o.From-half)
		d.Earlier, d.Out = part(sid, at, at+width), whole
	}
	if o.To < o.End {
		at := min(o.End, o.To+half)
		d.Later, d.Out = part(sid, at-width, at), whole
	}
	if width >= 4 {
		d.In = part(sid, o.From+width/4, o.To-width/4)
	}
	return d
}

const overviewSwap = `hx-target="#traj-overview" hx-swap="outerHTML"`

// A strip that failed to load keeps its link, so it is asked for again without a
// reload of the page.
const overviewTpl = `{{define "work/trajectory/overview-pending"}}<div id="traj-overview" class="traj-overview" hx-get="{{.}}" hx-trigger="load" hx-swap="outerHTML">` +
	`<a href="{{.}}" hx-get="{{.}}" ` + overviewSwap + `>{{t "work.trajectory.overview"}}</a></div>{{end}}` +
	`{{define "work/trajectory/overview"}}<div id="traj-overview" class="traj-overview" data-from="{{.From}}" data-to="{{.To}}"` +
	` hx-get="{{.Refresh}}" hx-trigger="every 5s" hx-target="this" hx-swap="outerHTML">` +
	`<h3 class="traj-overview-heading">{{t "work.trajectory.overview"}}</h3>` +
	`<p id="traj-totals" class="traj-totals" role="status">{{with .Usage}}{{t "work.trajectory.requests" .Attempts}} · {{with .Billed}}{{t "work.trajectory.buckets" .Input .CacheRead .CacheWrite .Output}}{{end}}` +
	`{{else}}{{t "work.trajectory.overview.pending"}}{{end}}</p>` +
	`{{if .Marks}}<svg class="traj-strip" viewBox="0 0 {{.StripWidth}} {{.StripHeight}}" width="100%" height="{{.StripHeight}}" preserveAspectRatio="none" role="group" aria-label="{{t "work.trajectory.overview"}}">` +
	`{{range .Turns}}<a href="{{.Link}}" hx-get="{{.Link}}" ` + overviewSwap + `><title>{{t "work.trajectory.step" .Turn .Step}}</title><rect class="traj-band" data-turn="{{.Turn}}" x="{{.X}}" y="0" width="{{.Width}}" height="6"/></a>{{end}}` +
	`{{range .Steps}}<a href="{{.Link}}" hx-get="{{.Link}}" ` + overviewSwap + `><title>{{t "work.trajectory.step" .Turn .Step}}</title><rect class="traj-band" data-turn="{{.Turn}}" data-step="{{.Step}}" x="{{.X}}" y="8" width="{{.Width}}" height="6"/></a>{{end}}` +
	`{{range .Marks}}<a href="{{.Link}}"><title>{{t (kind .Kind)}}{{with .Title}} {{.}}{{end}}{{if gt .N 1}} ×{{.N}}{{end}} {{t (state .State)}}{{if .HasDur}} {{t "work.trajectory.duration" .Busy}}{{end}}</title>` +
	`<rect class="traj-mark" data-kind="{{.Kind}}" data-state="{{.State}}" x="{{.X}}" y="{{lane .Kind}}" width="{{.Width}}" height="10"/>` +
	`{{if .Split}}<rect class="traj-wait" x="{{.X}}" y="{{lane .Kind}}" width="{{.Split}}" height="10"/>{{end}}</a>{{end}}</svg>` +
	`<p class="traj-times">{{t "work.trajectory.times" .Model .Tools}}</p>` +
	`{{else if not .Pending}}<p class="traj-empty">{{t "work.trajectory.empty"}}</p>{{end}}` +
	`{{with .Earlier}}<a class="traj-part" href="{{.}}" hx-get="{{.}}" ` + overviewSwap + `>{{t "work.trajectory.overview.earlier"}}</a> {{end}}` +
	`{{with .In}}<a class="traj-part" href="{{.}}" hx-get="{{.}}" ` + overviewSwap + `>{{t "work.trajectory.overview.in"}}</a> {{end}}` +
	`{{with .Out}}<a class="traj-part" href="{{.}}" hx-get="{{.}}" ` + overviewSwap + `>{{t "work.trajectory.overview.out"}}</a> {{end}}` +
	`{{with .Later}}<a class="traj-part" href="{{.}}" hx-get="{{.}}" ` + overviewSwap + `>{{t "work.trajectory.overview.later"}}</a>{{end}}</div>{{end}}`

// overviewRoute is trajectory.overview: the strip of the part ?from= to ?to= of a
// session's time, in unix ms, under the whole session's token totals. Totals that
// are behind the log are said to be being counted, never shown short. ?seen= is the
// head the page has drawn: while it is the log's, there is nothing to draw again.
func (r Reader) overviewRoute(rule access.Rule, log func(string, ...any)) web.Route {
	return web.Route{Name: RouteOverview, Method: http.MethodGet, Pattern: "/sessions/{sid}/trajectory/overview", Kind: web.Fragment, Access: rule,
		Handle: func(rq *web.Request) web.Response {
			sid, u := session.ID(rq.Session("sid")), rq.URL()
			v := u.Query()
			from, _, bad := seqParam(v, "from")
			if bad != nil {
				return bad
			}
			to, hasTo, bad := seqParam(v, "to")
			if bad != nil {
				return bad
			}
			if hasTo && to < from {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "to is before from"}
			}
			seen, hasSeen, bad := seqParam(v, "seen")
			if bad != nil {
				return bad
			}
			again := selection(sid, int64(from), int64(to), nil)
			if hasSeen {
				if at, err := r.head(rq.Context(), sid); err == nil && at.Head == seen {
					return web.NoContent()
				}
			}
			o, err := r.Overview(rq.Context(), sid, int64(from), int64(to))
			if errors.Is(err, views.ErrBehind) {
				return web.View(overviewView, overviewData{Refresh: again, Pending: true})
			}
			if err != nil {
				return fail(rq, log, err)
			}
			d := o.view(sid)
			d.Refresh = again
			q, ok := r.Query()
			if !ok || q == nil {
				return fail(rq, log, ErrUnavailable)
			}
			s, err := query.View(rq.Context(), q, sid, meter.UsageView())
			if d.Pending = errors.Is(err, views.ErrBehind); d.Pending {
				return web.View(overviewView, d)
			}
			if err != nil {
				return fail(rq, log, err)
			}
			d.Usage, d.Refresh = &s, selection(sid, int64(from), int64(to), &o.Head)
			return web.View(overviewView, d)
		}}
}
