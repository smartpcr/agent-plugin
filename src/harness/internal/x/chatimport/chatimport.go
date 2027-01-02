// Package chatimport imports the conversations of a chat export of the vendor's
// website as sessions that can be continued (DH-D-XINSPECT-7, C227).
//
// The export is a ZIP or the directory it was extracted to; both are read as an
// fs.FS. What its files declare is held to the limits before any is opened, and a
// file that then holds more than it declared stops being read there. An export of
// another version, without a usable index, with a name used twice or over a limit
// is refused whole. After that a conversation stands alone (DH-ADR-XINSPECT-7):
// one that cannot be mapped, or that the store refuses, is skipped with a reason
// and the next older one takes its place. A home that cannot be written (a full
// disk, a lock another process holds) ends the import with that error instead.
//
// Each session is written by the store's export importer in one transaction with
// its membership of the workspace, after its images, so an import that is cut off
// leaves no session half written, outside the workspace or without an image it
// cites. The session records where
// it came from as imported_from, "deepseek-chat/<conversation id>@<updated_at>":
// a conversation the home holds under that key is left alone unless a copy is
// asked for, and one the website changed since is imported again. The session's
// id is derived from the key, so two processes importing one export at the same
// time cannot both store a conversation.
//
//dsh:untrusted-parser a chat export is a file a person downloaded
package chatimport

import (
	"context"
	"database/sql"
	"io"
	"io/fs"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons an export is refused whole.
const (
	// ReasonBadArchive is a file that is no readable export: a name used twice or
	// leading outside it, or an entry that cannot be read. The latter skips a
	// conversation.
	ReasonBadArchive herr.Reason = "chatimport/bad-archive"
	// ReasonUnsupportedVersion is an export format this build does not read.
	ReasonUnsupportedVersion herr.Reason = "chatimport/unsupported-version"
	// ReasonBadIndex is an export whose list of conversations is unusable.
	ReasonBadIndex herr.Reason = "chatimport/bad-index"
	// ReasonArchiveTooLarge is an export over Config.MaxArchiveBytes.
	ReasonArchiveTooLarge herr.Reason = "chatimport/archive-too-large"
	// ReasonEntryTooLarge is a file over Config.MaxEntryBytes, or one that holds
	// more than it declares. The latter skips a conversation.
	ReasonEntryTooLarge herr.Reason = "chatimport/entry-too-large"
	// ReasonBusy is an import started while another one runs.
	ReasonBusy herr.Reason = "chatimport/busy"
)

// The reasons a single conversation is skipped.
const (
	// ReasonMissingEntry is a conversation of the index the export has no file for.
	ReasonMissingEntry herr.Reason = "chatimport/missing-entry"
	// ReasonMalformed is a conversation file that cannot be mapped.
	ReasonMalformed herr.Reason = "chatimport/malformed"
	// ReasonNotStored is a conversation the store refused for what it holds or
	// for its id, not one a failing home could not take.
	ReasonNotStored herr.Reason = "chatimport/not-stored"
)

const (
	// keyPrefix begins the provenance of every imported conversation.
	keyPrefix = "deepseek-chat/"
	// replyCodePrefix begins the code of a turn whose reply was left out.
	replyCodePrefix = "chatimport/reply-"
)

// Config is chatimport.Config; a zero field takes its default.
type Config struct {
	// MaxSessions is how many conversations one import stores: 1,000.
	MaxSessions int `json:"maxSessions,omitempty"`
	// MaxArchiveBytes bounds what the export's files declare together: 512 MiB.
	MaxArchiveBytes int64 `json:"maxArchiveBytes,omitempty"`
	// MaxEntryBytes bounds one file of the export: 256 MiB.
	MaxEntryBytes int64 `json:"maxEntryBytes,omitempty"`
}

// Limits are the limits in force.
type Limits = Config

func (c Config) withDefaults() Config {
	if c.MaxSessions <= 0 {
		c.MaxSessions = 1000
	}
	if c.MaxArchiveBytes <= 0 {
		c.MaxArchiveBytes = 512 << 20
	}
	if c.MaxEntryBytes <= 0 {
		c.MaxEntryBytes = 256 << 20
	}
	return c
}

// Options are the choices of one import.
type Options struct {
	// Workspace is the workspace the sessions join and work in. Plan ignores it.
	Workspace string
	// MaxSessions lowers Config.MaxSessions for this import; 0 leaves it.
	MaxSessions int
	// Copy imports conversations the home already holds once more.
	Copy bool
}

// Skip is a conversation left out, and why.
type Skip struct {
	Conversation string      `json:"conversation"`
	Title        string      `json:"title,omitempty"`
	Reason       herr.Reason `json:"reason"`
	Message      string      `json:"message"`
}

// Status is what an import does with a conversation.
type Status string

// The statuses of a plan.
const (
	StatusImport   Status = "import"
	StatusImported Status = "already-imported"
)

// Planned is one conversation of a plan. Title, Events and Images are those of
// the session an import writes, absent for one already imported.
type Planned struct {
	Conversation string    `json:"conversation"`
	Status       Status    `json:"status"`
	UpdatedAt    time.Time `json:"updatedAt"`
	Title        string    `json:"title,omitempty"`
	Events       int       `json:"events,omitempty"`
	Images       int       `json:"images,omitempty"`
}

// Plan is what an import would do.
type Plan struct {
	Conversations  []Planned `json:"conversations"`
	Skipped        []Skip    `json:"skipped"`
	OmittedByLimit int       `json:"omittedByLimit"`
}

// Result is what an import did. A conversation already imported counts towards
// the limit, so importing an export again adds nothing.
type Result struct {
	Sessions        []session.ID `json:"sessions"`
	Skipped         []Skip       `json:"skipped"`
	OmittedByLimit  int          `json:"omittedByLimit"`
	AlreadyImported int          `json:"alreadyImported"`
}

// Importer imports chat exports.
type Importer interface {
	Limits() Limits
	// Plan is the dry run: it reads and converts everything Run would and
	// writes nothing. While neither the export nor the home changes, Run takes
	// the conversations it names.
	Plan(ctx context.Context, src fs.FS, o Options) (Plan, error)
	// Run stores the newest conversations of src. It calls progress, when set,
	// with the conversations handled and the number it expects to handle. With
	// an error, a cancellation included, the result lists the sessions stored
	// before it, which stay.
	Run(ctx context.Context, src fs.FS, o Options, progress func(done, total int)) (Result, error)
	// Reserve takes the one import slot, which Run takes too, for an import
	// that is prepared before it runs. It is ReasonBusy while another has it.
	Reserve() (*Slot, error)
}

// Store is what the importer needs of the session store.
type Store interface {
	Import(ctx context.Context, r io.Reader, o sqlite.ImportOptions) (store.Header, error)
	ImportedFrom(ctx context.Context, prefix string) (map[string]string, error)
	Provenance(ctx context.Context, id string) (held bool, from string, err error)
}

// Workspaces is what the importer needs of the workspace registry, which must be
// in the database of the Store.
type Workspaces interface {
	Get(ctx context.Context, id string) (workspace.Workspace, error)
	AttachTx(ctx context.Context, tx *sql.Tx, id string, s session.ID) error
}

// Deps are where the importer writes. Plan uses Store alone, and a nil Store is a
// home that holds no session yet.
type Deps struct {
	Store      Store
	Blobs      *blob.Store
	Workspaces Workspaces
}

// New is an importer that writes to d.
func New(cfg Config, d Deps) Importer { return &importer{cfg: cfg.withDefaults(), deps: d} }
