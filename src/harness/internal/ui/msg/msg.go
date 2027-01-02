// Package msg is C66, the message catalogue (DH-D-UICORE-7): one typed Key per
// user-visible string, its English and Chinese text compiled in through embed.FS,
// and T, which draws a key in the language of the request (ui.Req.Lang, resolved
// on the host from the language the signed-in principal stored, then the lang
// cookie, then Accept-Language, then English).
// Catalog (C237, DH-D-UICORE-10) adds upstream's six further languages, each a
// partial catalogue that falls back to English.
//
// Importing the package installs the catalogue as the ui.Req.T seam
// (ui.SetCatalogue) and its languages as the ui.Offered seam (ui.SetLanguages),
// so host/web and host/stream, which may import no ui/<feature> package (rule
// 6), render Problem details through it and serve every offered language.
package msg

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Key names one message; an alias of ui.MsgKey so a host package's key and a
// catalogue key are the same type.
type Key = ui.MsgKey

// The Problem details and pages of host/web (Stages 2.2..2.5). host/web declares the same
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
	WebFormInvalid          Key = "web.form.invalid"
	WebAccessNoPolicy       Key = "web.access.no-policy"
	WebAccessDenied         Key = "web.access.denied"
	WebRefuseSource         Key = "web.refuse.source"
	WebRefuseHost           Key = "web.refuse.host"
	WebRefuseUntrustedPeer  Key = "web.refuse.untrusted-peer"
	WebRefuseTokenParameter Key = "web.refuse.token-parameter"
	WebRefuseOrigin         Key = "web.refuse.origin"
	WebRefuseUnauthorized   Key = "web.refuse.unauthorized"
	WebRefuseDenied         Key = "web.refuse.denied"
	WebRefuseStarting       Key = "web.refuse.starting"
	WebRefuseInternal       Key = "web.refuse.internal"
	WebRefuseOther          Key = "web.refuse.other"
	WebProblemRequest       Key = "web.problem.request"
	WebOnward               Key = "web.onward"
)

// The explanations of one form issue (web.form.invalid's parameter), each taking
// the field's path first, and the separator between issues.
const (
	WebFormIssueRequired  Key = "web.form.issue.required"
	WebFormIssueUnknown   Key = "web.form.issue.unknown"
	WebFormIssueType      Key = "web.form.issue.type"
	WebFormIssueEnum      Key = "web.form.issue.enum"
	WebFormIssueTooShort  Key = "web.form.issue.too-short"
	WebFormIssueTooLong   Key = "web.form.issue.too-long"
	WebFormIssueTooSmall  Key = "web.form.issue.too-small"
	WebFormIssueTooLarge  Key = "web.form.issue.too-large"
	WebFormIssueAbove     Key = "web.form.issue.above"
	WebFormIssueBelow     Key = "web.form.issue.below"
	WebFormIssuePattern   Key = "web.form.issue.pattern"
	WebFormIssueOther     Key = "web.form.issue.other"
	WebFormIssueSeparator Key = "web.form.issue.separator"
)

// The status texts of a Problem page, one per status a Problem may carry.
const (
	WebStatus400 Key = "web.status.400"
	WebStatus401 Key = "web.status.401"
	WebStatus403 Key = "web.status.403"
	WebStatus404 Key = "web.status.404"
	WebStatus405 Key = "web.status.405"
	WebStatus409 Key = "web.status.409"
	WebStatus412 Key = "web.status.412"
	WebStatus413 Key = "web.status.413"
	WebStatus416 Key = "web.status.416"
	WebStatus422 Key = "web.status.422"
	WebStatus429 Key = "web.status.429"
	WebStatus500 Key = "web.status.500"
	WebStatus503 Key = "web.status.503"
)

// The Problem details of host/stream (Stages 2.6..2.8), declared there as
// ui.MsgKey too.
const (
	StreamTabMissing       Key = "stream.tab-missing"
	StreamStoreNotLoaded   Key = "stream.store-not-loaded"
	StreamReconnectTooFast Key = "stream.reconnect-too-fast"
	StreamBadCursor        Key = "stream.bad-cursor"
)

// The Problem details of routes/workspaces (Stage 2.9).
const (
	WorkspacesOwnerOnly             Key = "workspaces.owner-only"
	WorkspacesNotACount             Key = "workspaces.not-a-count"
	WorkspacesSessionWorking        Key = "workspaces.session-working"
	WorkspacesArchived              Key = "workspaces.archived"
	WorkspacesUndo                  Key = "workspaces.undo"
	WorkspacesRestored              Key = "workspaces.restored"
	WorkspacesStopTitle             Key = "workspaces.stop-title"
	WorkspacesStopBody              Key = "workspaces.stop-body"
	WorkspacesStopArchive           Key = "workspaces.stop-archive"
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
	WorkspacesNoMenus               Key = "workspaces.no-menus"
)

// The refusals of storage/workspace, host/dirbrowse, the interaction registry
// and the grant table, by reason; each explains the refusal with no parameter,
// the refusal's own text going to the log.
const (
	WorkspacesWorkspaceNotFound Key = "workspaces.refused.workspace-not-found"
	WorkspacesNoSession         Key = "workspaces.refused.no-session"
	WorkspacesWorkspaceExists   Key = "workspaces.refused.workspace-exists"
	WorkspacesSessionActive     Key = "workspaces.refused.session-active"
	WorkspacesArchiveConflict   Key = "workspaces.refused.archive-conflict"
	WorkspacesNotADirectory     Key = "workspaces.refused.not-a-directory"
	WorkspacesWorkspaceInvalid  Key = "workspaces.refused.workspace-invalid"
	WorkspacesOutsideWorkspace  Key = "workspaces.refused.outside-workspace"
	WorkspacesOutsideRoots      Key = "workspaces.refused.outside-roots"
	WorkspacesDirectoryDenied   Key = "workspaces.refused.directory-denied"
	WorkspacesDirectoryNotFound Key = "workspaces.refused.directory-not-found"
	WorkspacesDirectoryExists   Key = "workspaces.refused.directory-exists"
	WorkspacesDirectoryInvalid  Key = "workspaces.refused.directory-invalid"
	WorkspacesHumanSettled      Key = "workspaces.refused.interaction-settled"
	WorkspacesHumanUnknown      Key = "workspaces.refused.interaction-unknown"
	WorkspacesGrantNotFound     Key = "workspaces.refused.grant-not-found"
	WorkspacesHumanNotYours     Key = "workspaces.refused.interaction-not-yours"
	WorkspacesHumanInvalid      Key = "workspaces.refused.interaction-invalid"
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
	ConversationUnknownModel         Key = "conversation.unknown-model"
	ConversationSubagentSession      Key = "conversation.subagent-session"
	ConversationWriterHeld           Key = "conversation.writer-held"
	ConversationNotFound             Key = "conversation.not-found"
	ConversationPreset               Key = "conversation.preset"
	ConversationInternal             Key = "conversation.internal"
)

// The page shell's own text (Stage 3.2) and the S19 page titles.
const (
	ShellProduct         Key = "shell.product"
	ShellSkip            Key = "shell.skip"
	ShellNav             Key = "shell.nav"
	ShellAside           Key = "shell.aside"
	ShellNotices         Key = "shell.notices"
	ShellUnavailable     Key = "shell.unavailable"
	ShellReleaseChanged  Key = "shell.release.changed"
	ShellReleaseReload   Key = "shell.release.reload"
	SessionsTitleHome    Key = "sessions.title.home"
	SessionsTitleSession Key = "sessions.title.session"
)

// The kit's standard labels (Stage 3.9, DH-D-UIKIT-1), in the kit namespace.
const (
	KitClose       Key = "kit.close"
	KitCancel      Key = "kit.cancel"
	KitCopy        Key = "kit.copy"
	KitCopied      Key = "kit.copied"
	KitMoreActions Key = "kit.more-actions"
	KitShowMore    Key = "kit.show-more"
	KitFilter      Key = "kit.filter"
	KitResults     Key = "kit.results"
	KitUnavailable Key = "kit.unavailable"
	KitNoActions   Key = "kit.no-actions"
	KitDockClose   Key = "kit.dock.close"
	KitDockSplit   Key = "kit.dock.split"
	KitDockMerge   Key = "kit.dock.merge"
	KitDockMove    Key = "kit.dock.move"
	KitDockOneTab  Key = "kit.dock.one-tab"
	KitMoreFor     Key = "kit.more-for"
	KitMenuFailed  Key = "kit.menu-failed"
)

// The notice internal/ui/render appends once when it cut model or tool text at
// a render.Config bound (Stage 4.1).
const (
	RenderTruncated Key = "render.truncated"
)

// The component inventory's fragment (Stage 3.5, C69): its headings, columns,
// entry kinds, empty state, and the plugin section held open until EXT-4 (H-9).
const (
	InventoryTitle                  Key = "inventory.title"
	InventoryComponents             Key = "inventory.components"
	InventoryColumnComponent        Key = "inventory.column.component"
	InventoryColumnKind             Key = "inventory.column.kind"
	InventoryColumnName             Key = "inventory.column.name"
	InventoryColumnBundle           Key = "inventory.column.bundle"
	InventoryKindComponent          Key = "inventory.kind.component"
	InventoryKindRoute              Key = "inventory.kind.route"
	InventoryKindRegion             Key = "inventory.kind.region"
	InventoryKindSource             Key = "inventory.kind.source"
	InventoryKindIsland             Key = "inventory.kind.island"
	InventoryKindContribution       Key = "inventory.kind.contribution"
	InventoryEmpty                  Key = "inventory.empty"
	InventoryPlugins                Key = "inventory.plugins"
	InventoryPluginsNotAvailableYet Key = "inventory.plugins.not-available-yet"
	InventoryPluginsAttached        Key = "inventory.plugins.attached"
)

// The connection indicator #ui-state (Stage 3.3): its name, each state's label
// and the stalled state's button.
const (
	StateLabel        Key = "ui.state.label"
	StateConnecting   Key = "ui.state.connecting"
	StateLive         Key = "ui.state.live"
	StateReconnecting Key = "ui.state.reconnecting"
	StateStalled      Key = "ui.state.stalled"
	StateParked       Key = "ui.state.parked"
	StateReset        Key = "ui.state.reset"
	StateOffline      Key = "ui.state.offline"
	StateStopped      Key = "ui.state.stopped"
	StateRetry        Key = "ui.state.retry"
)

// The transcript's own text (Stage 4.3, C79): the row of a node that could not
// be drawn and the control that loads earlier nodes.
const (
	TranscriptFailed  Key = "transcript.failed"
	TranscriptEarlier Key = "transcript.earlier"
)

// The user-text view's text (Stage 8.4, C152): the title of a masked credential.
const UsertextMasked Key = "usertext.masked"

// A remote image's slot (Stage 8.4, C153): the button that loads it after a
// click, and why a load failed or was refused.
const (
	RemoteimageLoad    Key = "remoteimage.load"
	RemoteimageFailed  Key = "remoteimage.failed"
	RemoteimageRefused Key = "remoteimage.refused"
)

// A reasoning block's translation toolbar (Stage 10.2, C231): the switch, the
// retry, and the status line of each state.
const (
	TranslateToolbar         Key = "translate.toolbar"
	TranslateNone            Key = "translate.none"
	TranslateSettings        Key = "translate.settings"
	TranslateUnavailable     Key = "translate.unavailable"
	TranslateFailed          Key = "translate.failed"
	TranslateTranslating     Key = "translate.translating"
	TranslateTranslated      Key = "translate.translated"
	TranslateUnwritable      Key = "translate.unwritable"
	TranslateIdle            Key = "translate.idle"
	TranslateOriginalOnly    Key = "translate.original-only"
	TranslateViewOriginal    Key = "translate.view-original"
	TranslateViewTranslation Key = "translate.view-translation"
	TranslateRetry           Key = "translate.retry"
)

