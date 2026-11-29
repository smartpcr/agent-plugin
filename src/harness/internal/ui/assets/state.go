package assets

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// State is one connection state #ui-state shows (architecture.md F5).
type State string

// The eight connection states, in the order the indicator lists them.
const (
	// Connecting is the first attempt after the page loaded.
	Connecting State = "connecting"
	// Live is an open stream.
	Live State = "live"
	// Reconnecting is waiting out a delay of the plan, or trying again.
	Reconnecting State = "reconnecting"
	// Stalled is the plan exhausted: no request is made until "try again".
	Stalled State = "stalled"
	// Parked is a stream the hub closed to free a connection; it stays parked
	// until the tab is focused again.
	Parked State = "parked"
	// Reset is refetching #main after the stream could not resume.
	Reset State = "reset"
	// Offline is the browser without a network; it reconnects once online.
	Offline State = "offline"
	// Stopped is a stream the page closed for good (it is being left).
	Stopped State = "stopped"
)

var states = []State{Connecting, Live, Reconnecting, Stalled, Parked, Reset, Offline, Stopped}

// States are the eight states, in order.
func States() []State { return append([]State(nil), states...) }

// labels are each state's catalogue key.
var labels = map[State]msg.Key{
	Connecting: msg.StateConnecting, Live: msg.StateLive, Reconnecting: msg.StateReconnecting,
	Stalled: msg.StateStalled, Parked: msg.StateParked, Reset: msg.StateReset,
	Offline: msg.StateOffline, Stopped: msg.StateStopped,
}

// Indicator is what #ui-state is drawn from: the state shown, the shell's
// composition epoch, the reconnect plan the script reads and whether it is hidden
// (a page drawn for script: the stream script reveals it when it starts, so a
// page without script never claims a connection). RetryMax, in milliseconds and
// drawn only when set, is the longest Retry-After a refused stream can carry: the
// script waits it when the browser does not report the refusal's own.
type Indicator struct {
	State    State
	Epoch    uint64
	GiveUp   int
	Plan     string
	RetryMax int64
	Hidden   bool
}

// NewIndicator is the indicator for giveUp attempts in state s, its plan from
// ReconnectPlan.
func NewIndicator(s State, epoch uint64, giveUp int) Indicator {
	return Indicator{State: s, Epoch: epoch, GiveUp: giveUp, Plan: Delays(ReconnectPlan(giveUp))}
}

type stateItem struct {
	State   State
	Label   msg.Key
	Current bool
}

type indicatorData struct {
	Indicator
	Items []stateItem
}

var views = template.Must(ui.Template("assets").Parse(`{{define "assets.state"}}` +
	`<div id="ui-state" role="status" aria-live="polite" aria-label="{{t "ui.state.label"}}" data-state="{{.State}}" data-epoch="{{.Epoch}}"` +
	` data-reconnect-delays="{{.Plan}}" data-reconnect-give-up="{{.GiveUp}}"{{if .RetryMax}} data-retry-after-max="{{.RetryMax}}"{{end}}{{if .Hidden}} hidden{{end}}>` +
	`{{range .Items}}<span class="ui-state-label" data-ui-state="{{.State}}"{{if not .Current}} hidden{{end}}>{{t .Label}}</span>{{end}}` +
	`<button type="button" class="ui-state-retry" data-ui-retry{{if ne .State "stalled"}} hidden{{end}}>{{t "ui.state.retry"}}</button>` +
	`</div>{{end}}`))

var stateView = ui.Register[indicatorData]("assets.state", views)

// HTML draws in for rq: every state's label, only the current one shown, and the
// "try again" button, shown only when stalled.
func (in Indicator) HTML(rq ui.Req) (ui.SafeHTML, error) {
	items := make([]stateItem, len(states))
	for i, s := range states {
		items[i] = stateItem{State: s, Label: labels[s], Current: s == in.State}
	}
	return stateView.HTML(rq, indicatorData{Indicator: in, Items: items})
}
