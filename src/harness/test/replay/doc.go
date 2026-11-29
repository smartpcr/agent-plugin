//go:build replay

// Package replay is the keyless replay runner (DH-D-UTIL-7, C54): each
// directory under testdata is a committed recording, replayed by the built dsh
// into a scratch home with no key, and its persisted log (read back from the
// run's SQLite store), its workspace tree and its model requests compared, after
// the fixed typed-token normalisation of testkit/fixture, with the committed
// expected files.
//
// A scenario directory holds:
//
//	scenario.json        the manifest (replay.Scenario; fixture.Manifest is its alias)
//	session.jsonl        the recording: the normalised export the replay plays
//	workspace/           the workspace the run starts in
//	workspace.expected/  the workspace the run must leave
//	log.expected.jsonl   the normalised export the run must persist
//	requests.expected/   the normalised model requests, NNN.json in attempt order
//
// DSH_REPLAY_REFRESH=1 replays without the request check and rewrites
// session.jsonl, log.expected.jsonl and requests.expected from the run, for an
// authored script's first run or a reviewed prompt change; it never rewrites
// workspace.expected, which is the human-reviewed half of the oracle.
//
// A seed directory (testdata/toolchain-1) holds only scenario.json and
// workspace/: it has nothing to replay until `dsh-replay record` (cmd/dsh-replay,
// the front of the record, replay and refresh modes) writes its first
// session.jsonl and oracles into a copy. The suite skips a seed; the committed
// rehearsal scenario (internal/testkit/scenarios/testdata/rehearsal-replay,
// which `dsh headless --replay` runs in the release rehearsal) is replayed here
// too.
//
// H-10 (sessions with children) is recorded open: no scenario here spawns a
// child session, and the runner exports the one root session.
package replay