// The optional bundles as the feature guide's catalogue names them (Stage
// 10.3, C233): each group's title and description, keyed by the group id
// without its "x." prefix.
const (
	FeatureGuideReasoningTranslation     Key = "feature-guide.reasoning-translation"
	FeatureGuideReasoningTranslationDesc Key = "feature-guide.reasoning-translation.description"
	FeatureGuideFeatureGuide             Key = "feature-guide.feature-guide"
	FeatureGuideFeatureGuideDesc         Key = "feature-guide.feature-guide.description"
	FeatureGuideBrowser                  Key = "feature-guide.browser"
	FeatureGuideBrowserDesc              Key = "feature-guide.browser.description"
	FeatureGuideComputerMCP              Key = "feature-guide.computermcp"
	FeatureGuideComputerMCPDesc          Key = "feature-guide.computermcp.description"
	FeatureGuideHooks                    Key = "feature-guide.hooks"
	FeatureGuideHooksDesc                Key = "feature-guide.hooks.description"
	FeatureGuideWorktree                 Key = "feature-guide.worktree"
	FeatureGuideWorktreeDesc             Key = "feature-guide.worktree.description"
	FeatureGuideForge                    Key = "feature-guide.forge"
	FeatureGuideForgeDesc                Key = "feature-guide.forge.description"
	ForgeTitle                           Key = "forge.title"
	ForgeEmpty                           Key = "forge.empty"
	ForgeRefresh                         Key = "forge.refresh"
	ForgeAdd                             Key = "forge.add"
	ForgeAddURL                          Key = "forge.add.url"
	ForgeRemove                          Key = "forge.remove"
	ForgeRemoved                         Key = "forge.removed"
	ForgeUndo                            Key = "forge.undo"
	ForgeAddressUnknown                  Key = "forge.address-unknown"
	ForgeNotBound                        Key = "forge.not-bound"
	ForgeChanges                         Key = "forge.changes"
	ForgeAsk                             Key = "forge.ask"
	ForgeAskText                         Key = "forge.ask.text"
	ForgeAskOff                          Key = "forge.ask.off"
	ForgeLoading                         Key = "forge.loading"
	ForgeNoProvider                      Key = "forge.no-provider"
	ForgeReadFailed                      Key = "forge.read-failed"
	ForgeLookupFailed                    Key = "forge.lookup-failed"
	ForgeUnknown                         Key = "forge.unknown"
	ForgeStateOpen                       Key = "forge.state.open"
	ForgeStateDraft                      Key = "forge.state.draft"
	ForgeStateClosed                     Key = "forge.state.closed"
	ForgeStateMerged                     Key = "forge.state.merged"
	ForgeChecksNone                      Key = "forge.checks.none"
	ForgeChecksPending                   Key = "forge.checks.pending"
	ForgeChecksPassing                   Key = "forge.checks.passing"
	ForgeChecksFailing                   Key = "forge.checks.failing"
	ForgeReviewNone                      Key = "forge.review.none"
	ForgeReviewRequired                  Key = "forge.review.required"
	ForgeReviewApproved                  Key = "forge.review.approved"
	ForgeReviewChanges                   Key = "forge.review.changes-requested"
	ForgeMergeMergeable                  Key = "forge.merge.mergeable"
	ForgeMergeConflicting                Key = "forge.merge.conflicting"
	ForgeThreads                         Key = "forge.threads"
	ForgeIssues                          Key = "forge.issues"
	ForgeWorktree                        Key = "forge.worktree"
	ForgeWorktreeName                    Key = "forge.worktree.name"
	ForgeWorktreeFrom                    Key = "forge.worktree.from"
	ForgeWorktreeCreate                  Key = "forge.worktree.create"
	ForgeWorktreeLeave                   Key = "forge.worktree.leave"
	ForgeWorktreeRestore                 Key = "forge.worktree.restore"
	ForgeWorktreeStarted                 Key = "forge.worktree.started"
	ForgeWorktreeBusy                    Key = "forge.worktree.busy"
	ForgeWorktreeOff                     Key = "forge.worktree.off"
	ForgeCleanupRunning                  Key = "forge.cleanup.running"
	ForgeCleanupRetained                 Key = "forge.cleanup.retained"
	ForgeCleanupUncertain                Key = "forge.cleanup.uncertain"
	ForgeAsOf                            Key = "forge.as-of"
	ForgeChangesNone                     Key = "forge.changes.none"
	ForgeChangesCount                    Key = "forge.changes.count"
	ForgeChangesFiltersSkipped           Key = "forge.changes.filters-skipped"
	ForgeCheckout                        Key = "forge.checkout"
	ForgeCheckoutDetached                Key = "forge.checkout.detached"
	ForgeCheckoutDistance                Key = "forge.checkout.distance"
	ForgeSignIn                          Key = "forge.signin"
	ForgeSignInText                      Key = "forge.signin.text"
	ForgeWorktreeCreating                Key = "forge.worktree.creating"
	ForgeWorktreeFailed                  Key = "forge.worktree.failed"
	ForgeWorktreeRetry                   Key = "forge.worktree.retry"
	ForgeWorktreeDismiss                 Key = "forge.worktree.dismiss"
	ForgeWorktreeNone                    Key = "forge.worktree.none"
	ForgeCleanupRemoved                  Key = "forge.cleanup.removed"
	FeatureGuideWebhook                  Key = "feature-guide.webhook"
	FeatureGuideWebhookDesc              Key = "feature-guide.webhook.description"
	FeatureGuideInspect                  Key = "feature-guide.inspect"
	FeatureGuideInspectDesc              Key = "feature-guide.inspect.description"
	FeatureGuideTermtools                Key = "feature-guide.termtools"
	FeatureGuideTermtoolsDesc            Key = "feature-guide.termtools.description"
	FeatureGuideAutoreview               Key = "feature-guide.autoreview"
	FeatureGuideAutoreviewDesc           Key = "feature-guide.autoreview.description"
	FeatureGuideRalph                    Key = "feature-guide.ralph"
	FeatureGuideRalphDesc                Key = "feature-guide.ralph.description"
	FeatureGuideSessionRecall            Key = "feature-guide.session-recall"
	FeatureGuideSessionRecallDesc        Key = "feature-guide.session-recall.description"
	FeatureGuideTimeline                 Key = "feature-guide.timeline"
	FeatureGuideTimelineDesc             Key = "feature-guide.timeline.description"
	FeatureGuideChatImport               Key = "feature-guide.chat-import"
	FeatureGuideChatImportDesc           Key = "feature-guide.chat-import.description"
)

// The import page of x.chatimport (C227).
const (
	ChatImportTitle            Key = "x.chatimport.title"
	ChatImportOpen             Key = "x.chatimport.open"
	ChatImportHelp             Key = "x.chatimport.help"
	ChatImportWorkspace        Key = "x.chatimport.workspace"
	ChatImportWorkspaceNone    Key = "x.chatimport.workspace.none"
	ChatImportFile             Key = "x.chatimport.file"
	ChatImportSubmit           Key = "x.chatimport.submit"
	ChatImportNone             Key = "x.chatimport.none"
	ChatImportUploading        Key = "x.chatimport.uploading"
	ChatImportImporting        Key = "x.chatimport.importing"
	ChatImportRefresh          Key = "x.chatimport.refresh"
	ChatImportDone             Key = "x.chatimport.done"
	ChatImportFailed           Key = "x.chatimport.failed"
	ChatImportSessions         Key = "x.chatimport.sessions"
	ChatImportAlready          Key = "x.chatimport.already"
	ChatImportSkipped          Key = "x.chatimport.skipped"
	ChatImportOmitted          Key = "x.chatimport.omitted"
	ChatImportCopyLeft         Key = "x.chatimport.copy-left"
	ChatImportCauseArchive     Key = "x.chatimport.cause.archive"
	ChatImportCauseArchiveSize Key = "x.chatimport.cause.archive-size"
	ChatImportCauseEntrySize   Key = "x.chatimport.cause.entry-size"
	ChatImportCauseHost        Key = "x.chatimport.cause.host"
	ChatImportCauseIndex       Key = "x.chatimport.cause.index"
	ChatImportCauseMalformed   Key = "x.chatimport.cause.malformed"
	ChatImportCauseMissing     Key = "x.chatimport.cause.missing"
	ChatImportCauseNotStored   Key = "x.chatimport.cause.not-stored"
	ChatImportCauseStopped     Key = "x.chatimport.cause.stopped"
	ChatImportCauseVersion     Key = "x.chatimport.cause.version"
	ChatImportBusy             Key = "x.chatimport.busy"
	ChatImportTooLarge         Key = "x.chatimport.too-large"
	ChatImportNoWorkspace      Key = "x.chatimport.no-workspace"
	ChatImportBadForm          Key = "x.chatimport.bad-form"
	ChatImportStopping         Key = "x.chatimport.stopping"
)

// The task tree strip, panel and reports of x.timeline.ui (C225).
const (
	TimelineTitle           Key = "timeline.title"
	TimelinePercent         Key = "timeline.percent"
	TimelineActive          Key = "timeline.active"
	TimelineSelected        Key = "timeline.selected"
	TimelineWeight          Key = "timeline.weight"
	TimelineStatusPending   Key = "timeline.status.pending"
	TimelineStatusActive    Key = "timeline.status.active"
	TimelineStatusPaused    Key = "timeline.status.paused"
	TimelineStatusBlocked   Key = "timeline.status.blocked"
	TimelineStatusDone      Key = "timeline.status.done"
	TimelinePriority        Key = "timeline.priority"
	TimelinePriorityNormal  Key = "timeline.priority.normal"
	TimelinePriorityHigh    Key = "timeline.priority.high"
	TimelinePriorityTop     Key = "timeline.priority.top"
	TimelinePause           Key = "timeline.pause"
	TimelinePauseNote       Key = "timeline.pause.note"
	TimelineContinue        Key = "timeline.continue"
	TimelineComment         Key = "timeline.comment"
	TimelineCommentText     Key = "timeline.comment.text"
	TimelineCommentSend     Key = "timeline.comment.send"
	TimelineDiscussions     Key = "timeline.discussions"
	TimelineAskedPause      Key = "timeline.asked.pause"
	TimelineAskedContinue   Key = "timeline.asked.continue"
	TimelineUnread          Key = "timeline.unread"
	TimelineReply           Key = "timeline.reply"
	TimelineExport          Key = "timeline.export"
	TimelineImport          Key = "timeline.import"
	TimelineImportFile      Key = "timeline.import.file"
	TimelineImportCopy      Key = "timeline.import.copy"
	TimelineImportNone      Key = "timeline.import.none"
	TimelineDenied          Key = "timeline.denied"
	TimelineReports         Key = "timeline.reports"
	TimelineReportsNone     Key = "timeline.reports.none"
	TimelineReportsDay      Key = "timeline.reports.day"
	TimelineReportsLevel    Key = "timeline.reports.level"
	TimelineReportsPeriod   Key = "timeline.reports.period"
	TimelineReportsPrevious Key = "timeline.reports.previous"
	TimelineReportsNext     Key = "timeline.reports.next"
)

// The answer-feedback control (Stage 8.4, C152 over C141): the rating pair and
// its note, the remark form and its categories, the field errors (each takes
// the byte limit), and what became of a change; nothing is ever sent.
const (
	FeedbackUp              Key = "feedback.up"
	FeedbackDown            Key = "feedback.down"
	FeedbackClear           Key = "feedback.clear"
	FeedbackNote            Key = "feedback.note"
	FeedbackRemark          Key = "feedback.remark"
	FeedbackSave            Key = "feedback.save"
	FeedbackCategoryGeneral Key = "feedback.category.general"
	FeedbackCategoryBug     Key = "feedback.category.bug"
	FeedbackCategoryIdea    Key = "feedback.category.idea"
	FeedbackTooLong         Key = "feedback.too-long"
	FeedbackTextLength      Key = "feedback.text-length"
	FeedbackKept            Key = "feedback.kept"
	FeedbackSessionOpen     Key = "feedback.session.open"
	FeedbackSessionText     Key = "feedback.session.text"
	FeedbackAttach          Key = "feedback.attach"
	FeedbackSubmit          Key = "feedback.submit"
	FeedbackExport          Key = "feedback.export"
	FeedbackNotSent         Key = "feedback.not-sent"
	FeedbackSent            Key = "feedback.sent"
	FeedbackNoUpload        Key = "feedback.no-upload"
	FeedbackPending         Key = "feedback.pending"
	FeedbackUploading       Key = "feedback.uploading"
	FeedbackUploadEnded     Key = "feedback.upload-ended"
	FeedbackUploadReplaced  Key = "feedback.upload-replaced"
	// FeedbackUploadUnrecorded: the upload stopped but its end is not in the
	// log (upload.State.Unrecorded); the result neither polls nor reads sent.
	FeedbackUploadUnrecorded Key = "feedback.upload-unrecorded"
	FeedbackQueued           Key = "feedback.queued"
	FeedbackChanged          Key = "feedback.changed"
	FeedbackOpen             Key = "feedback.open"
	FeedbackTitle            Key = "feedback.title"
	FeedbackBack             Key = "feedback.back"
)

// The steering region (DH-D-UICONV-7, Stage 8.4): plan mode, the goal strip
// and the task list, and the plan review card's three answers.
const (
	DocksTitle            Key = "docks.title"
	DocksIdle             Key = "docks.idle"
	DocksMissing          Key = "docks.missing"
	DocksPlan             Key = "docks.plan"
	DocksPlanOn           Key = "docks.plan.on"
	DocksPlanOff          Key = "docks.plan.off"
	DocksPlanEnter        Key = "docks.plan.enter"
	DocksPlanLeave        Key = "docks.plan.leave"
	DocksGoal             Key = "docks.goal"
	DocksGoalNone         Key = "docks.goal.none"
	DocksGoalRounds       Key = "docks.goal.rounds"
	DocksGoalBlocked      Key = "docks.goal.blocked"
	DocksGoalObjective    Key = "docks.goal.objective"
	DocksGoalMaxRounds    Key = "docks.goal.max-rounds"
	DocksGoalSave         Key = "docks.goal.save"
	DocksGoalPause        Key = "docks.goal.pause"
	DocksGoalResume       Key = "docks.goal.resume"
	DocksGoalClear        Key = "docks.goal.clear"
	DocksGoalChanged      Key = "docks.goal.changed"
	DocksGoalRefused      Key = "docks.goal.refused"
	DocksGoalInvalid      Key = "docks.goal.invalid"
	DocksGoalPhaseActive  Key = "docks.goal.phase.active"
	DocksGoalPhasePaused  Key = "docks.goal.phase.paused"
	DocksGoalPhaseBlocked Key = "docks.goal.phase.blocked"
	DocksGoalPhaseDone    Key = "docks.goal.phase.complete"
	DocksTasks            Key = "docks.tasks"
	DocksTasksNone        Key = "docks.tasks.none"
	DocksTaskPending      Key = "docks.task.pending"
	DocksTaskInProgress   Key = "docks.task.in-progress"
	DocksTaskCompleted    Key = "docks.task.completed"
	ReviewApprove         Key = "review.approve"
	ReviewChanges         Key = "review.changes"
	ReviewChangesLabel    Key = "review.changes.label"
	ReviewDismiss         Key = "review.dismiss"
)

// The file preview (Stage 8.5, C154): the download link, the next page of a
// text file, a file that is not text, an over-bound spreadsheet and its cut
// note (takes the rows shown), the worksheet tabs, the PDF fallback link, and
// the office panel when no usable LibreOffice is installed.
const (
	PreviewDownload          Key = "preview.download"
	PreviewMore              Key = "preview.more"
	PreviewNotText           Key = "preview.not-text"
	PreviewTooLarge          Key = "preview.too-large"
	PreviewSheets            Key = "preview.sheets"
	PreviewSheetCut          Key = "preview.sheet.cut"
	PreviewPDFOpen           Key = "preview.pdf.open"
	PreviewOfficeUnavailable Key = "preview.office.unavailable"
	PreviewChanged           Key = "preview.changed"
	PreviewStale             Key = "preview.stale"
	PreviewReload            Key = "preview.reload"
	PreviewFiles             Key = "preview.files"
	PreviewFilesRoot         Key = "preview.files.root"
	PreviewFilesSearch       Key = "preview.files.search"
	PreviewFilesEmpty        Key = "preview.files.empty"
	PreviewFilesNone         Key = "preview.files.none"
	PreviewFilesMore         Key = "preview.files.more"
	PreviewFilesCut          Key = "preview.files.cut"
	PreviewFilesShowHidden   Key = "preview.files.hidden.show"
	PreviewFilesHideHidden   Key = "preview.files.hidden.hide"
	PreviewFilesBeside       Key = "preview.files.beside"
)

