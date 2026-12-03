# DH-S-36 evidence

Closure status: open

Evidence record of impl.md DH-S-36 for story `harness:DSH-M4`, implementation-plan Stage 6.7 (Office
Documents through LibreOffice, steps 36.1 to 36.5). The work is on branch
`ws/harness-DSH-M4/phase-connectors-plugins-credentials-and-operations-stage-office-documents-through-libreoffice`
and is not merged. Steps 36.1 to 36.4 are implemented and their stage-owned checks pass locally (results
below). The Office skills ship, so H-11 is closed (struck below). Step 36.5 is not complete: DH-S-36 stays
`open` in `test/harness/acceptance-index.yaml` and is not set `built` until the manual checks, the local
lanes on the merge commit and the security review of the confinement wiring are recorded (open items).

**Kind.** Build, P1. Entry: DH-S-25 (skills) and DH-S-34 (plugin-provided skills, H-12).

## Steps

| Step | Deliverable | State | Notes |
| --- | --- | --- | --- |
| 36.1 | DH-D-MEDIA-1 (C142) | built | `internal/media/office` contract and `office/core`: admission (`MaxConcurrent`, `MaxQueued`, input and output size), one job per source version shared by concurrent callers, LRU cache of kept results, missing-font report (`FontsIncomplete` when the scan was cut short), engine freshness probed after admission; the engine is looked up at each call, so a service mounted before its engine, or an engine replaced or unloaded, is followed |
| 36.2 | DH-D-MEDIA-2 (C142) | built | `office/soffice`: discovery (configured path, PATH, platform locations), minimum version 7.0.0, `office.StatusChanged` published on every change, headless runs under the sandbox plan through `world/subprocess` with a bounded output tail, a private profile per run, the process tree awaited; a missing LibreOffice is `office/unavailable` naming `soffice` (M4-C-17) |
| 36.3 | DH-D-MEDIA-3 (C142) | built | `office/raster`: page sizes from the PDF page tree (object streams included), every limit (count, side, pixels, bytes, dpi 24-600) checked before any engine run; one page cut to PDF then drawn to PNG per page (LibreOffice 7.4 or later); each PNG's size checked. No embedded PDF rasteriser (owner default) |
| 36.4 | DH-D-MEDIA-4 (C142) | built | `office/tools` (`office.tools`): `office_render` (pages, overflow-safe; dpi; save_dir, listing pages saved before a failed write; refuses `range`/`sheet` until DH-D-MEDIA-7 and a model without image input; images bounded by the configured `maxImages`/`maxImagePixels`/`maxImageDimension`/`maxImageBytes` and the model's image budget, before export and at admission), `office_convert` and `office_recalculate` (output written through `world/fs/ops`, create or, with `overwrite`, replace the version found). Declared, with the `office-tools` prompt section, once the durable `office.active` fold (a `session/views` fold over the log) records a successful Office skill load (`activationSkills`), which survives compaction, fork and resume; with no LibreOffice they stay declared and answer `office/unavailable`. Unloading `office.libreoffice` cancels and awaits its runs before the profiles are removed |
| 36.5 | close H-11 | open | H-11 is closed (below); DH-S-36 is not set `built` until the open items are recorded | `context/skill/office` ships `office`, `office-docx`, `office-xlsx`, `office-pptx` (rewritten text, golden `testdata/skill/office.golden`); the text names only the tools and arguments 36.4 builds. `service:fake-soffice` is `internal/testkit/fakesoffice` (built into `t.TempDir()`). `office.libreoffice` and `office.service` mount in `bundles/base.yml`; `office.tools` is a preset child listed in `bundles/optional.yml` like `tool.web` |

## Scenarios

Authored here, run in DH-S-39 (impl.md). None is run against a real LibreOffice in this record.

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| No PDF rasteriser is embedded: page images need LibreOffice | I2 Q12 | No PDF rasteriser is embedded: page images need LibreOffice | yes, as written | operator (Forge default answer `office-owner-defaults`) | branch HEAD |
| The Office skill text is rewritten | I1 Q9 | The terminal-location context stays at P2 and off; the Office skill text is rewritten | yes, as written | operator (Forge default answer `office-owner-defaults`) | branch HEAD |
| Minimum LibreOffice version | operator question | 7.0.0 (page images need 7.4.0: JSON filter options) | yes | operator (Forge default answer `libreoffice-min-version`) | branch HEAD |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 36.2 | Convert one document by hand on each platform | not run | | | manual |
| 36.2 | Rename the LibreOffice program and record the `unavailable` result | not run | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source commit: branch HEAD on top of `db532ccc` (the iteration-9 change set is uncommitted at the time
of this record; Forge commits it). Build identity: `go version go1.27.4 windows/amd64`; no release binary
is built by this stage.

### Environment and fixture
Windows 11 developer machine, local lane only. Sandbox: `sandboxtest.Resolver` with the `office` helper
kind listed as unconfined (`Confinement: off`) for the fake engine. External program: none; the engine
is `service:fake-soffice` (`internal/testkit/fakesoffice`, version `LibreOffice 24.2.0.3`, 7.3.7.2 for the
too-old case). Fixtures: `office/raster/testdata/three-pages.pdf`, `object-streams.pdf`, and DOCX packages
the tests write in memory.

### Exact tests and commands
Run from the repository root; `DSH_REQUIRE_SCENARIOS` unset.

- `go -C src/harness test -race -coverpkg=./internal/media/...,./internal/testkit/fakesoffice,./internal/context/skill/office ./internal/media/... ./internal/testkit/fakesoffice/... ./internal/context/skill/office ./internal/context/skill/fsprovider`
- `go -C src/harness test ./internal/boot/ ./internal/boot/builtin/ ./internal/boot/catalog/ ./internal/boot/profile/`
- `go -C src/harness build ./...`; `go vet -vettool=<harness-gate>` and staticcheck over `./internal/media/...`; `gofmt -l`

### Run identifiers
Local runs, no CI run and no run record yet (the lanes run on the merge commit). Credential kind:
`none` (no model is called).

### Results

| Check | Command | Result |
| --- | --- | --- |
| DH-T-LIBREOFFICEKIT-3, scenario "Missing LibreOffice is a typed refusal" (engine, and through `office_convert`/`office_render`) | `go -C src/harness test -race -run 'TestMissingSofficeIsTypedRefusal' ./internal/media/office/soffice/` and `-run TestToolsWithoutLibreOffice ./internal/media/office/tools/` | passed |
| scenario "Fake soffice conversion handled" (TC-23: output, tree gone, bounded tail) | `go -C src/harness test -race -run TestFakeSoffice ./internal/media/office/soffice/` | passed |
| DH-T-LIBREOFFICEKIT-5, page images | `go -C src/harness test -race -run TestPageImages ./internal/media/office/soffice/` | passed |
| engine binding follows mount order and replacement | `go -C src/harness test -race -run 'TestServiceFollowsTheBoundEngine|TestComponentsWithoutLibreOffice' ./internal/media/office/soffice/` | passed |
| office tools: activation, convert/recalculate through the workspace, render images, image budgets, pages saved before a failure, page-list overflow | `go -C src/harness test -race ./internal/media/office/tools/` | passed |
| `office.active` fold across compaction, fork, resume and user invocation; prompt section through `prompt.Assemble` | `go -C src/harness test -race -run TestOfficeActiveIsFoldedFromTheLog ./internal/media/office/tools/` | passed |
| unloading the engine during a running conversion | `go -C src/harness test -race -run 'TestFakeSoffice/closing' ./internal/media/office/soffice/` | passed |
| `office.active` preregistered in `session.views`: `office.tools` mounts after the registry sealed | `go -C src/harness test -race -run TestOfficeToolsMountAfterTheViewsSeal ./internal/boot/builtin/` | passed |
| malformed object streams (max-int offset, huge `/First` and `/N`) are refused, not a panic | `go -C src/harness test -run TestPageSizesRefuses ./internal/media/office/raster/` | passed |
| scenario "Office skills ship with the binary" (golden) | `go -C src/harness test ./internal/context/skill/office` | passed |
| office packages, coverage | first command above | passed; coverage 89.2% (gate 85%) |
| catalogue golden | `go -C src/harness test -run TestCatalog ./internal/boot/catalog/` | passed |
| boot tree mounts the skill catalogue | `go -C src/harness test ./internal/boot/` | passed |
| profile composition (composed.golden, layer operations) | `go -C src/harness test ./internal/boot/profile/` | fail (TestBuiltinProfilesCompose: wire.acp and ui.menu declarations only; failing on `main`, see open items) |
| builtin sets | `go -C src/harness test ./internal/boot/builtin/` | fail (TestReleaseStorage6Seed only; failing on `main`) |
| catalogue package | `go -C src/harness test ./internal/boot/catalog/` | fail (TestSourceRules only; failing on `main`) |
| vet, staticcheck, gofmt, build | as above | passed |

### Manual checks
Not run; see the register. They are recorded before the stage closes.

### Cleanup evidence
Each run directory is created under the test's temporary home and removed on unload; the fake's
process records show no surviving process after each call (`TestFakeSoffice`). Page images of
`office_render` are written to a temporary directory removed when the call returns.

### Open items
- ~~H-11~~: closed by 36.5 (the Office skills ship and name only the tools 36.4 builds).
- Manual checks of 36.2 (both platforms) are not run.
- Real LibreOffice runs (`service:libreoffice`) belong to DH-S-39.
- The confinement and unconfined-helper handling (`office/soffice/component.go`, `soffice.go`, `run.go`,
  `soffice_test.go`, `component_test.go`) and the tools' workspace writes (`office/tools/component.go`,
  `tools.go`, `active.go` and their tests) await the PR's security reviewer (operator answer
  `soffice-confinement-review`).
- Failing on `main` and unchanged by this stage: `boot/profile` TestBuiltinProfilesCompose (wire.acp,
  ui.menu declarations), `boot/builtin` TestReleaseStorage6Seed (`pixel.png` fixture), `boot/catalog`
  TestSourceRules (`internal/release/pywheel` uses `os.Exit`), and the `test/e2e/harness-DSH-M2` dh_s_14
  and dh_s_16 suites (their expected base tree predates `session.title`, `skill.office` and the other
  base entries already on `main`).
