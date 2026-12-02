# scenariodriver

`dsh-scenario-driver` lets the guarded STORE scenarios (DH-E-STORE-1, STORE-2,
STORE-6) run as shell command templates. It is test-only: every file carries
`//go:build testhook && e2e`, and a release `cmd/dsh` does not link it (INV-G3).

Build it with:

```
go build -tags testhook,e2e -o <dir>/dsh-scenario-driver ./internal/testkit/scenariodriver/cmd/dsh-scenario-driver
```

## Usage

```
dsh-scenario-driver <verb> --home <home> [flags]
```

| Exit code | Meaning |
|---|---|
| 0 | Done. The result lines are on stdout. |
| 1 | The product refused. Stdout ends with `error: <code>: <message>`, for example `error: session/owned: ...`. |
| 2 | Usage error (unknown verb, missing or bad flag). The message goes to stderr. |

## Session verbs (through a running `serve`)

| Verb | Flags | Prints |
|---|---|---|
| `serve` | `--proc`, `--bin` (default `$DSH_BIN`), `--layer` (repeatable), `--insert llm.testkit-claude-code`, `--replay <n>`, `--route`, `--model`, `--workspace <dir>` (the dsh child's and its sessions' working directory; default the driver's) | nothing; runs in the foreground until dsh exits |
| `pid` | `--proc` | `pid=<dsh pid>` |
| `create` | `--proc`, `--text`, `--seed` | `session=`, `finish=`, `reply=` |
| `resume` | `--proc`, `--session`, `--text`, `--no-turn` | `session=`, plus `finish=` and `reply=` when a turn runs |
| `begin` | `--proc`, `--session`, `--text` | `session=`, `message=`, `turn-start-seq=` once the turn is recorded |
| `prompt` | `--proc`, `--session` (empty creates a session), `--text` | `session=`, `message=` |
| `close` | `--proc`, `--session` | nothing |
| `kill` | `--proc` | `worker=<pid>` for each delete worker, then `killed=<pid>`, or `killed=none` when no serve is running or its dsh is gone; a worker record is removed only once its process is confirmed gone; a read that the worker's own replacement of the record contends with (a Windows sharing violation) is retried for up to 5 s, and a record that stays unreadable, does not parse or names no pid, or a failed kill, exits 1 and is kept |

`serve` starts `<bin> --home <home> [--layer L]... --profile sdk` as its child
over stdio (`src/sdk/sdk`). The other verbs reach it on loopback.

- `--replay <n>` writes a keyless `llm.replay` script of `n` "Done." replies
  and its layer. When `--route` is not given, it also selects that route
  (`drv`/`replay`).
- `--insert llm.testkit-claude-code` writes a layer for the Claude Code route
  item. Its client is the driver itself, acting as a recording proxy: started by
  the route with `SCENARIODRIVER_CLAUDE_PROGRAM` (the `claude` found on PATH,
  a `.cmd` shim included) and `SCENARIODRIVER_CLAUDE_RECORD` in its env, it writes
  each request (argv, stdin, the attempt's `system.txt`/`tools.json`, the
  `--session-id`) to `{home}.driver/{proc}.claude/requests/NNNNNN.json`. Each file
  is written aside and then linked, so it is complete and numbered in send order.
  Then it runs the real `claude` through world/subprocess with the same
  arguments and input. `--version` is forwarded but not recorded. A restarted
  serve appends to the same directory. No committed file names a host path.
- `create --seed` runs the turn, closes the session, then adds the STORE-6
  artefacts (see below).

## Store verbs (directly on `<home>`'s SQLite store)

| Verb | Flags | Prints |
|---|---|---|
| `fork` | `--session` | `fork=<id>`, `session=<id>`; the fork keeps the first image |
| `images` | `--session` | `image=<absolute blob path>` per stored image |
| `large` | | `session=<id>`; 10,000 events, the first tool result spilled |
| `delete` | `--session` | `deleted=<id>`; refused `session/owned` while a host holds the session |
| `delete-begin` | `--session` | `chunk=1`, `worker=<pid>`, `deleted=<n>`; the worker deletes in chunks of 100, returns after the first committed chunk, and keeps deleting (one chunk every 250 ms, rewriting its progress record, a rename a reader contends with retried for up to 5 s) until it is killed or the deletion finishes; a progress write that still fails ends the worker with that error in `{home}.driver/delete-<session>.log` |
| `requests` | `--proc`, optional `--session` | every model request the proc's route sent, in send order, one compact JSON document a line. For `--insert llm.testkit-claude-code` these are the proxy's records; `--session` keeps those whose `--session-id` the session's log records in an attempt (`client.session_id`), so an attempt the host died during appears only without `--session`. For `--replay` they are the llm.replay bodies `{home}.driver/{proc}.replay/requests/NNN.json`, which `--session` does not filter. Refused `driver/no-capture` when the proc has neither capture. |
| `fs3-edit` | `<file> <log> <stop>` (positional, no `--home`) | nothing; the DH-E-FS-3 editor: every 5 ms until `<stop>` exists it reads `<file>`, writes it to a temporary file beside it and renames that over it, logging each landed save as `<start> <end> <sha256 of what it read>` (RFC 3339, UTC). A rename refused for contention (Windows: the file held open) is not logged and is tried again at the next save, for up to 5 s of consecutive refusals; any other rename failure exits 1. The committed `tools/harness-gate/inputs/dsh-fs3-editor` (sh) and `dsh-fs3-editor.cmd` run it; the guarded inputs gate installs the one for its OS in the scenario bin directory (where the build then puts the driver) and resolves `DSH_SCENARIO_FS3_EDITOR='dsh-fs3-editor'` on the scenario PATH |

STORE-6 seeding saves two PNG attachments (`blobs/`) and one spill file
(`spill/`). It appends the matching image-part and spilled tool/result events
through the SQLite writer.

## HUMAN-2 verbs (DH-E-HUMAN-2, `tools/harness-gate/inputs/guarded-dh-s-21.env`)

| Verb | Flags | Does |
|---|---|---|
| `human2-sdk` | `--home`, `--events`, `--control`, `--workspace`, `--marks`, `--route`, `--model`, `--bin` (default `$DSH_BIN`), `--text` | Writes the empty home's layers (`Human2Layers`, checked against the testhook catalogue by `human2_catalog_test.go`): the user layer inserts `llm.claude-code` with `--model`, `human.secrets`, `tools.testkit-mark` over `--marks` and `tools.testkit-ask` asking before `testkit_mark`; the headless profile layer selects that route and model. Starts `dsh --profile sdk` on the home and creates a session (`Human2Create`: no permission preset, which the SDK carrier does not serve; the policy alone asks) in `--workspace` whose one tool, `testkit_mark`, always asks; its body first appends its call id as one line to `--marks`. Replies follow the turn, not the approval count (`Human2Turns`): turn 1's first approval is answered `allowed-once` once `<control>/allow` exists; turn 2's first gets no reply; any other approval (a second in one turn) is recorded `unexpected` and rejected at once. Once `<control>/stop` exists, turn 2 is cancelled and the session closed. Appends one JSON line per fact to `--events`, each in a single write: `session`, an `asked` per approval (`session`, `call`, `interaction`, `turn`), an `unexpected` per approval outside that plan, and a `decided` per answer it gave |
| `human2-web` | `--page` (the `dsh web` launch link), `--interaction`; the Chromium is `$DSH_BROWSER`'s | Opens the link in headless Chromium (`testkit/browser`). From the page, it posts `interaction.answer` `allowed-once` with the page's form token, asking for JSON in English. Prints `{"status":N,"code":C,"detail":D}`: `code` is the interaction code (`interaction/not-yours`, `/unknown`, `/settled`) only when the status and the Problem's catalogue detail both match that refusal (`ClassifyHuman2Answer`), empty otherwise. Exits 1 unless the status is 2xx |
| `human2-log` | `--home`, `--session` | Prints `{"decisions":[{call,outcome,channel,principal,grant}...],"grantsCreated":[{id,principal,channel}...],"grantsEnded":[{id,principal,reason}...]}`: every `approval/decided`, `grant/created` and `grant/ended` of the session's log in order, each read through its `internal/human/approval` declaration (`grant/ended` names its principal as a string and no channel; `principal` and `grant` omitted when empty). DH-E-HUMAN-1 and DH-E-HUMAN-7 read their grants from it too. Whether a body ran is the `--marks` file's |
| `human2-classify` | `--status`, `--body-file` | Reads one answer of the host to `interaction.answer` (its status and the body in the file) and prints `ClassifyHuman2Answer`'s verdict with the language it reads details in: `{"status":N,"code":C,"detail":D,"lang":"en"}`. Exits 2 with a message on stderr on bad flags or an unreadable file. The DH-E-HUMAN-1/7 grant rig classifies its second submissions through it, so it imports no driver package |

## State files

Everything the driver keeps sits beside the home, never inside it, in
`<home>.driver/`:

- `<proc>.json`: one serve's state: `proc`, `driverPid`, `dshPid`, `addr`
  (`127.0.0.1:<port>`), `token`, `home`, `startedAt`. Every loopback call must
  carry the token in `X-Dsh-Driver-Token`; a call without it gets 403. The file
  is removed when the serve ends.
- `<proc>.replay/`, `<proc>.claude.yml`: the layers `serve` writes; `<proc>.claude/requests/`: the proxy's records.
- `delete-<session>.json` and `.log`: the progress file and log of a
  `delete-begin` worker. `kill` removes them.

## Inputs file grammar

The guarded run reads its templates from `tools/harness-gate/inputs/*.env`,
decoded by `tools/harness-gate/inputs` (and by `lanes/inputs.ps1` on Windows):

- Each line is `NAME='VALUE'`. `NAME` starts with `DSH_SCENARIO_`. The value is
  the exact bytes between the single quotes.
- Blank lines and lines starting with `#` are skipped. Lines may end in LF or
  CRLF.
- These are refused as `inputs: <file>:<line>: <reason>`: `export`, spaces
  around `=`, unquoted or double-quoted values, text after the closing quote,
  duplicate names, and any model-key name.
- Placeholders such as `{home}`, `{proc}` and `{session}` are expanded by the
  scenario before the line runs through the gate host's shell.
