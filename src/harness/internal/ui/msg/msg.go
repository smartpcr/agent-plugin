// Package msg is C66, the message catalogue (DH-D-UICORE-7): one typed Key per
// user-visible string, its English and Chinese text compiled in through embed.FS,
// and T, which draws a key in the language of the request (ui.Req.Lang, resolved
// on the host from the preference cookie, then Accept-Language, then English).
//
// Importing the package installs the catalogue as the ui.Req.T seam
// (ui.SetCatalogue), so host/web and host/stream, which may import no
// ui/<feature> package (rule 6), render Problem details through it.
package msg

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Key names one message; an alias of ui.MsgKey so a host package's key and a
// catalogue key are the same type.
type Key = ui.MsgKey

// The Problem details of host/web (Stages 2.2..2.5). host/web declares the same
// strings as ui.MsgKey; the catalogue test checks it draws only these.
const (
	WebForgeryOrigin        Key = "web.forgery.origin"
	WebForgeryToken         Key = "web.forgery.token"
	WebUploadNotMultipart   Key = "web.upload.not-multipart"
	WebBodyUnreadable       Key = "web.body.unreadable"
	WebBodyTooLarge         Key = "web.body.too-large"
	WebFormNotURLEncoded    Key = "web.form.not-urlencoded"
	WebFormUnparsable       Key = "web.form.unparsable"
	WebFormNoFields         Key = "web.form.no-fields"
	WebResourceNotFound     Key = "web.resource.not-found"
	WebHandlerTimeout       Key = "web.handler.timeout"
	WebSessionNotLive       Key = "web.session.not-live"
	WebSessionNoResume      Key = "web.session.no-resume"
	WebSessionResumeFailed  Key = "web.session.resume-failed"
	WebDownloadPrecondition Key = "web.download.precondition"
	WebDownloadRange        Key = "web.download.range"
	WebRouteChanged         Key = "web.route.changed"
)

// The Problem details of host/stream (Stages 2.6..2.8), declared there as
// ui.MsgKey too.
const (
	StreamTabMissing       Key = "stream.tab-missing"
	StreamStoreNotLoaded   Key = "stream.store-not-loaded"
	StreamReconnectTooFast Key = "stream.reconnect-too-fast"
)

// The Problem details of routes/workspaces (Stage 2.9).
const (
	WorkspacesOwnerOnly             Key = "workspaces.owner-only"
	WorkspacesNotACount             Key = "workspaces.not-a-count"
	WorkspacesSessionWorking        Key = "workspaces.session-working"
	WorkspacesDatabaseBusy          Key = "workspaces.database-busy"
	WorkspacesInteractionSettled    Key = "workspaces.interaction-settled"
	WorkspacesNoInteraction         Key = "workspaces.no-interaction"
	WorkspacesNoLiveGrants          Key = "workspaces.no-live-grants"
	WorkspacesNoInteractionRegistry Key = "workspaces.no-interaction-registry"
	WorkspacesNoGrantTable          Key = "workspaces.no-grant-table"
	WorkspacesNoLiveSessions        Key = "workspaces.no-live-sessions"
	WorkspacesNoWorkspaceRegistry   Key = "workspaces.no-workspace-registry"
	WorkspacesNoDocuments           Key = "workspaces.no-documents"
	WorkspacesNoArchiver            Key = "workspaces.no-archiver"
	WorkspacesNoDirectoryBrowser    Key = "workspaces.no-directory-browser"
)

// The Problem details of host/conversation (Stage 2.10): the six continuation
// failure codes and the commands' own refusals.
const (
	ConversationFailureEmptyResponse Key = "conversation.failure.empty-response"
	ConversationFailureRateLimit     Key = "conversation.failure.rate-limit"
	ConversationFailureServer        Key = "conversation.failure.server"
	ConversationFailureTimeout       Key = "conversation.failure.timeout"
	ConversationFailureTransport     Key = "conversation.failure.transport"
	ConversationFailureStreamClosed  Key = "conversation.failure.stream-closed"
	ConversationInvalid              Key = "conversation.invalid"
	ConversationNotContinuable       Key = "conversation.not-continuable"
	ConversationNotAvailableYet      Key = "conversation.not-available-yet"
	ConversationSubagentSession      Key = "conversation.subagent-session"
	ConversationWriterHeld           Key = "conversation.writer-held"
	ConversationNotFound             Key = "conversation.not-found"
	ConversationPreset               Key = "conversation.preset"
	ConversationInternal             Key = "conversation.internal"
)

var keys = []Key{
	WebForgeryOrigin, WebForgeryToken, WebUploadNotMultipart, WebBodyUnreadable, WebBodyTooLarge,
	WebFormNotURLEncoded, WebFormUnparsable, WebFormNoFields, WebResourceNotFound, WebHandlerTimeout,
	WebSessionNotLive, WebSessionNoResume, WebSessionResumeFailed, WebDownloadPrecondition, WebDownloadRange,
	WebRouteChanged,
	StreamTabMissing, StreamStoreNotLoaded, StreamReconnectTooFast,
	WorkspacesOwnerOnly, WorkspacesNotACount, WorkspacesSessionWorking, WorkspacesDatabaseBusy,
	WorkspacesInteractionSettled, WorkspacesNoInteraction, WorkspacesNoLiveGrants,
	WorkspacesNoInteractionRegistry, WorkspacesNoGrantTable, WorkspacesNoLiveSessions,
	WorkspacesNoWorkspaceRegistry, WorkspacesNoDocuments, WorkspacesNoArchiver, WorkspacesNoDirectoryBrowser,
	ConversationFailureEmptyResponse, ConversationFailureRateLimit, ConversationFailureServer,
	ConversationFailureTimeout, ConversationFailureTransport, ConversationFailureStreamClosed,
	ConversationInvalid, ConversationNotContinuable, ConversationNotAvailableYet, ConversationSubagentSession,
	ConversationWriterHeld, ConversationNotFound, ConversationPreset, ConversationInternal,
}

// Keys are the typed keys, in declaration order.
func Keys() []Key { return append([]Key(nil), keys...) }

//go:embed catalogue/*.json
var files embed.FS

// tables is each language's text by key, read from catalogue/<lang>.json.
var tables = load()

func load() map[string]map[Key]string {
	entries, err := files.ReadDir("catalogue")
	if err != nil {
		panic(fmt.Sprintf("msg: %v", err))
	}
	out := map[string]map[Key]string{}
	for _, e := range entries {
		b, err := files.ReadFile(path.Join("catalogue", e.Name()))
		if err != nil {
			panic(fmt.Sprintf("msg: %v", err))
		}
		t := map[Key]string{}
		if err := json.Unmarshal(b, &t); err != nil {
			panic(fmt.Sprintf("msg: catalogue %s: %v", e.Name(), err))
		}
		out[strings.TrimSuffix(e.Name(), ".json")] = t
	}
	return out
}

func init() { ui.SetCatalogue(lookup) }

// lookup is key's non-empty text in lang.
func lookup(lang string, key Key) (string, bool) {
	s, ok := tables[lang][key]
	return s, ok && s != ""
}

// Table is a copy of the catalogue of lang; nil for a language it lacks.
func Table(lang string) map[Key]string { return maps.Clone(tables[lang]) }

// T is key's text in req.Lang, else English, formatted with args.
func T(req ui.Req, key Key, args ...any) string { return req.T(key, args...) }
