# harness:DSH-M5 e2e suites

The Gherkin e2e suites of milestone M5 (architecture.md C239, implementation-plan Stage 1.2). Files here
carry `//go:build e2e` and are in package `e2e`: no gate runs them (the gate's test runs pass `-tags=`),
but the vet gate compiles and analyzes them with the `e2e` tag, so a file that does not build fails the
gate. Run them by hand with

```
go -C src/harness test -tags e2e ./test/e2e/harness-DSH-M5/
```

- `steps_test.go` holds the shared step definitions: `TestMain` (through `dshbin.Main`, so `dshbin.Path`
  builds each tag set of `dsh` once per test binary), and `m5World` (`newM5World(t)`) with one temp home
  (`launcher.SharedHome`), the `dsh` binary (`dshbin.Path`) and a launched program (`launcher.Shared.Spawn`,
  an exit wait and a kill). The home the steps prepare is the program's `DSH_HOME` and the home later steps
  inspect (`w.home()`); `TestM5WorldLaunchesOnThePreparedHome` proves the launched `dsh` reads it. A suite
  registers them with `m5SharedSteps(sc, w)`: `a temporary dsh home`, `the dsh home has the user layer:`
  (a doc string), `the dsh binary is built`, `the dsh binary is built with tags "<tags>"`, `dsh is started
  with "<args>"`, `dsh exits with code <n>` and `dsh is killed`.
- `m5_entry_and_gate_scaffolding_main_catalogue_and_persisted_notes_repair.feature` and its `_test.go`
  (Stage 1.4) check PR #680's head, its final evidence commit and the committed lane records under
  `docs/stories/harness-DSH-M1/evidence/runs/` in temporary `git worktree`s. Steps print each command
  they run. A missing service (`gh`, the WSL distribution) fails with `fail (preflight: <service>)`. A
  command that may outlast the suite's deadline (the `--through staticcheck` gate run and the gate
  module's two Windows test runs) runs live when the deadline allows, else replays the sha256-sealed
  record of a live run of that exact command on that exact commit in `testdata/m5cn/`. A run with
  `M5CN_RECORD=1` and `-timeout 140m` writes those records; the scenario's trace says which it used.
  Each scenario passes only when its trace names every feature step in order, each `-> done.`.
- `m5_entry_and_gate_scaffolding_m5_architecture_rules_and_default_off_composition.feature` (Stage 1.3,
  C242 rules) runs on four step files:
  - `_test.go`: rules 4 and 7, the composed-profile goldens and the default build's `go list -deps`.
  - `_surface_test.go`: the `tools/harness-gate/surface` reader, through a probe that exists only as a
    `go build -overlay` file in that module, rules 5, 6, 9 and 10, and the built `archcheck` on its
    committed `testdata/`. It also mirrors the modules gate's `archRulesStep` for all five
    `archtest.BuildTags`: `go list`, the reader, `TestRouteSurface` and `archcheck`. The merged routes
    and access table it checks come from `archcheck` itself: a second build adds an overlay-only file
    to its package that prints the surface `readSurface` returns. That pass takes about 7 minutes, so
    give the suite `-timeout 60m`.
  - `_live_test.go`: `bootLive` of `internal/testkit/archcheck`, reimplemented on the suite's process
    with the probe and `host.archcheck.fixture`, under short temporary directories that it restores.
  - `_lanes_test.go`: the lane records added by the stage's squash commit. It fetches the PR head
    (`refs/pull/<n>/head`) when the clone lacks it, and requires the commit there that adds the records
    to add exactly them and their runs' three sealed `lanerun` logs. The logs are named with their
    gate records' stamps, except for the WSL pair that P-55 (2) admits. A Windows exit 1 passes only
    for the one record P-55 (1) admits. The P-54 scenario reads that record's sealed `p54-*` record
    and the plan's recorded answer. It then reads the stage PR's description through
    `gh pr view <n> --json body`, which needs an authenticated `gh`, and checks its
    *Accepted failures (P-54)* block.
  A failure in any of these steps fails its scenario; none of them skips.
- `external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors.feature`
  and its `_test.go` (Stage 5.4, DH-S-52) run each scenario in-process.
  - The account rows run `connect/mcp/oauth` against `testkit/stubmcp`'s `HTTPOAuth` mode and
    `testkit/fakeoauth` on loopback. They use a manual clock and a file secret store under `t.TempDir()`,
    keyed by an in-memory keychain. Their PKCE redirect arrives on a loopback callback listener.
  - The token row adds the server to a real `mcp/fleet` over the account's transport after the revocation
    and after the refused refresh, as `mcp.fleet`'s admission does, and draws the `ui/settings` connection
    cards from each failed entry. It searches those pages and the session log (a slog JSON file) for the
    issued token. The test writes no log line itself: the log holds only the oauth manager's account
    events, since no harness component logs a server's failure to reach it.
  - The skill-set row turns on `connector/skillset` for an `https://` source, which must be refused, and
    for a temp dir archive, which must be checked and loaded.
  - The P-37 row reads the last `P-37` line of `evidence/DH-S-52.md`. It runs `git diff --name-only` from
    that line's reviewed commit to `HEAD` over the P-37 files and needs each of the five items to be
    `pass`. A shallow clone fails with `fail (preflight: full-history checkout)`, and a missing row fails
    the scenario. Go's test cache does not see that file, which lies outside the module, or git's
    output, so run this row with `-count=1`.
  Each scenario passes only when its trace names every feature step in order, each `-> done.`.
- `external_children_client_tools_connectors_and_authored_plugins_claude_code_and_codex_children.feature`
  and its `_test.go` (Stage 5.2, DH-S-50, P-58) run the real subagent manager in-process; every child is a
  real process. The suite builds `service:stub-children` (`internal/testkit/stubchildren`, `-tags e2e`)
  once into a temp dir: one program that plays `claudestandin`, the Codex stand-in or `stubacp` by its
  environment and marks each start's pid. Without a go tool it fails `fail (preflight: go-toolchain)`.
  - The Codex rows check the usage folded into the parent (ledger, token meter and statistics), the
    approval the person denies on the root's channel, and the confinement each `subagent/settled`
    record holds (an unconfined plan, a test sandbox seam's stage confirming `full`, a local child).
    The confinement row also runs the `allevents` golden test with `-count=1` and reads
    `persisted.notes` and `persisted.golden` from the module.
  - The cancel row interrupts a sleeping `claudestandin` and polls (`procwait`) until every marked
    start has exited.
  - The layer row builds dsh with `testhook` (`dshbin`) for the `dsh-sdk` child, boots the user layer
    as boot does, with and without `--safe`, and changes the process's working directory to a temp
    dir for the boot (restored when the scenario ends).
  - The seven `@repo-files` rows (`_repo_test.go`, `_crew_test.go`) read PR 759 with
    `gh pr view 759 --json headRefOid,mergeCommit,body`, git on a full-history checkout (shallow:
    `fail (preflight: full-history checkout)`; the PR head is fetched from `refs/pull/759/head` when
    missing) and the records under `docs/stories/harness-DSH-M1/evidence/runs/` at the PR head. They
    check P-71's commit chain, P-99's `coverage.go` deletion, P-130's `gatetest-` logs, P-134's review
    fixes, P-137 and P-140's lanes end, and two package checks in fresh detached worktrees, each under
    its own `os.MkdirTemp` directory and removed by the test that made it: P-134 (5)'s crew-fix
    packages on the squash commit (`go list`, `go vet`, `go test -json`, rerun and compared with the
    *Crew fixes (P-134 (5))* block and its parts as P-144 (3) reads them: `gh api --paginate` lists
    PR 759's comments, exactly one must begin `Crew fixes index (P-144)`, and each of its
    `Evidence comment <id>: <heading>` lines must name a PR 759 comment beginning with that heading,
    each heading once, the block's parts first and then each output's parts 1 to n in the order the
    block names them; no other comment is read, and a gh failure fails the row;
    `CCC_CREW_FIXES_OUT=<file>` writes this run's blocks for the e2e agent to publish there), and
    P-111's TestFleetBranch run on Rf (started at once) and fleet profiles of B
    and Rf (side by side, after the crew-fix runs end: their TestStdioServerOutlivesStartup gives
    the stub 3 s to answer). The go runs use `GOFLAGS=-trimpath` so the build cache serves the
    per-run worktrees. These package runs start when the test starts, for every row `-run` selects
    (`/Fleet` starts only the fleet runs), beside the git-only rows; the whole file ran in 4 to 6
    minutes, `/Fleet` alone in under 2.
  Each scenario passes only when its trace names every feature step in order, each `-> done.`.
  `testdata/forge-e2e-timing-20261220T1030Z.txt` records Forge's command,
  `go test -count=1 -tags e2e -run '^TestE2E_..._claude_code_and_codex_children$' ./...` from
  `src/harness` (16 cores), with its output, `elapsed: 415 s` and `exit: 0` (this package 196.104s).
- `browser_use_computer_use_and_voice_cdp_browser_provider.feature` and its `_test.go` (Stage 6.2,
  `x.browser.cdp`, C204) start the real Chrome that `browser.Require` finds (`service:chromium`):
  `DSH_BROWSER`, else the installed one; without one they fail. The conformance scenario runs the browser
  conformance suite on `x/browsercdp` and looks at each Chrome it opens: command line, process tree and TCP
  listeners. The other three run the `dsh` built from this checkout (`testkit/dshbin`, `testkit/launcher`)
  with a scripted model: two kill the host process alone and start `dsh` again on the same home, one
  clicks a download. "On Windows" is proved only by a run on Windows; each `evidence:` line names the OS.
  Chrome usually ends with its killed host, whose debugging pipe closes, so "Host kill leaves no Chrome"
  sees the sweep by the profile it removes. "Restart ends a Chrome that outlived its host" proves the
  sweep's kill: before `dsh` starts again it starts a Chrome without a debugging pipe on that profile and
  names it in the owner file, and that Chrome must end by a kill (an exit of its own has code 0). Each
  scenario passes only when its trace names every feature step in order, each `-> done.`.
  `testdata/forge-e2e-timing-20261225T0555Z.txt` records Forge's command,
  `go test -count=1 -tags e2e -run '^TestE2E_..._cdp_browser_provider$' ./...` from `src/harness`
  (16 cores), with its output, `elapsed: 458 s` and `exit: 0` (this package 220.637s);
  `testdata/forge-e2e-timing-20261225T0529Z.txt` is the run before the restart scenario was added.
- `browser_use_computer_use_and_voice_browser_mcp_swap.feature` and its `_test.go` (Stage 6.3,
  `x.browser.mcp`) build `testkit/stubmcp` (`service:stub-mcp`) and run it as the playwright recipe's
  server, one stdio child per session, over the stubmcp fixture site on a loopback listener. They run the
  browser conformance suite on that provider, and check that the guard proxy refuses an origin the
  sharing gate (through `browsermcp.GatePermits`) gives no web-fetch grant before that origin's server
  receives a request. Each scenario passes only when its trace names every feature step in order, each
  `-> done.`.
- `browser_use_computer_use_and_voice_cua_computer_use_adapter.feature` and its `_test.go` (Stage 6.4,
  `x.computer.mcp`, DH-T-XCUA-1 and DH-T-XCUA-2) build `testkit/stubmcp` (`service:stub-mcp`) and run it
  over stdio as the cua-driver recipe's server, the driver entry of a private fleet, under a fixture's
  trusted launch plan. They register the `computermcp` adapter in the real `computer.service` seam and
  then `computermcp.Attach` it, in the order `x.computer.mcp` uses. The model's calls run through the
  real tool pipeline (`session.scope`, `tools/core`) with `computer.tools`, the approval service and its
  session grant table, answered by a scripted person on the `tui` channel. The desktop lease's lock file
  lives under a temporary `XDG_RUNTIME_DIR` (`LOCALAPPDATA` on Windows), so the suite never contends with
  another `dsh` process of the user. The stub's `-computer-omit` flag (added by this stage) drops recipe
  tools or arguments, to check a driver that lacks a capability. Each scenario passes only when its trace
  names every feature step in order, each `-> done.`.
- `later_framework_pieces_and_small_tools_string_replace_editor_recall_mentions_and_quarantine.feature`
  and its `_test.go` (Stage 2.2) run `str_replace_editor` and `history_read` through the real tool
  pipeline (`session.scope`, `tools/core`) on a `t.TempDir()` workspace (`service:tempfs`) and a
  `testkit/temphome` SQLite store with the builtin stored views (`service:sqlite-embedded`). They list
  `@` mentions through the session routes' `completions/mention` over that store's FTS5 index, and
  resolve a deleted image through `attachments/quarantine` from two concurrent readers. Each scenario
  passes only when its trace names every feature step in order, each `-> done.`.
- `later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client.feature` and its
  `_test.go` (Stage 2.4) run `web_search` through `web.vendor.search` against the loopback
  `testkit/vendorsearch` fake, stamping the session log's appends and the fake's requests from one
  sequence. They render a workbook range with `office_render` on `testkit/fakesoffice`, and compare
  `tsgen`'s output for the schema at HEAD with `src/harness/clients/typescript/`. The last two scenarios
  read Stage 2.7, the stage's Lane Proof (P-72): they fetch `origin/main`, PR #714's head and Stage 2.7's
  merged PR head with `git`, and derive its final evidence commit E from the lane records its squash adds.
  They run `GOWORK=off go -C tools/harness-trace test ./...` and the `allevents` package on E in a
  temporary worktree, so give the suite `-timeout 30m`. Then they read the PR's *Stage 2.4 lane proof
  (P-72)* block with `gh pr view` and check the commits after E against P-57 and P-71 (5). Each lane's
  runs of E (a WSL run is its gate and rehearsal records) are judged by P-33 and P-45: an unsealed or
  unpaired run is interrupted, every complete run must name E with a clean tree, and a failed latest run
  stands only when its records meet P-45 (2) (a) to (e). For (d), the PR's *Accepted failures (P-45)*
  block must show each failed test's `-count=3` command passing (`ok`, no FAIL, and three PASS lines
  with `-v`) in a worktree of E on that run's lane host. An earlier failed run is tried under P-33 and
  then under P-45. Those two scenarios carry `@p72-lane-proof`, and the default run excludes them, so they
  cannot fail the package run before Stage 2.7 merges. The suite's trace prints a `Held (P-72)` line
  for them. Run them with `DSH_M5_VSR_LANE_PROOF=1`; until Stage 2.7 merges, they fail at its fetch
  step. Stage 2.4 stays open (P-72) until all six scenarios pass in that run. Each scenario
  passes only when its trace names every feature step in order, each `-> done.`.
- `later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client_lane_proof.feature`
  and its `_test.go` (Stage 2.7, P-72 under P-128 option A) read Stage 2.7's merged PR: they fetch
  `origin/main` and the PR head (`refs/pull/<n>/head`), read the PR description with `gh pr view`, and
  take E from the PR head's passing `gatetest-` log. On E, in a temporary worktree, they run
  `tools/harness-trace` and the Stage 2.4 packages' tests and compare `tsgen`'s output with
  `src/harness/clients/typescript/`. E is checked out at a path fixed by its hash, claimed with an atomic
  `mkdir` (a run that finds it taken uses a fresh directory), so Go's build cache stays warm; the suite then
  fits Go's default 10-minute test timeout. They check the commits after E
  (P-57, P-71 (5), P-128 (1), (A5)), the PR's file list against P-72, attempt 1 on G kept byte for byte
  from `21e6a78b`, the *Lanes end (P-128)* block and the one pointer commit's rows 49.12 to 49.14. Each
  scenario passes only when its trace names every feature step in order, each `-> done.`.
- `external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs_lane_proof.feature`
  and its `_test.go` (Stage 5.11, P-59 read under P-185; steps prefixed `bwj`) read Stage 5.11's merged
  PR: they fetch `origin/main` and the PR head, read the description and its evidence comments with
  `gh` (preflight `gh auth status`, `fail (preflight: gh)`, never skip) and need a full-history clone.
  They check `persisted.notes` at E, run `TestInventory` on E in a temporary worktree, and check M, E,
  S2/S17/S16/S18 ancestry, the passing preview hold H on G2, G2's gates under P-169 (1), (m)'s repair
  and six-test check, the superseded `785902c3` attempt, each lock log's entry and its P-90 (C2) class
  (turn refusal exit 124 or queue busy exit 125, held or undeclared, normal handover or queue fault),
  the P-173 compile session and every launch before it, the PR's paths against P-59, the *Earlier
  records* parts (P-177) and the *Lanes end (P-185)* block, then run the built `lanediag --check`.
  `TestBwjClassifiersRejectWhatTheyMust` runs the (C2) and start-line readers on bad lines offline.
  `testdata/bwj/gate-run.txt` records an uncached gate run, `go test -v -count=1 -tags e2e -run
  '^TestE2E_..._background_workflow_jobs_lane_proof$' ./...` from `src/harness`, with its output,
  elapsed time and exit code.
- `later_framework_pieces_and_small_tools_plugin_fiber_owned_events.feature` and its `_test.go`
  (Stage 2.5, DH-D-EXT-9, C173) run the real `plugin.host` Manager on a cordis root with the real
  `testkit/stubplugin` process (`service:stub-plugin`). A slow-consumer stub is committed twice the
  event queue bound of events: every commit returns while it stalls, and once it reads again it gets one
  `events/gap` naming the skipped range, then the later events in order. A stub that sends a forged
  `owner` with `host/appendRecord` has its record stored in a `testkit/temphome` SQLite store
  (`service:sqlite-embedded`) under its own id. A skill-providing stub run under its own fiber, held up by
  a dependent, loses its skill, its committed-event subscription and its fiber watch as soon as that
  fiber leaves its parent, and no event committed after the stop reaches it. Each scenario passes only
  when its trace names every feature step in order, each `-> done.`. `testdata/pfo/gate-run.txt` records
  an uncached gate run, `go test -v -count=1 -tags e2e -run '^TestE2E_..._plugin_fiber_owned_events$' ./...`
  from `src/harness`, with its output, elapsed time and exit code.
- `later_framework_pieces_and_small_tools_harness_pin_of_the_m5_cordis_release.feature` and its `_test.go`
  (Stage 2.6, DH-S-49) run `modcheck`, `go list -m`, `go build`, `go mod tidy -diff` and `go doc` on this
  checkout, which must hold the stage's squash commit. Then they fetch `origin/main`, its tags and the
  merged PR's head (`refs/pull/<n>/head`), read the PR description and the evidence comments it points to
  with `gh` (signed in), class the PR's first-parent commits by its *Commits* block and check them against
  P-57, P-81 (4), P-88 (1), (3a) and P-107. Scenarios 3 and 4 read the merged history as P-138 reads it:
  squash `e8757d14` from head `34927881`, the review fix `628d632e` admitted, no (c'), and (b')'s Forge
  result read as the *Main repairs (P-88)* block records it (Forge's logs are not read). Scenario 4 checks
  the PR head out in a temporary worktree, runs its `harness-gate lanediag --check`, and checks Windows
  attempt 1's committed files and record facts against P-138 (1). Give the suite `-timeout 30m` (a cold
  `go build ./...`). Each scenario passes only when its trace names every feature step in order, each
  `-> done.`.
- `senders_uploads_importer_and_updater_session_log_contribution_to_the_vendor.feature` and its `_test.go`
  (Stage 3.3, `session.logupload`) mount the real component on a cordis root over a `testkit/temphome`
  SQLite store (`service:sqlite-embedded`), a sharing gate whose session-log-contribution kind names the
  fake vendor, and the transport's contribution registry. They run real deepseek-official turns over
  egress to `testkit/vendorlog` on the loopback (`service:loopback-http`): a 5 MiB event elided between
  two small ones, a 400 that opens the breaker (checked again in the reopened store), and a `secret/*`
  exclusion. Each scenario passes only when its trace names every feature step in order, each `-> done.`.
- `external_children_client_tools_connectors_and_authored_plugins_model_authored_plugin_attach_and_creator_preset.feature`
  and its `_test.go` (Stage 5.6; P-25, P-29, P-30) build `testkit/stubplugin` into a temp dir.
  - The attach rows run `plugin_manager attach` in-process. A creator-preset session and a standard
    session run on `plugin.host` over the composed config service (counted for edits). An owner allows
    once, or a headless approval service has no owner. The profile is checked against
    `testdata/mapc/attach-profile.golden`.
  - The first-install row runs the real `dsh plugin inspect` and `dsh plugin add` on a temp home, then
    reads the writable layer and composes it.
  - The attach-off row boots the web profile in-process with the stub installed and a `testkit/answerer`
    owner. It merges `modelAuthored: off` into the writable layer.
  - The resume row runs two real `dsh --profile sdk` hosts (`testkit/dshbin` + `testkit/launcher`) on one
    home, with a scripted loopback provider.
  - The creator row composes `creator.yml` against `internal/boot/builtin/testdata/creator.golden`.
  Each scenario passes only when its trace names every feature step in order, each `-> done.`, and every
  cleanup it registered (process trees, hosts, temp dirs) passes. The entrypoint's first subtest,
  `cleanup_failures_fail_the_scenario`, checks that a failing cleanup fails its scenario.
- `senders_uploads_importer_and_updater_operator_test_gate_commit_on_main.feature` (Stage 3.12) runs on
  two step files. `_test.go` fetches `origin/main` and the stage PR's head (`refs/pull/<n>/head`, found by
  branch with `gh pr list`). Its go commands run in this checkout when its `src` and `tools` equal that
  head, else in a temporary `git worktree` of it. It holds the diff, package-test, staticcheck and
  loader-race rows. `_lane_test.go` reads the browser-lane run of the proof commit with `gh api`:
  attempts, jobs and each job's `lane.json` artifact. It applies P-62 (A2) to every commit after the proof
  commit, P-76 to a third attempt that failed, and P-75 to the `lint:ignore` commits. It also compares
  `lanediag.go`'s declarations commit by commit for P-62 (B4), (B6) and P-77 (1). P-80 adds four rules.
  For PR #746, Forge's four review fixes get the case `review fix (P-80)`. The browser lane is proved
  again by a re-proof commit R on the e2e branch, checked against that branch's `HEAD` alone. A Windows
  `TestBudgetStoreAppend` p95 failure passes only on a `-count=3` rerun in a fresh worktree of `3c1706b6`.
  A loader round that fails only with `readFile`'s missing-file line gets one more round of twelve.
  A failed go command's error names its `--- FAIL`, `FAIL <package>`, `panic:` and build-error lines, and
  only the lines failed tests logged, before its tail; `_report_test.go` pins that report and its bounds.
  The suite needs an
  authenticated `gh`, a full-history clone, and cgo (`gcc`) for the `-race` loader build. Run it with
  `-count=1 -timeout 60m`. Each scenario passes only when its trace names every feature step in order,
  each `-> done.`.
- `senders_uploads_importer_and_updater_dispatch_only_test_signing_workflow_on_main.feature` and its
  `_test.go` (Stage 3.10; P-39, P-61, P-139, P-148) read git and `gh` only (`service:repo-files`): no
  lab, no build and no go command. Setup checks that `git` and `gh` are on `PATH` and that
  `gh auth status` passes, unshallows a shallow clone (`git fetch --unshallow origin`), and fetches
  `origin/main`. It finds the stage PR by branch with `gh pr list --state all` (PR #760 when written)
  and fetches its head H (`refs/pull/<n>/head`), which must equal the PR's `headRefOid`. The PR
  description is read as P-87 (3) reads it: the body from `gh pr view`, each `Evidence comment <id>:`
  line replaced by that comment, read with `gh api` and checked to belong to the PR. The five scenarios:
  - the workflow on H is dispatch-only (`workflow_dispatch` with the `testsign`/`updater2-windows`
    choice), `contents: read`, and holds no `secrets.` and no `environment:`;
  - its diff from Stage 3.6's `a66f5f94` is only the trigger, the testsign job's `if:`, its checkout
    ref and header comment, and the stage's diff from `origin/main` lists only the files P-100 (2),
    P-106 (3), P-108 (7) and P-126 admit, nothing else under `.github/`;
  - the lanes' commit E holds Stage 3.12's and Stage 3.9's squash commits and `805a750a`, is the one
    P-108 (5c) selects, and the PR's *Main repairs (P-100)*, *Gate failures outside the diff (P-108)*,
    *Diagnostic baseline* blocks and the six `9364d1e` files superseded by P-61 match git;
  - the lane tries on E over two spans (P-139): every refusal and outer `lanerun-` log is one entry,
    attempts are numbered per lane, and T1/T bound the spans;
  - the lanes end on E `0228ed97` under P-148 at Windows attempt 2: the record commit K, its four lane
    files, the Windows record's P-148 (2) fragments, and only workflow edits after K.
  The suite needs an authenticated `gh`, network access to `origin`, and a full-history clone. Run it
  with `go test -v -count=1 -tags e2e -run '^TestE2E_..._dispatch_only_test_signing_workflow_on_main$' ./...`
  from `src/harness`; the `TestDts*` unit tests in the same file pin the log, bound, section and
  lane-file readers without `gh`. Each scenario passes only when its trace names every feature step in
  order, each `-> done.`.
- `senders_uploads_importer_and_updater_preview_coverage_repair_on_main.feature` and its `_test.go`
  (Stage 3.17, P-112 (3)) find the stage PR by branch with `gh pr list` and fetch its head
  (`refs/pull/<n>/head`). The first scenario runs the preview package's coverage and `-count=3`
  `TestPreviewCover` commands in two fresh clean checkouts of that head: a `git worktree` on the Windows
  host and a shallow ext4 checkout in the WSL distribution (`Ubuntu-24.04`, or `DSH_E2E_PCR_WSL_DISTRO`,
  with `/usr/local/go/bin`). It counts each profile, written to a temporary directory and then removed.
  The second scenario checks the stage's diff from its merge base with `origin/main` (each merge after
  it a clean Forge merge of `main`, P-57), the pin deletion in T and the six-test check. It reads the
  PR's *Preview repair (P-112)* block. It runs `changed-coverage` live in a fresh worktree, rerunning
  an inconclusive run up to three runs, when the suite's deadline leaves two hours before each run (a
  live run took 98 minutes). A run the suite's deadline stops fails the step with advice to rerun with
  `-timeout 240m`, not as an outcome. Otherwise it
  replays the sha256-sealed records of a live run on that head in `testdata/pcr/`. Either way every run
  but the last must be inconclusive, each rerun after another package's failed test binary follows that
  package's own `go test -count=1` run, and the last run is (a). The PR block's changed-coverage table is
  read the same way, row by row with its exit codes and the other packages' outputs. A run with
  `DSH_M5_PCR_RECORD=1 -timeout 240m` writes those records. Each scenario passes only when its trace
  names every feature step in order, each `-> done.`.
