# DH-S-46 evidence

Closure status: open

Evidence record of impl.md DH-S-46 for story `harness:DSH-M4`. It covers implementation-plan Stage 9.1 (catalogues, operator guide and documentation website). Stage 9.2 (the signed release, the wheel provenance list and the 46.7 guarded batch) adds its rows to this record later.

**Kind.** Build, P0. Entry: DH-S-45 built, DH-S-39 closed (`closure` entry table). This record was opened by Stage 9.1 before either holds. The Stage 9.1 deliverables need neither stage: they read the registries and the documents only. DH-S-46 is **not** `built`: 46.4 to 46.7 belong to Stage 9.2, and the first Pages deployment is still pending (below).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 46.1 | DH-D-TOOLCHAIN-7 catalogues | bef3734b (branch head, unmerged) | `src/harness/tools/catalog` (`go -C src/harness generate ./tools/catalog`) boots every shipped preset in one in-process headless host and writes [tools](../../../reference/tools.md), [events](../../../reference/events.md), [configuration](../../../reference/configuration.md), [services](../../../reference/services.md), [commands](../../../reference/commands.md) and [persisted types](../../../reference/persisted-types.md) under `docs/reference/`. A preset that fails to start fails the generator. `TestCataloguesEqualCommittedFiles` (DH-T-TOOLCHAIN-10) regenerates them and compares raw bytes (`TestCompareIsByteForByte` covers a mismatch). A fixture tool registered through the live collection path changes `tools.md` and nothing else. |
| 46.2 | DH-D-TOOLCHAIN-8 site | bef3734b (branch head, unmerged) | `website/` builds `docs/` and the protocol reference (`src/sdk/protocol/REFERENCE.md`) with Hugo v0.171.1. Hugo is pinned as a `tool` in `tools/hugo/go.mod` (GOWORK=off, like `tools/goreleaser`). The plan's `tools/go.mod` is read as "a module under `tools/`": the modules gate finds tool modules at `tools/*/go.mod`. Mermaid 12.4.1 is vendored once under `website/static/vendor/mermaid/` and recorded in `website/vendor.tsv`. There is no Node and no bundler. `.github/workflows/docs.yml` builds and tests the site and deploys it to Pages from `main`. |
| 46.3 | DH-D-TOOLCHAIN-9 guide | bef3734b (branch head, unmerged) | [operator guide](../../../operator/guide.md): install, first start, upgrade, uninstall (the program goes, the harness home stays), runtime prerequisites (bwrap, LibreOffice, Git, PowerShell, and one authenticated model route: an API key or a signed-in official client, DH-ADR-41) and the desktop duties of 45.5. [Safety page](../../../safety.md): sandbox modes, approvals and the unaudited statement (DH-ADR-SECURITY-12); it says that `dsh sandbox status` does not print the statement yet (step 47.7 adds it). `TestOperatorGuideCoversTheLifecycle` (DH-T-TOOLCHAIN-15) checks the sections and reads every quoted `dsh` example with `cli.Check`, the parser `dsh` runs, without running it: launcher options and rules, the command path, option values, option rules and argument counts. An inline span that only names a command or profile must name one. `TestCommandLineCheckRefuses` (`src/harness/tools/catalog/guide_test.go`) and `TestCheckParsesWithoutRunning` (`src/harness/internal/cli/check_test.go`) cover the refusals (`dsh --home`, `dsh session export`, `dsh sandbox status unexpected` and others). |
| 46.4 | DH-D-TOOLCHAIN-6 release (Stage 9.2) | not ticked | Stage 9.2 (unmerged) adds the release step `tools/harness-gate/publish`: from a GoReleaser dist it verifies each archive against `checksums.txt`, keeps the four public targets (linux and windows, amd64 and arm64; no darwin), builds the wheels from the signed binaries through an injected step-37.5 tool, adds exactly the licence notices `LICENSE` and `THIRD_PARTY_NOTICES.md` (both non-empty) and the govulncheck report, and writes `manifest.txt` and `dsh_checksums.txt` over every asset. Before any create call, `Publish` rereads every asset: its SHA-256 must equal the prepared one, each Windows archive's `dsh.exe` must be the signed binary and still verify as the recorded signer, and each Windows wheel must carry it. It also refuses a macOS asset, a failed vulnerability check, a release wheel without a 39.20 acceptance wheel beside it, and a missing or failing provenance check. It then creates the three module tags (`src/go/`, `src/harness/`, `src/sdk/`) on the release commit and the release; a module tag on another commit is refused, and a rerun creates nothing twice: it records the wheels of the published `manifest.txt` (`PublishedWheels`, refused when its tag, commit or acceptance wheels differ), not its own re-signed ones. A draft left by a failed run is found with `gh release view` and resumed. The checkout must hold no untracked file and no ignored Python source under `src/sdk/python`. `RetireAcceptanceDraft` deletes the `dsh-acceptance-v*` draft only once this row cites a commit, the release exists and "Release wheels" below passes `CheckWheelRecords`. Iteration 3 wires it up: `harness-gate publish` (`tools/harness-gate/publishcmd.go`, `publish.RunRelease`) requires a clean checkout at `--commit` with `vX.Y.Z` on it, admits the commit with `ReadProvenance` (DH-S-39 read with `git show <commit>:`) and its committed "Acceptance wheels", builds `.goreleaser.dsh.yaml` with the pinned GoReleaser (`--skip=publish,announce`), builds the wheels with `pywheel` from the release commit (`publish.PyWheels`), runs `govulncheck` over `src/go`, `src/sdk` and `src/harness` (`publish.GoVulncheck`), publishes through `publish.GHClient` (`gh`; onto the Go sample's `vX.Y.Z` release when it exists, `manifest.txt` uploaded last; the checksum asset is `dsh_checksums.txt`) and writes "Release wheels" below. `harness-gate retire-draft` deletes the acceptance draft through the same guards, and `GHClient.DeleteDraftRelease` refuses a non-draft. `release.yml` gains the last job, `dsh-publish` (needs `ci`, `go-module-tag` and `nuget`; `windows-latest`; `environment: release-signing`; one `go -C tools/harness-gate run . publish` step). The M2 release check is narrowed (operator answer `m2-release-check-retirement`): everything above that job must still equal its M2 copy, and the job must need `ci`, use `release-signing`, publish only through that one command, use only `actions/checkout`, `actions/setup-go` and `actions/upload-artifact`, and run no `gh`, `curl`, `wget`, `twine` or web cmdlet. No release is published: live 46.4 is parked for the operator (answer `live-release-steps`). |
| M4-C-12 | Wheel provenance | not ticked | `publish.ReadProvenance` reads the committed DH-S-39 record: it must close (`closure.S39Close`, so every 39.20 row passed on a real run), and its closure commit and 39.20 run commits must be in the release commit's history. It lists every commit from the earliest of them to the release commit with `git log --name-only`. `Provenance.Check` then refuses publication when a commit after the closure touches a wheel input (`closure.S39Reopens`: 37.3, 37.4, 37.5, 37.6) and both 39.20 lanes did not rerun after it, naming step 39.20. DH-S-39 is open, so the check refuses today. `publish.RecordWheels` writes "Release wheels" below beside the DH-S-39 "Acceptance wheels" values; both tables are empty until 39.20 runs and the first release is built. |
| 46.5 | DH-D-ELECTRONBUILDER-1 macOS signing and notarisation | not run (macos-return-stage) | D-2, D-4: no macOS asset is built or published; `Publish` refuses one. |
| 46.6 | Windows Authenticode signing (DH-ADR-ELECTRONBUILDER-3) | not ticked | `Step.Prepare` signs each Windows `dsh.exe`, verifies the signature, and writes the signed binary back into its zip and into the Windows wheels; a signer or verify failure stops the run. `publish.SignTool` is the production signer: `signtool sign /sha1 <thumbprint> /fd sha256 /tr <https timestamp> /td sha256`, then `signtool verify /pa` and `Get-AuthenticodeSignature`, accepting only a `Valid` signature by the pinned certificate thumbprint. It is tested with a recorded command runner only. The `dsh-publish` job imports the certificate from the `release-signing` environment's secrets (`DSH_SIGN_PFX`, `DSH_SIGN_PFX_PASSWORD`) into `Cert:\CurrentUser\My`, deletes the PFX file, and passes `DSH_SIGNTOOL`, `DSH_SIGN_THUMBPRINT` and `DSH_SIGN_TIMESTAMP_URL` to `harness-gate publish`. No certificate is provisioned, the `release-signing` environment does not exist on the repository yet, and no binary has been signed: live 46.6 is parked for the operator (answer `live-release-steps`). |
| 46.7 | DH-E-ELECTRONBUILDER-2 guarded batch | not run | The runner is written (Stage 9.2 iteration 5); its run needs a published signed release and a scratch Windows VM and is parked for the operator (answer `live-release-steps`). `harness-gate guarded --batch 46.7` (`guarded.Batches`: stage DH-S-46, Windows lane, `NonElevated`, `StandardUser`, `CleanMachine`) refuses before any build on an administrator (`whoami /groups` lists S-1-5-32-544) or a machine that already has `dsh.exe` on `PATH` or in `%LOCALAPPDATA%\Programs\dsh` ("restore the VM snapshot"). The scenario `TestSignedBinaryLifecycleKeepsTheHome` (`src/harness/internal/testkit/scenarios/release_lifecycle_scenario_test.go`) downloads `dsh_checksums.txt` and the `windows_amd64` archive of `DSH_UPGRADE_FROM_TAG` and `DSH_RELEASE_TAG` with `gh release download`, verifies each archive against the checksums and the extracted `dsh.exe` against the Authenticode thumbprint `DSH_RELEASE_THUMBPRINT` (`Valid`, pinned thumbprint, timestamped), seeds the home with the export `DSH_SCENARIO_ELECTRONBUILDER2_SEED`, installs the older release, upgrades by replacing the binary while no host runs, uninstalls by deleting it, and checks exactly one `dsh.exe` on `PATH`, `dsh version`, the seeded session, no registry key and no Start-menu entry. `lifecycle.Compare` over the home listing (SHA-256 per file) before and after requires that no file is removed and only `sessions.db*` changes. |
| Pages deployment (D-4, M4-DOD-4) | First Pages deployment | pending | Parked by the operator (answer to `pages-first-deploy`): Forge merges the branch, the operator enables GitHub Pages (source: GitHub Actions), and a follow-up records the URL and deployed commit here. In read-only queries during the iteration 1 review, `has_pages` was `false` and `GET /repos/smartpcr/agent-plugin/pages` returned 404. **No deployment has run, and none is claimed.** |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Six catalogues equal the committed files | Windows | local | required | dev workstation | bef3734b | passed | `go -C src/harness test -count=1 ./tools/catalog/ ./internal/release/catalogs/` |
| Six catalogues equal the committed files | Linux (WSL) | local | required | Ubuntu 24.04.5 LTS (WSL) | bef3734b | passed | same command under WSL; the catalogues are byte-identical on both |
| Hugo stays out of the product module | Windows | local | required | dev workstation | bef3734b | passed | `TestHugoStaysInTheToolsModule` (tools/hugo); `TestDshDependsOnNoHugo` (src/harness/internal/archtest) |
| Operator guide covers the lifecycle | Windows | local | required | dev workstation | bef3734b | passed | `TestOperatorGuideCoversTheLifecycle` and `TestCommandLineCheckRefuses` (src/harness/tools/catalog), `cli.Check` tests (`go -C src/harness test -race ./internal/cli/`), and `TestOperatorGuideGolden` against `tools/hugo/testdata/site/operator-guide.golden` |
| First deployment live | GitHub Pages | website-host | required | | | not run (Pages not enabled; parked until merge by the operator) | |
| Release manifest complete | Windows | local | required | dev workstation | Stage 9.2 iteration 2 (on ba13eb25) | passed (fixture dry run; no real GoReleaser dist yet) | `TestReleaseManifestComplete` against `tools/harness-gate/publish/testdata/release/manifest.golden` (committed; `.gitignore` excepts it from `[Rr]elease/`) |
| Unsigned Windows build cannot publish | Windows | local | required | dev workstation | Stage 9.2 iteration 2 (on ba13eb25) | passed (fakes; no real certificate) | `TestUnsignedWindowsBuildCannotPublish`, `TestPublishRefusesBeforeAnyCreate`, `TestPublishRechecksAssetBytes`, `TestWindowsWheelCarriesSignedBinary`, `TestSignTool` |
| Python change after S39 blocks publication | Windows | local | required | dev workstation | Stage 9.2 iteration 2 (on ba13eb25) | passed | `TestWheelProvenance` (injected commits); `TestReadProvenance` (a temporary git repository and the closed DH-S-39 fixture: no rerun, one lane rerun, both rerun, a failed rerun, a closure commit off the release history) |
| Wheel provenance recorded | Windows | local | required | dev workstation | Stage 9.2 iteration 2 (on ba13eb25) | passed (fixture records only; the committed tables are empty: DH-S-39 is open) | `TestWheelProvenanceRecorded` against `tools/harness-gate/publish/testdata/release/wheels.golden`; `TestCommittedWheelSections`; `TestRetireAcceptanceDraft` |
| Release command and CI wiring | Windows | local | required | dev workstation | Stage 9.2 iteration 3 (working tree) | passed (fakes and a temporary git repository; no live release) | `TestRunRelease`, `TestGHClient`, `TestPyWheels`, `TestGoVulncheck` (`tools/harness-gate/publish`); `TestPublishCommands`, `TestNothingPublished`, `TestReleaseCheckRefuses`, `TestWorkflowsLint` (`tools/harness-gate`); M2 e2e `TestE2E_m2_milestone_closure_milestone_m2_declaration_and_enabling_check` |
| DH-E-ELECTRONBUILDER-2 | Windows | guarded | required | clean Windows VM, standard user | | not run (runner written in Stage 9.2 iteration 5; parked for the operator, answer `live-release-steps`) | `harness-gate guarded --batch 46.7`; runner checks `TestBatchOfDHS46`, `TestCleanMachine`, `TestAdministrator` (`tools/harness-gate/guarded`), `TestGuardedBatch467StandardUserCleanMachine` (`tools/harness-gate`), `go -C src/harness test ./internal/release/lifecycle/` |
| Release rerun and resume | Windows | local | required | dev workstation | Stage 9.2 iteration 5 (working tree) | passed (fakes; no live release) | `TestRerunCreatesNothingTwice` (a second signing gives other Windows wheel bytes, and the wheels of the published `manifest.txt` are recorded), `TestGHClient` (a draft left by a failed run is resumed, not created again), `TestRunRelease` (untracked and ignored Python sources refused), `TestReleaseCheckRefuses` (`ncipollo/release-action` and `curl` refused in `dsh-publish`) |

