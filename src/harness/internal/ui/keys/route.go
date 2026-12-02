package keys

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The rebinding action's route (api.md §6.1): a same-origin form POST behind the
// forgery check, admitted for any signed-in principal, who rebinds their own
// keymap only.
const (
	RouteName    = "keys.rebind"
	RoutePattern = "/keys"
)

// rebindForm is the rebinding form: FieldCommand and FieldChord; an empty or
// absent chord resets the command to its default.
type rebindForm struct {
	Command string `json:"command" dsh:"min=1"`
	Chord   string `json:"chord,omitempty"`
}

// Route is the rebinding action: it runs RebindForm for the request's principal
// and answers 204, after which the stream redraws #ui-keys. A refusal is a
// Problem in the request's language: a conflicting chord 409 naming the command
// that holds it, by label and id; a malformed or browser-kept chord 422; an
// unregistered command 404. The stored keymap is unchanged when it is refused.
func (r *Registry) Route(log func(string, ...any)) web.Route {
	if log == nil {
		log = func(string, ...any) {}
	}
	return web.Route{Name: RouteName, Method: http.MethodPost, Pattern: RoutePattern, Kind: web.Action,
		Access: access.Admitted(), Form: &rebindForm{}, Handle: func(rq *web.Request) web.Response {
			f, bad := web.FormAs[*rebindForm](rq)
			if bad != nil {
				return bad
			}
			err := r.RebindForm(rq.Context(), rq.Principal(), url.Values{FieldCommand: {f.Command}, FieldChord: {f.Chord}})
			if err == nil {
				return web.NoContent()
			}
			if p := r.refusal(rq, f, err); p != nil {
				return p
			}
			log("keys: %s: rebinding %s: %v", RouteName, f.Command, err)
			return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
		}}
}

// refusal is the Problem of a refused rebinding; nil for any other failure.
func (r *Registry) refusal(rq *web.Request, f *rebindForm, err error) *web.Problem {
	var conflict *ConflictError
	switch {
	case errors.As(err, &conflict):
		label := conflict.Owner
		r.mu.Lock()
		if o, ok := r.cmds[conflict.Owner]; ok {
			label = rq.Env().T(o.Label)
		}
		r.mu.Unlock()
		return &web.Problem{Status: http.StatusConflict, Key: msg.KeysConflict,
			Args: []any{string(conflict.Chord), label, conflict.Owner}, Reason: string(ReasonConflict)}
	case errors.Is(err, ErrInvalid):
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Key: msg.KeysInvalid,
			Args: []any{f.Chord}, Reason: string(ReasonInvalid)}
	case errors.Is(err, ErrUnknown):
		return &web.Problem{Status: http.StatusNotFound, Key: msg.KeysUnknown, Args: []any{f.Command},
			Reason: string(ReasonUnknown)}
	}
	return nil
}
