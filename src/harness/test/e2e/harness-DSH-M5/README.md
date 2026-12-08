# harness:DSH-M5 e2e suites

The Gherkin e2e suites of milestone M5 (architecture.md C239, implementation-plan Stage 1.2). Files here
carry `//go:build e2e` and are in package `e2e`: no gate runs them (the gate's test runs pass `-tags=`),
but the vet gate compiles and analyzes them with the `e2e` tag, so a file that does not build fails the
gate. Run them by hand with

```
go -C src/harness test -tags e2e ./test/e2e/harness-DSH-M5/
```

- `steps_test.go` holds the shared step definitions: `TestMain` (through `dshbin.Main`, so `dshbin.Path`
  builds each tag set of `dsh` once per test binary), and `m5World` with a temp home (`temphome.New`), the
  `dsh` binary (`dshbin.Path`) and a launched program (`launcher.Start`, and a kill). A suite registers
  them with `m5SharedSteps(sc, w)`: `a temporary dsh home`, `the dsh binary is built`, `the dsh binary is
  built with tags "<tags>"`, `dsh is started with "<args>"` and `dsh is killed`.
- `testdata/` holds the suites' fixtures; it starts empty.

Each later stage adds its `<feature>.feature` and `<feature>_test.go` pair here. No other file declares a
`TestMain`. The scenarios a suite exercises against real external programs are the indexed `DH-E-*`
scenario tests in `src/harness/internal/testkit/scenarios`, not these suites; their evidence is recorded
in `docs/stories/harness-DSH-M5/evidence/`.