// The session panel (Stage 8.6, C154, DH-D-UISIDE-9): its header toggle, its
// title, the Environment section and its rows (the working folder, where the
// session runs: this machine or an SSH host, taking its name; and the sandbox
// mode, one label per mode).
const (
	SessionpanelToggle         Key = "sessionpanel.toggle"
	SessionpanelTitle          Key = "sessionpanel.title"
	SessionpanelEnvironment    Key = "sessionpanel.environment"
	SessionpanelFolder         Key = "sessionpanel.folder"
	SessionpanelWorld          Key = "sessionpanel.world"
	SessionpanelWorldLocal     Key = "sessionpanel.world.local"
	SessionpanelWorldSSH       Key = "sessionpanel.world.ssh"
	SessionpanelMode           Key = "sessionpanel.mode"
	SessionpanelModeReadOnly   Key = "sessionpanel.mode.read-only"
	SessionpanelModeWorkspace  Key = "sessionpanel.mode.workspace-write"
	SessionpanelModeFullAccess Key = "sessionpanel.mode.danger-full-access"
	SessionpanelDock           Key = "sessionpanel.dock"
	SessionpanelUndock         Key = "sessionpanel.undock"
	// The upload section (C176): the preview's record count, digest and
	// destination, the records past the drawn page, and the confirm button.
	SessionpanelUpload            Key = "sessionpanel.upload"
	SessionpanelUploadCount       Key = "sessionpanel.upload.count"
	SessionpanelUploadDigest      Key = "sessionpanel.upload.digest"
	SessionpanelUploadDestination Key = "sessionpanel.upload.destination"
	SessionpanelUploadMore        Key = "sessionpanel.upload.more"
	SessionpanelUploadEarlier     Key = "sessionpanel.upload.earlier"
	SessionpanelUploadSend        Key = "sessionpanel.upload.send"
	SessionpanelUploadIdentity    Key = "sessionpanel.upload.identity"
	SessionpanelUploadIdentityNew Key = "sessionpanel.upload.identity.new"
	SessionpanelUploadCancel      Key = "sessionpanel.upload.cancel"

	// "Open in" and "Create your plugin" (ui/openin, host/routes/openin and
	// host/routes/creator; DH-D-UISIDE-9).
	OpeninTitle        Key = "openin.title"
	OpeninItem         Key = "openin.item"
	OpeninOpened       Key = "openin.opened"
	OpeninOwnerLocal   Key = "openin.owner-local"
	OpeninUnregistered Key = "openin.unregistered"
	OpeninUnknownApp   Key = "openin.unknown-app"
	OpeninPathRefused  Key = "openin.path-refused"
	OpeninFailed       Key = "openin.failed"
	OpeninPlugins      Key = "openin.plugins"
	CreatorDraft       Key = "creator.draft"
	CreatorNoWorkspace Key = "creator.no-workspace"

	// The side panel (ui/side, DH-D-UISIDE-4).
	SideTitle    Key = "side.title"
	SideClose    Key = "side.close"
	SidePopOut   Key = "side.popout"
	SideEmpty    Key = "side.empty"
	SideGone     Key = "side.gone"
	SideFull     Key = "side.full"
	SideBusy     Key = "side.busy"
	SideBusyGo   Key = "side.busy.close"
	SideBusyKeep Key = "side.busy.keep"
	SideSplit    Key = "side.split"
	SideUnsplit  Key = "side.unsplit"
	SideMove     Key = "side.move"
	SideKindFile Key = "side.kind.file"
	SideAgent    Key = "side.agent"

	// The terminal side tab (ui/term, DH-D-UISIDE-7).
	TermTitle        Key = "term.title"
	TermNew          Key = "term.new"
	TermGone         Key = "term.gone"
	TermNoScript     Key = "term.noscript"
	TermDisconnected Key = "term.disconnected"
	TermEnded        Key = "term.ended"
	TermControl      Key = "term.control"
	TermViewer       Key = "term.viewer"
	TermAgent        Key = "term.agent"
	TermByAgent      Key = "term.by-agent"
	TermByPerson     Key = "term.by-person"
)

// The workflow-run node (ui/work/run, DH-D-UIWORK-6): its label, the state of
// a run in flight, each stop reason, each member outcome, the group of members
// without a phase and the incomplete-cleanup note (taking the survivor count).
const (
	WorkRunTitle             Key = "work.run.title"
	WorkRunStarting          Key = "work.run.state.starting"
	WorkRunRunning           Key = "work.run.state.running"
	WorkRunStopping          Key = "work.run.state.stopping"
	WorkRunCompleted         Key = "work.run.stop.completed"
	WorkRunFailed            Key = "work.run.stop.failed"
	WorkRunCancelled         Key = "work.run.stop.cancelled"
	WorkRunTimeout           Key = "work.run.stop.timeout"
	WorkRunInterrupted       Key = "work.run.stop.interrupted"
	WorkRunMembers           Key = "work.run.members"
	WorkRunNoPhase           Key = "work.run.phase.none"
	WorkRunMemberRunning     Key = "work.run.member.running"
	WorkRunMemberCompleted   Key = "work.run.member.completed"
	WorkRunMemberFailed      Key = "work.run.member.failed"
	WorkRunMemberCancelled   Key = "work.run.member.cancelled"
	WorkRunMemberUnknown     Key = "work.run.member.unknown"
	WorkRunCleanupIncomplete Key = "work.run.cleanup-incomplete"
	WorkRunStop              Key = "work.run.cancel"
	WorkRunJob               Key = "work.run.job"
)

// The Background jobs section (DH-D-UIWORK-7).
const (
	WorkJobsTitle         Key = "work.jobs.title"
	WorkJobsFinished      Key = "work.jobs.finished"
	WorkJobsStop          Key = "work.jobs.stop"
	WorkJobsUnknown       Key = "work.jobs.unknown"
	WorkJobsRunning       Key = "work.jobs.running-count"
	WorkJobsLive          Key = "work.jobs.status.running"
	WorkJobsStopping      Key = "work.jobs.status.stopping"
	WorkJobsCompleted     Key = "work.jobs.status.completed"
	WorkJobsKilled        Key = "work.jobs.status.killed"
	WorkJobsFailed        Key = "work.jobs.status.failed"
	WorkJobsOutput        Key = "work.jobs.output"
	WorkJobsOutputLossy   Key = "work.jobs.output.lossy"
	WorkJobsOutputSpills  Key = "work.jobs.output.spills"
	WorkJobsOutputEarlier Key = "work.jobs.output.earlier"
	WorkJobsOutputLater   Key = "work.jobs.output.later"
	WorkJobsOutputEmpty   Key = "work.jobs.output.empty"
)

// The trajectory view (DH-D-UIWORK-1): its record kinds and states, the
// position, duration, usage and failed-attempt labels, the paging and search
// controls and the inspector's range and paging.
const (
	WorkTrajTitle           Key = "work.trajectory.title"
	WorkTrajKindUser        Key = "work.trajectory.kind.user"
	WorkTrajKindAssistant   Key = "work.trajectory.kind.assistant"
	WorkTrajKindTool        Key = "work.trajectory.kind.tool"
	WorkTrajKindSystem      Key = "work.trajectory.kind.system"
	WorkTrajKindContext     Key = "work.trajectory.kind.context"
	WorkTrajKindCompaction  Key = "work.trajectory.kind.compaction"
	WorkTrajKind            Key = "work.trajectory.kind"
	WorkTrajKindAll         Key = "work.trajectory.kind.all"
	WorkTrajRunning         Key = "work.trajectory.state.running"
	WorkTrajDone            Key = "work.trajectory.state.done"
	WorkTrajFailed          Key = "work.trajectory.state.failed"
	WorkTrajInterrupted     Key = "work.trajectory.state.interrupted"
	WorkTrajTurn            Key = "work.trajectory.turn"
	WorkTrajStep            Key = "work.trajectory.step"
	WorkTrajDuration        Key = "work.trajectory.duration"
	WorkTrajTokens          Key = "work.trajectory.tokens"
	WorkTrajFailedAttempts  Key = "work.trajectory.failed-attempts"
	WorkTrajInspect         Key = "work.trajectory.inspect"
	WorkTrajEarlier         Key = "work.trajectory.earlier"
	WorkTrajNewer           Key = "work.trajectory.newer"
	WorkTrajQuery           Key = "work.trajectory.query"
	WorkTrajSearch          Key = "work.trajectory.search"
	WorkTrajHits            Key = "work.trajectory.hits"
	WorkTrajCut             Key = "work.trajectory.cut"
	WorkTrajSearchMore      Key = "work.trajectory.search-more"
	WorkTrajEmpty           Key = "work.trajectory.empty"
	WorkTrajRange           Key = "work.trajectory.range"
	WorkTrajPageEarlier     Key = "work.trajectory.page-earlier"
	WorkTrajPageLater       Key = "work.trajectory.page-later"
	WorkTrajOverview        Key = "work.trajectory.overview"
	WorkTrajOverviewPending Key = "work.trajectory.overview.pending"
	WorkTrajRequests        Key = "work.trajectory.requests"
	WorkTrajBuckets         Key = "work.trajectory.buckets"
	WorkTrajTimes           Key = "work.trajectory.times"
	WorkTrajEarlierPart     Key = "work.trajectory.overview.earlier"
	WorkTrajLaterPart       Key = "work.trajectory.overview.later"
	WorkTrajZoomIn          Key = "work.trajectory.overview.in"
	WorkTrajZoomOut         Key = "work.trajectory.overview.out"
	WorkTrajValue           Key = "work.trajectory.value"
	WorkTrajValueShow       Key = "work.trajectory.value.show"
	WorkTrajValueEvicted    Key = "work.trajectory.value.evicted"
	WorkTrajValueNotLive    Key = "work.trajectory.value.not-live"
	WorkTrajValueTooLarge   Key = "work.trajectory.value.too-large"
)

// The Shared tasks board and the team's message timeline (DH-D-UIWORK-5).
const (
	WorkTreeTitle            Key = "work.tree.title"
	WorkTreeRunningCount     Key = "work.tree.running-count"
	WorkTreeRuns             Key = "work.tree.runs"
	WorkTreeCleanupFailed    Key = "work.tree.cleanup-failed"
	WorkTreeStop             Key = "work.tree.stop"
	WorkTreeStateRunning     Key = "work.tree.state.running"
	WorkTreeStateCompleted   Key = "work.tree.state.completed"
	WorkTreeStateAborted     Key = "work.tree.state.aborted"
	WorkTreeStateError       Key = "work.tree.state.error"
	WorkTreeStateStartFailed Key = "work.tree.state.start-failed"
	WorkTreeStateMaxTokens   Key = "work.tree.state.max-tokens"
	WorkTreeStateInterrupted Key = "work.tree.state.interrupted"
	WorkFilesTitle           Key = "work.files.title"
	WorkFilesChanged         Key = "work.files.changed"
	WorkFilesPresented       Key = "work.files.presented"
	WorkFilesReview          Key = "work.files.review"
	WorkFilesPreview         Key = "work.files.preview"
	WorkFilesDownload        Key = "work.files.download"
	WorkFilesMore            Key = "work.files.more"
	WorkFilesEarlier         Key = "work.files.earlier"
	WorkFilesKeptCopy        Key = "work.files.kept-copy"
	WorkFilesSourceChanged   Key = "work.files.source.changed"
	WorkFilesSourceMissing   Key = "work.files.source.missing"
	WorkFilesSourceNotFile   Key = "work.files.source.not-file"
	WorkFilesNoPreview       Key = "work.files.no-preview"
	WorkFilesCut             Key = "work.files.cut"
	WorkFilesUnrecorded      Key = "work.files.unrecorded"
	WorkFilesAdded           Key = "work.files.status.added"
	WorkFilesModified        Key = "work.files.status.modified"
	WorkFilesDeleted         Key = "work.files.status.deleted"
	WorkFilesTypeChanged     Key = "work.files.status.type"
	WorkPresetTitle          Key = "work.preset.title"
	WorkPresetUse            Key = "work.preset.use"
	WorkPresetLocked         Key = "work.preset.locked"
	WorkPresetBroken         Key = "work.preset.broken"
	WorkBoardTitle           Key = "work.board.title"
	WorkBoardTurnOn          Key = "work.board.turn-on"
	WorkBoardTurnOff         Key = "work.board.turn-off"
	WorkBoardConfirm         Key = "work.board.confirm"
	WorkBoardSubject         Key = "work.board.subject"
	WorkBoardDescription     Key = "work.board.description"
	WorkBoardCreate          Key = "work.board.create"
	WorkBoardEmpty           Key = "work.board.empty"
	WorkBoardPending         Key = "work.board.status.pending"
	WorkBoardInProgress      Key = "work.board.status.in_progress"
	WorkBoardCompleted       Key = "work.board.status.completed"
	WorkBoardBlocked         Key = "work.board.blocked"
	WorkBoardUnowned         Key = "work.board.unowned"
	WorkBoardAdvisory        Key = "work.board.advisory"
	WorkBoardComplete        Key = "work.board.op.complete"
	WorkBoardRelease         Key = "work.board.op.release"
	WorkBoardReopen          Key = "work.board.op.reopen"
	WorkBoardDelete          Key = "work.board.op.delete"
	WorkBoardReassign        Key = "work.board.op.reassign"
	WorkBoardTimeline        Key = "work.board.timeline"
	WorkBoardUnread          Key = "work.board.unread"
	WorkBoardPartial         Key = "work.board.partial"
	WorkBoardNoMessages      Key = "work.board.no-messages"
	WorkBoardOpen            Key = "work.board.open"
	WorkBoardOlder           Key = "work.board.older"
)

// The schedules page and editor (DH-D-UIWORK-9).
const (
	WorkSchedTitle         Key = "work.schedules.title"
	WorkSchedNew           Key = "work.schedules.new"
	WorkSchedFilter        Key = "work.schedules.filter"
	WorkSchedAll           Key = "work.schedules.all"
	WorkSchedActive        Key = "work.schedules.status.active"
	WorkSchedPaused        Key = "work.schedules.status.paused"
	WorkSchedEnded         Key = "work.schedules.status.ended"
	WorkSchedInvalidStatus Key = "work.schedules.status.invalid"
	WorkSchedSearch        Key = "work.schedules.search"
	WorkSchedEmpty         Key = "work.schedules.empty"
	WorkSchedMore          Key = "work.schedules.more"
	WorkSchedNoteElapsed   Key = "work.schedules.note.elapsed"
	WorkSchedNoteGap       Key = "work.schedules.note.gap"
	WorkSchedNoteOverlap   Key = "work.schedules.note.overlap"
	WorkSchedPreview       Key = "work.schedules.preview"
	WorkSchedUnavailable   Key = "work.schedules.unavailable"
	WorkSchedNext          Key = "work.schedules.next"
	WorkSchedByModel       Key = "work.schedules.by-model"
	WorkSchedPause         Key = "work.schedules.op.pause"
	WorkSchedResume        Key = "work.schedules.op.resume"
	WorkSchedDelete        Key = "work.schedules.delete"
	WorkSchedDeleted       Key = "work.schedules.deleted"
	WorkSchedFieldTitle    Key = "work.schedules.field.title"
	WorkSchedFieldPrompt   Key = "work.schedules.field.prompt"
	WorkSchedFieldKind     Key = "work.schedules.field.kind"
	WorkSchedFieldMinutes  Key = "work.schedules.field.minutes"
	WorkSchedFieldAt       Key = "work.schedules.field.at"
	WorkSchedFieldClock    Key = "work.schedules.field.clock"
	WorkSchedFieldDays     Key = "work.schedules.field.days"
	WorkSchedFieldZone     Key = "work.schedules.field.zone"
	WorkSchedFieldExpr     Key = "work.schedules.field.expr"
	WorkSchedFieldTarget   Key = "work.schedules.field.target"
	WorkSchedFieldSession  Key = "work.schedules.field.session"
	WorkSchedKindAfter     Key = "work.schedules.kind.after"
	WorkSchedKindEvery     Key = "work.schedules.kind.every"
	WorkSchedKindAt        Key = "work.schedules.kind.at"
	WorkSchedKindDaily     Key = "work.schedules.kind.daily"
	WorkSchedKindWeekly    Key = "work.schedules.kind.weekly"
	WorkSchedKindCron      Key = "work.schedules.kind.cron"
	WorkSchedKindRRule     Key = "work.schedules.kind.rrule"
	WorkSchedTargetSession Key = "work.schedules.target.session"
	WorkSchedTargetNewOnce Key = "work.schedules.target.new_once"
	WorkSchedTargetNew     Key = "work.schedules.target.new"
	WorkSchedSave          Key = "work.schedules.save"
	WorkSchedConflict      Key = "work.schedules.conflict"
	WorkSchedInvalid       Key = "work.schedules.invalid"
)

