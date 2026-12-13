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
- `testdata/` holds the suites' fixtures.

Each later stage adds its `<feature>.feature` and `<feature>_test.go` pair here. No other file declares a
`TestMain`. The scenarios a suite exercises against real external programs are the indexed `DH-E-*`
scenario tests in `src/harness/internal/testkit/scenarios`, not these suites; their evidence is recorded
in `docs/stories/harness-DSH-M5/evidence/`.
