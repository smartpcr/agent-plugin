# DH-S-23 evidence

Closure status: open

Evidence record of impl.md DH-S-23 for story `harness:DSH-M4`. This file holds **Stage 2.5** of the
implementation plan: steps 23.13 (held-open items H-2, H-3 and H-5) and 23.14 (the guarded
`DH-E-STORAGE-2` batch). The other DH-S-23 steps (23.1..23.12) are recorded by their own workstreams.
DH-S-23 is **not** `built`. Still missing: the 23.14 guarded record (the runner is built), the owner
confirmation of the quote recogniser limits, gate lane runs that pass on the evidence commit, and reviewer
approval. The process-level proofs passed in iteration 3.
`test/harness/acceptance-index.yaml` keeps `DH-S-23: open`.

**Kind.** Build, P0. Entry: impl.md DH-S-23 entry line (DH-S-16, DH-S-7, DH-S-8, DH-S-9, DH-S-11 and
DH-S-14 built; `closure.M4StageEntries`).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 23.13 | H-2, H-3: DH-D-SDK-4 over C87/C88, `internal/wire/sdkserver` | `d3589447` (branch `ws/harness-DSH-M4/phase-core-session-and-context-parity-stage-provider-held-open-closure-and-storage-guarded-batch`, not merged) | exact-id route check against `llm.catalogue`; inline images admitted through `storage/attachments` (`AdmitImage`, `SaveAdmitted`) |
| 23.13 | `llm.catalogue` boot item (C87 provider) | iteration 2 of the branch above | `internal/boot/builtin/catalogue.go`; listed in `optional.yml` (a layer inserts it, M4-C-10) |
| 23.13 | H-5: DH-D-API-5 over C87, `internal/host/conversation`, `internal/host/routes/sessions` | iteration 2 of the branch above | `ResolveModel` and `Catalogue` on the commands; `GET /models` (`session.models`); `PUT /sessions/{sid}/model` answers 400 `conversation.unknown-model` naming the id |
| 23.14 | DH-E-STORAGE-2 guarded runner and `harness-scenarios.yml` entry | `b7b22501` (iteration 4) and iteration 5 (not merged) | built: driver verbs `upload-begin` and `maintain` and flags `--sent`, `--gen-jpeg`, `--await-serve`; testhook item `storage.testkit-upload-hold` (holds an upload after its object is published, before its record); workflow job `s23` (WSL lab runner, signed-in claude). `tools/harness-gate/inputs/guarded-dh-s-23.env` serves the signed-in claude-code route, as the contract requires; the guarded gate refuses replay inputs for DH-E-STORAGE-2 (`guarded.NoReplay`, `TestGuardedStorage2RefusesReplayInputs`). The replay templates are `inputs/diagnostic-dh-e-storage-2.env`, which no workflow loads. |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Catalogue validates the route by exact id (SDK, in-process) | Windows | local | required | dev workstation, memstore rig | `d3589447` | passed (`sdkserver` `TestCatalogueValidatesTheRouteByExactID`) | |
| Inline image admitted and stored once (SDK, in-process) | Windows | local | required | dev workstation, memstore rig | `d3589447` | passed (`TestInlineImageIsAdmittedAndStoredOnce`, `TestInlineImageRefusals`) | |
| Catalogue item provides `llm.catalogue` | Windows | local | required | dev workstation | iteration 2 | passed (`boot/builtin` `TestCatalogueItemProvidesTheCatalogue`) | |
| Conversation resolves models by exact id | Windows | local | required | dev workstation, modernc SQLite temp file | iteration 2 | passed (`host/conversation` `TestCatalogueResolvesModelsByExactID`) | |
| Web routes serve the catalogue (loopback HTTP, in-process host) | Windows | local | required | dev workstation, real listener on 127.0.0.1 | iteration 2 | passed (`routes/sessions` `TestModelRoutesServeTheCatalogue`) | |
| SDK refuses an inexact route and admits an inline image (`dsh` over stdio, 2 MB PNG) | Windows | local | required | dev workstation, built `dsh` (`testkit/dshbin`) on a `testkit/temphome` home, modernc SQLite | iteration 3 | passed (`boot/builtin` `TestReleaseSDKCatalogueAndInlineImage`: `vendor/model-` refused `llm/unknown-route`; one `big.png` name, one object, one log row naming its digest and `image/png`) | |
| Web host serves the catalogue (`dsh web` on loopback) | Windows | local | required | dev workstation, built `dsh web --port 0` under `testkit/termhost` on a short temp home | iteration 3 | passed (`boot/builtin` `TestReleaseWebServesTheCatalogue`: `GET /models` equals both entries and the default; `PUT` model `vendor/model-` is 400 naming the id; `vendor/model-b` is 200) | |
| DH-E-STORAGE-2 | Linux (WSL) | guarded | required | | | not run. The operator triggers job `s23` on the lab venue, on the signed-in claude-code route. The claude-code route renders an image as a text placeholder (`clientroute` render), so this row cannot read passed until that route carries images; the operator assigned that to a separate workstream (`storage2-signed-in-images`). Maintenance is the product collector run by the driver, because no profile mounts `storage.retention` | |
| DH-E-STORAGE-2 replay diagnostic (not acceptance; `no replay row counts`) | Windows | local | diagnostic | dev workstation, `testkit/temphome` scratch home, `llm.replay` route, inputs `diagnostic-dh-e-storage-2.env` | iteration 5 tree (`src/` identical to `b7b22501`) | passed, 47.06 s (`TestImageSurvivesCrashRestartAndCollection`; kill at the upload hold, restart, collection, forked-parent delete). Counts toward no closure | |
| All rows | Windows | local lane | required | dev workstation, detached worktree, go1.27.4 | `9d533fc2` | failed at gate 1/14 gofmt (`win-9d533fc-20261201T2035Z.txt`, sha256 `13f0fae0…`): `delegate/steer/steer.go` and `util/egress/sysproxy_other.go` are not gofmt-formatted. Both come from base commit `670506f6` (#397), outside this diff; the operator kept the fix in this stage (`base-gofmt-fix`). No later gate ran | |
| All rows | Linux (WSL) | local lane | required | Ubuntu-24.04 ext4 clone, go1.27.4 | `9d533fc2` | failed at gate 1/14 gofmt, the same two files (`wsl-9d533fc-20261201T2035Z.txt`, sha256 `ce369cc2…`); the release rehearsal passed (`…-rehearse.txt`). No later gate ran | |
| All rows | Windows | local lane | required | dev workstation, detached worktree, go1.27.4 | `e434d808` | gofmt passed; failed at gate 2/14 vet (`win-e434d80-20261201T2041Z.txt`, sha256 `76DE9056…`). Of 87 flagged files, this branch introduced only `boot/builtin/release_catalogue_test.go:201,275` (`time.Sleep`, QG-4); iteration 9 replaces both with ticker/exit/deadline waits. The rest (for example `routes/sessions/routes.go:444` and `host/conversation/conversation.go:268`, typeassert; `delegate/jobs/local`, QG-4/QG-5; `loader/provenance_test.go:66`) are on lines unchanged from base `8caba586` (`git blame`); the operator paused for a base fix (`base-vet-findings`). No later gate ran | |
| All rows | Linux (WSL) | local lane | required | Ubuntu-24.04 ext4 clone, go1.27.4 | `e434d808` | gofmt passed; failed at gate 2/14 vet with the same findings (`wsl-e434d80-20261201T2041Z.txt`, sha256 `26661A0D…`); the rehearsal passed. No later gate ran | |
| All rows | macOS | | required | | | not run (macos-return-stage) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| A fork remembers its origin in two header fields; provider display names | I1 Q2; U-K2-11 | as in impl.md sec. 9.1 | yes, 2026-12-01 | operator, Forge answer `owner-defaults` ("Confirm all defaults") | none: an operator answer, not a commit |
| Export carries committed events only | session-views specification | as in impl.md sec. 9.1 | yes, 2026-12-01 | operator, Forge answer `owner-defaults` ("Confirm all defaults") | none: an operator answer, not a commit |
| The quote recogniser has the stated limits | session-views specification | as in impl.md sec. 9.1 | pending: the `owner-defaults` question did not name it | | |

## Operator decisions (Forge answers, 2026-12-01)

| Question | Answer | Effect on this record |
| --- | --- | --- |
| `base-gofmt-fix` | Keep the fix in this stage | The newline fix to `delegate/steer/steer.go` and `util/egress/sysproxy_other.go` stays (iteration 7) |
| `base-vet-findings` | Pause until a base fix for the vet findings merges | Lanes are re-run after the base fix; until then no lane can pass gate 2 |
| `catalogue-boot-provider` | Add a config-driven catalogue component in this workstream | Done: `boot/builtin/catalogue.go` (`llm.catalogue`, iteration 2) |
| `dhs23-preexisting-failures` | Their owning workstreams fix them | `TestReleaseStorage6Seed` (`pixel.png`), archtest and `ui/msg` gallery keys are not fixed here |
| `preexisting-test-failures` | Fix them in a separate repair workstream | This branch already repairs the fixture of sdkserver `TestComponentWaitsForTheRuntimeAndChecksRoutesAgainstIt` (`wire/sdkserver/component_test.go` now provides `tools.prompt`, which `wire.sdk` injects); it passes on this branch. The remaining failures, archtest `TestEgressCensus` (`tools/endpoint`, `tools/scriptwire`) and `TestNoSetenvOutsideTheStarter` (`testkit/scenario/scenario.go:517`), are not fixed here and go to the repair workstream |
| `storage2-maintenance-driver-side` | Accept driver-side collection | The 23.14 runner keeps running the product collector from the driver |
| `storage2-signed-in-images` | Add image support to the claude-code route (separate workstream) | The guarded `s23` record waits on that workstream; replay stays diagnostic only |
| `human-review-auth` | Pause until a reviewer approves | Not approved yet: `host/routes/sessions/routes.go` (GET /models `access.On()`) and the sign-in handling in `boot/builtin/release_catalogue_test.go` |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| | none | | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source: branch commits `d3589447` (iteration 1), `04802089` (iteration 2), `5f9bff2d` (iteration 3),
`b7b22501` (iteration 4) and the iteration-5 tree, whose `src/` equals `b7b22501` (`git diff --stat HEAD -- src`
is empty). None is merged. The process proofs build `dsh` per test run (`testkit/dshbin`) and record no digest.
The replay diagnostic ran these builds, go1.27.4 windows/amd64:
- `dsh`: `go build -tags testhook ./cmd/dsh`, SHA-256 prefix `1A21DE901EF5938F`.
- `dsh-scenario-driver`: `go build -tags=testhook,e2e ./internal/testkit/scenariodriver/cmd/dsh-scenario-driver`, SHA-256 prefix `EC855BF6F1DC336E`.

No lane or guarded binary is recorded yet.

### Environment and fixture
Windows workstation. The in-process tests run on a memstore (SDK) or on a modernc SQLite file under
`t.TempDir()` (conversation, web routes). The replay diagnostic runs real `dsh` on a `testkit/temphome`
scratch home, using the driver's generated 20 MP GPS-EXIF JPEGs.

### Exact tests and commands
From `src/harness`:
`go test ./internal/wire/sdkserver/ ./internal/boot/builtin/ ./internal/boot/catalog/ ./internal/boot/profile/ ./internal/host/conversation/ ./internal/host/routes/sessions/ ./internal/ui/product/`;
`DSH_REQUIRE_SCENARIOS` is unset for that command (it runs no scenario).

The replay diagnostic, iteration 5, from `src/harness`:
1. Build the two binaries above into one directory.
2. Put that directory first on `PATH` and set `DSH_BIN` to its `dsh`.
3. Export the nine `DSH_SCENARIO_STORAGE2_*` values of `tools/harness-gate/inputs/diagnostic-dh-e-storage-2.env`.
4. Run `go test -count=1 -tags scenario ./internal/testkit/scenarios/ -run '^TestImageSurvivesCrashRestartAndCollection$' -v`.

The guarded command, which has not run, is job `s23`:
`harness-gate inputs --file tools/harness-gate/inputs/guarded-dh-s-23.env --github-env`, then
`harness-gate guarded --story harness:DSH-M4 --stage DH-S-23 --lane wsl --evidence artifacts/harness/DH-S-23-guarded-<sha>.txt`.

### Run identifiers
No CI run and no guarded run. The replay diagnostic is a local console run with no run id. Credential kind: `none`
(no real model was called; `llm.replay`). The guarded record will be `claude` (signed-in claude-code).

### Results
The combined package command above does not pass as a whole. Every package passes except `internal/boot/builtin`,
where `TestReleaseStorage6Seed` fails at `release_storage_test.go:34` with `pixel.png ... png: invalid
format: not a PNG file`. The fixture `test/replay/testdata/storage6-seed/workspace/pixel.png` is not a valid
PNG, and neither it nor the test differs from the branch base. It is outside this diff; the operator assigned
it to its owning workstream (`dhs23-preexisting-failures`). The other `boot/builtin` tests pass, the process proofs among them. The driver package passes.
`internal/ui/msg` `TestEveryKeyHasBothLanguages` fails on untyped
`gallery.*` entries, and it fails the same way on the branch base without this stage's diff. Also assigned to
its owning workstream.

### Manual checks
None.

### Cleanup evidence
Not recorded yet: the before-and-after home listing belongs to the 23.14 guarded record.

### Open items
H-2, H-3 and H-5 close at step 23.13 (`closure.M4HeldOpen`). Their code and local tests are in place:
H-2 and H-3 in `internal/wire/sdkserver`, and H-5 in `internal/host/conversation` and
`internal/host/routes/sessions`. They are recorded closed only when this record closes. Still owed:
- the 23.14 guarded record (job `s23`, operator-triggered), after the claude-code image workstream lands;
- passing lane runs on the evidence commit. The `9d533fc2` lanes stopped at gofmt on two base files. Iteration 7
  adds the missing final newline to each file, a formatting-only change with no code change (`gofmt -l` on both is
  now empty). `origin/main` (`8caba586`) still lacks it. The `e434d808` lanes then passed gofmt and stopped at
  vet, which reports base findings in 80+ files outside this diff. Closure waits until those are fixed on the base;
- the owner confirmation of the quote recogniser limits (the other owner defaults are confirmed above);
- reviewer approval of the access and sign-in files named under Operator decisions.