// The tool card's text (Stage 4.6, C80): each state of the honest state machine,
// the arguments and output disclosures, the cut-lines note, the approval
// decision that let a call run, the logged-truncation note and the warnings of
// a call whose outcome the harness does not know, and its late return.
const (
	ToolcardPreparing       Key = "toolcard.state.preparing"
	ToolcardWaitingApproval Key = "toolcard.state.waiting-approval"
	ToolcardRunning         Key = "toolcard.state.running"
	ToolcardFinished        Key = "toolcard.state.finished"
	ToolcardFailed          Key = "toolcard.state.failed"
	ToolcardDenied          Key = "toolcard.state.denied"
	ToolcardCancelled       Key = "toolcard.state.cancelled"
	ToolcardNotStarted      Key = "toolcard.state.not-started"
	ToolcardOutcomeUnknown  Key = "toolcard.state.outcome-unknown"
	ToolcardArguments       Key = "toolcard.arguments"
	ToolcardOutput          Key = "toolcard.output"
	ToolcardLinesCut        Key = "toolcard.lines-cut"
	ToolcardLines           Key = "toolcard.lines"
	ToolcardMore            Key = "toolcard.more"
	ToolcardUnknownHint     Key = "toolcard.outcome-unknown.hint"
	ToolcardWaitingHint     Key = "toolcard.waiting-approval.hint"
	ToolcardAllowedOnce     Key = "toolcard.decision.allowed-once"
	ToolcardAllowedByGrant  Key = "toolcard.decision.allowed-by-grant"
	ToolcardTruncated       Key = "toolcard.truncated"
	ToolcardReturnedLater   Key = "toolcard.returned-later.ok"
	ToolcardReturnedFailed  Key = "toolcard.returned-later.failed"
	ToolcardTodo            Key = "toolcard.todo"
)

// The inline approval and the session grant (Stage 4.7, C81): the approval's
// title (taking the tool), its answers (allow-for-session taking the subject),
// the question's answer, the settled row (taking what settled it), the grant notices (taking
// the subject; ended also the reason, one of the GrantEnd* labels), the grant
// strip's name, its empty state and the revoke button.
const (
	InteractionApproval     Key = "interaction.approval"
	InteractionAllowOnce    Key = "interaction.allow-once"
	InteractionAllowSession Key = "interaction.allow-session"
	InteractionDeny         Key = "interaction.deny"
	InteractionAnswer       Key = "interaction.answer"
	InteractionSessionWide  Key = "interaction.session-wide"
	InteractionSettled      Key = "interaction.settled"
	InteractionAgent        Key = "interaction.agent"
	InteractionVia          Key = "interaction.via"
	InteractionCall         Key = "interaction.call"
	InteractionOrigin       Key = "interaction.origin"
	InteractionReason       Key = "interaction.reason"
	InteractionMode         Key = "interaction.mode"
	InteractionScope        Key = "interaction.scope"
	// The late question card (Stage 4.8, C81): its state notes (pending; the
	// answer, taking its text; a close with none, taking why) and the refusals
	// of question.read and question.reply.
	QuestionPending       Key = "question.pending"
	QuestionAnsweredAs    Key = "question.answered"
	QuestionClosed        Key = "question.closed"
	QuestionUnknown       Key = "question.unknown"
	QuestionReplyQueued   Key = "question.reply-queued"
	QuestionInvalid       Key = "question.invalid"
	QuestionNoService     Key = "question.no-service"
	QuestionUnread        Key = "question.unread"
	GrantCreated          Key = "grant.created"
	GrantEnded            Key = "grant.ended"
	GrantStrip            Key = "grant.strip"
	GrantNone             Key = "grant.none"
	GrantRevoke           Key = "grant.revoke"
	GrantEndRevoked       Key = "grant.end.revoked"
	GrantEndSessionEnded  Key = "grant.end.session-ended"
	GrantEndHostStopped   Key = "grant.end.host-stopped"
	GrantEndPolicyChanged Key = "grant.end.policy-changed"
)

// The product mark's link in #header (Stage 3.12, C74), taking the product name.
const (
	BrandHome Key = "brand.home"
)

// The live session list #nav-list (Stage 4.9, C82): its name, the ungrouped
// group, a row with no prompt yet, the new-session button, each row status, and
// the empty and truncated states.
const (
	NavLabel         Key = "nav.label"
	NavUngrouped     Key = "nav.ungrouped"
	NavUntitled      Key = "nav.untitled"
	NavNewSession    Key = "nav.new-session"
	NavActions       Key = "nav.actions"
	NavTitle         Key = "nav.title"
	NavRename        Key = "nav.rename"
	NavFork          Key = "nav.fork"
	NavPin           Key = "nav.pin"
	NavUnpin         Key = "nav.unpin"
	NavMoveUp        Key = "nav.move-up"
	NavMoveDown      Key = "nav.move-down"
	NavMore          Key = "nav.more"
	NavHide          Key = "nav.hide"
	NavShow          Key = "nav.show"
	NavPlugins       Key = "nav.plugins"
	NavCreatePlugin  Key = "nav.create-plugin"
	NavArchive       Key = "nav.archive"
	NavDelete        Key = "nav.delete"
	NavDeleteConfirm Key = "nav.delete-confirm"
	NavFind          Key = "nav.find"
	NavFindNone      Key = "nav.find-none"
	NavFindMore      Key = "nav.find-more"
	NavFindNoContent Key = "nav.find-no-content"
	NavFindPartial   Key = "nav.find-partial"
	NavStatusPending Key = "nav.status.pending"
	NavStatusRunning Key = "nav.status.running"
	NavStatusUnread  Key = "nav.status.unread"
	NavEmpty         Key = "nav.empty"
	NavGroupEmpty    Key = "nav.group-empty"
	NavTruncated     Key = "nav.truncated"
)

// The labels of ui.keys's built-in commands and the refusals of its rebinding
// action (Stage 3.8, C71): a conflict takes the chord, the owner's label and the
// owner's id; an invalid chord its cause; an unknown command its id.
const (
	KeysNavFocus     Key = "keys.nav.focus"
	KeysComposerSend Key = "keys.composer.send"
	KeysConflict     Key = "keys.conflict"
	KeysInvalid      Key = "keys.invalid"
	KeysUnknown      Key = "keys.unknown"

	KeyhelpTitle      Key = "keyhelp.title"
	KeyhelpCommand    Key = "keyhelp.command"
	KeyhelpKeys       Key = "keyhelp.keys"
	KeyhelpUnbound    Key = "keyhelp.unbound"
	KeyhelpChord      Key = "keyhelp.chord"
	KeyhelpSave       Key = "keyhelp.save"
	KeyhelpDevice     Key = "keyhelp.device"
	KeyhelpRecord     Key = "keyhelp.record"
	KeyhelpRecording  Key = "keyhelp.recording"
	KeyhelpReset      Key = "keyhelp.reset"
	KeyhelpResetAll   Key = "keyhelp.resetall"
	KeyhelpClash      Key = "keyhelp.clash"
	KeyhelpShadowed   Key = "keyhelp.shadowed"
	KeyhelpInvalid    Key = "keyhelp.invalid"
	KeyhelpUnreadable Key = "keyhelp.unreadable"
	KeyhelpUnstored   Key = "keyhelp.unstored"
)

// The header's appearance menu (Stage 3.10, C73): its summary, the three schemes,
// the text size and font choices, the button that applies them, and the link to
// the General settings section (step 43.2, closing H-22).
const (
	ThemeGeneral    Key = "theme.general"
	ThemeMenu       Key = "theme.menu"
	ThemeScheme     Key = "theme.scheme"
	ThemeLight      Key = "theme.light"
	ThemeDark       Key = "theme.dark"
	ThemeSystem     Key = "theme.system"
	ThemeSize       Key = "theme.size"
	ThemeFont       Key = "theme.font"
	ThemeFontSystem Key = "theme.font.system"
	ThemeFontSerif  Key = "theme.font.serif"
	ThemeFontMono   Key = "theme.font.mono"
	ThemeApply      Key = "theme.apply"
)

// The settings page (Stage 8.7, C155): its title and section list, the General
// section's rows, and the live settings cards with their states.
const (
	SettingsTitle     Key = "settings.title"
	SettingsSections  Key = "settings.sections"
	SettingsGeneral   Key = "settings.general"
	SettingsLive      Key = "settings.live"
	SettingsLayer     Key = "settings.general.layer"
	SettingsLayerNone Key = "settings.general.layer.none"
	SettingsKeys      Key = "settings.general.keys"
	SettingsKeysOpen  Key = "settings.general.keys.open"

	// The General section's language card (P-273).
	SettingsLanguage        Key = "settings.general.language"
	SettingsLanguageBrowser Key = "settings.general.language.browser"
	SettingsLanguageRefused Key = "settings.general.language.refused"

	SettingsLiveNone     Key = "settings.live.none"
	SettingsLiveOff      Key = "settings.live.off"
	SettingsLivePending  Key = "settings.live.pending"
	SettingsLiveValue    Key = "settings.live.value"
	SettingsLiveFrom     Key = "settings.live.from"
	SettingsLiveSave     Key = "settings.live.save"
	SettingsLiveComputed Key = "settings.live.computed"
	SettingsLiveSecret   Key = "settings.live.secret"
	SettingsLiveReset    Key = "settings.live.reset"
	SettingsLiveConflict Key = "settings.live.conflict"
	SettingsLiveTrue     Key = "settings.live.true"
	SettingsLiveFalse    Key = "settings.live.false"
	SettingsLiveSharing  Key = "settings.live.sharing"

	// The restart preview dialog (step 57.11, DH-D-UISET-10).
	SettingsRestartTitle Key = "settings.restart.title"
	SettingsRestartNone  Key = "settings.restart.none"
	SettingsRestartApply Key = "settings.restart.apply"
	// What an apply did: it is running, or the settings had moved on.
	SettingsRestartApplied  Key = "settings.restart.applied"
	SettingsRestartConflict Key = "settings.restart.conflict"

	// The gallery's file actions (DH-D-UICHAT-9).
	ChatFileFit      Key = "chat.file.fit"
	ChatFileActual   Key = "chat.file.actual"
	ChatFileDownload Key = "chat.file.download"
	ChatFileCopy     Key = "chat.file.copy"
	ChatFileCopied   Key = "chat.file.copied"
	// An image is copied as pixels; where the browser refuses that, its link is.
	ChatFileCopyImage   Key = "chat.file.copy-image"
	ChatFileImageCopied Key = "chat.file.image-copied"
	ChatFileLinkInstead Key = "chat.file.link-instead"
	ChatFileCopyFailed  Key = "chat.file.copy-failed"
)

// The settings page's data sharing section (step 43.3, DH-D-UISET-3): the
// off-switch, a sender's four states and switch, and what is not switched here.
const (
	SettingsSharing           Key = "settings.sharing"
	SettingsSharingNone       Key = "settings.sharing.none"
	SettingsSharingOff        Key = "settings.sharing.off"
	SettingsSharingOffHelp    Key = "settings.sharing.off.help"
	SettingsSharingLocked     Key = "settings.sharing.locked"
	SettingsSharingSenders    Key = "settings.sharing.senders"
	SettingsSharingTurnOn     Key = "settings.sharing.turn-on"
	SettingsSharingTurnOff    Key = "settings.sharing.turn-off"
	SettingsSharingReadOnly   Key = "settings.sharing.read-only"
	SettingsSharingDest       Key = "settings.sharing.destination"
	SettingsSharingNoDest     Key = "settings.sharing.destination.none"
	SettingsSharingOrigins    Key = "settings.sharing.destination.origins"
	SettingsSharingNoOrigin   Key = "settings.sharing.destination.no-origin"
	SettingsSharingEndpoint   Key = "settings.sharing.endpoint"
	SettingsSharingEndpointOK Key = "settings.sharing.endpoint.save"
	SettingsSharingStateOn    Key = "settings.sharing.state.on"
	SettingsSharingStateOff   Key = "settings.sharing.state.off"
	SettingsSharingStateUnav  Key = "settings.sharing.state.unavailable"
	SettingsSharingStateStop  Key = "settings.sharing.state.stopped"
	SettingsSharingUnswitched Key = "settings.sharing.unswitched"
	SettingsSharingUnModel    Key = "settings.sharing.unswitched.model"
	SettingsSharingUnUpdate   Key = "settings.sharing.unswitched.update"
	SettingsSharingUnShare    Key = "settings.sharing.unswitched.share"
	SettingsSharingUnCodeHost Key = "settings.sharing.unswitched.code-host"
)

// The settings page's model providers section (step 43.4, DH-D-UISET-4): the
// providers, each one's write-only key form and models, and adding one.
const (
	SettingsProviders            Key = "settings.providers"
	SettingsProvidersOff         Key = "settings.providers.off"
	SettingsProvidersNone        Key = "settings.providers.none"
	SettingsProvidersConsent     Key = "settings.providers.consent"
	SettingsProvidersConsentGo   Key = "settings.providers.consent.change"
	SettingsProvidersBaseURL     Key = "settings.providers.base-url"
	SettingsProvidersVendor      Key = "settings.providers.vendor-default"
	SettingsProvidersFrom        Key = "settings.providers.from"
	SettingsProvidersKey         Key = "settings.providers.key"
	SettingsProvidersKeySet      Key = "settings.providers.key.set"
	SettingsProvidersKeyUnset    Key = "settings.providers.key.unset"
	SettingsProvidersKeyHelp     Key = "settings.providers.key.help"
	SettingsProvidersKeySave     Key = "settings.providers.key.save"
	SettingsProvidersModels      Key = "settings.providers.models"
	SettingsProvidersModelsSave  Key = "settings.providers.models.save"
	SettingsProvidersRemove      Key = "settings.providers.remove"
	SettingsProvidersRemoveKey   Key = "settings.providers.remove.key"
	SettingsProvidersReadOnly    Key = "settings.providers.read-only"
	SettingsProvidersAdd         Key = "settings.providers.add"
	SettingsProvidersProtocol    Key = "settings.providers.protocol"
	SettingsProvidersID          Key = "settings.providers.id"
	SettingsProvidersAddSave     Key = "settings.providers.add.save"
	SettingsProvidersAddHelp     Key = "settings.providers.add.help"
	SettingsProvidersSaved       Key = "settings.providers.saved"
	SettingsProvidersFailed      Key = "settings.providers.failed"
	SettingsProvidersStale       Key = "settings.providers.stale"
	SettingsProvidersNeedConsent Key = "settings.providers.needs-consent"
	SettingsProvidersKeyEmpty    Key = "settings.providers.key.empty"
	SettingsProvidersKeyEnv      Key = "settings.providers.key.assignment"
)

