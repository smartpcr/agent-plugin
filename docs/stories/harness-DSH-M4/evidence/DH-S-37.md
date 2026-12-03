# DH-S-37 evidence

Closure status: open

Evidence record of impl.md DH-S-37 for story `harness:DSH-M4`. This file holds the **Python SDK
and acceptance wheel** part (implementation-plan Stage 6.9, steps 37.3 to 37.6). Step 37.1
(DH-T-SDK-18..20) belongs to another stage and records its own rows here. DH-S-37 is **not**
`built` until the open items below close.

**Kind.** Build. Entry: the protocol schema (`src/harness/internal/wire/protoschema`) and the
DH-S-1 release rehearsal path.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 37.3 | DH-D-PYSDK-2 (C145) | branch `ws/harness-DSH-M4/phase-connectors-plugins-credentials-and-operations-stage-python-sdk-and-acceptance-wheel`, not merged | `protoschema/pygen.go` writes `src/sdk/python/dsh_sdk/wire.py` (golden `testdata/pysdk/wire.py.golden`) |
| 37.4 | DH-D-PYSDK-1 (C145) | same branch | `dsh_sdk/transport.py`, `client.py` (`Harness`, `Session`, `RunResult`), `errors.py` |
| 37.5 | DH-D-PYSDK-3 (C145) | same branch | `src/harness/internal/release/pywheel` (writer, `cmd/pywheel`); `.github/workflows/dsh-acceptance-wheel.yml` uploads to a draft release (see Open items) |
| 37.6 | DH-D-PYSDK-4 (C145) | same branch | `dsh_sdk/runtime.py` (`verify_runtime`, `runtime_path`), `dsh_sdk/launcher.py` (console entry `dsh = dsh_sdk.launcher:main`) |

## Scenarios

| Scenario | Test | Proof | Result |
| --- | --- | --- | --- |
| Generated Python stable (TC-25) | `protoschema.TestGeneratedPythonStable` | golden | pass |
| Wheel installs and runs on lane Python | `pywheel.TestWheelInstallsAndRunsOnLanePython` (venv in `t.TempDir()`, `verify_runtime()` reports `9.8.7`; no interpreter or pip fails the row) | service:python-runtime | pass (Windows 11, CPython 3.14.5) |
| Wheel bytes deterministic | `pywheel.TestWheelContentsAndDeterminism` | service:tempfs | pass |
| Go-written samples round-trip in Python (DH-T-PYSDK-8) | `pysuite.TestPythonRoundTripsGoSamples` (Go writes `tests/samples/messages.json` from `protocol` values and fails when it is stale; Python round-trips every sample, rejects a missing field, a wrong type and an out-of-enum value, ignores an unknown field) | golden | pass |

## Stage checks

| Check | Test | Result |
| --- | --- | --- |
| Target table and binary header checks (ELF, PE, Mach-O, macOS minimum) | `pywheel.TestTargetTableAndHeaderChecks` | pass |
| A tampered wheel (RECORD, binary, manifest) is refused | `pywheel.TestVerifyRefusesTamperedWheels` | pass |
| Python wire decoding and required-null round trip | `pysuite.TestPythonWireSuite` | pass |
| Client lifecycle, routing, handlers, robustness (malformed frames, stalled stdin, no implicit `$/cancel`, handler bound, per-run event bound, completion then exit, exact versions) | `pysuite.TestPythonClientSuite` | pass |
| DH-T-PYSDK-4: approval and question handlers run off the reader thread and call the client (`history()`); a question without a handler is answered method-not-found; `close()` and peer loss set the cancellation event; capability flags equal the registered handlers (none, approvals only, questions only, both) | `pysuite.TestPythonClientSuite` (`HandlerTest`) | pass |
| DH-T-PYSDK-5: runs go through `session/query`; a command run completes with its `commandId`; in one session a long run's overflow fails it alone while the queued short run succeeds; `history(after_seq)` returns what the failed run missed | `pysuite.TestPythonClientSuite` (`SameSessionRunTest`) | pass |
| DH-T-PYSDK-5, host completion orders (`sdkserver/runs.go`): a queued message discarded mid-turn (`[4,4]` inside `[1,5]`) and the active run both get their full events; messages claimed by one turn share its range; an overflow fails only the runs whose range meets the lost seqs | `pysuite.TestPythonClientSuite` (`RunBufferOrderTest`) | pass |
| A bundled host whose handshake names no build is checked through `dsh --version` in `start()`; a mismatch stops it | `pysuite.TestPythonClientSuite` (`BuildVersionTest`) | pass |
| The installed-wheel test's cache follows its inputs: `testdata/pysdk-sources.sha256` (kept current by `pysuite.TestPackageFingerprintIsCurrent`) and every Go and embedded file of `./cmd/dsh` | `pywheel.TestWheelInstallsAndRunsOnLanePython`; demonstrated by a Python-only edit: the `src/sdk` run failed on the stale fingerprint, and after the rewrite the `src/harness` install test reran (37 s, not `(cached)`) | pass |
| Console shim and `verify_runtime` intact vs. corrupted | `pysuite.TestPythonLauncherSuite` | pass |

