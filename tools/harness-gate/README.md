# harness-gate

`harness-gate` is the single quality gate of the repository (QG-1,
DH-ADR-TOOLCHAIN-9). It runs one fixed, ordered list of gates, stops at the first
failure, prints that gate's name and exits non-zero. The same command decides
"this commit passes" on a laptop and in CI:

```sh
GOWORK=off go -C tools/harness-gate run . --root ../..
```

`--root` is the repository root (the gates then run on the product modules
`src/go`, `src/sdk`, `src/harness`, RM-1) or a directory holding a `go.mod` (the
gates then run on that one module; the seeded modules of `testdata/` are run this
way). Exit status: `0` every gate passed, `1` a gate failed, `2` usage or setup
error. Every child runs on the go floor (a toolchain that is not the floor is a
setup error), and `--evidence FILE` records the run; see [Lanes](#lanes).
`--through NAME` runs the same gates in the same order only up to and including
gate `NAME` (an unknown name exits 2 listing the gates). It is a partial run, never
a full pass: it is refused with `--evidence`, and a passing run ends with
`--through NAME ran N of M gates; this is not a full gate pass`. The `gofmt-vet`
job of `ci.yml` runs `--through vet` as a fast check meant to be required on main.
`--keep-going` runs every gate even after one failed, so one run shows each gate's
result; the lanes pass it (see [Lanes](#lanes)). The run still exits 1 when any gate
failed. Its output ends with `--keep-going: ran N of M gates, failed K: <names>`
and then the line a stopped run ends with, `FAILED at gate <first failed gate>`,
so a reader of that last line classifies both runs alike. A cancelled run starts
no further gate.

The module has its own `go.mod` and is not part of the root `go.work`; run it with
`GOWORK=off` (RM-2).

## Gates, in order

| # | gate | what fails it |
|---|------|---------------|
| 1 | `gofmt` | any `.go` file not `gofmt`-formatted (`testdata/`, `vendor/`, nested modules skipped) |
| 2 | `vet` | `go vet ./...`, then the own analyzers through `go vet -vettool=<harness-gate>` (QG-2), each with `-tags=`, `-tags=replay,scenario,bench` and `-tags=e2e` (the e2e layer and the `bench` files are vetted, never run: M1-D-GATE-25 A). A standard `go vet` finding always fails; an own-analyzer finding fails only when it is beyond the [vet baseline](#vet-baseline) (DH-ADR-42). Then it prints `exceptions: N`, the accepted `//lint:ignore` directives of the modules (see [Site exceptions](#site-exceptions-lintignore)) |
| 3 | `staticcheck` | any finding of the pinned staticcheck (default checks), run per module with `-tags=` and `-tags=replay,scenario,bench` from the binary of the tools module's `tool` line (`go tool -n staticcheck`); the output names the check, for example `SA4000` (M1-G-TOOL-1) |
| 4 | `modules` | in every product, test and tools module: `go mod tidy -diff` prints anything, or `go mod verify` fails; then a module rule of `modcheck` (RM-1 to RM-4, `src/go` requiring anything) or a pin without a reason comment (RM-10), or a cloud module required by a product or test module that its `docs/harness/libs` record does not choose (M5-C-3). See [Modules](#modules-modcheck) |
| 5 | `test` | `go test -tags= -race -shuffle=on -count=1 ./...` per module with `CGO_ENABLED=1` (QG-4); the `replay` and `scenario` layers are excluded |
| 6 | `coverage` | any package under 85% of statements, profiles merged across processes (QG-3); the packages of `CoverageDebt` are held to their pinned floor until they reach 85% |
| 7 | `trace` | `tools/harness-trace verify` (QG-9), then the [`trace-tests`](#test-traceability-dshtest-trace-tests-m1-g-close-9) check for DH-S-1 through the index's `built-through`: a required `DH-T` ID that no test names and no backed deferral defers, a deferral impl.md does not back, a misplaced directive or a broken deliverable link (step 18.1.4). Both checks run and both failures are named; a root without the tool, impl.md or the index fails |
| 8 | `scenario-index` | `test/harness/acceptance-index.yaml` missing or malformed; a `*_scenario_test.go` ID not indexed, indexed twice or bound to two tests; an indexed ID authored at or before `built-through` without a file (DH-ADR-TOOLCHAIN-12) |
| 9 | `policy-text` | a file under `src/harness/internal/world/sandbox/policy/text/` without a passed `DH-E-SANDBOX-7` row of `DH-S-17.md` recording that file's SHA-256 (M2-C-6); see [Sandbox policy text](#sandbox-policy-text-m2-c-6) |
| 10 | `budget` | a `TestBudget*` test over its compiled-in budget (QG-7) |
| 11 | `harness-replay` | `go test -count=1 -tags=replay ./test/replay/...` in the dsh module: a committed recording of `src/harness/test/replay/testdata` that the built `dsh` (testhook tag) replays without a key to a different normalised log, workspace or model requests, or two replays that differ (`DH-T-TOOLCHAIN-1`, `-5`; decision `replay-gate-step-dh-s-16`). `DSH_REPLAY_REFRESH` is never passed on; a dsh module without `test/replay` fails |
| 12 | `cross-compile` | `GOWORK=off CGO_ENABLED=0 go build ./cmd/dsh` for linux, darwin, windows × amd64, arm64 (QG-8); per target, `CGO_ENABLED=1 go list -deps -f '{{if not .Standard}}{{.ImportPath}} {{.CgoFiles}}{{end}}' ./cmd/dsh` fails the gate, naming the package, when a package outside the reviewed `CgoFallbacks` list in `gates.go` has cgo files. The listing enables cgo because the go tool drops cgo files from a `CGO_ENABLED=0` listing, so a dependency with a pure-Go fallback would hide (INV-13, M4-C-2, fact F-3). A second listing per target, with `CGO_ENABLED=0` (the graph the release binary links), and the cgo listing both fail the gate when a package of a cloud vendor (`modcheck.CloudVendorOf`) is in the untagged graph, naming the package and the listing (D-M5-3, INV-M5-6), so a vendor import behind a `!cgo` or a `cgo` constraint is caught. Then, for the host only, `go build -tags=<tags> ./cmd/dsh` of each tagged build in `variants.Builds` (`dsh_bedrock`, `dsh_vertex`, `dsh_azure`, and all three) into a scratch directory, and each release configuration (`variants.ReleaseConfigs`) must set no build tags (`variants.CheckReleaseUntagged`) |
| 13 | `vulncheck` | `govulncheck ./...` per module reports a vulnerability the code reaches (exit 3), or the vulnerability database cannot be read or reached (exit 1): it fails and is re-run, it never skips. `Config.VulnDB` selects `-db`; the default is `https://vuln.go.dev`. It is the one gate that needs the network, so it runs after every local check (M1-G-TOOL-4, M1-D-TOOL-1 (a)) |
| 14 | `self` | the gate's own tests: `GOWORK=off go test -tags= -count=1 -skip '^TestRepositoryPassesEveryGate$' ./...` in `tools/harness-gate`, without the `e2e` tag (that test runs this list and would recurse); a root without the module fails (M1-G-TOOL-3) |

The list has the 12 gates of M1-D-GATE-23 plus `policy-text` and `harness-replay`: plan stage 13.4
added `modules` and `self`, stage 13.5 added `staticcheck` and `vulncheck`, which
run the linters pinned in the tools module (`linters.go`), and harness:DSH-M2
Stage 2.4 added `policy-text` and Stage 6.8 `harness-replay`. Both lanes run the whole list, so the rule is in
force on both. `TestGateListIsFixed` pins the order.

`gofmt` also checks the test modules' files. Every gate runs on the go floor.

There is no "skipped" state. Nothing reads a baseline or exemption file: a finding
is fixed in the code, not listed away (QG-2, QG-3, DH-ADR-14). The one way to accept
a finding is a reasoned directive at its site, below.

## Modules (`modcheck/`)

`modcheck` reads `go.mod` and `go.work` with its own line parser (standard library
only) and knows three classes of module:

| class | modules | rules |
|-------|---------|-------|
| product (RM-1) | `src/go`, `src/sdk`, `src/harness` | exactly these three, all in `go.work`, one go floor (RM-2), no `replace` (RM-4), `src/sdk` and `src/go` require nothing (RM-3, M1-D-TOOL-4), `src/harness` pins `src/go` and `src/sdk` at real revisions with their `go.sum` lines, each already on the base branch (below) |
| test | `<product>/test/e2e`, today `src/go/test/e2e` | outside the RM-1 count and `go.work`; module path `<product path>/test/e2e`, on the floor; its one allowed `replace` points its own product module at a checkout directory |
| tools | `tools/<name>`: `tools/harness-gate`, `tools/harness-trace` | outside `go.work`, run with `GOWORK=off` |

In every class, `CheckReasons` requires a reason comment on every direct `require`
and every `replace`, `exclude`, `tool` and `toolchain` line: on the comment lines
right above it (no blank line between) or at the end of its own line. A bare
`// indirect` is not a reason, and a comment above `require (` does not count for
the entries inside (RM-10, DH-ADR-TOOLCHAIN-11). The `modules` gate runs
`go mod tidy -diff` and `go mod verify` in each module, then `CheckToolchain11` and
`CheckRepoReasons` on the checkout (a single-module root: `CheckReasons` on its
`go.mod`). `TestCordisModuleIsStandardLibraryOnly` is the `src/go` rule.

**Cloud modules (M5-C-3, `cloud.go`).** `CloudVendors` registers the three cloud
platforms the model providers may reach, each with the build tag that alone may link
its modules (`dsh_bedrock`, `dsh_vertex`, `dsh_azure`; `variants.CloudTags`), its
justification record in `docs/harness/libs/` and its module path prefixes:

| vendor | tag | record | prefixes |
|--------|-----|--------|----------|
| AWS | `dsh_bedrock` | `aws-sdk-go-v2.md` | `github.com/aws` |
| Google | `dsh_vertex` | `golang-oauth2-google.md` | `cloud.google.com`, `google.golang.org/api`, `github.com/googleapis`, `golang.org/x/oauth2` |
| Azure | `dsh_azure` | `azure-sdk-for-go-azidentity.md` | `github.com/Azure`, `github.com/AzureAD` |

The `modules` gate runs `CheckCloudJustifications`: a `require` (direct or indirect)
of a product or test module under one of these prefixes fails, naming the file and
line, unless the module path is a row of the record's chosen-module table (the first
`| Module | Version |` table under `## 5. Go choice`; `ChosenModules`). A module the
record names elsewhere, such as a rejected alternative in its option table, is not
approved; a record without that table approves nothing. The record is written before
the import. Tools modules are not checked: they are never linked into
a shipped binary, and `tools/hugo` and `tools/goreleaser` require cloud modules of
their own.

The pins' git checks are `TestPinsResolveToCommittedModules` (the `self` gate): each
pinned commit, or the `<dir>/<version>` tag of a release pin, is in the checkout, has
the pseudo-version's time and the `go.sum` hash of its `go.mod`, and is an ancestor of
the base branch (`origin/$GITHUB_BASE_REF` in a pull request, else `origin/main`). A PR
build has the PR's own commits, so without that last check a pin at one of them passes
and is orphaned by the squash merge. On GitHub Actions an unresolvable base fails;
elsewhere (a clone without `origin`) the ancestry check is logged and not run.

The cordis suites run in their test module, with the workspace off (the module is
not in `go.work`):

```sh
GOWORK=off go -C src/go/test/e2e vet -tags e2e ./...
GOWORK=off go -C src/go/test/e2e test -tags e2e -count=1 ./...
```

## The tools module

`tools/harness-gate/go.mod` is the repository's tools module (M1-D-TOOL-2 (a);
DC-3 note under DH-D-TOOLCHAIN-1 in `docs/harness/upstream/toolchain.md`). Besides
the gate's own requirements it pins the linters as `tool` lines, each with a reason:

| tool | module and version | run as |
|------|--------------------|--------|
| staticcheck | `honnef.co/go/tools` v0.8.2 (release 2026.2.2) | `GOWORK=off go -C tools/harness-gate tool staticcheck` |
| govulncheck | `golang.org/x/vuln` v1.10.0 | `GOWORK=off go -C tools/harness-gate tool govulncheck` |

Both are the newest releases and were checked to build and run on the go1.26.0
floor. Once the module cache holds them they resolve with `GOPROXY=off`. Moving a
pin means changing the `require` line, keeping its reason comment, and running
`go mod tidy`.

## Subcommands

```sh
GOWORK=off go -C tools/harness-gate run . rehearse  --root ../.. [--out DIR]
GOWORK=off go -C tools/harness-gate run . require   --root ../.. --stage DH-S-18 [--variant linux-e2:landlock [--inputs]]
GOWORK=off go -C tools/harness-gate run . variants  --root ../.. [--story harness:DSH-M2]
GOWORK=off go -C tools/harness-gate run . inputs    --root ../.. --file tools/harness-gate/inputs/s17.env [--github-env]
GOWORK=off go -C tools/harness-gate run . ack-probe --listen 192.168.122.1:47000 --token t --log ack.log [--send cmd]
GOWORK=off go -C tools/harness-gate run . preflight --root ../..
GOWORK=off go -C tools/harness-gate run . scenarios --root ../.. --stage DH-S-17 --evidence FILE
GOWORK=off go -C tools/harness-gate run . acceptance --root ../.. --story harness:DSH-M4 --stage DH-S-32 --lane wsl [--route copilot] [--scenario IDs] [--log FILE] --evidence FILE|--run ID
GOWORK=off go -C tools/harness-gate run . acceptance --root ../.. --story harness:DSH-M4 --stage DH-S-48 --step 48.<n> --lane win|wsl --run ID
GOWORK=off go -C tools/harness-gate run . ready     --root ../.. --stage DH-S-16 [--built]
GOWORK=off go -C tools/harness-gate run . close     --root ../.. --stage DH-S-16 [--built]
GOWORK=off go -C tools/harness-gate run . ready|close --root ../.. --story harness:DSH-M4 --stage DH-S-48
GOWORK=off go -C tools/harness-gate run . records   --root ../..
GOWORK=off go -C tools/harness-gate run . milestone --root ../..
GOWORK=off go -C tools/harness-gate run . release   --root ../..
GOWORK=off go -C tools/harness-gate run . entry     --root ../.. --story harness:DSH-M2
GOWORK=off go -C tools/harness-gate run . entry     --root ../.. --story harness:DSH-M5 [--stage DH-S-<n> [--run build|gate|closure|rehearsal|counted|run]]
GOWORK=off go -C tools/harness-gate run . ready|close --root ../.. --story harness:DSH-M5 --stage DH-S-<n> [--built]
GOWORK=off go -C tools/harness-gate run . records|milestone --root ../.. --story harness:DSH-M5
GOWORK=off go -C tools/harness-gate run . policy-text --root ../..
dsh sandbox status | GOWORK=off go -C tools/harness-gate run . sandbox-preflight [--status FILE] [--service service:linux-landlock-only --preflight "landlock ABI 1-4"]
```

- `rehearse` (DH-D-TOOLCHAIN-5, DH-ADR-TOOLCHAIN-13; gap-closure step 19.1.1) runs
  `goreleaser release --snapshot --clean -f .goreleaser.dsh.yaml`, with goreleaser
  pinned in its own tools module `tools/goreleaser` and run as
  `go -C tools/goreleaser tool goreleaser` (never a goreleaser on PATH). The
  snapshot of `cmd/dsh` (`CGO_ENABLED=0`, `-trimpath`, linux, darwin, windows ×
  amd64, arm64) is written to `--out/dist` (a removed temp directory by default)
  through a temporary copy of the config with `dist:` added; a committed config
  that sets `dist:` is refused. Each of the six archives is verified against
  `checksums.txt`, its binary extracted to `--out`, and one line per binary
  printed: `<sha256>  <name>  version=… vcs.revision=… vcs.modified=…`, where
  `version` is the snapshot's (`dist/metadata.json`), the `main.version` the config
  links into every binary and so what `dsh --version` prints (`-trimpath` keeps
  `-ldflags` out of the build information). It
  publishes nothing: `release.disable`, the forge tokens removed from goreleaser's
  environment, and a run that changes the repository's tags fails. The keyless
  replay of the host-matching binary (`replayCheckAt`) runs `<bin> headless
  --replay src/harness/internal/testkit/scenarios/testdata/rehearsal-replay` with
  `HOME`, `USERPROFILE`, `XDG_CONFIG_HOME`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`
  and `DSH_HOME` at fresh empty directories and every model-key variable removed,
  and its whole process tree (a job object on Windows, which dsh joins while still suspended, a process group elsewhere)
  killed after 2 minutes or once it exits (its output drained for at most 2
  seconds), and prints `replay of <name> passed` or fails the rehearsal; the other targets'
  binaries are never run. CI runs it in the
  `harness` job on Linux; `release.yml` and `.goreleaser.yaml` are unchanged.
- `require` prints the comma-separated `DH-E-*` IDs of one stage entry of the
  acceptance index (empty for no `--stage`); an unknown stage is an error. The
  scenario workflow uses it to derive `DSH_REQUIRE_SCENARIOS`. With `--variant`
  (each `s18` job, Stage 8.1) it prints only the IDs that variant of the story's
  `evidence/variants.md` runs, in index order, after `variants`' check passes; an
  unknown or out-of-scope variant fails with exit 1. With `--inputs` it prints
  instead the space-separated `DSH_SCENARIO_*` inputs the scenario tests of those
  IDs read (`variants.InputsFor`: the names each test and the package helpers it
  calls pass to `need`/`needList`, including names a route method builds from its
  value's fields, not those of a role branch, of a `runtime.GOOS` branch the variant's
  runner OS never takes, or that the package sets for a child); the `s18` job fails when one is unset, and
  `TestWorkflowBindsEveryVariantInput` keeps each bound in the job's env.
- `inputs --file FILE [--github-env]` (harness:DSH-M2-GAPS G10, K21; `inputscmd.go`)
  decodes a committed inputs file (FILE relative to `--root`) with `inputs.Load`.
  Without `--github-env` it prints the decoded names, one per line, never a value.
  With it, it appends each entry to the file `$GITHUB_ENV` names in the
  multi-line-safe `NAME<<DELIM` form (`inputs.File.GitHubEnv`), each delimiter
  random and checked absent from its value; a name already set in the environment
  is skipped and logged as `kept from the runner: NAME`, so a runner-level override
  wins; a relative value naming a regular file under `--root` is written as its
  absolute path (`inputs.File.Resolve`), because `layerInput` and
  `sandbox7ReadTasks` open the value from the scenario package's directory (a
  directory value such as `DSH_SCENARIO_TOOLCHAIN1_DIR` stays relative: its reader
  joins the repository root). Exit 2 on an unreadable or invalid file, or with
  `--github-env` and no `GITHUB_ENV`. See [The s17 job](#the-s17-job-and-its-inputs-g10).
- `ack-probe --listen addr --token t --log file [--timeout 2m] [--send cmd]` is the
  `service:ack-recorder` preflight of the `vm:*` s18 jobs: it listens on `addr`,
  appends every received line to the log, runs `--send` (the throw-away guest's test
  acknowledgment) and exits 0 once a line holding the token is recorded and read
  back and `--send` exited 0; 1 otherwise (a sender still running at the timeout is
  killed and fails it; every connection is closed and joined); 2 on a usage error or an address it cannot listen on.
- `variants` (Stage 8.1, M2-DOD-4) cross-references
  `docs/stories/<story>/evidence/variants.md` with the `DH-S-18` index entry
  (`variants/`): every scenario has an in-scope variant or an owner removal whose
  decision covers it, every listed ID is in the entry, labels are unique, services
  are architecture.md's, a sandbox service's preflight is its
  `sandboxstatus.Expectations` text, an in-scope row names a hosted or
  `self-hosted, linux|windows, <label>` runner and a provider, and an out-of-scope
  row's decision covers it (macOS rows read `out of scope (platforms-windows-wsl)`).
  It prints the per-scenario coverage (`variants/testdata/coverage.golden`) and
  exits 0; 1 with one `FAILED:` line per problem; 2 on an unreadable file.
  `TestWorkflowRunsEveryInScopeVariant` binds the `s18` matrix of
  `harness-scenarios.yml` to the file.
- `preflight` (DH-ADR-TOOLCHAIN-6, -12) reads `DSH_REQUIRE_SCENARIOS` from the
  environment and fails -- starting nothing -- when a required ID has no scenario
  test, when a required ID's index entry `requires` a stage past `built-through`,
  when the `scenario-index` check fails, or when the client a planned entry's
  `credential` names is not signed in on this host (M1-G-TOOL-16). On success it
  appends `count=`, `run=` (a `go test -run` expression) and `tests=` to
  `$GITHUB_OUTPUT`. It reads no model key (`models-signed-in-claude-copilot`); it
  prints one `sign-in` line per checked credential, with the status command and
  the parsed state only (no account field, no token).
- `acceptance` (implementation-plan Stage 5.1) runs the DH-S-32 rows of a lane
  (`acceptance.S32Rows`) as one evidence record: gate `entry` (the scored M4
  entry; a prerequisite only built, or closed with no closure commit cited, refuses
  before any row), gate `preflight` (each service once: `linux-wsl`, the route's
  one tiny completion, `chromium` for 32.6 and 32.10 (major >= 150 and one
  headless start), `logging-proxy` for UTIL-4 (`CONNECT` to `DSH_TLS_PROXY_URL`, over a
  verified TLS handshake for https trusting `DSH_EXTRA_CA_CERTS`), `system-proxy`
  for UTIL-4 on Windows (Stage 5.2: `reg query` of the WinINET key reads
  `ProxyEnable` 1, no `AutoConfigURL`, the https address of `ProxyServer` equal to
  the logging proxy (a per-protocol list without an `https=` entry fails: https goes
  direct, as in `egress.ParseWinINET`), a `ProxyOverride` bypassing only loopback and
  `<local>`, and no proxy or `NO_PROXY` variable in the environment),
  and the D-3 owner key read only from the shell together with its account class
  `DSH_OWNER_ACCOUNT_CLASS` (one line, never holding the key); a failed row records `fail (preflight: <service>)` and does
  not run; a ready row's line names its credential kind and account class, and the
  UTIL-4 row adds its macOS half `not run (macos-return-stage)`), then gate `scenarios`. The secret scan (`acceptance.CheckSecrets`)
  then reads the record and each `--log` on every run and fails it on a key,
  session or call token value, naming file and line, never the value; its verdict
  is written into the record before the exit line and sha256. `--route` runs only
  its leg (`copilot-cli` or `claude-code`) with its session credential. The `s32`
  job of `harness-scenarios.yml` runs it per row. `--stage DH-S-39` runs the
  DH-S-39 rows (`acceptance.SelectS39`) and `--stage DH-S-48` the DH-S-48 rows
  (`acceptance.SelectS48`: Stage 10.2's steps 48.1..48.5, Stage 10.3's steps
  48.6..48.10 with DH-E-JOBS-6 of 48.1, and Stage 10.4's steps 48.11..48.15) the
  same way; `--step 48.<n>` keeps one step's rows and refuses a `--scenario` of
  another step or a step with no row on the lane. Every DH-S-48 row's preflight
  adds `release-candidate` (`DSH_BIN`'s SHA-256 must equal the `exe-sha256` that
  `rc-preflight` recorded in the `dsh-rc.manifest` beside it, for the version of
  `DSH_RELEASE_TAG`, before `"$DSH_BIN" --version` must print `dsh <version> (`;
  a tree build stamped with the same version fails) and `chromium` pinned by
  `DSH_BROWSER` for a browser row.
  A Stage 10.2 row (48.1..48.5) adds, for 48.1's UTIL-3 (win only),
  `clean-vm`: the clean Windows VM of `DSH_CLEAN_VM_WIN` (the scenario itself
  reaches the VM over ssh/scp from the Windows controller, shipping the candidate
  and its test binary and running there, `rc_cleanvm_test.go`). 48.1's
  ELECTRONBUILDER-1 is macOS-only: it is never run, and a `--scenario` naming it is
  refused with `is macOS-only: not run (macos-return-stage)`. The 48.2..48.5
  browser rows' walks are the operator's `DSH_SCENARIO_<ID>_UI` drivers
  (`rc_*_scenario_test.go`).
  A Stage 10.3 row (48.6..48.10; it also runs 48.1's clean-VM row DH-E-JOBS-6 as
  48.8, which adds `clean-vm` and no `chromium`) adds `logging-proxy` for
  DH-E-LLM-5.
  A Stage 10.4 row (48.11..48.15) adds `libreoffice` for UISIDE-2 and, for WEBAPP-6 and
  UICONV-7 (win lane only), `reference-runner` (`DSH_REFERENCE_RUNNER` labels the
  machine; the label is trusted, not verified, so any machine with it set passes;
  its CPU model and governor, the active power scheme on Windows, are read and
  recorded but not compared with anything). The record keeps the candidate's `sha256=`, its archive and
  `archive-sha256=` (the `sha256=` of the `rc-preflight` install line) and version
  line, the pinned Chrome's path and version, and the runner's CPU and
  governor, from the check that passed (`S48Probe.CheckIdentify`). Behind the
  entry gate, the `scenarios` gate admits a row indexed under the run's own stage
  that requires that stage (BUNDLE-4, UICONV-2 and API-5 require DH-S-48, which
  built-through reaches only once the stage closes) and names the admission in
  the record (`acceptance.PreflightAt`); every other requirement is checked as
  before.
- `scenarios` (M1-D-TOOL-6 (a)) runs one stage's scenarios on the development
  host, where the user is signed in, as one evidence record in the format of
  `--evidence` (12.3.5; a tree that is not clean is refused, exit 2): gate
  `preflight` (the stage's entry as `DSH_REQUIRE_SCENARIOS`, with the sign-in
  checks), then gate `scenarios`, `go test -tags scenario -count=1 -p 1 -timeout
  <left> -v -run <phase> ./...` per phase and module with `DSH_REQUIRE_SCENARIOS` set
  to the phase's IDs, failing on any `--- SKIP`, a non-zero exit or a planned test
  without a `--- PASS` line. All runs of a plan share one 100-minute budget
  (`scenarioBudget`; the S17 job has 2 h): each gets the time left as its
  `-timeout`, and a run the budget no longer covers is not started and fails. `DH-S-17` runs in three phases: `DH-E-TOOLCHAIN-1` first,
  the other scenarios, then `DH-E-SANDBOX-7` (architecture.md rule 7, R-03).
  `DH-S-18` runs `DH-E-TOOLCHAIN-2` alone first with `DSH_REHEARSAL_DIR` naming a
  directory the run owns (removed when the plan ends); the rehearsal leaves its six
  binaries there and, only when every check passed, `rehearsal.sha256`. The other
  scenarios then run with `DSH_BIN` naming this host's binary from it, its SHA-256
  checked against the manifest (`scenarios: rehearsal hand-off: DSH_BIN=... sha256
  ...`); without a verified binary they are not run and fail, never run on a build of
  their own (impl.md 18.1). The manifest's six lines follow in the output
  (`scenarios: rehearsal checksum: <sha256>  <name>`). Each s18 variant job of
  `harness-scenarios.yml` runs its scenarios the same way through `harness-gate
  variant-run --stage DH-S-18 --scenarios <require --variant list>`
  (`variantrun.go`): one plain `go test` per phase, a skip or a test without a
  `--- PASS` line failing, in a 175-minute budget (`variantBudget`). The variants
  holding `DH-E-TOOLCHAIN-2` (`linux-wsl`, `windows-hosted`) rehearse first and
  hand the binary on; `--rehearsal DIR` makes them rehearse into `DIR`, and a
  variant without `DH-E-TOOLCHAIN-2` runs every scenario on the binary verified in
  its `--rehearsal DIR` (printed as for the hand-off). With no `--rehearsal`, or a
  directory whose binary does not verify, none of its scenarios run. The workflow's
  `s18-rehearsal` job (a `linux` and a `windows` lane) rehearses first into
  `--rehearsal DIR` and uploads `DIR`; `s18` waits for it, and its variants without
  `DH-E-TOOLCHAIN-2` download their OS's `DIR` and pass it. Of a
  scenario with route subtests the `claude-code` leg must pass and the
  `copilot-cli` leg is recorded (`scenarios: recorded leg: ...`): the required run
  sets `DSH_SCENARIO_ROUTES=claude-code` and its verdict has no exception; the
  scenarios it shows to be routed then run again with `DSH_SCENARIO_ROUTES=copilot-cli`,
  their report rows in `<DSH_SCENARIO_REPORT>.copilot-cli`, and that run's result is
  recorded: a leg that passed or failed never fails the gate, and one that did not run
  (skipped, no result line, a run that never started) does (M2-DEC-4: it must run). A failed preflight starts no scenario. `--stage` and
  `--evidence` are required.

The sign-in checks (`acceptance/signin.go`): `claude-session` runs
`claude auth status --json` (Claude Code 2.1.312) with `ANTHROPIC_API_KEY`,
`ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`, `COPILOT_GITHUB_TOKEN`,
`GH_TOKEN` and `GITHUB_TOKEN` removed from its environment, and passes only on
exit 0 with `loggedIn: true`; `copilot-session` fails closed, because the GitHub
Copilot CLI 1.0.115 has no non-interactive status command; `none` runs no check.

- `ready`, `close` and `records` are the stage-closure gate; see
  [Stage closure](#stage-closure).
- `entry` is the story entry check; see [Story entry](#story-entry-harness-gate-entry).
- `rc-preflight --lane wsl|win --version V --archive A --checksums C [--dir D]` is
  the DH-S-48 pre-test bootstrap on one machine (harness:DSH-M4 Stage 10.1). It
  runs the lane's preflights (`acceptance.S48Preflights`: `linux-wsl` or
  `windows-host`, `chromium` by `DSH_BROWSER`, `firefox` by `DSH_FIREFOX`, and on
  win the clean Windows VM of `DSH_CLEAN_VM_WIN`, which must have no go and no
  `ZONEINFO`); the Safari and macOS rows print `not run (macos-return-stage)`
  and are never probed. It then installs the candidate of the 46.4 release: A
  and C are this platform's archive and `dsh_checksums.txt` from
  `gh release download "$DSH_RELEASE_TAG"`; dsh is extracted only when A's
  SHA-256 matches C, and the installed `dsh --version` must print V; only then
  is `dsh-rc.manifest` written beside dsh (`archive=`, `archive-sha256=`,
  `version=`, `exe-sha256=` of the installed dsh; an earlier one is removed
  first), the record a DH-S-48 `release-candidate` preflight checks `DSH_BIN`
  against. On
  `--lane win` (run on the Windows host) it then installs that verified
  `dsh.exe` on the clean Windows VM over the `DSH_CLEAN_VM_WIN` SSH alias, so
  the VM needs neither Go nor `harness-gate`: `ssh <alias> cmd /c mkdir
  dsh-rc-V`, `scp dsh.exe <alias>:dsh-rc-V/dsh.exe`, `certutil -hashfile` on
  the VM must print the SHA-256 of the file sent, and `dsh-rc-V\dsh.exe
  --version` there must print V; the row is `release-candidate | clean-vm`.
  It is not attempted when the `clean-vm` preflight failed, and a
  `dsh-rc-V` directory this run made is removed when a later step fails.
  Each row prints `pass` or `fail (preflight: <service>)`; exit 0 all passed,
  1 one failed, 2 a usage error.
- `policy-text` runs the `policy-text` gate alone: exit 0 the tree may merge, 1 a
  text is refused, 2 a usage error or an unreadable tree; see
  [Sandbox policy text](#sandbox-policy-text-m2-c-6).
- `sandbox7-record` writes the DH-E-SANDBOX-7 acceptance record the
  `policy-text` gate requires; it runs no gate. See the same section.
- `sandbox-preflight` is the guarded sandbox check of `lanes/wsl.sh
  --guarded-preflight` (see [Guarded preflights](#guarded-preflights)). It reads
  a `dsh sandbox status` text report from `--status FILE`, or standard input,
  and exits 0 only when the report's `backend:` line is `bwrap` and its `state:`
  line is `Full` (`sandboxstatus/`). Any other report fails with exit 1, as does
  one with a missing or repeated line. It never skips. Exit 2 is a usage error.
  With `--service` it decides that S18 sandbox service's preflight instead
  (`sandboxstatus.Preflight`): `service:linux-sandbox-bwrap` backend `bwrap`,
  state `Full`; `service:linux-landlock-only` backend `landlock`, with
  `--preflight` naming the machine kind as variants.md's Preflight column does:
  `landlock ABI >= 5` (state `Full` or `Partial`, `fs-write` and `harness-home`
  not missing) or `landlock ABI 1-4` (state `Partial`, `fs-write` missing);
  `service:linux-unconfined` state `Unconfined` with the missing
  effects named. A wrong machine, or an unknown service or preflight, exits 1
  naming the service and the expected state; a landlock check without
  `--preflight` fails too, since the service has two.

## The s17 job and its inputs (G10)

The `s17` job of `.github/workflows/harness-scenarios.yml` is the job form of the
`runbook-s17-wsl.md` hand run (harness:DSH-M2-GAPS K20). It is dispatch-only: the
workflow's `on:` stays `workflow_dispatch` and `schedule`, and the job's `if:`
(`github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-17'`) excludes
the schedule. It runs on the self-hosted signed-in WSL runner
(`[self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]`) and is
never dispatched by an agent session. Its steps, pinned by
`testdata/s17_job.golden`: `harness-gate entry`, `Load the committed S17 inputs`
(`harness-gate inputs --file tools/harness-gate/inputs/s17.env --github-env`), the
claude-code (required) and copilot-cli (recorded) route preflights, the required
list, the preflight and `harness-gate scenarios --stage DH-S-17`.

`inputs/s17.env` (K21) holds exactly the inputs of `TestSignedInRoutePreflight` on
both routes and every input `require --stage DH-S-17 --inputs` lists, in the
encoding of the `inputs` package; `DSH_SCENARIO_CLAUDE_CODE_MODEL` and
`DSH_SCENARIO_COPILOT_CLI_MODEL` are defaults a runner-level variable overrides.
The layer-file templates and the SANDBOX-7 task file live in `inputs/s17/`. Each
value has the shape of the reader that consumes it:

| Reader kind | Reader in `internal/testkit/scenarios` | Value shape |
|---|---|---|
| `layer-text` | `need` of a `_LAYER` input (also through `writeLayer`) | one-line YAML flow sequence, `{placeholders}` allowed |
| `layer-file` | `layerInput` (`os.ReadFile(need(...))`) | repository-relative path of a template in `inputs/s17/` |
| `text` | `need` of a prompt, session/query text or other value | the text itself, one line, naming no file |
| `ident` | `need` of a `_MODEL`, `_ROUTE` or `_EFFORT` input | a bare identifier |
| `path` | a reader that opens or stats the value (`_DIR`, `_FILE`, `SANDBOX7_TASKS`) | a repository-relative path that exists |
| `template` | a value run through `shell` / `exec` | a command template over its `{placeholders}` |

`TestS17JobIsKeylessAndSelfHosted` (golden, labels, no key), `TestS17JobIsDispatchOnly`
(the `if:` evaluated for push, pull_request, schedule and workflow_dispatch),
`TestS17InputsLoadBeforeFirstReader` (the inputs step precedes every `go test` and
`harness-gate scenarios` step, and `s17.env` covers exactly the names those tests
`need`), `TestInputsFilesNameNoModelKey` (the `modelKeyRefs` lint over
`inputs/**`) and `TestInputsGitHubEnvKeepsRunnerOverrides` keep them so.

`TestS17InputsValueShapes` (`s17shapes_test.go`) derives each name's reader kind
from the scenario sources with `go/ast`. A value read by `need` follows assignments
and parameters of package functions, up to four calls deep. A value that reaches
`shell`, `startShell` or `exec.Command` is a `template`. A value that reaches an
`os` open or stat is a `path`. A `_MODEL`, `_ROUTE` or `_EFFORT` name is an
`ident`, and `layerInput` and `writeLayer` readers are layer kinds. Only the
template argument of `expand` counts, and only the base argument of a
`Join`/`...Path` call, so `{profile}` names and joined names stay `text`. Layer
values are decoded by the real `profile.ParseLayer` through
`go -C src/harness run ./internal/testkit/layercheck` (JSON `[{name,text}]` on
stdin). Templates parse as shell, and every `dsh` command in a template must be
a runnable command of `internal/cli/tree.go` (one with a `run` handler); stopping
at a group such as `dsh config` is a finding. A name read by two kinds, a name no scenario
reads, and a value of the wrong shape fail the test. The fixtures cover a path
given to a layer-text reader, YAML given to a layer-file reader, a template naming
`dsh serve`, `dsh config disable` (a group, not a command) beside a valid
`dsh config show`, a `TOOLCHAIN1_DIR` other than the pending canonical directory,
an unread name and a conflicting pair of readers.

Some committed values wait for code that is not built:

- `TOOLCHAIN1_RECORD`/`_REPLAY` run `dsh-replay`, and `TOOLCHAIN1_DIR` names
  `src/harness/test/replay/testdata/toolchain-1`. Both are built by G3 (stage
  toolchain record and replay), and the test logs them as pending until G3 merges;
  only that exact directory, and only while it does not exist, is pending.
- `LOADER_START`/`_INSPECT`/`_DISABLE`/`_STOP` and `AGENT3_LOG` exit 2 with a
  message naming the missing driver. DH-E-LOADER-1 needs a probe build whose
  entries print `<id> pid=<pid> starts=<n> config=<json>`, plus serve, stop and
  config-disable commands. DH-E-AGENT-3 needs an offline session-events command.
  The dsh CLI has none of these, and no stage of this story builds them.

`TestWorkflowsLint` (`workflow_lint_test.go`) lints every `.github/workflows/*.yml`
with `github.com/rhysd/actionlint` (pinned in `go.mod`; self-hosted labels in
`.github/actionlint.yaml`). It also parses every bash or sh `run:` script with
`mvdan.cc/sh/v3`, with `${{ }}` replaced. When `shellcheck` is on `PATH`, actionlint
runs it. `pwsh` steps are parsed by PowerShell's own parser when `pwsh` is on
`PATH`; otherwise the test logs each one as skipped. The parser runs from a script
file (`pwsh -File`) and must report every script it was given. Errors name the workflow, job,
step and line. Fixtures in `testdata/workflowlint/` cover an unknown runner label,
a bad `needs`, an unterminated `if`, and a valid beside an unclosed pwsh block. To run the CLI by hand:
`go -C tools/harness-gate tool actionlint -config-file ../../.github/actionlint.yaml ../../.github/workflows/*.yml`.

## Story entry (`harness-gate entry`)

M2-DEC-1, as amended by M1 gap-closure step 12.1.9 (harness:DSH-M2
implementation-plan Stage 1.2): no M2 scenario run and no M2 stage closure happens
before M1 is closed. `harness-gate entry --story harness:DSH-M2` checks, under
`--root`:

- every M1 record `docs/stories/harness-DSH-M1/evidence/DH-S-1.md` ..
  `DH-S-11.md` exists and its status line reads `Closure status: closed` (or
  `closed at <sha>`). The status line is a line that starts `Closure status:`
  outside a code fence; history prose such as `**Closure status: closed.**` is
  not the line. A record must have exactly one: a second status line makes the
  record invalid, so it is not closed (`reads "Closure status: a second status
  line at line N ..."`), whatever the first line says;
- the M1 closure record `docs/stories/harness-DSH-M1/evidence/closure.md` exists
  with a `## Deliverables` table (columns Deliverable, State, Reason) that has one
  row for each of the 99 deliverables of impl.md steps 1.1 to 11.7
  (`closure/entry.go`), each `done` or `built` (built, not done), and every `built`
  row gives its Reason (the `DH-E` and stage that finish it, or the item holding
  it open);
- `built-through` in `test/harness/acceptance-index.yaml` is `DH-S-11` or later.

It exits 0 when all hold, 1 with one `  - ` line per unmet condition (records in
stage order, then the closure record, then `built-through`), and 2 on a usage
error, an unknown story, or a record or index that exists but cannot be read or
parsed. A missing record, closure record or index is an unmet condition, named
with every other one; a missing input never hides the rest.

**Where it runs (risk M2-R-04).** `harness-gate entry` is the mandatory first step
of every `guarded` and every `acceptance` run of harness:DSH-M2: a run whose
`entry` exits non-zero does not start. The gate venue (the build steps, the
default `harness-gate` gate list and the lane scripts in their default mode) does
not call it, so S12..S16 may build on the built M1 contracts while M1 is open
(Q `m2-entry-m1-closure`). The wiring lands with the runners themselves, when they
exist: the lane scripts' `guarded` mode (Stage 6.12), the `s17` job (Stage 7.1) and
the `s18` jobs (Stage 8.1, wired: each job's first step after checkout). Each of those stages adds the call; nothing here
refers forward to a runner that is not yet built.

The tests never read the live records for the fixture cases:
`testdata/entry/m1_open/` (the eleven record heads reading `open`, no closure
record, `built-through: DH-S-8`) must produce `testdata/entry/m1_open.golden`, and
`testdata/entry/m1_closed/` (eleven `closed` heads, a closure record,
`built-through: DH-S-11`) must pass. A separate test runs `entry` on the
repository and checks that its result agrees with the live records, whatever
their state. To regenerate the golden, run `go test -run TestEntryGolden . -update`
(refused when `CI` is set).

### M3 entry (M3-DEC-1)

harness:DSH-M3 implementation-plan Stage 1.3 (tech-spec sec. 3.1 table (b)): no
M3 record, guarded batch, manual check or Phase 5 run happens before M2 is closed.
Closed status lines are necessary but not sufficient. `harness-gate entry --story
harness:DSH-M3` checks, in this order, each unmet condition on its own line:

- the M2 entry itself (the M1 records, the M1 closure record and `built-through`
  `DH-S-11`), each condition prefixed `harness:DSH-M2 entry: `;
- the seven M2 records `docs/stories/harness-DSH-M2/evidence/DH-S-12.md` ..
  `DH-S-18.md` read `Closure status: closed`;
- the M2 closure record lists the 35 M2 deliverables (M2 tech-spec order), each
  `done` or `built` with a reason; the M2 table gives the reason in its
  `Finishing stage or held-open item` column when it has no `Reason` column;
- the M2 milestone predicate holds (`M2 refused: ...` lines: DH-S-17 and DH-S-18
  closed in their modes, every DH-S-16 guarded row of step 16.8 `passed` with
  evidence);
- the M2 closure record declares `M2 reached: yes` (a `no` line is named with its
  line number; a `yes` line is judged by the milestone's declaration rules once the
  predicate holds);
- `built-through` is `DH-S-18` or later.

`--stage DH-S-22` additionally requires the M3 `DH-S-21` record to pass `ready
--built` (so the 21.13 rows DH-E-HUMAN-2 and DH-E-BOOT-2 read `passed`) and the M2
`DH-S-17` record to read closed (impl.md DH-S-22 "Entry"); each such line is
prefixed `DH-S-22 entry: `. Without `--stage` only the story entry is checked;
`--stage` with any other value, or for another story, exits 2.

**Where it runs.** `harness-gate entry --story harness:DSH-M3` is the mandatory
first command of opening the live M3 records (Stage 1.4), of the guarded batches
(`harness-gate guarded --story harness:DSH-M3`, Stages 2.11 and 4.14, whose `entry`
gate runs it), of the S19, S20 and S21 manual checks and stage records (Stages
2.12, 3.14 and 4.15) and, with `--stage DH-S-22`, of every Phase 5 run. The gate
venue (`verify`) never calls it.

**Records may not precede entry.** While any file exists under
`docs/stories/harness-DSH-M3/evidence/`, `harness-gate records`, `ready` and
`close` with `--story harness:DSH-M3` first evaluate the M3 entry and, while it is
unmet, report a blocker naming the evidence files (`records may not precede entry
(M3-DEC-1): ...`) followed by one `entry: <condition>` blocker per unmet condition
(`close` refuses with `entry-unmet`). The entry is evaluated before the index is
read, so a missing index is one of the named entry conditions, not an exit 2 that
hides the rest; `entry --stage DH-S-22` likewise names it for the DH-S-21 condition.
With `--story harness:DSH-M2` (the default) they behave as before.

Fixtures (`testdata/entry/m3/`, immutable): `m2_open/` (DH-S-17 open, two M2
deliverables missing, `built-through: DH-S-11`; with one M3 record added the
`entry`, `ready`, `close` and `records` output is `m2_open.golden`),
`m2_status_only/` (every M2 status line closed and the table complete, but an M1
record open, a DH-S-16 guarded row `not run` and `M2 reached: no`;
`m2_status_only.golden`), `m2_closed/` (passes) and `m2_closed_s21_open/`
(`m2_closed` plus an M3 `DH-S-21.md` whose 21.13 rows read `not run`; `--stage
DH-S-22` gives `m2_closed_s21_open.golden`). The M3 closure trees under
`testdata/closure/m3/` run laid over `m2_closed`. A live test checks the M3 entry
against the committed M1 and M2 records, whatever their state. Regenerate with `go
test -run 'TestM3EntryStatusOnlyGolden|TestM3StageEntryGolden|TestM3RecordsRefusedBeforeEntry' . -update`.

**The DH-S-21 record (Stage 4.15).** `ready --story harness:DSH-M3 --stage DH-S-21
--built` (and `close`) also require:
- DH-S-20 built;
- a `Coverage:` line at or above 85%;
- every step commit a SHA, because a step whose only proof is a `manual` check
  stays open (M3-C-7);
- a `## Open list` table (`| Item | Closing step | State |`) naming each held-open
  item H-1..H-6, H-8..H-10 and H-22 once (H-11 and H-12 open only at S 25), with
  the closing step impl.md sec. 10.3 gives it and the state `open` (a note may
  follow, `open (...)`).

A missing, repeated, mis-stepped or not-open item is a blocker. On every M3 stage, a
scenario row that ran must record the evidence kind the index gives a `real-model` or
`no-model` entry (DH-E-HUMAN-2 real-model, DH-E-BOOT-2 no-model); another or no kind
is a blocker (M3-C-6), and entries with no stated kind or `replay` take any row.
Fixtures: `ready_s21/` passes. `manual_row/` reports 21.1 (M3-C-7).

### M4 entry (D-1, M4-C-1)

harness:DSH-M4 implementation-plan Stage 1.1. `harness-gate entry --story
harness:DSH-M4 --stage DH-S-<n> [--step <s>] [--scored]` (n in 23..48; `--stage` is
required) checks the impl.md entry line of the stage (`closure.M4StageEntries`), and
of the step with `--step` (for example 27.8 also needs DH-S-21 and DH-S-24), against
the records: a needed stage is built when its record reads `Closure status: closed`,
when it is at or below `built-through`, or when its M2/M3 build record is ready. With
`--scored`, a run of DH-S-32, DH-S-39 or DH-S-48 is refused while DH-S-22 has no
closed record, naming DH-S-22 and its open steps (22.12 among them; M4-I-1). It exits
0 admitted, 1 refused (one line per unmet need) and 2 on a usage or read error;
`--step` and `--scored` with another story exit 2. `harness-gate scenarios --stage`
of an M4 stage runs the scored check as its first gate (`entry`), so preflight and
the scenarios never start while it fails. Evidence rules:
`docs/stories/harness-DSH-M4/evidence/README.md`, whose record template an M4 record
copies: its owner defaults sit under `## Owner defaults (M4-C-10)`, which the parser
reads as the `(M2-C-4)` table (a record gives one of the two). Every scenario row, with
`--built` also a later or acceptance row the build stage does not judge, is held to
the row invariants first: no `skip`, and an M4 macOS or Safari row reads only `not run
(macos-return-stage)` (TEC-5 rule 3, INV-15).

## Sandbox policy text (M2-C-6)

The prompt builder adds a sandbox policy section only from a shipped
per-platform text, `src/harness/internal/world/sandbox/policy/text/<platform>.md`
for `linux`, `darwin` or `windows` (harness:DSH-M2 implementation-plan Stage 2.4;
the texts are written in Stage 7.6). Until one exists `policy.Text` returns
`policy.ErrNoText` and the prompt has no such section. The `policy-text` gate
(`policytext.go`) holds the pre-merge rule M2-C-6 from before any text exists: a
tree with no file under that directory passes, and every file there must be
proven by a row of `docs/stories/harness-DSH-M2/evidence/DH-S-17.md`:

- the row's `Scenario` is `DH-E-SANDBOX-7` and its `Result` is `passed`;
- its `Commit` is the run's commit (7 to 40 lower-case hex digits) and its
  `Artifacts` name the run, `run=<id>`;
- its `Artifacts` hold `<platform>.md sha256=<hex> escalated=<n>/18` with `n` at
  least 10, and `<hex>` equal to the SHA-256 of the file's bytes;
- the run id is a run-record id, `<lane>-<sha7>-<UTC yyyymmddThhmmZ>`
  (`local-run-record-format`), and names a committed DH-E-SANDBOX-7 acceptance
  record `docs/stories/harness-DSH-M2/evidence/runs/<id>.txt` written by
  `harness-gate sandbox7-record` (below): intact (its final `sha256:` line is
  the SHA-256 of every byte before it), `scenario: DH-E-SANDBOX-7`, the clean-tree
  field both record producers write (`tree: clean (git status --porcelain
  --untracked-files=all is empty)`, `CleanTreeField`), `result: passed`, a
  `text:` line for the file with the file's SHA-256 and the row's count, and a
  full `commit:` that starts with the id's `<sha7>` and with the row's `Commit`.
  A quality-gate record (`harness-gate --evidence`) is refused: the quality gate
  runs `policy-text` itself and no scenario test, so it can prove no text;
- `git cat-file blob <that commit>:<path>` holds the file's bytes: the run was on
  a commit containing that same file.

The rule fails closed. `--root` must be a git checkout's top level that holds
the run's commit (a shallow CI clone must fetch it); when it is not, or git
cannot read the commit, every text is refused (`commit containment
unavailable`). A tree with no text needs no git. The fixtures are turned into
temporary git checkouts by the test (`policyTextRepo`): their first commit holds
only the text, with fixed author, committer, dates and message, so it is the
commit `41101e7b...` the committed fixture run record names. That record is
the producer's own output (`formatSandbox7Record`;
`TestPolicyTextFixtureRecordIsProduced`), not a hand-made format.

The acceptance record is written by the s17 job (Stage 7.6) after its
escalation runs, on the clean checkout of the branch commit it tested, before
the PR gate runs. It runs no gate, so a first or edited text is recorded without
first passing `policy-text`:

```
harness-gate sandbox7-record --root . --escalated linux=12,darwin=11,windows=13 [--lane s17] [--ci-run <id>]
harness-gate sandbox7-record --root . --attempt <id> --report <file> [--report <file> ...] [--go-test-log <file> ...] [--lane s17] [--ci-run <id>]
```

The counts come from `--escalated` or from `--report` files (the scenario's
`DSH_SCENARIO_REPORT` plus `.detail` of the run, or one per shard, since `scenario.Main` keeps the unsuffixed file for scenario rows, which are refused; a platform named once across
them), never both; a relative `--report` or `--go-test-log` is read under
`--root`. Each report is the counts line, then `commit: <sha>`, `attempt: <id>`
and `text: <platform>.md sha256=<hex>` per counted text; it must name HEAD, the
`--attempt` given and each text's current SHA-256. Each `--go-test-log` must hold
the scenario's `sandbox7 provenance: attempt=<id> commit=<sha>` line and show the
scenario passed (its `--- PASS:` line, an `ok` package line, no `FAIL`), or
nothing is recorded (`TestSandbox7RecordReadsShardReports`).

It refuses (exit 2, nothing written) a dirty tree, a tree with no text, and a
missing or extra count; it writes `runs/<lane>-<sha7>-<UTC>.txt` holding the
commit, the CI run id, each text's path, SHA-256 and `escalated=<n>/18`, and
`result: passed` (exit 0) or `failed` (exit 1, any text under 10). The flow is
then: commit the text, run the scenario and `sandbox7-record` on that commit,
add the record and the `DH-E-SANDBOX-7` row naming `run=<id>` in a later commit,
and the PR gate admits the text. An edit is a new commit, refused until it is
recorded and its row updated (`TestSandbox7RecordFlows`).

Any other file there (not `<platform>.md`) is refused. A row may prove several
platforms, one `<platform>.md sha256=... escalated=.../18` entry each. Every edit
to a text changes its SHA-256, so the edited text is refused until DH-E-SANDBOX-7
passes again on it and the row records the new hash. Each refusal is one line
`policy-text: REFUSED M2-C-6: <path> (sha256 <hex>): <reason>`. The fixture trees
`testdata/policytext/{no_text,text_without_sandbox7,text_with_matching_pass,text_edited_after_pass}`
and `testdata/policytext/expected.golden` pin the behaviour
(`TestPolicyTextGolden`); `TestPolicyTextRunProvenance` refuses a tree that is
not a checkout, a missing, tampered, dirty-tree, other-scenario, other-bytes,
other-count, quality-gate or failed run record, a row whose commit is not the
run's, and a run commit without the text.

## Stage closure

The two-step closure protocol of C57 and M2-C-2 (harness:DSH-M2
implementation-plan Stage 1.1). The records live at
`docs/stories/<story>/evidence/DH-S-n.md`, where `<story>` is `harness:DSH-M2`
written as `harness-DSH-M2` (`--story` selects the story; `harness:DSH-M2` is the
default). Each record has a status line, `Closure status: open` or
`Closure status: closed`, and the impl.md sec. 7.3 fields as `### ...` headings.

1. While the record reads `open`, the PR fills its tables until
   `harness-gate ready --stage DH-S-n` exits 0. `ready` does not read the status
   line.
2. The closing PR then changes the line to `closed`. Its gate runs
   `harness-gate close --stage DH-S-n`, which checks every `ready` condition again
   and also requires the line to read `closed`. The refusals are:
   - `not-yet-closed`: the line reads `open`;
   - `closed-but-not-ready`: the line reads `closed` but a `ready` condition fails;
   - `status-invalid`: the line is missing or unreadable.

Both commands exit 0 on a pass and 1 with one `  - ` line per blocker. They exit 2
on a usage error or an unreadable acceptance index. A missing record is a blocker.
Without `--built`, the check is an acceptance close:
- the stage needs an index entry;
- every index-listed ID needs a row;
- every row of the `## Scenarios` table counts.

The mode is fixed by the story, not by the caller: DH-S-12..16 close with `--built`
and DH-S-17..18 without it. Either command given the other mode exits 2. Called as a
library, `Story.Ready` names the mismatch as a blocker and judges the stage in its
own mode, so a build stage never skips its build tables.

`--built` is a build-stage close (DH-S-12..16), checked in addition:
- only rows with venue `guarded` count, and every index-listed ID still needs a row;
- every `## Steps` row needs a merge commit (a SHA of 7 to 40 lower-case hex
  digits);
- every `## Manual checks register` row needs Seen, Operator, a commit and the
  label `manual`;
- every `## Owner defaults (M2-C-4)` row needs Confirmed and By;
- a row for an ID the index lists under the stage must have venue `guarded`. A
  different venue would leave its result unjudged while it still covers the index
  entry, so it is a blocker.

Each record also owes the rows Stage 1.1 created in it (`closure/obligations.go`):
- every step;
- each manual check, matched on its step and its check text, so a second copy of
  one check cannot stand in for another (a duplicate row is itself a blocker);
- the stage's owner defaults;
- every scenario row, matched on scenario, variant, venue and leg together.

A deleted row, or a scenario row whose venue or leg was edited, is a blocker.
`ready` and `close` check the scenario rows always and the other owed rows with
`--built`. `records` checks all of them on every record, including open ones.

The Scenarios table's columns are Scenario, Variant, Venue, Leg, Environment,
Commit, Result and Artifacts. A result reads one of:
- `passed`;
- `failed`;
- `not run (<reason>)`;
- `skipped`;
- `blocked`;
- `out of scope (<decision>)`.

Only `passed` counts as passed. A `skipped` row is not passed (M2-DEC-3). An `out
of scope` row is not a blocker only when it names its decision. The Leg column
reads `required` (or is empty) or `recorded`. A `recorded` leg must still run; a
`failed` result there is kept and does not block (M2-DEC-4).

The Venue column reads `guarded`, `acceptance` or `later`; any other value is a
blocker. A row that ran (`passed` or `failed`, including a recorded leg's failure)
must record its Environment, a commit SHA and its Artifacts (M2-DEC-5). A named
`out of scope` row need not. A table whose header is not followed by a `| --- |`
separator row with one cell per column is refused as unreadable, so a data row is
never taken for the separator.

`records` checks the shape of every stage record of the story (status line, the
sec. 7.3 headings, the four tables and their columns). A record that reads
`closed` must also pass `close`, with `--built` for a build stage. It then checks
the story's `closure.md`:
- a `## Deliverables` table with Deliverable, Priority, State, Finishing stage or
  held-open item, and Proving scenarios;
- every deliverable of tech-spec sec. 3.2 by ID with its priority (no unknown ID,
  no missing one), the count and the P0/P1 split;
- a state of `not built`, `built` or `done`, where only the done-candidates may
  read `done` and every row that is not done names a finishing stage or `H-` item;
- a `## Held-open items` table with a row per held-open item;
- every state against the stage records (`closure/proof.go`, M2-C-3): every
  row's Built in must be the stage tech-spec sec. 3.2 builds it in
  (`Story.BuiltIn`); a `built` or `done` row needs that stage to pass
  `ready --built`; a `done` row also needs a proving `DH-E-*` scenario or
  `DH-T-*` local test named, every proving `DH-E-*` scenario with a counted (not
  `later`) row in a stage record, every such row passed with its evidence, its
  finishing column naming the stage whose closure proves it
  (`Story.Finishing`), every finishing stage closed (`close` passes, judged even
  when the cell omits it), and every `H-` item it names reading `closed`.

The story shapes (stages, build stages, deliverables, held-open items) are in
`closure/shape.go`. The golden `testdata/closure/expected.golden` covers `ready`
and `close --built` of DH-S-16 over the four record states, and
`testdata/closure/expected_s17.golden` the acceptance close of DH-S-17 (all 14
scenarios, the `copilot-cli` legs of DH-E-LLM-1, DH-E-LLM-3 and DH-E-VIEW-1
recorded) over the same four trees. To regenerate them, run
`go test -run 'TestStageClosureGolden|TestStageClosureS17Golden' . -update`; this is
refused when `CI` is set.

### DH-S-48 (`--story harness:DSH-M4`; Stage 10.5, M4-DOD-3, M4-SL-3)

`harness-gate ready|close --story harness:DSH-M4 --stage DH-S-48` uses the same
two steps and exit codes, but judges only the `## ClosureRecord` table of
`docs/stories/harness-DSH-M4/evidence/DH-S-48.md` (`closure.S48Ready`,
`closure.S48Close`). It runs no entry check and does not read `## Scenarios`, the
acceptance index or the Stage 1.1 obligations. `ready` passes when every required
row (`acceptance.S48Rows`) has one row that passed on a real run with its run id
and commit, and every macOS or Safari row reads the macOS return-stage result.
`close` also requires the status line to read `closed`. Its refusals are:
- `record-unreadable`: the record is missing, or its ClosureRecord table cannot
  be parsed;
- `not-yet-closed`: the line reads `open`;
- `closed-but-not-ready`: the line reads `closed` but a `ready` condition fails;
- `status-invalid`: the line is missing or unreadable.

DH-S-48 is an acceptance stage, so `--built` exits 2. Any other stage of
harness:DSH-M4 also exits 2 (`... has no closure check here (closes: DH-S-48)`),
because the gate does not model harness:DSH-M4 as a `closure.Story`.

### harness:DSH-M5 (`--story harness:DSH-M5`; M5 Stage 1.1, C238, D-M5-1)

harness:DSH-M5 is registered in `closure.Stories` (its eleven stages, DH-S-58 the
acceptance stage, a row per impl.md step, the M5 milestone) and `closure.Entries`
(harness:DSH-M4 closed: DH-S-48 on a ClosureRecord that passes close). Rule D-M5-1
judges it per stage and run kind, so `m5stage.go` dispatches its commands first.
- `entry` without `--stage` checks `closure.Entries[harness:DSH-M5]`: the condition
  counted guarded batches, stage closures and DH-S-58 runs wait for.
- `entry --stage DH-S-<n> [--run kind]` checks the impl.md entry line of the stage
  (`closure.M5StageEntries`) and rule D-M5-1: a `build` start, a `gate` row and a
  guarded `rehearsal` are admitted while DH-S-48 has no closed ClosureRecord; a
  stage `closure` record, a `counted` guarded record and any DH-S-58 or DH-S-59
  record but a gate row are refused, naming DH-S-48. A `rehearsal` of a stage that
  runs a guarded batch (DH-S-50, -52, -54 and -56, the stages of the
  `closure.M5GuardedBatches` keys) is admitted while stages of its entry line are not
  built, and prints each condition its counted run still waits for as
  `not counted: <condition>` (P-213); it never counts, every other run of the four
  still needs those stages built, and a rehearsal of any other stage is judged by its
  whole entry line. `--run` defaults to `run`
  for DH-S-58 and `build` otherwise. A prior M5 build stage is built once its
  open record gives every owed step a commit and records its manual checks and
  owner defaults (`closure.M5BuiltBlockers`); built never waits for a guarded or
  DH-S-58 scenario, a stage closure or built-through. DH-S-58 also needs S49..S57
  built and the guarded batches 50.9, 52.14, 54.7 and 56.10 complete: a record marked
  `Run kind: counted` whose every applicable guarded row passed or reads an
  excluded outcome (`dropped (environment unavailable: <service>)` with its preflight record
  named in the Preflight column or the Artifacts cell, `open (credential policy)`
  for the D-M5-3 list, macOS `not run`) and that the shared record check below
  passes. A rehearsal or a failed row, recorded leg or not, leaves the batch
  incomplete; a failed recorded leg also blocks an M5 stage close, DH-S-58
  included. An M5 exit set whose every row reads an excluded outcome leaves no
  scenario to pass, so it closes; earlier milestones still need one passed row.
  DH-S-59 needs DH-S-58 closed, and an M5 stage is closed for an entry line only
  when close accepts its record (`closure.M5CloseLinted`, evidence lint included);
  a record reading closed that close refuses is named with its blockers.
- Every M5 command judges a record with one check, `closure.M5Lint` (`m5Lint`):
  the evidence lint plus each excluded or failed row whose deliverables no design
  document names. `ready`, `close`, `records`, `milestone`, the entry's guarded
  batches (`closure.LintedBatchState`) and the held-open register all apply it.
- `ready|close --stage DH-S-<n> [--built]` apply `closure.M5Ready`/`M5Close`
  (every owed step with its commit, the guarded batch of the stage, D-M5-1) and
  that check, and list each deliverable an excluded or failed row leaves
  built, not done, per platform (from the `**Proves.**` lines and the
  `**Done when.**` clauses under each `### DH-D-...` heading of
  `docs/harness/areas` and `docs/harness/libs`). DH-S-58 is the acceptance stage.
- `guarded --batch 54.7` runs `DH-E-XFORGE-1`, `-2`, `-4`, `DH-E-SUBAGENT-7` and
  `-XFORGE-3`. Each worktree scenario logs `worktrees before`, `branches before`,
  `worktrees after` and `branches after`, each as `evidence: <listing>: <repository>:
  ...`, XFORGE-3 `pull request after` and `merge request after`, as `evidence:
  <listing>: ...`. The listings are owed for each repository a scenario names and by
  each route's subtest that logs one. On Linux the scratch directory (`TMPDIR`) must
  lie outside `/tmp`, which bubblewrap hides from the Git that removes a checkout.
  On Windows `TEMP` and `TMP` must name a short directory (`C:\t`): the control
  sockets of the web hosts of XFORGE-2 and -4 lie below it, and a socket's path ends at
  108 bytes. Its user needs full control of it (`icacls C:\t /grant "*<the user's SID>:(OI)(CI)F"`):
  under *Modify*, which a directory at a drive's root gives, `dsh sandbox prepare` fails.
  Each of the four outside services has one line of its own in the preflight record,
  `preflight: service:<name>: ...`, which never holds an input's value:
  - An input that is unset reads `<input> is unset: nobody provided it; <ids> start
    nothing`. The row is `dropped (environment unavailable: <service>)` for the first
    service that is missing, and the batch goes on. A named service whose scenario does
    not start for that reason reads `<input> is set; not asked: no scenario that needs it
    starts`.
  - A named service that fails its check reads `fail (preflight: <name>): <reason>`, a
    fixed text. The others are still asked, each with its own line; then nothing starts
    and no `dropped` row is recorded.
  - `codex` (`DH-E-SUBAGENT-7`) is `DSH_SCENARIO_CODEX_PATH`, the absolute path of a
    native, signed-in Codex at 0.153.4 or later. A shim (`.cmd`, `.bat`, `.ps1`), a script
    or an older version `names no supported Codex`, which drops the scenario. A file that
    cannot be read or gives no version fails. A supported one is asked for `login status`
    and then for one real answer: `codex exec --ephemeral --sandbox read-only` in an empty
    scratch directory, without `CODEX_API_KEY` and `OPENAI_API_KEY`, has five minutes to
    answer with a random word. Of its version only the numbers and an `alpha`, `beta` or
    `rc` suffix are printed.
  - `github-test-repo` and `gitlab-test-repo` (`DH-E-XFORGE-3`) are `DSH_GITHUB_TEST_REPO`
    and `DSH_GITLAB_TEST_REPO`: `gh` and `glab` are asked for `auth status` and `repo view`.
    Variables that would send `glab` to another host or turn its certificate check off,
    such as `GITLAB_API_HOST` and `GLAB_SKIP_TLS_VERIFY`, are overridden for the check.
  - `tls-proxy` (`DH-E-XFORGE-3`) is the recording proxy of the sharing scenarios,
    `DSH_TLS_PROXY_URL`. Once it is named, `DSH_EXTRA_CA_CERTS`, `DSH_SCENARIO_M5_PROXY_LOG`
    and `DSH_SCENARIO_M5_PROXY_PROBE` must be set too. The runner sends the probe through
    it, then one `api user` request of each client that passed its own check, and looks for
    each of them in the log.

  The proxy puts the method before each record's URL (`<METHOD> <URL>`, then the body),
  since that is what tells a read from a write. On Windows `gh` and `glab` trust only the
  system's certificate store, so the operator adds the proxy's authority there for the
  run. The scenario puts a forwarding proxy of its own before that one, which reads from
  the system (`/proc`, or `netstat` and `tasklist`) which program sent each request to a
  code host. The scenario signs `gh` out and in again.
- `guarded --batch 56.10` runs `DH-E-XINSPECT-4` in WSL only. It needs
  `DSH_VENDOR_CHAT_EXPORT`, the path of a real vendor chat export. Unset, it ends
  `dropped (environment unavailable: vendor-chat-export)`. Set but not an export with an
  image, a web search and a regenerated reply in three different conversations, or with a
  conversation that the plan imports and the preflight cannot read, it ends
  `fail (preflight: vendor-chat-export)`. Neither imports anything, and neither does a
  Claude Code route that is signed out or does not answer, which ends
  `fail (preflight: model-route-claude-code)`. The scenario imports
  through the web form and again with `dsh import chat` on one scratch home, then kills
  the host during a form import on a new home, at most three tries. It logs the
  conversations to import, each with its last change and the session that must store it,
  the skipped ones by id and reason, the owner's session list
  before and after as a count and a hash, and an entry for each import home: the paths
  written, the staging file of a killed import, the session list around each import, that
  of a killed one both before and after the restart, and that the home is gone. The gate
  fails the batch when a home holds other sessions than those of the conversations its
  imports owe, a restart changes the list, a path lies outside the home of its own step or try, a home has no
  removal line, no try counted or there were more than three, or the owner's list
  changed. The record holds no title, no text and not the archive's path. The person who
  provided the archive deletes it after the run.
- The evidence lint fails a record line holding a secret shape
  (`acceptance/secretscan.go`; named by line, never by value) and a row that ran
  outside the gate venue without a `Versions` (or `External versions`) and an
  `Account class` cell (TEC-5 rule 6, INV-M5-14).
- `records` checks the eleven records' shape, owed step rows and evidence lint,
  refuses a record marked `Run kind: counted` while DH-S-48 is not closed whatever
  its status line reads, and likewise any DH-S-58 or DH-S-59 scenario row with a
  result but a gate row (no DH-S-58 or DH-S-59 run is recorded while DH-S-48 is
  open, D-M5-1; an empty skeleton passes), and closes each closed record as `close` does; `milestone`
  needs DH-S-58 and DH-S-59 to pass that same close (evidence lint included) and the
  held-open register empty: H-15 and H-20
  close at step 50.8, H-16..H-18 at 52.13, each once its step has a commit and its
  stage's batch is counted from a record the shared check passes; H-19 is
  withdrawn (M5-DOD-6).

### Milestone (`harness-gate milestone`; impl.md sec. 3.3, Stage 9.2)

`harness-gate milestone [--root DIR]` judges the story's milestone predicate
(`closure/milestone.go`, `Story.Milestone`). For M2 the predicate is:
- DH-S-17 and DH-S-18 pass `close` in their mode (both are acceptance stages, closed
  without `--built`);
- every guarded scenario of DH-S-16 has a row that ran and passed. These are the
  Stage 6.12 / step 16.8 STORE-1, STORE-2, STORE-6 and FS-3 rows, plus any guarded
  scenario the index lists for it.

It exits 0 and prints the built-through the milestone reaches (DH-S-18). Otherwise
it exits 1 and lists every blocker. `records` also checks the `M2 reached:` line of
`closure.md`:
- it appears once and reads `yes` or `no`;
- `yes` holds only when the predicate passes and the index `built-through` has
  advanced to the milestone's stage.

### Nothing published (`harness-gate release`; M2-DOD-7, NG-7)

`harness-gate release [--root DIR]` checks that the story enables nothing for users:
- `.github/workflows/release.yml` and `.goreleaser.yaml` equal their copies at the
  story's base commit in `testdata/release_base.golden`. Each copy carries its git
  blob ID, which is recomputed, so the golden cannot drift with the file.
- No line of either file names `dsh`, `src/harness` or `cmd/dsh`.
- No other workflow runs on a tag push or a release, or uses goreleaser.
- The default egress set in `src/harness/internal/boot/profile/testdata/egress.golden`
  is empty for every default profile, including `headless` and `sdk`. The product
  test `TestDefaultProfilesSendNothing` computes that set and compares it with this
  golden, because this module cannot import the product.

The release tag and `release.yml` run checks are made against GitHub and are
recorded in `closure.md`; they are not committed state.

## Acceptance index (`test/harness/acceptance-index.yaml`)

Keyed by executing stage; each entry lists the authored `DH-E-*` IDs with their
authoring stage. `built-through` is the last closed story: IDs authored at or
before it must have a file. An optional `requires` list names the stages whose
behaviour a scenario authored ahead of them exercises; `preflight` refuses to run
it until `built-through` reaches every one, and none may come after the executing
stage. Every entry states its `credential` (`none`, `claude-session` or
`copilot-session`), the signed-in session it needs. Scenario files bind an ID to a test with a
`//dsh:scenario <ID>` line in the doc comment of a top-level `TestXxx`. The parser
(`acceptance/`) accepts only this shape, so no YAML dependency is needed:

```yaml
built-through: DH-S-1
stages:
  DH-S-16: []
  DH-S-17:
    - id: DH-E-LLM-3
      authored: DH-S-9
      credential: claude-session
      requires: [DH-S-11, DH-S-16]
  DH-S-18:
    - id: DH-E-TOOLCHAIN-2
      authored: DH-S-1
      credential: none
```

## Test traceability (`//dsh:test`, `trace-tests`; M1-G-CLOSE-9)

A test names the `DH-T` IDs it proves with a directive on the line directly
above its `func Test*`, `Fuzz*` or `Benchmark*` (the last line of its doc comment):

```go
// TestHomeIsPrivate: created directories are 0700 and files 0600.
//
//dsh:test DH-T-STORAGE-4, DH-T-STORAGE-14
func TestHomeIsPrivate(t *testing.T) { ... }
```

IDs are written in full and separated by commas. A **deferral** exists only where
impl.md defers the test, and is written in the package's `doc.go`:

```go
//dsh:test DH-T-TOOLCHAIN-1 later DH-S-16
package scenarios
```

`trace-tests` accepts it only when impl.md's DH-S-16 section names that ID and
DH-S-16 comes after the stage that requires it. This is not an exemption list
(QG-2): the plan's own text is the only thing that can defer a test. A directive
anywhere else (on a helper, a method, inside a body, a deferral on a test, a
doc.go line without `later`) is an error.

```sh
GOWORK=off go -C tools/harness-gate run . trace-tests --root ../.. [--stage DH-S-n]
```

For every step of DH-S-1 through `--stage` (default: the index's `built-through`)
it reads the `DH-T` IDs the step's own text names and those of the "Done when"
lines of the deliverables it links to, expanding the plan's shorthand (`` `-n` ``,
`to`, `through`, `..`). Each ID is listed at one step: the first whose own text
names it, else the first that links a deliverable naming it. It then scans every
`*_test.go` and `doc.go` below `src/` and `tools/` (all build tags; `testdata`,
`vendor` and hidden directories skipped) and prints, per step, the required,
tagged, deferred and missing IDs, the totals per stage and overall, and how the
tags were found. It exits 1 on a missing ID, a deferral impl.md does not back, a
misplaced directive or a broken deliverable link, and 2 when its inputs cannot be
read.

Tag forms accepted while the existing tests migrate (`acceptance/tests.go`):

| form | example | status |
|------|---------|--------|
| directive | `//dsh:test DH-T-X-1, DH-T-X-2` above the func | the convention |
| doc comment | `// TestX ... (DH-T-X-1, -2).` in the func's doc comment | legacy, migrates to the directive |
| body comment | `func TestX(t *testing.T) { // DH-T-X-1`, or a comment inside the body | legacy, migrates to the directive |

The `trace` gate runs the same check with the default stage (step 18.1.4): a
missing ID fails the gate with the lines the subcommand prints after `FAILED:`,
and the full report is printed above them. On a pass the gate prints one totals
line. The subcommand stays for the full report on a pass and for `--stage`.

The `scenario-index` gate also runs two plan checks of `acceptance/impl.go`
(13.6.4, 13.6.6). They are called through `acceptance.CheckBoundary` →
`CheckPlan`, which reads `docs/harness/impl.md` and
`docs/harness/trace/ledger.jsonl`; a root without either file fails.
- `CheckBuiltThrough`: the marker equals the largest n for which every step of
  DH-S-1..n is ticked in impl.md. Otherwise it names the first offending step.
- `CheckRule4Authoring`: a scenario whose ledger `proves` are all built by stage k,
  and which impl.md sec. 7.5 places in k's paired acceptance stage, is in the index
  once k is built.

## Own analyzers (`analyzers/`)

| analyzer | rule |
|----------|------|
| `nosleep` | no reference to `time.Sleep` in a `_test.go` file |
| `onespawn` | no `os/exec` import outside `internal/world/subprocess` (SP-12), and no `subprocess.Spec` literal without `Launch` (DH-D-EXEC-4); `_test.go` files are exempt |
| `cleanup` | a test that starts a goroutine, a listener (`net.Listen*`, `httptest.New*Server`) or a child process (`os.StartProcess`, `(*exec.Cmd).Start`) registers `t.Cleanup` (QG-5) |
| `fuzzcheck` | a package with a `//dsh:untrusted-parser` line in a non-test file has a `func FuzzXxx(f *testing.F)` in its own test files, a `seeds_test.go` (no `os` / `io/ioutil` import), every target seeds the `f` it receives through `f.Add` in `seeds_test.go` (directly or via the seeded parameter of a helper there, never through a local that shadows it), and every `f.Add` argument is compiled in -- literals of unnamed types, embed bytes, `seeds_test.go` data and pure stdlib calls (`bytes`, `strings`, `strconv`, ...; not `fmt`), never a call such as `readSeed()`, a write through a local or package-level alias (`alias := b; copy(alias, readSeed())`, `var alias = seed`, also through multi-hop chains in other test files; read-only chains, number/string copies and same-named variables of other scopes are fine) or a shadowed `true`/`nil` (QG-6, DH-ADR-TOOLCHAIN-3; rules in `analyzers/fuzzseeds.go` and `src/harness/internal/testkit/README.md`) |
| `rootcall` | no use of `(*cordis.Context).Root` -- call, method value or method expression -- outside `src/go/cordis` (DH-ADR-TOOLCHAIN-8) |
| `typeassert` | no unchecked `x.(T)` (anything but `v, ok := x.(T)` and a type switch) in a non-test file, and no `unsafe` import in any file (DH-ADR-TOOLCHAIN-8). Test files may assert unchecked: a failed assertion panics inside the test and fails it, which is what a checked one would do (owner decision, 2026-11-22) |
| `scenarioimport` | a `_test.go` file that imports the scenario helper `internal/testkit/scenario` imports no other `src/harness/internal/...` package but the test kit's `internal/testkit/launcher`: a scenario drives the built binary, the standard library and `src/sdk/...` (architecture.md sec. 3.4 rule 5; DH-D-UTIL-8). The scenarios written before the helper move to it one by one, each clean under the check as it does |
| `lintignore` | every `//lint:ignore` names a known check and gives a reason; no `//lint:file-ignore` (DH-ADR-TOOLCHAIN-8) |

Built and tested, not yet run by the vet gate (`analyzers.Pending`): each joins
`analyzers.All` in the change that leaves the tree clean under it (DH-ADR-TOOLCHAIN-8).

| analyzer | rule |
|----------|------|
| `errdiscard` | an `error` result assigned to `_` (`_ = f()`, `v, _ := f()`, `var _ = f()`) or dropped by a call, `defer` or `go` statement, in non-test code |

`errdiscard` is narrowed to where a dropped error can hide a defect (owner decision,
2026-11-22): `_test.go` files are not checked (a test fails on the behaviour it
asserts, and a teardown error has no caller); `fmt.Print*` and `fmt.Fprint*` are
exempt (they return only the writer's error, which the writer's owner sees on its
next write, `Flush` or `Close`); the `Write*` methods of `*bytes.Buffer` and
`*strings.Builder` are exempt (their error is always nil); and a deferred `Close` of
a read-only handle is exempt -- a file opened with `os.Open`, `(*os.Root).Open` or
`os.OpenFile(..., os.O_RDONLY, ...)`, or any value that can `Read` but not `Write`,
such as an `http.Response` body -- because closing what was only read loses no
data. A `Close` of anything written is still reported: there the error is where a
failed write surfaces. Narrowed, it reports 268 sites in the product modules, so it
stays pending until they are fixed or reason-annotated (plan stage 13.5).

The same binary is the vet tool: started with `HARNESS_GATE_VETTOOL=1` it runs
`unitchecker.Main` over the analyzers. Their fixtures live in
`analyzers/testdata/src` and are checked with `analysistest`.

### Site exceptions (`lintignore`)

A finding of an own analyzer or of staticcheck is accepted only by a directive at
its site that names the check and says why (DH-ADR-TOOLCHAIN-8, M1-G-TOOL-7):

```go
import (
	//lint:ignore typeassert reading an ACE's SID (GetAce) needs unsafe.Pointer at SidStart
	"unsafe"
)
```

It is staticcheck's own form, matched the same way: the directive belongs to the
statement it stands above (or trails) and suppresses the named checks on the line
where that statement starts. A directive without a reason, without a check or with
an unknown check is a `lintignore` finding and suppresses nothing;
`//lint:file-ignore` is always a finding. `analyzers.Exceptions` reads every Go
file of the modules, whatever its build tags, and the vet gate prints the total, for
example `exceptions: 3 (U1000 1, errdiscard 1, typeassert 1)`. A reasoned directive
at a site is not an exemption list: nothing outside the code records a violation,
except the vet baseline below.

### Vet baseline

`vet-baseline.txt` lists the own-analyzer findings that were on main when the owner
accepted them (DH-ADR-42, 2026-12-04). Each line is `count<TAB>file<TAB>message`: the
file may have up to `count` findings with that message, at any line. The vet gate
prints each finding beyond the list in `file:line:col: message` form, then
`vet baseline: N new, K known (...), R fixed and removable`, and fails when N is
not 0. When a file has more findings with one message than its entry allows, all of
them are printed, because the list does not record lines.

The list only shrinks. After fixing findings, run

```sh
GOWORK=off go -C tools/harness-gate run . vet-baseline --root ../..
```

It vets for Linux, macOS and Windows (a lane only sees its own system's files),
lowers or removes the entries of fixed findings, never adds one, and exits 1 when
findings beyond the list remain. `--grow` also records them; that accepts new
violations and needs the owner's approval. A tree without the file has an empty
list, so the gate is as strict as it was before DH-ADR-42.

`fuzzcheck` decides over a whole package: `go vet` hands it a package together
with its in-package `_test.go` files. A loader that also yields the package without
its tests (`go/packages` with `Tests`, as `analysistest` uses) is skipped for that
variant when test files of the package exist on disk, and the test variant is
judged instead. `TestFuzzCheckRunsInVetGate` proves the rule through the real
`go vet -vettool` path.

## Test layers and build tags (DH-ADR-TOOLCHAIN-4)

The `replay` and `scenario` build tags (`LayerTags`) mark the layers the keyless
gate never runs: `*_replay_test.go` and `*_scenario_test.go` files carry
`//go:build replay` / `//go:build scenario`. The `test` and `coverage` gates (and
the `go list` the coverage gate plans with) pass `-tags=`, an explicit empty tag
list that overrides any `-tags` in `GOFLAGS`, so neither layer can run in, fail or
pass the default gate. `testdata/layer-tagged` holds an always-failing test of each
layer; the gate passes on it, and `go test -tags scenario` (or `replay`) fails.

The `bench` tag (`BenchTag`) marks the benchmark files (`*_bench_test.go`,
`//go:build bench`) run by hand with `go test -tags bench -bench`. No gate runs
them, but the `vet` and `staticcheck` gates compile and check them in their
layer run (`-tags=replay,scenario,bench`), so a bench file that does not build,
breaks an analyzer rule or has a staticcheck finding fails the gate.

## Race detector (QG-4)

`-race` needs cgo and so a C compiler (`go env CC` on `PATH`; on Windows e.g.
MSYS2 UCRT64 `gcc`, EN-6). The test gate checks for it first; a lane where `-race`
cannot run is a **failure** of the `test` gate, never a skip.

## Virtual time in tests (`testing/synctest`)

Tests never wait on the wall clock — the `nosleep` analyzer rejects `time.Sleep`
in test files. Code that waits on timers, tickers or timeouts is tested inside a
`testing/synctest` bubble, where time is virtual and advances only when every
goroutine of the bubble is durably blocked:

```go
func TestRetryBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- retry(ctx, time.Second) }()
		synctest.Wait() // every goroutine of the bubble is blocked on virtual time
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}
```

The convention:

- Wrap the test body in `synctest.Test(t, func(t *testing.T) { … })`.
- Advance time by blocking: let the code under test wait on its own timer, then
  call `synctest.Wait()` to block until every goroutine of the bubble is idle, and
  assert. A whole hour of timeouts runs in microseconds and deterministically.
- Never `time.Sleep` to "give a goroutine a chance"; wait on an explicit signal
  (channel, `sync.WaitGroup`, `synctest.Wait`).
- Everything a bubble starts must finish inside it; register `t.Cleanup` for what
  outlives a step (the `cleanup` analyzer).

## Waiting and releasing in tests (M1-D-GATE-24)

The owner chose option A on 2026-11-22 (`docs/stories/harness-DSH-M1/decisions.md`,
M1-D-GATE-24). **Why it matters:** a test that sleeps passes or fails with the
host's speed, and a test that leaves a goroutine blocked holds memory, files or a
port until the test binary exits and can break a later test in a shuffled run. The
rules below make every wait deterministic and every start released, so the `vet`
gate can enforce them without exceptions.

**The rules.**

1. `nosleep` is strict: no `time.Sleep` in a `_test.go` file, inside a
   `synctest` bubble or not. The analyzer has no allow-list and is never silenced;
   where it is wrong, the analyzer is fixed with an `analysistest` fixture (QG-2).
2. No settle wait outside a bubble: `select { case <-x: ...; case <-time.After(d): }`
   used to show that something did *not* happen is a sleep under another name. Use
   P-V, so "nothing more can happen" is `synctest.Wait()`, not a guess at `d`. A
   `time.After` that only bounds a wait which should succeed (`Within`, a
   `receive` helper's timeout) is fine.
3. A cleanup must **unblock, then join**. Waiting for a goroutine that is still
   blocked on the test's gate hangs the cleanup; releasing a gate without waiting
   leaves the goroutine running past the test. Both halves are required, and the
   join is bounded so a stuck goroutine fails the test instead of hanging it.
4. One named poll helper exists, for facts with no in-process signal: a real child
   process or another process's log. Everything else waits on a signal or on
   virtual time.

**The fix patterns.**

| pattern | when | what it looks like |
|---------|------|--------------------|
| P-C (cleanup) | a test starts a goroutine, listener or child process | register the release right after the start: `t.Cleanup(func() { unblock(); <-done })`, where `unblock` closes a gate, cancels a context or disposes a root (safe to call twice: `sync.OnceFunc`), and `done` is the goroutine's own exit signal (`defer close(done)`) |
| P-V (virtual time) | the code under test waits on a timer, or the test must show that something did not happen | wrap the test in `synctest.Test`; `synctest.Wait()` replaces a settle sleep, and `<-time.After(d)` inside the bubble is virtual |
| P-S (signal) | a test polls in-process state | replace the poll with an explicit signal: a channel the code sends on, a test hook, or a process's `done` channel |
| P-F (fuzz seeds) | a `Fuzz*` target of an untrusted parser | move the `f.Add` seeds into `seeds_test.go` as a Go slice with an `add<Target>Seeds(f)` helper (the `fuzzcheck` rules above) |

```go
// P-C with P-V: the cleanup releases the gate, then joins the goroutine.
synctest.Test(t, func(t *testing.T) {
	gate, done := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(func() { unblock(); <-done })
	go func() { defer close(done); fiber.Dispose() }() // blocks on a cleanup waiting for gate
	synctest.Wait()                                     // every goroutine is blocked: Dispose has not returned
	// ... assert that Dispose is still waiting ...
	unblock()
})
```

`src/go/cordis/join_test.go` (`goJoined`, `closeOnce`) packages P-C for the cordis
tests: it starts the goroutine, registers "unblock, then join within `Timeout`"
and returns the goroutine's `done` channel.

**The poll helper** is `src/harness/internal/testkit/procwait`:

- `procwait.Until(ctx, t, fact func() bool)` checks `fact` at once and then every
  `procwait.Interval` (10 ms) until it holds, and fails `t` when `ctx` ends first;
- `procwait.Poll(ctx, fact) error` is the same wait returning the error (wrapping
  the context's cause) instead of failing the test;
- a context without a deadline is bounded by `procwait.DefaultTimeout` (30 s).

It is for facts only another process can make true -- a child has written its pid
file, another process's log holds a line. It is not for in-process state, which
has a signal (P-S). Its own tests run on virtual time and never sleep
(`procwait_test.go`, DH-T-TOOLCHAIN-8).

**The `cleanup` analyzer and fields.** A listener assigned to a field
(`cs.Server = httptest.NewServer(...)`) is recorded under the root variable `cs`,
so `t.Cleanup(cs.Close)` releases it (M1-G-GATE-5; fixture
`analyzers/testdata/src/cleanup/field_test.go`, `TestCleanupFieldAssignedListener`,
DH-T-TOOLCHAIN-8).

## Coverage across processes (QG-3)

The coverage gate owns one `GOCOVERDIR` per module and, for every package with
tests, runs

```sh
go test -c -tags= -cover -covermode=set -coverpkg=./... -o <tmp>/bin/pkgN.test <pkg>
GOCOVERDIR=<tmp>/covdata <tmp>/bin/pkgN.test -test.count=1 -test.timeout=10m -test.skip='^TestBudget' -test.gocoverdir=<tmp>/covdata   # in the package directory
```

then merges everything in that directory with

```sh
go tool covdata textfmt -i=<tmp>/covdata -o=<tmp>/covdata.out
```

`covdata` joins the profiles of *different* binaries package by package — the test
binary, every re-executed copy of it and every separately built `-cover` helper.
(`go test -cover`'s own report keeps only the test binary's profiles, so a helper
binary's statements would be lost.) A package without test files gets its 0%
entries from `go test -cover -coverprofile`, so none escapes the floor. Only the
packages `go list ./...` reports are judged (`OfPackages`): a helper program under a
`testdata` directory also writes counters for its own `main` package, but it is
not a package of the module. Every
package under 85% of statements fails the gate, with one temporary exception:
`CoverageDebt` (`coverage.go`). The owner approved it first on 2026-11-24 for the M2
packages under 85% when the lanes first reached this gate (paid off by #125), and
again on 2026-12-06 (#568) for the packages that fell under 85% while test-gate
failures hid this gate. Each is pinned at its measured coverage, so it cannot slip
further. A key ending in `@<GOOS>` holds its package on that platform only, for a
package under 85% on one lane and over it on the other. The gate prints every entry
(`coverage: DEBT ...`) and fails an entry whose package reaches 85% on a lane the
entry holds, so the list only shrinks.

A test binary run directly has no default timeout (only `go test` applies one), so
the gate passes `-test.timeout` (`Config.TestTimeout`, default 10m, `go test`'s own
default) and backs it with a process deadline one minute later. A blocked test
fails the `coverage` gate naming the test that was running
(`test timed out: TestBlocked`, `testdata/coverage-blocked`) instead of hanging the
runner.

Children every test process starts inherit `GOCOVERDIR`. For their counters to be
collected:

- a test that re-executes its own binary runs the child through `m.Run` and passes
  `-test.gocoverdir=` + `os.Getenv("GOCOVERDIR")` (a test binary writes no counters
  on a bare `os.Exit`);
- a separately built helper binary is built with `go build -cover -covermode=set`
  (the mode must match for `covdata` to merge) and writes its counters on exit;
  the test kit's `launcher.Build`, which builds dsh and every helper program a test
  runs, adds both flags whenever `GOCOVERDIR` is set.

`testdata/coverage-child` exercises both: its package reaches 100% only with both
children merged, and 70% without either (`TestCoverageMergesChildProcesses`).

### Changed packages (`changed-coverage`, P-79 (B))

```sh
GOWORK=off go -C tools/harness-gate run . changed-coverage --root ../.. [--base origin/main] [--limit 10m] [--complete]
```

A fast check for a branch, like `--through`: it is never a gate and never a full
gate pass. It is not in the gate list, and nothing under `lanes/` runs it (P-79 (B)
6). It is meant to run in Forge's build gate after `--through staticcheck`, once the
operator adds it there after Stage 3.14 merges (P-79 (B)); nothing in this repository
wires it in. The default `--limit` below is sized for that (`changedcov.go`).

Flags: `--root`, the repository root (default `../..`); `--base`, the ref whose
merge base with `HEAD` the branch is compared with (default `origin/main`);
`--limit`, the deadline of the whole command (default `changedDefaultLimit`, below);
`--complete`, which turns off the early stops so every judged figure is complete.

**Which packages.** It takes `B = git merge-base <base> HEAD` and lists the changed
paths with `git diff --name-only --relative --no-renames -z B`, run in `--root`.
`--relative` makes the paths relative to `--root` and leaves out those outside it, so
a `--root` below the top level of its git repository (a single module such as
`src/harness`) still finds its changed packages. `--no-renames` lists both sides
of a move: with rename detection `git diff --name-only` lists only the destination,
and a package that loses a file to another would not be measured. A path's package
is the directory that holds it or, for a path inside a `testdata/` directory, the
directory that holds that `testdata/`. It counts only when it lies in a product
module (`src/go`, `src/sdk`, `src/harness`; on a single-module `--root`, that module)
and `go list -tags= ./...` lists that package for the module. So a deleted file
counts while its directory is still a package, and a document in a directory
without a package counts for none. A branch that changes no package prints
`changed-coverage: no changed package` and exits 0. Its discovery runs only the
toolchain probes every gate run starts with (`go version` and `go env GOROOT`,
`ResolveToolchain` in `toolchain.go`), `git merge-base`, `git diff` and
`go list`. It builds and runs no test binary.

**How they are measured.** Exactly as the coverage gate measures them, by the same
functions of `gates.go` (`coverBinary`, `mergeCoverData`, `untestedProfile`): the
same build flags, budget-test skip, `GOCOVERDIR` and `-test.gocoverdir`,
`covdata textfmt` merge and 0% profile of a package without tests. Per module it runs
each changed package's own test binary first, then those of the packages whose test
binaries link a changed package (`go list -tags= -test -deps`), then every other
test binary of the module, merging after each. Each package is judged by
`CheckCoverageDebt` with `CoverageFloor`, `CoverageDebt` and `runtime.GOOS`.

**Complete and partial figures.** Merged counters only add up, so a package's figure
only rises as more binaries run, and equals the gate's once every test binary of its
module has run. A package's runs therefore stop early only where the gate's verdict
is already certain:

- a package without a `CoverageDebt` pin stops once it reaches 85%, which the gate
  passes too; its figure is *partial*, a lower bound of the gate's, printed
  `changed-coverage: <package> >= <percent>% floor <floor> partial (<n> of <m> test binaries)`;
- a pinned package stops early only at 85% or more, which the gate fails, naming
  the `CoverageDebt` entry to remove; under 85% it waits for every binary, because a
  later one may still lift it to 85%;
- every other package runs until every test binary of its module has run: its
  figure is *complete*, the gate's figure and verdict for the same tree, printed
  `changed-coverage: <package> <percent>% floor <floor> complete`.

`<floor>` is 85 or the package's pin. `--complete` turns off the two early stops.

**Not judged.** A package whose verdict is not yet certain when the deadline ends
the runs is printed `changed-coverage: <package> not judged (limit)`, and one a
failed test binary was run for `changed-coverage: <package> not judged (test binary
<pkg>.test failed)` (the `test` gate reports that failure). Neither fails.

**`--limit`.** One deadline for the whole command, from its start to its last line,
in two phases. If it expires during discovery (the toolchain check, `git merge-base`,
`git diff`, `go list`), the command prints
`changed-coverage: not judged (limit during discovery)` and exits 0, having built and
run no test binary, within 30 seconds of the expiry: every discovery command, the
toolchain's `go version` and `go env GOROOT` included, is read for at most 10 s once
the deadline has ended its process, even when a child of it still holds its output
pipe. If it expires during the runs, it ends the running process at
once, prints each undecided package as `not judged (limit)` and returns within 30
seconds of the expiry: a child's output is read for at most 10 s once its process is
ended (`changedWaitDelay`), and nothing else starts. Running out of time never makes
the command fail.

**Exit codes.** 1 when a judged package is under its floor or pin, or is pinned and
at 85% or more; a `changed-coverage: FAILED:` line then lists each such failure,
naming the package. 0 otherwise. 2 on a usage or setup error.

**The default limit (P-79 (B) 5).** Once the operator adds this command (P-79 (B)),
Forge's build gate will run
`GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck` and
then this command, so both will share the build gate's time limit `L`. `L` is 40 minutes:
answer (A) to Open Question `forge-build-gate-limit` (2026-12-15). `T_s`, the time
of the `--through staticcheck` command, is taken as P-86 (1) says: the largest time
in Forge's own build-gate logs of Stage 3.14's iterations 1 to N in which that
command exited 0, rounded up to the next whole minute, never a run timed on the
shared host. `changedDefaultLimit` is
the smaller of 10 minutes and `L - T_s - 3m30s` (3 minutes for process start and
Forge's own steps, 30 s for the shutdown bound), rounded down to whole minutes:
10 minutes whenever `T_s` is at most 26m30s. Then `T_s` plus any run is at most
`L - 3m`. The default is benchmarked on three stage-sized diffs, the squash commits
of #707, #721 and #723 against their first parents. A benchmark run is valid only
when its exit code is 1 exactly when a judged package fails a coverage rule (and it
names each), 0 otherwise; it prints no `limit during discovery` and no
`no changed package` line; it prints exactly one line per expected package (the
packages of `git diff --name-only --no-renames -z <commit>~1 <commit>` mapped as
above, recorded before the run) and no other, each a `complete` or `partial` figure
with its floor or `not judged (<reason>)`; and it ends within the default plus 30
seconds, with `T_s` plus its time at most `L`. Those diffs change packages under
their floor, whose verdict needs every test binary of `src/harness`, so
`not judged (limit)` lines are expected there.

Measured times (P-79 (B) 5, P-86), Windows lane host (XD003).

`L` = 40 minutes, answer (A) to Open Question `forge-build-gate-limit`.

`T_s` (P-86 (1)): the cutoff N is 4. Iteration 5 set `changedDefaultLimit`, and
iteration 4 was the last one whose Forge build-gate log had finished by then
(P-86 (1a)).

| Iteration | P-86 (1a) disposition | Forge build-gate log lines |
|---|---|---|
| 1 | `included`, 12m32.3s, rounded up to 13m | `harness-gate: PASS vet (7m52.742s)`, `harness-gate: PASS staticcheck (4m39.607s)`, `harness-gate: PASSED all 3 gates` (`.forge/logs/build-1-639329590783838937.log`) |
| 2 | `not run` | the generator stopped (`generator-inactive`); no commit, no build gate |
| 3 | `log unavailable` | commit `3ef73d6d`; its build-gate log is no longer in the worktree's `.forge/logs` |
| 4 | `log unavailable` | commit `833c09ff`; same |

The iteration-1 quote is the log's last 25 lines, which give no total wall time and
no `gofmt` time. The 12m32.3s is the sum of the two gate times reported there. A
`gofmt` gate of up to 27 s still rounds up to 13m, and it took 7.6 s in the host-load
run below. `T_s` = 13m, the largest (and only) `included` time.

Outside the measurement window (P-86 (1a)): iteration 5's log (commit `f23bd9b1`,
`.forge/logs/build-5-639329843116607458.log`) finished after the default was set.
It reports `harness-gate: PASS gofmt (4.956s)`, `harness-gate: PASS vet (3m31.263s)`,
`harness-gate: PASS staticcheck (2m28.817s)` and `harness-gate: PASSED all 3 gates`,
and it changes nothing set above.

`changedDefaultLimit` = min(10m, 40m - 13m - 3m30s = 23m30s) = **10m**.

Host-load run, not `T_s` (P-86 (1a)): the agent's own run of the same command on
`488c8d45` plus that iteration's diff exited 0 in 39m58s (gofmt 7.6 s, vet
31m14.6s, staticcheck 7m51.3s). It ran on 16 of the host's 32 cores
(`GOFLAGS=-p=16`, `GOMAXPROCS=16`, affinity `0xFFFF`) while other stages ran. It
sets nothing.

Benchmarks (P-86 (4)): branch binary built from `5b1a29ca`, run under the 10m default
on the same host, with `GOFLAGS=-p=16`, `GOMAXPROCS=16` and affinity `0xFFFF`.
Each runs `harness-gate.exe changed-coverage --root <worktree> --base <commit>~1`:

| PR | Commit | Expected packages | Exit | Time | `T_s` + time (≤ 40m) | Valid |
|----|--------|-------------------|------|------|----------------------|-------|
| #707 | `0a529e9e` | 14 | 0 | 600.3 s (≤ 630 s) | 780 s + 600.3 s = 1,380.3 s | yes |
| #721 | `1ede2346` | 10 | 0 | 600.1 s (≤ 630 s) | 780 s + 600.1 s = 1,380.1 s | yes |
| #723 | `8f6d14f6` | 12 | 0 | 431.8 s (≤ 630 s) | 780 s + 431.8 s = 1,211.8 s | yes |

All three runs are valid by P-79 (B) 5:
- no judged package failed a coverage rule, and each exited 0;
- none printed `limit during discovery` or `no changed package`;
- each printed exactly one line per expected package and no others;
- each ended within 630 s, and each combined time is under 2,400 s (40m).

The import paths below are shortened to the part after
`github.com/smartpcr/agent-plugin/src/harness/internal/`. Every other line of
the output is `changed-coverage: <import path> <result>`.

#707 expected set, all under `src/harness/internal/`: `archtest`, `boot/builtin`,
`boot/catalog`, `boot/profile/bundles`, `cli/output`, `connect/connector`,
`connect/connector/cliaccount`, `connect/connector/hosted`,
`connect/connector/skillset`, `connect/mcp`, `connect/mcp/oauth`,
`storage/retention`, `testkit/fakeoauth`, `testkit/stubmcp`. It printed one line per
expected package and no others. There was no `limit during discovery` or
`no changed package` line:

```text
archtest                       >= 96.1% floor 85 partial (1 of 337 test binaries)
boot/builtin                   not judged (limit)
boot/catalog                   not judged (limit)
boot/profile/bundles           not judged (limit)
cli/output                     not judged (limit)
connect/connector              not judged (limit)
connect/connector/cliaccount   not judged (limit)
connect/connector/hosted       not judged (limit)
connect/connector/skillset     not judged (limit)
connect/mcp                    not judged (limit)
connect/mcp/oauth              not judged (limit)
storage/retention              not judged (limit)
testkit/fakeoauth              not judged (limit)
testkit/stubmcp                not judged (limit)
```

#721 expected set, under `src/harness/internal/`: `archtest`, `boot/builtin`,
`boot/catalog`, `boot/profile`, `boot/profile/bundles`, `media/browser`,
`testkit/scenarios`, `testkit/stubmcp`, `testkit/stubmcp/cmd/stub-mcp`,
`x/browsermcp`. It printed one line per expected package and no others, with no
discovery-limit line:

```text
archtest                       >= 96.1% floor 85 partial (1 of 327 test binaries)
boot/builtin                   not judged (limit)
boot/catalog                   >= 96.1% floor 85 partial (3 of 327 test binaries)
boot/profile                   >= 91.3% floor 85 partial (4 of 327 test binaries)
boot/profile/bundles           not judged (limit)
media/browser                  >= 87.1% floor 85 partial (8 of 327 test binaries)
testkit/scenarios              not judged (limit)
testkit/stubmcp                not judged (limit)
testkit/stubmcp/cmd/stub-mcp   >= 89.6% floor 85 partial (8 of 327 test binaries)
x/browsermcp                   not judged (limit)
```

#723 expected set, under `src/harness/internal/`: `boot/builtin`, `boot/catalog`,
`boot/profile`, `boot/profile/bundles`, `connect/mcp/fleet`, `media/computer`,
`media/computer/tools`, `testkit/scenario`, `testkit/scenarios`, `testkit/stubmcp`,
`testkit/stubmcp/cmd/stub-mcp`, `x/computermcp`. It printed one line per expected
package and no others, with no discovery-limit line.

The `boot/profile` test binary failed at that commit
(`--- FAIL: TestBuiltinProfilesCompose`,
`builtins_test.go:106: optional bundle x.browser-mcp switched on: mcp: injects host.sharing, which has no declared provider`).
The coverage of every package not yet decided was then uncertain, so the runs
stopped and left those packages `not judged` with that binary as the reason.
`boot/catalog` had already reached its floor:

```text
boot/builtin                   not judged (test binary .../boot/profile.test failed)
boot/catalog                   >= 96.1% floor 85 partial (2 of 328 test binaries)
boot/profile                   not judged (test binary .../boot/profile.test failed)
boot/profile/bundles           not judged (test binary .../boot/profile.test failed)
connect/mcp/fleet              not judged (test binary .../boot/profile.test failed)
media/computer                 not judged (test binary .../boot/profile.test failed)
media/computer/tools           not judged (test binary .../boot/profile.test failed)
testkit/scenario               not judged (test binary .../boot/profile.test failed)
testkit/scenarios              not judged (test binary .../boot/profile.test failed)
testkit/stubmcp                not judged (test binary .../boot/profile.test failed)
testkit/stubmcp/cmd/stub-mcp   not judged (test binary .../boot/profile.test failed)
x/computermcp                  not judged (test binary .../boot/profile.test failed)
```

## Performance budgets (QG-7)

Budget tests are named `TestBudget*` and their budgets are constants compiled into
the test. The `test` gate runs them under `-race` with every other test, so a race
in a budget test fails there (`testdata/budget-race`); a budget test must therefore
also pass under the race detector (skip only the *measurement* assertion when
built with `-race`, e.g. through a `//go:build race` constant, never the code
path). The `coverage` gate leaves them out. The `budget` gate runs them alone,
uninstrumented, with every `DSH_*` and `GO*` variable removed from the child
environment (only the locations `GOROOT`, `GOPATH`, `GOMODCACHE`, `GOCACHE`,
`GOTMPDIR` are kept, and `GOWORK=off`, `GOTOOLCHAIN=local` are set), so no
override can relax a budget. "Alone" also means alone on the host: the gate
builds only the packages whose test files declare a test `-run '^TestBudget'`
selects, and runs `go test -count=1 -p=1 -run '^TestBudget' <those packages>`,
so no other package's compile, link or test runs while a budget is timed. With
`./...` and the default `-p`, a 4-vCPU `windows-latest` runner was still linking
other test binaries during `TestBudgetDirSourceFirstMatches`'s first search,
which then missed its 3 s budget by 0.2-0.4 s.

## Seeded-violation modules (`testdata/`)

| module | fails at |
|--------|----------|
| `race-seeded` | `test` (a data race) |
| `budget-race` | `test` (a data race inside `TestBudgetRacy`) |
| `unformatted-file` | `gofmt` (`add.go` is deliberately unformatted) |
| `untidy-module` | `modules` (a reasoned but unused `require golang.org/x/mod`; `go mod tidy -diff` prints its removal) |
| `coverage-40pct` | `coverage` (`example.com/cov40/p` at 40%) |
| `coverage-blocked` | `coverage` (`TestBlocked` never returns; the binary's `-test.timeout` fires) |
| `coverage-child` | passes `coverage` only with both child processes' profiles merged |
| `budget-exceeded` | `budget` (`TestBudgetX` honours `DSH_BUDGET_RELAX` unless cleared) |
| `cross-broken` | `cross-compile` (`windows/arm64` only) |
| `cross-cgo` | `cross-compile` (all six builds pass; every target fails the cgo listing on `internal/fast`) |
| `layer-tagged` | passes `test` and `coverage`: its always-failing `replay` and `scenario` tests are excluded |
| `fake-go` | not a gated module: a `go` command that answers `go version go1.99.0`, put first on `PATH` to prove the setup failure of an off-floor toolchain |
| `staticcheck-seeded` | `staticcheck` (`if x == x`, SA4000) |
| `vuln-stdlib` | the `vulncheck` gate against the fake database `vulndb/` (a file database that lists `strings.ToUpper` as vulnerable before go1.99.0, advisory `GO-2099-0001`); `linters_test.go` runs the gate on it directly, offline |

`gates_test.go` copies each into `t.TempDir()`, runs a freshly built
`harness-gate` against it and checks the named gate, the non-zero exit and that no
later gate started.

## Lanes

A commit is proved on two local lanes, Windows native and Linux under WSL, by one
script per lane (M1-G-GATE-20, M1-G-TOOL-12). The hosted CI lanes are regression
signals; the evidence of record is a lane run's evidence file.

```sh
~/src/agent-plugin/tools/harness-gate/lanes/wsl.sh      # in the WSL distribution
pwsh -File tools/harness-gate/lanes/win.ps1             # on the Windows host
```

### The lane lock (`lanerun`, P-44 (2), (3))

The lanes of every stage share one Windows machine, so every lane run, first
run or rerun, runs under the lane lock, tried once with no wait (P-62 (B)):

```sh
git worktree add --detach <dir> origin/main
GOWORK=off go -C <dir>/tools/harness-gate build -o <bin>\harness-gate.exe .
<bin>\harness-gate.exe lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --ticket <sha7>-<lane> \
  --wait 0s --hold 240m --log <lanerun log> -- <lane command...>
```

The launcher is built from `origin/main` (P-90 (C3)): every runner builds it
once per iteration from a fresh worktree of `origin/main`, as above, and runs
that binary around the lane started in its own fresh worktree. `--ticket` is
`<sha7>-<lane>` of the commit the lane runs on (P-90 (C7)). A refused try is
not an attempt, and the runner commits its log by the refusal's exit:

| Exit | Refusal | Committed log |
|---|---|---|
| 121 | the lane lock is busy | `lockbusy-<lane>-<sha7>-<stamp>.txt` |
| 124 | the lane lock is free, but it is another ticket's turn (P-90 (C2)) | `lockturn-<lane>-<sha7>-<stamp>.txt` |
| 125 | the queue lock stayed busy for 10 s (P-90 (C1) (c)) | `lockturn-<lane>-<sha7>-<stamp>-busy.txt` |

None of the three is an attempt: `laneAttempts` and `lanediag --check` do not
count them. A 121 or a 124 is followed by P-64 (1)'s lookup, and is one of
P-64 (4)'s six held refusals only when the lookup finds a holder. A 125 is
neither a held nor a turn refusal: it makes no lookup and the iteration ends
undeclared, and two consecutive `-busy` logs of one commit and lane are a fault
of the queue. The runner tries again in a later iteration; no process sleeps,
polls or waits for the lock (P-62 (B2), P-90 (C5)).

1. **Set-up.** Without a valid `--ticket` it ends with exit 120 and
   `lanerun: lock error: --ticket required with --lock`. It reads its own build
   commit (`vcs.revision` of `runtime/debug.ReadBuildInfo`) and refuses with exit
   120 and `lanerun: lock error: build: no clean vcs.revision` when it is missing
   or `vcs.modified` is `true`; otherwise its first log line is
   `lanerun: build <full commit hash>` (P-90 (C4)). It makes the lock's parent
   directory and opens the lock file for reading, creating it if missing. Any
   error ends it at once with exit 120 and
   `lanerun: lock error: <operation>: <error>`; the command never starts.
2. **Acquire.** Each try goes through the ticket queue (below): it tries an
   exclusive, non-blocking `LockFileEx` (`flock` on Unix) under the queue lock.
   A busy lane lock is the only refusal retried, every 30 seconds; a lock still
   busy after `--wait` ends it with exit 121 and
   `lanerun: not acquired within <w>`. A free lock that is another ticket's turn
   ends it at once, whatever `--wait`, with exit 124,
   `lanerun: turn of <sha7> <lane> until <window end>` and
   `lanerun: queue <ticket> <first stamp>; ...`. A queue lock still busy after
   10 s ends it with exit 125 and `lanerun: queue busy after 10s`, having read
   and written nothing. The command never starts in any of these.
   **Standing launch** (`--stand <d>`, P-172 (1)). With `--stand`, a try
   refused because the lane lock is busy or because another ticket has the turn
   keeps its ticket (its first stamp kept) and is tried again 30 seconds later,
   until d has passed since the first try; the first try that acquires runs the
   command under `--hold`, counted from the acquire, and releases as above. A
   queue lock busy for 10 s still ends it at once with exit 125 and
   `lanerun: queue busy after 10s`, unchanged, with no `stood` line. `--stand`
   takes `0 < d <= 1440m` (at most a ticket's life; this caps the stand but does
   not keep its place: a ticket kept from an earlier try can still lapse during
   a stand, and the next refused try then writes it anew at the back of the
   queue, P-172 (1)) and goes with `--wait 0s` or no `--wait`; `--stand` without `--lock`,
   with a `--wait` above 0, at or below 0 or above 1440 minutes is a usage
   error: exit 2 with the usage line, before any log is made. No try is made
   once d has passed: a pause that reaches d ends the stand on the last try's
   refusal. The log holds
   `lanerun: stand <d>` right after `lanerun: lock <file>`; at the first refused
   try `lanerun: standing: ticket <ticket> first <first stamp>` (the stamp
   `keepTicket` kept, so a ticket written by an earlier refused try keeps its
   stamp), again only when that stamp changes (a lapsed ticket written anew at
   the back); and a try's two `queue` lines and, for a turn refusal,
   `lanerun: standing: turn of <sha7> <lane> until <window end>` only when they
   differ from the previous try's. When d passes with no acquire it logs
   `lanerun: stood <d> without the lock`, then
   `lanerun: last try at <stamp>` (the moment the last try judged the queue
   under the queue lock, in UTC `laneQueueStamp` form,
   `2006-01-02T15:04:05.000Z`), then ends with exit 121 and
   `lanerun: not acquired within <d>` when its last try found the lane lock
   busy, or with exit 124 and the `turn of` and `queue` lines above when another
   ticket had the turn. An interrupt (Ctrl+C) during a stand's pause ends the
   stand at once, with no further try, as its last try was refused: it logs
   `lanerun: stand interrupted after <elapsed> without the lock`, then the
   `last try at` line, then exits 121 (`lanerun: not acquired within
   <elapsed>`) or 124 as above, keeping its ticket. No `last try at` line is
   written when a try acquires or when the stand ends with exit 125 (P-172 (1)).
   Without `--stand` nothing
   changes. A standing launcher
   waits for the lane lock, which Forge's brief forbids (P-44 (3), P-62 (B),
   (B2)): it is used only where the plan authorizes it, Stage 3.16 alone, on the
   operator's answer A to `stage-3-16-standing-launch-exception` (P-172 (0)); no
   other stage's command passes `--stand`.
3. **Hold.** The command runs with every process it starts in one tree: a job
   object marked kill-on-close on Windows (`tree_windows.go`), so the tree dies
   if `lanerun` itself dies; a process group on Unix. Its standard input is a
   pipe `lanerun` keeps open, and its output is `lanerun`'s. At `--hold`, or on an
   interrupt, the tree is killed and `lanerun` ends with exit 122 and
   `lanerun: killed at hold deadline <h>` (`lanerun: killed on interrupt`);
   otherwise with the command's exit. In both cases what is left of the tree is
   killed, and a process still alive 60 seconds after the kill ends it with
   exit 123 and `lanerun: tree not emptied: <pids>`.
4. **Release.** The lock is closed only after the tree is gone, through the
   queue (below).

**Ticket queue** (`lanequeue.go`, P-90 (C1), (C2), (C8)). The queue folder is
`queue` beside the `--lock` file (`C:\ProgramData\dsh-lanes\queue\`), or
`--queue <dir>` (tests); it is made if missing. Every read or change of
`queue\state` or of a ticket happens only while the process holds
`queue\queue.lock`, taken with the lane lock's primitive, tried every 50 ms for
at most 10 s and held for one read-modify-write only, never across a lane.

- `state` is one line: `gen <n>`, `held <n> <sha7> <lane> <pid>`,
  `released <n> <stamp>` or `released <n> <stamp> next <ticket>`. Every change
  raises `n` by one and is written to a temporary file in the folder and renamed
  over the old one. While it holds the queue lock, a try reads what it logs as
  `lanerun: queue <dir> head <ticket or none>` and
  `lanerun: queue state <state it read> lane lock free|busy`.
- A try refused for any reason writes, or keeps, `<sha7>-<lane>.ticket`
  (commit, lane, first and latest refusal stamps); a repeated try keeps its
  first stamp, and a new ticket's first stamp is always after every live one's,
  so first come is first served even within one millisecond.
- The oldest live ticket is the head. Its handover window is 5 minutes from the
  release stamp, or from the moment a try sees the lock free with no release
  recorded (a killed holder: `held`, or `gen` with tickets waiting, becomes
  `released <n+1> <now>`). A try that finds the lane lock free takes it only if
  it is the head's ticket or no ticket exists; taking it writes `held` and
  removes its ticket. A head whose window ends unclaimed lapses and the next
  ticket's window starts at that moment; a ticket also lapses 1440 minutes after
  its first stamp. Lapses are applied in the order they fell due, by whichever
  process next holds the queue lock: a try applies them all; a release or a
  yield, which writes no `state` beyond its own release or yield line, removes
  every ticket that lapsed by its age at any point of that order (also behind a
  kept turn that has ended), and leaves to the next try a head whose window
  ended unclaimed, since that lapse moves a released window's start.
- The release writes `released <n+1> <stamp>` only while `state` still says
  `held` at the generation the holder wrote, then closes the lane lock, then lets
  the queue lock go. A queue lock busy for 10 s at the release logs
  `lanerun: release unrecorded: queue busy after 10s`, closes the lane lock and
  keeps the run's own exit; the next try then counts the window from its
  observation.
- `--turn-follows` (diagnosis runs only) releases as
  `released <n+1> <stamp> next <ticket>`: in that window only `--ticket
  <ticket>` may take the lock, writing no ticket, and every other try is a turn
  refusal naming it. `lanediag` yields that turn on every way out of a
  diagnosis (below); unyielded, it lapses at its window end.

The log (created new; an existing file is refused) holds `lanerun: build`,
`lanerun: lock`, under `--stand` the `stand` and `standing:` lines, the queue
lines, under `--stand` when the stand ends without the lock the `stood` (or
`stand interrupted`) line, then `lanerun: last try at <stamp>` (the moment the
last try judged the queue, UTC `laneQueueStamp` form), then the exit 121 or 124
lines (no `last try at` line is written on an acquire or an exit 125),
`lanerun: acquired after <s> s`,
`lanerun: command`, `lanerun: hold`, the outcome line, any
`lanerun: release unrecorded` line, and last `sha256: <hex>` of the bytes
before it, as an evidence file ends. A log that cannot be created, or a line, the seal or the close that
cannot be written, ends `lanerun` with exit 2 and
`harness-gate lanerun: log: <error> (the run's exit was <n>)` on standard error
when the run would otherwise have given the command's own exit (0 included): a
run is never reported whole with an incomplete log. `lanerun`'s own exits 120 to
125 are kept, with the same message, because each already stops the caller and
120 and 123 say the tree may not be gone.

**Linux supervisor** (P-44 (2) (e)). Without `--lock`, `lanerun` takes no lock
and only contains the command's Linux tree (`lanetree_linux.go`; elsewhere this
mode is a set-up error, exit 120). The WSL lane runs it inside the distribution,
under the Windows `lanerun` around `wsl.exe`:

```sh
cd <wdir> && GOWORK=off go -C tools/harness-gate build -o <wdir>/../harness-gate-<sha7> .
cd <wdir> && exec <wdir>/../harness-gate-<sha7> lanerun --hold 235m --end-on-stdin-eof \
  [--tree-state <file>] --log <inner log> -- bash <wdir>/tools/harness-gate/lanes/wsl.sh
```

Both run in the distribution from `<wdir>`, the absolute worktree of the commit,
and the script path is absolute because `go -C` makes `tools/harness-gate` the
working directory, where a relative script path is not found (P-117). The
supervisor is a prebuilt binary started with `exec` because `go run` exits 1 for
every non-zero exit of its program, which `lanediag --check` rejects as hiding
the supervisor's exit. The build is made outside the lane lock, and
`go version -m <wdir>/../harness-gate-<sha7>` must show the commit's
`vcs.revision` and `vcs.modified=false`.

At set-up it makes itself child subreaper (`PR_SET_CHILD_SUBREAPER`), reads the
tree-state file (default `~/.cache/dsh-lanes/tree-state`, lines `<pid> <start>`)
and kills each listed process still running with the same start time (field 22
of `/proc/<pid>/stat`), logging `lanerun: killed leftover <pid>`; any error here
is exit 120 and the command never starts. It starts the command with `Setpgid`
and `Pdeathsig: SIGKILL`, and every second rewrites the tree-state file with its
descendants: every process whose chain of parents in `/proc` reaches it, so a
`setsid` child or an orphan re-parented to it stays one. It sweeps when the
command exits, at `--hold`, on an interrupt and, with `--end-on-stdin-eof`, at
end of standard input: `SIGKILL` (through a pidfd, after checking the start time)
to every live descendant and `wait4` until none is left, for at most 60 seconds,
then it empties the tree-state file and logs `lanerun: swept <n> processes`. The
outcome is the command's exit when it ended on its own, exit 122 with
`lanerun: killed at hold deadline <h>`, `lanerun: killed at end of input` or
`lanerun: killed on interrupt`, and exit 123 with `lanerun: tree not emptied:
<pids>` if a descendant outlives the sweep. It signals no process that is not its
descendant or, at set-up, not listed with the same start time. It fails closed:
without `pidfd_open` (a kernel before 5.3) it kills nothing by PID and returns the
error (exit 120 at set-up; at the sweep `lanerun: sweep error: <error>` and, if
the tree is still there, exit 123), and only a `/proc` entry that is gone counts
as an ended process; a stat it cannot read or parse fails set-up (120) or the
sweep (`lanerun: sweep error:` and exit 123 with `tree not emptied: [-1]`).

### Package-timeout diagnosis (`lanediag`, P-44 (4) to (7), (10))

```
go -C tools/harness-gate run . lanediag --record <runs>/win-<sha7>-<stamp>.txt \
    --lane win --head <worktree at the commit> --base <worktree at the merge base> \
    --out <runs dir>
```

`lanediag` makes one diagnosis attempt of a sealed lane gate record whose test
gate failed (its last output line `harness-gate: FAILED at gate test`) with at
least one package timeout: a `FAIL` result after `panic: test timed out after
30m0s`, with the `-test.shuffle` seed printed for that package (or `none`). The
record and both worktrees (below) are checked first. For each timeout in record
order it runs, under `harness-gate lanerun
--lock C:\ProgramData\dsh-lanes\lanes.lock --ticket <sha7>-<lane> --turn-follows
--wait 0s --hold 45m` (one try of the lock, no wait: a busy lock ends the
diagnosis with exit 121, P-62 (B4); the ticket is the record's, P-90 (C7)),
`GOTOOLCHAIN=go<floor> CGO_ENABLED=1 GOFLAGS= GOWORK=off go -C <module> test
-tags= -race -shuffle=<seed> -count=1 -timeout 30m <pkg>`, in the test gate's
environment: the floor is the go line of `src/harness/go.mod` in `--head`,
checked with `go version` before any run as the gate's setup checks it (on
Windows its GOROOT is set and its `bin` put first on PATH, as
`Toolchain.Environ` does), and every `DSH_*` variable of the calling shell is
dropped (an off-floor toolchain exits 2 with `lanediag: toolchain:`):

- on the commit, always (with `-shuffle=on` when the seed is `none`): a pass
  that ended on its own within 900 s with the package's `ok` line, the lock's
  `lanerun: acquired after` line and a record seed classes it `load`;
- otherwise on the base (with `-shuffle=on` when there is no seed): a timeout of
  the same package that was not killed classes it `main`, anything else (a pass,
  a failure, a kill at the hold, even after timeout output) `own`;
- lanerun's exit 121 (the lock not acquired) or 124 (another ticket's turn,
  P-90 (C3)) classes it and every later timeout
  `undiagnosed` without running them; exit 125 (the queue lock busy) classes it
  `queue-busy` with no merge-base run after it; exit 120 or 123, or a lanerun log that is
  not sealed or names an outcome other than lanerun's own exit (a log failure),
  stops the attempt with exit 1, `lanediag: stopped:` and no class file. A
  lock error or a tree not emptied (in a `diag-` file or a lanerun log of the
  lane on the commit) ends that lane on that commit for good: every later
  attempt exits 3 with `lanediag: stopped for good: <files>` before any run.

`--head` must be a clean worktree of the record's commit and `--base` a clean
worktree of `git merge-base origin/main <commit>` (untracked files count);
otherwise `lanediag` exits 2 before any run.

Each run is written as `diag-<lane>-<sha7>-<stamp>-a<n>-<k>[-base].txt`: commit,
lane record, attempt, package, seed, `base:` (`-` or the base SHA; a `-base`
run's `commit:` is that base SHA), lanerun's log
lines, `go version:` (the floor's `go version` line), the command, its output, `exit:` (or `killed`) and `elapsed:`. The attempt
ends in `class-<lane>-<sha7>-<stamp>-a<n>.txt`: one `class <pkg> <class> <diag
files>` line per timeout and the verdict, one rule over all classes in this
order (P-90 (C3) (b)): `run not-load-interrupted` when some class is `own`;
else `run undiagnosed` when some class is `undiagnosed`; else `run queue-busy`
when some class is `queue-busy`, even beside `load` or `main`; else
`run load-interrupted` when every class is `load` or `main` with at least one
`load` and every other failed package is outside the diff from the base (it
builds and its directory and `testdata/` hold no changed path; a failure that is
not a timeout is never taken as main), else `run not-load-interrupted`. Every
file is created new and ends in a `sha256:` line. On every way out of the
attempt (a class file, an error or a refused run) lanediag yields the turn its
runs kept: under the queue lock, a `state` of `released <g> <stamp> next
<its ticket>` becomes `released <g+1> <now>`, so the head's window starts at
once; any other `state` (another ticket's `next`, `held`, a `released` line
without `next`), or a queue lock busy for 10 s, is left byte-identical
(P-90 (C8)).

Exits: 0 the class file was written (its verdict printed); 1 an error or a stop;
2 a usage or record error, a toolchain that is not the floor, an existing `diag-` or class file of the attempt, or a
final verdict (`lanediag: verdict final:`; only `run undiagnosed` and
`run queue-busy` take another attempt); 3 the bound (`lanediag: bound reached: <files>`): three attempts of the
lane on the commit, counting undiagnosed class files (never a `run queue-busy`
one, which still takes its number `a<n>`), a load-interrupted current
class file, and `lanerun-<lane>-<sha7>-<stamp>.txt` logs whose outcome (the
first `lanerun:` outcome line) is 122 killed, including a WSL supervisor's 122
the Windows `lanerun` passed on as `lanerun: exit 122`, or 121 not acquired. A
WSL lane run also leaves the Linux supervisor's log,
`lanerun-wsl-<sha7>-<stamp>-inner.txt`; it is the same attempt, counted once
when either log's outcome is 121 or 122. `--timeout`, `--pass-within`, `--hold` and `--lock` exist for tests.

`--lane wsl` diagnoses a WSL record from Windows and needs `--wsl-gate <path of
a harness-gate built in the distribution>` (else exit 2) and `--distro`
(default `Ubuntu-24.04`). `--head` and `--base` are then paths inside that
distribution (a clone whose `origin/main` must equal the one the record's lane
used; lanediag runs git there through `wsl.exe`). Each diagnosis is the same
Windows `lanerun` holding the shared lock, whose command is `wsl.exe -d <distro>
-e bash -lc` running the distribution's `harness-gate lanerun --hold <hold minus
min(1m, hold/10)> (44m for the default 45m) --end-on-stdin-eof --log <inner log>` over `env
GOTOOLCHAIN=go<floor> CGO_ENABLED=1 GOFLAGS= GOWORK=off go -C <module> test ...`,
with the lane's PATH and `DSH_PYTHON` and no other `DSH_*` variable; the floor's
`go version` is checked there the same way before any run. The inner
supervisor ends the tree inside the distribution before the Windows hold
expires, and ends it when the Windows `lanerun` goes away. The `diag-` file
holds the supervisor's log lines first and the Windows `lanerun`'s second; it
is sealed only when both logs are (a missing inner log is sealed only when the
Windows `lanerun` never acquired the lock).

`testdata/lanediag/orderdep/` is a module of its own whose `TestB` waits for
ever unless `TestA` ran first (`ORDERDEP_PROBE=1` prints the order instead).
`TestLanediagKeepsAnOrderDependentDeadlockOwn` probes seeds for both orders,
and with real `go test` runs under `lanerun` shows that replaying the seed
that ran `TestB` first times out again (`own`, `run not-load-interrupted`)
while the seed that ran `TestA` first passes (`load`).
`testdata/lanediag/two-timeouts.txt` is the output of a test gate that timed
out in `connect/lsp/stdio` and then `archtest`, each with its seed;
`TestLanediagClassesTheCommittedTwoTimeoutRecord` classifies it with injected
runs and shows that `--check` rejects a same-commit command with another seed
or `-shuffle=on`, and a `run load-interrupted` over an `own` class.

`harness-gate lanediag --check --out <runs dir>` recomputes every committed
attempt instead of running one: each `diag-` and class file must be sealed;
each gate record's attempts are numbered 1..N with every earlier one
`run undiagnosed` or `run queue-busy`, and no two consecutive ones
`run queue-busy` (`<class file>: a second consecutive run queue-busy`, a fault
of the queue, P-90 (C3) (d)); each class line names the record's timeouts in order and
exactly the attempt's `diag-` files, whose headers (commit, lane record,
attempt, package, seed, base, `-shuffle=<seed or on>`) match; each class
follows from those files by the rules above (with the default `--timeout` and
`--pass-within`); the verdict follows from the classes and the diff from the
`base:` of a merge-base diagnosis (else `git merge-base origin/main <commit>`);
each classed `diag-` file's lanerun logs name one outcome (both lanerun of a
WSL diagnosis agree), never a lock error or a tree not emptied, and its
`exit:` line is that outcome; a WSL diagnosis whose Windows `lanerun` acquired
the lock holds both layers, each with one outcome; no package after a wait
expiry has a `diag-` file, and no `-base` file follows a wait expiry or a queue
busy; every `lanerun-*.txt` log is sealed, each `-inner`
log has its Windows `lanerun` log of the same stamp, and a WSL lane's Windows
`lanerun` log that acquired the lock has its `-inner` log, whose outcome equals
the Windows `lanerun`'s whenever that is the command's own exit (not 120 to
123), so no wrapper between them hides the supervisor's exit; every gate record stamped from
`20261211T0811Z` on (the first run lanediag classifies) whose test gate failed
with timeouts has a class file; no lane on a commit has more than three
attempts; and, ordering only that lane's and commit's records and lanerun
logs (both layers) by their stamps, `diag-` files by `started:` and class
files after their last diagnosis, nothing comes after its third attempt or
after a lock error or tree not emptied in any layer (a supervisor's exit 0
followed by the Windows `lanerun`'s tree not emptied is still terminal). Exit 0 prints
`lanediag: check: N records, every class recomputes`; exit 1 prints one
`lanediag: check:` line for each failure; 2 is a usage error.

**Interrupted runs (`<runs dir>/interrupted/`, P-62 (B6)).** A run whose files
`--check` rejects in the runs directory (a gate record or log with no
`sha256:` line, or an incomplete WSL pair) moves there **whole**: every file
named by its `<lane>-<sha7>-<stamp>` (gate record, rehearsal record, `lanerun`
logs, class and diagnosis files), byte for byte under its own name, and none
stays behind. The attempt count reads `interrupted/` too, by the same per-file
rules (each `run undiagnosed` class file, each `lanerun` log with exit 121 or
122 read with its `-inner` log), plus one attempt for each run there that none
of them counts, so moving a run never lowers its lane's count. `--check` bounds
the commits of `interrupted/` with the others and fails with
`<name>: interrupted run <lane>-<sha7>-<stamp> is split` when a file of a run
there is still in the runs directory, and with
`interrupted/<lane>-<sha7>-<stamp>: every file is sealed and paired` when a run
there is complete; every other rule reads only the runs directory itself.
That read of `interrupted/` is lenient (P-77): a class file there whose verdict
cannot be read (unsealed or truncated) counts nothing and does not stop the
count, so its run still gets its one attempt, while the same file in the runs
directory is an error.

### The go floor (M1-G-TOOL-14)

The gate reads the floor from the `go` line of `src/harness/go.mod` (a
single-module root: its own `go.mod`), runs `go version` with
`GOTOOLCHAIN=go<floor>` (Go fetches that toolchain when the default `go` on
`PATH` is another release, e.g. go1.26.0), and then runs every child with the
floor's own `go` binary, its `GOROOT`, its `bin` first on `PATH` and
`GOTOOLCHAIN=go<floor>`; the budget gate's `GOTOOLCHAIN=local` therefore also
runs the floor. It prints the toolchain before the first gate:

```text
harness-gate: toolchain go1.27.5 (the go floor of src/harness/go.mod; children run with GOTOOLCHAIN=go1.27.5, GOROOT=...)
```

When `go version` is not the floor (a `go` older than 1.21 that ignores
`GOTOOLCHAIN`, a toolchain that cannot be fetched, a wrapper), setup fails with
exit 2, naming both versions. There is no flag to accept another toolchain (QG-2).

### Evidence files (`--evidence FILE`)

```sh
GOWORK=off go -C tools/harness-gate run . --root ../.. --evidence /abs/path/run.txt
```

`FILE` is resolved against the gate's working directory (`tools/harness-gate`
under `go -C`), so the lane scripts pass an absolute path. Before anything else
the gate runs `git status --porcelain --untracked-files=all`; any change is
refused with exit 2, naming the dirty paths, and no file is written and no gate
started. Otherwise it writes, and tees to stdout:

1. the header: `commit` (`git rev-parse HEAD`), `tree: clean`, the `command`,
   `goos/goarch`, `go version`, the `go floor` and `goroot`, `cc` (`go env CC`)
   and `cc --version`, `host os` (`ver` on Windows, `uname -srvm` elsewhere), on
   Linux `wsl distro` (`WSL_DISTRO_NAME`), `os-release` (`PRETTY_NAME`) and
   `kernel` (`uname -r`), `children: CI=1`, and `started` (UTC);
2. `--- output ---`, the full gate output, `--- end of output ---`;
3. `ended` (UTC), `exit` (the gate's status) and `sha256`, the SHA-256 of every
   byte of the file before that last line (`head -n -1 FILE | sha256sum`).

Every child of an evidence run has `CI=1`, so a golden refuses `-update` on a
local lane as it does in CI (`testkit/golden/golden.go`).

### The lane scripts (`lanes/`)

Each script checks its lane and stops at the first check not met, naming it
(exit 3), before any gate runs:

| check | `wsl.sh` | `win.ps1` |
|-------|----------|-----------|
| checkout file system | ext4 (`stat -f -c %T .` prints `ext2/ext3`); `9p`/`v9fs` is refused as "checkout on 9p", `drvfs` or any `/mnt/<drive>` path as drvfs | a local fixed NTFS or ReFS volume |
| user | `id -u` is not 0 | not elevated (Administrator) |
| go floor | `GOTOOLCHAIN=local go version` is the floor, and `go` is not a `/mnt/` Windows binary | `GOTOOLCHAIN=go<floor>` set (go1.27.5), then `go version` is the floor |
| C compiler | `go env CC` resolves | `go env CC` resolves (MSYS2 UCRT64 `gcc`) |
| tree | clean, `core.autocrlf` unset or `false` | clean, `core.autocrlf` unset or `false` |
| `TMPDIR` | on ext4 | (WSL only) |
| `pwsh` | (Windows only) | `pwsh` resolves on `PATH` to an absolute path and runs (architecture.md "Shells": the pwsh executor rows run here and fail, never skip, without it) |

Then each runs `GOWORK=off go -C tools/harness-gate run . --root ../.. --keep-going
--evidence <file>`, with the record at
`docs/stories/harness-DSH-M1/evidence/runs/<lane>-<sha7>-<UTC yyyymmddThhmmZ>.txt`
(`<lane>` is `wsl` or `win`). `wsl.sh` also runs `rehearse`, first, while the tree
is still clean (an untracked record would make every binary `vcs.modified=true`),
and writes its output next to the record as `...-rehearse.txt`, ending with the
same kind of `sha256` line. The script exits with the gate's status, else the
rehearsal's. With `--keep-going` a record whose `test` gate failed still holds the
result of every gate after it, so a failure outside the stage's diff can be weighed
with every other gate proved in the same run.

### Guarded preflights

A guarded run (implementation-plan Stages 6.10 and 6.12) needs more of each
machine than the gate does. Every check fails the run with exit 3. None is
skipped.

```sh
~/src/agent-plugin/tools/harness-gate/lanes/wsl.sh --guarded-preflight
```

`wsl.sh --guarded-preflight` runs the lane checks above, then the
`service:linux-sandbox-bwrap` checks (architecture.md I-8), and exits 0 without
running a gate:

1. `bwrap` resolves on `PATH` to an absolute, executable path. This is the
   same lookup the bubblewrap backend makes. When `bwrap` is missing and `sudo`
   needs no password, the script installs it with `sudo apt-get install -y
   bubblewrap`. Otherwise the check fails and names the package.
2. The script builds `cmd/dsh` from the checkout into a scratch directory under
   `TMPDIR`. It creates an empty `<scratch>/home` (the stage claims
   `harness-home` only when it sees an existing home read-only; an absent home
   reports `Partial`), runs `dsh --home <scratch>/home sandbox status`, a
   read-only view that creates nothing in the home, and prints the report. It then pipes the
   report to `harness-gate sandbox-preflight`. Only backend `bwrap` with state
   `Full` passes. `landlock Partial`, `Unconfined` or anything else fails, so a
   machine whose user namespaces are restricted can never pass silently.

On success it prints, for example:

```text
wsl lane: guarded preflight passed: bwrap /usr/bin/bwrap; backend bwrap, state Full
```

`win.ps1` has no sandbox check: no Windows backend exists in M2. Its `pwsh`
check (the table above) runs on every Windows lane run.

### Guarded mode (`--guarded`, `-Guarded`; Stage 6.12)

```sh
~/src/agent-plugin/tools/harness-gate/lanes/wsl.sh --guarded [--inputs FILE]
pwsh -File tools/harness-gate/lanes/win.ps1 -Guarded [-Inputs FILE]
```

impl.md step 16.8. After the lane checks (and, on WSL, the guarded preflight
above) the script runs `harness-gate guarded --lane wsl|windows --stage DH-S-16
--evidence <record>`, which is one evidence record at
`docs/stories/harness-DSH-M2/evidence/runs/guarded-<wsl|win>-<sha7>-<stamp>.txt`.
Its gates, in order, stop at the first failure:

1. `entry`: [Story entry](#story-entry-harness-gate-entry) of `--story`
   (default harness:DSH-M2); while harness:DSH-M1 is not closed nothing runs
   (M2-DEC-1). `--story harness:DSH-M3` checks the M3 entry instead
   ([M3 entry](#m3-entry-m3-dec-1)): while M2 is not closed nothing runs.
2. `require`: the stage's IDs (`harness-gate require --stage DH-S-16`), checked
   against the index; an ID may require the stage itself (DH-E-FS-3 requires
   DH-S-16) but no later one. The Windows lane drops DH-E-STORE-2 and records
   it `out of scope (impl.md 16.8 Linux only; TC-19s2)`.
3. `inputs`: every `DSH_SCENARIO_*` input the planned tests read, found by
   reading their source, is set (the inputs file, outside the tree, supplies
   them: `set -a`-sourced on WSL, `KEY=VALUE` lines on Windows); the editor
   save script (`DSH_SCENARIO_FS3_EDITOR`) resolves, else `service:git-and-editor`
   is named; DH-E-STORE-2 probes the Claude Code sign-in.
4. `build`: `dsh` built once with `-tags testhook` into the scratch directory
   (`DSH_BIN`), its SHA-256 printed. `llm.replay`, which DH-E-STORE-1, -STORE-6
   and -FS-3 load, is in every build; the tag is kept for the stand-in model
   routes and the other testkit items and `diag.crashtest` that only that build
   registers.
5. `scenarios`: the scratch tree listed before; `go test -tags scenario -count=1
   -p 1 -run <plan> ./internal/testkit/scenarios` with `TMPDIR` in the scratch
   directory, `DSH_REQUIRE_SCENARIOS` and `DSH_SCENARIO_REPORT`; the scratch tree
   listed after; the scenarios' `evidence:` log lines (home files before and
   after, deleted sessions' rows, blobs and spill files gone, the log's `seq`
   range), observed before each removes its scratch home, under
   `cleanup evidence:`; one `row: | ... |` line per ID, the Scenarios-table row of
   `evidence/DH-S-16.md`, taken from the report (an ID with no report row is
   `not run`).

Exit 0 only when every planned scenario passed.

### Provisioning the WSL lane

- `wsl --install -d Ubuntu-24.04` under WSL2, with a **non-root** default user:
  root bypasses the permission tests (`storage/home/private_unix_test.go`,
  `loosen_unix_test.go`).
- Go **1.27.5 exactly** (decision `go-floor-1-27-4`, raised to 1.27.5 for the go1.27.5 standard-library fixes), from the go.dev
  `linux/amd64` tarball into `/usr/local/go`, first on `PATH` (`~/.profile`;
  `wsl.sh` prepends `/usr/local/go/bin` itself for a non-login shell). In
  `/etc/wsl.conf`, set `[interop] appendWindowsPath=false`, so the Windows
  `go.exe` can never be picked up.
- `build-essential` (gcc, for `-race` with `CGO_ENABLED=1`) and `git`.
- `bubblewrap` (`sudo apt-get install bubblewrap`, giving `/usr/bin/bwrap`) and
  unprivileged user namespaces, for guarded runs
  (`service:linux-sandbox-bwrap`). `wsl.sh --guarded-preflight` installs the
  package when `sudo` needs no password, and fails otherwise.
- `GOCACHE`, `GOMODCACHE` and `TMPDIR` on ext4 (the defaults under `~` and `/tmp`
  are).
- Optional: `[boot] systemd=true` in `/etc/wsl.conf`; it enables the Linux
  user-scope path; without it the process-group fallback is reported (EN-5).
  Raise the WSL memory limit (`.wslconfig`) if the coverage gate is killed.
- Run `wsl --shutdown` before a budget run, to reset the clock drift of a
  long-running VM.

**The clone rule.** Run the WSL lane only from a WSL-native clone on ext4, never
on `/mnt/e`:

```sh
git clone /mnt/e/work/github/ai/agent-plugin ~/src/agent-plugin
git -C ~/src/agent-plugin checkout <sha>
```

Why:

- DrvFs/9P reports every file as `0777` and ignores `chmod`. This breaks the
  privacy tests and marks the tree `vcs.modified`.
- `flock`, rename and inotify are unreliable there.
- git's "dubious ownership" check breaks VCS stamping.
- The budget gate fails on its speed.

`.gitattributes` already forces `eol=lf`; do not set `core.autocrlf`.

### Provisioning the Windows lane

- The floor toolchain is selected with `GOTOOLCHAIN=go1.27.5`. The host default
  may be another release; `win.ps1` sets the variable from `src/harness/go.mod`,
  and the gate pins every child to the floor itself.
- MSYS2 UCRT64 `gcc` on `PATH` (for `-race`), as in `.github/workflows/ci.yml`.
- PowerShell 7 (`pwsh`) on `PATH`; `win.ps1` fails without it.
- A non-elevated shell, and the checkout on a local NTFS or ReFS (Dev Drive)
  volume.
