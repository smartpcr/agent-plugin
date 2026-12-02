// Package jobs is the job half of C150's DH-D-API-7 (architecture.md §5.2): a
// person watches background jobs (the roster, one job's output read from an
// absolute byte offset) and stops one with a reason, over area A13's registry
// (delegate/jobs); the roster and an output tail stay current on the page's
// stream as the interests jobs and job-output (live.go). A principal caller reaches every job; ?session= narrows the
// roster to what that session's agent sees. It imports no other route package
// (archtest rule 7).
package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// UserReason is the reason a kill records when the person gives none.
const UserReason = "cancelled by the user"

// Deps are the services the routes call, looked up per request.
type Deps struct {
	// Jobs is the job registry; false answers 503.
	Jobs func() (jobreg.Registry, bool)
	// Log reports a failure answered 500.
	Log func(format string, args ...any)
}

type cancelForm struct {
	Reason string `json:"reason,omitempty"`
}

// Routes are the job routes over d.
func Routes(d Deps) []web.Route {
	h := handlers{d}
	id := access.On(access.Opaque("id"))
	return []web.Route{
		{Name: "job.list", Method: http.MethodGet, Pattern: "/api/jobs", Kind: web.List, Access: access.On(), Handle: h.owner(h.list)},
		{Name: "job.get", Method: http.MethodGet, Pattern: "/api/jobs/{id}", Kind: web.Fragment, Access: id, Handle: h.owner(h.get)},
		{Name: "job.cancel", Method: http.MethodPost, Pattern: "/api/jobs/{id}/cancel", Kind: web.Action, Access: id, Form: &cancelForm{}, Handle: h.owner(h.cancel)},
	}
}

type handlers struct{ d Deps }

// owner keeps the job routes to the owner: a principal caller reaches every
// session's jobs, so no access policy may widen them.
func (h handlers) owner(next func(*web.Request, jobreg.Registry) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "jobs are the owner's"}
		}
		if h.d.Jobs == nil {
			return unavailable()
		}
		reg, ok := h.d.Jobs()
		if !ok || reg == nil {
			return unavailable()
		}
		return next(rq, reg)
	}
}

// View is a job as the routes answer it.
type View struct {
	ID       string             `json:"id"`
	Kind     string             `json:"kind"`
	Label    string             `json:"label,omitempty"`
	Session  string             `json:"session,omitempty"`
	Status   jobreg.Status      `json:"status"`
	Started  time.Time          `json:"started"`
	Progress string             `json:"progress,omitempty"`
	Written  int64              `json:"written"`
	Settled  *jobreg.Settlement `json:"settled,omitempty"`
}

func viewOf(v jobreg.View) View {
	return View{ID: string(v.ID), Kind: v.Kind, Label: v.Label, Session: string(v.Owner.Session), Status: v.Status,
		Started: v.Started, Progress: v.Progress, Written: v.Written, Settled: v.Settled}
}

// Output is one read of a job's output from an absolute offset.
type Output struct {
	From  int64         `json:"from"`
	To    int64         `json:"to"`
	Text  string        `json:"text"`
	Lossy bool          `json:"lossy,omitempty"`
	State jobreg.Status `json:"status"`
}

func query(rq *web.Request) url.Values { u := rq.URL(); return u.Query() }

func caller() jobreg.Caller { return jobreg.Caller{Principal: true} }

func (h handlers) list(rq *web.Request, reg jobreg.Registry) web.Response {
	c, key := caller(), AllJobs
	if sid := query(rq).Get("session"); sid != "" {
		c, key = jobreg.Caller{Session: session.ID(sid)}, sid
	}
	watch(rq, TopicRoster, key)
	views := reg.List(c)
	out := make([]View, 0, len(views))
	for _, v := range views {
		out = append(out, viewOf(v))
	}
	return answerJSON(out)
}

func (h handlers) get(rq *web.Request, reg jobreg.Registry) web.Response {
	id := jobreg.ID(rq.Param("id"))
	v, err := reg.Get(id, caller())
	if err != nil {
		return h.fail(rq, err)
	}
	var from int64
	if s := query(rq).Get("from"); s != "" {
		if from, err = strconv.ParseInt(s, 10, 64); err != nil || from < 0 {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "from is a byte offset"}
		}
	}
	r, err := reg.ReadAt(id, from, caller())
	if err != nil {
		return h.fail(rq, err)
	}
	watch(rq, TopicOutput, string(id))
	return answerJSON(struct {
		Job    View   `json:"job"`
		Output Output `json:"output"`
	}{viewOf(v), Output{From: r.From, To: r.To, Text: string(r.Text), Lossy: r.Lossy, State: r.Status}})
}

func (h handlers) cancel(rq *web.Request, reg jobreg.Registry) web.Response {
	f, bad := web.FormAs[*cancelForm](rq)
	if bad != nil {
		return bad
	}
	reason := f.Reason
	if reason == "" {
		reason = UserReason
	}
	k, err := reg.Kill(jobreg.ID(rq.Param("id")), caller(), reason)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Job            View `json:"job"`
		AlreadySettled bool `json:"alreadySettled,omitempty"`
	}{viewOf(k.View), k.AlreadySettled})
}

// watch registers the tab's interest in what the route drew, so its stream
// keeps the region current (api.md §6.2). A request with no tab (an API client)
// or a tab at its interest cap still gets its answer, only not the updates.
func watch(rq *web.Request, topic, key string) {
	_ = rq.Tab().Watch(topic, key)
}

func (h handlers) fail(rq *web.Request, err error) web.Response {
	switch {
	case errors.Is(err, jobreg.ErrNotFound), errors.Is(err, jobreg.ErrForeign):
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such job"}
	case errors.Is(err, jobreg.ErrClosed):
		return unavailable()
	}
	if h.d.Log != nil {
		h.d.Log("routes/jobs: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func unavailable() web.Response {
	return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the job registry is not running", RetryAfter: 1}
}

func answerJSON(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}
