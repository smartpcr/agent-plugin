# DH-S-23 evidence

Closure status: open

Evidence record of impl.md DH-S-23 for story `harness:DSH-M4`. This file holds **Stage 2.5** of the
implementation plan: steps 23.13 (held-open items H-2, H-3 and H-5) and 23.14 (the guarded
`DH-E-STORAGE-2` batch). The other DH-S-23 steps (23.1..23.12) are recorded by their own workstreams.
DH-S-23 is **not** `built`. Still missing: the 23.14 guarded record (the runner is built), the owner
answers, and gate lane runs on the evidence commit. The process-level proofs passed in iteration 3.
`test/harness/acceptance-index.yaml` keeps `DH-S-23: open`.

**Kind.** Build, P0. Entry: impl.md DH-S-23 entry line (DH-S-16, DH-S-7, DH-S-8, DH-S-9, DH-S-11 and
DH-S-14 built; `closure.M4StageEntries`).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 23.13 | H-2, H-3: DH-D-SDK-4 over C87/C88, `internal/wire/sdkserver` | `d3589447` (branch `ws/harness-DSH-M4/phase-core-session-and-context-parity-stage-provider-held-open-closure-and-storage-guarded-batch`, not merged) | exact-id route check against `llm.catalogue`; inline images admitted through `storage/attachments` (`AdmitImage`, `SaveAdmitted`) |
| 23.13 | `llm.catalogue` boot item (C87 provider) | iteration 2 of the branch above | `internal/boot/builtin/catalogue.go`; listed in `optional.yml` (a layer inserts it, M4-C-10) |
| 23.13 | H-5: DH-D-API-5 over C87, `internal/host/conversation`, `internal/host/routes/sessions` | iteration 2 of the branch above | `ResolveModel` and `Catalogue` on the commands; `GET /models` (`session.models`); `PUT /sessions/{sid}/model` answers 400 `conversation.unknown-model` naming the id |
| 23.14 | DH-E-STORAGE-2 guarded runner and `harness-scenarios.yml` entry | iteration 4 (not merged) | built: `tools/harness-gate/inputs/guarded-dh-s-23.env` (nine templates, checked by `TestGuardedDHS23CarriesEveryScenarioInput`), driver verbs `upload-begin` and `maintain` and flags `--sent`, `--gen-jpeg`, `--await-serve`, testhook item `storage.testkit-upload-hold` (holds an upload after its object is published, before its record), workflow job `s23`. The scenario passed locally on Windows against real `dsh` (43.7 s); that is not the guarded record. |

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
| DH-E-STORAGE-2 | Linux (WSL) | guarded | required | | | not run (runner built; the operator triggers job `s23` on the lab venue. The route is `llm.replay`, not a signed-in claude route, because the claude-code route renders no images. Maintenance is the product collector run by the driver, because no profile mounts `storage.retention`) | |
| All rows | Linux (WSL) | local lane | required | | | not run (lanes start on the evidence commit only) | |
| All rows | macOS | | required | | | not run (macos-return-stage) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| A fork remembers its origin in two header fields; provider display names | I1 Q2; U-K2-11 | as in impl.md sec. 9.1 | pending | | |
| Export carries committed events only, and the quote recogniser has the stated limits | session-views specification | as in impl.md sec. 9.1 | pending | | |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| | none | | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source: commit `d3589447` and the iteration-2 commit of the branch above (not merged). No binary is
recorded yet: the process proofs build `dsh` per test run (`testkit/dshbin`) and record no digest, and the lanes have not run.

### Environment and fixture
Windows workstation; the in-process tests run on a memstore (SDK) or on a modernc SQLite file under
`t.TempDir()` (conversation, web routes).

### Exact tests and commands
From `src/harness`:
`go test ./internal/wire/sdkserver/ ./internal/boot/builtin/ ./internal/boot/catalog/ ./internal/boot/profile/ ./internal/host/conversation/ ./internal/host/routes/sessions/ ./internal/ui/product/`;
`DSH_REQUIRE_SCENARIOS` is unset (no scenario ran).

### Run identifiers
No CI run and no local run record yet. Credential kind: `none` (no model was called).

### Results
The combined package command above does not pass as a whole. Every package passes except `internal/boot/builtin`,
where `TestReleaseStorage6Seed` fails at `release_storage_test.go:34` with `pixel.png ... png: invalid
format: not a PNG file`. The fixture `test/replay/testdata/storage6-seed/workspace/pixel.png` is not a valid
PNG, and neither it nor the test differs from the branch base. It is outside this diff and raised as an open
question. The other `boot/builtin` tests pass, the process proofs among them. The driver package passes.
`internal/ui/msg` `TestEveryKeyHasBothLanguages` fails on untyped
`gallery.*` entries, and it fails the same way on the branch base without this stage's diff. Raised as
an open question.

### Manual checks
None.

### Cleanup evidence
Not recorded yet: the before-and-after home listing belongs to the 23.14 guarded record.

### Open items
H-2, H-3 and H-5 close at step 23.13 (`closure.M4HeldOpen`). Their code and local tests are in place:
H-2 and H-3 in `internal/wire/sdkserver`, and H-5 in `internal/host/conversation` and
`internal/host/routes/sessions`. They are recorded closed only when this record closes. Still owed:
- the 23.14 guarded record (job `s23`, operator-triggered);
- the lane runs on the evidence commit;
- the owner answers above.
