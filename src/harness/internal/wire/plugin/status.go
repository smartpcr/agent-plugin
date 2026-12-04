package plugin

import (
	"fmt"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// State is where one installed plugin's process stands (extensions.md §6.3).
type State string

// The states of a plugin's process.
const (
	StateStarting           State = "starting"
	StateRunning            State = "running"
	StateRestarting         State = "restarting"
	StateWaitingGrant       State = "waiting-grant"
	StateWaitingCredentials State = "waiting-credentials"
	StateDisabled           State = "disabled"
	StateUnavailable        State = "unavailable"
	StateClosed             State = "closed"
	StateFailed             State = "failed"
	// StateStoppingUnconfirmed: a stop whose tree survived the ladder; no
	// replacement starts while it stands.
	StateStoppingUnconfirmed State = "stopping-unconfirmed"
)

// Stages a failed status names.
const (
	StageVerify = "verify" // the approved copy no longer matches its digest
	StageStart  = "start"  // the process failed to start
	// StageHandshake: the plugin answered initialize with a version or an
	// identity the host refuses; only a handshake timeout is retried.
	StageHandshake = "handshake"
	StageRestart   = "restart" // the restart budget is spent (closed)
)

// Status is one state with its details: Attempt and Next for restarting, Stage
// for failed and for closed by a spent budget, Reason for unavailable, failed
// and closed, Message for them.
type Status struct {
	State   State         `json:"state"`
	Attempt int           `json:"attempt,omitempty"`
	Next    time.Duration `json:"next,omitempty"`
	Stage   string        `json:"stage,omitempty"`
	Reason  string        `json:"reason,omitempty"`
	Message string        `json:"message,omitempty"`
}

// String renders the status as the listing shows it.
func (s Status) String() string {
	switch s.State {
	case StateRestarting:
		return fmt.Sprintf("restarting (attempt %d, next in %s)", s.Attempt, s.Next)
	case StateFailed:
		return fmt.Sprintf("failed (%s): %s", s.Stage, s.Message)
	case StateUnavailable:
		if s.Message != "" {
			return "unavailable: " + s.Message
		}
	case StateDisabled:
		if s.Message != "" {
			return "disabled by " + s.Message
		}
	}
	return string(s.State)
}

// Descriptor is what the host reports of one installed plugin: its identity,
// the approved copy, its grants and the state of its process.
type Descriptor struct {
	ID       ID           `json:"id"`
	Title    string       `json:"title,omitempty"`
	Version  string       `json:"version"`
	Protocol string       `json:"protocol"`
	Dir      string       `json:"dir"`  // the source directory
	Code     string       `json:"code"` // the approved copy the process runs from
	Digest   string       `json:"digest"`
	Trust    string       `json:"trust"`
	Granted  []Capability `json:"granted,omitempty"`
	Status   Status       `json:"status"`
	// Confinement is the confinement state of the running process; "" when none runs.
	Confinement string   `json:"confinement,omitempty"`
	Tools       []string `json:"tools,omitempty"`
	Skills      []string `json:"skills,omitempty"`
	// Restarts counts the automatic restarts since the last start or operator restart.
	Restarts int `json:"restarts"`
	// LastExit describes how the last process ended; "" before any ended.
	LastExit string `json:"lastExit,omitempty"`
	// Pid is the running process's id; 0 when none runs.
	Pid int `json:"pid,omitempty"`
}

// Clone is a copy of d that shares no slice with it.
func (d Descriptor) Clone() Descriptor {
	d.Granted = CloneGrants(d.Granted)
	d.Tools, d.Skills = slices.Clone(d.Tools), slices.Clone(d.Skills)
	return d
}

// StateChanged is notified on every change of a plugin's status (DH-D-EXT-4).
var StateChanged = cordis.NewEvent[Descriptor]("plugin.StateChanged")
