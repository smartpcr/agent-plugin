package ui

import (
	"fmt"
	"slices"
	"strings"
)

// Example is one state of a registered view drawn from fixed data
// (DH-D-UIKIT-10): each partial registers its examples next to its code; the
// gallery draws them, and the same examples are its golden fixtures and the
// accessibility lint's input.
type Example struct {
	// View is the registered view's name, State the example's name within it.
	View, State string
	render      func(Req) (SafeHTML, error)
}

// HTML draws the example for env.
func (e Example) HTML(env Req) (SafeHTML, error) { return e.render(env) }

var examples = struct {
	byKey map[string]Example
	order []string
}{byKey: map[string]Example{}}

// AddExample registers data as v's example named state. It is meant for
// package-level variables, so it panics on an unregistered view, a state that
// is not a lowercase word with hyphens, or a state v already has.
func AddExample[T any](v View[T], state string, data T) Example {
	if v.name == "" || v.render == nil {
		panic("ui: AddExample needs a registered view")
	}
	if state == "" || strings.Trim(state, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		panic(fmt.Sprintf("ui: view %q: example state %q is not lowercase letters, digits and hyphens", v.name, state))
	}
	registry.Lock()
	defer registry.Unlock()
	key := v.name + "/" + state
	if _, ok := examples.byKey[key]; ok {
		panic(fmt.Sprintf("ui: view %q has example %q twice", v.name, state))
	}
	e := Example{View: v.name, State: state, render: func(env Req) (SafeHTML, error) { return v.HTML(env, data) }}
	examples.byKey[key] = e
	examples.order = append(examples.order, key)
	return e
}

// Examples are the registered examples, by view name and then in registration
// order.
func Examples() []Example {
	registry.Lock()
	defer registry.Unlock()
	out := make([]Example, 0, len(examples.order))
	for _, k := range examples.order {
		out = append(out, examples.byKey[k])
	}
	slices.SortStableFunc(out, func(a, b Example) int { return strings.Compare(a.View, b.View) })
	return out
}