## Release wheels

Written by the release job (M4-C-12): each release wheel beside the 39.20 acceptance wheel of its platform (`publish.RecordWheels`, checked by `publish.CheckWheelRecords` against the DH-S-39 "Acceptance wheels" table). Empty: no release is published and DH-S-39 records no acceptance wheel yet.

| Platform | Release wheel | Release SHA-256 | Acceptance wheel | Acceptance SHA-256 |
| --- | --- | --- | --- | --- |

## Owner defaults (M4-C-10)

DH-S-46 has no impl.md sec. 9.1 default (README, "Owner defaults to answer before a stage starts").

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| Pages deployment (D-4, M4-DOD-4) | Read-only GitHub API queries for the Pages site | `has_pages=false`; `GET /repos/smartpcr/agent-plugin/pages` returned 404 | evaluator, iteration 1 | 7d5c872 | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
The Stage 9.1 changes are on branch `ws/harness-DSH-M4/phase-signed-release-and-known-limits-stage-catalogues-operator-guide-and-documentation-website` and are not merged. Every pass in this record was run at the branch head bef3734b (the merge of `origin/main` onto 274f02b, which carries 8f00a03 and 274f02b: `cli.Check`, the rewritten guide test, the revised operator guide, safety page and golden). Earlier passes recorded at 74e426f are superseded; that commit predates `cli.Check` and the current guide. A later branch commit that edits only this record does not change the tested code. Go 1.27.4. Hugo v0.171.1 (`go -C tools/hugo tool hugo version`). No release binary is built at this stage.

