package stats

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"reflect"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

// Name is the component's catalogue name.
const Name = "x.stats"

// TurnsPerPage is how many turns one statistics page shows, the newest first read.
const TurnsPerPage = 50

const linkOrder = 80

// turn is a turn's steps in order.
type turn struct {
	Turn  int
	Open  bool
	Steps []Row
}

// page is the statistics page. Its totals are the whole session's, whatever turns
// it shows.
type page struct {
	Session   session.ID   `json:"session"`
	Head      event.Seq    `json:"head"`
	Pending   bool         `json:"pending,omitempty"`
	Steps     []Row        `json:"steps"`
	Outside   *Row         `json:"outside,omitempty"`
	Total     Row          `json:"total"`
	Delegated *vocab.Usage `json:"delegated,omitempty"`
	Reports   *vocab.Usage `json:"reports,omitempty"`

	Path    string `json:"-"`
	Retry   string `json:"-"` // this page as it was asked for
	Log     string `json:"-"`
	Turns   []turn `json:"-"`
	Earlier string `json:"-"`
}

const cells = `{{define "x/stats/cells"}}<td>{{.ModelMillis}}</td><td>{{.ToolMillis}} / {{.ToolUnionMillis}}</td><td>{{.Usage.Input}}</td><td>{{.Usage.CacheRead}}</td><td>{{.Usage.CacheWrite}}</td><td>{{.Usage.Output}}</td>` +
	`<td>{{.Attempts}} ({{.FailedAttempts}})</td><td>{{.ToolCalls}} ({{.NestedCalls}})</td>{{end}}` +
	`{{define "x/stats/head"}}<thead><tr>{{range heads}}<th scope="col">{{t .}}</th>{{end}}</tr></thead>{{end}}` +
	`{{define "x/stats/usage"}}<td>{{.Input}}</td><td>{{.CacheRead}}</td><td>{{.CacheWrite}}</td><td>{{.Output}}</td>{{end}}`

var (
	set = template.Must(kit.Template("x/stats").Funcs(template.FuncMap{
		"heads": func() []msg.Key {
			return []msg.Key{msg.InspectStatsStep, msg.InspectStatsTrigger, msg.InspectStatsFirst, msg.InspectStatsModel, msg.InspectStatsTools,
				msg.InspectStatsInput, msg.InspectStatsCacheRead, msg.InspectStatsCacheWrite, msg.InspectStatsOutput, msg.InspectStatsAttempts, msg.InspectStatsCalls}
		},
		"first": func(r Row) string {
			if r.FirstToken < r.Start || r.FirstToken == 0 {
				return "—"
			}
			return strconv.FormatInt(r.FirstToken-r.Start, 10)
		},
	}).Parse(cells +
		`{{define "x/stats/page"}}<section class="debug" id="session-stats" data-session="{{.Session}}" data-head="{{.Head}}" aria-labelledby="session-stats-title"><h1 id="session-stats-title">{{t "inspect.stats"}}</h1>` +
		`{{with .Log}}<p><a href="{{.}}">{{t "inspect.log"}}</a></p>{{end}}` +
		`{{if .Pending}}<p role="status" hx-get="{{.Retry}}" hx-trigger="every 5s" ` + web.RefreshAttr + ` hx-select="#session-stats" hx-target="#session-stats" hx-swap="outerHTML">{{t "inspect.pending"}}</p>{{else}}` +
		`<table>{{template "x/stats/head"}}<tbody>` +
		`<tr id="stats-total" data-input="{{.Total.Usage.Input}}" data-cache-read="{{.Total.Usage.CacheRead}}" data-cache-write="{{.Total.Usage.CacheWrite}}" data-output="{{.Total.Usage.Output}}"><th scope="row" colspan="3">{{t "inspect.stats.total"}}</th>{{template "x/stats/cells" .Total}}</tr>` +
		`{{with .Outside}}<tr id="stats-outside"><th scope="row" colspan="3">{{t "inspect.stats.outside"}}</th>{{template "x/stats/cells" .}}</tr>{{end}}` +
		`{{with .Delegated}}<tr id="stats-delegated"><th scope="row" colspan="5">{{t "inspect.stats.delegated"}}</th>{{template "x/stats/usage" .}}</tr>{{end}}` +
		`{{with .Reports}}<tr id="stats-reports"><th scope="row" colspan="5">{{t "inspect.stats.reports"}}</th>{{template "x/stats/usage" .}}</tr>{{end}}</tbody></table>` +
		`{{with .Earlier}}<p><a id="stats-earlier" href="{{.}}">{{t "inspect.log.earlier"}}</a></p>{{end}}` +
		`{{range .Turns}}<details data-turn="{{.Turn}}"{{if .Open}} open{{end}}><summary>{{t "inspect.stats.turn"}} {{.Turn}}</summary><table>{{template "x/stats/head"}}<tbody>` +
		`{{range .Steps}}<tr data-step="{{.Step}}"><th scope="row">{{.Step}}</th><td>{{.Trigger}}</td><td>{{first .}}</td>{{template "x/stats/cells" .}}</tr>{{end}}</tbody></table></details>` +
		`{{else}}<p>{{t "inspect.stats.empty"}}</p>{{end}}{{end}}</section>` + inspect.SessionTargets + `{{end}}`))
	pageView = ui.Register[page]("x/stats/page", set)
)

