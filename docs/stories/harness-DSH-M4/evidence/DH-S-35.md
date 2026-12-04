# DH-S-35 evidence

Closure status: open

Evidence record of impl.md DH-S-35 for story `harness:DSH-M4`. Implementation-plan Stage 6.6 builds the
telemetry exporter (step 35.5), local feedback (step 35.6) and the `service:otlp-sink` test receiver.
DH-S-35 is **not** `built`: the guarded batch of step 35.7 has a runner entry (`--batch 35.7`) but has not run on any
commit, so every Windows and Linux row below is pending (operator answer `guarded-35-7-venue`: "Record
DH-S-35 evidence as open with rows pending"). Steps 35.1 to 35.4 belong to Stage 6.5. Steps 35.8 and 35.9 belong to Stage 6.12, which
removes the vendor-account sign-in withdrawn by [DH-ADR-41](../../../harness/design.md#dh-adr-41).

**Kind.** Build, P1. Entry: impl.md DH-S-35 entry line (DH-S-34, DH-S-33, DH-S-23; DH-S-21 for step 35.7).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 35.1 | DH-D-HUMAN-8 stored secrets under an OS-keychain key | | Stage 6.5 |
| 35.2 | DH-D-HUMAN-9 an installation has an identifier only after opting in | | Stage 6.5 |
| 35.3 | DH-D-LLM-5 vendor provider at parity | | Stage 6.5 |
| 35.4 | DH-D-CONNECT-8 vendor search and fetch providers | | Stage 6.5 |
| 35.5 | DH-D-HOST-5 OTLP/HTTP JSON exporter, bounded by bytes, no default destination | | Stage 6.6: `internal/host/telemetry/otlplog`; TC-22 `TestExporterBoundedBySizeAndStoppedByOffSwitch` against `internal/testkit/otlpsink` |
| 35.6 | DH-D-HUMAN-10 feedback saved locally with per-item versions | | Stage 6.6: `internal/human/feedback`; `TestRecordEditWithdrawKeepsThreeVersionsLocally` (SQLite temp home, zero egress); held open: H-15 (no session upload) |
| 35.7 | Guarded batch: `DH-E-STORE-5`, `DH-E-HUMAN-3`, `DH-E-LLM-6`, `DH-E-STORE-1` (feedback form, M4-I-7) | | open: `harness-gate guarded --batch 35.7` (WSL and Windows lanes; `os-keychain` preflight; secret scan of the record; `DH-E-STORE-1` borrowed from DH-S-16 and run only in its feedback form `TestTwoProcessesFileFeedbackAcrossATakeover`, `Batch.Forms`); that form is authored as a `//dsh:scenario-form` variant with its inputs in `tools/harness-gate/inputs/guarded-dh-s-35.env` and passed once locally on Windows, not on the guarded venue; `DH-E-HUMAN-3` is authored as `TestStoredKeyStaysInTheKeychain` (`human_keychain_scenario_test.go`, five `DSH_SCENARIO_HUMAN3_*` templates and `DSH_SCENARIO_HUMAN3_LEG`, which binds the protection a run accepts: desktop legs must keep the value in the keychain and fail on the file fallback even when set warned, only Linux headless may fall back to file, `TestHuman3ProtectionIsBoundToTheLeg`) and checked only against stand-in templates locally; `dsh secret set` already stores through `human.secrets`, whose key backend `auto`/`keychain` keeps in the OS keychain, but its venue inputs wait on a keychain listing and `dsh secret reset`, which the product does not have yet; the STORE-1 form reads its log through `DSH_SCENARIO_STORE1_LOG` (driver verb `feedback-log`) rather than importing product code; `DH-E-LLM-6` has no scenario test yet; the runner fails closed on both; not run |
| 35.8 | DH-ADR-41: remove the vendor-account sign-in code (`human/authz`, the `account` credential kind and route, sign-out cancellation); keep the keychain store, `human/identity`, the API-key route and the version 3 `credential` field | | Stage 6.12 |
| 35.9 | Re-author `DH-E-LLM-6` (images on the key route) and drop the `vendor-account` sign-in probe from batch 35.7's preflight | | Stage 6.12 |

## Scenarios

The guarded runner writes one row per scenario and lane. The macOS rows are `not run
(macos-return-stage)`: D-2 excludes them, so they do not hold the stage open.

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-STORE-5 | Linux (WSL) | guarded | required | scratch home | | pending (batch 35.7 not run) | |
| DH-E-STORE-5 | Windows | guarded | required | scratch home | | pending (batch 35.7 not run) | |
| DH-E-STORE-5 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-HUMAN-3 | Linux (WSL) | guarded | required | scratch home, Secret Service | | pending (batch 35.7 not run; scenario authored, venue inputs not supplied) | |
| DH-E-HUMAN-3 | Windows | guarded | required | scratch home, Credential Manager | | pending (batch 35.7 not run; scenario authored, venue inputs not supplied) | |
| DH-E-HUMAN-3 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-LLM-6 | Linux (WSL) | guarded | required | scratch home, vendor API key supplied at run time | | pending (batch 35.7 not run; scenario test not authored; binding `m4-llm6-guarded-binding` open) | |
| DH-E-LLM-6 | Windows | guarded | required | scratch home, vendor API key supplied at run time | | pending (batch 35.7 not run; scenario test not authored; binding `m4-llm6-guarded-binding` open) | |
| DH-E-LLM-6 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-STORE-1 | Linux (WSL) | guarded | required | scratch home | | pending (batch 35.7 not run) | |
| DH-E-STORE-1 | Windows | guarded | required | scratch home | | pending (batch 35.7 not run) | |
| DH-E-STORE-1 | macOS | guarded | required | | | not run (macos-return-stage) | |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 35.5 | With every sender off, run a turn behind the recording proxy and record that only the model request left | | | | manual |
| 35.5 | Turn the exporter on, then use the off-switch, and record what the collector received | | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Not recorded yet. The guarded run record gives the source commit and the `dsh` build when batch 35.7 runs.

### Environment and fixture
- Steps 35.5 and 35.6 (package tests, no venue): the exporter tests start `otlpsink`, an `httptest`
  receiver on loopback; the feedback tests open the modernc SQLite store on a `temphome` and record egress
  through `egresstest` (zero requests and zero lookups asserted).
- Batch 35.7 (pending): scratch homes on the Windows and Linux (WSL) lanes, the OS keychain with the
  `os-keychain` preflight (`TestSystemKeychainPreflight` in `internal/human/secret/keychain` through the product backend: store, read back and compare, delete, verify gone; fails closed on any step) and, for `DH-E-LLM-6`, a
  vendor API key supplied at run time with the `vendor-key` preflight (one listing request on route
  `deepseek-official`). The `vendor-account` sign-in probe was withdrawn by DH-ADR-41; step 35.9 drops it.

### Exact tests and commands
- `go -C src/harness test -race -cover ./internal/host/telemetry/otlplog/` (35.5, TC-22).
- `go -C src/harness test -race -cover ./internal/human/feedback/` (35.6).
- Batch 35.7, per lane (not run yet): `harness-gate guarded --lane wsl --batch 35.7 --evidence <record>` and
  `harness-gate guarded --lane windows --batch 35.7 --evidence <record>` (tools module, `GOWORK=off`).

### Run identifiers
None yet.

### Results
Package tests of steps 35.5 and 35.6 pass on the development host (see the iteration summaries). Every
guarded row above is pending; the macOS rows are excluded.

### Cleanup evidence
None yet. Batch 35.7 must record the session logs from both processes, the keychain listing before and
after, the ids in the upload index with their deletion at the vendor (the list is kept if a delete
fails), and a secret scan of every run record.

### Open items
- The vendor API key of `DH-E-LLM-6` waits on its binding (`m4-llm6-guarded-binding`, with
  `m4-provider-credentials`); the scratch-home listings come from the scenario tests once authored. The
  `vendor-account` sign-in probe that waited here was withdrawn by DH-ADR-41.
- Steps 35.8 and 35.9 (Stage 6.12): remove the vendor-account sign-in code and re-author `DH-E-LLM-6`.
- `DH-E-STORE-1` is indexed once, under DH-S-16; batch 35.7 borrows it (`Batch.Borrowed`, checked by
  `Batch.Lend`) pending review of that choice (open question `store1-in-35-7`).
- Venue inputs of `DH-E-HUMAN-3` (needs a keychain listing and `dsh secret reset`; set already exists) and the scenario test of `DH-E-LLM-6`.
- H-15: feedback has no session upload until DH-S-50 (step 50.8).
- DH-S-35 stays `open` in `test/harness/acceptance-index.yaml` until these close.