### Environment and fixture
Windows (NT 10.0.28000) with go1.27.4 windows/amd64, and Ubuntu 24.04.5 LTS under WSL with go1.27.4 linux/amd64. The catalogue fixture is an in-process headless host on a temporary home (`dshcat*`) with every shipped preset declared. The site is built into a temporary directory (`dshsite*`).

### Exact tests and commands
- `go -C src/harness test ./tools/catalog/ ./internal/release/catalogs/` (Windows and WSL; `-count=1` after a docs-only edit, as `docs/` lies outside the module's test cache)
- `go -C src/harness test -race ./internal/cli/` (`cli.Check`)
- `go -C src/harness test ./internal/archtest/ -run Hugo`
- `GOWORK=off GOFLAGS= go -C tools/hugo test ./...`
- `GOWORK=off GOFLAGS= go -C tools/hugo tool hugo --source ../../website --panicOnWarning --destination <dir>`
- `GOWORK=off GOFLAGS= go -C tools/harness-gate test -count=1 . -run TestWorkflowsLint` (`.github/` lies outside that module, so a cached result would not see `docs.yml`), `go -C tools/harness-gate test ./modcheck/` and `go -C tools/harness-gate test . -run TestModulesGatePassesOnRepository -timeout 40m` (3 product, 1 test and 4 tools modules, `tools/hugo` tidy and verified)

`DSH_REQUIRE_SCENARIOS` was not set; the stage has no guarded scenario in Stage 9.1.

Stage 9.2 (iteration 2; Windows, go1.27.4 windows/amd64; run on branch head ba13eb25 with this iteration's changes in the working tree, then committed by Forge):
- `GOWORK=off go -C tools/harness-gate test ./publish/ ./closure/ -cover`: publish 93.0%, closure 86.2% (floor 85, M4-C-22)
- `GOWORK=off go -C tools/harness-gate test ./publish/ -run 'TestReleaseManifestComplete|TestWheelProvenanceRecorded' -update` (regenerates both goldens; refused under `CI`)
- `GOWORK=off go -C tools/harness-gate vet ./publish/ ./closure/`, `gofmt -l tools/harness-gate/publish tools/harness-gate/closure`, `GOWORK=off go -C tools/harness-gate build ./...`
- `GOWORK=off go -C tools/harness-gate test ./acceptance/ ./candidate/`
- `go -C src/harness test -tags e2e ./test/e2e/harness-DSH-M4/ -run 'TestE2E_signed_release_and_known_limits_catalogues|TestCgw'` (this record still parses with the "Release wheels" section)
- `git check-ignore -v tools/harness-gate/publish/testdata/release/manifest.golden` (exit 1: not ignored)

Stage 9.2 (iteration 3; Windows, go1.27.4 windows/amd64; working tree, committed by Forge):
- `GOWORK=off go -C tools/harness-gate test ./publish/ ./closure/ -cover`: publish 91.6%, closure 86.2%
- `GOWORK=off go -C tools/harness-gate test . -run 'TestNothingPublished|TestReleaseCheckRefuses|TestPublishCommands|TestWorkflowsLint'`
- `GOWORK=off go -C tools/harness-gate run . release --root ../..` (exit 0: "no dsh release job other than dsh-publish, which publishes only through harness-gate publish")
- `GOWORK=off go -C tools/harness-gate test -tags e2e ./test/e2e/harness-DSH-M2/ -run TestE2E_m2_milestone_closure_milestone_m2_declaration_and_enabling_check`
- `GOWORK=off go -C tools/harness-gate vet ./...`, `GOWORK=off go -C tools/harness-gate build ./...`, `gofmt -l` on the changed files

Stage 9.2 (iteration 5; Windows, go1.27.4 windows/amd64; working tree, committed by Forge):
- `GOWORK=off go -C tools/harness-gate test ./publish/ ./closure/ ./guarded/ -cover`
- `GOWORK=off go -C tools/harness-gate test . -run 'TestNothingPublished|TestReleaseCheckRefuses|TestPublishCommands|TestWorkflowsLint|TestGuardedBatch467'`
- `GOWORK=off go -C tools/harness-gate test -tags e2e ./test/e2e/harness-DSH-M2/ -run TestE2E_m2_milestone_closure_milestone_m2_declaration_and_enabling_check`, `GOWORK=off go -C tools/harness-gate run . release --root ../..`
- `go -C src/harness test ./internal/release/lifecycle/ -cover`, `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/`

### Run identifiers
Local runs only; no CI run of `docs.yml` exists yet because the workflow is not on `main`. Credential kind: `none` (no model is called).

### Results
Every command above passed at bef3734b; each `go test` ran with `-count=1` (Windows; the catalogue command also under WSL). The Pages deployment did not run: `not run (Pages not enabled; parked until merge by the operator)`. That row is open, not passed.

Stage 9.2: every Stage 9.2 command above passed on Windows. These are local fixture passes over injected signers, clients and wheel builders, a temporary git repository and fixture records. No GoReleaser dist was built, no binary was signed with a real certificate, no `release.yml` job ran, no release or tag was created, no draft was deleted, and the WSL lane was not run for Stage 9.2.

### Manual checks
One row is in the register above: the read-only Pages queries. They found Pages not enabled.

### Cleanup evidence
The generator and the site tests remove their temporary home and build directory; no file outside `docs/reference/` is written by the generator.

### Open items
- First Pages deployment: after the merge, the operator enables Pages and `docs.yml` runs on `main`. A follow-up then records the URL (`https://smartpcr.github.io/agent-plugin/`), the deployed commit (the site's `commit.txt`, written from `GITHUB_SHA`), the HTTP 200 on the URL, that the index links the operator guide, the catalogues and the protocol reference, and that it links no known-limits page yet.
- Stage 9.2: the run of batch 46.7 on a clean Windows VM as a standard user (the runner is written; it needs two published signed releases and an operator-supplied session export); creating the `release-signing` environment with its reviewers, secrets and variables; the operator-guide manual check; the real signing certificate; then 46.4 to 46.7 and the wheel provenance list (M4-C-12) once DH-S-39 closes.
