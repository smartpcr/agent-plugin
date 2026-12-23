// Package computer is the computer-use seam (document-browser-computer.md
// §6.1, DH-D-MEDIA-6): the provider contract and profile, the one exclusive
// provider slot, the per-session record of the latest application and window
// listing, application grants, refused targets and the desktop lease. The
// harness contains no provider (DH-ADR-19, DH-ADR-MEDIA-6): the slot is filled
// only by area X4's adapter (x.computermcp) in front of an operator-installed
// MCP server that meets Profile. An application grant is A17's record; this
// package only asks for one.
package computer

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The outcome codes this seam owns (document-browser-computer.md §6.2).
const (
	ReasonUnavailable    herr.Reason = "computer/unavailable"
	ReasonBusy           herr.Reason = "computer/busy"
	ReasonStaleReference herr.Reason = "computer/stale-reference"
	ReasonTargetRefused  herr.Reason = "computer/target-refused"
	ReasonUnsupported    herr.Reason = "computer/unsupported"
	ReasonLost           herr.Reason = "computer/lost"
)

// Reasons lists every outcome code, for the declaration test.
var Reasons = []herr.Reason{
	ReasonUnavailable, ReasonBusy, ReasonStaleReference, ReasonTargetRefused, ReasonUnsupported, ReasonLost,
}

// ToolPrefix starts the name of every computer-use tool.
const ToolPrefix = "computer_"

// The eight tools of the one catalogue (§6.2). Every tool but the first takes
// app and window, both from the session's latest listing.
const (
	ToolListApps    = "computer_list_apps"
	ToolListWindows = "computer_list_windows"
	ToolSnapshot    = "computer_snapshot"
	ToolScreenshot  = "computer_screenshot"
	ToolClick       = "computer_click"
	ToolType        = "computer_type"
	ToolKey         = "computer_key"
	ToolScroll      = "computer_scroll"
)

// ToolNames lists the catalogue in a fixed order.
var ToolNames = []string{
	ToolListApps, ToolListWindows, ToolSnapshot, ToolScreenshot, ToolClick, ToolType, ToolKey, ToolScroll,
}

// Requirement is one row of the provider profile.
type Requirement struct {
	N    int
	Must string
}

// Profile is what an external MCP server must offer to be a computer-use
// provider (§6.2). A server that meets 1 and 6 to 8 only registers with
// TargetingNone; one that meets less is not a provider.
var Profile = []Requirement{
	{1, "speak MCP on standard input and output, started from a configured command and args with no shell, and report a name and version"},
	{2, "list running applications: an identifier valid while the server runs, a display name and, where the system has one, a stable identity"},
	{3, "list one application's windows: identifier, title, size"},
	{4, "observe one window: an accessibility tree whose actionable elements carry references, and a screenshot of that window only"},
	{5, "deliver input to one window at an element reference or a point in its screenshot: click, type text, press keys, scroll"},
	{6, "report delivery and not effect, and a stale reference, a vanished window or a missing permission as an error, without opening a system prompt"},
	{7, "honour MCP cancellation, and exit when its input closes"},
	{8, "need nothing else from the host: no sampling, no elicitation, no harness-specific method"},
}

// Targeting is what a provider can aim at.
type Targeting string

const (
	// TargetingWindow aims every call at one window of one application.
	TargetingWindow Targeting = "window"
	// TargetingNone has whole-screen capture and global input only: the one
	// application and window is DesktopID, and its grant is the entire desktop.
	TargetingNone Targeting = "none"
)

// DesktopID is the single application, window and identity of a TargetingNone
// provider.
const DesktopID = "desktop"

// State is the slot's state.
type State string

const (
	StateAvailable   State = "available"
	StateUnavailable State = "unavailable"
)

// Info is what a provider says of itself. Name must not contain a colon: it is
// the provider half of an application grant. An empty Targeting is window.
type Info struct {
	Name      string    `json:"name"`
	Version   string    `json:"version,omitempty"`
	Targeting Targeting `json:"targeting,omitempty"`
}

// Status is the seam as the status view sees it. Unconfined says desktop
// control bypasses file confinement while a provider is registered.
type Status struct {
	State       State     `json:"state"`
	Reason      string    `json:"reason,omitempty"`
	Provider    string    `json:"provider,omitempty"`
	Version     string    `json:"version,omitempty"`
	Targeting   Targeting `json:"targeting,omitempty"`
	LeaseHolder string    `json:"leaseHolder,omitempty"`
	Unconfined  bool      `json:"unconfined,omitempty"`
}

// AppID is a provider's identifier of a running application, valid while the
// provider runs.
type AppID string

// Kind is what the provider or the seam knows an application to be; the
// guard refuses some kinds (§6.2, DH-ADR-CUADRIVER-2 (d)).
type Kind string