- `cloud_platform_model_credentials_default_build_cloud_module_check_on_main.feature` and its
  `_test.go` (Stage 4.3, P-127) find the stage PR by branch with `gh pr list` and fetch its head. The
  first scenario checks the branch's name-status diff from its merge base with `origin/main` (each
  first-parent merge a clean Forge merge of `main`, P-57) and the two modcheck blobs of `a88ed931`.
  The second runs `TestDefaultBuildHasNoCloudModule` and `TestDefaultBuildFilterUsesTheRegistry`
  without `-update` in a fresh `git worktree` on the Windows host and a shallow ext4 checkout in WSL
  (`Ubuntu-24.04`, or `DSH_E2E_DBC_WSL_DISTRO`, with `/usr/local/go/bin`), and checks the golden's blob,
  its one line and that each checkout stays clean. The third reads the PR's *Default-build cloud check
  (P-127)* block: L, Forge's gates and test-log section on L, every commit of `L..HEAD` checked from git
  as a clean Forge merge and its own matching row in the block, H and no trigger commit (P-93 (3)). Each
  scenario passes only when its trace names every feature step in order, each `-> done.`.
- `cloud_platform_model_credentials_bedrock_vertex_and_azure_entra_providers.feature` and its `_test.go`
  and `_lanes_test.go` (Stage 4.2, PR #766). The behavioural scenarios check a SigV4-signed request
  against `cloudcred` in process, drive `sharing.Gate.PermitTo` through the permit and withdrawal
  sequence, and run the impl's named tagged tests (`dsh_bedrock`, `dsh_vertex`, `dsh_azure`) as
  `go test -json` subprocesses, requiring a `pass` for each test and no skip. The golden scenarios cover
  the senders golden, the catalogue golden and the modcheck golden. TC-57 runs `go list -deps` per tag.
  The lane-proof scenarios (P-74, P-96, P-102, P-127, P-142, P-163, P-175) read PR #766's description
  and comments live with `gh` (a failed preflight fails as `fail (preflight: service:github-test-repo)`)
  and run `git` in a `--no-checkout` temp worktree at the PR's `headRefOid`. They rebuild each
  *Changed coverage output (P-163)* block from its parts and check its sha256sum and character count.
  For PR #766 as merged (P-182), the seven `review-crew fix (P-182)` commits after E are their own class,
  the published *Lanes end* chain is read through `d6170e13` and the rest is checked in git, V is
  `ae15d94f` with no launch 4, and a leading `& 'C:\Windows\System32\wsl.exe'` token is read as `wsl.exe`.
  Each scenario passes only when its trace names every feature step in order, each `-> done.`.
- `senders_uploads_importer_and_updater_fleet_coverage_repair_on_main.feature` and its `_test.go`
  (Stage 3.19, P-119 (3), P-120), with its `_blocks`, `_record`, `_exec`, `_wsl` and `_unit` step
  files, find the stage PR by branch and fetch its head H. They read the PR description with
  `gh pr view` and its evidence comments with `gh api`, and rebuild every *Fleet run output (P-120)*
  and *Fleet qualifying profile (P-120)* block from its parts. Each rebuilt file's sha256 must equal
  the one its block names. The Windows check of T and both hosts' `changed-coverage` settlements are
  read from the *Fleet repair on main (P-119)* block, and a recorded run is never repeated. Each
  recorded head must be H or a head H stands on (P-120 (2): `go.mod`/`go.sum` unchanged, and no
  changed path in H's fleet run directories, listed with `go list` in a temporary worktree).
  - A partial Windows record (a case-F coverage run without (i) and (ii)) runs only (i) and (ii),
    once each, on H. With no Windows record for H or a head it stands on, the Windows check of T runs
    once on H: the coverage command, the `TestFleetBranch` run, and (i) and (ii) if the coverage run
    is case F. Each run's output and any qualifying profile are published as evidence comments
    (`gh pr comment`) and its row is added to the block (`gh pr edit`). The record is read again
    after each run, so a fresh case-F check ends complete after its four runs. The profile is removed
    only after counting and publication. A run whose publication fails is kept, output and profile,
    in its temporary directory (named in the error) to publish by hand without another run.
  - `changed-coverage` runs are grouped by head and host, at most three per head on each host. Every
    head is checked first: one with a fourth run, misnumbered runs, a run after its pass, a plan
    gap, or three runs that do not settle it (no case F, or case F without a qualifying Windows
    profile) fails the host whatever another head holds. Each row's published output must name the
    row's host (the first word of its `Host` field), so a Windows row cannot read a WSL output. A host is then settled by any head with H's
    measurement inputs; `covered (P-120 (3))` needs that head's
    complete qualifying Windows proof. A host that is not settled, with fewer than three runs on H,
    runs `changed-coverage` once more on H and appends it the same way, to the description as read
    again after the previous host's publication. The run starts only when the
    deadline leaves 120 minutes (`-timeout 240m`). In WSL it gets the full history and `origin/main`,
    and `DSH_PYTHON` comes from `DSH_M5_FCR_PYTHON`, which a WSL run requires: when it is unset the
    run fails its preflight before the checkout, and `<py> -m pip --version` must pass in the
    checkout before the run starts, so a missing pip never spends one of the host's three runs.
  - The e2e agent's four WSL runs on H (P-120 (2)) are the coverage and `-race` `TestFleetBranch`
    runs, and the coverage runs on a fresh checkout and on its scratch copy without
    `fleet_branches_test.go`. They ran once with `DSH_M5_FCR_LIVE=1 -timeout 60m` and are sealed, with
    their profiles, in `testdata/fcr/`; each profile is counted before its temporary directory is
    removed. Every later run replays them and never runs them again on that head. A missing record
    fails with that advice.
  - Each scenario passes only when its trace names every feature step in order, each `-> done.`.
- `external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs.feature`
  (Stage 5.8, background workflow jobs) runs on two step files:
  - `_test.go`: the composed catalogue's job-form list (`catalogs.Live`), and an in-process `workflow`
    tool on the real engine and job registry. Its interpreter is the `testdata/bwjscript` program
    (`dshbin.Program`), and its session lives in the temp home's SQLite store, which the steps read back.
    The steps cover a stopped job's token refused `tools/token-rejected` with outcome `killed` (P-22), and
    a background nested call that keeps the hosting call as `parent`, with the run's
    `workflow/run-start` carrying `jobId` (P-21). They also kill a `dsh headless` (tags `testhook`),
    which holds a running job against a fake model route, and restart it on the same session; the job
    is then recorded `failed` and its token refused.
  - `_lanes_test.go`: the plan's path P-185. Stage 5.11's merged PR must say its lanes ended and refer to
    Stage 17.1's records. Each PR description is read as P-87 (3) says: every `Evidence comment <id>:
    <heading>` line is replaced by that comment, which must be on the same PR and begin with the
    heading, or the step fails. The steps then find Stage 17.1's merged PR with `gh pr list` by its branch,
    fetch its head, and read there its final evidence commit E 3, `persisted.notes` at E against
    `4894a60b`, and the one record of each lane that both of the PR's proof blocks name. That record must
    be the lane's latest complete run: its sealed `sha256:` trailer checks (for wsl, its rehearsal's too,
    with `exit: 0`) and it `started` last. All 14 gates must have passed, or failed only by failures P-194
    sets aside: named tests with an entry in the PR's *Other failures seen (P-194)* block, in files
    outside Stage 17.1's diff and Stage 5.8's packages, that passed alone 3 of 3 in the record's `alone-`
    file, or the pending `TestBudgetDirSourceFirstMatches` (P-153 (2)). The scenario needs `gh` signed in
    (`fail (preflight: gh)`) and a full-history checkout with `origin` on GitHub.
    `TestBWFJNotesCheckRefusesTheSquashWithoutMainsLines` pins the notes check against `4894a60b` and
    `cf710b3c`, and seven more `TestBWFJ*` tests pin the description rebuild, record reading, run selection, the gate results, the
    P-194 reading and the rehearsal check.
  - Both files prefix every package-level identifier with `bwfj`; `bwj` is Stage 5.11's suite.
- `testdata/` holds the suites' fixtures.
- `consented_upload.feature` and its `_test.go` (Stage 3.2, C176 and C182) run `session/upload` on a temp
  home's modernc store against an `uploadsink` fronted by a sink that can hold requests. The restart
  scenarios run the upload host as a separate process: the suite's test binary re-executes itself as
  `TestConsentedUploadHost` with `DSH_E2E_UPLOAD_HOST` set. The launcher kills that process once the
  second batch is held, then restarts it cold on the same `DSH_HOME`. Two more restart scenarios
  restart into the shipped `dsh web` (`testkit/dshbin`) instead, with a user layer that turns
  session-upload on toward the sink and inserts `host.otlplog` and `session.upload`. No test code
  resumes the upload there: the component's start-up recovery must either finish the upload with the
  previewed digest or, when the host authorised it under another redactor set, end it
  `needs-reconfirmation` with nothing further sent. The seeded note type is ignorable, so dsh, which
  does not declare it, reads it. The feedback and panel scenarios
  run the package tests that hold their proofs, `go test -run` taken from the test cache.
- `senders_uploads_importer_and_updater_consented_session_upload_and_feedback_upload.feature` and its
  `_test.go` (Stage 3.2's acceptance suite) hold the stage's eight acceptance scenarios. The upload and
  restart scenarios reuse `consented_upload_test.go`'s loopback `uploadsink`, launcher and `dshbin`
  legs. The feedback scenario drives `human/feedback` in process. No feedback request goes on the
  wire and the sink has no feedback route. "Submitted" means `feedback.Service.Report` builds the
  in-memory `Report` value, and the "feedback request carries ..." steps check that value and its
  JSON encoding. The only egress is the session upload. Before Authorise, the sink must have received
  0 requests. After `AttachUpload` authorises the preview, the upload must end `completed`, and the
  digest of the OTLP records the sink received must equal the preview digest. The panel scenario
  renders `ui/sessionpanel` and compares the result byte for byte with
  `internal/ui/sessionpanel/testdata/upload_panel.golden`. The four integration and lane scenarios
  find PR #N by its squash commit on `origin/main` and read its description with `gh pr view`. They
  fetch `refs/pull/N/head` and check every clause against git. They also run `go test` and `go list`
  in temporary worktrees, which they remove. When the P-66 (3) row is selected, its five-package
  `go test -count=1` run starts with the suite, so it overlaps the behaviour scenarios. Under
  P-146 (1) that run skips only `TestReleaseResumeDoesNotRestoreAnAttachedPlugin`, which is Stage
  5.6's test and is repaired by Stage 15.1; all five packages must still print `ok`. The P-143
  coverage checks (B, X(H'), F(p), output lines and the clean chain after H' up to H0) run for WSL.
  They also run for Windows whenever a forge-engineer lanes-end fix changes a `.go` file. P-145's
  crew-fix suffix (`e10331c0`, `a4bad422`, `8a5b7394`) is read from `_crew_test.go`. It reads PR #N's
  one `Crew fixes index (P-145)` comment and the comments that index names. It rebuilds each output
  part to its sha256sum and count. It checks every listed commit, finding pairing, selection and
  verdict against git and those outputs. It also reruns the `go list` selections and the coverage
  command in a fresh worktree of the squash commit. With `CSU_CREW_FIXES_OUT=<dir>`, the suite also
  writes the comment bodies to publish there; the steps never read those files. These scenarios need
  `gh` authentication and network access.
- `live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view.feature`
  with its `_test.go` and `_view_test.go` (Stage 10.2, X6) run `x/translate` in process. The model provider translates one
  paragraph on a `testkit/temphome` SQLite home, and its scripted model reads the store at dispatch:
  `translation/request` is already committed then, one ok `translation/outcome` follows it, and the
  fold rebuilt after reopening answers without a second dispatch. Every shipped profile composes to
  its committed `testdata/composed/<profile>.golden`, and none of them, nor any composed entry or
  preset child, names `translate.web`; optional `x.` bundles may be stacked by no shipped profile.
  `translate.web`, loaded as a component on a loopback fake Bing endpoint, sends exactly one POST
  to `/translate?api-version=3.0&to=en` whose body is the one paragraph; reloaded with the permit off
  over a fresh session, it refuses with `translate/unavailable` and sends nothing. `translate.view`
  renders a `<script>` translation escaped and equal to `block-{en,zh}.golden`. The region scenario
  composes the production `access`, `stream`, `ui.shell` and `ui.transcript` components on a
  `cordis` root: `ui.transcript` declares `conversation.reasoning-body` with no contribution and its
  page equals `internal/ui/transcript/testdata/transcript.golden`; `translate.view` is then composed,
  contributes to the region, and the translation is chosen through its own POST route; when the POST
  answers `translating`, the step follows the GET route until the block is `translated` (10 s bound).
  The settled block's body is then the
  view's switch inside `conversation.reasoning-body`, the redacted block is not drawn, the live tail
  is unchanged, and the view's one-block page equals its `reasoning_region.golden`.
- `..._reasoning_view_lane_proof.feature` with its `_lane_proof_test.go` (Stage 10.2) read the merged
  #764: the squash on `origin/main`, its PR head H and description (`gh pr view`, which fetches H's
  objects before the own diff is read, so a fresh full clone works), and E as both the
  *Main repairs (P-100)* and *Stage 10.2 lanes (P-73)* blocks name it. The stage's own diff
  (P-108 (5)) is the 52 paths `git diff --name-only 84694929 87ffcfb2` prints outside `runs/` plus new
  files under `internal/x/translate/`; crew-only files the squash also carries (`launcher_test.go`,
  `internal/tools/endpoint/endpoint_test.go`) are not (a path absent at the base counts as new only
  when `git ls-tree` succeeds), and `coverage.go` counts only through its soffice line
  and, for R2, its `ui/transcript` entry. P-129: the review table's items are read once each (a
  repeated row fails), items 4 to 7 name an R or a (B5) closing entry with its reason, and the Rs are
  ordered on E's first-parent chain. R2 and the superseded
  R are named with their kinds; every `runs/` file any commit added under a superseded R's sha7 stays
  byte for byte as added, is named (as a whole file name, within one `###` section) under a bullet
  naming that R, and that R's own bullet (its first full hash) calls it superseded; G's
  `p125-`/`gatetest-` logs predate the oldest R, and `TestParagraphsCloseAFenceOnlyAtItsLength`
  passes in a temporary worktree of E and fails (exit 1, no build failure) in one of G holding E's
  test file. P-136: R2, named with its kind in both blocks, holds `7a96e675` and deletes only the
  `ui/transcript` entry of `tools/harness-gate/coverage.go` (or, when `git grep` exits 1 on its parent,
  the repairs block says a merge of `main` already brought the deletion), which loses at most that and the soffice
  line between H's merge base and H; `7a96e675`'s Windows attempt 1 is committed and no WSL run of
  it is. `TestTlp*` unit tests hold the parsers' negative fixtures. The `_lane_proof_mixed_test.go`
  steps (prefix `tmr`) read each run of the *Changed coverage (P-141)* block and derive its own outcome
  again from its quoted `changed-coverage:` lines and exit code by P-141 (3b) (v)'s order ((iv), (ii),
  (iii), (i)) and (vi)'s count per host and head. Every tab-indented diagnostic under `changed-coverage:
  FAILED:` is read: one naming a package outside the five (such as `coverage.go`'s stale-pin
  `reaches 85%; remove its CoverageDebt entry`) makes the run (iv), and two lines for one package fail.
  The recorded outcome must match, no run follows a `(iii) 3 of 3`, only a (iii) run lists `go test`
  outputs (one per failed binary outside the five), a (ii) run has a next run on its host on another
  head whose first-parent chain holds the (ii) head and, after it, a listed lanes-end fix changing the
  package's directory, and no lanes-end fix names a (iv) run's head. A second scenario derives (v)'s
  three example outputs; `TestTmr*` hold the precedence, count and successor fixtures. The
  `_lane_proof_p73_test.go` steps (prefix `tla`) prove P-73's S, M and E clauses (read under
  P-141 (4)): S and S9 by their `--grep` subjects, M a clean Forge merge after S authored
  `forge-merger@local` with M^2 on `origin/main` (or an agent merge whose changed files equal its
  block's), M, B, (m) and S9 ancestors of E, E the newest unsuperseded candidate of the *Main
  repairs (P-100)* block under P-108 (5c) (`26ce9971`, the candidates oldest first exactly G, R, R2,
  R3, each kind a parsed base note or repair kind, hashes unique) with one parent, its gate entry
  (Forge's build line, green-under-attestation or a covered claim with exactly one `p125-` log that
  passes P-45 (2) (d)'s command form, and P-52's quoted root `ok` line or a `gatetest-` log passing
  P-124 (3)), exactly one `lanebase-` add (G, the block's base note) with the P-108 line, and no
  soffice pin at E; `TestTla*` hold its parser fixtures. The `_lane_proof_p125_test.go` steps (prefix
  `tpc`) prove "E's gate evidence meets P-125" on E's green branch (P-129 (A2b)): no `cover read
  under P-133` line, covered claim, quoted failure or `p125-` log of E, no kill message outside the
  green run's own lines, one run log with
  the attestation under it beside at most one `information only:` line of the retry's first run,
  P-52's root line under the run, no test covered on two candidates and `<mb>`..E touching only
  coverage.go's soffice and ui/transcript lines (each deleted at most once), and E green as P-133
  (5a) defines it (not R `7a96e675`): `tpcGreen` admits a kill message only among the green run's
  own lines, and `tpc5a` then needs its full quoted line and exactly one counted-part and one
  killed-part line there; `TestTpcGreenAnd5aReadAKilledGreenRunTogether` runs both on one entry.
  A line that both claims and denies `covered (P-125)`, a denial beside a cover table (`tpcCovers`
  checks every line before returning the table's rows), or an entry claiming green and covered,
  fails; `tlpAffirms` matches whole words and rejects a negated or contradicted claim. The `_lane_proof_p150_test.go`
  steps (prefix `tpf`) prove P-150 (1) and (1b) in git: `122d037d`..fix 5 is one clean Forge merge
  and the block's Fix list, each fix with one parent and author as its entry quotes them, its
  quoted name-status equal to git's (M or A only, own-diff paths, nothing under tools/harness-gate or
  runs/) and Forge's result on its full hash read as the feature lists (fixes 3 and 4 failed, the
  newest passed, never over a red retry); the eight commits after `7aaeaf1b` are clean merges, `1a14008f`'s resolved
  merge (`merge-tree <c>^1 <c>^2`, the plan's spelling, since the labels enter the conflict markers)
  and the kept `msg.go`, and the five-commit suffix; `TestTpf*` hold its fixtures. The
  `_lane_proof_p144_test.go` steps (prefix `tpr`) read P-150 (4)'s comments on #764 back by P-144 (3):
  the one `Crew fixes index (P-150)` comment listing the summary's part or parts first and then the
  outputs' parts in the summary's order (P-144 (2)), each listed comment on #764 under its unique heading,
  each output rebuilt from its parts, its sha256sum and character (not byte) count equal to part 1's (a heading, part 1's header line, then exactly one fence pair
  one backtick longer than the rebuilt text's longest backtick run and at least three, no content
  line able to close it early, each comment at most 60,000 characters),
  each `changed-coverage` output named `changed-coverage <squash8> <GOOS> <label>` from its own header,
  each abandoned line carrying `stopped before a result (P-150 (3iii)); reason: <sentence>` to the sha256sum and count of its header,
  the summary's command lines in index order, each run, binary and abandoned output used once and
  every `changed-coverage` output used, the abandoned launch's `.ps1`, `.pid` and `.log` sections
  (`GOWORK = 'off'`, the command redirected to its log, one positive pid, a non-empty log; its
  creation time and on-disk log path are not recorded), and each `changed-coverage` run line's ordinal, full command on B (the
  squash's one parent) with its limit, exit, read set, outcome and accepted packages derived from its
  output by P-150 (3ii): only changedcov.go's complete and partial (1 <= k < n) figure forms and its
  five not-judged reasons count, anything else is (g); a run with an empty read set fails; each
  failed binary of an (n) run, read only from read-set package lines, needs its
  passing `go test -count=1 ./internal/<p>` output listed before the next run; the last run must be
  (p), and no run is needed when P-150 (3i) accepts all six. Run 2 (`--limit 360m`) is
  (g) on ui/transcript's 84.1% < 85, so the scenario asserts that ui/transcript is accepted nowhere
  and that the summary's one plan gap line equals the one rebuilt from run 2's output (command,
  exit 1, B, read set at F(p), the package's line and its diagnostic under `FAILED:`) (P-93 (3)): P-150 (5)'s coverage clause fails there, as a
  later stage's raise. Each cover line's figure is read from the six-package cover output and its
  F(p) from the squash's `tools/harness-gate/coverage.go` (CoverageDebt pin, else CoverageFloor), so
  P-150 (3i) and the P-150 (5) predicate are derived, not quoted. `TestTpr*` hold its fixtures. The
  `_lane_proof_p150inv_test.go` steps (prefix `tpi`) rebuild P-150's inventory: the squash line
  names the squash, H, H' and the host; the commit list is `git rev-list --first-parent` from the
  records commit `122d037d` (also the newest first-parent non-merge commit adding a `runs/` file, so
  the summary cannot move its boundary) to H with each entry's parents, tree, author, subject and
  name-status from git, the lanes-end fixes in the block's order ending at H', and each crew fix's
  one finding derived by P-135 (3c)'s pairing: #764's findings and replies made at or before
  `mergedAt`, each finding's reply the earliest comment quoting its location and text (so the two
  `:0` findings keep their own), the replies ordered by `created_at`, and the fix belonging to the
  first reply made at or after its committer time, or `unpaired` when none is; the named finding is
  on a file the fix changes or `:0` and made before it; the
  merger-resolved merge's output equals its six checks rerun byte for byte; every output is on the
  squash and host, the 18 package checks are the list, scenario-list and `test -json` commands of the
  six packages with exit 0, the cover command names exactly them, and the selection, verdict and
  per-test final-action lines are derived from those outputs and the squash's `Test*` functions; a
  file built only with `-tags scenario` (no tagged run proves it, (e2)) is a plan gap, and a test the
  JSON names with no final action reads `not run (not built)` ((e4)), never counted as passed.
  `TestTpi*` hold its fixtures. The
  `_lane_proof_queue_test.go` steps (prefix `tqr`) prove the queue rollout and P-141's records: the
  eight `-3fd5586-` files at `8f52b424` equal HEAD's by blob hash, the six holds keep P-90 (C6)'s
  stamps, pids and case under `3fd55869` and count toward neither limit, the two `1240Z` files are
  Windows attempt 1 of `3fd55869` only, no later launch names `3fd5586-`, Stage 10.2's attempts per
  lane stay at three at most, and every new outer log has a `build` hash descending from Stage 3.15's
  squash on `origin/main`; each outer `lanerun-` log added after the rollout is the one launch the P-73
  block lists for it, under its own E and ticket `<sha7>-<lane>`, with P-44 (3a)'s detached
  `Win32_Process.Create` start, distinct runner and outer pids, a clean detached worktree, the
  launcher's `origin/main` build, absolute `-File` and `--evidence` paths under that worktree, the
  log and record each ending in the sha256 seal of their preceding bytes, a record `started:` within
  five minutes of the launch stamp and after the queue release (standing in for the process creation
  time, which no file records), and the log's exit; the refusals are
  matched by file name, stamp and pid; a launch with two `--ticket` arguments has no ticket; for E `26ce9971`, the two `-26ce997-` records are the same blobs at
  `122d037d` and HEAD, with the record's `commit:`, `--keep-going` and `sha256:` lines, no `wsl-26ce997-` path exists, no lane
  file is added after `122d037d`, the Lanes end counts equal the files' and both hosts' newest
  `changed-coverage` runs on `7aaeaf1b` pass all five packages. `TestTqr*` hold its fixtures.
  The suite needs `gh` and network access.
- `plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns` (prefix `atd`)
  proves Stage 15.1 (P-146) from PR #838's body, read with `gh pr view`, against git: the diagnostic
  commit (d) changes only the line-316 `t.Fatalf`; the *Race* block's quoted load sessions are valid
  (wrapper times ordered, one builtin result line, ten probe passes) and give class (N) with no later
  class, cross-checked against the archive directories under `E:\p146\` when present; in (N) no
  `attach_*_test.go` file, hook, regression test or hook patch exists; the staticcheck record is
  checked row by row against `git log` from (d); the squash commit touches only
  `release_attach_test.go` and no gate; and the coverage block's runs on M are judged under P-151.
  The repeat proof's host commands always run live on fresh clean checkouts of C, one on Windows and
  one in WSL, made and warmed up (compile only) side by side; then every test command runs alone, one
  after another: Windows' release test's ten runs, WSL's, then Windows' three five-package runs, then
  WSL's (P-146 (2f), P-156 (2)). The five-package command includes `./internal/boot/builtin/` and so
  the load-sensitive release test, so no two of the proof's test runs load the machine at once; a
  host's one P-151 (1) rerun runs its three five-package runs one after another too. That does not
  fit `go test`'s default ten-minute deadline, so run the suite with
  `go -C src/harness test -tags e2e -timeout 20m -run '^TestE2E_plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns$' ./test/e2e/harness-DSH-M5/`.
  The proof's commands are bounded by the suite's deadline less a minute for cleanups and two
  minutes kept for the later scenarios, so a slow proof never starves their git and `go list` checks;
  a run cut off by that budget fails the scenario as a cut-off on a loaded host (after any failure of
  a named test is reported), never as a P-151 (1) outcome. Each run's whole output is kept under `%TEMP%\atd-runs\<C sha8>-<time>\` and named in the
  trace. A `--- FAIL` of the release test or of another test P-146 (2f) names, in any run, fails the
  scenario at once, quoting that failure's own lines (its message, its `attach outcome:` line and the
  stderr after it); only
  another non-passing five-package run earns P-151 (1)'s one rerun, which fails before it starts when
  the deadline cannot hold it. P-151 (0)'s `git grep`, `git diff` and `go list` checks for a foreign
  failure run in a fresh checkout on the host whose run printed it (WSL's in WSL, after fetching the
  merge base into its shallow clone), kept by host, commit and package; that run's (U1) and (U2)
  `git diff` checks run in the same host checkout, which is opened once per host and commit and
  removed when the suite ends. P-156 (1)'s carried check runs for C and for M as each scenario's last
  step and fails while the PR's C or M is not carried to the PR head (proof paths under (iii)).
  `TestAtd*` hold its fixtures.
- `harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main` (prefix `plp`)
  proves Stage 14.1 (P-174 (6)) from PR #828's body, read with `gh pr view`, against git: the PR is
  found as the one first-parent `[impl] Harness Pin Lane Proof on Main (#<n>)` commit on
  `origin/main`, its description holds the "Lanes end (P-174)" block, so each scenario is read as
  P-174 (6) says, and the clauses P-174 (6) keeps are checked generically and print their counts.
  The scenarios check that the PR is evidence commits plus lane files, that both lanes' records on
  E are read as that block states, that the re-pin lanes ran under the lock in order and within
  their bounds, and that E 1 ends unaccepted while the final E holds the budget repair. The suite
  needs a full-history clone (it fails on a shallow one), a signed-in `gh` (`gh auth status` exits
  0), network access to fetch `origin/main` and `refs/pull/828/head`, and a Go toolchain to build
  harness-gate from h with `GOWORK=off go -C tools/harness-gate build` in a temporary
  `git worktree`, which is removed when the step ends. `TestPLPChecks_*` hold its synthetic
  negative cases (the cases PR #828's history does not hold). Run it with
  `go -C src/harness test -tags e2e -count=1 -run '^TestE2E_harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main$' ./test/e2e/harness-DSH-M5/`.
- `senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main` (prefix `fsd`)
  proves Stage 3.16 (P-94 (B), P-172, P-179, P-181): the fake ssh client answers nothing once it has
  recorded a cut, so `TestRemoteWatchPollResyncsAfterADropBetweenPolls` (M5-TC-05) cannot pass a call
  on a dropped connection. "This stage's PR head" is the stage PR's head, found by its branch with
  `gh pr list` and fetched as `refs/pull/<n>/head`; its description is read with `gh pr view`, and
  every other fact is read from git. The scenarios check that the repair's commits touch only the
  fake's `main.go` (and at most the `coverage.go` soffice line), that the drop test prints 100
  `--- PASS` lines and no `--- FAIL` and every `world/ssh` package reports `ok` in a fresh clean
  worktree of the head, that no `world/ssh` test moves, that the lane tries after Stage 19.1 are
  standing launches read as P-172 gives them, that the lanes end on G at Windows attempt 3 with
  nothing accepted (P-179), and that the integration merge M takes main's output gate whole (P-181).
  The suite needs a full-history clone (it fails on a shallow one), a signed-in `gh` (`gh auth status`
  exits 0; a failure is "fail (preflight)", never a skip), network access to fetch `origin/main` and
  `refs/pull/<n>/head`, and a Go toolchain. Its go test runs (`GOWORK=off`, each bounded at 25 minutes)
  build and start `testkit/fakessh` in one temporary `git worktree` of the head under `%TEMP%`
  (`fsd-e2e-*`), which is removed when the suite ends; when the Lanes block's `lanediag --check` must
  run from main, harness-gate is built from `origin/main` in a second temporary worktree
  (`fsd-lanediag-*`), removed when that step ends. `TestStandingLaunchRefusalsFollowP172`,
  `TestGateHistoryNamesEveryGatedHeadAndTheEntryP`, `TestStandingLaunchRowQuotesEveryTicketAndItsEvidence`
  and `TestLanesEndFailuresReadEveryFragment` hold its synthetic negative cases (the cases the PR's
  history does not hold). The two go test runs do not fit `go test`'s default ten-minute deadline: each
  run, and every git, gh and harness-gate command, also ends 2 minutes before the outer test's deadline,
  so a step reports its error and the worktrees are removed before `go test`'s timeout panic. Preflight
  fails ("fail (preflight: timeout)") when the deadline leaves less than 52 minutes (both 25-minute
  runs and that margin), so run it with
  `go -C src/harness test -tags e2e -count=1 -timeout 60m -run '^TestE2E_senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
- `lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main`
  (prefix `ldr`) proves Stage 20.1 (P-178 (2), P-183): the lanediag and withdrawn-consent test repairs.
  "This stage's branch head" is the stage PR's head, found by its branch with `gh pr list` and fetched
  as `refs/pull/<n>/head`; its *Repairs (P-178)* block is read with `gh pr view`, and every other fact
  is read from git. No `go test` command of a scenario runs live (P-187): each command's run on each
  host the scenario names is read from its sealed record of the head `25c3db6a`,
  `testdata/m5ld/run-25c3db6-<win|wsl>-<first 4 bytes, hex, of the SHA-256 of the command text>.txt`
  (lanediag, consent with `-race` and consent without on both hosts; Forge's two per-iteration test
  commands on the Windows lane host only). The lanediag command is P-188 (1)'s, with its own
  `-timeout 60m` after `-count=100`; the two records of the block's (i) text under `go test`'s
  default limit stay committed as superseded evidence and are never read (P-188 (3)). A record has
  the m5cn record's fields (`commit:`,
  `command:` as the scenario writes it, `resolved:`, `host:`, `go:`, `worktree: clean before the run`,
  `started:`, `elapsed:`, `exit:`, the output between `--- output ---` and `--- end of output ---`)
  and a last `sha256:` line sealing the bytes before it. A missing record, a broken seal, another
  commit, command, host or toolchain, or a dirty worktree line fails the scenario, and so does a
  record whose exit is not 0 or whose output has a `--- FAIL` line, a `panic: test timed out` line or
  no `ok` line its Then wants. S3's packages are read from git, as `./...` finds them: each package
  with an unconstrained `_test.go` file needs an `ok` line, each without test files a `[no test
  files]` line. The suite then checks the head's sources (each diag-reading subtest checks
  `diagAttempt`'s exit code first; the in flight subtest keeps its two-request check), the three-dot
  diff's limits, the block's four proof commands on both hosts on one proof tree, and every proof
  `self` run's evidence, assessment and outcome as P-183 gives them. It needs a full-history clone, a
  signed-in `gh` (a failure is "fail (preflight)", never a skip) and network access to fetch
  `origin/main` and `refs/pull/<n>/head`; it takes about a minute and a half, well inside `go test`'s
  default deadline. `TestLdr*` hold its synthetic negative cases on a fixture block, a fake git and
  synthetic records. Run it with Forge's command, no `-timeout` needed:
  `go -C src/harness test -tags e2e -count=1 -v -run '^TestE2E_lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main$' ./test/e2e/harness-DSH-M5/`;
  add `/<row>` to `-run` (for example `/^Each_proof`) to run one row.

  The records are made once per host by the recorder, outside Forge's run: with `M5LD_RECORD=1` a
  scenario's When step first runs each of this host's commands that has no record yet in its own fresh
  `git worktree add --detach` of the head under the temp dir (checked: `rev-parse HEAD` and
  `status --porcelain` both exit 0, the first printing the head and the second nothing; `go version` exits 0), with `GOWORK=off GOFLAGS=-p=16 GOMAXPROCS=16 DSH_GATE_SELF=`
  (and `CGO_ENABLED=1` for `-race`), and writes its record; a record is never remade, so a failing run
  stays failing. It takes no lane lock and quotes P-64 (1)'s lookup of
  `C:\ProgramData\dsh-lanes\lanes.lock` as a disclosure. Run it detached, pinned to 16 cores
  (`ProcessorAffinity` `0xFFFF`; `taskset -c 0-15` in WSL, with a `gh` wrapper that runs the Windows
  `gh.exe` when WSL has none):
  `M5LD_RECORD=1 GOWORK=off go -C src/harness test -tags=e2e -count=1 -timeout 3h -run '^TestE2E_lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main$' ./test/e2e/harness-DSH-M5/`,
  then commit the new records in a commit that adds nothing else.
- `lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main` (prefix `lpt`)
  proves Stage 21.1 (P-186 (2), P-189 (2), P-190, P-191): the six test repairs of the lane proof and
  `stub-plugin`'s Linux coverage. H is the stage PR's head, found by its branch with `gh pr list` and
  fetched as `refs/pull/<n>/head`. The suite runs no `go` command. The four 20-run `-race` repetitions
  (Windows lane host and WSL), Forge's per-iteration test command (Windows) and P-186 (2) (c) (ii)
  (o1)'s `go test -list` runs, one per package, on H and the merge base are read from sealed records
  `testdata/m5lpt/run-<sha7>-<win|wsl>-<hash8>.txt` in P-187 (2)'s form. The gate module's command has
  a record only when the diff lists `coverage.go`. The whole-module and `changed-coverage` runs are read
  from the output lines quoted in the PR description's *Proof steps on H* and *Other failures seen on H*
  blocks (P-191 (3)), not from their summary table; the suite fails when *Limits* paths or measurement
  inputs changed between a quoted run's head and H. Raised deadlines are evaluated from the source on H
  and on the merge base; the three event waits of P-191 (1) are checked on H's syntax tree and against
  their entries in *Repairs as merged*. The two leaves of P-192 must name `owner: Stage 21.2 (P-192)` in *Other failures*.
  `TestLpt*` hold the synthetic negative cases.

  The recorder makes the missing records of its own host, one run at a time, each in a fresh clean
  worktree; a record is never remade, so a failing run stays failing. `M5LPT_RUNS` lists that host's
  whole-module and `changed-coverage` outputs on H, whose failing leaves name the packages to list.
  Start it detached, pinned to 16 cores, when no proof run is going:
  `M5LPT_RECORD=1 GOWORK=off go -C src/harness test -tags=e2e -count=1 -timeout 3h -run '^TestE2E_lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main$' ./test/e2e/harness-DSH-M5/`,
  then commit the new records in a commit that adds nothing else.

  The suite needs a full-history clone, a signed-in `gh` and network access; a missing one fails, never
  skips. Only the recorder needs a C toolchain, `pwsh` on Windows, and a clone in WSL:
  `go -C src/harness test -tags e2e -count=1 -v -run '^TestE2E_lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/lpt/gate-run.txt` records an uncached gate run, the same test with `./...` from `src/harness`,
  with the suite files' SHA-256, its output, elapsed time and exit code.
- `account_linking_review_recovery_account_linking_security_review` (prefix `alr`) proves Stage 13.1
  (P-37, P-135): the cited verdicts of `reviews/P-37.md`, and the row in `evidence/DH-S-52.md` with the
  findings record `reviews/P-37-findings.md` that this stage's first commit adds. The PR and its squash
  commit come from the commit that added the review file to `origin/main`. The row code (pairing, record
  comparison and P-135 (4)'s failure tokens) also runs on PR #707's comments and on fixture repositories
  under the temp dir. The cited tests run in a detached worktree of the reviewed commit, removed
  afterwards. The suite needs a full-history clone, a signed-in `gh` and network access; a missing one
  fails, never skips:
  `go -C src/harness test -tags e2e -count=1 -v -run '^TestE2E_account_linking_review_recovery_account_linking_security_review$' ./test/e2e/harness-DSH-M5/`.
  The feature's two tables give the row text of each fixture review and each record difference; every
  `fail` must be reported as a plan gap. `testdata/alr/gate-run.txt` records an uncached gate run, the same
  test with `./...` from `src/harness`, with the suite files' SHA-256, its output, elapsed time and exit code.

- `lane_proof_test_repair_recovery_turn_change_and_registry_stop_test_repairs_on_main` (prefix `tcr`)
  proves Stage 21.2 (P-192): the repairs of the two turn change tests and the registry stop test. H is
  the stage PR's head, found by its branch with `gh pr list`. Both forced orders (*slow git* and *tree
  gone first*) and Forge's test command run live on H in one temporary worktree, which the suite
  removes; go silently ignores an overlay whose path is spelled differently (such as an 8.3 name in
  `TEMP`), so each overlay is first proven to be read. The runs on the merge base, in WSL and of the
  whole module are read from the PR description's *Repairs (P-192)* block. The suite needs Windows, a
  C toolchain for `-race`, a full-history clone, a signed-in `gh` and network access; a missing one
  fails, never skips. It takes 4 to 8 minutes, more on a loaded host. Each live run ends 2 minutes
  before the test's own deadline at the latest, so a slow one fails in its step and the worktree is
  still removed; go's default 10 minutes leave 8 for the runs. `TestTcr*` hold the synthetic negative cases:
  `go -C src/harness test -tags e2e -count=1 -timeout 30m -v -run '^TestE2E_lane_proof_test_repair_recovery_turn_change_and_registry_stop_test_repairs_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/tcr/gate-run.txt` records an uncached gate run, the same test with `./...` from `src/harness`,
  with the suite files' SHA-256, its output, elapsed time and exit code. Its `-v` trace names the PR, H,
  the proof head, each scenario and the results of the three live runs.
- `senders_uploads_importer_and_updater_browser_lane_repair_on_main` (prefix `blr`) proves Stage 3.11
  (P-47): the browser lane repairs, LibreOffice in both lane jobs, the base notes G to G4 (P-114, P-154,
  P-164, P-178) and how the lanes ended. It judges PR #763 as merged (P-198 (3)): head `ab0f5bbd`, fetched
  as `refs/pull/763/head`, merge base `be41d8e3`, and E `d6fb10f6`, whose one Windows attempt does not
  qualify. The two-lane proof is Stage 3.13's; no scenario waits for it. The suite reads the lane records
  and the notes from git, and with `gh` the PR description, the browser run's artifacts and the one comment
  `### Lanes end (P-198)` on #763, which must stay as published. It runs the two go tests and the lane test
  listing live in temporary worktrees, which it removes; it starts no browser and no gate lane. It needs a
  full-history clone, a signed-in `gh` and network access; a missing one fails, never skips. It also needs
  the artifacts `browser-lane-linux` and `browser-lane-windows` of the pinned browser run `51315418152`,
  which GitHub keeps until 2027-03-23T10:59:23Z. No new run can replace them, so from then on the scenario
  "Every lane test passes on both images" fails and names the run, the artifact and that date. It takes
  2 to 4 minutes. `TestBlr*` hold the synthetic negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_senders_uploads_importer_and_updater_browser_lane_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
- `lane_proof_test_repair_recovery_late_child_stop_and_mcp_disconnect_test_repairs_on_main` (prefix `lcs`)
  proves Stage 21.3 (P-193 (2)): the late child stop, the MCP disconnect test and the skill file
  provider's deleted coverage debt. It judges the head of the stage's PR, found by its branch with
  `gh pr list`. The slow start and ignored disconnect overlays, the launcher test, the provider's
  coverage and Forge's test command run live on that head in one temporary worktree, which the suite
  removes. The runs on the merge base, on commit T, in WSL, repeated and of the whole module are read
  from the PR description's *Repairs (P-193)* and *Other failures seen (P-193)*. The second must list
  exactly the failures in `lcsRan`, which were read from the whole outputs of the proof head's runs; a
  new proof head needs a new `lcsRan`. A live run in which
  Microsoft Defender blocked a test's own program is no result (P-197): its step fails and names the
  file, and the run is made again in the next iteration, never by the suite. The suite needs Windows,
  a C toolchain for `-race`, a full-history clone, a signed-in `gh` and network access; a missing one
  fails, never skips. The worktree's path is fixed by the head, so go's build cache serves the next run:
  the first run on a machine takes about 11 minutes and so needs the `-timeout` below, a later one less.
  `TestLcs*` hold the synthetic negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_lane_proof_test_repair_recovery_late_child_stop_and_mcp_disconnect_test_repairs_on_main$' ./test/e2e/harness-DSH-M5/`.
- `cloud_provider_lane_proof_recovery_cloud_provider_lane_proof_on_main` (prefix `clp`) proves Stage 17.1
  (P-163, mode R): PR #879 adds only evidence lines and lane files, and its two lane records and two
  tagged-provider sessions of E 3 `71a75234` are the lane proof of Stages 4.2, 5.2, 3.16 and 5.8 and of
  PR #766's review-crew commits. It runs no lane: it reads PRs #879 and #766 live with `gh` (with their
  evidence comments), and the committed files at the PR's head with `git`. A failed gate of the Windows
  record counts only when P-194 sets every one of its failures aside, which the suite works out from the
  record, its `alone-` file and E's diff, not from the PR's word. It needs a full-history clone, a
  signed-in `gh`, network access and `pwsh` (for P-200's scan); a missing one fails, never skips. It
  takes about 5 minutes. `TestClp*` hold the negative cases, most of them a committed file with one line
  broken:
  `GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^TestE2E_cloud_provider_lane_proof_recovery_cloud_provider_lane_proof_on_main$' ./test/e2e/harness-DSH-M5/`.

- `open_in.feature` and its `_test.go` (Stage 3.5, C179 and C183) run the package tests of `host/openpath`,
  `host/routes/openin` and `ui/openin`, and the browser-lane test `TestLaneOpenInAndCreatePlugin`, which needs
  Chrome as `DSH_BROWSER` and fails without it.
- `senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure` (prefix `woi`) drives
  Stage 3.5 (C179, C183) itself: the real opener behind its HTTP route with a recording starter, the session
  panel against `internal/ui/openin/testdata`'s goldens, and a release-built `dsh web` in Chrome, whose
  "Create your plugin" session is then read back from the home. The recorded `Spec` is also started for real,
  as a small program the suite builds, beside an ordinary child the registry must hold. It needs Chrome
  (`DSH_BROWSER`, or the installed one) and fails without it; it opens no desktop application:
  `GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^TestE2E_senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure$' ./test/e2e/harness-DSH-M5/`.
- `connections_and_jobs.feature`: Stage 5.9 (M5-TC-22). The connections page's and the background run
  node's goldens, and `TestLaneConnectionsAndRunNode` in Chrome: link and unlink a stub OAuth server, then
  a background run whose node shows its job. Each scenario runs the owning package's test uncached. Set
  `DSH_BROWSER` to a Chrome; without it the last scenario fails:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 15m -tags e2e -run '^TestE2E_connections_and_jobs$' ./test/e2e/harness-DSH-M5/`.
- `external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures`
  (prefix `cpj`) drives Stage 5.9 (M5-TC-22) itself: the connections page and the recorded session's run node
  against their packages' goldens, and a release-built `dsh web` in Chrome, where the owner links and unlinks
  a stub OAuth MCP server on the issuer's own page, then opens and stops a background run whose job id is
  checked against `/api/jobs` and the stored session. It needs Chrome (`DSH_BROWSER`, or the installed one)
  and fails without it. Its Chrome and trace helpers are the `woi` suite's:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 15m -tags e2e -run '^TestE2E_external_children_client_tools_connectors_and_authored_plugins_connections_page_and_run_node_job_closures$' ./test/e2e/harness-DSH-M5/`.
- `live_sharing_translation_and_remaining_ui_read_only_live_session_share` (prefix `lss`) drives Stage 10.1
  (M5-TC-41, M5-TC-42, P-42, P-205): a share viewer against every route of the in-process web product and of a
  `dsh web` process built from this checkout, with a restart; the stream hub; the nav's share mark; the share
  registry on a fake clock; two Chrome profiles; and the egress census checks. The access table, the nav list
  and the mark are compared with their packages' goldens. It needs Chrome (`DSH_BROWSER`, or the installed
  one) and fails without it. The census scenario reads `origin/main` and pull request 918's head, and
  fetches them when the checkout lacks them:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_live_sharing_translation_and_remaining_ui_read_only_live_session_share$' ./test/e2e/harness-DSH-M5/`.
- `evidence_record_repair_recovery_share_manual_check_row_repair_on_main` (prefix `mcr`) proves Stage 22.1
  (P-216): the two `\|` of the 57.1 manual-check row in `DH-S-57.md`. Scenario 1 runs the `records` command
  and the `closure` and `acceptance` tests in a clean worktree of the merged PR's head, from git objects
  alone. Scenario 2 checks commit C's diff and the PR's *Row repair (P-216)* block, with `records` run again
  at C and at its parent, which must still fail; only this scenario needs a signed-in `gh` and network
  access, and it fails without them. Scenario 3 covers P-216 (1a), which the PR is not: it makes that case's
  commit in a temporary repository whose `main` holds the real repair, and judges it with the same steps.
  All need a full-history clone. `TestMcr*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^TestE2E_evidence_record_repair_recovery_share_manual_check_row_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/mcr/gate-run.txt` is a whole run of the `./...` form of that command, with the SHA-256 of both files.
- `evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main` (prefix `smw`) proves Stage 22.2
  (P-219): the `mcr` suite's fetch waits through git's own ref lock timeout, not `time.Sleep`. Scenario 1 runs
  the build gate `--through staticcheck` live in a clean worktree of the merged PR's commit C and checks the
  PR's record of the `mcr` suite's run; it does not run that suite. Scenario 2 checks C's diff against the
  PR's *Wait repair (P-219)* block. Both need a signed-in `gh` and network access, and fail without them.
  Scenario 3 makes the comment-line case, which the PR is not, in a temporary repository. The suite uses
  `mcr`'s command runner, `gh` reads and step trace. The gate takes about ten minutes when the go cache holds
  nothing for the worktree's path, so keep `-timeout 30m`. `TestSmw*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
- `evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main` (prefix `htr`) proves Stage 22.3
  (P-223): the exit status of `hooks/trust-refused` and the label and help of the hooks plugin's `trusted`
  field. Scenario 1 runs P-223 (2)'s three commands in a clean worktree of the merged PR's head, from git objects
  alone. Scenario 2 checks commit C's nine lines, their places and both catalogues' values against P-223 (1),
  and the PR's *Hook trust repair (P-223)* block against git; only this scenario needs a signed-in `gh` and
  network access, and it fails without them. Both need a full-history clone. The suite uses `mcr`'s command
  runner, `gh` reads and step trace. `TestHtr*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/htr/gate-run.txt` records Forge's gate, the same test with `./...` from `src/harness` and no `-v`
  or `-timeout`, with the SHA-256 of both files, its output, elapsed time and exit code.
- `evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main` (prefix `pts`)
  proves Stage 22.4 (P-230): the hook scenario reads `DSH_SCENARIO_PREFLIGHT_LAYER` with `need(`, and the stalled
  server test waits for the stub's `initialized` before it ends the query. Scenario 1 runs the gate's
  `TestS17InputsValueShapes` and the scenario vet in a clean worktree of the merged PR's head. Scenario 2 runs
  the stalled server test at commit C and at `<B>` with a stub that starts 3 s late, which must fail at `<B>`,
  then the `-race` command and the analyzer check at C. Scenario 3 checks C's diff and the PR's *Test repairs
  (P-230)* block; only it needs a signed-in `gh`, and it fails without one. All need a full-history clone and
  fetch `origin/main`; scenario 2 needs cgo. A run takes about seven minutes when the go cache holds nothing for
  the worktrees' paths. The suite uses `mcr`'s command runner, `gh` reads and step trace, and `tcr`'s overlay.
  `TestPts*` hold the negative cases, and P-230 (1) (c)'s comment-line case, which the PR is not:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/pts/gate-run.txt` records Forge's gate, the same test with `./...` from `src/harness` and no `-v`
  or `-timeout`, with the SHA-256 of both files, its output, elapsed time and exit code.
- `evidence_record_repair_recovery_store_append_budget_test_repair_on_main` (prefix `sab`) proves Stage 22.5
  (P-235): the store's append budget test excuses an append p95 over its budget only when a slow disk explains
  it. Scenario 1 runs the two unit tests in a clean worktree of the merged PR's head and reads the budget test's
  source. Scenarios 2 and 3 run `TestBudgetStoreAppend` at commit C in the WSL distribution `Ubuntu-24.04`, on a
  store that delays every tenth append and with a full `/dev/shm`, and hold the budget lines and the exit code to
  the figures the run printed. Scenario 4 checks C against git and the PR's *Append budget repair (P-235)* block;
  only it needs a signed-in `gh`. All need a full-history clone, and fail, never skip, without what they need. The
  suite uses `mcr`'s command runner, `gh` reads and step trace. `TestSab*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_store_append_budget_test_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/sab/gate-run.txt` records Forge's gate, the same test with `./...` from `src/harness` and no `-v`
  or `-timeout`, with the SHA-256 of both files, its output, elapsed time and exit code.
- `evidence_record_repair_recovery_store_open_budget_test_repair_on_main` (prefix `sob`) proves Stage 22.6
  (P-244): the store's open budget test excuses an open p95 over its budget only when a slow disk explains it.
  Scenario 1 runs the rule's unit test in a clean worktree of the merged PR's head and holds its cases in the budget
  test's source to P-244 (2)'s table. Scenario 2 runs `TestBudgetStoreAppend` at commit C in the WSL distribution
  `Ubuntu-24.04`, on a store that delays every tenth new store by 400 ms. Scenario 3 checks C against git and the PR's
  *Open budget repair (P-244)* block; only it needs a signed-in `gh`. All need a full-history clone, and fail, never
  skip, without what they need. The suite uses `mcr`'s command runner, `gh` reads and step trace, and `sab`'s readers
  and WSL scripts. `TestSob*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_store_open_budget_test_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  `testdata/sob/gate-run.txt` records Forge's gate, the same test with `./...` from `src/harness` and no `-v`
  or `-timeout`, with the SHA-256 of both files, its output, elapsed time and exit code.
- `evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main` (prefix `kst`) proves Stage 22.9
  (P-252): `TestReleaseKeychainKeyNeverReachesAShellChild` says why it failed, reports a leak whatever else fails, and
  prints no key and no dump content. Scenarios 1 to 4 run the test in a clean worktree of the merged PR's head with
  a changed copy put in by `-overlay`, and hold its error lines, their order and P-252 (9)'s class to what the
  copy did. Scenario 5 runs the unchanged test three times and compares its parsed source with the merge base's.
  Scenarios 6 and 7 read merged #992's *Keychain test (P-252)* block with `gh`, and fail without it. They judge the
  result that block reports, one launch of 60 passes, and refuse any other. All need a full-history clone and fetch
  `origin/main`; the test needs `pwsh` on Windows and `bash` elsewhere. The suite uses `mcr`'s command runner, `gh`
  reads and step trace, `pts`'s worktree and `tcr`'s overlay. `TestKst*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #992 under *Filtered e2e command (P-195)*.
- `evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main` (prefix `osg`) proves Stage 22.11
  (P-254): the OAR stub starts its agent through `internal/world/subprocess/sametree`, and the optional feature guide
  has its `x.ralph` row. Scenarios 1 and 2 run P-254 (3)'s (r1) to (r4) and the `ui/msg` tests in a clean worktree of the
  merged PR's head, and run the test of `Reexec`'s refusals on four overlays of `sametree.go`, which it must fail.
  Scenario 3 checks commit C against git and #996's *Spawn and guide repair (P-254)* block, whose quoted runs the same
  judges read; only it needs a signed-in `gh`, and it fails without one. It wants a reason for every replaced commit: a
  quoted failure, or an entry by P-255 for one that a review had replaced before any proof ran on it, whose file and
  ancestry it checks in git. #996 has one of the second kind, `16f847ca`. All need a full-history clone; scenario 3
  fetches `origin/main`. The suite uses `mcr`'s command runner, `gh` reads and step trace, `pts`'s worktree, `tcr`'s
  overlay and `sab`'s readers. `TestOsg*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in a comment on #996, which its body names, under *Filtered e2e command (P-195)*.
- `evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main` (prefix `bsl`) proves Stage
  22.12 (P-257): `TestDeafBrowserIsStopped` tries again with one minute when its browser did not start within five
  seconds, and the sandbox component test runs with one-minute limits. Scenarios 1 to 3 run P-257 (2)'s commands in a
  clean worktree of merged #1001's head, on the Windows lane host only; elsewhere they fail. Scenario 1 delays the
  browser by 20 s, in the merge base's test and in the head's. Scenario 2 takes the stop out of `Open`, wants both
  processes and the profile named, and checks by pid and start that neither still runs; one that does is stopped when
  the suite ends. Scenario 4 checks the change against git and #1001's *Start limit repair (P-257)* block, whose quoted
  runs the same judges read; only it needs a signed-in `gh`. All need a full-history clone; scenarios 1 and 4 fetch
  `origin/main`. No real browser runs. The suite uses `mcr`'s command runner, `gh` reads and step trace, `pts`'s
  worktree and `tcr`'s overlay. `TestBsl*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1001 under *Filtered e2e command (P-195)*.
- `evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main` (prefix `ctc`) proves Stage 22.15
  (P-261): each of the two programs `TestThreeConcurrentStreams` starts at the same moment has a coverage directory of
  its own. Scenarios 1 and 2 make P-261 (3)'s 100-repeat coverage run at merged #1010's head, on the Windows lane host and
  in its WSL distribution, and count the passes and the files left in `GOCOVERDIR`; scenario 2 also runs the package's
  tests. A missing host fails. Scenario 3 reads the squash commit against its parent: without the helper and its uses
  the test file must be the one before the repair. Scenario 4 holds #1010's *Concurrent child coverage repair (P-261)*
  block to git; only it needs a signed-in `gh`. All need a full-history clone; scenarios 3 and 4 fetch `origin/main`. No
  real ssh host is used. The suite uses `mcr`'s command runner, `gh` reads and step trace, `pts`'s worktree, `sab`'s WSL
  checkout and `osg`'s run judge. `TestCtc*` hold the negative cases. The suite takes two to six minutes, more on a busy machine:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1010 under *Filtered e2e command (P-195)*.
- `evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main` (prefix `ssl`) proves Stage 22.14 (P-260):
  the tests in ten files start their sandbox stages with one-minute limits. Scenarios 1 and 4 run P-260 (2)'s (s3) on
  the Windows lane host and (s4) in its WSL distribution, each live and word for word at merged #1011's head and at its
  merge base, with an overlay that starts every stage 8 s late: the merge base must fail and the head must pass.
  Scenario 2 reads the change in git, and scenario 3 checks #1011's *Sandbox start limit repair (P-260)* block, whose
  quoted runs the same judges read; only it needs a signed-in `gh`. All need a full-history clone and fetch
  `origin/main`. (s4) takes 560 s at the head, nearly all of it the overlay's sleeps, so it starts with scenario 1 and
  scenario 4 waits for it. The suite then ends within go test's default ten minutes, but with seconds to spare, so
  **keep `-timeout 30m`** (P-195 (7)). A run filtered to one scenario runs only that one. The suite uses `mcr`'s `gh`
  reads and step trace, `pts`'s worktree and `tcr`'s overlay and go runner. `TestSsl*` hold the negative cases. Its
  evaluator asked for the run over `./...` (P-209 (7)):
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main$' ./...`.
  Its output is not committed (P-195 (3)): *Filtered e2e command (P-195)* in the body of #1011 names the evidence
  comment that quotes it. A second comment, named there too, quotes the same command without `-timeout 30m`, which its
  evaluator asked for.
- `evidence_record_repair_recovery_test_signing_thumbprint_mask_on_main` (prefix `ttm`) proves Stage 22.8 (P-252 (7),
  P-257, P-260): `harness-testsign.yml` masks the test certificate's thumbprint on the line before it is written.
  Scenario 1 reads merged #993's change in git and parses the workflow. Scenario 2 finds the signing run through #993's
  *Dispatches* table and *Thumbprint mask (P-252)* block and searches its log on GitHub; a failure names line numbers,
  never the text. GitHub deletes a run's log when its retention ends, and the scenario then fails. Scenario 3 holds #993's
  two gate blocks to git: Forge's green result is on N2, which holds the four repairs, and N's red one stands. Scenarios
  2 and 3 need a signed-in `gh` and fail without one. All need a full-history clone and fetch `origin/main`. The suite
  starts no signing run and no gate. It uses `mcr`'s command runner, `gh` reads and step trace. `TestTtm*` hold the
  negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_test_signing_thumbprint_mask_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #993 under *Filtered e2e command (P-195)*.
- `evidence_record_repair_recovery_updater_post_merge_evidence_on_main` (prefix `upe`) proves Stage 22.10 (P-252,
  P-264): the evidence that #906 left open when it merged. It takes D, W and the run id from merged #1020's blocks.
  Scenario 1 holds the signed run, its log and the *Dispatches* table to git and GitHub; a failure names the log's line
  numbers, never the text. Scenario 2 reads the change in git, compares the record with the run's artifact and runs the
  `records` check in a clean checkout of the PR's head. Scenario 3 judges the *Runs on D* and *Gate check after the
  merge* blocks: the gate run on the merged code failed and P-264 settles it, so calling it passed is refused. Both
  commands on D exited 0; the rules of P-252 (8) and (9) for a failure there are proven by `TestUpe*` on drafts alone,
  as are those for a superseded review, because #1020 has neither. Scenario 4 judges the reviewer agent's review and the
  block that links it. All need a signed-in `gh`, a full-history clone and
  a fetch of `origin/main`, and fail without them. GitHub deletes a run's log and artifact when their retention ends
  (the artifact on 2027-03-29), and scenarios 1 and 2 then fail. The suite starts no signing run and no gate. It uses
  `mcr`'s command runner, `gh` reads and step trace, and `ttm`'s block and log judges. `TestUpe*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_updater_post_merge_evidence_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1020 under *Filtered e2e command (P-195)*, which the suite leaves out of what it judges.
- `evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main` (prefix `pnf`) proves Stage 22.16
  (P-266, P-267, P-270, P-271): the reload prompt, the sign-in notice, the feedback dialog, the prompt helper and the browser lane's
  split. Merged #1026's head X is also its proof commit C: the review fix `54f930e5` changed `src/harness` after the
  first C, so the whole proof was made again on X, and only this stage's e2e commits may follow C. Scenarios 4 to 8
  run the stage's browser tests at X, scenario 4 and 5's in Chrome on the Windows lane host and in its WSL
  distribution. A step that says what a test finds reads that check in the source of the test that ran. Scenario 1 judges
  both `lane.json` files of the lane run on C, scenario 2 #1026's *Page repairs (P-266)* block; both need a signed-in `gh`
  and fail once GitHub drops the artifacts (2027-03-29). A run that failed only because Chrome did not start within its
  10 s is made again, at most three times in all, and each attempt is printed; any other failure stands. All runs end
  120 s before the test's deadline, like the other suites'. **Keep `-timeout 30m`** (P-195 (7)): the runs of all scenarios
  then go one after another. Under go test's default 10 minutes they overlap in three rows. The
  suite holds itself to the lane's first 16 cores, the fast ones of the lane machine: the prompt run then took 263 s, and
  480 s without. On a loaded machine Chrome can still start too late or a run be cut off, and the suite fails.
  **Scenario 9 runs at R270, not at X** (P-270 (6)): R270 is the squash commit of Stage 22.19, which the suite looks up with
  `gh` by that stage's branch. At X `TestLaneOpenInAndCreatePlugin` has a race: it finds `#session-panel-toggle` and clicks
  it in a later call, and the redraw of `#shell-header` after a connect can replace it in between (`Could not find node with
  given id`). The suite refuses a test that still opens the panel that way. It also reads the *Lane click repair (P-270)* block
  of Stage 22.19's PR. It is #1034. When R270 cannot be read, scenarios 2 and 9 fail with `fail (dependency: R270)`; they never skip.
  Scenario 3 judges the independent review of the merged sign-in files, which a reviewer agent posted on #1026 (P-271); the
  suite reads it and never writes one.
  A run filtered to one scenario starts only what that one needs. `TestPnf*` hold
  the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in the
  body of #1026 under *Filtered e2e command (P-195)*.
- `external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal`
  (prefix `pcg`) proves Stage 5.10 (DH-S-52, P-213, P-214). The sign-out scenarios run `mcp.fleet`, the
  connections page's routes and a stored session in process, on the kit's stub MCP servers and fake issuer.
  The two attach scenarios run `dsh web` of the checkout on a scratch home in Chrome, with a stand-in model on
  loopback that makes the call a step names. The signed-in Claude Code runs only when
  `DSH_SCENARIO_CLAUDE_CODE_MODEL` names its model (Linux only); else the sealed record of the stage's live
  rehearsal (`evidence/runs/DH-S-52-guarded-wsl-4eb7e26.txt`) is the evidence for that route. *Hosted
  MCP authorisation created and revoked* (`@hosted`) runs `DH-E-CONNECT-3` and `DH-E-UISET-5`, and only when
  `DSH_HOSTED_OAUTH_MCP_URL` is set, with the inputs those tests name and a person who approves at the service
  (use `-timeout 90m`). While it is unset that scenario is **dropped, not passed** (P-6, P-214 (11)): it is not
  among the results, and *Hosted MCP authorisation: dropped, driver checked on the stub* runs
  `TestHostedAccountDriver` in its place, which is no pass of either row. The suite needs Chrome, a
  signed-in `gh`, network access and a full-history clone, and fails without them. Chrome's preflight runs once per suite, in a process of its own, before any host
  starts. The stage's own pull request must hold the *Security review after the merge
  (P-214)* block; before it exists, the block is read from the description it is to have,
  `.forge/pr-description.md` (git-ignored). `TestPcg*` holds the cases that block must refuse:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal$' ./test/e2e/harness-DSH-M5/`.
- `worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup` (prefix `wte`) proves
  Stage 7.1: the real `x.worktree.service` over the lane Git and scratch repositories. The kill row runs the
  real `dsh` with a scripted model and a small Git built at run time that stops before the checkout, so
  the kill always lands between the branch creation and the checkout. The P-224 row reads the stage's
  latest *No-lane proof (P-224)* block from its pull request, so it needs the network and an authenticated
  `gh` (`fail (preflight: service:github-test-repo)` without them), and it judges the block against the packages, pins
  and commits it reads from Git. A code commit after the H that block names makes the row fail until the proof is
  run again. #953 has merged, so the row now wants the block *No-lane proof (P-224), after the merge* (P-231, P-232):
  it fetches H from that block's Git bundle into a temporary repository, never into the checkout, and fails when H
  changes more than test files, or when those files are not the ones of this worktree (of this stage's e2e PR, once
  it has one). It fetches nothing into the checkout, which must have its full history and hold `origin/main`, the head
  of #953, its squash commit (on `main`) and the current head of the e2e PR, #961; without one of them the row stops
  with `fail (preflight: service:repo-files)`. A squash merge leaves neither PR's head on `main`, so run this first, and
  again after a push to #961: `git fetch origin main refs/pull/953/head refs/pull/961/head`.
  `TestWte*` holds the cases it must refuse. The suite uses the `mapc` suite's
  scenario TB and the `mcr` suite's step trace and command runner. It takes 1 to 2 minutes, and nearly
  10 on a machine that also runs a lane, so keep the `-timeout`:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 20m -tags e2e -run '^TestE2E_worktrees_and_code_host_status_worktree_enter_exit_and_owned_cleanup$' ./test/e2e/harness-DSH-M5/`.
  `testdata/wte/gate-run.txt` records Forge's gate on Windows, the same test with `./...` from `src/harness` and no `-v`
  or `-timeout`, with its output, exit code, time and the SHA-256 of both files, and then a `-v` run of the suite.
- `worktrees_and_code_host_status_isolated_worktree_child` (prefix `iwc`) proves Stage 7.2 (P-242). Three rows run
  the real `dsh` (`testhook` build) with one scripted model for the parent and one for its child, and a delegation
  target with `isolation: worktree`: the child's edit stays in its own checkout, a cancelled child leaves the user's
  tree as it was, and a workspace outside Git refuses the delegation before a child starts. They need Git only
  (`fail (preflight: git)` without it). The other two read merged #972 with `gh`
  (`fail (preflight: service:github-test-repo)` without it) and Git: its last *No-lane proof (P-242)* block, and the
  lane files its last commits did not add. The block #972 merged with names `a87c00a5` and is stale: `dc6db764`, the
  merged head, changed subagent code after it, and the row fails on such a commit. P-242 (5) asks for a later block,
  *after the merge*, with *Tests* and *Coverage* on `dc6db764` from Windows and WSL, and the row passes only with that
  block. The judge takes Windows either from the committed `fe0d75e8` record, for H `a87c00a5` alone, or from runs on H.
  It takes tests set aside in *Tests* or in *Coverage*, each by its own entries, and fallback runs with their exit
  code and both counts, as P-242 (4) allows. `TestIwc*` holds the proofs it takes and those it refuses. The
  checkout must have its full history, `origin/main` and the head of #972, which a squash merge leaves off `main`, so
  run this first: `git fetch origin main refs/pull/972/head`. The suite uses the `wte` suite's Git, process and judge
  helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 20m -tags e2e -run '^TestE2E_worktrees_and_code_host_status_isolated_worktree_child$' ./test/e2e/harness-DSH-M5/`.
  `testdata/iwc/gate-run.txt` records Forge's command on Windows, the same test with `./...` from `src/harness` and no
  `-v` or `-timeout`, with its output, exit code, time and the SHA-256 of both files, and then a `-v` run of the suite.
- `worktrees_and_code_host_status_forge_registry_providers_and_bindings` (prefix `frp`) proves Stage 7.3 (P-245).
  Three rows compose the forge registry, both providers and the bindings service over a temp home store in the
  test's process, since no bundle has them until Stage 7.4, with `stubforge`'s `gh` and `glab` first on `PATH`: a
  status read that gives `gh` none of the credentials in the environment and reads none itself (by the secret store's
  lookups, Go's log of environment reads in a second process, and `x/forge`'s source), the output cap with the child
  gone, and a
  binding that a second host reads after resume and fork. The other three read merged #948 with `gh`
  (`fail (preflight: service:github-test-repo)` without it) and Git. The block #948 merged with names `238ca36f` and
  is stale: `50137b7d` to `19a4faa1` changed Go files after it, `x/forge/bind` among them. P-245 (5) asks for a later
  block, *after the merge*, with *Tests*, *Coverage* and the `modules` gate test on the merged head `9c992b81`, and
  the suite reads only a block with that `##` heading. It uses the `iwc` suite's judges, after `frpSettle`
  has checked and taken out the Windows tests that Defender blocked (P-245 (4)). A block shows one with a row
  `| Tests, run 3 | <package>: <Test> | <first failure line> | 1116 | <event time> | <program> |` under
  `### Windows`, and a package's own run with a row ``| Own `<package>`, run 1 | <start> | <end> | <exit> | <command> |``
  and its quoted output; `TestFrpABlockedTestIsJudgedByP245` has samples. `TestFrp*` holds what this suite's own judges take and refuse. The checkout must have its full
  history, `origin/main` and the head of #948, which a squash merge leaves off `main`, so run this first:
  `git fetch origin main refs/pull/948/head`. The suite also uses the `wte`, `mcr` and `mapc` suites' helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 20m -tags e2e -run '^TestE2E_worktrees_and_code_host_status_forge_registry_providers_and_bindings$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` and `-timeout 30m` (P-209 (7)). Its output is not committed
  (P-195 (3)): it is quoted in the body of #948 under *Filtered e2e command (P-195)*.
- `worktrees_and_code_host_status_forge_status_panel` (prefix `fsp`) proves Stage 7.4 (P-259). Six rows mount
  `x/forge/ui` in the test's process over the host's route pipeline, a store on disk and `stubforge`'s `gh` and `glab`
  or a provider that counts its reads, and check answers, the session's log and the drawn panel. Each row but
  *Panel render* also runs the plan's named test and wants its PASS line. The mounted panel's `refreshThrottle` is an
  hour, so a slow machine ends no period between two presses; `TestRefreshReadsThroughTheThrottle` has the shipped
  10 s. *A peer with a grant* passes the host's access rules, so only the panel's own owner check can refuse it.
  The Chrome row runs `TestLaneForgePanelUpdatesWithoutReload` here, so it needs Chrome (`DSH_BROWSER`, or the
  installed one). A run whose only failure is `browser/start-timeout` is made again, at most three times in all, each
  printed (as P-89 has it for the lane). No row runs a real `gh` or `glab`, needs a token or asks GitHub. For the two
  hosted lanes, `testdata/fsp/` holds the artifacts of browser run 52449537594, as downloaded, and `run.json`, what
  GitHub's API recorded of the run. The row wants the run, the head and each archive's SHA-256 to match that record
  before it reads a `lane.json`. #1015's head `7d72af93` and its squash commit `1c7db67ba` have the same tree. Until the
  artifacts expire on 2027-03-29, `gh api repos/smartpcr/agent-plugin/actions/runs/52449537594/artifacts` shows the same
  digests. The row judges that test only: the run's Windows job is red for `TestLaneAttentionOverlappingDeliveryNotifiesOnce`,
  `TestLaneOpenInAndCreatePlugin` and `TestLaneTerminalSurvivesReload`. `TestFsp*` holds what the suite's judges refuse. The suite
  uses the `wte`, `mcr`, `mapc`, `ldr` and `blr` suites' helpers and takes 2 to 6 minutes:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 20m -tags e2e -run '^TestE2E_worktrees_and_code_host_status_forge_status_panel$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` and `-timeout 30m` (P-209 (7)). Its output is not committed
  (P-195 (3)): it is quoted in the body of #1015 under *Filtered e2e command (P-195)*.
- `hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects` (prefix `hrd`)
  proves Stage 8.1: `x.hooks` over the real tools, driver and session log, with Claude Code hook files whose
  hooks are real `stubhook` processes and a scripted model. The hung-hook rows wait out the product's own 2 s
  limit. The confinement row runs on the host's own backend and fails when there is none that governs file
  writes: on WSL it must be bubblewrap (install `bwrap`), on Windows it is the restricted token under a
  read-only session. Every lane also checks the bwrap argv, and that a host without a backend reports
  unconfined and refuses the confined hook. It needs bash (Git's on Windows) and no network, and uses the
  `mapc` suite's scenario TB and the `mcr` suite's step trace:
  `GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects$' ./test/e2e/harness-DSH-M5/`.
  `testdata/hrd/gate-run.txt` is a whole run of the `./...` form of that command on commit `b8090b06`, with its time and
  the SHA-256 of both files. It ran on Windows, so its confinement row passed on the restricted token and
  proves nothing of bubblewrap. `testdata/hrd/gate-run-wsl.txt` is the command above on the WSL lane, on
  commit `39e42c42` with the same two files: `backend bwrap`, and the held hook's write refused with
  `read-only file system`.
- `hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress` (prefix `wgi`)
  proves Stage 8.3: the `web` profile with the shipped `x.webhook.yml` bundle, turned on by an operator layer,
  receives `webhooksender`'s deliveries on its dedicated loopback listener. A malformed body with a wrong or
  missing signature gets 401; the same body rightly signed gets 400, which shows the 401 came before the parse.
  The one session and the one `webhook.deliveries` row are read from the temp home's SQLite file after the
  host stops. The HMAC secret is generated per scenario; `DSH_WEBHOOK_SECRET` is never read. It needs no
  network and no external program, and uses the `mapc` suite's scenario TB and the `mcr` suite's step trace:
  `GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_webhook_runtime_and_github_ingress$' ./test/e2e/harness-DSH-M5/`.
  `testdata/wgi/gate-run.txt` records Forge's gate on Windows, the same test with `./...` from `src/harness` and
  no `-v`, with the SHA-256 of both files, its output, elapsed time and exit code, then a `-v` run of this
  package for the step trace.
- `hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools` (prefix `att`) proves Stage 8.5
  (P-248). Three rows boot the `web` profile in the test's process with the shipped `x.termtools.yml` turned on by
  an operator layer, and a scripted model calls the tools. The shell is the host's own, on ConPTY or `/dev/ptmx`,
  and runs unconfined under the shipped `danger-full-access` preset; the test looks for its process after the
  close. The person is a signed-in client on the browser's terminal socket. The other two rows read merged #943 with
  `gh` (`fail (preflight: service:github-test-repo)` without it) and Git: its last *WSL proof without a lane (P-248)*
  block, and the three Windows lane files. The block #943 merged with names `6c6435d8` and is stale: product code
  changed after it, so P-248 (5) asks for a later block, *after the merge*, with *Tests*, *Coverage* and *Pins* on
  the merged head `46fac336` from both hosts. Every *Pins* run has its
  own numbered row with its failing tests and any `-skip`, and a failed one is quoted: P-248 (3) lets a run skip only
  the tests that failed in the third. `TestAtt*` holds the proofs the judge takes and those it refuses. The
  checkout must have its full history, `origin/main` and the head of #943, which a squash merge leaves off `main`,
  so run this first: `git fetch origin main refs/pull/943/head`. The suite uses the `iwc`, `wte`, `mcr`, `mapc` and
  `ttc` suites' helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 20m -tags e2e -run '^TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools$' ./test/e2e/harness-DSH-M5/`.
  `testdata/att/gate-run.txt` records Forge's command on Windows, the same test with `./...` from `src/harness` and no
  `-v` or `-timeout`, with its output, exit code, time and the SHA-256 of both files, and then a `-v` run of the suite.
- `hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review` (prefix `atr`) proves Stage 8.2
  (P-236, P-240). Two rows boot the `web` profile in the test's process with the shipped `x.autoreview.yml` turned on
  by an operator layer, switch a session to the preset `auto`, and have a scripted model call a probe tool. The log
  has `tool/call` before any review, so the tool's start is the start of its body, where the probe reads the log. A
  failed review is a transport error on the review's own model request. The third row checks out the stage's final
  evidence commit E, `89b24976`, and runs `TestKillMidCreateIsRepairable` on it under two `-overlay` files at once: a
  sandbox that starts 6 s late passes, and the same with the old test fails. It takes about 4 minutes. The last two
  read merged #942 with `gh` (`fail (preflight: service:github-test-repo)` without it) and Git: its *Lanes*, *Other
  failures seen (P-194)* and *Lock refusals (P-64)* blocks, and the lane files at its head. `TestAtr*` holds the
  blocks the judges take and those they refuse. The checkout must have its full history, `origin/main` and the head
  of #942, which a squash merge leaves off `main`, so run this first:
  `git fetch origin main refs/pull/942/head`. The suite uses the `att`, `ttc`,
  `iwc`, `wte`, `hrd`, `bwj`, `mcr` and `mapc` suites' helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_automatic_tool_call_review$' ./test/e2e/harness-DSH-M5/`.
  `testdata/atr/gate-run.txt` records Forge's command on Windows, the same test with `./...` from `src/harness` and no
  `-v` or `-timeout`, with its output, exit code, time and the SHA-256 of both files, and then a `-v` run of the suite.
- `live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles` (prefix
  `wct`) proves Stage 10.3. Eight rows run in the test's process or start the built `dsh`: the title events, the
  feature guide on a booted `web` profile, its two skill snapshots, `Xmisc4Offers`, the owner's commands through
  `cli.Main`, the plugins page over a temp home, and a stock headless run against a loopback translation endpoint.
  The composed goldens are checked by their own tests, and those at the head of #909 are compared with those at its
  merge base with `origin/main`, two fixed commits, so a later change of a golden does not fail the row. The
  Chrome row reads the `lane.json` artifacts of the `harness-browser-lane` run on the head of #909, `51d44e6e`, with `gh`; GitHub keeps them for 90 days. The four rows
  on E run in a worktree of the stage's final evidence commit, `ab812c66`, with `-overlay` files for the slow stub
  browser and the late and missing cancel. The worktree is always at `dsh-e2e-wct/wt` in the user's cache folder,
  locked and removed after the run, so that go's build cache serves the next run. The last row runs the gate module's
  index check (`DSH_GATE_SELF=1`), which vets the whole module; a whole run starts it at the first row on E, beside
  the others. Start the whole suite in the background. No row covers the plan's
  *Lane runs* bullet: no lane has run on E. `TestWct*` holds what the judges take and refuse. The checkout must have
  its full history, `origin/main` and the head of #909, which a squash merge leaves off `main`, so run this first:
  `git fetch origin main refs/pull/909/head`. The suite uses the `att`, `ttc`, `wte`, `hrd`, `mcr`, `mapc`, `blr`,
  `csu` and `pts` suites' helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles$' ./test/e2e/harness-DSH-M5/`.
  `testdata/wct/gate-run.txt` records Forge's command (`go test -count=1 -tags e2e -run '^TestE2E_<name>$' ./...` in
  `src/harness`) on Windows, with go test's default 10-minute limit: exit 0 in 745.3 s, 248.1 s of it in this package.
  It holds the SHA-256 of both files and the output.
- `hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner` (Stage 8.4), prefix `olr`.
  Both rows boot `dsh web` in process with a scripted model that calls the tool as a person asked. The first turns
  the shipped `x.ralph` bundle on with 3 rounds and a scripted `subagent.Runner`, and reads what each child was
  given: a new session, the objective and the last report, and none of the conversation. The second runs `x/oar`
  with `testkit/oarstub` in place of Node: this test binary plays the stub when `OARSTUB_SCRIPT` is set, before
  the package's `TestMain`. The shipped `x.oar` component has no clock setting, so a test item mounts the same
  runner on `testkit/clock`; the instance sets no `maxDuration`, so the 1 h cap itself ends the run. The suite
  needs no network, Git or secret, and uses the `att`, `ttc`, `wte`, `hrd`, `mcr` and `mapc` suites' helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #987 under *Filtered e2e command (P-195)*.
- `senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main` (Stage 3.13), prefix `glp`. The stage
  claims no lane proof (P-258), and no row starts a lane. The rows judge its evidence: the body, edit history and
  comments of #752 read live with `gh`, the lane files under `docs/stories/harness-DSH-M1/evidence/runs/`, and the
  diffs of the squash commits `3c1706b6` and `23bb9fd1`. Three rows run code. The loader row runs 36 copies of the
  `-race` test binary, 12 at a time, so on Windows the suite puts the folder of `gcc` first on `PATH` (P-251 (1)). The
  failures row runs the three repaired tests three times each in a clean worktree of `origin/main`, which takes two to
  four minutes. The lock row runs `lanediag --check`, built from `origin/main`, which must hold Stage 22.13's
  repair of the seal of `win-c9a00a2-20261225T1255Z.txt` (P-258 (4), merged as #1006). The loader row runs tests with 5 s
  deadlines of their own; it failed once with "did not finish within 5s" while other lanes ran on the host.
  `TestGlp*` hold what the judges take and refuse, on made-up records: a failure is answered only as its alone runs
  bear out, a pending budget only by its p95 lines, a report counts as moved only whole and unchanged, each refusal
  counts by its disposition, a record has only the final mark of its own row, a repair needs an entry with its files and
  its reason, a `gatetest-` log needs P-52's exact command and the verdict its lines bear out, an alone run needs its
  entry in the block P-78 allows for it, `lanediag --check` may print no line but the expected ones, and the P-254
  outcome line, its updates applied in order, must agree with the alone runs.
  No live evidence reaches the `R254 needed` branch of the last P-254 row; only
  `TestGlpARunLeftStandingAfterR254IsRefused` covers it, and in part. The checkout must have its full
  history, `origin/main` and the head of #752, so run this first: `git fetch origin main refs/pull/752/head`. The
  suite uses the `mcr`, `pts` and `sab` suites' helpers:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)).
- `live_sharing_translation_and_remaining_ui_image_viewer_file_drag_restart_preview_and_six_languages` (Stage
  10.4, prefix `ivl`). `_test.go` holds the product scenarios: the restart preview and apply over a temp home with
  load-counting probes, the refused fields, the revision, the catalogue key snapshots, the language match, and the
  image viewer and file drag in Chrome. `_stage_record_test.go` holds the record of the merged #907: P-206's
  security review and policy check at the completion head and at the squash commit, the snapshots after the final
  evidence commit (P-221), P-228's and P-229's browser start tests on an old and a new commit, the chain of H
  (P-247), the proof runs (P-256) and the gates (P-262, P-263). The scenarios after the merge read this stage's own pull
  request on GitHub, its *Security review after the merge (P-206)* block, its `Late gates (P-262)` line and the
  replacing review, so they fail while it does not exist. Commits after the completion head are Forge's review crew's
  and are judged apart (P-202 (12)). The suite needs `gh` signed in, the hosted image's Chrome and the full history:
  run `git fetch origin main refs/pull/907/head` first. The policy check runs `TestWebappShellGolden` in worktrees of
  its own, one after another, which is most of the suite's time (P-206 (5)). It fits go test's default timeout:
  `GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^TestE2E_live_sharing_translation_and_remaining_ui_image_viewer_file_drag_restart_preview_and_six_languages$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` and `-timeout 30m` (P-209 (7)). Its output is not committed
  (P-195 (3)): it is quoted in the body of #1017 under *Filtered e2e command (P-195)*.
- `senders_uploads_importer_and_updater_updater_and_page_update_status` (Stage 3.6), prefix `ups`. The key, feed,
  install, signing-preflight, public-build and sender rows use this checkout: `dsh` built by `testkit/dshbin`,
  `testkit/updatefeed`, and `update.Install` and `update.NewComponent` called directly. The process rows run the
  product's own tests by name on the Windows host and in WSL (`Ubuntu-24.04`). The openpath, `dsh_testsign` and
  `win.ps1 -TestSign` rows run in worktrees of #906's commits; the last runs only the script's two refusals, which
  start no lane, and needs `DSH_TEST_SIGN_THUMBPRINT` unset. The worktree is `dsh-e2e-ups/wt` in the user's cache
  folder, so that go's build cache serves the next run. The suite removes it only when the file `owner` beside it
  says that the suite made it, and only through git; when a second suite holds it, or a folder that is not the
  suite's or that git can't remove is there, that folder stays for you to look at and a new one is used. go test's default 10-minute limit can be too short on a shared machine. The other rows read
  #906's description, comments, commits, records and test-signing runs with `git` and `gh`, after a `gh auth status`
  preflight; `..._proof_test.go` holds their judges and `..._unit_test.go` what each takes and refuses, and
  `..._evidence_test.go` and `..._evidence_unit_test.go` the same for Stage 22.10's pull request. Nine rows
  read artifacts that GitHub deletes, and fail once they are gone: the Chrome row the `lane.json` of the
  `harness-browser-lane` run on #906's head (90 days), the P-201 history row the `testsign-win` record of run
  51934227237 (2027-03-26), and seven rows that of run 52468683327, the testsign run on D (2027-03-29).
  Eight rows need the merged pull request of Stage 22.10 (P-252 (1)), which is #1020 (`f6ed8f59c`): those seven and the
  lanediag row. Four of the eight judge first what #906 shows by itself. **No row is expected to fail:** on
  2026-12-29 all 22 scenarios passed at `82674bc6b`, on the Windows host with WSL, against the merged #1020. Before the
  artifacts expire, a failure is a defect of the product, the evidence or a judge, or a fault of the host or of GitHub.
  Run this first: `git fetch origin main refs/pull/906/head refs/pull/913/head refs/pull/1020/head`: the suite reads
  the head of #1020 and doesn't fetch it. In that request's block
  *Runs on D (P-252)* the suite reads one entry for each run, in the order they ran. An entry quotes the whole
  command in one code span with its exit code beside it, or in a table row with the number in the column headed
  *Exit code* and, if the row has them, the output file and its SHA-256 in cells of their own (#1020's layout; a run with
  evidence below it is the last row of its table), and for a run alone or in WSL also `on <D's short hash>`
  (and `WSL`). A run counts as one on Windows unless its line, the line of its exit code or the nearest heading above
  it that names a host says WSL, in any case. Linux or a distribution may stand beside WSL and never in place of it: a
  run that says only that is refused, as are lines that name two hosts, another host or another commit for one run,
  and a run that names no host below a heading for both. Below it, indented, stands that run's own evidence and no other run's: a `--- FAIL:` line for each
  failed test; for a test that Defender blocked its event and failure text, with the temporary directory; for the
  keychain test its one error line, its key line, and its output file with the SHA-256. A Defender test's package
  runs alone without `-run` and passes with its `ok` line; the keychain test's pass and every pass in WSL need the
  `--- PASS:` line, and so `-v` in the command. The keychain test alone is `-run '^TestReleaseKeychainKeyNeverReachesAShellChild$'` on
  `./internal/boot/builtin/`; a run of that package counts neither as its pass nor as one of its ten runs. A result
  (`--- PASS:`, `--- FAIL:`, `--- SKIP:`) stands alone on its line, the word "skipped" stands in no other line of a
  run, and the command's line says only where it ran and how it ended. A run that skips a test proves nothing for
  it, and a pass in WSL counts only below the third blocked run alone. No failure may stand below a command that
  exits 0, under a heading or not: no result, no `FAIL` line of a package or of the whole command, no
  `exit status 1`. A package's `ok` or `FAIL` line has to fit the tests that failed in its run, give the package's
  full path (`github.com/smartpcr/agent-plugin/...`), one that the command names (with a slash at the end of its argument or without), and a duration: `(cached)` is refused,
  because the commands have `-count=1`. A heading ends no run: evidence below one is
  refused, and other text there still counts as the output of the run above it. After the runs, each settled test has one list entry that starts with its name and gives its
  owner as `owner Stage <number>` (the keychain test's is Stage 22.9). Where the keychain test failed, every other
  line of that run counts as its output, a list entry too: none may stand there, or 20 at most when the test at D
  checks its own output; in the other runs none may. Only whole lines in the forms of `upsForms` are free of that limit, results of subtests
  among them, and the entries
  after the runs may hold only the words of `upsPlainWord`. A refusal names a place and a count and never the
  text, so look the line up in the pull request. In the block *Gate check after the merge (P-252)* the suite
  reads the exit codes from the table's rows: 0 for the first command and 1 for the second, whose run P-264 settles
  and nobody calls passed. That run has the log of P-264 with its SHA-256, exactly two top-level `--- FAIL:` lines
  (`TestAckProbeJoinsTheSender` and `TestLaneQueueLapsesUnclaimedWindows`), the `FAIL` line of `tools/harness-gate`
  and so no `ok` line of it, P-264's row for each of the two tests alone, and the sentence that ends in
  `settled by P-264.` When two runs have the same D, the *Dispatches* rows decide which one counts. The suite uses
  the `wte`, `hrd`, `mcr`, `mapc`, `blr`, `sab`, `dbc`, `wct` and `pts` suites' helpers:
  `GOWORK=off go -C src/harness test -v -timeout 30m -tags e2e -run '^TestE2E_senders_uploads_importer_and_updater_updater_and_page_update_status$' ./test/e2e/harness-DSH-M5/`.
- `evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main` (prefix `lor`) proves Stage 22.19
  (P-270): both openings of the session panel in `TestLaneOpenInAndCreatePlugin`, and the board's turn-on press, are one
  wait each that no redraw can part. Scenario 1 runs the repaired tests in a clean worktree of merged #1034's head, ten
  times per site, while an overlay redraws `#shell-header` through `htmx.swap`; it needs the Windows lane machine with
  Chrome and Go 1.27.5 and fails elsewhere. The probe is `testdata/lor/forced_probe.txt`, byte for byte the one the PR
  quotes. Scenarios 2 to 4 check git and #1034's *Lane click repair (P-270)* block: the audit's verdicts by the plan's
  rule, no weakened check, and the quoted sessions, which the same judges read as scenario 1's. Scenarios 2 and 4 need a
  signed-in `gh`; all need a full-history clone, and 2 to 4 fetch `origin/main`. The suite uses `mcr`'s command runner,
  `gh` reads and step trace, `pts`'s worktree and `tcr`'s source reader. `TestLor*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1034 under *Filtered e2e command (P-195)*.
- `browser_use_computer_use_and_voice_speech_transcription_and_dictation` (prefix `spd`) proves Stage 6.5: speech
  transcription, dictation in the page, and the evidence its pull request #913 merged with. The product scenarios run
  the real routes, providers and `speechstub`; three of them drive the composer and voice islands in Chrome with the
  fake media device. In the stale one the draft moves to revision 5 without its text differing from the one recorded
  over, so only the island's own revision check can hold the transcript back, and a watch on the prompt route shows
  that nothing is sent, then sees the test's own press of Send. The evidence scenarios read git and #913 with a
  signed-in `gh` and rerun the plan's commands in clean worktrees; the dictation one also needs the lane's WSL
  distribution. All need Chrome, the Windows lane machine and a full-history clone, and fail elsewhere rather than
  skip. The lane record scenarios judge #913's own committed records, launcher logs and evidence comments (P-237,
  P-241, P-275) and run no lane: each launch's heading is held to its ticket, its checkout and the command its filed
  log gives. The merge commit is GitHub's own answer, and the block on it counts only in the evidence comment its
  pointer line names. The suite redacts the launch tokens in the output and errors of the commands it runs, keeps a copy of
  what it prints, and fails when that still holds one, or when #913's description or any of its comments, reviews or
  inline review comments holds one of the redacted files' tokens. `TestSpeechEvidenceJudgesRefuse` holds the evidence judges'
  negative cases; `TestSpeechOutputIsKept` and `TestSpeechStepErrorsHoldNoToken` check the copy and the errors. The recorded run is this command, with `DSH_BROWSER` set to the installed Chrome (P-209 (7)):
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_browser_use_computer_use_and_voice_speech_transcription_and_dictation$' ./...`.
  Its output is not committed (P-195 (3)): it is quoted in an evidence comment on #913, under *Filtered e2e command
  (P-195)*. For this suite alone, put `./test/e2e/harness-DSH-M5/` in place of `./...`.
- `rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main` (prefix `soc`) proves Stage 23.5
  (P-278): the `spd` row that reads its own output finds its title at the start of that output too, so it passes when
  it runs alone. Scenario 1 judges the two runs of that row quoted in #1049's *Speech suite output check (P-278)*
  block and holds the block to git. It never runs the row, and checks that this suite started only `git` and `gh`.
  Scenario 2 runs `TestSpeechOwnTitleIsFound` in this process and needs no service. Scenario 3 reads the change in git
  and holds comment 8219345545 on #913 to the block. Scenarios 1 and 3 need a signed-in `gh` and a full-history clone,
  fetch `origin/main`, and fail elsewhere rather than skip. The suite uses `mcr`'s command runner, `gh` reads and step
  trace, `spd`'s output copy and `tcr`'s source reader. `TestSoc*` hold the negative cases. It takes about ten seconds:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1049 under *Filtered e2e command (P-195)*.
- `rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main` (prefix `bcw`) proves Stage 23.4
  (P-278): `dshbin`'s clean-up waits for a `dsh.exe` that Windows releases late. Scenario 1 holds that file open under
  its own `t.TempDir()`, so it needs Windows, and runs the package's own two clean-up tests with `-race`, so it needs
  cgo. Scenario 2 reads the change in git. Scenario 3 holds #1050's *Built program clean-up (P-278)* block to git and
  does not make the ten catalogue runs again. Scenarios 2 and 3 need a full-history clone and fetch `origin/main`;
  scenario 3 also needs a signed-in `gh`. All fail elsewhere rather than skip. `TestBcw*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1050 under *Filtered e2e command (P-195)*.
- `rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main` (prefix `ept`) proves Stage
  23.3 (P-277): two browser tests set the sharing endpoint and press its Save in one evaluation, so that a redraw of the
  section cannot take the field away. Scenario 1 checks out #1055's head and runs both tests ten times while an overlay
  outside it redraws the section every 10 ms, so it needs the Windows lane machine and Chrome. Scenario 2 reads the
  change in git. Scenario 3 holds #1055's *Endpoint typing repair (P-277)* block to git and to its hosted run and judges
  the quoted runs again; it does not make them again. All need a full-history clone and fetch `origin/main`; scenario 3
  also needs a signed-in `gh`. All fail elsewhere rather than skip. `testdata/ept/forced_probe.txt` is the probe of that
  block. The judge of a run is `hsc`'s. `TestEpt*` hold the negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  This is also the recorded run. Its output is not committed (P-195 (3)): it is quoted in the body of #1055 under
  *Filtered e2e command (P-195)*.
- `rehearsal_finding_repair_recovery_upload_resume_language_and_host_notice_repair_on_main` (prefix `uln`) proves
  Stage 23.1 (P-273): a confirmed upload with a masked value goes on after a kill, the owner's language follows every
  browser, and an open page keeps its host notice through a normal stop. Scenarios 1 to 6 run the product from two
  tests of this suite that a build overlay adds to `internal/cli` and `internal/session/upload`; those tests print what
  they saw and the steps judge it. Scenario 2 also builds `dsh` at the merge base B, and scenario 8 runs the stage's
  browser test there, where it must fail. Scenario 11 runs the gate through `vet` only. The browser scenarios need
  Chrome or Chromium; the last two need a signed-in `gh` and read #1052's *Rehearsal repairs (P-273)* block and its
  hosted run. A full-history clone is needed; the suite fetches `origin/main` and #1052's head. All fail elsewhere
  rather than skip. `TestUln*` hold the negative cases. It takes about 12 minutes, about 7 of them `vet`:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_rehearsal_finding_repair_recovery_upload_resume_language_and_host_notice_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  Its output is not committed (P-195 (3)): it is quoted in the body of #1052 under *Filtered e2e command (P-195)*.
- `rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main` (prefix `fdr`) proves Stage 23.6 (P-281):
  an open feedback form keeps its text, preview, running upload and result when the page header is drawn again.
  Scenario 1 runs `TestLaneFeedbackDialogSurvivesARedraw` once in this checkout, so it needs Chrome. An overlay outside
  it adds log lines only, and the suite judges what they say of the form after each redraw, of the click on Send and of
  the endpoint. Scenario 2 holds #1063's *Feedback form redraw (P-281)* block to git and to the hosted runs of its
  commit; it does not make the quoted sessions again, and needs a signed-in `gh`. Scenario 3 reads the change in git.
  Scenarios 2 and 3 need a full-history clone and fetch `origin/main`. All fail elsewhere rather than skip.
  `TestFdr*` hold the negative cases, and only they read `testdata/fdr/block.md`:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1063 under *Filtered e2e command (P-195)*.
- `rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main` (prefix `bph`) proves Stage 23.7 (P-282):
  the browser test kit finds an element that a page redrew again, and presses it once. Scenarios 1 and 2 share one run
  of `TestPressFindsANodeARedrawMoved` and `TestPressRepeatsNoOtherError` in this checkout, so they need Chrome. An
  overlay outside it adds log lines only, and the suite judges what they say of each press, its tries and what the page
  counted. Scenario 3 holds #1067's *Browser press helper (P-282)* block to git and to the hosted runs of its head; it
  does not make the quoted sessions again, and needs a signed-in `gh`. Scenario 4 reads the change in git. Scenarios 3
  and 4 need a full-history clone and fetch `origin/main`; the clean merge check needs git 2.38 or later. All fail
  elsewhere rather than skip. `TestBph*` hold the negative cases, and only they read `testdata/bph/block.md`:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is
  quoted in the body of #1067 under *Filtered e2e command (P-195)*.
- `senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal` (prefix `uig`) proves Stage 3.8. It
  runs `DH-E-STORE-3` on this machine and `DH-E-VIEW-4`, `DH-E-ELECTRONUPDATER-2` and `DH-E-WEBAPP-3` on Linux, through
  `testdata/uig/linux.sh` in a namespace of its own (from Windows, in WSL), and judges what each one logs. N and N+1 are
  built from this checkout with the committed test key. Where a service's variable (`DSH_UPSTREAM_SESSIONS_DIR`,
  `DSH_VENDOR_UPLOAD_URL`, `DSH_SECOND_BROWSER_URL`) is unset, a stand-in plays the service: a session made here, the
  recording proxy of `testdata/uig/rig`, and a Chromium at another network address. With either of the last two set,
  the suite must itself run on Linux: its scenario then runs on this host, and fails as a preflight on any other
  system. The stand-in endpoint knows one test
  account, by a token made for the run; VIEW-4's preflight is a no-op with that token, and the suite checks that the same
  no-op without it was refused. The output names each stand-in, and
  such a run gives the scenario no result: the suite checks that the committed row still reads `dropped`. The Windows
  half of `DH-E-ELECTRONUPDATER-2` is judged from its sealed record of the hosted run; it is not run again. The updater
  lanes go through `GuardedBatchState` from a program laid over `harness-gate`. The rows on the two lane records need a
  signed-in `gh` and a full-history clone. STORE-3 needs port 3080 free. All fail elsewhere rather than skip.
  `TestUig*` hold the judges' negative cases:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1061 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_workspace_session_recall` (prefix `wsr`) proves Stage 9.4 (`x/recall`, C226,
  M5-TC-38). Each scenario records its sessions in the `dsh.db` of a temp home, mounts `x.recall.tools` with its default
  configuration beside a real tool pipeline, and has a new session call `session_search` through it. Scenario 1 closes
  and reopens the store first and reads it without recall, so B is known to hold the phrase; a session of B then finds
  B's sessions with the same search. Scenario 2 also reads the second page and a page of exactly 100 matches. It needs
  no service, key or network, and takes about 4 seconds after the build:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_workspace_session_recall$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1071 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports` (prefix `ttr`) proves Stage 9.3
  (`x/timeline`, C225, M5-TC-39). Scenario 1 exports a tree from one session of a temp home, imports it into another and
  reads both back from the reopened store. Scenario 2 mounts `x.timeline.reports` on a fake clock; its scripted model
  reads the store over a second connection at the moment it is called. Scenario 3 kills a real `dsh` whose report
  request is unanswered, and holds the restarted host's turn open while it watches for a second report. Scenario 4
  drives the pure scheduler with the shipped bundle's configuration, then with its switch on. It needs no service, key
  or network:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1074 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_inspector_and_host_profiles` (prefix `ihp`) proves Stage 9.1 (`x/inspect` and
  its profile route). Scenarios 1 to 4 run the recorder and the shipped components in this process: the profile row sits
  on real listeners, one of them remote by its `publicURL`, and the access row asks every inspector route as a
  `share-viewer` and as another principal, then as the owner. Scenario 5 starts the built `dsh web` on a temporary home,
  has one turn on a keyed route to a server of the test and reads the owner's pages. Its output shows neither the key nor
  the sign-in link's token. Scenario 6 runs the plan's three commands in a clean checkout of `HEAD`, and scenario 7 the
  golden's commands in this one. Scenarios 4 and 5 also run the stage's own named tests. The suite needs no service, key
  or network, and takes about a minute and a half:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_inspector_and_host_profiles$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1073 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values` (prefix `ers`) proves
  Stage 9.2 (`x/inspect`'s event reader, `x/stats` and the trajectory's typed values). Scenarios 1, 3 and 5 import the
  committed recorded session into the SQLite store of a temporary home: the first rebuilds the `stepStats` projection
  and reads its rows from the reopened store, the third follows the log pages from the first to the last and reads the
  totals row, and the fifth renders the overview. All call the page handlers with `httptest` recorders, and the
  goldens are the ones the packages commit. Scenario 2 starts the built `dsh web` with room for two typed values, has
  one turn of three `glob` calls and reads each value as the owner, before and after a restart. The owner stops the
  host from its page (`POST /host/stop`, which answers before the stop begins), and every file of the home is read
  after each stop. Scenario 4 runs the plan's three commands in a clean checkout of the head of #1077: on `main`,
  which holds the merged pull request, its diff is empty. The suite needs no service, key or network (only a clone
  that lacks that head fetches it), and takes about a minute:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1077 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_vendor_chat_export_import` (prefix `vci`) proves Stage 9.5 (`x/chatimport`
  and `dsh import chat`, C227, M5-TC-40) with the synthetic export and the golden that `x/chatimport` commits. Scenario 1
  imports the extracted export into a temp home and reads the session rows from the reopened store; the built `dsh` then
  stores the same rows from a ZIP of it in another home. Scenario 2 imports it again, by the importer and by the command,
  and compares the session list and every event. Scenario 3 gives one entry of that ZIP a header of 300 MiB and counts
  the bytes `Plan` reads of the archive once its directory is open: none. The same ZIP with the true size is planned. It
  needs no service, key or network, never reads `DSH_VENDOR_CHAT_EXPORT`, and takes about half a minute after the build:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_vendor_chat_export_import$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1079 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle` (prefix `cif`) proves Stage 9.7 (the
  upload form of `x/chatimport` and the bundle `x.chat-import`, P-284). Scenarios 1 to 5 and 7 mount the component behind
  the real web pipeline on a loopback test server, over the SQLite store of a temporary home, and upload the synthetic
  export or a generated body; a store wrapper fails or holds an import, by a channel and not by time. What needs the
  package's own seams (the count of the handler's reads, the remove function, the handler's time, `ReadBody`) is proved by
  the owning package's named tests: this covers scenarios 6, 8, 9 (two built hosts), 11 (Chromium) and 12 (a killed built
  host). Each scenario that relies on such tests names them, and the suite runs them once per package and needs exit 0, a
  `--- PASS` of each and no skip. Through a `go test -overlay` it adds a test of its own to `x/chatimport` for scenario 6:
  a copy that is left is logged once without a title, and is gone before the next import creates its file. Scenario 10
  reads the reviews and the body of #1082 with `gh`, compares the review ids with `git patch-id
  --verbatim` and the review's time with the `started:` line of both lane records. It also needs the review of the squash
  commit that P-202 (13) asks for, because the last fix of the pull request changed reviewed files. Scenario 13 lists the
  routes of the shipped web profile and runs the built `dsh import chat`. The suite needs Chromium, and `gh` signed in for
  scenario 10; it takes about three and a half minutes:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of #1082 under *Filtered e2e command (P-195)*.
- `inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal` (prefix `cgr`) proves Stage 9.6
  (`DH-E-XINSPECT-4` and guarded batch 56.10, P-284) by running that scenario test itself on the built `dsh` in a real
  Chromium, and by reading the lists of sessions, files and homes it prints. A generated ZIP of 1,009 conversations
  always stands in for the export, `claudestandin` with a local server for Claude Code, and a home of the suite for the
  owner's. The suite never reads `DSH_VENDOR_CHAT_EXPORT`: it first points the variable at a decoy export, and fails if a
  run takes that. A real export is imported only by the guarded batch that an operator starts (`harness-gate guarded
  --story harness:DSH-M5 --batch 56.10 --lane wsl`, see `tools/harness-gate/README.md`). So the suite proves the scenario
  test and the product, **not** that a real export imports: the evidence row of `DH-E-XINSPECT-4` stays `dropped
  (environment unavailable: vendor-chat-export)`, and the suite checks that it says so. Scenarios 1 and 2 share one run. Scenario 2 adds a run
  whose kill never fires, for the three tries, and gives the lists of the real run to the gate's own reader. Scenario 3
  asks the preflight's choice through a test added with `go test -overlay`, then runs the scenario test on exports with
  the two refused plans. Scenario 4 takes one service away at a time. Scenario 5 reads the gate's committed batch record
  and runs its refusals. The suite needs Chromium and takes about two minutes after the builds:
  `GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal$' ./test/e2e/harness-DSH-M5/`.
  The recorded run is the same command with `./...` (P-209 (7)). Its output is not committed (P-195 (3)): it is quoted in
  the body of this stage's pull request under *Filtered e2e command (P-195)*.

Each later stage adds its `<feature>.feature` and `<feature>_test.go` pair here. No other file declares a
`TestMain`. The scenarios a suite exercises against real external programs are the indexed `DH-E-*`
scenario tests in `src/harness/internal/testkit/scenarios`, not these suites; their evidence is recorded
in `docs/stories/harness-DSH-M5/evidence/`.