// The settings page's plugins section (step 43.5, DH-D-UISET-6): the installed
// plugins and the inspect-then-add flow over a local directory.
const (
	SettingsPlugins              Key = "settings.plugins"
	SettingsPluginsOff           Key = "settings.plugins.off"
	SettingsPluginsNone          Key = "settings.plugins.none"
	SettingsPluginsState         Key = "settings.plugins.state"
	SettingsPluginsStopped       Key = "settings.plugins.stopped"
	SettingsPluginsOffLaunch     Key = "settings.plugins.off-launch"
	SettingsPluginsDisabled      Key = "settings.plugins.disabled"
	SettingsPluginsGranted       Key = "settings.plugins.granted"
	SettingsPluginsGrantedNone   Key = "settings.plugins.granted.none"
	SettingsPluginsProtected     Key = "settings.plugins.protected"
	SettingsPluginsAdd           Key = "settings.plugins.add"
	SettingsPluginsDir           Key = "settings.plugins.dir"
	SettingsPluginsDirHelp       Key = "settings.plugins.dir.help"
	SettingsPluginsInspect       Key = "settings.plugins.inspect"
	SettingsPluginsProtocol      Key = "settings.plugins.protocol"
	SettingsPluginsCommand       Key = "settings.plugins.command"
	SettingsPluginsDigest        Key = "settings.plugins.digest"
	SettingsPluginsFiles         Key = "settings.plugins.files"
	SettingsPluginsRequests      Key = "settings.plugins.requests"
	SettingsPluginsRequestsNone  Key = "settings.plugins.requests.none"
	SettingsPluginsAddHelp       Key = "settings.plugins.add.help"
	SettingsPluginsAddSave       Key = "settings.plugins.add.save"
	SettingsPluginsAdded         Key = "settings.plugins.added"
	SettingsPluginsFailed        Key = "settings.plugins.failed"
	SettingsPluginsChanged       Key = "settings.plugins.changed"
	SettingsPluginsApproved      Key = "settings.plugins.approved"
	SettingsPluginsRestarted     Key = "settings.plugins.restarted"
	SettingsPluginsRemoved       Key = "settings.plugins.removed"
	SettingsPluginsReview        Key = "settings.plugins.review"
	SettingsPluginsReviewHelp    Key = "settings.plugins.review.help"
	SettingsPluginsRestart       Key = "settings.plugins.restart"
	SettingsPluginsRemove        Key = "settings.plugins.remove"
	SettingsPluginsRemoveConfirm Key = "settings.plugins.remove.confirm"
	SettingsPluginsRef           Key = "settings.plugins.ref"
)

// The settings page's connections section (step 43.6, DH-D-UISET-7): MCP
// servers and web providers, and the note that account linking and connectors
// are held open (H-16, H-17).
const (
	SettingsConnections             Key = "settings.connections"
	SettingsConnectionsMCP          Key = "settings.connections.mcp"
	SettingsConnectionsMCPOff       Key = "settings.connections.mcp.off"
	SettingsConnectionsMCPNone      Key = "settings.connections.mcp.none"
	SettingsConnectionsMCPTools     Key = "settings.connections.mcp.tools"
	SettingsConnectionsMCPUnlist    Key = "settings.connections.mcp.unlisted"
	SettingsConnectionsWeb          Key = "settings.connections.web"
	SettingsConnectionsWebOff       Key = "settings.connections.web.off"
	SettingsConnectionsWebSearch    Key = "settings.connections.web.search"
	SettingsConnectionsWebFetch     Key = "settings.connections.web.fetch"
	SettingsConnectionsWebAuto      Key = "settings.connections.web.auto"
	SettingsConnectionsWebNone      Key = "settings.connections.web.none"
	SettingsConnectionsHeld         Key = "settings.connections.held"
	SettingsConnectionsWebProv      Key = "settings.connections.web.provider"
	SettingsConnectionsWebAutoC     Key = "settings.connections.web.automatic"
	SettingsConnectionsWebSave      Key = "settings.connections.web.save"
	SettingsConnectionsWebSaved     Key = "settings.connections.web.saved"
	SettingsConnectionsWebFailed    Key = "settings.connections.web.failed"
	SettingsConnectionsAcct         Key = "settings.connections.account"
	SettingsConnectionsAcctUnlinked Key = "settings.connections.account.unlinked"
	SettingsConnectionsAcctLinking  Key = "settings.connections.account.linking"
	SettingsConnectionsAcctLinked   Key = "settings.connections.account.linked"
	SettingsConnectionsAcctExpired  Key = "settings.connections.account.expired"
	SettingsConnectionsAcctUnavail  Key = "settings.connections.account.unavailable"
	SettingsConnectionsAcctLink     Key = "settings.connections.account.link"
	SettingsConnectionsAcctRelink   Key = "settings.connections.account.relink"
	SettingsConnectionsAcctUnlink   Key = "settings.connections.account.unlink"
	SettingsConnectionsAcctOpen     Key = "settings.connections.account.open"
	SettingsConnectionsAcctDone     Key = "settings.connections.account.done"
	SettingsConnectionsAcctFailed   Key = "settings.connections.account.failed"
	SettingsConnectionsAcctRevoked  Key = "settings.connections.account.revoked"
	SettingsConnectionsAcctUnconf   Key = "settings.connections.account.unconfirmed"
	SettingsConnectionsAcctNoRevoke Key = "settings.connections.account.unrevocable"
	SettingsConnectionsAcctRemove   Key = "settings.connections.account.remove"
	SettingsConnectionsConnectors   Key = "settings.connections.connectors"
	SettingsConnectionsConnectorsNo Key = "settings.connections.connectors.none"
	SettingsConnectionsSetInstall   Key = "settings.connections.connectors.install"
	SettingsConnectionsSetVerify    Key = "settings.connections.connectors.verify"
	SettingsConnectionsSetInstalled Key = "settings.connections.connectors.installed"
	SettingsConnectionsSetVerified  Key = "settings.connections.connectors.verified"
	SettingsConnectionsElsewhere    Key = "settings.connections.connectors.elsewhere"
)

// The permissions section (DH-D-UISET-8) and the skills section (DH-D-UISET-9).
const (
	SettingsPermissions            Key = "settings.permissions"
	SettingsPermissionsOff         Key = "settings.permissions.off"
	SettingsPermissionsDefault     Key = "settings.permissions.default"
	SettingsPermissionsDefaultHelp Key = "settings.permissions.default.help"
	SettingsPermissionsDefaultRO   Key = "settings.permissions.default.read-only"
	SettingsPermissionsSave        Key = "settings.permissions.save"
	SettingsPermissionsSessions    Key = "settings.permissions.sessions"
	SettingsPermissionsNoSessions  Key = "settings.permissions.sessions.none"
	SettingsPermissionsCurrent     Key = "settings.permissions.current"
	SettingsPermissionsGrants      Key = "settings.permissions.grants"
	SettingsPermissionsSwitch      Key = "settings.permissions.switch"
	SettingsPermissionsSwitched    Key = "settings.permissions.switched"
	SettingsPermissionsFailed      Key = "settings.permissions.failed"
	SettingsPermissionsSaved       Key = "settings.permissions.saved"
	SettingsPermissionsUnread      Key = "settings.permissions.unread"
	SettingsPermissionsPresetRO    Key = "settings.permissions.preset.read-only"
	SettingsPermissionsPresetWW    Key = "settings.permissions.preset.workspace-write"
	SettingsPermissionsPresetDFA   Key = "settings.permissions.preset.danger-full-access"
	SettingsPermissionsExposed     Key = "settings.permissions.exposed"
	SettingsPermissionsExposedHelp Key = "settings.permissions.exposed.help"
	SettingsSkills                 Key = "settings.skills"
	SettingsSkillsOff              Key = "settings.skills.off"
	SettingsSkillsNone             Key = "settings.skills.none"
	SettingsSkillsSource           Key = "settings.skills.source"
	SettingsSkillsShadowed         Key = "settings.skills.shadowed"
	SettingsSkillsDisabled         Key = "settings.skills.disabled"
	SettingsSkillsSkipped          Key = "settings.skills.skipped"
	SettingsSkillsProviders        Key = "settings.skills.providers"
	SettingsSkillsIncomplete       Key = "settings.skills.incomplete"
)

// The label and help of each shipped live field, keyed
// "settings.field.<component>.<path>" and its ".help" (DH-T-UISET-2).
const (
	SettingsFieldPersonaPrefix       Key = "settings.field.tools.prompt.config.personaPrefix"
	SettingsFieldPersonaPrefixHelp   Key = "settings.field.tools.prompt.config.personaPrefix.help"
	SettingsFieldPersonaSuffix       Key = "settings.field.tools.prompt.config.personaSuffix"
	SettingsFieldPersonaSuffixHelp   Key = "settings.field.tools.prompt.config.personaSuffix.help"
	SettingsFieldSharingOff          Key = "settings.field.host.sharing.config.off"
	SettingsFieldSharingOffHelp      Key = "settings.field.host.sharing.config.off.help"
	SettingsFieldSharingKinds        Key = "settings.field.host.sharing.config.kinds"
	SettingsFieldSharingKindsHelp    Key = "settings.field.host.sharing.config.kinds.help"
	SettingsFieldDefaultPreset       Key = "settings.field.permission.presets.config.defaultPreset"
	SettingsFieldDefaultPresetHelp   Key = "settings.field.permission.presets.config.defaultPreset.help"
	SettingsFieldHooksTrusted        Key = "settings.field.x.hooks.config.trusted"
	SettingsFieldHooksTrustedHelp    Key = "settings.field.x.hooks.config.trusted.help"
	SettingsPluginsSourceChanged     Key = "settings.plugins.source-changed"
	SettingsPluginsExit              Key = "settings.plugins.exit"
	SettingsPluginsRestarts          Key = "settings.plugins.restarts"
	SettingsPluginsFeatures          Key = "settings.plugins.features"
	SettingsPluginsFeaturesHelp      Key = "settings.plugins.features.help"
	SettingsPluginsFeatureOn         Key = "settings.plugins.features.on"
	SettingsPluginsFeatureOff        Key = "settings.plugins.features.off"
	SettingsPluginsFeatureHeld       Key = "settings.plugins.features.held"
	SettingsPluginsFeatureTurnOn     Key = "settings.plugins.features.turn-on"
	SettingsPluginsFeatureTurnOff    Key = "settings.plugins.features.turn-off"
	SettingsPluginsFeatureSwitched   Key = "settings.plugins.features.switched"
	SettingsPluginsFeatureRefused    Key = "settings.plugins.features.refused"
	SettingsPluginsFeatureUnknown    Key = "settings.plugins.features.unknown"
	SettingsFieldSearchProvider      Key = "settings.field.web.service.config.searchProvider"
	SettingsFieldSearchProviderHelp  Key = "settings.field.web.service.config.searchProvider.help"
	SettingsFieldFetchProvider       Key = "settings.field.web.service.config.fetchProvider"
	SettingsFieldFetchProviderHelp   Key = "settings.field.web.service.config.fetchProvider.help"
	SettingsFieldModelAuthored       Key = "settings.field.plugin.host.config.modelAuthored"
	SettingsFieldModelAuthoredHelp   Key = "settings.field.plugin.host.config.modelAuthored.help"
	SettingsFieldSpeechProvider      Key = "settings.field.x.speech.config.defaultProvider"
	SettingsFieldSpeechProviderHelp  Key = "settings.field.x.speech.config.defaultProvider.help"
	SettingsFieldSpeechLanguage      Key = "settings.field.x.speech.config.language"
	SettingsFieldSpeechLanguageHelp  Key = "settings.field.x.speech.config.language.help"
	SettingsFieldTimelineReports     Key = "settings.field.x.timeline.reports.config.reports"
	SettingsFieldTimelineReportsHelp Key = "settings.field.x.timeline.reports.config.reports.help"
)

// The kit gallery (Stage 3.13, C75): its title and introduction, and the sample
// text its examples draw, so every example shows in en and zh.
const (
	GalleryTitle        Key = "gallery.title"
	GalleryIntro        Key = "gallery.intro"
	GallerySampleAction Key = "gallery.sample.action"
	GallerySampleLabel  Key = "gallery.sample.label"
	GallerySampleHelp   Key = "gallery.sample.help"
	GallerySampleError  Key = "gallery.sample.error"
	GallerySampleReason Key = "gallery.sample.reason"
	GallerySampleTitle  Key = "gallery.sample.title"
	GallerySampleBody   Key = "gallery.sample.body"
	GallerySampleItem   Key = "gallery.sample.item"
	GallerySampleEmpty  Key = "gallery.sample.empty"
	GalleryOpen         Key = "gallery.open"
	GalleryDescribed    Key = "gallery.described"
)

// The composer (Stage 4.2, C77): its region and field labels, the send,
// continue and stop buttons, the waiting line of a running turn, the attachment
// list, the draft-save status (saved in another tab, not saved), and the labels of the Enter and Shift+Enter commands it registers.
const (
	ComposerLabel       Key = "composer.label"
	ComposerMessage     Key = "composer.message"
	ComposerSend        Key = "composer.send"
	ComposerContinue    Key = "composer.continue"
	ComposerCancel      Key = "composer.cancel"
	ComposerWaiting     Key = "composer.waiting"
	ComposerAttachments Key = "composer.attachments"
	ComposerStale       Key = "composer.stale"
	ComposerUnsaved     Key = "composer.unsaved"
	ComposerUnsynced    Key = "composer.unsynced"
	ComposerModel       Key = "composer.model"
	ComposerEffort      Key = "composer.effort"
	ComposerModelSelect Key = "composer.modelSelect"
	ComposerModelApply  Key = "composer.modelApply"
	KeysComposerSubmit  Key = "keys.composer.submit"
	KeysComposerNewline Key = "keys.composer.newline"
)

