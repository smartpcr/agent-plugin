# DH-S-50 evidence

Closure status: open

Evidence record of [impl.md DH-S-50](../../../harness/impl.md#dh-s-50), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 50.1 | DH-D-HOST-6 |  |  |
| 50.2 | DH-D-UICORE-9 |  |  |
| 50.3 | DH-D-VIEW-9 |  |  |
| 50.4 | DH-D-STORE-9 |  |  |
| 50.5 | DH-D-STORE-10 |  |  |
| 50.6 | DH-D-HOST-9 |  |  |
| 50.7 | DH-D-CLI-8, DH-D-WEBAPP-10 |  |  |
| 50.8 | DH-D-HUMAN-10, DH-D-UISIDE-9 |  |  |
| 50.9 | DH-D-WEBAPP-5, DH-D-WEBAPP-1 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-STORE-3 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-STORE-4 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-VIEW-4 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-ELECTRONUPDATER-2 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-WEBAPP-3 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-HOST-3 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-UISET-2 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-HUMAN-5 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-ELECTRONUPDATER-1 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-HOST-5 | 58.3 | -- | later |  |  | pending |  |  |  |
| DH-E-UISIDE-4 | 58.3 | -- | later |  |  | pending |  |  |  |
| DH-E-UICHAT-6 | 58.3 | -- | later |  |  | pending |  |  |  |
| DH-E-HOST-10 | 58.18 | -- | later |  |  | pending |  |  |  |
| DH-E-HOST-12 | 58.18 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 50.7 | `dsh update --yes` replaces the program while a host runs from it; the running host keeps its version until restarted | windows/amd64, 2026-12-08. Two `-tags dsh_testupdatekey` builds of `./cmd/dsh`: 0.50.7 (sha256 5D3A7E52…) and 0.50.8 (DD7F0891…). A loopback feed was signed with the testdata key and served 0.50.8. A copy of 0.50.7 ran `--home <tmp> web --port 0 --no-open` (pid 44348, `status --json` live). `DSH_UPDATE_FEED_URL=<feed> dsh update --yes` exited 0 and printed "updated … from 0.50.7 to 0.50.8 … A running host keeps 0.50.7 until it is restarted". The feed saw `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` and the archive, in that order. Afterwards `dsh.exe` hashed DD7F0891… and `--version` printed 0.50.8. `dsh.exe.previous` hashed 5D3A7E52…; deleting it was refused (access denied) because pid 44348 was still live with the same `startedAt`, running the 0.50.7 image. After the host was stopped and restarted, the new pid 54268 was live and ran `dsh.exe` (0.50.8): deleting `dsh.exe` was refused and deleting `.previous` succeeded. This run predates the Windows signer requirement: at later commits two unsigned builds are refused with `update/signature`, so a re-run on Windows needs Authenticode-signed builds (open signing-fixture gap). | Forge engineer agent (Bao Er) | fed0beb7 | manual |
| 50.7 | Repeat on Linux (WSL): `dsh update --yes` replaces the program while a host runs from it; the running host keeps its version until restarted | linux/amd64 (WSL2, kernel 6.18.58.1-microsoft-standard-WSL2), 2026-12-09. The product code is that of 0328a3d9: `src/harness` was unchanged from that commit at the time of the run. Two `-tags dsh_testupdatekey -buildvcs=false` builds of `./cmd/dsh`: 0.50.7 (sha256 45cbdde6…) and 0.50.8 (5ed2a955…), unsigned (P-5: no platform signature off macOS and Windows). A loopback feed built with `updatefeed.Build` (signed with the testdata key) served 0.50.8. A copy of 0.50.7 at `bin/dsh` ran `--home <tmp> web --port 0 --no-open` on a pty (`script`), pid 399840. Its launch link was exchanged (303), and `/about` showed release 0.50.7 with no restart row. `DSH_UPDATE_FEED_URL=<feed> bin/dsh update --yes` exited 0, printing "updated … from 0.50.7 to 0.50.8; the old program is at …/dsh.previous. A running host keeps 0.50.7 until it is restarted." The feed saw `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` and `dsh_0.50.8_linux_amd64.tar.gz`, in that order. Afterwards `bin/dsh` hashed 5ed2a955… and `--version` printed 0.50.8, while `bin/dsh.previous` hashed 45cbdde6…. Pid 399840 was still live: `/proc/399840/exe` named `bin/dsh.previous` and hashed 45cbdde6…, and `/about` still showed 0.50.7, now with the `update-restart` (RestartPending) row. After SIGTERM the host ended. Restarted on the same home as pid 400379, it ran `bin/dsh` (`/proc/400379/exe` hashed 5ed2a955…), and `/about` showed 0.50.8 with no restart row. | Forge engineer agent (Bao Er) | 0328a3d9 | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
