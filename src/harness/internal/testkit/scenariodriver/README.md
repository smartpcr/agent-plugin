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
| `serve` | `--proc`, `--bin` (default `$DSH_BIN`), `--layer` (repeatable), `--insert llm.testkit-claude-code` or `--insert storage.testkit-upload-hold`, `--replay <n>`, `--route`, `--model`, `--workspace <dir>` (the dsh child's and its sessions' working directory; default the driver's) | nothing; runs in the foreground until dsh exits |
| `pid` | `--proc` | `pid=<dsh pid>` |
| `create` | `--proc`, `--text`, `--image <file>`, `--seed` | `session=`, `finish=`, `reply=` |
| `resume` | `--proc`, `--session`, `--text`, `--image <file>`, `--no-turn` | `session=`, plus `finish=` and `reply=` when a turn runs |
| `begin` | `--proc`, `--session`, `--text` | `session=`, `message=`, `turn-start-seq=` once the turn is recorded |
| `prompt` | `--proc`, `--session` (empty creates a session), `--text`, `--image <file>` (sent inline after the text as one SDK image block, its type sniffed from its bytes; the serve's dsh needs `storage.attachments`, e.g. a `--layer` inserting it) | `session=`, `message=` |
| `close` | `--proc`, `--session` | nothing |
| `kill` | `--proc` | `worker=<pid>` for each delete worker, then `killed=<pid>`, or `killed=none` when no serve is running or its dsh is gone; a worker record is removed only once its process is confirmed gone; a read that the worker's own replacement of the record contends with (a Windows sharing violation) is retried for up to 5 s, and a record that stays unreadable, does not parse or names no pid, or a failed kill, exits 1 and is kept |
| `feedback` | `--session`, `--text` | `outcome=applied` or `outcome=pending`, `request=<id>`, `item=<remark id>`: records remark `--text` on the session through `human.feedback` from this process, without a serve, live when it holds the session and queued for its holder otherwise (DH-E-STORE-1 feedback form) |
| `feedback-log` | `--session` | `records=<n>`, `epoch=<lease epoch>`, `holder_pid=<pid, 0 when none>`, then `feedback=<type> <payload>` per feedback event in log order: reads the log from the home's database and refuses a seq gap or duplicate, so the STORE-1 feedback form reads its log without importing product code |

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
| `images` | `--session` | `image=<absolute blob path>` per stored image a message of the session references (a prompt's image blocks and tool results' image parts), each once |
| `large` | | `session=<id>`; 10,000 events, the first tool result spilled |
| `delete` | `--session` | `deleted=<id>`; refused `session/owned` while a host holds the session |
| `delete-begin` | `--session` | `chunk=1`, `worker=<pid>`, `deleted=<n>`; the worker deletes in chunks of 100, returns after the first committed chunk, and keeps deleting (one chunk every 250 ms, rewriting its progress record, a rename a reader contends with retried for up to 5 s) until it is killed or the deletion finishes; a progress write that still fails ends the worker with that error in `{home}.driver/delete-<session>.log` |
| `requests` | `--proc`, optional `--session` | every model request the proc's route sent, in send order, one compact JSON document a line. For `--insert llm.testkit-claude-code` these are the proxy's records; `--session` keeps those whose `--session-id` the session's log records in an attempt (`client.session_id`), so an attempt the host died during appears only without `--session`. For `--replay` they are the llm.replay bodies `{home}.driver/{proc}.replay/requests/NNN.json`, which `--session` does not filter. Refused `driver/no-capture` when the proc has neither capture. |
| `fs3-edit` | `<file> <log> <stop>` (positional, no `--home`) | nothing; the DH-E-FS-3 editor: every 5 ms until `<stop>` exists it reads `<file>`, writes it to a temporary file beside it and renames that over it, logging each landed save as `<start> <end> <sha256 of what it read>` (RFC 3339, UTC). A rename refused for contention (Windows: the file held open) is not logged and is tried again at the next save, for up to 5 s of consecutive refusals; any other rename failure exits 1. The committed `tools/harness-gate/inputs/dsh-fs3-editor` (sh) and `dsh-fs3-editor.cmd` run it; the guarded inputs gate installs the one for its OS in the scenario bin directory (where the build then puts the driver) and resolves `DSH_SCENARIO_FS3_EDITOR='dsh-fs3-editor'` on the scenario PATH |

STORE-6 seeding saves two PNG attachments (`blobs/`) and one spill file
(`spill/`). It appends the matching image-part and spilled tool/result events
through the SQLite writer.

## STORAGE-2 verbs and flags (DH-E-STORAGE-2: `tools/harness-gate/inputs/guarded-dh-s-23.env` on the signed-in claude-code route, the guarded record; `diagnostic-dh-e-storage-2.env` on `--replay`, a diagnostic the guarded gate refuses)

| Verb or flag | Does |
|---|---|
| `serve --insert storage.testkit-upload-hold` | Writes `{home}.driver/{proc}.hold.yml`, inserting `storage.attachments` and the testhook upload hold over `{home}.driver/{proc}.hold/`. Once armed, the hold keeps the next stored image's upload after its object and named link are published and before it returns to be recorded, until the host ends. |
| `upload-begin` (`--proc`, `--session`, `--image` or `--gen-jpeg`, `--text`) | Arms the hold and sends a prompt carrying the image that stays in flight. Prints `session=` and `object=<absolute object path>` once the host holds the published object. Refused `driver/no-hold` without the insert. |
| `maintain` | Runs one pass of the home's collector (`storage/retention`) over the session store and the composer's drafts, the sources `storage.retention` uses, with its clock one hour past the grace period. It takes `gc.lock` as the host's pass does. Prints `collected=<n>`, `advanced=<duration>`. |
| `--gen-jpeg <seed>` (`create`, `resume`, `upload-begin`) | Carries `{home}.driver/jpeg-<seed>.jpg`, written once: a 5472x3648 (20 MP) JPEG whose picture depends on the seed, with an EXIF GPS block. |
| `--sent` (`create`, `resume`) | After the verb, prints `image_seen=true` and `image_sha256=<digest>` for the last image that the model requests the verb caused carried; the stored object's bytes are hashed and must match. Prints `image_seen=false` when none carried one. |
| `--await-serve` (session verbs) | Waits up to 30 s for the serve of `--proc` to write its state file, instead of refusing `driver/no-serve`. |

## HUMAN-2 verbs (DH-E-HUMAN-2, `tools/harness-gate/inputs/guarded-dh-s-21.env`)

| Verb | Flags | Does |
|---|---|---|
| `human2-sdk` | `--home`, `--events`, `--control`, `--workspace`, `--marks`, `--route`, `--model`, `--bin` (default `$DSH_BIN`), `--text` | Writes the empty home's layers (`Human2Layers`, checked against the testhook catalogue by `human2_catalog_test.go`): the user layer inserts `llm.claude-code` with `--model`, `human.secrets`, `tools.testkit-mark` over `--marks` and `tools.testkit-ask` asking before `testkit_mark`; the headless profile layer selects that route and model. Starts `dsh --profile sdk` on the home and creates a session (`Human2Create`: no permission preset, which the SDK carrier does not serve; the policy alone asks) in `--workspace` whose one tool, `testkit_mark`, always asks; its body first appends its call id as one line to `--marks`. Replies follow the turn, not the approval count (`Human2Turns`): turn 1's first approval is answered `allowed-once` once `<control>/allow` exists; turn 2's first gets no reply; any other approval (a second in one turn) is recorded `unexpected` and rejected at once. Once `<control>/stop` exists, turn 2 is cancelled and the session closed. Appends one JSON line per fact to `--events`, each in a single write: `session`, an `asked` per approval (`session`, `call`, `interaction`, `turn`), an `unexpected` per approval outside that plan, and a `decided` per answer it gave |
| `human2-web` | `--page` (the `dsh web` launch link), `--interaction`; the Chromium is `$DSH_BROWSER`'s | Opens the link in headless Chromium (`testkit/browser`). From the page, it posts `interaction.answer` `allowed-once` with the page's form token, asking for JSON in English. Prints `{"status":N,"code":C,"detail":D}`: `code` is the interaction code (`interaction/not-yours`, `/unknown`, `/settled`) only when the status and the Problem's catalogue detail both match that refusal (`ClassifyHuman2Answer`), empty otherwise. Exits 1 unless the status is 2xx |
| `human2-log` | `--home`, `--session` | Prints `{"decisions":[{call,outcome,channel,principal,grant}...],"grantsCreated":[{id,principal,channel}...],"grantsEnded":[{id,principal,reason}...]}`: every `approval/decided`, `grant/created` and `grant/ended` of the session's log in order, each read through its `internal/human/approval` declaration (`grant/ended` names its principal as a string and no channel; `principal` and `grant` omitted when empty). DH-E-HUMAN-1 and DH-E-HUMAN-7 read their grants from it too. Whether a body ran is the `--marks` file's |
| `human2-classify` | `--status`, `--body-file` | Reads one answer of the host to `interaction.answer` (its status and the body in the file) and prints `ClassifyHuman2Answer`'s verdict with the language it reads details in: `{"status":N,"code":C,"detail":D,"lang":"en"}`. Exits 2 with a message on stderr on bad flags or an unreadable file. The DH-E-HUMAN-1/7 grant rig classifies its second submissions through it, so it imports no driver package |

## TOOLS-3 verbs (DH-E-TOOLS-3, `tools/harness-gate/inputs/guarded-dh-s-39.env`)

| Verb | Flags | Does |
|---|---|---|
| `serve --script tools3` | as `serve`; excludes `--replay` | Writes a keyless `llm.replay` script (`tools3Replies`): the shell tool runs the driver's own `tools3-fixture` with `timeoutMs` 5000 (call `t3-deadline`), then `echo next`, "Done."; the same fixture again (call `t3-cancel`), "Done.". Adds the layer `<proc>.tools3.yml`: inserts `terminal.service` and `shellexec.tools-persistent` (pwsh on Windows, bash elsewhere, found on PATH) and merges `sandbox.policy` `defaultMode: danger-full-access` (the persistent shell does not open under the default read-only mode on Windows). Every approval is answered allowed once |
| `tools3-call` | `--proc`, `--mode deadline\|cancel`, `--pids <dir>` | Writes `<home>.driver/<proc>.pids` naming `<dir>`, creates a session and runs one turn: `deadline` waits for the turn; `cancel` cancels the turn 1 s after its first `tool/call`. Prints `session=<id>` and `finish=<reason>`. The fixture records its pid and its child's in `<dir>` |
| `log` | `--proc`, `--session` | Prints every stored event of the session (session/history), one `{"seq","type","time","payload"}` JSON line each |
| `tools3-fixture` | `--pidsfile <file>` (the file naming the pids directory; `--child` internally) | Ignores Interrupt and SIGTERM, starts one child doing the same, records each pid as a file `<dir>/<pid>` holding its start identity, prints `fixture <pid> running`, sleeps 10 minutes |
| `tools3-ps <dir>` | positional | Prints `<pid> <command>` for every recorded fixture whose process still runs with the recorded start identity |
| `tools3-kill <pid>` | positional | Kills the process |
| `serve --script cli3` | as `serve`; excludes `--replay` | The tools3 layer plus inserts of `program.mode` (hosts: the persistent shell), `fs.tools`, `web.service`, `web.fetch.http` and `tool.web` (`<proc>.cli3.yml`). Writes the script `<home>.driver/<proc>.cli3.ps1\|.sh`: `dsh tool call glob` with no match (`--pick /parts/0/text/text`), `web_fetch` of the metadata address (policy-denied), an unknown tool, each followed by `status=<exit>`, then `picked=<text>`. The model's one shell call (`c3-script`) runs that file, then "Done.". Every approval is answered allowed once |
| `cli3-call` | `--proc` | Runs the script turn in a new session; prints `session=`, `shell=c3-script` and the lines of the shell outcome's `output` (refused when the result is not a shell outcome) |
| `cli3-run` | `--home`, `--workspace` | Starts its own `serve --proc c3 --script cli3`, sends `cli3-call`, saves the session's log (as `log` prints it) to `<home>.driver/cli3.<session>.log`, stops the serve and prints the call's lines |
| `cli3-log` | `--home`, `--session` | Prints the log `cli3-run` saved |
| `cli3-person` | `--home` | Runs `dsh tool call s73_person` and `dsh tool list` with no `DSH_TOOL_*` and every proxy variable on a counting loopback listener; on Linux inside `unshare -rn` with lo and a dummy `d0` holding the default routes, after a calibration dial that must move their packet counters. Prints `call=`, `list=` and `connections=` (listener accepts plus lo/d0 packets sent) |
| `serve --script tools2` | as `serve`, plus `--answerer none`; excludes `--replay` | The persistent shell (as tools3) under `sandbox.policy` `defaultMode: workspace-write`, `network: denied`, with `program.mode` (hosts: the shell) and `fs.tools` (`<proc>.tools2.yml`). The model's one shell call per session (`t2-script`) runs `./.t2script.ps1\|.sh` in the session's directory, then "Done.". Without `--answerer none` the serve answers approvals as the current `tools2-call`'s answerer (outer: the shell call only; nested: every call); with it the serve advertises no approval handler |
| `tools2-call` | `--proc` (sent by `tools2-run`) | In `<work>-cwd` (so `<file>` is outside the write roots) writes the script and its params, runs the turn in a new session, prints `session=`, `shell=t2-script` and the script's `read=`, `write=` and `outside=` lines. The script saves `$DSH_TOOL_TOKEN` and `$DSH_TOOL_ENDPOINT` in that directory |
| `tools2-run` | `--home`, `--answerer outer\|none\|nested`, `--work`, `--file`, `--token` | Opens a counting loopback listener as the outside address, sends `tools2-call` to the `t2` serve (none: to its own `serve --proc t2n --answerer none`), saves the log to `<home>.driver/tools2.<session>.log`, moves the token to `--token`, reuses it with `dsh tool call read` and prints `reuse=<exit>` (and `outside=reached` if the listener accepted anything) |
| `tools2-log` | `--home`, `--session` | Prints the log `tools2-run` saved |
| `serve --script tools4` | as `serve`; excludes `--replay` | The tools2 sandbox plus `tools.endpoint` `maxNestedCalls: 50` (`<proc>.tools4.yml`); every approval allowed once. Replies: one shell call (`t4-loop`, `timeoutMs` 20000) running `./.t4loop tools4-loop` in the session's directory, then "Answered." (the second session), then "Done." |
| `tools4-call` | `--proc`, `--pids` | In `<pids>-cwd` puts a copy of the driver (`.t4loop`) and the read target, runs the looping turn in a new session, writes the loop's pid and start identity to `--pids` (on Linux the host pid, found in `/proc` by the loop's cwd while the turn runs, because the sandbox has its own pid namespace) and prints `session=`, `shell=t4-loop` and one `limit` per refused call |
| `tools4-second` | `--proc` | Waits (up to 30 s) until the running loop has recorded its pid, then runs a new session's turn and prints `session=`, `finish=` and `answered` |
| `tools4-loop` | none | The looping script: records its pid under `./.t4pids`, then runs `dsh tool call read` on `./.t4target` forever, appending `limit` to `./.t4limits` on each exit 7 |
| `serve --script ptc3` | as `serve`; excludes `--replay` | The tools3 shell layer plus the workflow components (`<proc>.ptc3.yml`, the engine's `defaultRuntime` 20 s); every approval allowed once. Replies: one `workflow` call (`p3-workflow`) whose script runs `ptc3-script`, then "Done."; each member (child-1, child-2) one long shell sleep |
| `ptc3-run` | `--home`, `--pids`, `--mode cancel\|budget` | Starts its own `serve --script ptc3` (proc `p3`), runs the turn in a new session (cancel: cancels it once the log holds both members' `workflow/member-start`, plus 2 s), saves the log to `<home>.driver/ptc.<session>.log`, stops the serve and prints `session=` and `finish=` |
| `ptc3-script` | `--pidsfile`, `--dsh` | The workflow's script: ignores the polite stop request, records its pid under the directory `--pidsfile` names, starts `tools3-fixture` and two `dsh tool call workflow_agent` members, and waits for them |
| `ptc-log` | `--home`, `--session` | Prints the log `ptc3-run` saved or, when there is none, the session's log read from the home's database (no host needed) |
| `serve --script ptc4` | as `serve`; excludes `--replay` | The `ptc3` layer with `defaultRuntime` 10 min (`<proc>.ptc4.yml`). Replies: one `workflow` call (`p4-workflow`) running `ptc3-script` and each member's long sleep; once `ptc4-call` has returned on this home (`<proc>.ptc4.ran`), only one text reply, for the resume |
| `ptc4-call` | `--proc`, `--pids` | Starts the workflow turn in a new session and returns once both members are in flight (as `ptc3-run`'s cancel), printing `session=` and `workflow=p4-workflow`; the turn goes on until the host is killed |
| `serve --script ptc2` / `ptc2-narrow` | as `serve`; excludes `--replay` | The tools2 policy plus the workflow components. One `workflow` call (`p2-workflow`) whose script starts three `workflow_agent` members, writes `inside.txt` and `{outside}` directly, then asks the write tool for `{outside}`; the answerer rejects only the write tool. `ptc2` members reply with text; `ptc2-narrow` members sleep, and once all three are in flight the driver switches the session to `read-only` through the SDK's `session/resume` permissionMode; its layer also merges `wire.sdk` `permissionPresets: true` and inserts `permission.presets` (the shipped table), without which the carrier refuses every permissionMode `permission/unavailable` |
| `ptc2-run` | `--home`, `--work`, `--outside`, `--pids`, `--mode plain\|policy-change` | Starts its own serve (proc `p2` or `p2n`), runs the turn in a new session, records the run's processes under `--pids` and prints `session=`, `workflow=` and, for policy-change, `narrowed=read-only`; a refused switch prints `error: <code>` |
| `serve --script storage3` | as `serve`; excludes `--replay`; `--route`/`--model` default to `deepseek-official`/`deepseek-chat` | A loopback Anthropic-dialect endpoint behind the release `llm.deepseek` route (its key seeded in the home's file secret store), the spill store and policy, the persistent shell and fs.tools under workspace-write in `<home>.s3work` (Windows: consented with `dsh sandbox prepare --yes`). The endpoint asks the shell to print `s3-lines.txt` (about 5.6 MB); when the result cites a saved file it greps that file for the marker and answers "The marker line is: ..."; otherwise it says the output was not saved |
| `storage3-full` | none | Prints the whole `s3-lines.txt` the shell prints, the test's FULL |
| `storage3-lock` | `--dir`, `--unlock` | Makes the spill directory unwritable (POSIX mode 0500; Windows a deny ACE for the current user on adding files and folders) or, with `--unlock`, restores it; prints `locked=` |
| `serve --script jobs1` | as `serve`; excludes `--replay`; `--route`/`--model` default to `deepseek-official`/`deepseek-chat` | The persistent shell and `tool.jobs` over the same loopback Anthropic-dialect endpoint as `storage3`. The endpoint asks the shell to run `tools3-fixture` with `background: true`; given a job id in the result it calls `job_output`, then `job_kill`; otherwise it says no job was started. It answers the resume's question with text, so a second serve on the home serves the resume |
| `jobs1-call` | `--proc`, `--mode kill\|host-kill`, `--pids` | Records `--pids` for the fixture, creates a session and runs the jobs1 turn: `kill` waits for the turn; `host-kill` returns once the log holds `job/registered`, and refuses `driver/no-job` when the turn ends without one. Prints `session=` (and `job=`) |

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