// The directory chooser (Stage 4.10, C83): its title, the breadcrumbs and their
// roots link, the typed path form, the folder list with its parent, empty and
// more entries, the add-workspace button and the new-folder form.
const (
	DirpickTitle   Key = "dirpick.title"
	DirpickCrumbs  Key = "dirpick.crumbs"
	DirpickRoots   Key = "dirpick.roots"
	DirpickPath    Key = "dirpick.path"
	DirpickGo      Key = "dirpick.go"
	DirpickFolders Key = "dirpick.folders"
	DirpickParent  Key = "dirpick.parent"
	DirpickEmpty   Key = "dirpick.empty"
	DirpickMore    Key = "dirpick.more"
	DirpickAdd     Key = "dirpick.add"
	DirpickName    Key = "dirpick.name"
	DirpickCreate  Key = "dirpick.create"
	DirpickOpen    Key = "dirpick.open"
)

// The upload control (DH-D-UICORE-8): the labels of a queued file's row.
const (
	UploadCancel    Key = "upload.cancel"
	UploadRetry     Key = "upload.retry"
	UploadFailed    Key = "upload.failed"
	UploadCancelled Key = "upload.cancelled"
	UploadTooLarge  Key = "upload.too-large"
)

// The first-run setup page and its notice (DH-D-WEBAPP-3, ui.setup).
const (
	SetupTitle        Key = "setup.title"
	SetupNone         Key = "setup.none"
	SetupPrivacy      Key = "setup.privacy"
	SetupPrivacyLink  Key = "setup.privacy.link"
	SetupProvider     Key = "setup.provider"
	SetupKey          Key = "setup.key"
	SetupKeyHelp      Key = "setup.key.help"
	SetupBaseURL      Key = "setup.base-url"
	SetupModel        Key = "setup.model"
	SetupSave         Key = "setup.save"
	SetupLater        Key = "setup.later"
	SetupNotice       Key = "setup.notice"
	SetupNoticeLink   Key = "setup.notice.link"
	SetupUnchecked    Key = "setup.unchecked"
	SetupNeedsConsent Key = "setup.needs-consent"
	SetupFailed       Key = "setup.failed"
	SetupKeyLeft      Key = "setup.key-left"
	SetupKeyEmpty     Key = "setup.key-empty"
	SetupKeyEnv       Key = "setup.key-env"
	SetupModelEmpty   Key = "setup.model-empty"
)

// The update rows and "check now" of the web product (DH-D-WEBAPP-10).
const (
	ProductUpdateAvailable   Key = "product.update.available"
	ProductUpdateUnsupported Key = "product.update.unsupported"
	ProductUpdateRestart     Key = "product.update.restart"
	ProductUpdateBaseline    Key = "product.update.baseline"
	ProductUpdateAutoOn      Key = "product.update.auto-on"
	ProductUpdateAutoOff     Key = "product.update.auto-off"
	ProductUpdateCheck       Key = "product.update.check"
	ProductUpdateCurrent     Key = "product.update.current"
	ProductUpdateNoOffer     Key = "product.update.no-offer"
	ProductUpdateFailed      Key = "product.update.failed"
)

// The web product's status, about page, stop and "this browser" card
// (DH-D-WEBAPP-4/5, ui.product).
const (
	ProductUnclean        Key = "product.unclean"
	ProductSafe           Key = "product.safe"
	ProductPlain          Key = "product.plain"
	ProductGone           Key = "product.gone"
	ProductAbout          Key = "product.about"
	ProductAboutRelease   Key = "product.about.release"
	ProductAboutCommit    Key = "product.about.commit"
	ProductAboutProfile   Key = "product.about.profile"
	ProductAboutHome      Key = "product.about.home"
	ProductAboutOrigin    Key = "product.about.origin"
	ProductAboutMode      Key = "product.about.mode"
	ProductStop           Key = "product.stop"
	ProductStopUnknown    Key = "product.stop.unknown"
	ProductStopRunning    Key = "product.stop.running"
	ProductStopIdle       Key = "product.stop.idle"
	ProductStopAgents     Key = "product.stop.agents"
	ProductStopQueued     Key = "product.stop.queued"
	ProductStopJobs       Key = "product.stop.jobs"
	ProductStopSchedules  Key = "product.stop.schedules"
	ProductStopFailed     Key = "product.stop.failed"
	ProductStopUnread     Key = "product.stop.unread"
	AttentionApproval     Key = "attention.approval"
	AttentionQuestion     Key = "attention.question"
	AttentionTurn         Key = "attention.turn"
	ProductAboutPeerRule  Key = "product.about.peer-rule"
	ProductAboutExposed   Key = "product.about.exposed"
	ProductAboutExposedNo Key = "product.about.exposed-none"
	ProductAboutNotices   Key = "product.about.notices"
	ProductStopConfirm    Key = "product.stop.confirm"
	ProductStopping       Key = "product.stopping"
	ProductBrowser        Key = "product.browser"
	ProductNotifyOn       Key = "product.notify.on"
	ProductNotifyOff      Key = "product.notify.off"
	ProductNotifyTurnOn   Key = "product.notify.turn-on"
	ProductNotifyTurnOff  Key = "product.notify.turn-off"
	ProductNotifyTest     Key = "product.notify.test"
	ProductNotifyTestText Key = "product.notify.test-title"
	ProductInstallHint    Key = "product.install-hint"
	ProductSignOut        Key = "product.sign-out"
	ProductSignIn         Key = "product.sign-in"
	ProductSignOutAll     Key = "product.sign-out-all"
	ProductDismiss        Key = "product.dismiss"
)

// The speech namespace (DH-D-XCUA-4): one message per outcome code of x/speech,
// keyed by the code with its slash as a dot.
const (
	SpeechUnavailable         Key = "speech.unavailable"
	SpeechUnknownProvider     Key = "speech.unknown-provider"
	SpeechUnsupportedLanguage Key = "speech.unsupported-language"
	SpeechInvalidAudio        Key = "speech.invalid-audio"
	SpeechTooLarge            Key = "speech.too-large"
	SpeechBusy                Key = "speech.busy"
	SpeechTimeout             Key = "speech.timeout"
	SpeechFailed              Key = "speech.failed"
	SpeechSharingOff          Key = "speech.sharing-off"
	SpeechProviders           Key = "speech.providers"
	SpeechNone                Key = "speech.none"
	SpeechSelected            Key = "speech.selected"
	SpeechLocation            Key = "speech.location"
	SpeechLanguages           Key = "speech.languages"
	SpeechConfinement         Key = "speech.confinement"
	VoiceRecord               Key = "voice.record"
	VoiceStop                 Key = "voice.stop"
	VoiceCancel               Key = "voice.cancel"
	VoiceInsert               Key = "voice.insert"
	VoiceDiscard              Key = "voice.discard"
	VoiceChanged              Key = "voice.changed"
	VoiceSaved                Key = "voice.saved"
	VoiceFailed               Key = "voice.failed"
	VoiceDenied               Key = "voice.denied"
	VoiceLost                 Key = "voice.lost"
	VoiceSetup                Key = "voice.setup"
)

// The read-only session share's owner badge, viewer banner, panel and list
// (x.session-share, DH-D-XSHARE-2/3).
const (
	ShareBadge       Key = "share.badge"
	ShareBanner      Key = "share.banner"
	ShareUntil       Key = "share.until"
	ShareJoined      Key = "share.joined"
	ShareWaiting     Key = "share.waiting"
	ShareStop        Key = "share.stop"
	ShareAction      Key = "share.action"
	ShareElsewhere   Key = "share.elsewhere"
	ShareUnlabelled  Key = "share.unlabelled"
	SharePanelTitle  Key = "share.panel.title"
	ShareExposure    Key = "share.exposure"
	ShareNotRedacted Key = "share.not-redacted"
	ShareInvite      Key = "share.invite"
	ShareLabel       Key = "share.label"
	ShareLifetime    Key = "share.lifetime"
	ShareAcknowledge Key = "share.acknowledge"
	ShareCreate      Key = "share.create"
	ShareLocal       Key = "share.local"
	ShareLive        Key = "share.live"
	ShareNone        Key = "share.none"
	ShareListTitle   Key = "share.list.title"
	ShareAudit       Key = "share.audit"
	ShareOpen        Key = "share.open"
	ShareEnded       Key = "share.ended"
)

// The owner's inspector (x/inspect, DH-D-XINSPECT-1).
const (
	InspectTitle           Key = "inspect.title"
	InspectTree            Key = "inspect.tree"
	InspectTreeInjects     Key = "inspect.tree.injects"
	InspectTreeProvides    Key = "inspect.tree.provides"
	InspectTreeEffects     Key = "inspect.tree.effects"
	InspectTreeTruncated   Key = "inspect.tree.truncated"
	InspectHTTP            Key = "inspect.http"
	InspectHTTPNone        Key = "inspect.http.none"
	InspectHTTPPending     Key = "inspect.http.pending"
	InspectHTTPDropped     Key = "inspect.http.dropped"
	InspectHTTPClear       Key = "inspect.http.clear"
	InspectHTTPRequest     Key = "inspect.http.request"
	InspectHTTPResponse    Key = "inspect.http.response"
	InspectHTTPTruncated   Key = "inspect.http.truncated"
	InspectProfile         Key = "inspect.profile"
	InspectProfileKind     Key = "inspect.profile.kind"
	InspectProfileSeconds  Key = "inspect.profile.seconds"
	InspectProfileTake     Key = "inspect.profile.take"
	InspectPending         Key = "inspect.pending"
	InspectLog             Key = "inspect.log"
	InspectLogType         Key = "inspect.log.type"
	InspectLogClass        Key = "inspect.log.class"
	InspectLogAll          Key = "inspect.log.all"
	InspectLogSeq          Key = "inspect.log.seq"
	InspectLogShow         Key = "inspect.log.show"
	InspectLogEarlier      Key = "inspect.log.earlier"
	InspectLogNewer        Key = "inspect.log.newer"
	InspectLogEmpty        Key = "inspect.log.empty"
	InspectLogFolds        Key = "inspect.log.folds"
	InspectLogCold         Key = "inspect.log.cold"
	InspectStats           Key = "inspect.stats"
	InspectStatsTurn       Key = "inspect.stats.turn"
	InspectStatsStep       Key = "inspect.stats.step"
	InspectStatsTrigger    Key = "inspect.stats.trigger"
	InspectStatsFirst      Key = "inspect.stats.first"
	InspectStatsModel      Key = "inspect.stats.model"
	InspectStatsTools      Key = "inspect.stats.tools"
	InspectStatsInput      Key = "inspect.stats.input"
	InspectStatsCacheRead  Key = "inspect.stats.cache-read"
	InspectStatsCacheWrite Key = "inspect.stats.cache-write"
	InspectStatsOutput     Key = "inspect.stats.output"
	InspectStatsAttempts   Key = "inspect.stats.attempts"
	InspectStatsCalls      Key = "inspect.stats.calls"
	InspectStatsTotal      Key = "inspect.stats.total"
	InspectStatsOutside    Key = "inspect.stats.outside"
	InspectStatsDelegated  Key = "inspect.stats.delegated"
	InspectStatsReports    Key = "inspect.stats.reports"
	InspectStatsEmpty      Key = "inspect.stats.empty"
)

