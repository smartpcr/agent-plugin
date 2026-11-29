package prefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The preference route (docs/harness/areas/ui-core.md §6.2).
const (
	// RouteName is the route's name and access action.
	RouteName = "ui.pref"
	// RoutePattern is its path; {name} is the preference name, opaque.
	RoutePattern = "/ui/prefs/{name}"
	// KeyParam is the query parameter a Keyed preference's key comes in.
	KeyParam = "key"
)

// putForm is the route's body: the FormField fields of any preference's shape,
// read as text here and by the preference's own kinds in Store.SetForm.
type putForm struct {
	Value json.RawMessage `json:"value"`
}

// Routes is ui.pref, PUT /ui/prefs/{name}: it sets one declared preference of
// the calling principal from the form field value (value.<field> for a struct),
// a Keyed one for the query parameter key. It answers 204; an undeclared name is
// 404, a value of the wrong shape (or a key the preference does not take, or a
// missing one) is 422, and the stored value is then unchanged.
func Routes(s *Store) []web.Route {
	return []web.Route{{
		Name: RouteName, Method: http.MethodPut, Pattern: RoutePattern, Kind: web.Action,
		Access: access.On(access.Opaque("name")), Form: &putForm{},
		Handle: func(rq *web.Request) web.Response {
			var raw json.RawMessage
			if f, ok := rq.Form().(*putForm); ok {
				raw = f.Value
			}
			u := rq.URL()
			form, err := formValues(raw)
			if err == nil {
				err = s.SetForm(rq.Context(), rq.Principal(), rq.Param("name"), u.Query().Get(KeyParam), form)
			}
			return answer(err)
		},
	}}
}

func answer(err error) web.Response {
	switch {
	case err == nil:
		return web.NoContent()
	case errors.Is(err, ErrUnknown):
		return &web.Problem{Status: http.StatusNotFound, Reason: string(ReasonUnknown), Detail: err.Error()}
	case errors.Is(err, ErrInvalid):
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest,
			Reason: string(ReasonInvalid), Detail: err.Error()}
	default:
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
}

// formValues turns the route's decoded value back into the FormField fields it
// came from: text under value, a nested object under value.<field>, the
// repeated values of a list under value.
func formValues(raw json.RawMessage) (url.Values, error) {
	vals := url.Values{}
	if len(raw) == 0 {
		return vals, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, herr.Wrap(ReasonInvalid, err, "the form value")
	}
	flatten(vals, FormField, v)
	return vals, nil
}

func flatten(vals url.Values, at string, v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			flatten(vals, at+"."+k, e)
		}
	case []any:
		for _, e := range x {
			flatten(vals, at, e)
		}
	case string:
		vals.Add(at, x)
	case nil:
		vals.Add(at, "")
	default:
		vals.Add(at, fmt.Sprint(x))
	}
}
