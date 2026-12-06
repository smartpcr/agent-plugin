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
| Pages deployment (D-4, M4-DOD-4) | First Pages deployment | pending | Parked by the operator (answer to `pages-first-deploy`): Forge merges the branch, the operator enables GitHub Pages (source: GitHub Actions), and a follow-up records the URL and deployed commit here. In read-only queries during the iteration 1 review, `has_pages` was `false` and `GET /repos/smartpcr/agent-plugin/pages` returned 404. **No deployment has run, and none is claimed.** |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Six catalogues equal the committed files | Windows | local | required | dev workstation | bef3734b | passed | `go -C src/harness test -count=1 ./tools/catalog/ ./internal/release/catalogs/` |
| Six catalogues equal the committed files | Linux (WSL) | local | required | Ubuntu 24.04.5 LTS (WSL) | bef3734b | passed | same command under WSL; the catalogues are byte-identical on both |
| Hugo stays out of the product module | Windows | local | required | dev workstation | bef3734b | passed | `TestHugoStaysInTheToolsModule` (tools/hugo); `TestDshDependsOnNoHugo` (src/harness/internal/archtest) |
| Operator guide covers the lifecycle | Windows | local | required | dev workstation | bef3734b | passed | `TestOperatorGuideCoversTheLifecycle` and `TestCommandLineCheckRefuses` (src/harness/tools/catalog), `cli.Check` tests (`go -C src/harness test -race ./internal/cli/`), and `TestOperatorGuideGolden` against `tools/hugo/testdata/site/operator-guide.golden` |
| First deployment live | GitHub Pages | website-host | required | | | not run (Pages not enabled; parked until merge by the operator) | |
| DH-E-ELECTRONBUILDER-2 | Windows | guarded | required | | | not run (Stage 9.2, step 46.7) | |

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

### Run identifiers
Local runs only; no CI run of `docs.yml` exists yet because the workflow is not on `main`. Credential kind: `none` (no model is called).

### Results
Every command above passed at bef3734b; each `go test` ran with `-count=1` (Windows; the catalogue command also under WSL). The Pages deployment did not run: `not run (Pages not enabled; parked until merge by the operator)`. That row is open, not passed.

### Manual checks
One row is in the register above: the read-only Pages queries. They found Pages not enabled.

### Cleanup evidence
The generator and the site tests remove their temporary home and build directory; no file outside `docs/reference/` is written by the generator.

### Open items
- First Pages deployment: after the merge, the operator enables Pages and `docs.yml` runs on `main`. A follow-up then records the URL (`https://smartpcr.github.io/agent-plugin/`), the deployed commit (the site's `commit.txt`, written from `GITHUB_SHA`), the HTTP 200 on the URL, that the index links the operator guide, the catalogues and the protocol reference, and that it links no known-limits page yet.
- Stage 9.2: 46.4 to 46.7, the wheel provenance list (M4-C-12) and DH-E-ELECTRONBUILDER-2.