var keys = []Key{
	InspectPending, InspectLog, InspectLogType, InspectLogClass, InspectLogAll, InspectLogSeq,
	InspectLogShow, InspectLogEarlier, InspectLogNewer, InspectLogEmpty, InspectLogFolds, InspectLogCold,
	InspectStats, InspectStatsTurn, InspectStatsStep, InspectStatsTrigger, InspectStatsFirst, InspectStatsModel,
	InspectStatsTools, InspectStatsInput, InspectStatsCacheRead, InspectStatsCacheWrite, InspectStatsOutput, InspectStatsAttempts,
	InspectStatsCalls, InspectStatsTotal, InspectStatsOutside, InspectStatsDelegated, InspectStatsReports, InspectStatsEmpty,
	WorkTrajOverview, WorkTrajOverviewPending, WorkTrajRequests, WorkTrajBuckets, WorkTrajTimes, WorkTrajEarlierPart,
	WorkTrajLaterPart, WorkTrajZoomIn, WorkTrajZoomOut, WorkTrajValue, WorkTrajValueShow, WorkTrajValueEvicted,
	WorkTrajValueNotLive, WorkTrajValueTooLarge,
	InspectTitle, InspectTree, InspectTreeInjects, InspectTreeProvides, InspectTreeEffects, InspectTreeTruncated,
	InspectHTTP, InspectHTTPNone, InspectHTTPPending, InspectHTTPDropped, InspectHTTPClear, InspectHTTPRequest, InspectHTTPResponse, InspectHTTPTruncated,
	InspectProfile, InspectProfileKind, InspectProfileSeconds, InspectProfileTake, FeatureGuideInspect, FeatureGuideInspectDesc,
	WebForgeryOrigin, WebForgeryToken, WebUploadNotMultipart, WebBodyUnreadable, WebBodyTooLarge,
	WebFormNotURLEncoded, WebFormUnparsable, WebFormNoFields, WebResourceNotFound, WebHandlerTimeout,
	WebSessionNotLive, WebSessionNoResume, WebSessionResumeFailed, WebDownloadPrecondition, WebDownloadRange,
	WebRouteChanged, WebFormInvalid, WebAccessNoPolicy, WebAccessDenied, WebRefuseSource, WebRefuseHost,
	WebRefuseUntrustedPeer, WebRefuseTokenParameter, WebRefuseOrigin, WebRefuseUnauthorized, WebRefuseDenied,
	WebRefuseStarting, WebRefuseInternal, WebRefuseOther, WebProblemRequest, WebOnward,
	WebFormIssueRequired, WebFormIssueUnknown, WebFormIssueType, WebFormIssueEnum, WebFormIssueTooShort,
	WebFormIssueTooLong, WebFormIssueTooSmall, WebFormIssueTooLarge, WebFormIssueAbove, WebFormIssueBelow, WebFormIssuePattern, WebFormIssueOther,
	WebFormIssueSeparator,
	WebStatus400, WebStatus401, WebStatus403, WebStatus404, WebStatus405, WebStatus409, WebStatus412,
	WebStatus413, WebStatus416, WebStatus422, WebStatus429, WebStatus500, WebStatus503,
	StreamTabMissing, StreamStoreNotLoaded, StreamReconnectTooFast, StreamBadCursor,
	WorkspacesOwnerOnly, WorkspacesNotACount, WorkspacesSessionWorking, WorkspacesDatabaseBusy,
	WorkspacesArchived, WorkspacesUndo, WorkspacesRestored, WorkspacesStopTitle, WorkspacesStopBody, WorkspacesStopArchive,
	WorkspacesInteractionSettled, WorkspacesNoInteraction, WorkspacesNoLiveGrants,
	WorkspacesNoInteractionRegistry, WorkspacesNoGrantTable, WorkspacesNoLiveSessions,
	WorkspacesNoWorkspaceRegistry, WorkspacesNoDocuments, WorkspacesNoArchiver, WorkspacesNoDirectoryBrowser, WorkspacesNoMenus,
	WorkspacesWorkspaceNotFound, WorkspacesNoSession, WorkspacesWorkspaceExists, WorkspacesSessionActive,
	WorkspacesArchiveConflict, WorkspacesNotADirectory, WorkspacesWorkspaceInvalid, WorkspacesOutsideWorkspace,
	WorkspacesOutsideRoots, WorkspacesDirectoryDenied, WorkspacesDirectoryNotFound, WorkspacesDirectoryExists,
	WorkspacesDirectoryInvalid, WorkspacesHumanSettled, WorkspacesHumanUnknown, WorkspacesGrantNotFound,
	WorkspacesHumanNotYours, WorkspacesHumanInvalid,
	ConversationFailureEmptyResponse, ConversationFailureRateLimit, ConversationFailureServer,
	ConversationFailureTimeout, ConversationFailureTransport, ConversationFailureStreamClosed,
	ConversationInvalid, ConversationNotContinuable, ConversationNotAvailableYet, ConversationUnknownModel, ConversationSubagentSession,
	ConversationWriterHeld, ConversationNotFound, ConversationPreset, ConversationInternal,
	ShellProduct, ShellSkip, ShellNav, ShellAside, ShellNotices, ShellUnavailable, ShellReleaseChanged, ShellReleaseReload, SessionsTitleHome, SessionsTitleSession,
	KitClose, KitCancel, KitCopy, KitCopied, KitMoreActions, KitShowMore, KitFilter, KitResults, KitUnavailable, KitNoActions, KitDockClose, KitDockSplit, KitDockMerge, KitDockMove, KitDockOneTab, KitMoreFor, KitMenuFailed,
	RenderTruncated,
	InventoryTitle, InventoryComponents, InventoryColumnComponent, InventoryColumnKind, InventoryColumnName,
	InventoryColumnBundle, InventoryKindComponent, InventoryKindRoute, InventoryKindRegion, InventoryKindSource,
	InventoryKindIsland, InventoryKindContribution, InventoryEmpty, InventoryPlugins, InventoryPluginsNotAvailableYet,
	InventoryPluginsAttached,
	StateLabel, StateConnecting, StateLive, StateReconnecting, StateStalled, StateParked, StateReset,
	StateOffline, StateStopped, StateRetry,
	TranscriptFailed, TranscriptEarlier, UsertextMasked, RemoteimageLoad, RemoteimageFailed, RemoteimageRefused,
	TranslateToolbar, TranslateNone, TranslateSettings, TranslateUnavailable, TranslateFailed, TranslateTranslating,
	TranslateTranslated, TranslateUnwritable, TranslateIdle, TranslateOriginalOnly, TranslateViewOriginal, TranslateViewTranslation, TranslateRetry,
	FeatureGuideReasoningTranslation, FeatureGuideReasoningTranslationDesc, FeatureGuideFeatureGuide, FeatureGuideFeatureGuideDesc,
	FeatureGuideBrowser, FeatureGuideBrowserDesc, FeatureGuideComputerMCP, FeatureGuideComputerMCPDesc,
	FeatureGuideHooks, FeatureGuideHooksDesc, FeatureGuideWorktree, FeatureGuideWorktreeDesc,
	FeatureGuideWebhook, FeatureGuideWebhookDesc, FeatureGuideTermtools, FeatureGuideTermtoolsDesc,
	FeatureGuideForge, FeatureGuideForgeDesc, ForgeTitle, ForgeEmpty, ForgeRefresh, ForgeLoading,
	ForgeNoProvider, ForgeReadFailed, ForgeLookupFailed, ForgeUnknown, ForgeStateOpen, ForgeStateDraft,
	ForgeStateClosed, ForgeStateMerged, ForgeChecksNone, ForgeChecksPending, ForgeChecksPassing, ForgeChecksFailing,
	ForgeReviewNone, ForgeReviewRequired, ForgeReviewApproved, ForgeReviewChanges, ForgeMergeMergeable, ForgeMergeConflicting,
	ForgeThreads, ForgeIssues, ForgeWorktree, ForgeWorktreeName, ForgeWorktreeFrom, ForgeWorktreeCreate,
	ForgeWorktreeLeave, ForgeWorktreeRestore, ForgeWorktreeStarted, ForgeWorktreeBusy, ForgeWorktreeOff, ForgeCleanupRunning,
	ForgeCleanupRetained, ForgeCleanupUncertain, ForgeCleanupRemoved, ForgeAsOf, ForgeChangesNone, ForgeChangesCount, ForgeChangesFiltersSkipped,
	ForgeCheckout, ForgeCheckoutDetached, ForgeCheckoutDistance, ForgeWorktreeCreating, ForgeWorktreeFailed, ForgeWorktreeRetry,
	ForgeWorktreeDismiss, ForgeWorktreeNone, ForgeSignIn, ForgeSignInText,
	ForgeAdd, ForgeAddURL, ForgeRemove, ForgeRemoved, ForgeUndo, ForgeAddressUnknown, ForgeNotBound,
	ForgeChanges, ForgeAsk, ForgeAskText, ForgeAskOff,
	FeatureGuideAutoreview, FeatureGuideAutoreviewDesc, FeatureGuideRalph, FeatureGuideRalphDesc,
	FeatureGuideSessionRecall, FeatureGuideSessionRecallDesc,
	FeatureGuideTimeline, FeatureGuideTimelineDesc,
	FeatureGuideChatImport, FeatureGuideChatImportDesc,
	ChatImportTitle, ChatImportOpen, ChatImportHelp, ChatImportWorkspace, ChatImportWorkspaceNone, ChatImportFile,
	ChatImportSubmit, ChatImportNone, ChatImportUploading, ChatImportImporting, ChatImportRefresh, ChatImportDone,
	ChatImportFailed, ChatImportSessions, ChatImportAlready, ChatImportSkipped, ChatImportOmitted, ChatImportCopyLeft,
	ChatImportCauseArchive, ChatImportCauseArchiveSize, ChatImportCauseEntrySize, ChatImportCauseHost, ChatImportCauseIndex,
	ChatImportCauseMalformed, ChatImportCauseMissing, ChatImportCauseNotStored, ChatImportCauseStopped, ChatImportCauseVersion,
	ChatImportBusy, ChatImportTooLarge, ChatImportNoWorkspace, ChatImportBadForm, ChatImportStopping,
	FeedbackSessionOpen, FeedbackSessionText, FeedbackAttach, FeedbackSubmit, FeedbackExport, FeedbackNotSent, FeedbackSent, FeedbackNoUpload, FeedbackPending, FeedbackUploading, FeedbackUploadEnded, FeedbackUploadReplaced, FeedbackUploadUnrecorded,
	FeedbackUp, FeedbackDown, FeedbackClear, FeedbackNote, FeedbackRemark, FeedbackSave, FeedbackCategoryGeneral,
	FeedbackCategoryBug, FeedbackCategoryIdea, FeedbackTooLong, FeedbackTextLength, FeedbackKept, FeedbackQueued, FeedbackChanged,
	FeedbackOpen, FeedbackTitle, FeedbackBack,
	DocksTitle, DocksIdle, DocksMissing, DocksPlan, DocksPlanOn, DocksPlanOff, DocksPlanEnter, DocksPlanLeave,
	DocksGoal, DocksGoalNone, DocksGoalRounds, DocksGoalBlocked, DocksGoalObjective, DocksGoalMaxRounds, DocksGoalSave,
	DocksGoalPause, DocksGoalResume, DocksGoalClear, DocksGoalChanged, DocksGoalRefused, DocksGoalInvalid,
	DocksGoalPhaseActive, DocksGoalPhasePaused, DocksGoalPhaseBlocked, DocksGoalPhaseDone,
	DocksTasks, DocksTasksNone, DocksTaskPending, DocksTaskInProgress, DocksTaskCompleted,
	ReviewApprove, ReviewChanges, ReviewChangesLabel, ReviewDismiss,
	PreviewDownload, PreviewMore, PreviewNotText, PreviewTooLarge, PreviewSheets, PreviewSheetCut,
	PreviewPDFOpen, PreviewOfficeUnavailable, PreviewChanged, PreviewStale, PreviewReload,
	PreviewFiles, PreviewFilesRoot, PreviewFilesSearch, PreviewFilesEmpty, PreviewFilesNone, PreviewFilesMore,
	PreviewFilesCut, PreviewFilesShowHidden, PreviewFilesHideHidden, PreviewFilesBeside,
	SessionpanelToggle, SessionpanelTitle, SessionpanelEnvironment, SessionpanelFolder, SessionpanelWorld,
	SessionpanelWorldLocal, SessionpanelWorldSSH, SessionpanelMode, SessionpanelModeReadOnly,
	SessionpanelModeWorkspace, SessionpanelModeFullAccess, SessionpanelDock, SessionpanelUndock,
	SessionpanelUpload, SessionpanelUploadCount, SessionpanelUploadDigest, SessionpanelUploadDestination,
	SessionpanelUploadMore, SessionpanelUploadEarlier, SessionpanelUploadSend,
	SessionpanelUploadIdentity, SessionpanelUploadIdentityNew, SessionpanelUploadCancel,
	OpeninTitle, OpeninItem, OpeninOpened, OpeninOwnerLocal, OpeninUnregistered, OpeninUnknownApp,
	OpeninPathRefused, OpeninFailed, OpeninPlugins, CreatorDraft, CreatorNoWorkspace,
	SideTitle, SideClose, SidePopOut, SideEmpty, SideGone, SideFull, SideBusy, SideBusyGo, SideBusyKeep, SideSplit, SideUnsplit, SideMove, SideKindFile, SideAgent,
	TermTitle, TermNew, TermGone, TermNoScript, TermDisconnected, TermEnded, TermControl, TermViewer, TermAgent, TermByAgent, TermByPerson,
	WorkRunTitle, WorkRunStarting, WorkRunRunning, WorkRunStopping, WorkRunCompleted, WorkRunFailed, WorkRunCancelled,
	WorkRunTimeout, WorkRunInterrupted, WorkRunMembers, WorkRunNoPhase, WorkRunMemberRunning, WorkRunMemberCompleted,
	WorkRunMemberFailed, WorkRunMemberCancelled, WorkRunMemberUnknown, WorkRunCleanupIncomplete, WorkRunStop, WorkRunJob,
	WorkJobsTitle, WorkJobsFinished, WorkJobsStop, WorkJobsUnknown, WorkJobsRunning, WorkJobsLive, WorkJobsStopping,
	WorkJobsCompleted, WorkJobsKilled, WorkJobsFailed, WorkJobsOutput, WorkJobsOutputLossy, WorkJobsOutputSpills,
	WorkJobsOutputEarlier, WorkJobsOutputLater, WorkJobsOutputEmpty,
	WorkTrajTitle, WorkTrajKindUser, WorkTrajKindAssistant, WorkTrajKindTool, WorkTrajKindSystem, WorkTrajKindContext,
	WorkTrajKindCompaction, WorkTrajKind, WorkTrajKindAll, WorkTrajRunning, WorkTrajDone, WorkTrajFailed, WorkTrajInterrupted,
	WorkTrajTurn, WorkTrajStep, WorkTrajDuration, WorkTrajTokens, WorkTrajFailedAttempts, WorkTrajInspect, WorkTrajEarlier, WorkTrajNewer,
	WorkTrajQuery, WorkTrajSearch, WorkTrajHits, WorkTrajCut, WorkTrajSearchMore, WorkTrajEmpty, WorkTrajRange, WorkTrajPageEarlier,
	WorkTrajPageLater,
	WorkTreeTitle, WorkTreeRunningCount, WorkTreeRuns, WorkTreeCleanupFailed, WorkTreeStop, WorkTreeStateRunning, WorkTreeStateCompleted, WorkTreeStateAborted, WorkTreeStateError, WorkTreeStateStartFailed, WorkTreeStateMaxTokens, WorkTreeStateInterrupted,
	WorkFilesTitle, WorkFilesChanged, WorkFilesPresented, WorkFilesReview, WorkFilesPreview, WorkFilesDownload, WorkFilesMore, WorkFilesEarlier, WorkFilesKeptCopy, WorkFilesSourceChanged, WorkFilesSourceMissing, WorkFilesSourceNotFile, WorkFilesNoPreview, WorkFilesCut, WorkFilesUnrecorded, WorkFilesAdded, WorkFilesModified, WorkFilesDeleted, WorkFilesTypeChanged,
	WorkPresetTitle, WorkPresetUse, WorkPresetLocked, WorkPresetBroken,
	WorkBoardTitle, WorkBoardTurnOn, WorkBoardTurnOff, WorkBoardConfirm, WorkBoardSubject, WorkBoardDescription, WorkBoardCreate, WorkBoardEmpty, WorkBoardPending, WorkBoardInProgress, WorkBoardCompleted, WorkBoardBlocked, WorkBoardUnowned, WorkBoardAdvisory, WorkBoardComplete, WorkBoardRelease, WorkBoardReopen, WorkBoardDelete, WorkBoardReassign, WorkBoardTimeline, WorkBoardUnread, WorkBoardPartial, WorkBoardNoMessages, WorkBoardOpen, WorkBoardOlder,
	WorkSchedTitle, WorkSchedNew, WorkSchedFilter, WorkSchedAll, WorkSchedActive, WorkSchedPaused, WorkSchedEnded, WorkSchedInvalidStatus, WorkSchedSearch, WorkSchedEmpty, WorkSchedMore, WorkSchedNoteElapsed, WorkSchedNoteGap, WorkSchedNoteOverlap, WorkSchedPreview, WorkSchedUnavailable, WorkSchedNext, WorkSchedByModel, WorkSchedPause, WorkSchedResume, WorkSchedDelete, WorkSchedDeleted, WorkSchedFieldTitle, WorkSchedFieldPrompt, WorkSchedFieldKind, WorkSchedFieldMinutes, WorkSchedFieldAt, WorkSchedFieldClock, WorkSchedFieldDays, WorkSchedFieldZone, WorkSchedFieldExpr, WorkSchedFieldTarget, WorkSchedFieldSession, WorkSchedKindAfter, WorkSchedKindEvery, WorkSchedKindAt, WorkSchedKindDaily, WorkSchedKindWeekly, WorkSchedKindCron, WorkSchedKindRRule, WorkSchedTargetSession, WorkSchedTargetNewOnce, WorkSchedTargetNew, WorkSchedSave, WorkSchedConflict, WorkSchedInvalid,
	ToolcardPreparing, ToolcardWaitingApproval, ToolcardRunning, ToolcardFinished, ToolcardFailed,
	ToolcardDenied, ToolcardCancelled, ToolcardNotStarted, ToolcardOutcomeUnknown,
	ToolcardArguments, ToolcardOutput, ToolcardLinesCut, ToolcardLines, ToolcardMore, ToolcardUnknownHint, ToolcardWaitingHint,
	ToolcardAllowedOnce, ToolcardAllowedByGrant, ToolcardTruncated, ToolcardReturnedLater, ToolcardReturnedFailed, ToolcardTodo,
	InteractionApproval, InteractionAllowOnce, InteractionAllowSession, InteractionDeny, InteractionAnswer,
	InteractionSessionWide, InteractionSettled, InteractionAgent, InteractionVia, InteractionCall,
	InteractionOrigin, InteractionReason, InteractionMode, InteractionScope,
	QuestionPending, QuestionAnsweredAs, QuestionClosed, QuestionUnknown, QuestionReplyQueued,
	QuestionInvalid, QuestionNoService, QuestionUnread,
	GrantCreated, GrantEnded, GrantStrip, GrantNone, GrantRevoke,
	GrantEndRevoked, GrantEndSessionEnded, GrantEndHostStopped, GrantEndPolicyChanged,
	BrandHome,
	NavLabel, NavUngrouped, NavUntitled, NavNewSession, NavStatusPending, NavStatusRunning, NavStatusUnread,
	NavEmpty, NavGroupEmpty, NavTruncated,
	NavActions, NavTitle, NavRename, NavFork, NavPin, NavUnpin, NavMoveUp, NavMoveDown, NavMore, NavHide, NavShow, NavPlugins, NavCreatePlugin, NavArchive, NavDelete, NavDeleteConfirm,
	NavFind, NavFindNone, NavFindMore, NavFindNoContent, NavFindPartial,
	KeysNavFocus, KeysComposerSend, KeysConflict, KeysInvalid, KeysUnknown,
	KeyhelpTitle, KeyhelpCommand, KeyhelpKeys, KeyhelpUnbound, KeyhelpChord, KeyhelpSave,
	KeyhelpDevice, KeyhelpRecord, KeyhelpRecording, KeyhelpReset, KeyhelpResetAll, KeyhelpClash, KeyhelpShadowed, KeyhelpInvalid, KeyhelpUnreadable, KeyhelpUnstored,
	ThemeMenu, ThemeScheme, ThemeLight, ThemeDark, ThemeSystem, ThemeSize, ThemeFont,
	ThemeFontSystem, ThemeFontSerif, ThemeFontMono, ThemeApply, ThemeGeneral,
	SettingsTitle, SettingsSections, SettingsGeneral, SettingsLive, SettingsLayer, SettingsLayerNone,
	SettingsKeys, SettingsKeysOpen, SettingsLanguage, SettingsLanguageBrowser, SettingsLanguageRefused, SettingsRestartTitle, SettingsRestartNone, SettingsRestartApply, SettingsRestartApplied, SettingsRestartConflict, ChatFileFit, ChatFileActual, ChatFileDownload, ChatFileCopy, ChatFileCopied, ChatFileCopyImage, ChatFileImageCopied, ChatFileLinkInstead, ChatFileCopyFailed, SettingsLiveNone, SettingsLiveOff, SettingsLivePending, SettingsLiveValue,
	SettingsLiveFrom, SettingsLiveSave, SettingsLiveComputed, SettingsLiveSecret,
	SettingsLiveReset, SettingsLiveConflict, SettingsLiveTrue, SettingsLiveFalse, SettingsLiveSharing,
	SettingsSharing, SettingsSharingNone, SettingsSharingOff, SettingsSharingOffHelp, SettingsSharingLocked,
	SettingsSharingSenders, SettingsSharingTurnOn, SettingsSharingTurnOff, SettingsSharingReadOnly,
	SettingsSharingDest, SettingsSharingNoDest, SettingsSharingOrigins, SettingsSharingNoOrigin, SettingsSharingEndpoint, SettingsSharingEndpointOK,
	SettingsSharingStateOn, SettingsSharingStateOff, SettingsSharingStateUnav, SettingsSharingStateStop,
	SettingsSharingUnswitched, SettingsSharingUnModel, SettingsSharingUnUpdate, SettingsSharingUnShare, SettingsSharingUnCodeHost,
	SettingsFieldPersonaPrefix, SettingsFieldPersonaPrefixHelp, SettingsFieldPersonaSuffix, SettingsFieldPersonaSuffixHelp,
	SettingsFieldSharingOff, SettingsFieldSharingOffHelp, SettingsFieldSharingKinds, SettingsFieldSharingKindsHelp,
	SettingsFieldDefaultPreset, SettingsFieldDefaultPresetHelp,
	SettingsFieldHooksTrusted, SettingsFieldHooksTrustedHelp,
	SettingsProviders, SettingsProvidersOff, SettingsProvidersNone, SettingsProvidersConsent, SettingsProvidersConsentGo, SettingsProvidersBaseURL, SettingsProvidersVendor, SettingsProvidersFrom, SettingsProvidersKey, SettingsProvidersKeySet, SettingsProvidersKeyUnset, SettingsProvidersKeyHelp, SettingsProvidersKeySave, SettingsProvidersModels, SettingsProvidersModelsSave, SettingsProvidersRemove, SettingsProvidersRemoveKey, SettingsProvidersReadOnly, SettingsProvidersAdd, SettingsProvidersProtocol, SettingsProvidersID, SettingsProvidersAddSave, SettingsProvidersAddHelp, SettingsProvidersSaved, SettingsProvidersFailed, SettingsProvidersStale, SettingsProvidersNeedConsent, SettingsProvidersKeyEmpty, SettingsProvidersKeyEnv,
	SettingsPlugins, SettingsPluginsOff, SettingsPluginsNone, SettingsPluginsState, SettingsPluginsStopped, SettingsPluginsOffLaunch,
	SettingsPluginsDisabled, SettingsPluginsGranted, SettingsPluginsGrantedNone, SettingsPluginsProtected, SettingsPluginsAdd,
	SettingsPluginsDir, SettingsPluginsDirHelp, SettingsPluginsInspect, SettingsPluginsProtocol, SettingsPluginsCommand,
	SettingsPluginsDigest, SettingsPluginsFiles, SettingsPluginsRequests, SettingsPluginsRequestsNone, SettingsPluginsAddHelp,
	SettingsPluginsAddSave, SettingsPluginsAdded, SettingsPluginsFailed, SettingsPluginsChanged,
	SettingsPluginsApproved, SettingsPluginsRestarted, SettingsPluginsRemoved, SettingsPluginsReview, SettingsPluginsReviewHelp, SettingsPluginsRestart, SettingsPluginsRemove, SettingsPluginsRemoveConfirm, SettingsPluginsRef,
	SettingsConnections, SettingsConnectionsMCP, SettingsConnectionsMCPOff, SettingsConnectionsMCPNone, SettingsConnectionsMCPTools,
	SettingsConnectionsMCPUnlist, SettingsConnectionsWeb, SettingsConnectionsWebOff, SettingsConnectionsWebSearch,
	SettingsConnectionsWebFetch, SettingsConnectionsWebAuto, SettingsConnectionsWebNone, SettingsConnectionsHeld,
	SettingsPluginsSourceChanged, SettingsPluginsExit, SettingsPluginsRestarts,
	SettingsPluginsFeatures, SettingsPluginsFeaturesHelp, SettingsPluginsFeatureOn, SettingsPluginsFeatureOff, SettingsPluginsFeatureHeld,
	SettingsPluginsFeatureTurnOn, SettingsPluginsFeatureTurnOff, SettingsPluginsFeatureSwitched, SettingsPluginsFeatureRefused, SettingsPluginsFeatureUnknown,
	SettingsConnectionsWebProv, SettingsConnectionsWebAutoC, SettingsConnectionsWebSave, SettingsConnectionsWebSaved, SettingsConnectionsWebFailed,
	SettingsConnectionsAcct, SettingsConnectionsAcctUnlinked, SettingsConnectionsAcctLinking, SettingsConnectionsAcctLinked, SettingsConnectionsAcctExpired, SettingsConnectionsAcctUnavail, SettingsConnectionsAcctLink, SettingsConnectionsAcctRelink, SettingsConnectionsAcctUnlink, SettingsConnectionsAcctOpen, SettingsConnectionsAcctDone, SettingsConnectionsAcctFailed, SettingsConnectionsConnectors, SettingsConnectionsConnectorsNo,
	SettingsConnectionsAcctRevoked, SettingsConnectionsAcctUnconf, SettingsConnectionsAcctNoRevoke, SettingsConnectionsAcctRemove,
	SettingsConnectionsSetInstall, SettingsConnectionsSetVerify, SettingsConnectionsSetInstalled, SettingsConnectionsSetVerified, SettingsConnectionsElsewhere,
	SettingsFieldSearchProvider, SettingsFieldSearchProviderHelp, SettingsFieldFetchProvider, SettingsFieldFetchProviderHelp,
	SettingsFieldModelAuthored, SettingsFieldModelAuthoredHelp,
	SettingsFieldSpeechProvider, SettingsFieldSpeechProviderHelp, SettingsFieldSpeechLanguage, SettingsFieldSpeechLanguageHelp,
	SettingsFieldTimelineReports, SettingsFieldTimelineReportsHelp,
	TimelineTitle, TimelinePercent, TimelineActive, TimelineSelected, TimelineWeight, TimelineStatusPending,
	TimelineStatusActive, TimelineStatusPaused, TimelineStatusBlocked, TimelineStatusDone, TimelinePriority, TimelinePriorityNormal,
	TimelinePriorityHigh, TimelinePriorityTop, TimelinePause, TimelinePauseNote, TimelineContinue, TimelineComment,
	TimelineCommentText, TimelineCommentSend, TimelineDiscussions, TimelineAskedPause, TimelineAskedContinue, TimelineUnread,
	TimelineReply, TimelineExport, TimelineImport, TimelineImportFile, TimelineImportCopy, TimelineImportNone,
	TimelineDenied, TimelineReports, TimelineReportsNone, TimelineReportsDay, TimelineReportsLevel, TimelineReportsPeriod,
	TimelineReportsPrevious, TimelineReportsNext,
	SpeechUnavailable, SpeechUnknownProvider, SpeechUnsupportedLanguage, SpeechInvalidAudio, SpeechTooLarge,
	SpeechBusy, SpeechTimeout, SpeechFailed, SpeechSharingOff, SpeechProviders, SpeechNone, SpeechSelected,
	SpeechLocation, SpeechLanguages, SpeechConfinement, VoiceRecord, VoiceStop, VoiceCancel, VoiceInsert, VoiceDiscard,
	VoiceChanged, VoiceSaved, VoiceFailed, VoiceDenied, VoiceLost, VoiceSetup,
	SettingsPermissions, SettingsPermissionsOff, SettingsPermissionsDefault, SettingsPermissionsDefaultHelp,
	SettingsPermissionsDefaultRO, SettingsPermissionsSave, SettingsPermissionsSessions, SettingsPermissionsNoSessions,
	SettingsPermissionsCurrent, SettingsPermissionsGrants, SettingsPermissionsSwitch, SettingsPermissionsSwitched,
	SettingsPermissionsFailed, SettingsPermissionsSaved, SettingsPermissionsUnread, SettingsPermissionsPresetRO, SettingsPermissionsPresetWW, SettingsPermissionsPresetDFA,
	SettingsPermissionsExposed, SettingsPermissionsExposedHelp,
	SettingsSkills, SettingsSkillsOff, SettingsSkillsNone, SettingsSkillsSource,
	SettingsSkillsShadowed, SettingsSkillsDisabled, SettingsSkillsSkipped, SettingsSkillsProviders, SettingsSkillsIncomplete,
	GalleryTitle, GalleryIntro, GallerySampleAction, GallerySampleLabel, GallerySampleHelp, GallerySampleError,
	GallerySampleReason, GallerySampleTitle, GallerySampleBody, GallerySampleItem, GallerySampleEmpty, GalleryOpen, GalleryDescribed,
	ComposerLabel, ComposerMessage, ComposerSend, ComposerContinue, ComposerCancel, ComposerWaiting,
	ComposerAttachments, ComposerStale, ComposerUnsaved, ComposerUnsynced, ComposerModel, ComposerEffort,
	ComposerModelSelect, ComposerModelApply, KeysComposerSubmit, KeysComposerNewline,
	DirpickTitle, DirpickCrumbs, DirpickRoots, DirpickPath, DirpickGo, DirpickFolders, DirpickParent,
	DirpickEmpty, DirpickMore, DirpickAdd, DirpickName, DirpickCreate, DirpickOpen,
	UploadCancel, UploadRetry, UploadFailed, UploadCancelled, UploadTooLarge,
	SetupTitle, SetupNone, SetupPrivacy, SetupPrivacyLink, SetupProvider, SetupKey, SetupKeyHelp, SetupBaseURL,
	SetupModel, SetupSave, SetupLater, SetupNotice, SetupNoticeLink, SetupUnchecked, SetupNeedsConsent, SetupFailed,
	SetupKeyLeft, SetupKeyEmpty, SetupKeyEnv, SetupModelEmpty,
	ProductUpdateAvailable, ProductUpdateUnsupported, ProductUpdateRestart, ProductUpdateBaseline, ProductUpdateAutoOn, ProductUpdateAutoOff,
	ProductUpdateCheck, ProductUpdateCurrent, ProductUpdateNoOffer, ProductUpdateFailed,
	ProductUnclean, ProductSafe, ProductPlain, ProductGone, ProductAbout, ProductAboutRelease, ProductAboutCommit, ProductAboutProfile,
	ProductAboutHome, ProductAboutOrigin, ProductAboutMode, ProductStop, ProductStopUnknown, ProductStopRunning,
	ProductStopIdle, ProductStopConfirm, ProductStopping, ProductBrowser, ProductNotifyOn, ProductNotifyOff,
	ProductNotifyTurnOn, ProductNotifyTurnOff, ProductNotifyTest, ProductNotifyTestText, ProductInstallHint, ProductSignOut,
	ProductSignIn, ProductSignOutAll, ProductDismiss,
	ProductStopAgents, ProductStopQueued, ProductStopJobs, ProductStopSchedules, ProductStopFailed, ProductStopUnread, AttentionApproval, AttentionQuestion, AttentionTurn, ProductAboutPeerRule,
	ProductAboutExposed, ProductAboutExposedNo, ProductAboutNotices,
	ShareBadge, ShareBanner, ShareUntil, ShareJoined, ShareWaiting, ShareStop, ShareAction, ShareElsewhere, ShareUnlabelled, SharePanelTitle, ShareExposure, ShareNotRedacted, ShareInvite, ShareLabel, ShareLifetime, ShareAcknowledge, ShareCreate, ShareLocal, ShareLive, ShareNone, ShareListTitle, ShareAudit, ShareOpen, ShareEnded,
}

// Keys are the typed keys, in declaration order.
func Keys() []Key { return append([]Key(nil), keys...) }
