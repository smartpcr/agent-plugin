package sqlite

// ApplicationID is the identity written into the header of every dsh.db
// (PRAGMA application_id): "DSH1" as a big-endian int32. A database carrying
// any other non-zero id is refused without being changed (DH-LIB-SQLITE-R12).
const ApplicationID = 0x44534831

// migrations is the numbered layout history of architecture.md §4.3: entry i
// takes a database from layout version i to i+1 (PRAGMA user_version). Entries
// are appended, never edited; a database whose version is past the end was
// written by a newer build and is refused.
var migrations = []string{
	// 1: the tables of architecture.md §4.3.
	`
CREATE TABLE sessions (
	-- uid is never reused (AUTOINCREMENT), so a handle opened on a deleted
	-- session never reads a later session that took the same id.
	uid              INTEGER PRIMARY KEY AUTOINCREMENT,
	id               TEXT    NOT NULL UNIQUE,
	created_at       INTEGER NOT NULL,
	cwd              TEXT    NOT NULL DEFAULT '',
	origin           TEXT    NOT NULL DEFAULT '',
	creator          TEXT    NOT NULL DEFAULT '',
	fork_source      TEXT    NOT NULL DEFAULT '',
	fork_through     INTEGER NOT NULL DEFAULT 0,
	inherited_count  INTEGER NOT NULL DEFAULT 0,
	delegation_depth INTEGER NOT NULL DEFAULT 0,
	preset           TEXT    NOT NULL DEFAULT '',
	next_seq         INTEGER NOT NULL DEFAULT 0 CHECK (next_seq >= 0),
	lease_epoch      INTEGER NOT NULL DEFAULT 0,
	lease_holder     TEXT,
	lease_pid        INTEGER NOT NULL DEFAULT 0,
	lease_kind       TEXT    NOT NULL DEFAULT '',
	lease_since      INTEGER NOT NULL DEFAULT 0,
	state            TEXT    NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'deleting')),
	last_event_at    INTEGER NOT NULL DEFAULT 0,
	bytes            INTEGER NOT NULL DEFAULT 0,
	imported_from    TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX sessions_recent ON sessions (last_event_at DESC, created_at DESC, id);
CREATE INDEX sessions_cwd ON sessions (cwd);
CREATE INDEX sessions_creator ON sessions (creator);

CREATE TABLE events (
	session   INTEGER NOT NULL REFERENCES sessions (uid),
	seq       INTEGER NOT NULL CHECK (seq >= 0),
	time      INTEGER NOT NULL,
	type      TEXT    NOT NULL CHECK (type <> ''),
	pv        INTEGER NOT NULL,
	ignorable INTEGER NOT NULL CHECK (ignorable IN (0, 1)),
	surface   INTEGER NOT NULL CHECK (surface IN (0, 1, 2)),
	env       TEXT,
	data      TEXT    NOT NULL,
	cold      TEXT,
	PRIMARY KEY (session, seq)
) STRICT, WITHOUT ROWID;

-- The log is immutable: no UPDATE ever, and a DELETE only while its session is
-- being deleted.
CREATE TRIGGER events_no_update BEFORE UPDATE ON events
BEGIN
	SELECT RAISE(ABORT, 'session/immutable: an event is never updated');
END;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events
WHEN (SELECT state FROM sessions WHERE uid = OLD.session) IS NOT 'deleting'
BEGIN
	SELECT RAISE(ABORT, 'session/immutable: an event is deleted only with its session');
END;

CREATE TABLE checkpoints (
	session       INTEGER NOT NULL REFERENCES sessions (uid),
	key           TEXT    NOT NULL CHECK (key <> ''),
	state_version INTEGER NOT NULL,
	seq           INTEGER NOT NULL CHECK (seq >= 0),
	state         TEXT    NOT NULL,
	PRIMARY KEY (session, key, state_version)
) STRICT, WITHOUT ROWID;

CREATE TABLE hosts (
	instance   TEXT    PRIMARY KEY,
	pid        INTEGER NOT NULL,
	kind       TEXT    NOT NULL,
	started_at INTEGER NOT NULL
) STRICT;

CREATE TABLE duties (
	name        TEXT    PRIMARY KEY,
	holder      TEXT,
	epoch       INTEGER NOT NULL DEFAULT 0,
	last_run_at INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE requests (
	id      TEXT PRIMARY KEY,
	session TEXT NOT NULL,
	kind    TEXT NOT NULL,
	drafts  TEXT NOT NULL,
	state   TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'applied', 'refused', 'expired'))
) STRICT;
`,
	// 2: the machine-state tables of docs/harness/areas/storage.md §6.2
	// (DH-D-STORAGE-1), written through internal/storage: typed records per
	// namespace, each namespace's revision and authority, and the workspace
	// registry.
	`
CREATE TABLE kv_ns (
	namespace TEXT    PRIMARY KEY CHECK (namespace <> ''),
	revision  INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0),
	authority TEXT    NOT NULL CHECK (authority IN ('authoritative', 'derived'))
) STRICT;

CREATE TABLE kv (
	namespace  TEXT    NOT NULL REFERENCES kv_ns (namespace),
	key        TEXT    NOT NULL CHECK (key <> ''),
	version    INTEGER NOT NULL CHECK (version >= 1),
	value      TEXT    NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (namespace, key)
) STRICT, WITHOUT ROWID;

CREATE TABLE workspaces (
	id             TEXT    PRIMARY KEY CHECK (id <> ''),
	path           TEXT    NOT NULL UNIQUE CHECK (path <> ''),
	requested_path TEXT    NOT NULL,
	title          TEXT    NOT NULL,
	position       INTEGER NOT NULL,
	created_at     INTEGER NOT NULL,
	updated_at     INTEGER NOT NULL
) STRICT;
CREATE INDEX workspaces_order ON workspaces (position, id);
`,
	// 3: workspace membership and session flags of docs/harness/areas/storage.md
	// DH-D-STORAGE-7 (DH-ADR-STORAGE-7): rows, not session events, so a process
	// that does not hold a session's lease can archive it. Both go with their
	// session's row, and membership with its workspace's row.
	`
CREATE TABLE workspace_sessions (
	session      INTEGER PRIMARY KEY REFERENCES sessions (uid) ON DELETE CASCADE,
	workspace    TEXT    NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
	attached_at  INTEGER NOT NULL
) STRICT;
CREATE INDEX workspace_sessions_by_workspace ON workspace_sessions (workspace, session);

CREATE TABLE session_flags (
	session    INTEGER PRIMARY KEY REFERENCES sessions (uid) ON DELETE CASCADE,
	archive    TEXT    NOT NULL DEFAULT '' CHECK (archive IN ('', 'pending', 'archived')),
	archive_at INTEGER NOT NULL DEFAULT 0,
	archive_owner TEXT NOT NULL DEFAULT '',
	pinned     INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0, 1)),
	updated_at INTEGER NOT NULL
) STRICT;

-- The first-use decision of EnsureDefault, once per home: the default workspace
-- it created, or '' when a workspace or a session already existed.
CREATE TABLE workspace_first_use (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	workspace  TEXT    NOT NULL,
	decided_at INTEGER NOT NULL
) STRICT;
`,
	// 4: sessions.last_prompt_at of docs/harness/areas/session-store.md §6.2,
	// the time of a session's last user/message (Unix nanoseconds, 0 when none),
	// and the index the prompt-order list (store.OrderPrompt, DH-D-VIEW-5) scans:
	// its key is the last prompt, else the creation. Existing rows are filled
	// from their logs.
	`
ALTER TABLE sessions ADD COLUMN last_prompt_at INTEGER NOT NULL DEFAULT 0;
UPDATE sessions SET last_prompt_at = COALESCE((SELECT MAX(e.time) FROM events e
	WHERE e.session = sessions.uid AND e.type = 'user/message' AND e.time > 0), 0) * 1000000;
CREATE INDEX sessions_prompt ON sessions ((CASE WHEN last_prompt_at > 0 THEN last_prompt_at ELSE created_at END) DESC, id);
`,
	// 5: blob_refs (session-store.md §6.2, storage.md §6.2): which stored object
	// or spill file an event cites, as "<kind>:<id>". Rows are written in the
	// append, import or fork transaction of their event and removed with their
	// session; the collector (DH-D-STORAGE-9) keeps whatever a row names.
	// Tool results logged before this layout are backfilled from their payload.
	`
CREATE TABLE blob_refs (
	session INTEGER NOT NULL REFERENCES sessions (uid),
	seq     INTEGER NOT NULL CHECK (seq >= 0),
	ref     TEXT    NOT NULL CHECK (instr(ref, ':') > 1),
	PRIMARY KEY (session, seq, ref)
) STRICT, WITHOUT ROWID;
CREATE INDEX blob_refs_ref ON blob_refs (ref);
INSERT OR IGNORE INTO blob_refs (session, seq, ref)
	SELECT session, seq, 'spill:' || json_extract(data, '$.spill.path') FROM events
	WHERE type = 'tool/result' AND json_valid(data) AND json_extract(data, '$.spill.path') <> '';
`,
	// 6: lineage (storage.md §6.1, DH-D-STORE-2): every ancestor id of a fork,
	// nearest first, written in the fork's create transaction and removed with
	// it. A fork keeps its whole ancestry when an intermediate session is
	// deleted, so it can still read the spill files it inherited. Existing forks
	// are backfilled from the fork_source chain.
	`
CREATE TABLE lineage (
	session  INTEGER NOT NULL REFERENCES sessions (uid),
	depth    INTEGER NOT NULL CHECK (depth >= 1),
	ancestor TEXT    NOT NULL CHECK (ancestor <> ''),
	PRIMARY KEY (session, depth)
) STRICT, WITHOUT ROWID;
WITH RECURSIVE chain (session, depth, ancestor) AS (
	SELECT uid, 1, fork_source FROM sessions WHERE fork_source <> ''
	UNION ALL
	SELECT c.session, c.depth + 1, p.fork_source FROM chain c JOIN sessions p ON p.id = c.ancestor
	WHERE p.fork_source <> '' AND c.depth < 256
)
INSERT OR IGNORE INTO lineage (session, depth, ancestor) SELECT session, depth, ancestor FROM chain;
`,
	// 7: hosts.binary_version (session-store.md §6.2): the build of each live
	// instance, which the derived-row prune (prune.go, DH-T-VIEW-8) compares with
	// its own. Rows of older layouts keep ''. The table is rebuilt rather than
	// altered so the step also applies to a home whose layout number was lowered
	// by hand with the column already present (the upgrade tests' fixtures).
	`
CREATE TABLE hosts_l7 (
	instance       TEXT    PRIMARY KEY,
	pid            INTEGER NOT NULL,
	kind           TEXT    NOT NULL,
	started_at     INTEGER NOT NULL,
	binary_version TEXT    NOT NULL DEFAULT ''
) STRICT;
INSERT INTO hosts_l7 (instance, pid, kind, started_at) SELECT instance, pid, kind, started_at FROM hosts;
DROP TABLE hosts;
ALTER TABLE hosts_l7 RENAME TO hosts;
`,
	// 8: workspace_session_order (C64 workspace.sessions-order): the position a
	// workspace's member sessions are shown in, set by OrderSessions. It goes with
	// the membership row, so a detach or a session delete drops it. Additive: no
	// existing row changes, and a member with no row sorts after the ordered ones
	// by id, as before this layout. IF NOT EXISTS keeps the step idempotent on a
	// home whose layout number was lowered by hand.
	`
CREATE TABLE IF NOT EXISTS workspace_session_order (
	session  INTEGER PRIMARY KEY REFERENCES workspace_sessions (session) ON DELETE CASCADE,
	position INTEGER NOT NULL CHECK (position >= 0)
) STRICT;
`,
	// 9: the transcript projection of ui.transcript (C79, architecture.md §4.6):
	// one row per transcript node of a session, keyed by (session, node key),
	// and per session the seq the fold has reached, the open turn and the
	// signature of the node definitions folded (a change refolds). Both are
	// derived from the log and go with their session on delete. Additive: no
	// existing row changes. IF NOT EXISTS keeps the step idempotent on a home
	// whose layout number was lowered by hand.
	`
CREATE TABLE IF NOT EXISTS transcript_node (
	session  TEXT    NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
	node_key TEXT    NOT NULL CHECK (node_key <> ''),
	kind     TEXT    NOT NULL CHECK (kind <> ''),
	seq      INTEGER NOT NULL CHECK (seq >= 0),
	turn     INTEGER NOT NULL DEFAULT 0,
	last     INTEGER NOT NULL CHECK (last >= seq),
	body     TEXT    NOT NULL,
	PRIMARY KEY (session, node_key)
) STRICT, WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS transcript_node_seq ON transcript_node (session, seq, node_key);
CREATE TABLE IF NOT EXISTS transcript_fold (
	session  TEXT    PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
	next_seq INTEGER NOT NULL CHECK (next_seq >= 0),
	turn     INTEGER NOT NULL DEFAULT 0,
	defs     TEXT    NOT NULL DEFAULT ''
) STRICT, WITHOUT ROWID;
`,
	// 10: the log-only request table (session-store.md §6.2, DH-D-STORE-11):
	// one row per change a non-holder filed, when and by whom, its drafts, its
	// state, the seq it was applied at, why it was refused or expired and when
	// it settled, and the (session, state) index the holder scans. Filing order
	// is the rowid. session is the sessions row's uid, not its id, so a row
	// can never reach a later session created under a deleted one's id; a
	// deletion's finish removes the rows with the events. Layout 1's requests
	// table had none of the settlement columns and no build ever wrote it; it
	// is left as it is rather than altered or dropped. Additive, and IF NOT
	// EXISTS keeps the step idempotent on a home whose layout number was
	// lowered by hand.
	`
CREATE TABLE IF NOT EXISTS log_requests (
	id         TEXT    PRIMARY KEY CHECK (id <> ''),
	session    INTEGER NOT NULL,
	created_at INTEGER NOT NULL DEFAULT 0,
	requester  TEXT    NOT NULL DEFAULT '',
	kind       TEXT    NOT NULL DEFAULT '',
	drafts     TEXT    NOT NULL,
	state      TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'applied', 'refused', 'expired')),
	seq        INTEGER CHECK (seq IS NULL OR seq >= 0),
	error      TEXT    NOT NULL DEFAULT '',
	settled_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX IF NOT EXISTS log_requests_session_state ON log_requests (session, state);
`,
	// 11: full-text search (session-views.md DH-D-VIEW-6, C92): one search_docs
	// row per event with searchable text, keyed by doc_id, holding the text and
	// its case-folded form (literal mode), and the stock FTS5 table event_fts
	// over the text prepared in Go (internal/session/search.Prepare), whose rowid
	// is the doc_id (ranked mode). Both are written in the transaction of their
	// event and removed with their session. Events logged before this layout are
	// indexed in Go in the same upgrade transaction (layoutSteps). Additive, and
	// IF NOT EXISTS keeps the step idempotent on a home whose layout number was
	// lowered by hand.
	`
CREATE TABLE IF NOT EXISTS search_docs (
	doc_id  INTEGER PRIMARY KEY,
	session INTEGER NOT NULL REFERENCES sessions (uid),
	seq     INTEGER NOT NULL CHECK (seq >= 0),
	role    TEXT    NOT NULL,
	text    TEXT    NOT NULL,
	folded  TEXT    NOT NULL,
	UNIQUE (session, seq)
) STRICT;
CREATE VIRTUAL TABLE IF NOT EXISTS event_fts USING fts5 (text_prepared, tokenize = 'unicode61 remove_diacritics 2');
`,
	// 12: the two schedule tables of docs/harness/areas/jobs-schedule-goal-plan.md
	// §6.2 (DH-D-JOBS-4, DH-ADR-JOBS-5), written through internal/delegate/schedule:
	// one row per schedule with its revision and its per-occurrence claim
	// (DH-ADR-JOBS-7), and its bounded delivery history, which goes with it.
	// schedule_rev is the one revision counter of the pair, raised in every
	// write transaction so another process notices a change. Additive: no
	// existing row changes, and IF NOT EXISTS keeps the step idempotent on a
	// home whose layout number was lowered by hand.
	`
CREATE TABLE IF NOT EXISTS schedules (
	id               TEXT    PRIMARY KEY CHECK (id <> ''),
	version          INTEGER NOT NULL CHECK (version >= 1),
	title            TEXT    NOT NULL,
	prompt           TEXT    NOT NULL,
	timing           TEXT    NOT NULL,
	next_at          TEXT,
	status           TEXT    NOT NULL CHECK (status IN ('active', 'paused', 'ended', 'invalid')),
	status_reason    TEXT    NOT NULL DEFAULT '',
	target           TEXT    NOT NULL,
	target_session   TEXT    NOT NULL DEFAULT '',
	pending_session  TEXT    NOT NULL DEFAULT '',
	creator          TEXT    NOT NULL CHECK (creator <> ''),
	author           TEXT    NOT NULL CHECK (author IN ('human', 'model')),
	source           TEXT    NOT NULL DEFAULT 'time',
	expire_after     INTEGER NOT NULL DEFAULT 0 CHECK (expire_after >= 0),
	revision         INTEGER NOT NULL CHECK (revision >= 1),
	created_at       TEXT    NOT NULL,
	updated_at       TEXT    NOT NULL,
	claim_instance   TEXT    NOT NULL DEFAULT '',
	claim_epoch      INTEGER NOT NULL DEFAULT 0 CHECK (claim_epoch >= 0),
	claim_occurrence TEXT    NOT NULL DEFAULT '',
	attempts         INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
	generation       INTEGER NOT NULL DEFAULT 0 CHECK (generation >= 0),
	retry_at         TEXT
) STRICT;
CREATE INDEX IF NOT EXISTS schedules_due ON schedules (status, next_at);
CREATE INDEX IF NOT EXISTS schedules_target ON schedules (target_session);
CREATE INDEX IF NOT EXISTS schedules_creator ON schedules (creator);
CREATE TABLE IF NOT EXISTS schedule_deliveries (
	schedule_id    TEXT    NOT NULL REFERENCES schedules (id) ON DELETE CASCADE,
	occurrence     TEXT    NOT NULL,
	message_id     TEXT    NOT NULL,
	target_session TEXT    NOT NULL DEFAULT '',
	state          TEXT    NOT NULL CHECK (state IN ('enqueued', 'ran', 'discarded', 'skipped', 'failed')),
	turn           INTEGER NOT NULL DEFAULT 0,
	turn_start_seq INTEGER NOT NULL DEFAULT 0,
	cause          TEXT    NOT NULL DEFAULT '',
	waiting        TEXT    NOT NULL DEFAULT '',
	missed         INTEGER NOT NULL DEFAULT 0 CHECK (missed >= 0),
	late_by        INTEGER NOT NULL DEFAULT 0 CHECK (late_by >= 0),
	delivered_at   TEXT    NOT NULL,
	prompt         TEXT    NOT NULL DEFAULT '',
	PRIMARY KEY (schedule_id, occurrence, message_id)
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX IF NOT EXISTS schedule_deliveries_message ON schedule_deliveries (message_id);
CREATE TABLE IF NOT EXISTS schedule_sessions (
	session_id  TEXT NOT NULL PRIMARY KEY CHECK (session_id <> ''),
	schedule_id TEXT NOT NULL,
	created_at  TEXT NOT NULL
) STRICT, WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS schedule_sessions_schedule ON schedule_sessions (schedule_id, created_at);
CREATE TABLE IF NOT EXISTS schedule_rev (
	id       INTEGER PRIMARY KEY CHECK (id = 1),
	revision INTEGER NOT NULL CHECK (revision >= 0)
) STRICT;
`,
}

// layoutSearch is the layout that adds search_docs and event_fts.
const layoutSearch = 11

// layoutBinaryVersion is the first layout whose hosts rows carry
// binary_version.
const layoutBinaryVersion = 7

// LayoutVersion is the layout this build writes: the number of migrations.
var LayoutVersion = len(migrations)
