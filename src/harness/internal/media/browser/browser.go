// Package browser is the browser-use seam (document-browser-computer.md §6.1,
// DH-D-MEDIA-5): the provider contract, the one exclusive provider slot, one
// isolated browser per session, the approval listener and the navigation guard.
// The rules here do not depend on the provider: a provider implements Provider
// and fills the slot, and the model's tools (browser/tools) never change with it
// (DH-ADR-MEDIA-1). A website grant is A17's record (DH-ADR-33); this package
// only asks for one.
package browser

import (
	"context"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The outcome codes this seam owns (document-browser-computer.md §6.2).
const (
	ReasonUnavailable       herr.Reason = "browser/unavailable"
	ReasonBusy              herr.Reason = "browser/busy"
	ReasonUnknownTab        herr.Reason = "browser/unknown-tab"
	ReasonStaleReference    herr.Reason = "browser/stale-reference"
	ReasonNavigationRefused herr.Reason = "browser/navigation-refused"
	ReasonCredentialField   herr.Reason = "browser/credential-field"
	ReasonDownloadRefused   herr.Reason = "browser/download-refused"
	ReasonLost              herr.Reason = "browser/lost"
)

// Reasons lists every outcome code, for the declaration test.
var Reasons = []herr.Reason{
	ReasonUnavailable, ReasonBusy, ReasonUnknownTab, ReasonStaleReference,
	ReasonNavigationRefused, ReasonCredentialField, ReasonDownloadRefused, ReasonLost,
}

// The nine tools of the one catalogue (§6.2). Every name starts with
// tools.BrowserToolPrefix, the only tools whose subject may be a website.
const (
	ToolNavigate   = "browser_navigate"
	ToolTabs       = "browser_tabs"
	ToolSnapshot   = "browser_snapshot"
	ToolScreenshot = "browser_screenshot"
	ToolClick      = "browser_click"
	ToolType       = "browser_type"
	ToolPressKey   = "browser_press_key"
	ToolScroll     = "browser_scroll"
	ToolWaitFor    = "browser_wait_for"
)

// ToolNames lists the catalogue in a fixed order.
var ToolNames = []string{
	ToolNavigate, ToolTabs, ToolSnapshot, ToolScreenshot, ToolClick,
	ToolType, ToolPressKey, ToolScroll, ToolWaitFor,
}

// Mode is how the service reaches a browser.
type Mode string

const (
	// ModeLaunch starts a fresh, isolated browser per session.
	ModeLaunch Mode = "launch"
	// ModeAttach connects to the user's own browser; every origin asks.
	ModeAttach Mode = "attach"
)

// Downloads is what a browser does with a download (document-browser-computer.md
// §6.1 (b), §6.2).
type Downloads string

// DownloadsDeny refuses every download, the default and for now the only mode:
// no file is saved, and the call that caused it fails with
// browser/download-refused.
const DownloadsDeny Downloads = "deny"

// State is the slot's state.
type State string

const (
	StateAvailable   State = "available"
	StateUnavailable State = "unavailable"
)

// Info is what a provider says of itself.
type Info struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Status is the seam as the status view sees it.
type Status struct {
	State    State  `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Provider string `json:"provider,omitempty"`
	Version  string `json:"version,omitempty"`
	Mode     Mode   `json:"mode"`
	// Open counts the browsers open now, Unclosed those of them whose Close
	// failed and is retried.
	Open     int `json:"open"`
	Unclosed int `json:"unclosed,omitempty"`
}

// DocumentRequest is one top-level document request a provider is about to
// make. Initiator is the canonical origin of the page that caused it ("" for a
// navigation the model asked for); Form says it submits a form.
type DocumentRequest struct {
	URL       string
	Initiator string
	Form      bool
}

// NavigationGuard is the service's check of one document request. A provider
// calls it before every top-level document request it makes, the first one,
// each redirect, and each one a click, a key or a form submission causes, and
// does not make a request it refuses.
type NavigationGuard func(ctx context.Context, req DocumentRequest) error

// OpenRequest is what a provider opens one session's browser for.
// AttachEndpoint is the configured endpoint of the user's browser, the one
// attach mode connects to. Downloads is the configured download mode.
type OpenRequest struct {
	Session        agent.Ref
	Mode           Mode
	AttachEndpoint string
	Downloads      Downloads
	Guard          NavigationGuard
}

// Provider fills the one slot.
type Provider interface {
	Info() Info
	// Open starts (launch) or connects to (attach) the session's browser. On an
	// error nothing is left running.
	//
	// Under DownloadsDeny, or a Downloads mode the provider does not implement,
	// the browser saves no file: a navigation, click, key or form submission
	// whose response is a download is cancelled before anything is written,
	// the tab keeps the page it showed, and the call fails with
	// browser/download-refused (ReasonDownloadRefused).
	Open(ctx context.Context, req OpenRequest) (Browser, error)
}

// TabAction is what browser_tabs does.
type TabAction string

const (
	TabList   TabAction = "list"
	TabNew    TabAction = "new"
	TabSelect TabAction = "select"
	TabClose  TabAction = "close"
)

// TabOp is one browser_tabs request; Tab names the tab of select and close.
type TabOp struct {
	Action TabAction
	Tab    string
}

// Tab is one open tab.
type Tab struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Active bool   `json:"active,omitempty"`
}

// Page is what a tab shows. Origin is the canonical origin of URL ("" when it
// has none); HasCredentialField says a password or one-time-code field is on
// the page, which makes its origin signed-in for the session.
type Page struct {
	Tab                string `json:"tab"`
	URL                string `json:"url"`
	Origin             string `json:"origin"`
	Title              string `json:"title"`
	HasCredentialField bool   `json:"hasCredentialField,omitempty"`
}

// SnapshotOptions bounds a snapshot: it holds at most MaxNodes accessibility
// nodes (the service always sets it, at most snapshotMaxNodes).
type SnapshotOptions struct{ MaxNodes int }

// Snapshot is a tab's accessibility text. Every actionable element carries a
// ref, valid until the next snapshot of the tab; Credential lists the refs of
// password and one-time-code fields, which nothing may type into. A provider
// sets Truncated when it stopped at MaxNodes with nodes of the page left out,
// so that an element missing from Text is not taken to be absent.
type Snapshot struct {
	Page       Page     `json:"page"`
	Text       string   `json:"text"`
	Refs       []string `json:"refs"`
	Credential []string `json:"credential,omitempty"`
	Truncated  bool     `json:"truncated,omitempty"`
}

// ShotOptions shapes a screenshot.
type ShotOptions struct{ FullPage bool }

// Image is one screenshot.
type Image struct {
	MIME          string
	Data          []byte
	Width, Height int
}

// Target is an element ref from the tab's last snapshot, or (Ref empty) a point
// in its last screenshot.
type Target struct {
	Ref  string `json:"ref,omitempty"`
	X, Y int
}

// Condition is what browser_wait_for waits for: Text to appear, or (Gone) to
// disappear, within Timeout.
type Condition struct {
	Text    string
	Gone    bool
	Timeout time.Duration
}

// Browser is one session's browser. A tab of "" is the active tab. A result
// says input was delivered, never that it had the intended effect.
type Browser interface {
	Tabs(ctx context.Context, op TabOp) ([]Tab, error)
	Page(ctx context.Context, tab string) (Page, error)
	Navigate(ctx context.Context, tab, url string) (Page, error)
	Snapshot(ctx context.Context, tab string, o SnapshotOptions) (Snapshot, error)
	Screenshot(ctx context.Context, tab string, o ShotOptions) (Image, error)
	Click(ctx context.Context, tab string, t Target) error
	Type(ctx context.Context, tab string, t Target, text string, submit bool) error
	PressKey(ctx context.Context, tab, key string) error
	Scroll(ctx context.Context, tab string, t Target, dx, dy int) error
	WaitFor(ctx context.Context, tab string, c Condition) error
	// Close stops a launched browser and removes its profile, or disconnects
	// from an attached one.
	Close(ctx context.Context) error
}

// Versioned is a Browser that knows the version of what it runs on, learnt as
// it opened (a server's handshake); the seam records that version, not the
// provider's Info, for the session.
type Versioned interface {
	Version() string
}

// Service is the seam provided under Key by browser.service.
type Service interface {
	// Register fills the slot with p. A second registration fails while the
	// first is held or closing, even under the same name; release waits for
	// every browser being opened, closes every open browser before it returns,
	// and is safe to call more than once.
	Register(p Provider) (release func(), err error)
	Status() Status
	// For is session's browser, opened on first use. Its calls never overlap.
	For(ctx context.Context, session agent.Ref) (Browser, error)
}

// Key is the key browser.service provides its Service under.
var Key = cordis.NewServiceKey[Service]("browser.service")

// StatusChanged is notified with the new Status each time the slot, a browser
// or the provider's state changes (document-browser-computer.md §6.2).
var StatusChanged = cordis.NewEvent[Status]("browser.StatusChanged")

// Lifecycle is what happened to a session's browser.
type Lifecycle string

// The lifecycle steps browser/state records.
const (
	Opened Lifecycle = "opened"
	Closed Lifecycle = "closed"
	Lost   Lifecycle = "lost"
)

// StateRecord is the browser/state payload: one step of a session's browser,
// with the provider, mode and browser version it ran under.
type StateRecord struct {
	State    Lifecycle `json:"state"`
	Provider string    `json:"provider,omitempty"`
	Mode     Mode      `json:"mode,omitempty"`
	Version  string    `json:"version,omitempty"`
}

// StateType is browser/state, the one durable event of this seam: log-only and
// ignorable, so that after a resume or a fork the first browser result can say
// earlier pages and logins are gone.
var StateType = event.MustDefine(event.Default(), event.Spec[StateRecord]{Name: "browser/state", Version: 1,
	Ignorable: true, Detached: true,
	Validate: func(r StateRecord) error {
		if r.State != Opened && r.State != Closed && r.State != Lost {
			return fmt.Errorf("browser/state %q is not opened, closed or lost", r.State)
		}
		return nil
	}})

// Journal keeps browser/state in a session's log.
type Journal interface {
	// Record appends r to session's log.
	Record(ctx context.Context, session agent.Ref, r StateRecord) error
	// Recorded says whether session's log, a resumed or forked one's included,
	// already holds a browser/state event.
	Recorded(ctx context.Context, session agent.Ref) (bool, error)
}

// ResetNotice is the first result of a fresh browser in a session whose log
// shows an earlier one: a resume, a fork, a lost or an idle-closed browser.
const ResetNotice = "This is a fresh browser: the session's earlier browser is gone, and with it its pages, tabs and logins. Navigate again; sign-ins must be repeated."

// UnknownNotice is the first result of a fresh browser whose session log could
// not be read: an earlier browser may have existed, so the model is not told
// there was none.
const UnknownNotice = "This is a fresh browser. Whether this session had an earlier browser could not be checked; if it did, its pages, tabs and logins are gone. Navigate again; sign-ins may need to be repeated."

// Unavailable is the browser/unavailable error: what is missing and what to do.
func Unavailable(cause string) error {
	return herr.New(ReasonUnavailable, fmt.Sprintf(
		"Browser use is not available: %s. An operator must install a browser-use provider and name it in the configuration. Tell the user; do not try to browse by other means.", cause))
}