// Routes is session.stats over src, the owner's alone: every step_stats row of a
// session and their totals. Rows before turn ?before= are on the earlier pages. log
// says whether the log page is there to link to.
func Routes(src inspect.Source, log func() bool, errorf func(string, ...any)) []web.Route {
	return []web.Route{{Name: "session.stats", Kind: web.Page, Method: http.MethodGet, Pattern: "/sessions/{sid}/stats", Access: access.Owner(access.Session("sid")), Handle: inspect.Owner(func(rq *web.Request) web.Response {
		sid, u := session.ID(rq.Session("sid")), rq.URL()
		before := 0
		if s := u.Query().Get("before"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "before is a turn"}
			}
			before = n
		}
		q, _, ok := src.Query()
		if !ok {
			return inspect.Unavailable()
		}
		p := page{Session: sid, Path: inspect.StatsPath(sid), Retry: inspect.StatsPath(sid), Steps: []Row{}}
		if before > 0 {
			p.Retry += "?before=" + strconv.Itoa(before)
		}
		// The page's stream goes on from a head no later than what it shows.
		if o, err := q.Observe(rq.Context(), sid, query.Window{Limit: 1}); err == nil {
			p.Head = o.Head
		} else if !errors.Is(err, views.ErrBehind) {
			return inspect.Failed(rq, errorf, err)
		}
		s, err := query.View(rq.Context(), q, sid, Fold())
		if p.Pending = errors.Is(err, views.ErrBehind); !p.Pending && err != nil {
			return inspect.Failed(rq, errorf, err)
		}
		if len(s.Rows) > 0 {
			p.Steps = s.Rows
		}
		p.Outside, p.Total, p.Delegated, p.Reports = s.Outside, s.Totals(), s.Delegated, s.Reports
		if rq.Header("Accept") == "application/json" {
			b, err := json.Marshal(p)
			if err != nil {
				return inspect.Failed(rq, errorf, err)
			}
			return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
		}
		p.Turns = turns(s.Rows, before)
		if n := len(p.Turns); n > TurnsPerPage {
			p.Turns = p.Turns[n-TurnsPerPage:]
			p.Earlier = p.Path + "?before=" + strconv.Itoa(p.Turns[0].Turn)
		}
		if n := len(p.Turns); n > 0 {
			p.Turns[n-1].Open = true
		}
		if log != nil && log() {
			p.Log = inspect.LogPath(sid)
		}
		return web.PageView(pageView, p, inspect.SessionPage(rq, msg.InspectStats, sid, p.Head))
	})}}
}

// turns are rows by turn, those before turn before when it is set.
func turns(rows []Row, before int) []turn {
	var out []turn
	for _, r := range rows {
		if before > 0 && r.Turn >= before {
			break
		}
		if n := len(out); n == 0 || out[n-1].Turn != r.Turn {
			out = append(out, turn{Turn: r.Turn})
		}
		out[len(out)-1].Steps = append(out[len(out)-1].Steps, r)
	}
	return out
}

// Component is x.stats: the stepStats projection in the tree's registry, its page,
// and where a shell is, the page's link in the session header.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := views.Ensure(reg, Fold()); err != nil {
		return err
	}
	if _, err := ctx.Inject([]string{shell.Key.Name()}, func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		return sh.Contribute(ctx, inspect.HeaderLink(ctx, Name, inspect.RouteStats, linkOrder, msg.InspectStats, inspect.StatsPath))
	}); err != nil {
		return err
	}
	log := func() bool {
		for _, r := range routes.List() {
			if r.Name == inspect.RouteLog {
				return true
			}
		}
		return false
	}
	_, err = routes.Handle(ctx, Routes(inspect.NewSource(ctx), log, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(web.Key.Name(), views.Key.Name()))

// Item is the component's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[cordis.None]()}
}
