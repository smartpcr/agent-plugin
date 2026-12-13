// Package upstreamimport is the deferred, one-way importer of upstream format 4
// sessions (DH-D-STORE-10, DH-ADR-STORE-11, C178). It is outside the store's read
// path (DH-ADR-11): no package of the store imports it, and it reaches the store
// only through the export importer (sqlite.Store.Import), which writes one
// session in one transaction.
//
// # The upstream physical form it reads
//
// A root holds one directory per session (upstream nests them as
// <root>/--<cwd>--/<id>/). A session directory holds one file per format
// generation, session.jsonl[.zstd] for format 0 and session.vN.jsonl[.zstd]
// from 1 up; the highest generation is the session's, as upstream reads it. A
// .zstd file is a concatenation of independent Zstandard frames; a plain file is
// the same lines uncompressed. The first line is the header:
//
//	{"type":"session","version":4,"id":"…","createdAt":"RFC 3339","isSeeded":false,
//	 "delegationDepth":0,"cwd":"…","parentSession":"…","origin":"subagent","agentPreset":"…"}
//
// and each later line is one event:
//
//	{"type":"…","seq":n,"time":ms,"data":{…},"ignorable":true,
//	 "surfaceOp":{"kind":"append"} | {"kind":"replace","start":a,"end":b},
//	 "sourceEventSeqs":[3,[5,9]]}
//
// where a run of three or more consecutive source seqs is the pair [start, end].
// A stored image is a file named by the lower-case hex SHA-256 of its bytes under
// <root>/attachments/.
//
// # What it refuses
//
// A file is translated whole or refused whole, and a refused file writes nothing
// (DH-ADR-STORE-11): a generation other than 4 (upstream/format-unsupported, so
// formats 0..3 are never read), an event type the translation table does not hold
// (also when ignorable) or a field or value it does not map (upstream/unmapped),
// an attachment that is missing or whose bytes do not hash to its name
// (upstream/missing-blob), a line that does not parse, a seq out of order or a
// source seq that is negative or not earlier than its event, checked before a
// range is expanded (upstream/malformed), a log the session core's bracket rules
// refuse (upstream/unbalanced), and a session whose translation passes the
// limit the store's import reads (upstream/too-large).
//
// # How much it holds
//
// One session at a time, and of it the translated records, the seq map and the
// cited seqs, charged as they are read against sqlite.DefaultImportLimit, the
// size the store's import accepts; the export is streamed to the store through
// a pipe, never buffered whole. Scan keeps only each session's summary.
//
// # How it writes
//
// Scan translates every session of a root and returns the plan: the sessions it
// would import and every refusal. A dry run stops there and writes nothing. Run
// then imports each planned session: its attachments first (blob.Store.Put),
// then its events, in one transaction per session; a crash between the two
// leaves only unreferenced objects for the collector, never an event citing a
// missing one (INV-M5-4). The translated session is handed to the store as an
// export file (DH-ADR-PERSISTENCE-12: the export is the target shape of any
// importer), so its records pass the same admission as any import.
//
// A header's parentSession is kept as the creator only when that parent is
// stored from the same root under its id before its child: in the same run
// (Run orders the plan so) or by an earlier import of the root. The store
// checks it, sqlite.ImportOptions.KeepCreator; a parent the home does not hold
// so is listed as the session's unlinked parent and the link is dropped, as
// the export importer drops a creator.
//
// Run can be run again over the same root. A session the home already holds
// under its id with that id as its provenance (imported_from) was stored by an
// earlier import: it is listed as already imported and left as it is, so a
// rerun resumes an import a crash interrupted or adds the sessions the root
// gained since. A session whose id the home holds otherwise (a native session)
// is refused (session/exists) and the import goes on.
//
// The seq map is kept only when the translation changes the number of events: a
// type upstream retired (schedule/change, working-directory/change,
// subagent/model-selection-policy) translates to nothing, and the events after it
// move down.
package upstreamimport
