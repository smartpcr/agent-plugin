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
  - `_lanes_test.go`: Stage 5.11's merged PR (P-59, found with `gh pr list` by its branch), the final
    evidence commit its description names, `persisted.notes` at that commit against `4894a60b`, and
    each lane's latest complete record of that commit. It fails with `fail (preflight: Stage 5.11 PR)`
    until Stage 5.11 merges. `TestBWJNotesCheckRefusesTheSquashWithoutMainsLines` pins the notes check
    against `4894a60b` and `cf710b3c`.
- `testdata/` holds the suites' fixtures.

Each later stage adds its `<feature>.feature` and `<feature>_test.go` pair here. No other file declares a
`TestMain`. The scenarios a suite exercises against real external programs are the indexed `DH-E-*`
scenario tests in `src/harness/internal/testkit/scenarios`, not these suites; their evidence is recorded
in `docs/stories/harness-DSH-M5/evidence/`.