Commands: `go -C src/harness test ./internal/release/pywheel/... ./internal/wire/protoschema/...`;
`go -C src/sdk test ./python/`.

## Wheels

Written by the step-37.5 tool (`go -C src/harness run ./internal/release/pywheel/cmd/pywheel
--target all --version 0.4.0-rc.1`) over `dsh` built for the six targets with `-trimpath -ldflags
"-s -w -X main.version=0.4.0-rc.1"`, `CGO_ENABLED=0`, `GOWORK=off`, Go 1.27.4, on the development
host from the working tree of the branch at `d8c16a85` (uncommitted changes). Two runs gave the
same bytes. These are rehearsal digests of an earlier tree (the Python package has changed since),
kept only to show the naming and determinism: the acceptance wheel's digests are the ones the draft
release lists, recorded here when the workflow runs (Open items).

| Wheel | SHA-256 |
| --- | --- |
| `dsh_sdk-0.4.0rc1-py3-none-manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64.whl` | `0c913020c1ba1c9555d8a87f9169b85d253e6482ba3ded97fdba73223528a580` |
| `dsh_sdk-0.4.0rc1-py3-none-manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64.whl` | `0d1a61d6d57d95aaa5045586d86cab506973a14d027ba82b8bc694dfd821fb52` |
| `dsh_sdk-0.4.0rc1-py3-none-macosx_13_0_x86_64.whl` | `69977b77c1e346becf75ae0ce0673f6c53dedcc48e3a0680373a497a0d40d5f1` |
| `dsh_sdk-0.4.0rc1-py3-none-macosx_13_0_arm64.whl` | `a8695d8ef9ef120603d8bff9d9bf0e5a64f32bcae61b82de8b3b5f7561d92e8c` |
| `dsh_sdk-0.4.0rc1-py3-none-win_amd64.whl` | `c0a2e7fa8efbbfd41da16a027ff74d1c4aeea3d43236426a1a3ac828bf2d0ca0` |
| `dsh_sdk-0.4.0rc1-py3-none-win_arm64.whl` | `14c92457e40e44644eb91efc1fc608731c50ad52affcd83b79dbb4ba68e9de54` |
| `dsh_sdk-0.4.0rc1-py3-none-any.whl` | `cf2b1f0d00ba2c58603058a1c01528396e0b1bb3e77599f58761e736ac2e3e03` |

## Decisions

- **Separate dispatch-only workflow.** The acceptance rehearsal is
  `.github/workflows/dsh-acceptance-wheel.yml`, not a job in `release.yml`: the M2 release check
  (`harness-gate release`, M2-DOD-7) holds `release.yml` byte-equal to its base copy and refuses any
  file naming dsh in it, and any workflow on a tag push or release event. The new workflow runs only
  on `workflow_dispatch`, creates the release with `--draft`, refuses a release that exists and is
  not a draft, and has no publish step. The operator confirmed this choice
  (question `acceptance-wheel-workflow-location`: "Keep separate dispatch-only workflow").

## Open items

- Run `dsh-acceptance-wheel` once the branch is merged (a dispatch-only workflow can run only from
  the default branch) and record the draft release's wheel names and SHA-256 above.
- Green Windows and WSL gate lanes (`tools/harness-gate/lanes/win.ps1`, `wsl.sh`) on the final
  product commit of this stage, with the tested commit recorded here (M4-DOD-2). **Blocked by the
  base branch:** on the branch tip after merging `origin/main` at `e89c9634`, `harness-gate` (the lanes'
  gate) stops at gate 1/14: `gofmt` lists `src/harness/internal/world/fs/changes/component.go` (#442)
  and `src/harness/test/e2e/harness-DSH-M4/connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets_test.go`
  (#453), and `harness-gate trace-tests` fails on `src/harness/internal/world/terminal/fence_test.go:27`
  (#416). All three files are byte-equal to `origin/main` and outside this stage. Both lanes were run
  on this stage's product commit `301a3660` and stop at that gate:

  | Lane | Command | Result | Record |
  | --- | --- | --- | --- |
  | Windows | `pwsh -File tools/harness-gate/lanes/win.ps1` | gate exit 1 at gofmt (base files above) | `docs/stories/harness-DSH-M1/evidence/runs/win-301a366-20261203T0139Z.txt` |
  | WSL (ext4 clone at `301a3660`) | `bash tools/harness-gate/lanes/wsl.sh` | gate exit 1 at gofmt (base files above); rehearse exit 0 | `docs/stories/harness-DSH-M1/evidence/runs/wsl-301a366-20261203T0140Z.txt`, `...-rehearse.txt` |

  `origin/main` at `221dc438` still carries all three failures. Rerun both lanes once main is green.
- Step 37.1 (DH-T-SDK-18..20), owned by Stage 6.8.
- Set DH-S-37 `built` only when the rows above are recorded.