const (
	KindOrdinary        Kind = ""
	KindTerminal        Kind = "terminal"
	KindPasswordManager Kind = "password-manager"
	KindSystemPrompt    Kind = "system-prompt"
	KindHarness         Kind = "harness"
)

// App is one running application. Identity is its stable identity (a bundle
// identifier or an executable path), what a grant names.
type App struct {
	ID       AppID  `json:"id"`
	Name     string `json:"name"`
	Identity string `json:"identity"`
	Kind     Kind   `json:"kind,omitempty"`
}

// Window is one window of an application.
type Window struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Width, Height int
}

// WindowRef names a window and the application it was listed under.
type WindowRef struct {
	App    AppID
	Window string
}

// SnapshotOptions bounds a snapshot.
type SnapshotOptions struct{ MaxNodes, MaxDepth int }

// Tree is a window's accessibility text; every actionable element carries a
// ref, valid until the next snapshot of the window.
type Tree struct {
	Text string   `json:"text"`
	Refs []string `json:"refs"`
}

// Image is one screenshot of one window.
type Image struct {
	MIME          string
	Data          []byte
	Width, Height int
}

// Target is an element ref from the window's last snapshot, or (Ref empty) a
// point in its last screenshot.
type Target struct {
	Ref  string `json:"ref,omitempty"`
	X, Y int
}

// Provider fills the one slot. A result says input was delivered, never that
// it had the intended effect.
type Provider interface {
	Info() Info
	Apps(ctx context.Context) ([]App, error)
	Windows(ctx context.Context, app AppID) ([]Window, error)
	Snapshot(ctx context.Context, w WindowRef, o SnapshotOptions) (Tree, error)
	Screenshot(ctx context.Context, w WindowRef) (Image, error)
	Click(ctx context.Context, w WindowRef, t Target) error
	Type(ctx context.Context, w WindowRef, t Target, text string) error
	Key(ctx context.Context, w WindowRef, chord string) error
	Scroll(ctx context.Context, w WindowRef, t Target, dx, dy int) error
	Close(ctx context.Context) error
}

// Reporter is a provider that registers before it can serve, such as one over
// a program it starts: while its own Status is unavailable the seam's is too,
// with its reason, and its version and status line are the seam's. Register
// calls Watch once with a function to call after each change of that Status,
// which publishes StatusChanged.
type Reporter interface {
	Status() Status
	Watch(changed func())
}

// Desktop is one session's access to the desktop through the seam: listings
// are recorded, a window or ref not in the session's latest listing or
// snapshot is computer/stale-reference, a refused target is
// computer/target-refused, and every call holds the session's desktop lease.
type Desktop interface {
	Apps(ctx context.Context) ([]App, error)
	Windows(ctx context.Context, app AppID) ([]Window, error)
	Snapshot(ctx context.Context, w WindowRef, o SnapshotOptions) (Tree, error)
	Screenshot(ctx context.Context, w WindowRef) (Image, error)
	Click(ctx context.Context, w WindowRef, t Target) error
	Type(ctx context.Context, w WindowRef, t Target, text string) error
	Key(ctx context.Context, w WindowRef, chord string) error
	Scroll(ctx context.Context, w WindowRef, t Target, dx, dy int) error
}

// Service is the seam provided under Key by computer.service.
type Service interface {
	// Register fills the slot with p. A second registration fails while the
	// first is held or closing, even under the same name; release waits for
	// every running call and closes p. When p's Close fails the slot stays
	// held and Status says so; calling release again retries the Close, and
	// once one succeeds further calls do nothing.
	Register(p Provider) (release func(), err error)
	Status() Status
	// For is session's access to the desktop. It takes the desktop lease for
	// the session's current turn, held until the turn/end of that turn (or of a
	// later turn that used the desktop) commits or the session closes; while
	// another session, in this or another dsh process, holds it the answer is
	// computer/busy and nothing waits.
	For(ctx context.Context, session agent.Ref) (Desktop, error)
}

// Key is the key computer.service provides its Service under.
var Key = cordis.NewServiceKey[Service]("computer.service")

// StatusChanged is notified with the new Status when the slot or the desktop
// lease changes (§6.2 Events).
var StatusChanged = cordis.NewEvent[Status]("computer.StatusChanged")

// NoProvider is the cause Unavailable gives when the slot is empty.
const NoProvider = "no computer-use provider is installed"

// Unavailable is the computer/unavailable error: the fixed sentence of §6.2
// with cause, naming the configuration entry that installs a provider.
func Unavailable(cause string) error {
	return herr.New(ReasonUnavailable, fmt.Sprintf(
		"Computer use is not available: %s. An operator must install an MCP server that provides desktop control and name it in the configuration (the x.computermcp entry). Tell the user; do not try to control the desktop by other means.", cause))
}
