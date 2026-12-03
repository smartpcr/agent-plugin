# DH-S-28 evidence

Closure status: open

Evidence record of impl.md DH-S-28 for story `harness:DSH-M4`. Implementation-plan Stage 3.6 adds the
remote world over SSH (`internal/world/ssh`, the `ssh-helper` hidden mode, `service:fake-ssh`,
`dsh ssh install` and `dsh ssh receipts`) and the guarded batch 28.3 to `harness-gate guarded`
(`--batch 28.3`). DH-S-28 is **not** `built`:
- the 28.2 providers are built and composed (`fs.ssh` for files; `shellexec.ssh` for the remote sandbox seam, the `shellexec` starter with full-output spill, and terminal backend `ssh.shell`, registered with whichever terminal service is live) and the helper confines a bounded program on its own host, but they are exercised only against `service:fake-ssh`, never a real host;
- `DH-E-SANDBOX-6`, `DH-E-FS-5` (with the `fstest` suite against the real host) and `DH-E-STORAGE-4` are authored but have never run (their killed-write and cut-edit legs are checked only for the cutter's mechanics, not against a host);
- batch 28.3 has not run on the evidence commit.

**Kind.** Build, P1. Entry: impl.md DH-S-28 entry line (DH-S-27 built).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 28.1 | DH-D-SANDBOX-8 `ssh.Connection` (OpenSSH child, yamux), the helper (JSON-RPC, lease, identity), install with receipts | | Stage 3.6; gate tests on `service:fake-ssh` |
| 28.2 | DH-D-SANDBOX-9 remote fs, process, terminal and sandbox providers behind the local seams | | open |
| 28.3 | Guarded batch: `DH-E-SANDBOX-6`, `DH-E-FS-5`, `DH-E-STORAGE-4` on the E3 ssh scratch account | | runner support in Stage 3.6; not run |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-SANDBOX-6 | Linux (WSL) | guarded | required | | | not run (batch 28.3 not run on the evidence commit; authored through host key, helper mismatch and the killed write: a 700,000-byte write (within the 1 MiB tool argument and the 782,336-byte remote write limits), the first ssh child killed after exactly 256 KiB of what dsh sent it (`sandbox6Cutter`: a fifo and `head -c`, so the cut always lands inside the write message), outcome unknown and not retried, the next write answered by a fresh instance, no torn file, and the killed instance (read from its own hello) has a clean `channel-ended` receipt, either reported to a later hello or still on the host; needs `DSH_SCENARIO_SANDBOX6_LAYER`, `_ROUTE` and `_MODEL`) | |
| DH-E-FS-5 | Linux (WSL) | guarded | required | | | not run (batch 28.3 not run on the evidence commit; authored as `TestRemoteFileToolsMatchTheLocalWorld`: the same write, line-range read, edit, multi-file patch, glob and grep calls in a local-tools host and an `fs.ssh` host; the six tool schemas of the first model request equal, results alike in error and shape, both workspaces end byte-equal; a remote edit of a 580,000-byte file cut by `sandbox6Cutter` is outcome unknown, run once, and the next read shows the host's whole file; then the `fstest` suite (DH-T-FS-8) runs on the real host, one `remotefs` connection per case under `<workspace>/fstest/NNN`; needs `DSH_SCENARIO_FS5_LOCAL_LAYER`, `_REMOTE_LAYER`, `_ROUTE` and `_MODEL`) | |
| DH-E-STORAGE-4 | Linux (WSL) | guarded | required | | | not run (batch 28.3 not run on the evidence commit; authored as `TestRemoteSpillIsReadThroughTheTool`: a remote command prints 160,000 lines (about 2 MB), the shell result's notice cites a spill id (not a local path) and `spill_read`, the id the model read line 10,000 from (taken from that `spill_read` call's arguments) must be one a shell result of the session cites, and a second session's `spill_read` with that same id (checked from its arguments) is `spill/not-owner`; needs `DSH_SCENARIO_STORAGE4_LAYER`) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| `github.com/hashicorp/yamux` (MPL-2.0) multiplexes the ssh child's pipes | RM-10 | as in impl.md sec. 9.1 | pending | | |

## Evidence record (impl.md sec. 7.3)

### Environment and fixture
- Batch 28.3 runs on the WSL lane against the E3 ssh scratch account. The operator provides the account
  and supplies its alias in `DSH_SSH_HOST_ALIAS`, never as a hostname (operator answer `ssh-scratch-host`).
  Before any scenario starts, the preflight checks the alias and runs
  `ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -- <alias> true`.
  A missing or unreachable account records `fail (preflight: ssh-scratch-account)`. It is never skipped.
- Bootstrap: `dsh ssh install --path <remote path> <alias>` on a clean scratch account. It records an
  install receipt in the home (`dsh ssh receipts`).

### Exact tests and commands
- `harness-gate guarded --lane wsl --batch 28.3 --evidence <run record>`.
- Run records: `docs/stories/harness-DSH-M4/evidence/runs/DH-S-28-guarded-28.3-wsl-<sha7>-<stamp>.txt`.

### Run identifiers
None yet. Credential kind: `claude-session`.

### Results
None yet. Every row above is `not run`.

### Cleanup evidence
How the comparison is made. No batch has run yet, so this section has no results. The runner lists the
scratch account's home (`cd && find . -mindepth 1 -maxdepth 3 | LC_ALL=C sort`) before and after the
scenarios. A difference fails the batch: `the scratch account's home after the run differs from before`.
Each scenario installs into its own `mktemp -d "$HOME/.dsh-scenario-<label>.XXXXXXXX"` directory. Its
helper files cleanup receipts inside that directory. The scenario logs the directory's contents and
removes only that directory, so nothing it made remains in the listing.

### Open items
- 28.2: the remote filesystem provider (`world/ssh/remotefs`) serves `Stat`, `Open` and `ReadDir`
  from the helper (`fs.stat`, `fs.list`, `fs.read`), keyed `ssh://<host>/<path>`. Its mutations
  (`fs.write`, `fs.delete`, `fs.move`) are confined twice: the host fences the resolved remote path
  with the call's policy, write roots resolved on the host (`fs.FenceCanon`), and the helper makes
  the change through the local filesystem provider (`world/fs/local`) under a policy it issues itself
  (`world/sandbox/remote`): workspace-write on the call's own write roots, as the host resolved them
  (`WriteParams.Roots`; a root that does not exist yet is sent as the canonical path it would have),
  narrowed to its workspace. Only an unbounded (danger-full-access) call (`Unbounded`) gets the whole
  workspace; empty roots otherwise are `fs/sandbox-denied`. So a call granted `ws/allowed` never writes
  `ws/private`, even when `allowed` is swapped for a link to it after the host's check, or created
  as one when it was missing. The helper pins that
  root once, at start, canonical and with `local.Options.FixedRoots`, so swapping the workspace or an
  ancestor for a link afterwards moves nothing: every path is walked from the pinned root without
  following links, and a target reached through the swapped link is `fs/sandbox-denied`. Hello
  carries the first helper's pin (`HelloParams.Workspace`), and a helper started by a reconnect whose
  workspace now resolves elsewhere refuses every change. Guards hold across helpers: `fs/local`'s
  per-target kernel locks live in the account's per-user default (`local.DefaultLockDir`),
  shared by every helper of every install and by a dsh running on that account; a layer may name
  another (`fs.ssh` `config.locks`, `ssh.Config.Locks`, passed as `--locks`), as a guarded run
  names one under its scratch directory so it leaves nothing outside it; create is no-replace, and the
  version is re-checked under the lock before the change is published. A link lost mid-change is
  `ssh/outcome-unknown`. The provider passes the `fstest` conformance suite (DH-T-FS-8) over the
  fake ssh on Windows and Linux (`TestRemotePassesConformance`): a relative path needs an absolute
  directory and a call whose context already ended is `fs/aborted` or `fs/timeout`, as locally.
  Remote programs never run wider than the call: an unbounded call (`RunParams.Unbounded`,
  danger-full-access) runs under the `sandbox.Helper` plan, reported unconfined; any other carries
  `Bounds` (mode, write roots, network) and the helper confines it with its own `sandbox/local` seam
  (bubblewrap, then Landlock, probed on the remote host, dsh itself as the launch stage), its roots
  narrowed to the workspace, or refuses it (`sandbox/unavailable` off Linux or with no passing
  backend; `fs/sandbox-denied` with no root inside the workspace). On Linux (WSL) a bounded run
  reports `partial`/`bwrap` and its write outside the root fails
  (`TestABoundedProgramStartIsConfinedOrRefused`). `world/ssh/remoteexec` forwards the process seams to
  the helper: `Sandbox` is the remote `sandbox.Service` (no backend of its own; `Prepare`
  gives danger-full-access the `sandbox.Helper` plan and any other policy a staged plan whose
  stage refuses to run on the host, so only the helper confines it); `Start` is a `shellexec.Starter` running the argv through
  `Connection.Run` (stdout and stderr merged). A cancelled `Run` sends `proc.stop` and waits up to
  15s for its answer, which the helper gives only after the tree stopped; a stop the helper could
  not complete, a lost link or no answer in time is `ssh/outcome-unknown`, and
  `StopTree` returns that error instead of success (`TestAFailedRemoteStopIsOutcomeUnknown` and
  `TestStopTreeOfAFailedRemoteStopIsNotSuccess` force the helper-side failure;
  `TestAnUnconfirmedStopIsOutcomeUnknown`, `TestStopTreeAcrossATransportLossIsNotSuccess`; the
  output error the copy goroutine records is guarded, `TestCancelledRunWithAFailingDestination` under `-race`);
  `Backend` is a `terminal.Backend` over `OpenTerminal` with `Signal` (new wire method
  `term.signal`) and `Exited`. Tests: `TestARemoteTerminalIsSignalledThroughTheSeam`,
  `TestTheStarterRunsAndStopsARemoteCommand`. A run's reply means its whole tree is gone: the
  helper stops the tree after the direct child exits too (a descendant holding redirected stdio is
  killed), and a tree it could not stop is `ssh/outcome-unknown` with a stream reset
  (`TestARunIsReportedOnlyOnceItsWholeTreeIsGone`). The call's enforcement requirement travels
  in `Bounds.Require` for commands and terminals; a `full` requirement met only partially, or by
  an unbounded start, is `sandbox/enforcement-insufficient`
  (`TestABoundedStartKeepsItsEnforcementRequirement`). Bounded roots are pinned
  (`helper/pin.go`): each component from `/` down to a root (a root equal to the workspace too)
  must be a real directory and the workspace the very directory the helper pinned when it started
  (same identity), so a root, the workspace or a directory above it replaced by a link, or the
  workspace by another directory, is `fs/sandbox-denied` (`TestABoundedStartRefusesALinkedRoot`,
  `TestABoundedStartRefusesASwappedWorkspace`). The check holds until the backend binds: through
  kernel locks in the account's lock directory, a live confined program holds its roots shared
  for its life and a start holds every directory above its roots, up to `/`, shared until it
  has launched, so helpers serving nested workspaces see each other; a start whose root another
  confined program could rename (below a live root, or above a starting one) is refused
  (`TestABoundedStartRefusesARootALiveProgramCanMove`, `TestABoundedStartSeesAnotherHelpersLiveRoot`;
  equal roots coexist). A start's own nested roots (the workspace and a directory in it) are granted,
  checked and locked as the outer one only: it never conflicts with itself (`TestABoundedStartMayNameNestedRoots`),
  and its backend never binds the inner one on its own, which a program sharing the outer root could
  swap for a link (`TestANestedRootIsBoundOnlyThroughItsOuterRoot`). Residual: programs started danger-full-access and the account's own user are not
  confined and are outside this guarantee. The component `shellexec.ssh` (catalogue, optional
  list) composes them: it takes the connection `fs.ssh` provides (`world.ssh.connection`),
  provides `sandbox.ServiceKey` in place of `sandbox.local` and `shellexec.Key` (bash at
  `/bin/bash` by default, paths checked by the remote OS's rules through `shellexec.Options.Host`),
  and registers terminal backend `ssh.shell` with each terminal service that becomes live, a later
  or replacing one included, its policy from the sandbox resolver (no resolver: refused)
  (`TestTheComponentComposesTheRemoteWorld`, `TestTheRemoteTerminalFollowsTheTerminalService`).
  A remote command's whole stdout and stderr are saved in the session's spill store
  (`storage.spill`) as they stream, beyond the 64,000-byte tail the result keeps; with no store
  mounted the result says so (`TestACutRemoteStreamIsSavedWhole`). `Open` returns the SHA-256 of the bytes it yielded
  (`Info.Version.HasDigest`). The component `fs.ssh` (catalogue, optional list) provides it under
  `fs.Key` in place of `fs.local` for a layer naming an installed host and remote workspace: it
  connects pinned to the install receipt and logs lost instances on the component's logger
  (`OnLost`) before they are acknowledged.
- Lost-instance cleanup receipts (DH-ADR-SANDBOX-10) are built: each helper instance writes
  `<owner>~<instance>.json` to the `receipts` directory beside the installed helper
  (`<helper dir>/receipts`, passed as `--receipts`) when its cleanup ends. Writers take the
  directory's `.lock` through the kernel file lock (`util/fsx`; released when the holder dies, never broken by age) around eviction and publication, so the
  directory keeps at most 128 receipts across concurrent helpers; evictions are counted in the new
  receipt; staging files are written only under the lock, so one left by a dead writer is removed by the next. The owner is
  the alias plus the home ID (operator answer `ssh-receipt-owner`): `install.Owner(alias, id)`,
  where the ID is made once per home and kept in the kv namespace `ssh.home`. Two homes using one
  alias, or one home using two aliases, never see each other's receipts. The alias part is the
  alias made file-safe and cut to 28 characters plus the first 16 hex digits of its SHA-256, so
  aliases that read alike (`u@h` and `u-h`) stay apart. An owner the receipt held before is kept in
  `Former` (at most 4); every hello sends them and the helper re-files their pending receipts under
  the current owner, so a change of owner never strands a receipt. The next hello of the same owner reports at most 32 (`HelloResult.Lost`,
  `Config.OnLost`), and they are removed only when the host acknowledges them (`receipts.ack`);
  corrupt receipts are kept as `.corrupt` and reported. `dsh ssh check` connects pinned to the
  install receipt (`install.Receipts.Open`) and reports them.
- `DH-E-STORAGE-4` is authored (`ssh_storage4_scenario_test.go`: a remote command prints about 2 MB, the notice cites a spill id and `spill_read`, `spill_read` of the saved stdout returns line 10,000, another session gets `spill/not-owner`); it runs in batch 28.3. Its layer (`DSH_SCENARIO_STORAGE4_LAYER`) mounts `fs.ssh`, `shellexec.ssh` and a session working directory at the remote workspace.
- Run batch 28.3 on the evidence commit. The operator provides the alias and triggers the run.
- Owner confirmation of the yamux default above.
- DH-S-28 stays `pending` in [enabling-table.md](enabling-table.md) until these are closed.
