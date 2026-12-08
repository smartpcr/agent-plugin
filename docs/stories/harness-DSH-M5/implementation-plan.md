---
title: "dsh M5 -- later scope"
storyId: "harness:DSH-M5"
---

> **Livedoc.** This plan tracks milestone M5 of `dsh` (impl.md stages DH-S-49 to DH-S-59: 123 steps, 3 withdrawn by DH-ADR-41) as checkboxes. A box is ticked only when its commit has landed and its proof is green **in its own venue**. The authority is [docs/harness/impl.md](../../harness/impl.md) (DH-S-49..DH-S-59, sec. 7). Requirements, operator decisions D-M5-1..D-M5-6, capabilities M5-CAP-1..14 and the definition of done M5-DOD-1..8 are in [tech-spec.md](tech-spec.md); components C161..C243, invariants INV-M5-1..17 and the Test & Environment Contract (TEC-1..TEC-5, rows M5-TC-01..M5-TC-58) are in [architecture.md](architecture.md); scenario text and run schedule are in `docs/stories/harness-DSH-M5/e2e-scenarios.md` (named as a code span, not a link, until it is merged: a link to a missing page fails the `--panicOnWarning` site build, architecture.md I-10). This plan names steps, order and proofs; it does not restate those documents.
>
> **Conventions used by every stage.**
>
> - Step text starts with the impl.md step number (`49.5`) and the deliverable (`DH-D-FS-8`), then the component id (`C163`); commit subjects use the same step number (DC-1). Every step that adds code also adds its local tests ("Done when" of the area spec) and keeps `tools/harness-gate` green on both lanes (`tools/harness-gate/lanes/win.ps1`, `lanes/wsl.sh`) with the coverage floor (QG-3) and no exemption list (QG-2). "Green on both lanes" is proved by one detached run of each lane on the stage's final evidence commit, not by a run per step (decision P-1).
> - **D-M5-1 (build now, close later).** Every build step of Phases 2..10 and its `gate` rows may be built and merged before DH-S-48 closes. No stage closure record, no **counted** guarded batch (50.9, 52.14, 54.7, 56.10), no DH-S-58 run and no DH-S-59 run is recorded while `docs/stories/harness-DSH-M4/evidence/DH-S-48.md` reads `Closure status: open`; the C238 checker of Stage 1.1 refuses them. A guarded run before that is a **rehearsal**: recorded with cleanup evidence (M5-DOD-2), never counted.
> - **Outcome vocabulary** (architecture.md sec. 0.1): `passed`, `fail` / `fail (preflight: <service>)`, `dropped (environment unavailable: <service>)` (D-M5-5, needs a preflight record), `open (credential policy)` (D-M5-3, only `DH-E-LLM-7`, `DH-E-LLM-8`, `DH-E-LLM-9`, `DH-E-STORE-4`, `DH-E-CONNECT-8`), `not run (macos-return-stage)` (D-M5-2). `skip` is never an outcome. Only `passed` enables a feature, and only on the platform where it passed.
> - **D-M5-6.** No production update key exists in M5. C243 and the updater are built and proven with the tag-gated test key (`dsh_testupdatekey`) only; public builds carry no `update.json` and `dsh update` reports "no update source"; the update path stays disabled for public builds throughout M5.
> - **Proof tags** follow architecture.md TEC-1: `in-process` (no I/O at all), `golden` (committed `testdata/` bytes through `internal/testkit/golden`, regenerated only with `-update` in the same reviewed commit), `service:<name>` (an ephemeral TEC-2 service the test starts and stops itself, or a provided TEC-3 service proven first by a preflight that FAILS the row), `lab`. A scenario that asserts persisted state, a committed file or "unchanged bytes" uses `golden` or `service:*`, never `in-process` (TEC-5 rule 4).
> - **Venues**: `gate` (closes a build step; both lanes), `browser-lane` (`.github/workflows/harness-browser-lane.yml`, hosted-image Chrome as `DSH_BROWSER`; required for UI steps, never a gate row), `guarded` (operator-triggered on scratch homes, repositories and test accounts, impl.md sec. 7.4), `acceptance` (DH-S-58: `DSH_BIN`, `DSH_REQUIRE_SCENARIOS`, `go test -tags scenario ./internal/testkit/scenarios/...`).
> - **Evidence**: each stage writes `docs/stories/harness-DSH-M5/evidence/DH-S-<n>.md` (the shape of `docs/stories/harness-DSH-M4/evidence/DH-S-48.md`: `Closure status:`, `## Steps`, `## Scenarios`, `## ClosureRecord`). A built step ticks its impl.md checkbox only (tech-spec sec. 3.1); the ledger `docs/harness/trace/ledger.jsonl` is never written; `built-through: DH-S-11` in `test/harness/acceptance-index.yaml` is never raised by hand.
> - **Planned-feature marks (R-11, M5-C-9).** `tools/harness-trace/limits.go` `limitPlanned` holds 12 marks; `TestPlannedFeaturesAreNotShipped` fails as soon as a marked `Dir` exists. The step that creates such a package removes its mark in the same commit (named per step below).
> - **New third-party modules** get `docs/harness/libs/<module>.md` merged before the first import (M5-C-3, `modcheck`).
> - **Slices** (tech-spec sec. 2.5): M5-SL-1 = Phases 2-4 (S49..S51), M5-SL-2 = Phases 5-7 (S52..S54), M5-SL-3 = Phases 8-10 (S55..S57), M5-SL-4 = Phases 11-12 (S58, S59). Phase 1 is cross-cutting (M5-TC-56..58) and lands first.

# Prerequisites and Decisions

This section is not a phase. It lists what the stages need that this repository's code does not provide, and every choice a stage depends on, each with whose step it is and its status today (2026-12-08). P-1 and P-2 settle the two plan gaps raised during Stage 1.3, P-9 and P-12 the two raised during Stage 2.1, P-13 the one raised during Stage 3.4, P-14..P-16 the three raised during Stage 3.7, P-17 the third raised during Stage 1.3, P-18 the one raised during Stage 6.5, P-19 the one raised during Stage 5.1, P-20 the one raised during Stage 10.4, P-21 and P-22 the two raised during Stage 5.8, P-23 and P-24 the two raised during Stage 3.1, P-25 the one raised during Stage 5.6, P-26 the one raised during Stage 5.3, and P-27 the one raised during Stage 3.6; the operator's answers of 2026-12-08 settle P-9's tag (`src/go/v0.1.5`) and P-16's review (on the Stage 3.7 PR, merge waits for approval); the rest of P-3..P-11 restate settled operator decisions of tech-spec sec. 0.1 so that no implementation step has to ask.

- **P-1 Lane runs: once per stage, detached, on the final evidence commit** (plan gap 1 of Stage 1.3). *Decision:* a stage proves "green on both lanes" (M5-C-2) by running `tools/harness-gate/lanes/win.ps1` and `tools/harness-gate/lanes/wsl.sh` **once each**, started **detached** (the run outlives the agent's turn; the agent does not wait on it), on the stage's **final evidence commit**: the pushed head of the stage branch that holds every step and every evidence edit of the stage. Each lane runs in its own fresh `git worktree` of that SHA (Windows: a local NTFS/ReFS volume; WSL: ext4 under the distribution's home, fetched from the pushed branch), so the lanes' clean-tree and file-system checks hold and the agent's own checkout is untouched. The scripts write their records unchanged to `docs/stories/harness-DSH-M1/evidence/runs/<lane>-<sha7>-<UTC>.txt` (plus `wsl.sh`'s `-rehearse` record); the stage copies those files byte for byte into a commit that adds nothing else (so the run on its parent SHA stands) and names them in the PR description. A stage is merge-ready only when both records name the final evidence commit with `tree: clean` and `exit: 0`. If records for that SHA already exist, they are the run; no second run. A lane exit other than 0 leaves the stage open: fix, make a new final evidence commit, run both lanes once on it. Per-step lane runs are not required; the pre-merge test gate still runs on every push. *Whose step:* the implementation agent of each stage, as the stage's last action; for Stage 1.3 it is the explicit last step of that stage. The run on Stage 1.3's final commit also covers Stage 1.1, merged without a lane record (#625). *Why:* one evidence record per commit of record (tools/harness-gate README "Lanes"); a full gate run per lane is long, so it must not block the agent's turn. *Status:* Stage 1.3's lanes have not run on its final evidence commit (gap report); the lane environments are the ones of P-8.
- **P-2 C242 surface reader for rules 5, 6, 9 and 10** (plan gap 2 of Stage 1.3). *Decision:* the rules' input (`archtest.Surface`) is built from the real source in three parts. (a) A static reader in a new package `tools/harness-gate/surface/` reads the call graph, `gh`/`glab` verbs, credential kinds, sign-in components, the catalogue-name-to-package map and the route registrars with `golang.org/x/tools` (`go/packages`, `go/ssa`, `go/callgraph/vta` seeded by `go/callgraph/cha`). **Verbs follow the subprocess contract:** `subprocess.Spec.Argv[0]` must be absolute (`world/subprocess/subprocess.go:116-117`) and comes from `subprocess.Lookup(name, env)` or `subprocess.LookupProgram(name, env).Path` (lines 739, 754), so a verb's program is the constant `name` of the Lookup that SSA data flow traces `Argv[0]` back to, and its arguments are the constant elements after it, followed through call sites when they arrive as parameters; anything the trace cannot settle is emitted as `<unresolved>` (a program with no read list) or `<non-constant>` (which ends the argument prefix), so rule 5 refuses it under `x/forge` unless a read entry was already matched. (b) **Routes are not read statically:** production patterns are built by concatenation (`ui/interaction/questionroutes.go:47-51`), by helpers that return `web.Route` (`ui/entries/entries.go:121-122`) and in loops over data (`ui/shell/island.go:113`, `ui/gallery/gallery.go:203`), which no static reader evaluates exactly. They are read at run time by a test in `src/harness/internal/testkit/archcheck`. Only the `web` bundle mounts `host.listen` and `host.web` (`boot/profile/profile.go` `webCarrier`; no other bundle under `boot/profile/bundles` names either), so the test boots only the compositions whose composed entry list (the M5-TC-56 composition, `loader.Compose` without boot) holds `host.web` -- the `web` profile and one `experimental` composition (the `web` stack plus every `x.` catalogue item) -- and writes every other shipped profile (`base`, `core`, `headless`, `sdk`, `acp`, `minimal`, `offline`) as an explicit record `{"profile": <name>, "hostWeb": false, "routes": []}` without booting it. The booted compositions are not run under `testkit/compose`: its `synctest` bubble (`compose.Start` waits in `synctest.Wait`, `testkit/compose/compose.go:222`) cannot settle while any entry blocks in a system call, and the `web` stack holds several by design (`host.listen`'s TCP `Serve` goroutine, `host/listen/server.go:257-276`; `host.launch`'s control-socket `Accept`, `host/launch/launch.go:279-291` and `472`), so replacing entries one by one would hide registrars and never be complete. Instead each is booted live, outside any bubble, on the wall clock, by `boot.Run` with the real catalogue plus the collector's items and the real launch path: `launch.Request{Profile: "web", Words: ["--bind", "127.0.0.1", "--port", "0", "--no-open"], Overlays: [<layer files>]}` (`listen.AddressFlags` sets `bind` and `port` separately -- `--bind` takes a host only, because `Config.Address` appends the port (`host/listen/flags.go:41-51`, `server.go:89-94`) -- and `boot/steps.go` `launcherOps` turns the words into `host.listen`'s and `host.launch`'s config, so the listener takes an ephemeral loopback port and no browser opens), on a `testkit/temphome` home. **Process-level writes are isolated by the test, not by the request:** `host.launch`'s control socket and record go to the home layout's `run` directory (`host/launch/component.go:54-55`), but `tools.endpoint` (mounted by `core`, so by every web boot) creates its socket directory with `os.MkdirTemp` under the process's `os.Getenv("XDG_RUNTIME_DIR")`, else `os.TempDir()` (`tools/endpoint/endpoint.go:131-139`), ignoring `launch.Request.Environ`, and its `Config.Dir` is `json:"-"` so no layer can set it; so before booting, `bootLive` calls `t.Setenv` for `XDG_RUNTIME_DIR`, `TMPDIR`, `TMP` and `TEMP`, each to its own `t.TempDir()` (`t.Setenv` restores them at cleanup and panics under `t.Parallel`, so no `archcheck` live test is parallel); every entry, its sockets and its goroutines are real, and the boot is bounded by timers (ready within 120 s, stop through `launch.Control.Stop` and `boot.Run` returning `output.OK` within 60 s) instead of by settling. The test reads `(*web.Routes).List()` (`host/web/web.go:587`; exact `Method` and `Pattern` however they were built) and attributes each route to its owner's catalogue name through `Info.Owner` and `loader.Service.EntryOf` (the attribution `host/inventory` already uses); `archcheck` maps that name to the package of its `cordis.Define` from the static map, so a helper-built route belongs to the component that registered it. A route whose owner maps to no package, and a registrar package (one calling `(*web.Routes).Handle`) that no composed component reaches, fail `archcheck` with exit 2 by name -- explicit rejection, not silent omission. `tools/harness-gate` already pins `golang.org/x/tools v0.53.0` (its `go.mod`), so no module is added to any build list and M5-C-3 (`docs/harness/libs/<module>.md`) is not triggered; the dsh module gains no dependency. C242 already lives in `tools/harness-gate` (architecture.md C242 row). (c) The access table is read at run time by `src/harness/internal/testkit/archcheck`, which is in the dsh module and so can call `host/access` (`access.SessionRole`) and, from Stage 10.1, the exported viewer role; the table is built with `append`/`slices.Clone`, which a static reader cannot evaluate exactly. The reader's JSON uses `archtest.Surface`'s field names plus `Components` and `Registrars`; `archcheck -surface FILE -routes FILE` evaluates `archtest.SurfaceRules` and exits 2 when the union of all records holds no route, when the `web` record is missing, has `hostWeb: false` or holds no route, on an access table with no role, an unattributed route or an unmounted registrar (registrar coverage is checked against the union), so a reader that found nothing cannot pass while a profile without `host.web` contributes an empty record by design. `archRulesStep` builds `archcheck` and executes the binary, so its exit status is the gate's (a `go run` status is not the program's). Rule 6 requires the `share-viewer` row only once the graph holds `internal/x/sessionshare` (Stage 10.1); before that an absent row passes and a present row is checked exactly. *Whose step:* the Stage 1.3 implementation agent (Stage 1.3 call-graph, declarations, live web boot, run-time routes and wiring steps); Stage 10.1 step 57.3 exports the viewer role and adds it to `archcheck`'s access fill. *Status:* on the Stage 1.3 branch (`da652be2`) `archtest/surface.go` defines `Surface` and `SurfaceRules` and its tests build a `Surface` in memory; no reader exists and `archcheck` has no `-surface` flag.
- **P-3 DH-S-48 closure (D-M5-1).** A prerequisite owned by story `harness:DSH-M4`, not by this plan. *Status:* `docs/stories/harness-DSH-M4/evidence/DH-S-48.md` reads `Closure status: open`. *Effect, settled by D-M5-1:* Phases 1..10 build and merge now; stage closures, counted guarded batches (Stage 11.1), DH-S-58 (Stages 11.2..11.7) and DH-S-59 (Phase 12) wait, and C238 (Stage 1.1) refuses them. No date is assumed.
- **P-4 Cloud and vendor credentials (D-M5-3).** None is supplied. `DH-E-LLM-7`, `-8`, `-9`, `DH-E-STORE-4` and `DH-E-CONNECT-8` are recorded `open (credential policy)` and their features stay disabled; scenarios needing only "a model" run on the signed-in Claude Code / Copilot route. *Status:* decided; no credential is pending.
- **P-5 macOS (D-M5-2).** Every macOS part is `not run (macos-return-stage)`; every M5 feature is disabled on macOS. *Status:* decided.
- **P-6 Provided TEC-3 services for guarded and acceptance runs (D-M5-5).** Services such as `service:upstream-sessions`, `service:vendor-upload-endpoint`, `service:second-machine-browser`, `service:oar-node` are provided by the operator; this plan does not commit whether or when. A service not provided when its run starts fails its preflight and the row is recorded `dropped (environment unavailable: <service>)` with that preflight record, so no stage waits on an answer. *Status:* decided.
- **P-7 Production update key (D-M5-6).** None exists in M5; C243 and the updater use the tag-gated test key (`dsh_testupdatekey`) only; public builds carry no `update.json`. *Status:* decided, deferred beyond M5.
- **P-8 Go floor and lane environments** (`go-floor-1-27-4`, `platforms-windows-wsl`). Go 1.27.4 (`src/harness/go.mod`), the Windows host (MSYS2 UCRT64 `gcc`, `pwsh`) and a WSL distribution with an ext4 checkout. *Status:* used by earlier lane records, e.g. `docs/stories/harness-DSH-M1/evidence/runs/wsl-fda4b98-20261123T1244Z.txt`; a lane whose checks are not met exits 3 before any gate and the stage stays open (P-1).
- **P-9 Tagged `src/go` change and the harness pin order** (plan gap 1 of Stage 2.1). *Decision (pin order, settled from code):* the `src/go` change and the `src/harness` re-pin are two PRs, in that order. `src/harness/go.mod` pins `src/go` at a release tag or a pseudo-version of a commit already on `main` (`src/harness/README.md` "Pins"; today `v0.1.5-0.20261203113005-95e86469926c`, latest tag `src/go/v0.1.4`), and since #621 `TestPinsResolveToCommittedModules` requires every pinned commit -- a tag pin resolves through `refs/tags/src/go/<version>` and gets the same check -- to be an ancestor of `origin/$GITHUB_BASE_REF`, else `origin/main` (`tools/harness-gate/modcheck/toolchain_test.go:144-171`). A pin at the PR's own commit, or at a tag on it, therefore fails, and the squash merge would orphan it anyway. The gate builds and tests `src/harness` with `GOWORK=off` (`tools/harness-gate/gates.go:787`, `.github/workflows/ci.yml`), so harness code that calls the new API cannot merge before the re-pin: (1) Stage 2.1's PR changes `src/go`, the `docs/harness/libs` pages of its four ids, and that stage's evidence and P-1 lane records, and leaves `src/harness/go.mod`, `go.sum` and all `src/harness` code untouched; (2) after that PR's squash commit (call it M) is on `main`, Stage 2.6 re-pins `src/harness` to M through the tag `src/go/v0.1.5` (operator answer below) with `GOWORK=off go -C src/harness get github.com/smartpcr/agent-plugin/src/go@v0.1.5` and `go mod tidy`, in one PR of three ordered commits: (a) the re-pin, touching only `src/harness/go.mod` and `src/harness/go.sum`; (b) the RM-1 row in `docs/stories/harness-DSH-M5/evidence/DH-S-49.md`, touching only that file, which is the stage's final evidence commit under P-1; (c) the three records of the single P-1 run on (b) -- `win-<sha7>-<UTC>.txt` from `win.ps1`, and `wsl-<sha7>-<UTC>.txt` plus `wsl-<sha7>-<UTC>-rehearse.txt` from the same `wsl.sh` run (`tools/harness-gate/lanes/wsl.sh:203-204`) -- byte for byte under `docs/stories/harness-DSH-M1/evidence/runs/`, adding nothing else. No other file changes in that PR; (3) the harness consumers of the new API wait on Stage 2.6: Stage 2.5 (`ctx.OnFiber`, 49.15) by a stage dependency, Stage 9.1 (`Snapshot` over `Children()`/`Provides()`, 56.1) through its phase dependency on Phase 2. Stages 2.2..2.4 call none of the new API and keep depending on Stage 2.1 only. *Tag (operator answer to `src-go-m5-tag`, 2026-12-08: "Tag M as src/go/v0.1.5"):* M is tagged `src/go/v0.1.5` and Stage 2.6 pins `github.com/smartpcr/agent-plugin/src/go v0.1.5`, not a pseudo-version (`v0.1.5` sorts above today's `v0.1.5-0.20261203113005-...` pseudo-version, so the re-pin is an upgrade). Pushing the tag is the operator's step; the implementation agent cannot tag or push tags. Stage 2.6 pins nothing until the tag, peeled to its commit, is M: `git fetch origin "+refs/tags/src/go/v0.1.5:refs/tags/src/go/v0.1.5"` then `git rev-parse --verify --quiet "refs/tags/src/go/v0.1.5^{commit}"` prints M's full hash. Peeling with `^{commit}` is how `TestPinsResolveToCommittedModules` resolves a tag (`toolchain_test.go:158`); it accepts annotated and lightweight tags alike, where the unpeeled ref of an annotated tag names the tag object, not M. *Whose step:* Stage 2.1's implementation agent (the `src/go` PR); the operator (pushing `src/go/v0.1.5` at M); Stage 2.6's implementation agent (the re-pin and the RM-1 evidence row). *Status (2026-12-08):* Stage 2.1's `src/go` PR is squash-merged to `main` as M = `4bac1bb7` (#644); the operator has answered `src-go-m5-tag` (tag M as `src/go/v0.1.5`); `src/go/v0.1.5` is not pushed yet (latest `src/go` tag: `src/go/v0.1.4`), and the operator has not said when they will push it.
- **P-10 Browser lane.** `.github/workflows/harness-browser-lane.yml` with the hosted image's Chrome as `DSH_BROWSER`. *Status:* exists; no operator action.
- **P-11 New third-party modules (M5-C-3).** Each step that first imports a module merges `docs/harness/libs/<module>.md` before the import; that step's own work. *Status:* per step.
- **P-12 Key of a mounted group file is `mount`** (plan gap 2 of Stage 2.1). *Decision:* the group entry names its children file with the key `mount` (`mount: <file>`), as Stage 2.1 step 49.4 says; the operator accepted this in directive 2 of this revision (2026-12-08). DH-D-LOADER-14's "How" and the `DH-T-LOADER-16` row (`docs/harness/libs/cordis-loader.md`) say `source`; neither key exists in the loader today (`src/go/loader/entry.go` decodes `id`, `name`, `config`, `group`, `disabled`, `inject`, `isolate`, `intercept`, `children`, and reports any other key as an `unknown key` issue), and `mount` keeps the entry key apart from the loader's "layer source" concept the same text uses. `source:` is not an alias: it stays an `unknown key` issue, so a layer written to the old text fails loudly instead of losing its children. Step 49.4 updates both `cordis-loader.md` lines to `mount` in the same PR, so the spec and the code agree. *Whose step:* Stage 2.1's implementation agent. *Status:* decided; not yet implemented.
- **P-13 The zstd single-importer rule is Stage 1.3's** (plan gap of Stage 3.4). *Decision:* the rule that lets only `internal/session/upstreamimport` and `internal/host/listen` import `github.com/klauspost/compress/zstd` is added by Stage 1.3's step "C242 rules 3 and 4" as the `archtest/rules.go` entry `M5 rule 4: single importer` (with the constants `ZstdModule` and `UpstreamImportPackage`), not by Stage 3.4. Stage 3.4 adds no archtest rule, rule entry or constant (a copy would collide with Stage 1.3's when the second of the two merges); it depends on Stage 1.3 -- already through Phase 3's dependency on Phase 1, now also as an explicit stage dependency -- so its PR merges only after Stage 1.3's, and the first zstd import on `main` lands under the rule (C242: rules active before the modules enter `go.mod`). Until then Stage 3.4 may keep working on its `ws/` branch; before merging it merges `origin/main` holding Stage 1.3 and runs its rule scenario over the real module graph. *Whose step:* Stage 1.3's implementation agent (the rule and its in-memory scenarios); Stage 3.4's implementation agent (the `docs/harness/libs` page, the import, the real-graph check). *Status (2026-12-08):* the rule exists only on Stage 1.3's unmerged `ws/` branch (`src/harness/internal/archtest/rules.go:106` and `:257`); `main` has no zstd rule (its `rules.go:102` is M4 rule 1, `mcp-go`/`acp-go-sdk` owners only); Stage 3.4's branch imports zstd without it.
- **P-14 One test update key pair, the publisher's** (plan gap 1 of Stage 3.7). *Decision (accepted in operator directive 1, 2026-12-08):* M5 has one Ed25519 test update key pair: Stage 3.7's `tools/harness-gate/publish/testdata/updatekey/test.key` (base64 32-byte seed) and `test.pub` (base64 public key), which the publisher signs with and `publish.IsTestUpdateKey` recognises. Stage 3.6 generates no test pair of its own: it copies both files byte for byte into `src/harness/internal/testkit/updatefeed/testdata/` (replacing the hex-encoded pair its branch generated), makes the `dsh_testupdatekey`-only trusted key of `internal/update` (`testPublicKey` in `key_testupdatekey.go`) that public key, decoding base64, and keeps a pair of its own only for the foreign-key variant. A copy, not an import, because `tools/harness-gate` and `src/harness` are separate Go modules and `testdata` is not importable; drift is caught by an untagged `internal/testkit/updatefeed` test that compares both copies with the publisher's files (read from the checkout as `../../../../../tools/harness-gate/publish/testdata/updatekey/`) and by a `dsh_testupdatekey` test in `internal/update` that compares `testPublicKey` with the copied `test.pub`. Stage 3.6 therefore depends on Stage 3.7. *Whose step:* Stage 3.7's implementation agent (commits the pair; changes nothing for this); Stage 3.6's implementation agent (the copies, the trusted key, the two checks). *Status (2026-12-08):* the pair exists only on Stage 3.7's unmerged `ws/` branch; Stage 3.6's branch holds a different, hex-encoded pair.
- **P-15 `update_metadata: true` in `release.yml` refuses throughout M5** (plan gap 2 of Stage 3.7). *Decision (settled from D-M5-6, tech-spec M5-C-5 and P-7):* `release.yml`'s `dsh-publish` job runs only for a public `v*` tag; M5-C-5 limits the test key to the gate and guarded feeds and refuses it for a public release, and no production key exists. So the workflow never builds `harness-gate` with `dsh_testupdatekey`, and with `update_metadata: "true"` the `test-key` kind refuses in `publish.CheckReleaseKind` before any file is opened: `publish/update-key-missing` without `DSH_UPDATE_KEY`, `publish/update-key-not-test` for any other key, `publish/test-key-untagged` for the test key. That is the intended M5 behaviour, not a defect to fix; a `true` that succeeds needs a production key, deferred beyond M5 (M5-Q-14). Test-key update metadata is produced only by the gate's tests (Stage 3.7) and by Stage 3.8's private feed, built by a `harness-gate` compiled with `-tags dsh_testupdatekey` outside `release.yml`. The `release.yml` comment says that `true` refuses in M5, rather than that it only needs the key. *Whose step:* Stage 3.7's implementation agent (keeps the refusal, corrects the comment, adds the scenario); Stage 3.8's implementation agent (the private feed). *Status (2026-12-08):* Stage 3.7's branch fails closed as described; its `release.yml` comment still reads as if the key alone would make `true` succeed.
- **P-16 Human security review of the update-signing change** (plan gap 3 of Stage 3.7). *Prerequisite:* a human reviews, as security sign-off, `tools/harness-gate/publish/updatemanifest.go`, `testupdatekey_on.go`, `testupdatekey_off.go`, `testdata/updatekey/*` (a committed private test key), the key handling in `tools/harness-gate/publishcmd.go` (`DSH_UPDATE_KEY` parsing, `CheckReleaseKind` before any file is opened), and the `DSH_UPDATE_KEY` secret wiring in `.github/workflows/release.yml` (passed only when `update_metadata` is `true`; kept apart from `DSH_SIGN_PFX`). The implementation agent cannot sign off its own security-relevant change. *Whose step:* the implementation agent of Stage 3.7 lists those files and the points to check (test key refused for public releases and accepted only under the tag; no fallback to the test key; the secret reaches no other step) in the PR description, and records the outcome; the review itself is the operator's step (or a reviewer the operator names). *Operator answer to `update-key-security-review` (2026-12-08):* "The operator reviews the listed files on the Stage 3.7 PR; merge waits for that approval." So the review happens on Stage 3.7's own PR, and that PR does not merge until the operator has approved it there; the outcome row (reviewer, reviewed commit, files, verdict) goes into `docs/stories/harness-DSH-M5/evidence/DH-S-50.md` in that same PR, as a commit after the approval names the reviewed commit. Approval on an earlier commit does not carry over: a change to any listed file after it needs a new approval before merge. *Status (2026-12-08):* the question is answered (review on the Stage 3.7 PR, merge waits for approval); Stage 3.7 is in progress on its `ws/` branch; no review has happened yet, and the operator has not said when it will.
- **P-17 Closures keep their own call-graph node** (plan gap 3 of Stage 1.3). *Decision:* in the C242 call graph (P-2 (a)) a closure is its own node, named by its outermost enclosing named function plus the SSA `$N` suffix (`import/path.F$1`, nested `F$1$1`, and `import/path.init$1` for a function literal declared at package level), and is never merged into its enclosing function; only bound and thunk wrappers (named by their method) and generic instances (named by their generic function) are merged, because they only forward to that one function. *Why:* a merged node joins two unrelated flows: a path enters through a stored closure and leaves through the enclosing function's own body, so rule 10 (no model-reachable root or tool body reaches `config.Service.Apply`) reports paths that do not exist. Measured on dsh at HEAD by the Stage 1.3 implementation agent: merging closures into their enclosing function gives 76 false rule-10 paths (e.g. `ssh.Connection.reconcile -> cli.runSSHCheck -> cli.openReceipts -> boot.Real.Tree ...`), merging package-level closures into `init` too gives 165, and keeping `$N` gives 0. Rule 10 needs no other filter: package attribution (`symbolPackage`) strips the suffix, so rules 5, 9 and 10 still attribute a closure to its package, and a closure that does reach `Apply` is still reported, with its `$N` node on the path. *Whose step:* the Stage 1.3 implementation agent (call-graph step and the scenario "Closures stay their own call-graph nodes"); the real-tree scenario "Reader reads the real routes and access table at HEAD" (`archcheck` exits 0) is the check that HEAD has no rule-10 path. *Status (2026-12-08):* Stage 1.3's `ws/` branch (`091a8b7a`) already names closures this way in `tools/harness-gate/surface/calls.go` `Name`; the plan step said to merge them, and is corrected here.
- **P-18 A refused remote transcription answers `speech/sharing-off`** (plan gap of Stage 6.5). *Decision (as the implementer proposed in operator directive 1, 2026-12-08, and as the area spec requires: `docs/harness/areas/x-cua-browser-voice.md` sec. 6.1 outcome codes and `DH-T-XCUA-9`):* when the sharing gate refuses the `speech-audio` permit, `speech/remote` returns `herr.Wrap(speech.ReasonSharingOff, gateErr, ...)` with `ReasonSharingOff herr.Reason = "speech/sharing-off"` declared in `x/speech` and registered in the `speech` message-catalogue namespace, before any request is built. The gate's own error stays the cause, unchanged: its reason is whatever `host/sharing` reports for `speech-audio` (`sharing/off` under the master switch or `DSH_SHARING_OFF` (`sharing.EnvOff`), `sharing/disabled` when the kind alone is off (`speech-audio` is not per-origin), `sharing/no-endpoint` with no endpoint; `sharing.go:52-54`, `Status` at `:505-520`). `host/sharing` (security code) gets no new reason and no change; the code `sharing/not-permitted` exists nowhere in the code and is not added. *What callers see:* `herr.Wrap` keeps both: the returned error's own `Reason()` is `speech/sharing-off`, which the JSON-RPC wire sends (`src/sdk/jsonrpc/errors.go` `toWire` takes the outermost `Reason()`), while `herr.Kind`/`ReasonOf` give the innermost (gate) reason, so the CLI's exit status for a wrapped refusal stays the gate's existing `Denied`/`Unavailable` mapping (`cli/output/status.go:247-249`; `Status` reads the innermost code, `status.go:459-470`). *Status-table entry still required:* `TestEveryReasonHasAStatus` (`cli/output/output_test.go:24-99`, `//dsh:test DH-T-CLI-6`) parses every `herr.Reason` constant declared under `internal/` and fails unless `output.Known` finds it in `codes` (`status.go:64`, `Known` at `:483-485`), whether or not the reason is ever wrapped; so Stage 6.5 adds `"speech/sharing-off": Denied` (the same class as `sharing/off` and `sharing/disabled`) to `codes`, next to an entry for every other reason `x/speech` declares, in the same PR as the constants. *Whose step:* the Stage 6.5 implementation agent (the `speech/remote` step and the scenario "Remote provider is a sender"). *Status (2026-12-08):* the Stage 6.5 contract declares `speech/sharing-off`; the plan scenario named `sharing/not-permitted` and is corrected here; `e2e-scenarios.md` M5-TC-26 still names `sharing/not-permitted` (sibling doc, flagged for its owner).
- **P-19 The host keeps the child-to-root index of an external child** (plan gap of Stage 5.1, "find the creator of a settled external child"). *Decision:* the host keeps it, folded from the ledger it already writes; the SDK `session/create` does not record a creator. Every run, external ones included, is recorded at admission as `subagent/started` in its root's log (`delegate/subagent/ledger.go` `Started`: `Run`, `Child`, `Creator`, `Depth`, `Kind`, `Provider`), and that record is durable and outlives the run's `subagent/settled`. Stage 5.1 adds to the `Ledger` fold a lookup by child (`Child(id) (Started, bool)`) and makes the manager resolve an external child's creator, root and depth from it: by an in-memory `child -> {root, creator, depth}` entry made at admission and kept after the run settles (not dropped with the activation), and on a miss (after a host restart) by reading the root of the caller, which is always a local session whose root the existing header walk (`tree.go` `lineage`) finds: the sender of `send_message`, the creator that resumes the child, the member that lists the tree. A child found there has that `Started`'s creator and depth; a child not found there is `subagent/not-in-tree`. For an external child the index is consulted before the header walk, so a same-home `dsh` child's own header (created by the child process with no `Origin`/`Creator`) is never taken as a root of its own, and a resume of an external child takes its depth and creator from `Started` and is refused `subagent/not-in-tree` when the caller's root never started it. *Why not the SDK:* `SessionCreateParams` (`src/sdk/protocol/types.go:75-82`) has no creator, root or depth field; adding one changes the protocol of module `src/sdk`, which `src/harness/go.mod` pins by pseudo-version (`v0.0.0-20261203110653-1fc3ec8610ce`), so it needs an SDK change, regenerated `schema.json`, `REFERENCE.md` and Python wire types, and a pin bump; a creator an SDK client declares can be forged by any client, which would let it join a tree it was not started in (row `subagent.subagent.4`, DH-ADR-SUBAGENT-8); and it reaches only a same-home `dsh` child, since a child on another home keeps its header in a store the host's `session.Service` does not read and an ACP child has no `dsh` session at all. *Whose step:* the Stage 5.1 implementation agent (the index step and the scenario "Settled external child stays in its tree across restart"); no other repository and no operator act is involved. *Status (2026-12-08):* Stage 5.1's `ws/` branch (`5760ff27`) resolves a root only by the header walk (`tree.go:76-98`, `message.go` `member`) and `sdkchild` creates the child with `SessionID`, `Cwd`, `Model` and `AgentPreset` only (`sdkchild.go:150`), so the creator of a settled external child is not found; the plan step said `sdkchild` passes depth and creator to the child, and is corrected here.
- **P-20 The first restart card is the subagent tree bounds** (plan gap of Stage 10.4: no doc names a shipped field that needs a restart). *Decision:* the first and, in M5, only written card that offers `Field.Restart` fields is the card of entry `subagent.manager` (`delegate/subagent/component.go` `Name`), offering the four fields of `subagent.Config` (`delegate/subagent/subagent.go:128-140`): `config.maxActive`, `config.maxDepth`, `config.maxStartsPerTree` and `config.noticeMaxBytes`, each with `Restart: true`. *Why these:* the area's own placement table (`docs/harness/areas/ui-settings-plugins.md` sec. 6.1, row `ui-settings-agent-loop, -shell, -subagent`: "Changes a few numbers", section `agent`) maps the upstream subagent settings to `subagent.Config`; none of its four fields is tagged `dsh:"live"`, so today they are `file-only` (sec. 6.2 step 6) and a change already restarts the entry through the validated reload. The manager reads them only in `WithConfig` at load, so a restart is the only way a new value takes effect, and the preview dialog must name every entry that would restart (`ui-settings-plugins.md` sec. 6.2 step 6, DH-D-UISET-10 "none restarts anything unannounced"): `subagent.manager` and every entry that injects, directly or transitively, a service it provides; in the shipped tree these are `tool.subagent` and `subagent.tools` (`delegate/subagent/tools/component.go:59,93`), `team` and its tools (`delegate/team/component.go:80`, `delegate/team/tools/component.go:59`) and the workflow agent tool (`delegate/workflow/tools/agent.go:177`), all `cordis.WithInject(subagent.Key.Name(), ...)`. *Two lists, two sources:* (1) the preview list is computed by Stage 10.4 in the harness, with no loader change: the entries whose composed options the edit changes (today's `settingspage.Restarts` over the `config.Service.Candidate` report), closed over dependents *within the realm the edited provider binds*: an entry D is added when, for a service S in a listed entry P's `catalog.Item.Provides` (`boot/catalog/catalog.go:29`), D injects S (its component's `cordis.Component.Inject()`, `src/go/cordis/component.go:99`, or its tree `PreviewEntry.Inject`, `boot/config/preview.go:34`) *and* S resolves to the same realm at D as at P, and the rule repeats from each added entry. This is the test Cordis itself applies: `store.notifyLocked` refreshes only fibers whose `ctx.keyForLocked(name)` equals the changed binding's key (`src/go/cordis/store.go:237-249`). The resolved realm of S at an entry is computed from the composed tree as the loader builds it (`src/go/loader/loader.go:1065-1071,1213-1226`): walk `Report.Tree` from the root, overlaying each group's `Isolate` map onto its children so isolation is inherited, then the entry's own; a value `true` is the private realm `S#<entry id>`, any other value the shared realm `S@<value>`, and no value anywhere on the path the root realm. A consumer of the same service name in another realm is therefore neither announced nor reloaded. Optional `Lookup` users are not injectors and are not listed, as Cordis does not reload them. (2) After apply, `loader.ReloadNotice.Restarted` lists only `subagent.manager` (`src/go/loader/loader.go:431-444` fills it only from entries whose own options changed); the dependents are torn down and reloaded by Cordis's dependency order (DH-D-CORDIS-1) and are verified by load counters, not by the notice. M5 does not change the loader notice, which would need a `src/go` release and re-pin (P-9). No other config field is made a restart field in M5; any later card is a feature's own change. *Where the card is offered:* `ui/settings` (which already imports `ui/settingspage` to register its routes) calls `settingspage.Offer` with this card at load; `delegate/subagent` does not import `ui` (layering). *Whose step:* the Stage 10.4 implementation agent (the 57.11 step and the scenarios "Subagent bounds preview names what restarts" and "Restart routes refuse a field no card offers"); no operator act is involved. *Status (2026-12-08):* Stage 10.4's `ws/` branch (`45a3d963`) adds `settingspage.Field`, `Card`, `Offer` and the two routes, but no feature calls `Offer`, so every field is refused; the plan step named only the routes, and is corrected here.
- **P-21 A nested call from a background workflow keeps the hosting call id as its parent** (plan gap 1 of Stage 5.8). *Decision:* the `parent` of every `tool/nested-call` and `tool/nested-result` a background workflow's script makes is the id of the `workflow` call that hosts the run, as for a foreground run; the job id is not a parent. The run is tied to its job by the `jobId` of its `workflow/run-start` (and the run node's `Background`/`JobID`), which is keyed by the same hosting call. *Why:* the engine admits members by the hosting call (`delegate/workflow/tools/agent.go:83`, `Admit(ctx, run.Agent, run.Parent, ...)`), the nested-call contract requires `Parent` to be a call id (`tools/script.go:194-229`), and `ptc-workflow.md` DH-ADR-PTC-7 already says "with the hosting call as parent"; `tools.md` sec. 7 item 7 ("with the job id as parent") contradicts it. *Whose step:* the Stage 5.8 implementation agent, who also corrects `docs/harness/areas/tools.md` item 7 to "with the hosting call id as parent; the job is named by the run's `workflow/run-start`" in the same PR. *Status (2026-12-08):* Stage 5.8's `ws/` branch (`bd9770db`) keeps the hosting call as parent and records `jobId` on `workflow/run-start`; only `tools.md` disagrees.
- **P-22 A stopped or settled job's token is refused `tools/token-rejected`** (plan gap 2 of Stage 5.8). *Decision:* a nested call that presents the token of a job that was stopped, settled or lost to a host restart is refused `tools/token-rejected` before stage 0, as any deleted token is (`tools.md` sec. 7 row "missing, unknown or deleted token"; `tools/errors.go:67` `CodeTokenRejected`; exit status 4 `Unavailable` in `app-cli.md:193`); no `token/expired` code is added to the closed list in `tools.md` sec. 6 "Outcome codes owned by this area". *Why:* the token of a job is deleted when the job settles or is stopped (DH-ADR-29, `tools.md` item 7), so a later call is exactly the deleted-token case, and M4's foreground runs already assert this code (`delegation_schedules_and_workflows_foreground_workflows.feature:13,22`). *Whose step:* the Stage 5.8 implementation agent (scenarios "Stopped job's token refused" and "Host kill settles the job"). *Status (2026-12-08):* Stage 5.8's code and tests return and assert `tools/token-rejected`; the plan scenario said `token/expired` and is corrected here; `e2e-scenarios.md:1726` still says `token/expired` (sibling doc, flagged for its owner).
- **P-23 Fresh-home sharing states: the sender table reads `off`/`unavailable`, `web-fetch` and a configured `model-request` read `on`** (plan gap 1 of Stage 3.1). *Decision:* `DH-E-HOST-3` Then (2) is asserted per row, not as "every row `off` or `unavailable`": every kind of the area's sender table (`host-telemetry.md` sec. "The sharing gate", rows with a Default of `off`) reads `off` or `unavailable`; `web-fetch` reads `on` with no permitted origin, because it is the one per-origin kind (`host/sharing/sharing.go:82`, `:509-515`) and each origin is still asked for before a request leaves; and `model-request` reads `on`, because the scenario's Given configures a model provider route, which cannot load without that permit (`boot/builtin/routes.go:235`), so the scenario switches it on with the route (`sharing.kinds.model-request.enabled`, the consent `ui/setup` checks at `component.go:82`); on a home with no route it reads `off`. Both are rows `host-telemetry.md:214` already calls "Not a sender" (user-directed traffic), so DH-D-HOST-4 (nothing reaches the network by default) still holds and Then (1) still requires a proxy log of model-provider requests only. The code default and the frozen `host/sharing/testdata/senders.golden` are kept; DH-E-UISET-2 step 1 already lets `web-fetch` read `on`. *Whose step:* the Stage 3.1 implementation agent asserts these rows in `host_no_egress_scenario_test.go`, removes the test's plan-gap comment, and corrects `docs/harness/areas/host-telemetry.md:539` Then (2) to the same wording in the same commit; Stage 11.2 runs it unchanged. *Status (2026-12-08):* Stage 3.1's `ws/` branch (`48e971f5`) asserts the old row text with a comment citing this gap, so it would fail in Stage 11.2; corrected here.
- **P-24 The fresh-home idle uses a short configured report interval on the real clock** (plan gap 2 of Stage 3.1). *Decision:* the scenario "A fresh home sends nothing" and `host/sharing/freshhome_test.go` idle each booted profile for 50 report intervals with the interval configured to 10 ms (`host.report` entry `config.flushInterval: 10000000`, so 500 ms of idle), on the real clock. A fake clock (`testing/synctest` bubble) is not used for this test: a booted profile's socket goroutines are never durably blocked, so the bubble cannot settle. 50 intervals give the report loop 50 chances to send, so a zero-request result is a real negative. Tests that need no booted profile keep the fake clock (for example Stage 9.3's "Report prompt committed before the model call"). *Whose step:* the Stage 3.1 implementation agent; no operator act. *Status (2026-12-08):* Stage 3.1's `ws/` branch (`48e971f5`) already does this (`freshhome_test.go:215-231`); the plan asked for a fake-clock interval and is corrected here.
- **P-25 The base bundle mounts `plugin.host`, so `plugin_manager attach` works with no plugin installed** (plan gap of Stage 5.6). *Decision:* `bundles/base.yml` mounts the group `plugins` holding the entry `plugin.host` (id `plugin.host`, component `plugin.host`), so every profile that stacks base runs one `plugin.Service` from boot, whether or not a plugin was ever added. `boot.plugins.tool` is *not* put in base: base carries no model-facing row (`base.yml` header), and the creator preset adds the tool in the creator agent's scope (DH-D-BUNDLE-10), where it shadows any profile-wide `plugin_manager` of the same name (`tools/doc.go:22`). *Why base, not the alternatives:* (1) base is what the design already says: `extensions.md:118` ("`plugin.host`, one per host, in the base bundle, in the group `plugins`"), the `base` row of `bundle-preset.md` sec. 6.2 and the `base.yml` header; `optional.yml:321-328` ("no shipped layer does") is the outlier and is corrected. (2) A `plugin.host` in the creator preset would start a second `plugin.Service` per session beside the one an installed plugin brings, both owning `<home>/plugins`, against "one per host". (3) Mounting on demand from the tool would make `attach` write configuration, which DH-ADR-30, DH-D-BOOT-10 and INV-M5-7 forbid (the tool never calls `config.Service.Apply`). `plugin.host` injects only `tools.Key` (`wire/plugin/host/service.go:57`) and starts no process until a plugin is installed or attached, so base sends nothing new (DH-D-HOST-4) and admin is unaffected (it does not stack base; INV-10). `Manager.Add` already handles a profile that mounts the host (`boot/plugins/plugins.go:414-429`, the `hosted` branch): the first `dsh plugin add` inserts only `boot.plugins.tool` and `plugin.entry@<name>` into the base `plugins` group. No migration is needed: no release tag (`v0.1.2`..`v0.1.4`) contains the plugin manager (`a2c4a2c0`), so no released home has the old first-install layer that inserted its own `plugins` group. A profile without base (`sdk-minimal`) has no `plugin.Service`, so the creator preset's attach is not offered there in M5. *Whose step:* the Stage 5.6 implementation agent (the new base-mount step and the scenarios "Attach with no plugin installed" and "First install joins the base plugin group"); no operator act. *Status (2026-12-08):* Stage 5.6's `ws/` branch (`96067628`) adds `creator.yml` and the tool's `attach`, but no shipped layer mounts `plugin.host`, so a creator session with no installed plugin has no host; corrected here.
- **P-26 A client disconnect ends the turn; the session goes on from the recorded `tools/outcome-unknown` after resume** (plan gap of Stage 5.3: the plan said the call "settles `tools/outcome-unknown` and the turn continues", against the disconnect contract). *Decision:* the disconnect contract of `docs/harness/areas/sdk-acp-typert.md:314` holds unchanged: when the client's transport ends (`jsonrpc/closed` or `jsonrpc/write-stalled`), every tool call whose `tool/call` host request is unanswered settles `tools/outcome-unknown` ("the client may have run it"), durably recorded as its `tool/result`; then the connection's teardown disposes the session's agent, which cancels the turn with cause `disposed` and closes it (`step/end`, `turn/end`). The model is not asked again in that host life, and nothing continues detached. "Continues" means only this: the session is durable and resumable, and after `session/resume` the next prompt's model request carries the call and its `tools/outcome-unknown` result, so the model goes on from that recorded outcome. The body holds its result until the teardown cancels the turn, so the record is always the call's `tools/outcome-unknown` followed by the turn's end, never a model request racing the disposal. A call withdrawn by a turn cancel on a live connection (`$/cancel` sent) also settles `tools/outcome-unknown`; a reply that does not decode on a live connection settles `tools/failed` at once and that turn does continue. *Why:* the failure table row at `sdk-acp-typert.md:314` is the area's contract (the SDK host exits 0 after `launch.App.Stop(InputClosed, 0)`, so there is no host left to run a detached turn), and no doc says a turn outlives its connection; the plan's "the turn continues" was the outlier. *Whose step:* the Stage 5.3 implementation agent (step 52.3 and the scenario "Disconnect ends the turn; resume goes on from outcome-unknown"); no doc change, no operator act. *Status (2026-12-08):* Stage 5.3's `ws/` branch (`bd2db7f9`) already does this (`wire/sdkserver/clienttools.go` `clientToolError`; test `TestClientToolDisconnectSettlesOutcomeUnknown`, DH-T-SDK-23); the plan step and scenario said the turn continues, and are corrected here.
- **P-27 No Authenticode test certificate: the full Windows swap is proven only with release-signed builds** (plan gap of Stage 3.6: there is no Authenticode test certificate or signed-build fixture, so under `DH-LIB-ELECTRONUPDATER-R1` unsigned test builds cannot show a full update on Windows, for item 2 -- the real-process installer proofs -- or for a repeat of the manual record). *Fact (from code):* on Windows `update.Swap` requires the running program and the new one to carry a verified Authenticode signer naming the same publisher (`src/harness/internal/update/swap.go`, `publisher_windows.go` through `WinVerifyTrust`; R1 (d) in `docs/harness/libs/electron-updater.md`), so two unsigned builds are refused with `update/signature`; off Windows `publisher_other.go` reads no platform signature, and R1 (d) asks for none (it names macOS and Windows only). The only Authenticode identity is `DSH_SIGN_PFX`, held by `release.yml`'s `release-signing` environment with required reviewers and unavailable to the lanes. *Decision:* M5 adds no Authenticode test certificate and no signed-build fixture: a certificate `WinVerifyTrust` accepts needs its root in the lane machine's trust store (an import into the current user's root store asks for interactive confirmation; the machine store needs elevation), which would change the trust of the shared Windows lane machine. Stage 3.6 proves item 2 instead as follows: (1) the full real-process swap -- the running host keeps its image, `RestartPending` is true, the new build id is reported after a restart -- runs off Windows only, from a `//go:build !windows` test file that the `wsl.sh` lane runs; (2) on Windows a real-process test shows R1 (d) by refusal: with two unsigned `-tags dsh_testupdatekey` builds, `dsh update --yes` exits non-zero naming `update/signature`, the program's SHA-256 is unchanged, no `.previous` file is left and the running host still reports its build id; (3) the same-signer and different-signer branches on Windows stay proven in-process through the injected publisher reader of `swap_test.go`; (4) the tampered and foreign-key refusals run on both lanes, because they fail on the manifest signature (R1 (a)) before any platform signature is read. The full Windows swap with Authenticode-signed builds is proven only by the Windows row of `DH-E-ELECTRONUPDATER-2` in guarded batch 50.9 (rehearsed in Stage 3.8, counted in Stage 11.1), whose candidates `release.yml` builds and signs (`service:published-release`, provided by the operator under P-6). *Manual record:* the Windows `manual` row at `fed0beb7` in `evidence/DH-S-50.md` stays as recorded, with its note that it predates the signer requirement; it is not repeated on Windows with unsigned builds. The repeat at the stage's final code commit runs on Linux (WSL) and is added as a new `manual` row naming that commit. *Whose step:* Stage 3.6's implementation agent; no operator step. *Status (2026-12-08):* Stage 3.6 is in progress on its `ws/` branch (`690e5609`); the `fed0beb7` Windows row is recorded; the Linux repeat and the two real-process tests are not written yet.

# Phase 1: M5 Entry and Gate Scaffolding

## Dependencies
- _none -- start phase_

## Stage 1.1: M5 Entry Rule and Outcome Vocabulary

### Implementation Steps
- [ ] C238 entry table: add `tools/harness-gate/closure/m5entry.go` with `M5StageEntries` holding the impl.md entry line of each stage (DH-S-49, -50: DH-S-48 closed; DH-S-51: S35, S43; DH-S-52: S25, S29, S31, S33, S34, S37, S43; DH-S-53: S33, S41; DH-S-54: S13, S26, S41, S42, S52; DH-S-55: S27, S29, S30, S42, S43, S52; DH-S-56: S38, S44, S49, S50, S52; DH-S-57: S21, S23, S41, S42, S43; DH-S-58: S49..S57 built, guarded batches complete, S48 closed; DH-S-59: S58 closed), wired into `harness-gate entry --story harness:DSH-M5 --stage DH-S-<n>`.
- [ ] C238 D-M5-1 rule in `m5entry.go`: a build start and a `gate` row are admitted; a stage closure record, a guarded record marked `counted`, and any DH-S-58 or DH-S-59 record are refused while DH-S-48 has no closed `ClosureRecord`, with a message naming DH-S-48 and D-M5-1; a guarded record marked `rehearsal` is accepted and never counts.
- [ ] C238 outcome vocabulary in `tools/harness-gate/closure/record.go` and `closure.go`: add `dropped (environment unavailable: <service>)` (requires a linked preflight record), `open (credential policy)` (accepted only for `DH-E-LLM-7`, `DH-E-LLM-8`, `DH-E-LLM-9`, `DH-E-STORE-4`, `DH-E-CONNECT-8`), keep `not run (macos-return-stage)` excluded; reject `skip` and any macOS `passed`; an excluded row leaves the exit set but marks every deliverable it proves `built, not done` on that platform (tech-spec sec. 0.2 "Done").
- [ ] C238 held-open register in `tools/harness-gate/closure/obligations.go`: H-15 and H-20 close at 50.8, H-16, H-17 and H-18 at 52.13; H-19 is recorded withdrawn (delivered as WEBAPP-10 in 50.7); at M5 close the register must read empty (M5-DOD-6).
- [ ] C238 evidence lint: extend `tools/harness-gate/evidence.go` so an M5 evidence record that contains a secret shape (the patterns of `acceptance/secretscan.go`) or lacks the external-program version and account class fails (TEC-5 rule 6, INV-M5-14).
- [ ] C238 story registration: add `harness:DSH-M5` to `closure.Stories` (stages DH-S-49..DH-S-59, the M5 milestone rule) and `closure.Entries` in `tools/harness-gate/closure/`, so the existing subcommands registered in `tools/harness-gate/main.go` -- `entry`, `ready`, `close` (with `--built` for a build stage), `records` and `milestone` -- accept `--story harness:DSH-M5`; no new subcommand is added. Every invocation in this plan runs as `GOWORK=off go -C tools/harness-gate run . <subcommand> ...` (`$env:GOWORK='off'` on `win.ps1`) because `tools/harness-gate` is a separate module outside `go.work`.
- [ ] Add `m5entry_test.go`, `m5outcome_test.go` and committed fixtures under `tools/harness-gate/closure/testdata/m5/` (a DH-S-48 record open and one closed; guarded records marked rehearsal and counted) for M5-TC-58.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Closure refused while M4 is open -- Given in-memory stage records where DH-S-48 has `Closure status: open` and DH-S-49 has every step built, When the checker evaluates a DH-S-49 build start, a DH-S-49 closure record and a DH-S-58 run, Then the build start is admitted and the closure and the run are refused with a message naming DH-S-48 and D-M5-1 [proof: in-process; deps: none -- records constructed in the test]
- [ ] Scenario: Rehearsal never counts -- Given in-memory guarded records for batch 52.14 marked `rehearsal` with every row `passed`, When the batch-complete rule runs, Then the batch is reported "rehearsed, not counted" and DH-S-52 stays unclosable [proof: in-process; deps: none]
- [ ] Scenario: Outcome vocabulary enforced -- Given in-memory rows `DH-E-STORE-4 open (credential policy)`, `DH-E-XCUA-1 open (credential policy)`, `DH-E-OAR-1 dropped (environment unavailable: oar-node)` without a preflight link, `DH-E-HOST-3 skip` and a macOS `DH-E-ELECTRONUPDATER-2 passed`, When the closure check runs, Then only the first row is accepted and each other row is reported with its rule (D-M5-3 list, preflight link, no skip, macOS) [proof: in-process; deps: none]
- [ ] Scenario: Entry CLI reads committed records -- Given the committed fixtures under `tools/harness-gate/closure/testdata/m5/`, When `harness-gate entry --story harness:DSH-M5 --stage DH-S-58 --root <fixture>` runs against the open and the closed DH-S-48 fixture, Then it exits 1 naming DH-S-48 for the open one and exits 0 for the closed one [proof: service:repo-files; deps: the lane's read-only checkout of committed `testdata` records]
- [ ] Scenario: Existing subcommands accept the M5 story -- Given the closed DH-S-48 fixture and the eleven M5 skeleton records under `tools/harness-gate/closure/testdata/m5/`, When `GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5 --root <fixture>` and `... ready --story harness:DSH-M5 --stage DH-S-49 --built --root <fixture>` run, Then `records` exits 0 reporting 11 stage records and `ready` exits 1 naming the unbuilt steps of DH-S-49 (not "unknown story") [proof: service:repo-files; deps: lane checkout of committed fixtures, read-only]

## Stage 1.2: M5 Evidence Records and Acceptance Index

### Implementation Steps
- [ ] Create `docs/stories/harness-DSH-M5/evidence/README.md` with the impl.md sec. 7.3 record template plus the M5 fields: `run kind: rehearsal | counted`, outcome from the sec. 0.1 vocabulary, preflight record link, external program versions, account class (never the credential), cleanup proof.
- [ ] Create `docs/stories/harness-DSH-M5/evidence/DH-S-49.md` .. `DH-S-59.md`, each with `Closure status: open`, an empty `## Steps` table (Step, Deliverable, Commit, Notes), a `## Scenarios` section listing the stage's scenarios as `pending`, and an empty `## ClosureRecord`.
- [ ] Create `docs/stories/harness-DSH-M5/evidence/enabling-table.md` (M5-W-9 skeleton): rows M5-L-1..M5-L-6 and one row per M5 feature x platform (windows, linux; macOS fixed `disabled (D-M5-2)`); LLM-7/8/9, STORE-9 contribution and CONNECT-11 prefilled `disabled (open (credential policy), D-M5-3)`; CLI-8 and WEBAPP-10 prefilled `disabled for public builds (D-M5-6)`.
- [ ] Extend `test/harness/acceptance-index.yaml` with keys DH-S-49..DH-S-59: the 15 guarded ids under their build stages (50: 5, 52: 4, 54: 5, 56: 1), the 46 DH-S-58 ids under DH-S-58 (impl.md steps 58.1..58.19), `[]` for S51, S53, S55, S57, S59; leave `built-through: DH-S-11`; extend `tools/harness-gate/acceptance/index.go` validation for the new keys.
- [ ] Create `src/harness/test/e2e/harness-DSH-M5/` (C239) with `README.md`, shared step definitions (`steps_test.go`: temp home, `dshbin` build, `launcher` start/kill) and an empty `testdata/`; each later stage adds its `.feature` and `_test.go` pair here.
- [ ] Authoring check (M5-W-5): add `tools/harness-gate/acceptance/authored.go` with `MissingScenarioTests(index, dir)`, which scans `src/harness/internal/testkit/scenarios/*_scenario_test.go` for `//dsh:scenario <id>` directives under `//go:build scenario`, and call it from the existing `require --stage DH-S-<n>` path so `require` exits 1 naming every indexed id of that stage with no tagged test (or with a test lacking a preflight or cleanup call); every one of the 61 M5 ids (46 under DH-S-58, 15 guarded) is authored by a step of its owning build stage before its batch or run starts.

### Dependencies
- phase-m5-entry-and-gate-scaffolding/stage-m5-entry-rule-and-outcome-vocabulary

### Test Scenarios
- [ ] Scenario: Index carries every M5 scenario once -- Given the committed `test/harness/acceptance-index.yaml`, When `GOWORK=off go -C tools/harness-gate test ./acceptance/...` loads it (`$env:GOWORK='off'; go -C tools\harness-gate test ./acceptance/...` on `win.ps1`; `tools/harness-gate` is its own module outside `go.work`), Then DH-S-58 lists exactly 46 ids, the guarded keys list 5, 4, 5 and 1 ids under DH-S-50, -52, -54, -56, no id appears twice and `built-through` still reads `DH-S-11` [proof: golden; deps: committed index file read from the lane's checkout]
- [ ] Scenario: Skeleton evidence records parse -- Given the eleven committed `evidence/DH-S-49.md`..`DH-S-59.md` files, When the closure package's record parser reads them, Then each parses with `Closure status: open`, zero ticked steps and every scenario `pending` [proof: service:repo-files; deps: lane checkout, read-only]
- [ ] Scenario: Enabling table prefills credential and key rows -- Given the committed `evidence/enabling-table.md`, When the C238 enabling-table reader parses it, Then LLM-7, LLM-8, LLM-9 and CONNECT-11 read `disabled (open (credential policy), D-M5-3)`, CLI-8 reads `disabled for public builds (D-M5-6)` and every macOS cell reads `disabled (D-M5-2)` [proof: golden; deps: committed markdown table in the checkout]
- [ ] Scenario: Unauthored indexed id blocks its run -- Given a fixture index listing `DH-E-XCUA-1` and `DH-E-XMISC-4` under DH-S-58 and a fixture scenarios directory holding a `//dsh:scenario DH-E-XCUA-1` test with preflight and cleanup only, When `GOWORK=off go -C tools/harness-gate run . require --stage DH-S-58 --root <fixture>` runs, Then it exits 1 naming `DH-E-XMISC-4` as having no scenario test and not naming `DH-E-XCUA-1` [proof: service:repo-files; deps: committed fixture tree under `tools/harness-gate/acceptance/testdata/authored/`, read-only]

## Stage 1.3: M5 Architecture Rules and Default Off Composition

### Implementation Steps
- [ ] C242 rule 1 (senders): extend `src/harness/internal/archtest/egress.go` and `census_test.go` so every new dialer under `internal/x/...`, `session/upload`, `session/logupload`, `host/telemetry/report`, `update`, `connect/web/deepseeksearch` and `llm/provider/{bedrock,vertex,azureentra}` must hold a `host/sharing` permit of one of the 13 existing kinds; a dialer without a kind fails the census.
- [ ] C242 rules 3 and 4 (single importers, build tags) in `archtest/rules.go`: `chromedp` only from `testkit/browser` and `x/browsercdp`; `mcp-go` only from `connect/mcp/conn`; `acp-go-sdk` only from `wire/acpwire`; zstd only from `session/upstreamimport` and `host/listen`; cloud SDK modules only from their tagged `llm/provider/*` package. Active before the modules enter `go.mod`, so each first import lands under its rule.
- [ ] C242 rule 7 (one spawn helper, detach allow-list): extend `archtest/spawn.go` and `tools/harness-gate/analyzers/onespawn.go` so `subprocess.Spec{Detach: true}` is allowed only in `host/launch`, `host/openpath`, `world/subprocess/subprocesstest` and `testkit/scenariodriver` (INV-M5-17).
- [ ] C242 rules 5, 6, 9 and 10: no route or `gh`/`glab` write verb registered under `x/forge/...`; the `share-viewer` principal maps to exactly the named viewer operation set {`session.open`, `session.history`, `session.follow`, `session.attachment` (attachments the shared transcript references), `share.status`} of architecture.md sec. 3.4 rule 6 and the `x-liveshare-webworker` view-role contract; no model-vendor sign-in component, callback route or account credential kind (INV-M5-11); no model-reachable path from `boot/plugins/tool`, `x/featureguide` or any tool body to `config.Service.Apply` (INV-M5-7). Each rule is a table entry (`archtest.SurfaceRules` in `archtest/surface.go`) evaluated over an `archtest.Surface`: built in memory by its tests, and built from the real source by the reader of the next four steps (P-2).
- [ ] C242 surface reader, call graph (P-2): add `tools/harness-gate/surface/` (`surface.go`, `calls.go`, `calls_test.go`) with `Read(ctx, dir string, env []string, tag string) (File, error)`, which loads the dsh module's non-test packages with `golang.org/x/tools/go/packages` (types and syntax; same directory and environment as the `go list` driver of `archRulesStep`, once per tag of `ArchTags`), builds SSA (`golang.org/x/tools/go/ssa/ssautil.AllPackages`) and the call graph with `golang.org/x/tools/go/callgraph/vta` over a `go/callgraph/cha` seed, and emits every edge as `archtest.Call{From, To}` in the `import/path.Func` / `import/path.Type.Method` form (pointer receivers drop the `*`; bound and thunk wrappers are named by their method and a generic instance by its generic function; a closure keeps its own node, named by its outermost enclosing named function plus its SSA `$N` suffix -- `F$1`, `F$1$1` nested, `init$1` for one declared at package level -- and is never merged into that function, P-17), so rule 10 sees interface calls and function values, not only static calls. `File` is `archtest.Surface`'s JSON (same field names; `Packages`, `Routes` and `Access` left empty) plus `Components` and `Registrars` of the next step.
- [ ] C242 surface reader, declarations (P-2): add `tools/harness-gate/surface/` `read.go` and `read_test.go` over the SSA program of the previous step. **Verbs**, per the subprocess contract (`Spec.Argv[0]` absolute, `world/subprocess/subprocess.go:116-117`): for every `world/subprocess.Spec` value, trace `Argv[0]` through SSA (locals, phi, slice literal and `append` chains, and struct fields or package variables whose every store is traced) to a call of `subprocess.Lookup(c, env)` or to the `Path` of `subprocess.LookupProgram(c, env)` (`subprocess.go:739`, `754`) with constant `c` (`go/types` constant value, so a named constant counts); `c` = `gh` or `glab` makes a verb with `Program` = `c` and `Args` = the constant elements after `Argv[0]`, where elements arriving as parameters of the enclosing function are followed to every call site in the call graph (at most 4 calls deep), one verb per resolved call site. A trace that ends anywhere else (a literal `"gh"`, a parameter with no resolvable caller, a non-constant `c`) emits `Program` = `<unresolved>`; an argument that does not resolve to a constant emits `<non-constant>` and ends the prefix. Lookups of any other program emit no verb. **Registrations:** each `human/account.Kind` constant the Authorizer accepts other than `KindAPIKey` (the `WithdrawnAccount` refusal name is not a registration) (`account credential kind`); each `cordis.Define` whose constant name has a `signin` or `login` dot- or dash-separated segment, outside `host/auth` (the owner's browser sign-in, not a model vendor's) (`sign-in component`). **Components:** the map from each constant `cordis.Define` name to the package of that call. **Registrars:** every non-test package outside `internal/testkit/...` holding a call to `(*host/web.Routes).Handle`, each with the catalogue names whose `cordis.Define` function reaches that call in the call graph (an empty set is kept and rejected by `archcheck`), and every package other than `host/web` calling `(*net/http.ServeMux).Handle` or `HandleFunc`, whose routes `(*web.Routes).List()` cannot see, as a registrar with an empty set (none exists in the `ArchTags` builds at HEAD; `boot/testkit_testhook.go` is `testhook`-only).
- [ ] C242 surface reader, live web boot (P-2): add `src/harness/internal/testkit/archcheck/live_test.go` with `bootLive(t, extra []catalog.Item, overlays []string) (*boot.State, *launch.Control)`, called outside any `clock.Run`/`synctest` bubble and never from a parallel test: it first makes a runtime directory `rt := t.TempDir()` and a temp directory `tmp := t.TempDir()` and calls `t.Setenv("XDG_RUNTIME_DIR", rt)` and `t.Setenv` of `TMPDIR`, `TMP` and `TEMP` to `tmp`, because `tools.endpoint` makes its socket directory under the process's `XDG_RUNTIME_DIR`/`os.TempDir()` (`tools/endpoint/endpoint.go:131-139`), not under `launch.Request.Environ`, and its `Config.Dir` is `json:"-"`; with those set, and `host.launch`'s socket under the home's `run` directory (`host/launch/component.go:54-55`), the boot writes nothing outside a `testkit/temphome` home and the test's `t.TempDir()`s. It builds the catalogue as `catalog.Build(append(builtin.Sets(), extra)...)` (no entry replaced -- the real `host.listen`, `host.launch`, `tools.endpoint` and every other entry run), and starts `boot.Run` in a goroutine with `boot.Options{Request: launch.Request{Args: ["dsh", "web"], Cwd: <home>, Home: <home>, Profile: "web", Words: ["--bind", "127.0.0.1", "--port", "0", "--no-open"], Overlays: overlays, Environ: os.Environ() read after the `t.Setenv` calls, so the launch environment and the process environment agree}, Profile: <the web definition>, Catalog, App: launch.NewApp(), Stderr: <buffer>, UserManager: <one refusing every scope, as compose's noUserManager>, SystemProxy: egress.NoSystemProxy}` and a `boot.Steps` that embeds `boot.Real` and keeps the `*boot.State` from `Tree` (as compose's `steps` does). It fails the test with the stderr buffer when `boot.Run` returns before `App.Ready()` or Ready does not close within 120 s wall-clock; its `t.Cleanup` calls `App.Stop(launch.Completed, output.OK)` and fails unless `boot.Run` returns `output.OK` within 60 s (boot's own shutdown bound reports 124 first). The words `--bind 127.0.0.1 --port 0` make `host.listen` bind an ephemeral loopback port (`listen.AddressFlags` stores `bind` and `port` separately and `Config.Address` joins them; `--bind 127.0.0.1:0` would be an invalid address) through `boot/steps.go:373`, and `--no-open` keeps `host.launch` from opening a browser. No `testkit/compose` code changes.
- [ ] C242 surface reader, run-time routes (P-2): export `host/inventory`'s owner attribution as `inventory.Owner(ld *loader.Service, f *cordis.Fiber) (id, name string)` (body unchanged; `inventory.go` calls it), and add `src/harness/internal/testkit/archcheck/routes_test.go` `TestRouteSurface` with the flag `-routes-out`. For each shipped profile of the M5-TC-56 golden step it first composes the entry list with `loader.Compose` (no boot): a profile whose list holds no `host.web` entry (at HEAD: `base`, `core`, `headless`, `sdk`, `acp`, `minimal`, `offline`) is written as `{"profile": <name>, "hostWeb": false, "routes": []}` and is not booted, and no probe is inserted for it. The compositions that hold `host.web` -- the `web` profile and one `experimental` composition (the `web` profile plus an overlay layer file inserting every `builtin.Sets` item whose name starts with `x.`, so later `x/...` routes are read as they land) -- are booted, one after the other, by `bootLive` with a probe `catalog.Item` `archcheck.probe` (inserted by an overlay layer file, injecting `web.Key`) whose effect keeps `web.Key.Get(ctx)`; after ready, the test writes `{"profile": <name>, "hostWeb": true, "routes": [...]}` with every `(*web.Routes).List()` entry as `{Component, Method, Pattern, Name}`, `Component` = the catalogue name `inventory.Owner(state.Service, info.Owner)` returns (`archcheck.probe` itself registers no route), plus the composition's catalogue names. A nil `Owner`, or an owner without a loader entry, fails the test naming the route. A test-only package `internal/testkit/archcheck/fixtureroutes` declares the item `archcheck.fixture`, which registers one `POST` route built by a helper `route(name, pattern string) web.Route` and `POST` routes whose pattern is `base + "/" + v` inside a loop over a slice, for the scenarios below; `TestRouteSurface` never inserts it.
- [ ] C242 surface wiring (P-2): in `tools/harness-gate/gates.go` `archRulesStep`, per tag: call `surface.Read` and write `surface-<i>.json` beside `deps-<i>.json`; run `go test -tags=<tag> -count=1 -timeout=300s -run '^TestRouteSurface$' ./internal/testkit/archcheck -args -routes-out=<abs routes-<i>.json>` (the timeout makes a composition that fails to settle a bounded gate failure, never a hang); `go build -tags=<tag> -o <tmp>/archcheck[.exe] ./internal/testkit/archcheck` and execute that binary with `-tag=<tag> -graph=<graph> -surface=<file> -routes=<file>` (the binary, not `go run`, so exit 2 reaches the gate as 2). In `src/harness/internal/testkit/archcheck/main.go` add `-surface` and `-routes`: decode both with unknown fields refused; set each route's `Package` from `Components[route.Component]` and derive `callback route` (a `callback` pattern segment) and `sign-in component` (a `signin`/`login` pattern segment outside `host/auth`) registrations from the routes; fill `Packages` from `-graph` and `Access` from `host/access` (`access.SessionRole` for `reader`, `operator`, `admin`; Stage 10.1 adds the viewer role); evaluate `archtest.SurfaceRules` after `archtest.TaggedRules(tag)`; exit 2 naming the cause when the union of the records holds no route, the `web` record is missing, has `hostWeb: false` or holds no route, the access table holds no role, a route's component has no package, or a registrar's catalogue-name set holds no name composed in any record (a record with `hostWeb: false` and no route is otherwise accepted). In `archtest/surface.go` leave rule 5 as it is -- it already refuses an `<unresolved>` program (no read list) and any argument prefix that a `<non-constant>` cuts short of a read entry, while `gh pr view <non-constant>` (a read with a run-time number) passes -- and make rule 6 require the `share-viewer` row only when the graph holds `internal/x/sessionshare` (an absent row passes before Stage 10.1; a present row is always checked exactly). Document `-surface` and `-routes` in the `archcheck` package comment and the `modules` gate title.
- [ ] M5-TC-56 golden: add `boot/profile/bundles/composed_test.go` that composes every shipped profile (`base`, `core`, `web`, `headless`, `sdk`, `acp`, `minimal`, `offline`) and compares the entry list with `testdata/composed/<profile>.golden`; any `x.*` entry, cloud provider or `x/translate/web` mount fails.
- [ ] M5-TC-57: add the `go list -deps -json` driver per build tag (default, `dsh_bedrock`, `dsh_vertex`, `dsh_azure`, `dsh_testupdatekey`) to `tools/harness-gate/gates.go` and feed the parsed graph to the rule evaluator.
- [ ] Lane run (P-1), the stage's last step: on the stage's final evidence commit (the pushed branch head holding every step above), start `tools/harness-gate/lanes/win.ps1` and `tools/harness-gate/lanes/wsl.sh` once each, detached, each in a fresh `git worktree` of that SHA (Windows: local NTFS/ReFS volume; WSL: ext4 under the distribution's home); when both have ended, copy their records (`docs/stories/harness-DSH-M1/evidence/runs/win-<sha7>-<UTC>.txt`, `wsl-<sha7>-<UTC>.txt` and `wsl.sh`'s `-rehearse` record) byte for byte into one commit that adds only those files and name them in the PR description. If records for that SHA already exist, they are the run. A lane exit other than 0 leaves the stage open: fix, make a new final evidence commit and run both lanes once on it.

### Dependencies
- phase-m5-entry-and-gate-scaffolding/stage-m5-entry-rule-and-outcome-vocabulary

### Test Scenarios
- [ ] Scenario: Detach outside the allow-list rejected -- Given an in-memory package graph where `x/oar` sets `Detach: true` and `host/openpath` sets it too, When rule 7 evaluates the graph, Then exactly one violation names `x/oar` and `host/openpath` passes [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain -- the tree is built in the test and `archtest.Detaches` runs in a `go run -overlay` probe so this package compiles before C242 rule 7 lands; once `Detaches` exists the probe collapses to a direct in-process call and the label returns to `in-process; deps: none`]
- [ ] Scenario: Second chromedp importer rejected -- Given an in-memory graph in which `media/browser/tools` imports `github.com/chromedp/chromedp`, When rule 4 runs, Then one violation names `media/browser/tools` and rule "single importer" [proof: in-process; deps: none]
- [ ] Scenario: Shipped profiles compose no experimental entry -- Given every shipped bundle under `boot/profile/bundles`, When each shipped profile is composed, Then the entry list equals its committed `testdata/composed/<profile>.golden` and contains no `x.` entry, no `llm.bedrock`, `llm.vertex`, `llm.azure-entra` and no web translation provider [proof: golden; deps: committed composed-profile goldens]
- [ ] Scenario: Default build links no cloud module -- Given the repository at HEAD (before any provider package exists), When `go list -deps ./cmd/dsh` runs without tags, Then the list contains no AWS, Google Cloud or Azure SDK path [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain on `win.ps1` and `wsl.sh`]
- [ ] Scenario: Build-tag rule flags a misplaced cloud import -- Given an in-memory package graph per tag in which an untagged package imports an AWS SDK path and the `dsh_bedrock` graph imports it only from `llm/provider/bedrock`, When rule 4 evaluates both graphs, Then exactly one violation names the untagged importer and the tagged graph passes [proof: in-process; deps: none -- graphs built in the test; the positive tagged-list check runs in Stage 4.2 once the provider exists]
- [ ] Scenario: Reader finds planted surface violations in source -- Given the committed fixture module `tools/harness-gate/surface/testdata/fixture/` (module path of the dsh module, stub `internal/host/web`, `internal/world/subprocess` with `Lookup` and `LookupProgram`, `internal/boot/config`, `internal/human/account` and `cordis.Define`) in which `internal/x/forge/github` stores `subprocess.LookupProgram("gh", env).Path` in a struct field and runs a helper `run(ctx, args ...string)` building `Spec{Argv: append([]string{p.gh}, args...)}`, called once with `"pr", "view"` and once with `"pr", "merge"`; `internal/x/forge/gitlab` builds `Spec{Argv: []string{subprocess.Lookup("glab", env), "mr", "view"}}`; `internal/x/forge/raw` builds `Spec{Argv: []string{"gh", "pr", "view"}}` (no Lookup); `internal/llm/provider/fake` defines the component `llm.fake-signin`; and `internal/boot/plugins/tool` reaches `config.Service.Apply` only through an interface method value, When `surface.Read` runs on it and the four surface rules evaluate the result, Then exactly four violations are reported -- rule 5 twice (`gh pr merge` through the helper, attributed to `internal/x/forge/github`, and the `<unresolved>` program of `internal/x/forge/raw`), rule 9 once (`llm.fake-signin`), rule 10 once with the path through the interface method -- and the Lookup-resolved `gh pr view` and `glab mr view` pass [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain loads the committed fixture through `go/packages`]
- [ ] Scenario: Closures stay their own call-graph nodes (P-17) -- Given the committed fixture module `tools/harness-gate/surface/testdata/calls/` (module `example.com/calls`, its own `Service.Apply`) extended with `Register`, which stores the closure `Register$1` (whose body reaches no `Apply`) in a package variable and itself calls `Service.Apply`, a package-level `var hook = func() {...}` (SSA `init$1`, reaching no `Apply`), and roots `Root8` and `Root9` that invoke the stored `Register$1` and `hook` through function values, while `Root3` still calls `Apply` from its closure `Root3$1`, When `surface.Load` and `Calls()` run on it and the test's shortest-path search runs from each root to `example.com/calls.Service.Apply`, Then the calls hold nodes `example.com/calls.Register$1` and `example.com/calls.init$1` distinct from `example.com/calls.Register` and `example.com/calls.init`, `Root8`'s and `Root9`'s callback edges end at those `$N` nodes, no path exists from `Root8` or `Root9` to `Apply`, and `Root3` still reaches it as `Root3 -> do -> Root3$1 -> Service.Apply` [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain loads the committed fixture through `go/packages` with `GOWORK=off`]
- [ ] Scenario: Run-time routes keep helper-built and variable patterns -- Given `bootLive` booting the `web` profile with the probe and the test-only item `archcheck.fixture` (inserted by an overlay layer file; its helper-built `POST` route and its loop-built `POST` `base + "/" + v` routes), When the routes are collected and merged with a surface whose `Components` maps `archcheck.fixture` to `internal/x/forge`, Then every one of those routes is listed with its exact `Method` and `Pattern` and component `archcheck.fixture`, each gets the package `internal/x/forge` (the registering component's, not the helper's), and rule 5 reports each of them as a write route [proof: service:sqlite-embedded; deps: a live `boot.Run` of the `web` profile outside any `synctest` bubble -- `storage.db` opens `modernc.org/sqlite` in-process on a `testkit/temphome` home on disk (`service:tempfs`, `t.TempDir()`), `host.listen` binds `127.0.0.1` port 0 (loopback only), `host.launch` its control socket under that home and `tools.endpoint` its socket under the test's `XDG_RUNTIME_DIR` (`t.Setenv` to a `t.TempDir()`); bounded by the 120 s ready and 60 s stop timers]
- [ ] Scenario: Live web boot is bounded -- Given `bootLive` with no extra item on a `testkit/temphome` home, When it returns and the test ends, Then `App.Ready()` closed within 120 s, `(*web.Routes).List()` is non-empty, the real listener under `listen.Key` reports `Mode() == listen.Local`, and after cleanup `boot.Run` has returned `output.OK` within 60 s [proof: service:sqlite-embedded; deps: `modernc.org/sqlite` in-process on the `temphome` home on disk (`service:tempfs`); loopback TCP on `127.0.0.1` port 0 and Unix-domain sockets under the home and the test's runtime directory, all provided by the lane host; the gate runs it with `go test -timeout=300s`]
- [ ] Scenario: Live web boot keeps its sockets in test directories -- Given `bootLive` with no extra item, after it has set `XDG_RUNTIME_DIR` to `rt` and `TMPDIR`/`TMP`/`TEMP` to `tmp` (two `t.TempDir()`s), When Ready has closed, Then `rt` holds exactly one `dsh-*` directory containing `t.sock` (`tools.endpoint`'s) on every lane, and when `runtime.GOOS != "windows"` (POSIX and WSL lanes) that directory's permission bits are exactly `0700` -- native Windows honours only the owner-write bit of `os.Chmod`, so the mode check is skipped there as `storage/home/private_unix_test.go` already confines exact-mode checks to non-Windows builds -- the home's `run` directory holds `host.launch`'s control socket, and the bound address parsed from the listener is `127.0.0.1` with a non-zero port; and after cleanup `rt` holds no `dsh-*` directory and `XDG_RUNTIME_DIR` is back to its value before the test [proof: service:tempfs; deps: the `temphome` home and both `t.TempDir()` directories on the lane's local disk, Unix-domain sockets and loopback TCP provided by the lane host, `modernc.org/sqlite` in-process (`service:sqlite-embedded`)]
- [ ] Scenario: Profiles without host.web are recorded empty, not booted -- Given `TestRouteSurface` at HEAD, When it runs, Then its output holds a record for each of `base`, `core`, `headless`, `sdk`, `acp`, `minimal` and `offline` with `hostWeb: false` and no route, none of them was started through `bootLive` (the test's boot counter equals 2: `web` and `experimental`), and the `web` record has `hostWeb: true` and at least one route; given committed `src/harness/internal/testkit/archcheck/testdata/routes-noweb.json` (every record `hostWeb: false`) and a valid surface and graph, the directly executed built `archcheck` exits with status 2 naming the `web` record [proof: service:sqlite-embedded; deps: `modernc.org/sqlite` in-process on `temphome` homes on disk (`service:tempfs`), loopback TCP and a Unix-domain socket for the two live boots; the lane's Go 1.27.4 toolchain builds `archcheck`]
- [ ] Scenario: Unattributed route and unmounted registrar rejected -- Given committed `src/harness/internal/testkit/archcheck/testdata/routes-unmapped.json` (one route whose component is absent from the surface's `Components`) and `testdata/surface-unmounted.json` (a registrar `internal/x/forge/status` reached only from `forge.status`, which no composition in the routes file lists), When `go build -o <tmp>/archcheck ./internal/testkit/archcheck` runs and `<tmp>/archcheck` is executed directly on each pair with a valid graph, Then each process exits with status 2 and its stderr names the route and the package respectively [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain builds `archcheck`; committed fixture files, read-only]
- [ ] Scenario: Reader reads the real routes and access table at HEAD -- Given the repository at HEAD, When the `modules` gate's `archRulesStep` runs the reader, `TestRouteSurface` and the built `archcheck` for the default build, Then the merged surface holds the route `GET /api/files/{sid}/list` with package `internal/host/routes/files`, at least one route of each of `files`, `jobs`, `sessions`, `settings`, `terminals` and `workspaces` under `internal/host/routes`, as many routes for the `web` composition as its `(*web.Routes).List()` returns, an access table whose `reader` role equals `access.SessionRole("reader")`, and `archcheck` exits 0 with no violation [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain on `win.ps1` and `wsl.sh`]
- [ ] Scenario: An empty surface fails closed -- Given the committed `src/harness/internal/testkit/archcheck/testdata/surface-empty.json` and `testdata/routes-empty.json` (no route) and a valid graph file, When `go build -o <tmp>/archcheck ./internal/testkit/archcheck` runs and `<tmp>/archcheck -surface=<file> -routes=<file> -graph=<graph>` is executed directly (not through `go run`, whose exit status is not the program's), Then the process exits with status 2 and its stderr names the empty route list [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain builds `archcheck`; committed fixture files, read-only]
- [ ] Scenario: Viewer rule waits for the share package -- Given an in-memory graph without `internal/x/sessionshare` and an access table without `share-viewer`, and a second graph that holds `internal/x/sessionshare` with the same table, When rule 6 evaluates both, Then the first reports no violation and the second one violation naming the missing `share-viewer` row; a `share-viewer` row holding `session.prompt` is a violation in both [proof: in-process; deps: none -- graphs and tables built in the test]
- [ ] Scenario: Both lanes recorded on the final evidence commit -- Given the stage's committed lane records under `docs/stories/harness-DSH-M1/evidence/runs/`, When their headers and trailers are read, Then exactly one `win-<sha7>-<UTC>.txt` and one `wsl-<sha7>-<UTC>.txt` gate record name the stage's final evidence commit, each with `tree: clean`, `exit: 0` and a `sha256` line equal to the SHA-256 of the file's preceding bytes, exactly one `wsl-<sha7>-<UTC>-rehearse.txt` from the same `wsl.sh` run carries that commit on its `commit:` line, `exit: 0` and a matching `sha256` line, and the commit adding these three records changes no other file [proof: service:repo-files; deps: committed lane records in the lane checkout, read-only]

# Phase 2: Later Framework Pieces and Small Tools

## Dependencies
- phase-m5-entry-and-gate-scaffolding

## Stage 2.1: Fiber Subscriptions Accessors and Loader Merge

### Implementation Steps
- [ ] 49.1 DH-D-CORDIS-6 (C161): add `ctx.OnFiber` and `ctx.OnStatus` to `src/go/cordis` (`context.go`) as effects owned by the subscribing fiber, removed when that fiber disposes; a callback that panics is isolated and logged.
- [ ] 49.2 DH-D-CORDIS-11 (C161): add `Fiber.Children()` and `Fiber.Provides()` returning copies taken under the tree lock; reading notifies no subscriber and mutating the copy changes nothing.
- [ ] 49.3 DH-D-LOADER-9 (C162): add per-field three-way merge to `src/go/loader/merge.go` so a runtime edit and a file edit to different fields of one entry both survive; a same-field conflict keeps the file value and emits one conflict record.
- [ ] 49.4 DH-D-LOADER-14 (C162): a group entry with `mount: <file>` (key `mount`, P-12) loads that file as its children in `src/go/loader/layerset.go`; a change to the mounted file reloads only the changed child; `mount` is decoded in `src/go/loader/entry.go` and `source:` stays an `unknown key` issue; in the same PR, change `source` to `mount` in DH-D-LOADER-14's "How" and the `DH-T-LOADER-16` row of `docs/harness/libs/cordis-loader.md`.
- [ ] Land the four changes as one change of the `src/go` module, first (sequence rule of DH-S-49, RM-1), in a PR that leaves `src/harness/go.mod`, `src/harness/go.sum` and every `src/harness` file untouched (P-9: the pin cannot name this PR's own commit or a tag on it under #621); the tag, if any, and the re-pin are Stage 2.6's. The existing `src/go` suite runs unchanged (M5-TC-01 exit evidence).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Subscription ends with its fiber -- Given a root fiber with child A that registers `ctx.OnStatus`, When A is disposed and a sibling then changes status, Then A's callback is not invoked and the root's effect count is back to its value before A started [proof: in-process; deps: none]
- [ ] Scenario: Accessors return isolated copies -- Given a fiber with two children and one provided service, When `Children()` is called and the returned slice is mutated, Then a second `Children()` still returns both children and no `OnFiber` subscriber was notified [proof: in-process; deps: none]
- [ ] Scenario: Edits to different fields both survive -- Given a base entry `{a: 1, b: 1}`, a runtime edit `a: 2` and a file edit `b: 3`, When the three-way merge runs, Then the result is `{a: 2, b: 3}` with no conflict record; with both editing `a` the file value wins and one conflict record is emitted [proof: in-process; deps: none -- YAML values built in memory]
- [ ] Scenario: Mounted group reloads only the changed child -- Given a group entry mounting `children.yml` with entries X and Y in `t.TempDir()`, When only Y's bytes change on disk, Then the loader reloads Y and X keeps its fiber identity [proof: service:tempfs; deps: `t.TempDir()` files]
- [ ] Scenario: Existing src/go suite unchanged -- Given the Stage 2.1 change, When `go -C src/go test ./...` runs on both lanes, Then every pre-existing test passes [proof: service:go-toolchain; deps: lane Go toolchain]
- [ ] Scenario: source is not a mount key -- Given a layer whose group entry has `source: children.yml` and no `mount`, When the entry is decoded, Then the loader reports one `unknown key` issue at that entry's `source` path and the group has no children [proof: in-process; deps: none -- YAML decoded from memory]
- [ ] Scenario: The src/go PR leaves the harness pin alone -- Given Stage 2.1's PR head with `origin/main` fetched, When `git diff --name-only origin/main...HEAD` runs and `GOWORK=off go -C tools/harness-gate test -count=1 -run 'TestPinsResolveToCommittedModules' ./modcheck` runs, Then no listed path is under `src/harness/`, `src/harness/go.mod` still pins `github.com/smartpcr/agent-plugin/src/go v0.1.5-0.20261203113005-95e86469926c`, and the test passes [proof: service:repo-files; deps: full-history checkout (`fetch-depth: 0`, as `.github/workflows/ci.yml` checks out), lane Go 1.27.4 (`service:go-toolchain`)]

## Stage 2.2: String Replace Editor Recall Mentions and Quarantine

### Implementation Steps
- [ ] 49.5 DH-D-FS-8 (C163): add `str_replace_editor` to `src/harness/internal/world/fs/tools` (commands `view`, `create`, `str_replace`, `insert`, `undo_edit`; null placeholders accepted; relative paths refused; create-if-absent; `str_replace` needs exactly one match) behind the same workspace fence, policy and file records as `edit` (DH-ADR-35).
- [ ] 49.6 DH-D-CONTEXT-10 (C164): add `src/harness/internal/context/compact/recall` with two paged read-only tools that render the surface events a compaction replaced, scoped to the caller's own session through the session reader (DH-ADR-CONTEXT-10).
- [ ] 49.10 DH-D-CONTEXT-12 (C166): extend `src/harness/internal/context/sessionref` so message-body word matches become `@` candidates ranked below every title match, using the existing FTS5 index of the store.
- [ ] 49.7 DH-D-STORAGE-10 (C167): add `src/harness/internal/storage/attachments/quarantine` with `Quarantine` and `Recover`; an unreadable or missing image becomes an `attachment/quarantined` event plus a deterministic placeholder; concurrent detections of the same blob yield one event.
- [ ] Record the manual check of DH-S-49 (delete an attachment file under a scratch home; the session continues with a placeholder) in `evidence/DH-S-49.md` as `manual`.

### Dependencies
- phase-later-framework-pieces-and-small-tools/stage-fiber-subscriptions-accessors-and-loader-merge

### Test Scenarios
- [ ] Scenario: Replace needs exactly one match -- Given a temp workspace file containing `foo` twice, When `str_replace_editor str_replace` replaces `foo`, Then it fails with `fs/match-count` naming 2 and the file bytes are unchanged; with one occurrence the file changes and one file record is appended [proof: service:tempfs; deps: `t.TempDir()` workspace]
- [ ] Scenario: Editor obeys the workspace fence -- Given a fence rooted at a temp workspace, When `create` targets `../outside.txt` and a relative path `a.txt`, Then both are refused before any write and no file exists outside the root [proof: service:tempfs; deps: `t.TempDir()`]
- [ ] Scenario: Recall reads only the caller's session -- Given a temp home with sessions S1 (compacted twice) and S2, When the recall tool runs in S1 asking for page 1 and then for an S2 event id, Then page 1 renders the replaced events of S1 in order and the S2 request returns `recall/not-in-session` [proof: service:sqlite-embedded; deps: modernc SQLite on a `testkit/temphome` home]
- [ ] Scenario: Body words rank below titles -- Given a temp home where session A is titled "deploy" and session B mentions "deploy" only in a message body, When `@deploy` candidates are listed, Then A is first and B second [proof: service:sqlite-embedded; deps: temp home store with FTS5]
- [ ] Scenario: Deleted image is quarantined once -- Given a temp home whose session references an image blob that is then deleted from disk, When two readers resolve it concurrently, Then exactly one `attachment/quarantined` event is appended and both readers get the same placeholder bytes [proof: service:sqlite-embedded; deps: temp home store and blob directory]

## Stage 2.3: Remote Watch Terminal Location and Prompt Commands

### Implementation Steps
- [ ] 49.8 DH-D-SANDBOX-10 (C168): add remote `Watch` to the SSH world provider in `src/harness/internal/world/ssh` and the helper RPC in `world/ssh/helper`: events stream on a separate yamux stream, fall back to polling when the helper cannot watch, and resync after reconnect.
- [ ] Extend `internal/testkit/fakessh` (C241) with a watch-capable helper mode and a "drop connection" switch.
- [ ] 49.9 DH-D-CONTEXT-11 (C165): add `src/harness/internal/context/tmux`: an optional context line naming the tmux pane, emitted only when the pane answers a probe through the shell tool (inherited `TMUX` alone is not enough), refreshed on the next turn after a move; off by default (impl.md sec. 9.1).
- [ ] 49.11 DH-D-CONNECT-10 (C169): add the prompt bridge to `src/harness/internal/connect/mcp/fleet/prompts.go`: each server prompt becomes the human command `/mcp:<server>:<prompt>` with typed arguments; the rendered text is sent as the person's message; never a model tool, no subscription (DH-ADR-CONNECT-4; register entries U-K1-7, U-K2-14).
- [ ] Extend `internal/testkit/stubmcp` with prompt templates (required and optional arguments, one that errors).
- [ ] Author `DH-E-CONTEXT-6` ("Terminal location is reported inside a real tmux pane and nowhere else") as a `//dsh:scenario DH-E-CONTEXT-6` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/context_tmux_scenario_test.go` for 58.19, with its TEC-3 preflight (`tmux -V` on the `wsl` lane; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- phase-later-framework-pieces-and-small-tools/stage-fiber-subscriptions-accessors-and-loader-merge

### Test Scenarios
- [ ] Scenario: Remote watch resyncs after reconnect -- Given `fakessh` with a watching helper and a remote dir, When a file is created, the connection is dropped, a second file is created and the connection is restored, Then the watcher reports the first create, then a `resync` and the second create, with no duplicate [proof: service:fake-ssh; deps: `testkit/fakessh` started and closed by the test]
- [ ] Scenario: Polling fallback when the helper cannot watch -- Given `fakessh` whose helper reports watch unsupported, When a file changes, Then the change is reported within two poll intervals of the fake clock and the stream says `mode=poll` [proof: service:fake-ssh; deps: `testkit/fakessh`, `testkit/clock`]
- [ ] Scenario: Terminal line needs a pane answer -- Given fake shell-call results for (a) the pane answers `%3`, (b) the probe is denied, (c) only `TMUX` is inherited, When the context line is built, Then only (a) yields "terminal: tmux pane %3" and (b), (c) yield no line [proof: in-process; deps: none -- fake shell results]
- [ ] Scenario: Prompt becomes a human command, not a tool -- Given `stubmcp` exposing prompt `review(file)`, When the fleet starts, Then `/mcp:stub:review` is in the human command list with argument `file`, the model tool list has no prompt entry, and invoking it sends the rendered text as the user's message [proof: service:stub-mcp; deps: `testkit/stubmcp` over stdio, started by the test]

## Stage 2.4: Vendor Search Range Image and TypeScript Client

### Implementation Steps
- [ ] 49.12 DH-D-CONNECT-11 (C170): add `src/harness/internal/connect/web/deepseeksearch`: the auxiliary request is logged before it is sent (permit `model-request`), structured sources only, an unsourced answer is kept and labelled `unsourced`, three unsourced answers in a row add a warning (`UP-DEBT-found.Q3.8`); off unless a vendor key is configured (D-M5-3). Remove the `web.web-search-deepseek.` mark from `tools/harness-trace/limits.go` in this commit.
- [ ] 49.13 DH-D-MEDIA-7 (C171): extend `src/harness/internal/media/office` and `office/soffice` with a worksheet-range render: sheet and range validated before `soffice` starts, one PNG produced, source never modified; extend `testkit/fakesoffice` to answer a range render with a fixed PNG.
- [ ] 49.14 DH-D-SDK-11 (C172): add `src/harness/internal/wire/tsgen` that generates TypeScript declarations and stubs from the protocol schema into `src/harness/clients/typescript/`, plus a `go generate` directive; check in the generated copy.
- [ ] Add the fake vendor search endpoint (sourced, unsourced, 5xx) to `internal/testkit` as a `service:loopback-http` fake (C241).
- [ ] Author `DH-E-CONNECT-8` ("Model-backed search against the real vendor endpoint, sourced or not") as a `//dsh:scenario DH-E-CONNECT-8` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/connect_vendor_search_scenario_test.go` for 58.19, with its TEC-3 preflight (vendor key present; absent -> recorded `open (credential policy)` per D-M5-3, never `dropped`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.
- [ ] Author `DH-E-MEDIA-6` ("Linux: a worksheet range becomes one image through a real LibreOffice") as a `//dsh:scenario DH-E-MEDIA-6` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/media_range_image_scenario_test.go` for 58.19, with its TEC-3 preflight (`soffice --version`; cleanup asserts no `soffice` process remains; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- phase-later-framework-pieces-and-small-tools/stage-fiber-subscriptions-accessors-and-loader-merge

### Test Scenarios
- [ ] Scenario: Search request logged before send -- Given the fake vendor search on loopback and a session log, When the model calls search, Then the `search/request` event is appended before the fake records the HTTP request (sequence compared) [proof: service:loopback-http; deps: `httptest` fake started by the test]
- [ ] Scenario: Unsourced answers labelled and warned -- Given the fake returning three answers with no sources, When three searches run, Then each result carries `unsourced` and the third result carries the warning [proof: service:loopback-http; deps: `httptest` fake]
- [ ] Scenario: Invalid range refused before soffice starts -- Given `fakesoffice` that records each start and a workbook with sheet `Data`, When a render for `Missing!A1:B2` runs, Then it fails with `office/range` and `fakesoffice` recorded zero starts; `Data!A1:B2` yields the fixed PNG and the source file hash is unchanged [proof: service:fake-soffice; deps: `testkit/fakesoffice` and `t.TempDir()`]
- [ ] Scenario: Generated TypeScript client equals the checked-in copy -- Given the protocol schema at HEAD, When `tsgen` runs into a temp dir, Then every file equals `src/harness/clients/typescript/` byte for byte [proof: golden; deps: committed generated client]

## Stage 2.5: Plugin Fiber Owned Events

### Implementation Steps
- [ ] 49.15 DH-D-EXT-9 (C173): in `src/harness/internal/wire/plugin/host` give each plugin fiber a bounded non-blocking committed-event queue; on stall emit `events/gap` with the skipped range instead of blocking the session; subscriptions are registered through `ctx.OnFiber` so they end with the plugin.
- [ ] 49.15 (C173): add `AppendPluginRecord` with a host-set owner segment (a plugin cannot forge another owner) and `RegisterProvider` under capability `skills.provide`; both are removed when the plugin fiber disposes.
- [ ] Extend `internal/testkit/stubplugin` with a "slow consumer" mode and a skill-provider mode.

### Dependencies
- phase-later-framework-pieces-and-small-tools/stage-fiber-subscriptions-accessors-and-loader-merge
- phase-later-framework-pieces-and-small-tools/stage-harness-pin-of-the-m5-cordis-release

### Test Scenarios
- [ ] Scenario: Stalled plugin gets a gap, session continues -- Given `stubplugin` in slow-consumer mode subscribed to committed events, When 2x the queue bound of events are committed, Then the session never blocks, the plugin receives one `events/gap` naming the skipped range, then later events in order [proof: service:stub-plugin; deps: `testkit/stubplugin` built from `wire/plugin/kit`]
- [ ] Scenario: Plugin records carry the host-set owner -- Given a plugin that calls `AppendPluginRecord` with an owner field set to another plugin, When the record is stored in a temp home, Then the stored owner segment is the calling plugin's id [proof: service:sqlite-embedded; deps: temp home store]
- [ ] Scenario: Skills vanish with the plugin -- Given a plugin that registered a skill provider, When the plugin is stopped, Then the skill list no longer contains its skills and no subscription of it remains [proof: service:stub-plugin; deps: `testkit/stubplugin`]

## Stage 2.6: Harness Pin of the M5 Cordis Release

### Implementation Steps
- [ ] Operator's step (P-9, operator answer to `src-go-m5-tag`: tag M as `src/go/v0.1.5`): once Stage 2.1's PR is squash-merged to `main` as commit M, push the tag `src/go/v0.1.5` at M. The box is ticked when, after `git fetch origin "+refs/tags/src/go/v0.1.5:refs/tags/src/go/v0.1.5"`, `git rev-parse --verify --quiet "refs/tags/src/go/v0.1.5^{commit}"` prints M's full hash (the peeled commit, so an annotated tag passes).
- [ ] Re-pin, commit (a) of P-9: on a branch from `main` at or after M, run `GOWORK=off go -C src/harness get github.com/smartpcr/agent-plugin/src/go@v0.1.5` (stop without committing while the peeled check of the previous step does not print M); then `GOWORK=off go -C src/harness mod tidy`. This commit changes only `src/harness/go.mod` and `src/harness/go.sum`, keeps the pin's comment and adds no `replace`.
- [ ] Record RM-1, commit (b) of P-9: in `docs/stories/harness-DSH-M5/evidence/DH-S-49.md` only, write commit M, the tag `src/go/v0.1.5`, the resulting `go.mod` line (`github.com/smartpcr/agent-plugin/src/go v0.1.5`), and the pre-merge gate run on commit (a). Commit (b) is the stage's final evidence commit.
- [ ] Lanes, commit (c) of P-9 and P-1: run `win.ps1` and `wsl.sh` once each, detached, on commit (b) (no extra run for the rehearsal: `wsl.sh` writes it in the same run); add all three records -- the Windows gate record `win-<sha7>-<UTC>.txt`, the WSL gate record `wsl-<sha7>-<UTC>.txt` and the WSL rehearsal record `wsl-<sha7>-<UTC>-rehearse.txt` -- byte for byte under `docs/stories/harness-DSH-M1/evidence/runs/` in a commit that adds nothing else, and name them in the PR description. The PR's files are exactly those of commits (a), (b) and (c).

### Dependencies
- phase-later-framework-pieces-and-small-tools/stage-fiber-subscriptions-accessors-and-loader-merge

### Test Scenarios
- [ ] Scenario: The pin names a base-branch revision -- Given this stage's PR with `origin/main` and tags fetched, When `GOWORK=off go -C tools/harness-gate test -count=1 -run 'TestPinsResolveToCommittedModules' ./modcheck` runs, Then it passes and `GOWORK=off go -C src/harness list -m github.com/smartpcr/agent-plugin/src/go` prints `github.com/smartpcr/agent-plugin/src/go v0.1.5` [proof: service:repo-files; deps: full-history checkout with tags (`fetch-depth: 0`), lane Go 1.27.4 (`service:go-toolchain`)]
- [ ] Scenario: A release build sees the new API -- Given the re-pinned `src/harness/go.mod`, When `GOWORK=off go -C src/harness build ./...`, `GOWORK=off go -C src/harness mod tidy -diff` and `GOWORK=off go -C src/harness doc github.com/smartpcr/agent-plugin/src/go/cordis Context.OnFiber` run, Then the build succeeds, tidy prints nothing, and `go doc` prints the `OnFiber` method of the pinned module [proof: service:go-toolchain; deps: lane Go 1.27.4; the `src/go` module at the pinned revision fetched the way earlier pins were (module download into the lane's module cache)]
- [ ] Scenario: Re-pin PR is three scoped commits and the tag peels to M -- Given this stage's PR head with `origin/main` and tags fetched, When `git diff --name-only <parent>..<commit>` runs for commits (a), (b) and (c) and `git rev-parse --verify --quiet "refs/tags/src/go/v0.1.5^{commit}"` runs, Then (a) lists exactly `src/harness/go.mod` and `src/harness/go.sum`, (b) lists exactly `docs/stories/harness-DSH-M5/evidence/DH-S-49.md`, (c) lists exactly three files under `docs/stories/harness-DSH-M1/evidence/runs/` -- one `win-<sha7>-<UTC>.txt` and one `wsl-<sha7>-<UTC>.txt` gate record, each naming commit (b) with `tree: clean` and `exit: 0`, and one `wsl-<sha7>-<UTC>-rehearse.txt` whose `commit:` line is commit (b)'s full hash and whose `exit:` line is 0 -- with `<sha7>` the first 7 characters of commit (b), and the peeled tag prints M's full hash [proof: service:repo-files; deps: full-history checkout with tags (`fetch-depth: 0`)]

# Phase 3: Senders Uploads Importer and Updater

## Dependencies
- phase-m5-entry-and-gate-scaffolding

## Stage 3.1: Typed Telemetry Channels and Shell Usage Counting

### Implementation Steps
- [ ] Add `internal/testkit/uploadsink` (C241): a recording `httptest` collector for upload, feedback, analytics and telemetry requests that keeps every body and header for assertions.
- [ ] 50.1 DH-D-HOST-6 (C174): add `src/harness/internal/host/telemetry/report` with `report.Key` and `report.Declare` (catalogued product and operational events only; no free text, no identity fields); `identity.Ensure` runs on the first permitted record; events go out through permits `analytics` and `telemetry` of `host/sharing`. Remove the `host.product-telemetry-otel.` mark from `tools/harness-trace/limits.go` in this commit.
- [ ] 50.2 DH-D-UICORE-9 (C175): add `src/harness/internal/ui/usage`: page-view events over the closed view set and shortcut events (built-in id or `custom`) through C174, emitted only while sharing is on for `analytics`.
- [ ] M5-TC-07: add the golden of the full 13-row `sharing.Senders()` table (order and descriptions) under `host/sharing/testdata/senders.golden`; M5 adds and removes no row.
- [ ] M5-TC-07: add `host/sharing/freshhome_test.go` that boots every shipped profile on a fresh temp home pointed at `uploadsink` and asserts zero requests after idling 50 report intervals of a configured 10 ms `flushInterval` on the real clock (P-24; a synctest bubble cannot host a booted profile), then toggles each of the eight M5 kinds on its own (INV-M5-1).
- [ ] Author `DH-E-HOST-3` ("Nothing reaches the network by default, and the off-switch is shown locked by the environment") as a `//dsh:scenario DH-E-HOST-3` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/host_no_egress_scenario_test.go` for 58.2, asserting Then (2) per row as P-23 settles (sender-table kinds `off` or `unavailable`, `web-fetch` `on` with no permitted origin, `model-request` `on` for the configured route) and correcting `host-telemetry.md:539` to match, with its TEC-3 preflight (`service:tls-proxy` capture probe and `service:recording-collector` probe event; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.
- [ ] Author `DH-E-HOST-12` ("Opting in to analytics sends exactly the declared catalog and nothing else") as a `//dsh:scenario DH-E-HOST-12` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/host_analytics_catalog_scenario_test.go` for 58.18, with its TEC-3 preflight (`service:recording-collector` probe event through `service:tls-proxy`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.
- [ ] Author `DH-E-UISET-2` ("The sharing page turns each kind on and off against a recording collector, and the off-switch stops all of them") as a `//dsh:scenario DH-E-UISET-2` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/uiset_sharing_page_scenario_test.go` for 58.2, with its TEC-3 preflight (`browser.Require` and `service:recording-collector` probe; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: A fresh home sends nothing -- Given each shipped profile booted on a fresh temp home with every endpoint pointed at `uploadsink`, When the page is opened, a turn runs and the host idles for 50 report intervals with `host.report` `config.flushInterval` set to 10 ms on the real clock (P-24), Then `uploadsink` recorded zero requests [proof: service:loopback-http; deps: `uploadsink` started by the test; `testkit/temphome`]
- [ ] Scenario: Fresh-home sharing rows read as P-23 settles -- Given a fresh temp home whose only configuration is one model provider route pointed at a loopback model fake with `model-request` switched on as that route requires (`sharing.kinds.model-request.enabled: true` and its endpoint), When `sharing.Gate.Senders()` is read after boot, Then `web-fetch` reads `on` with no permitted origin, `model-request` reads `on`, and every other kind reads `off` or `unavailable` with its description; and the same read on a fresh home with no route shows `model-request` `off` [proof: service:tempfs; deps: `testkit/temphome` and the loopback model fake started by the test]
- [ ] Scenario: Sender registry unchanged by M5 -- Given `sharing.Senders()` at HEAD, When rendered, Then it equals `testdata/senders.golden` with the same 13 kinds in the same order [proof: golden; deps: committed golden]
- [ ] Scenario: Undeclared event refused -- Given a `report.Key` declared with fields `{view}`, When a caller emits it with an extra free-text field, Then `report/undeclared-field` is returned and nothing is queued [proof: in-process; deps: none]
- [ ] Scenario: Off-switch silences every automatic sender -- Given `analytics` and `telemetry` on and `uploadsink` recording, When the off-switch is set and usage events are emitted, Then no request reaches `uploadsink` and each permit context ends with `sharing/withdrawn` [proof: service:loopback-http; deps: `uploadsink`]

## Stage 3.2: Consented Session Upload and Feedback Upload

### Implementation Steps
- [ ] 50.3 DH-D-VIEW-9 (C176): add `src/harness/internal/session/upload` with `Status`, `Preview(through)`, `Records`, `Authorise`, `Cancel`; the upload fold over `session-upload/*` events; a fingerprinted redactor registry; `Authorise` records the preview digest (architecture.md I-9).
- [ ] 50.3 (C176): the uploader sends records `(watermark, through]` through the `session-upload` permit; after restart it resumes only when the redactor fingerprint and the digest still match, otherwise it ends `needs-reconfirmation` with nothing more sent; the off-switch ends it `cancelled`, not resumed (INV-M5-2).
- [ ] 50.8 DH-D-HUMAN-10 (C182, closes H-15): extend `src/harness/internal/human/feedback` so feedback can attach a confirmed upload: preview and export from redacted records, then upload through C176 `Preview` and `Authorise` only.
- [ ] Add the upload UI: preview list, digest and "send exactly this" confirm in `ui/sessionpanel`, rendered server-side; add `src/harness/test/e2e/harness-DSH-M5/consented_upload.feature`.
- [ ] Record the manual check (with the sender off, attempt each upload; nothing leaves the machine) in `evidence/DH-S-50.md` as `manual`; strike H-15 there only after 50.9 is counted.
- [ ] Author `DH-E-HUMAN-5` ("The feedback form shows its payload before anything is sent, and offers export") as a `//dsh:scenario DH-E-HUMAN-5` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/human_feedback_payload_scenario_test.go` for 58.2, with its TEC-3 preflight (`service:vendor-upload-endpoint` authenticated no-op probe; cleanup deletes the uploaded test feedback; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.

### Dependencies
- phase-senders-uploads-importer-and-updater/stage-typed-telemetry-channels-and-shell-usage-counting

### Test Scenarios
- [ ] Scenario: Nothing before Authorise, exactly the preview after -- Given a temp home session with 40 events and `uploadsink`, When `Preview(30)` runs, 10 more events are appended and `Authorise` is called, Then zero requests precede `Authorise` and the digest of what `uploadsink` received equals the preview digest of events 0..30 [proof: service:loopback-http; deps: `uploadsink`; modernc store on `testkit/temphome` (`service:sqlite-embedded`)]
- [ ] Scenario: Restart resumes only on unchanged fingerprint -- Given an authorised upload killed after the first batch with `launcher`, When the host restarts unchanged, Then the upload resumes after the watermark; When instead a redactor is added before restart, Then it ends `needs-reconfirmation` and `uploadsink` gets zero further requests [proof: service:dsh-process; deps: `testkit/dshbin` + `testkit/launcher` on one temp home; `uploadsink`]
- [ ] Scenario: Feedback attaches only a confirmed upload -- Given a feedback draft with "attach session" ticked, When it is submitted without `Authorise`, Then the feedback request carries no session records; after `Authorise` it carries the authorised digest [proof: service:loopback-http; deps: `uploadsink`; temp home store]
- [ ] Scenario: Upload panel shows the digest -- Given a preview of 30 records, When the session panel is rendered, Then the HTML equals `testdata/upload_panel.golden` (record count, digest, confirm button) [proof: golden; deps: committed render golden]

## Stage 3.3: Session Log Contribution to the Vendor

### Implementation Steps
- [ ] 50.4 DH-D-STORE-9 (C177): add `src/harness/internal/session/logupload` with `logupload.Key` and `RegisterExclusion`; bounded log lines attach to vendor requests under permit `session-log-contribution`; acceptance events track the highest accepted `seq`.
- [ ] 50.4 (C177, U-K1-11): an oversized event becomes an elision record instead of stopping the upload; a vendor rejection opens a breaker that stops contribution until the next session (DH-ADR-STORE-10).
- [ ] Add the fake vendor session-log endpoint (2xx, 4xx, 413) to `internal/testkit` (C241).
- [ ] Keep the contribution setting off in every shipped profile and in the enabling table (D-M5-3: no vendor key, `DH-E-STORE-4` is `open (credential policy)`).

### Dependencies
- phase-senders-uploads-importer-and-updater/stage-typed-telemetry-channels-and-shell-usage-counting

### Test Scenarios
- [ ] Scenario: Oversized event elided, upload continues -- Given contribution on, the fake vendor endpoint and a session with one 5 MiB event between two small ones, When contribution runs, Then the fake receives the two small events and one elision record naming the big event's `seq` [proof: service:loopback-http; deps: fake vendor endpoint; temp home store]
- [ ] Scenario: Vendor rejection opens the breaker -- Given the fake answering 4xx once, When two more turns run, Then exactly one request was sent and a `logupload/breaker-open` event is in the log [proof: service:loopback-http; deps: fake vendor endpoint; `service:sqlite-embedded`]
- [ ] Scenario: Excluded events never leave -- Given `RegisterExclusion("secret/*")` and a `secret/x` event, When contribution runs, Then the fake receives no `secret/x` body [proof: service:loopback-http; deps: fake vendor endpoint]

## Stage 3.4: Upstream Format Four Session Importer

### Implementation Steps
- [ ] Add `docs/harness/libs/<zstd-module>.md` justifying the zstd decoder before its import (M5-C-3). The rule limiting it to `session/upstreamimport` and `host/listen` is Stage 1.3's `M5 rule 4: single importer` (P-13); this stage adds no archtest rule or constant and merges after Stage 1.3.
- [ ] 50.5 DH-D-STORE-10 (C178): add `src/harness/internal/session/upstreamimport`: zstd frames, range-encoded sources, the translation map and the conditional `seq` map; formats 0..3 refused whole; outside the store read path (DH-ADR-11).
- [ ] 50.5 (C178): write blobs before events, one transaction per session; a dry run lists refusals without writing (INV-M5-4).
- [ ] Add `dsh import upstream <dir> [--dry-run]` to `src/harness/internal/cli/tree.go`.
- [ ] Commit a synthetic format-4 fixture built from the format description under `session/upstreamimport/testdata/format4/` and its event dump golden (M5-TC-11; R-8: regenerated from the first real file the counted 50.9 run accepts, minus content).

### Dependencies
- phase-m5-entry-and-gate-scaffolding/stage-m5-architecture-rules-and-default-off-composition

### Test Scenarios
- [ ] Scenario: Format-4 fixture imports to the committed dump -- Given the committed synthetic format-4 fixture and a fresh temp home, When `dsh import upstream` runs, Then the event dump of the imported session equals `testdata/format4/expected.golden` [proof: golden; deps: committed fixture and golden; modernc store on a temp home]
- [ ] Scenario: Older format refused whole -- Given a format-3 file, When the import runs, Then it exits non-zero naming `upstream/format-unsupported` and the temp home's session list is unchanged [proof: service:sqlite-embedded; deps: temp home store]
- [ ] Scenario: Crash mid-import leaves no partial session -- Given a two-session import killed by `launcher` after the first session's blobs, When the home is reopened, Then the store holds either zero or exactly the first complete session and no orphan event [proof: service:dsh-process; deps: `testkit/dshbin` + `launcher` on one temp home]
- [ ] Scenario: Dry run writes nothing -- Given a directory with one good and one format-2 file, When `--dry-run` runs, Then it exits non-zero naming `upstream/format-unsupported`, lists one import and one refusal as its first `--json` value (only an `{"error":...}` document may follow), and the home's database file hash is unchanged [proof: service:sqlite-embedded; deps: temp home store]
- [ ] Scenario: The importer is a zstd owner under Stage 1.3's rule -- Given this stage's branch with `origin/main` merged after Stage 1.3, When `GOWORK=off go -C src/harness test -count=1 -run '^TestImportDirection$' ./internal/archtest` runs and `git diff --name-only origin/main...HEAD -- src/harness/internal/archtest` runs, Then the test passes with `internal/session/upstreamimport` importing `github.com/klauspost/compress/zstd`, `rules.go` holds the `M5 rule 4: single importer` entry, and the diff prints nothing (this stage changes no archtest file) [proof: service:go-toolchain; deps: lane Go 1.27.4; full-history checkout (`fetch-depth: 0`)]

## Stage 3.5: Workspace Open In and Session Panel Closure

### Implementation Steps
- [ ] 50.6 DH-D-HOST-9 (C179): add `src/harness/internal/host/openpath`: a per-platform catalogue of editor, terminal and file-manager locators refreshed after `RefreshAfter`; started through `world/subprocess` with `Spec.Detach` (null-device streams, no `Registry` entry, reaper only); argv is only the locator plus a registered workspace path; local owner only (INV-M5-17). Remove the `host.open-in-app.` mark from `tools/harness-trace/limits.go` in this commit.
- [ ] 50.8 DH-D-UISIDE-9 (C183, closes H-20): extend `ui/sessionpanel`, add `src/harness/internal/ui/openin`, and wire `ui/nav` and `ui/side`: session facts, "open in" (host only, absent away from the machine), hidden-entry choices, and "Create your plugin" opening a session with the creator preset.
- [ ] Add the route for "open in" to `host/routes` with the owner-local access row; refuse it for a LAN or viewer principal.
- [ ] Add `src/harness/test/e2e/harness-DSH-M5/open_in.feature` (browser-lane render) and record the "open in" manual observation in `evidence/DH-S-50.md`.
- [ ] Author `DH-E-HOST-5` ("Choosing a directory of the host machine, at the machine and away from it") as a `//dsh:scenario DH-E-HOST-5` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/host_choose_directory_scenario_test.go` for 58.3, with its TEC-3 preflight (`browser.Require` and `service:second-machine-browser` health load; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.
- [ ] Author `DH-E-HOST-10` ("Opening a workspace in an application works at the machine and is absent away from it") as a `//dsh:scenario DH-E-HOST-10` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/host_open_in_app_scenario_test.go` for 58.18, with its TEC-3 preflight (`service:host-desktop-apps` catalogue probe and `service:second-machine-browser`; cleanup closes the opened application; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.
- [ ] Author `DH-E-UISIDE-4` ("Choosing a directory and "open in", from the host machine and from another machine") as a `//dsh:scenario DH-E-UISIDE-4` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/uiside_open_in_scenario_test.go` for 58.3, with its TEC-3 preflight (`browser.Require`, `service:host-desktop-apps` and `service:second-machine-browser`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.
- [ ] Author `DH-E-UICHAT-6` ("Feedback from two tabs, and taking a file out of the page") as a `//dsh:scenario DH-E-UICHAT-6` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/uichat_feedback_tabs_scenario_test.go` for 58.3, with its TEC-3 preflight (`browser.Require` with two tabs; cleanup removes the downloaded file; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Detached start with only catalogue argv -- Given a fake catalogue and a fake `subprocess` starter that records the `Spec`, When the owner opens workspace W in "editor", Then the recorded `Spec` has `Detach` true, argv equal to `[locator, W]`, null-device streams and no `Registry` entry [proof: in-process; deps: none -- fake starter]
- [ ] Scenario: Unregistered path refused -- Given a fake catalogue, When "open in" is requested for a path that is not a registered workspace, Then it fails `openpath/unregistered` and the fake starter recorded nothing [proof: in-process; deps: none]
- [ ] Scenario: Open in absent away from the host -- Given the session panel rendered for a LAN principal and for the local owner, When both renders are compared with goldens, Then only the owner render contains "open in" [proof: golden; deps: committed render goldens]
- [ ] Scenario: Panel works in a real browser -- Given the host on the browser lane, When the owner opens the session panel, Then "open in" lists the catalogue entries and "Create your plugin" opens a session whose preset is `creator` [proof: service:chromium; deps: hosted-image Chrome as `DSH_BROWSER`, `browser.Require` fails when absent]

### Cross-Stage Dependencies
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-model-authored-plugin-attach-and-creator-preset

## Stage 3.6: Updater and Page Update Status

### Implementation Steps
- [ ] Add `internal/testkit/updatefeed` (C241): serves `update.json`, `SHA256SUMS`, their `.sig` files and an archive signed at test time with the publisher's test key pair (P-14: `test.key` and `test.pub` copied byte for byte from `tools/harness-gate/publish/testdata/updatekey/` into `updatefeed/testdata/`), plus tampered and foreign-key variants (the foreign pair is this package's own).
- [ ] 50.7 DH-D-CLI-8 (C180): add `src/harness/internal/update`: `update.check` (off by default, web host only, permit `update-check`) fetches manifest and signature only; `update.Status` exposes the verified result and `RestartPending`.
- [ ] 50.7 DH-D-CLI-8 (C180): add `dsh update [--yes]` to `src/harness/internal/cli/tree.go`: names the address before connecting, verifies signature and digest, refuses an unowned or unverified binary, swaps one file, requires terminal confirmation unless `--yes`; runs with the off-switch set (explicit request, DH-ADR-27); the test public key is compiled only under `dsh_testupdatekey` and is the publisher's `test.pub` (P-14); without a key it reports "no update source" (D-M5-6).
- [ ] 50.7 DH-D-WEBAPP-10 (C181): extend `src/harness/internal/ui/product` with two rows (verified result, restart pending) and "check now" (manifest only) through the optional injection WEBAPP-5 left.
- [ ] Record the manual check (run `dsh update` beside a running host; the host keeps its old program until restarted) in `evidence/DH-S-50.md` as `manual` (P-27): keep the Windows row at `fed0beb7` as recorded, with its note, and add a row for a repeat on Linux (WSL) at the stage's final code commit; do not repeat it on Windows with unsigned builds.
- [ ] P-27 real-process installer proofs (item 2), beside `src/harness/internal/cli/update_helpers_test.go`: a `//go:build !windows` test of the full swap (host keeps its image, `RestartPending`, new build id after restart), run by the `wsl.sh` lane, and a `//go:build windows` test that two unsigned builds are refused with `update/signature`; add no Authenticode test certificate or signed-build fixture.
- [ ] Author `DH-E-ELECTRONUPDATER-1` ("The web host's optional check: silent when off, a notice when on, and no notice for a tampered or foreign-signed manifest") as a `//dsh:scenario DH-E-ELECTRONUPDATER-1` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/updater_check_scenario_test.go` for 58.2, with its TEC-3 preflight (`service:published-release` test-key feed: fetch `update.json` and verify its signature; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.2.

- [ ] P-14 drift checks: add an untagged test in `internal/testkit/updatefeed` that reads `tools/harness-gate/publish/testdata/updatekey/test.{key,pub}` from the checkout and requires `updatefeed/testdata/test.{key,pub}` to be byte-identical, and a `dsh_testupdatekey` test in `internal/update` that requires the decoded `testPublicKey` to equal the 32 bytes of the copied `test.pub`; delete the hex-encoded test pair the stage branch generated.

### Dependencies
- phase-senders-uploads-importer-and-updater/stage-signed-update-manifest-publisher

### Test Scenarios
- [ ] Scenario: One test key pair across publisher and updater (P-14) -- Given the checkout with `tools/harness-gate/publish/testdata/updatekey/test.{key,pub}` and `src/harness/internal/testkit/updatefeed/testdata/test.{key,pub}`, When `go -C src/harness test ./internal/testkit/updatefeed/...` and `go -C src/harness test -tags dsh_testupdatekey ./internal/update/...` run, Then both copies are byte-identical to the publisher's files, the decoded `testPublicKey` equals the decoded publisher `test.pub`, and a manifest signed by `updatefeed` with the copied `test.key` verifies under the publisher's `test.pub` read from `tools/harness-gate`; changing one byte of either copy fails the run [proof: service:repo-files; deps: the lane's own checkout provides both modules' committed `testdata`; lane Go toolchain]
- [ ] Scenario: Tampered or foreign-key manifests refused -- Given `updatefeed` serving the tampered and the foreign-key variants and a copy of the built `dsh` in a temp dir, When `dsh update --yes` runs against each, Then each exits non-zero naming the failed check and the binary's SHA-256 is unchanged [proof: service:loopback-http; deps: `updatefeed` and `service:tempfs`; `dsh` built by `testkit/dshbin`]
- [ ] Scenario: Running host keeps its image (off Windows, P-27) -- Given the Linux (WSL) lane and a host started by `launcher` from a temp-dir copy of an unsigned `dsh`, When `dsh update --yes` swaps the file from the valid feed, Then the running host's reported build id is unchanged, `RestartPending` is true, and after restart the new build id is reported [proof: service:dsh-process; deps: `wsl.sh` lane runs the `//go:build !windows` test; `testkit/launcher`, `updatefeed`]
- [ ] Scenario: Windows refuses two unsigned builds (P-27) -- Given the Windows lane, two unsigned `-tags dsh_testupdatekey` builds N and N+1 of `dsh`, `updatefeed` serving N+1 and a host started by `launcher` from a temp-dir copy of N, When `dsh update --yes` runs from that copy, Then it exits non-zero naming `update/signature`, the copy's SHA-256 is unchanged, no `.previous` file exists beside it, and the running host still reports N's build id [proof: service:dsh-process; deps: `win.ps1` lane runs the `//go:build windows` test; `testkit/dshbin`, `testkit/launcher`, `updatefeed`]
- [ ] Scenario: Public build has no update source -- Given a default build without `dsh_testupdatekey`, When `dsh update` runs, Then it prints "no update source" and makes no network request [proof: service:go-toolchain; deps: lane Go toolchain builds the untagged binary; `uploadsink` as a request trap]
- [ ] Scenario: Check is a sender -- Given `update.check` off, When the host idles past the check interval of the fake clock, Then `updatefeed` recorded zero requests; with it on, exactly one manifest request and no archive request [proof: service:loopback-http; deps: `updatefeed`]

## Stage 3.7: Signed Update Manifest Publisher

### Implementation Steps
- [ ] C243: add `tools/harness-gate/publish/updatemanifest.go` that writes, per channel, `update.json` (architecture.md sec. 4.3) from the candidate's archives plus `SHA256SUMS`, and signs both with Ed25519 into detached `update.json.sig` and `SHA256SUMS.sig`.
- [ ] C243: wire it into `publish.go` and `publishcmd.go` as an explicit, separately invoked `update-metadata` step that attaches the four files to the GitHub Release; once invoked, the step fails closed when the key is absent; the test key is accepted only with `dsh_testupdatekey` and refused for a public release (D-M5-6, R-10, tech-spec M5-C-5).
- [ ] C243 public-M5 branch: `publishcmd.go` takes a release kind (`public` or `test-key`); for `public` it never calls the `update-metadata` step, attaches none of the four files, and writes `update metadata: none (D-M5-6)` into the release evidence; only `test-key` (private feed, `dsh_testupdatekey`) invokes the step (tech-spec M5-I-14).
- [ ] C243: add to the `release.yml` `dsh-publish` job an env setting `update_metadata` (`"false"`) and an update-key secret `DSH_UPDATE_KEY` distinct from `DSH_SIGN_PFX` (Authenticode), passed only when `update_metadata` is `"true"`; every public M5 release runs with `"false"`, which takes the public branch above. The workflow's `harness-gate` is never built with `dsh_testupdatekey`, so `"true"` refuses in M5 before any file is written (`publish/update-key-missing`, `publish/update-key-not-test` or `publish/test-key-untagged`); the workflow comment says so, and that a `"true"` which succeeds needs the production key deferred beyond M5 (P-15, D-M5-6).
- [ ] Add `publish/updatemanifest_test.go` with a fixed candidate under `publish/testdata/candidate/` and the rendered manifest golden.
- [ ] P-16: in the PR description, list for human security review `publish/updatemanifest.go`, `publish/testupdatekey_on.go`, `publish/testupdatekey_off.go`, `publish/testdata/updatekey/*`, the key handling in `publishcmd.go` and the `DSH_UPDATE_KEY` wiring in `release.yml`, with the points to check; request the operator's review on this PR (operator answer to `update-key-security-review`: merge waits for that approval), and after the approval add the outcome row (reviewer, reviewed commit, files, verdict) to `evidence/DH-S-50.md` in this PR, touching no listed file after the reviewed commit.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Manifest rendered and verifiable -- Given the committed fixed candidate and the committed test key pair, When the publisher runs, Then `update.json` equals `testdata/update.json.golden` and both signatures verify under the test public key [proof: golden; deps: committed candidate, key pair and golden]
- [ ] Scenario: Invoked metadata step without a key fails closed -- Given a candidate, release kind `test-key` (which invokes `update-metadata`) and no update key configured, When the publish step runs for channel `stable`, Then it exits non-zero naming the missing key and writes none of the four files [proof: service:tempfs; deps: `t.TempDir()` output dir]
- [ ] Scenario: Public M5 release succeeds without update metadata -- Given a candidate, release kind `public` and no update key configured, When `publishcmd` runs into a temp release directory, Then it exits 0, the `update-metadata` step is never called (its spy recorded zero calls), none of the four update-metadata assets -- `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` -- is written to the release directory or listed in the release's attached-asset manifest, and the release evidence file contains `update metadata: none (D-M5-6)` [proof: service:tempfs; deps: `t.TempDir()` release and evidence dirs created by the test]
- [ ] Scenario: Test key refused for a public release -- Given the test key and a release marked public, When the publisher runs, Then it refuses with `publish/test-key-public` [proof: in-process; deps: none]
- [ ] Scenario: Untagged build refuses the test key (P-15) -- Given `harness-gate` built without `dsh_testupdatekey` (as `release.yml` builds it), release kind `test-key` and `DSH_UPDATE_KEY` set to the committed `testdata/updatekey/test.key`, When `publish` runs into a temp release directory, Then it exits non-zero naming `publish/test-key-untagged` and none of `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` exists in that directory [proof: service:tempfs; deps: `t.TempDir()` release dir; the untagged test binary is the default `go test` build]
- [ ] Scenario: Security review recorded against the merged files (P-16) -- Given this stage's PR head with `origin/main` fetched and the outcome row in `docs/stories/harness-DSH-M5/evidence/DH-S-50.md`, When the row is read and `git diff --name-only <reviewed commit>..HEAD` runs, Then the row names the reviewer, a reviewed commit that is an ancestor of HEAD, the P-16 file list and verdict `approved`, and the diff lists none of the P-16 files [proof: service:repo-files; deps: full-history checkout (`fetch-depth: 0`) of the PR branch]

## Stage 3.8: Upload Import and Update Guarded Rehearsal

### Implementation Steps
- [ ] Author the five 50.9 scenario tests (`//dsh:scenario` directive) in `src/harness/internal/testkit/scenarios/` under `//go:build scenario`: `DH-E-STORE-3`, `DH-E-STORE-4`, `DH-E-VIEW-4`, `DH-E-ELECTRONUPDATER-2`, `DH-E-WEBAPP-3`, each with its TEC-3 preflight and cleanup.
- [ ] Add the 50.9 batch definition to `tools/harness-gate/guarded` (scratch home, proxy capture before and after consent, binary checksums before and after, home listing before and after import) recording `run kind: rehearsal` until DH-S-48 closes.
- [ ] Build release candidates N and N+1 with C243 and `dsh_testupdatekey` (both `dsh` and `harness-gate` built with the tag, outside `release.yml`, `DSH_UPDATE_KEY` = the committed test key; P-15) into a private feed (`service:published-release`), plus a tampered and a foreign-key copy.
- [ ] Run the 50.9 rehearsal and write its record to `evidence/DH-S-50.md`: `DH-E-STORE-4` recorded `open (credential policy)` (D-M5-3); the macOS third of `DH-E-ELECTRONUPDATER-2` `not run (macos-return-stage)` (D-M5-2); an environment not obtained `dropped` with its preflight (D-M5-5).

### Dependencies
- phase-senders-uploads-importer-and-updater/stage-consented-session-upload-and-feedback-upload
- phase-senders-uploads-importer-and-updater/stage-session-log-contribution-to-the-vendor
- phase-senders-uploads-importer-and-updater/stage-upstream-format-four-session-importer
- phase-senders-uploads-importer-and-updater/stage-updater-and-page-update-status
- phase-senders-uploads-importer-and-updater/stage-signed-update-manifest-publisher

### Test Scenarios
- [ ] Scenario: Real upstream sessions imported into a scratch home -- Given `service:upstream-sessions` (one format-4 and one older file) and a scratch home, When `DH-E-STORE-3` runs, Then the format-4 session appears once with its events, the older file is refused whole and the before/after listing is in the record [proof: service:upstream-sessions; deps: provided by the operator, preflight reads both file headers]
- [ ] Scenario: Nothing uploaded before consent -- Given `service:vendor-upload-endpoint` with an opted-in test account and `service:tls-proxy` capturing, When `DH-E-VIEW-4` runs, Then the capture before `Authorise` has zero upload requests and after it exactly the confirmed records [proof: service:vendor-upload-endpoint; deps: provided endpoint and test account, preflight is an authenticated no-op probe]
- [ ] Scenario: Binary replaced on Windows and Linux, running host left alone -- Given `service:published-release` N and N+1 under the test key on `service:windows-host` and `service:linux-wsl`, When `DH-E-ELECTRONUPDATER-2` runs, Then the checksum after equals N+1's, the running host still reports N, and the macOS row is `not run (macos-return-stage)` [proof: service:published-release; deps: private feed built with C243 and the test key, preflight fetches and verifies `update.json`]
- [ ] Scenario: Old pages offer a reload after update -- Given `service:second-machine-browser` following a session and N to N+1 update, When `DH-E-WEBAPP-3` runs, Then the second device keeps following and the old page shows the reload offer [proof: service:second-machine-browser; deps: provided second machine, preflight loads the login page]
- [ ] Scenario: Credential-policy row is open, not dropped -- Given no vendor key (D-M5-3), When the 50.9 record is checked by C238, Then `DH-E-STORE-4` reads `open (credential policy)` and the record is accepted as a rehearsal [proof: service:repo-files; deps: committed evidence record read by `harness-gate`]

# Phase 4: Cloud Platform Model Credentials

## Dependencies
- phase-m5-entry-and-gate-scaffolding

## Stage 4.1: Cloud Provider Library Justifications and Build Tags

### Implementation Steps
- [ ] Choose and record the AWS, Google and Azure credential and signing modules as `docs/harness/libs/<module>.md` files (R-4: llm.md names none) before any import; register them in `tools/harness-gate/modcheck`.
- [ ] Add build tags `dsh_bedrock`, `dsh_vertex`, `dsh_azure` to `tools/harness-gate/variants` and to the lane matrix so each tagged build compiles on both lanes; the default build and every release variant stay untagged (D-M5-3).
- [ ] Add `internal/testkit/cloudcred` (C241): fake STS, instance metadata, Google ADC token and Entra token endpoints, and a SigV4-checking fake Bedrock Messages endpoint.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Tagged builds compile, default excludes them -- Given HEAD, When `go build -tags dsh_bedrock,dsh_vertex,dsh_azure ./cmd/dsh` and the untagged build run, Then both succeed and `go list -deps` of the untagged build lists no cloud vendor path [proof: service:go-toolchain; deps: lane Go toolchain]
- [ ] Scenario: Library justifications precede import -- Given the committed `docs/harness/libs/` and `go.mod`, When `modcheck` runs, Then every cloud module in `go.mod` has a justification file and the check fails on a fixture `go.mod` that adds one without it [proof: service:repo-files; deps: lane checkout]

## Stage 4.2: Bedrock Vertex and Azure Entra Providers

### Implementation Steps
- [ ] 51.1 DH-D-LLM-7 (C184): add `src/harness/internal/llm/provider/bedrock` under `//go:build dsh_bedrock`: AWS standard credential chain plus SigV4 over the Messages driver; component `llm.bedrock`; a missing credential fails `llm/missing-credential` before any I/O.
- [ ] 51.2 DH-D-LLM-8 (C185): add `src/harness/internal/llm/provider/vertex` under `//go:build dsh_vertex`: Google application-default credentials with the Gemini and Messages drivers; project and location are inputs; component `llm.vertex`.
- [ ] 51.3 DH-D-LLM-9 (C186): add `src/harness/internal/llm/provider/azureentra` under `//go:build dsh_azure`: Entra tokens for Azure OpenAI deployments, refreshed once under the cross-process store lock; component `llm.azure-entra`.
- [ ] Record steps 51.4, 51.5 and 51.6 as withdrawn by DH-ADR-41 in `evidence/DH-S-51.md` (no sign-in flow, callback route or account credential kind is registered; INV-M5-11); author `DH-E-LLM-7`, `DH-E-LLM-8`, `DH-E-LLM-9` as scenario tests for 58.1 and add the M5-TC-14 catalogue golden.
- [ ] Record the manual check (one turn per component with real credentials) as not performed: `open (credential policy)` under D-M5-3, carried in `evidence/DH-S-51.md` and the enabling table.

### Dependencies
- phase-cloud-platform-model-credentials/stage-cloud-provider-library-justifications-and-build-tags

### Test Scenarios
- [ ] Scenario: Bedrock request is SigV4-signed with chain credentials -- Given `cloudcred` serving STS and the fake Bedrock that verifies SigV4, When a tagged Bedrock turn runs with credentials from the fake chain, Then the fake accepts the signature and the stream yields the scripted reply [proof: service:loopback-http; deps: `cloudcred` started by the test; `dsh_bedrock` test build]
- [ ] Scenario: Missing credential fails before I/O -- Given an empty credential chain and a request trap, When a Vertex turn starts, Then it fails `llm/missing-credential` and the trap recorded zero requests [proof: in-process; deps: none -- fake token source]
- [ ] Scenario: Entra refresh happens once across processes -- Given two processes sharing a temp home and `cloudcred` issuing an expiring Entra token, When both refresh at once, Then `cloudcred` saw exactly one token request and both use the same token [proof: service:dsh-process; deps: `launcher` starts two tagged processes on one temp home; `cloudcred`]
- [ ] Scenario: No sign-in component in the catalogue -- Given the composed component catalogue of every build tag, When rendered, Then it equals `testdata/catalogue.golden` and contains no sign-in flow, callback route or account credential kind [proof: golden; deps: committed catalogue golden]
- [ ] Scenario: Each tagged list holds only its own cloud SDK -- Given HEAD with the three provider packages, When the M5-TC-57 driver runs `go list -deps ./cmd/dsh` with `dsh_bedrock`, `dsh_vertex` and `dsh_azure` in turn, Then the `dsh_bedrock` list contains the AWS SDK paths and no Google Cloud or Azure path, each other tag likewise contains only its own vendor, every vendor path is imported only from its `llm/provider/*` package (rule 4), and the untagged list still contains none [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain on `win.ps1` and `wsl.sh`]

# Phase 5: External Children Client Tools Connectors and Authored Plugins

## Dependencies
- phase-m5-entry-and-gate-scaffolding

## Stage 5.1: External Process Children

### Implementation Steps
- [ ] Add `internal/testkit/stubacp` (C241): an ACP agent built from `acp-go-sdk` with scripted replies, an approval request and a hang-on-cancel mode.
- [ ] 52.1 DH-D-SUBAGENT-7 (C187): add the external runner seam to `src/harness/internal/delegate/subagent` and the lifecycle package `delegate/subagent/external`: started through `world/subprocess` as an owned child in a `Registry`, stop ladder on cancel, settled into `subagent/settled` (U-K1-4).
- [ ] 52.1 (C187): add `delegate/subagent/sdkchild` using `sdk.Connect` on a matching `dsh` with route, preset and resume; depth and creator are not sent to the child (the SDK `session/create` has no such field) and stay with the host (P-19).
- [ ] 52.1 (C187, P-19): add the child-to-root index of external children: a lookup by child on the `Ledger` fold of `subagent/started`, an in-memory `child -> {root, creator, depth}` entry made at admission and kept after the run settles, and a fallback that reads the caller's root ledger after a restart; `send_message`, `tree` and resume consult it before the header walk, and a child missing from the caller's root is `subagent/not-in-tree`.
- [ ] 52.1 (C187): add `delegate/subagent/acp`: the ACP client through `wire/acpwire` (single importer), interactions forwarded through `Ask`.
- [ ] Remove the `UP-DEBT-limit.packages.subagent.subagent-acp.`, `UP-DEBT-limit.packages.subagent.subagent-dsh-sdk.` and `UP-DEBT-limit.packages.subagent.subagent.3` entries from `limitPlanned` in `tools/harness-trace/limits.go` in the commits that create `acp`, `sdkchild` and `external` (`TestPlannedFeaturesAreNotShipped` fails otherwise).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Cancelled ACP child leaves no process -- Given `stubacp` in hang-on-cancel mode delegated a task, When the parent turn is cancelled, Then the stop ladder ends the child and `procwait` reports its process tree gone within the ladder timeout [proof: service:stub-children; deps: `stubacp` Go test binary; `testkit/procwait`]
- [ ] Scenario: ACP approval forwarded through Ask -- Given `stubacp` requesting a file-write approval, When the child runs, Then the root session receives one `Ask` with the child's id and the answer reaches the child [proof: service:stub-children; deps: `stubacp`]
- [ ] Scenario: dsh child resumes on the same home -- Given `testkit/dshbin` as the sdkchild binary and a temp home, When a child session is started, killed with `launcher` and resumed, Then the resumed child continues the same session id with the depth and creator of its `subagent/started` record in the root's log (P-19), although the child's own header has no creator [proof: service:dsh-process; deps: `dshbin`, `launcher`, temp home]
- [ ] Scenario: Settled external child stays in its tree across restart (P-19) -- Given a root R on a SQLite temp home whose member M started a `stubacp` child C that settled, and a second root R2, When the manager is reopened on the same home and M sends a message to C, R2 sends a message to C, and R2 resumes C, Then the first resolves C's creator to M and its root to R from R's `subagent/started` record, and the second and third are refused `subagent/not-in-tree` with no child process started [proof: service:sqlite-embedded; deps: `testkit/temphome` SQLite home reopened by a second manager in the test; `stubacp` Go test binary]

## Stage 5.2: Claude Code and Codex Children

### Implementation Steps
- [ ] Add a Codex stand-in to `internal/testkit` (C241) speaking the Codex JSON event stream (usage, approval request, final message); reuse `testkit/claudestandin`.
- [ ] 52.2 DH-D-SUBAGENT-8 (C188): add `src/harness/internal/delegate/subagent/claudecode` driving the user's installed Claude Code as an owned child; usage copied into `subagent/settled`.
- [ ] 52.2 (C188): add `delegate/subagent/codex`: Codex approvals mapped to `Ask`; usage copied into `subagent/settled`. Remove the `UP-DEBT-limit.packages.subagent.subagent-claude-code.` and `UP-DEBT-limit.packages.subagent.subagent-codex.` entries from `limitPlanned` in these commits.
- [ ] Author `DH-E-SUBAGENT-4`, `DH-E-SUBAGENT-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1` as scenario tests for 58.7; record the manual check (delegate one task to each installed runtime) in `evidence/DH-S-52.md`.

### Dependencies
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-external-process-children

### Test Scenarios
- [ ] Scenario: Codex usage settled into the parent -- Given the Codex stand-in emitting usage 120 in, 40 out, When the delegated task finishes, Then `subagent/settled` carries those numbers and the parent's token total rises by 160 [proof: service:stub-children; deps: Codex stand-in binary]
- [ ] Scenario: Claude Code child cancel cleans up -- Given `claudestandin` sleeping mid-answer, When the parent cancels, Then no process of the stand-in survives (`procwait`) and the outcome is `cancelled` [proof: service:stub-children; deps: `claudestandin`]
- [ ] Scenario: Codex approval reaches the person -- Given the Codex stand-in asking to run a command, When the person denies in `Ask`, Then the stand-in receives the denial and records no command run [proof: service:stub-children; deps: Codex stand-in]

## Stage 5.3: Client Declared Tools in Go and Python

### Implementation Steps
- [ ] 52.3 DH-D-SDK-7 (C189): add `src/harness/internal/wire/sdkserver/clienttools.go`: tool declarations accepted at `initialize`, calls traverse the one tool pipeline (policy, guards, approval), a disconnect settles in-flight calls `tools/outcome-unknown`, then the connection's teardown ends the turn (cause `disposed`, `sdk-acp-typert.md:314`) and the session goes on from that recorded result only after `session/resume` (P-26); off in shipped profiles until accepted (impl.md sec. 9.1).
- [ ] 52.4 DH-D-PYSDK-5 (C190, D-M5-4): add the tool registration module to `src/sdk/python`: function registration, handshake declarations, dispatcher handler kind on a worker thread, cancellation event, duplicate-name rejection, result encoding through the generated types.
- [ ] Regenerate the Python protocol module and commit its golden (M5-TC-16); add `DH-T-PYSDK-14` as a `unittest` against the fake peer.
- [ ] Author `DH-E-PYSDK-4` as a scenario test for 58.6.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Client tool goes through the pipeline -- Given an SDK client declaring `lookup(id)` and a policy that requires approval, When the model calls `lookup`, Then an approval is requested before the client receives the call [proof: in-process; deps: none -- in-memory SDK transport and pipeline fakes]
- [ ] Scenario: Disconnect ends the turn; resume goes on from outcome-unknown (P-26) -- Given an approved client tool call whose `tool/call` request the client never answers, When the client transport closes, Then `Serve` returns cleanly, the session log records the call's `tool/result` with `tools/outcome-unknown` followed by exactly `step/end` and `turn/end`, and the model was asked once; and When a new connection calls `session/resume` and sends a prompt, Then the second model request carries the call and its `tools/outcome-unknown` result [proof: in-process; deps: none (`sdkserver` test rig over `memstore` and `fakemodel`)]
- [ ] Scenario: Python dispatcher contract -- Given CPython and the fake peer, When `DH-T-PYSDK-14` runs, Then declared tools appear in the handshake, arguments are decoded on a worker thread, return and exception replies are encoded, cancellation sets the event and a duplicate name is rejected [proof: service:python-runtime; deps: lane CPython 3 with pip, preflight `python -m pip --version` fails the row if absent]
- [ ] Scenario: Generated Python module unchanged -- Given the protocol schema, When the Python generator runs into a temp dir, Then the module equals the committed copy [proof: golden; deps: committed generated module]

## Stage 5.4: MCP Account Linking and Connectors

### Implementation Steps
- [ ] Extend `internal/testkit/stubmcp` with an OAuth-protected HTTP mode and add a fake OAuth issuer (PKCE, refresh, revoke) to `internal/testkit` (C241).
- [ ] 52.5 DH-D-CONNECT-4 (C191): add `src/harness/internal/connect/mcp/oauth`: PKCE link, refresh, re-link, unlink and revoke; tokens only in the secret store (keychain grant); callback under `/connect/` on the host listener's `Origin()`; never logged (sec. 3.4 rule 9 exception).
- [ ] 52.6 DH-D-CONNECT-9 (C192): add `src/harness/internal/connect/connector` with `hosted` (OAuth), `cliaccount` (serialized, deadlines, caps) and `skillset` (checked archive from a local directory only) providers as compiled-in registrants. Remove the `packages.connector.` mark in this commit.
- [ ] Add the token-redaction check of M5-TC-17: grep the log and the rendered connections page for the issued token.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: PKCE link, refresh and revoke -- Given `stubmcp` in OAuth mode and the fake issuer, When an account is linked, its token expires on the fake clock and it is then unlinked, Then the server is reachable after link, one refresh request is made, and unlink sends one revoke and removes the secret [proof: service:stub-mcp; deps: `stubmcp` OAuth mode and fake issuer on loopback]
- [ ] Scenario: Token never in log or page -- Given a linked account with token `tok-XYZ`, When the session log and the connections page render are searched, Then neither contains `tok-XYZ` [proof: service:loopback-http; deps: fake issuer; in-process secret-store backend]
- [ ] Scenario: Skill set only from a local directory -- Given a skill-set connector pointed at an `https://` URL and at a temp dir archive, When each is turned on, Then the URL is refused `connector/remote-skillset` and the local archive is checked and loaded [proof: service:tempfs; deps: `t.TempDir()` archive]

## Stage 5.5: Language Servers for Code Navigation

### Implementation Steps
- [ ] Add `internal/testkit/stublsp` (C241): LSP framing, `initialize`, definition and references over a fixture project, crash-on-demand and idle mode.
- [ ] 52.7 DH-D-CONNECT-5 (C193): add `src/harness/internal/connect/lsp` (client core, open-document table, idle timer), `lsp/stdio` (own framing and handshake; server started through `world/subprocess` in the session's world) and `lsp/tool` (navigation tools on the pipeline, rooted fs handle); U-K1-6. Remove the `packages.lsp.` mark in this commit.
- [ ] Author `DH-E-CONNECT-2` and `DH-E-CONNECT-4` as scenario tests for 58.4.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Crashed server restarted once -- Given `stublsp` that crashes on the second request, When two definition calls run, Then the second returns after one restart and the open-document table is replayed [proof: service:stub-children; deps: `stublsp` test binary]
- [ ] Scenario: Idle server exits -- Given `stublsp` and an idle timeout of 1 minute on the fake clock, When no request arrives for 2 minutes, Then the server process is gone (`procwait`) [proof: service:stub-children; deps: `stublsp`, `testkit/clock`, `procwait`]
- [ ] Scenario: Non-BMP positions converted -- Given a temp workspace file whose line contains an emoji before the symbol, When definition is requested at the symbol's character column, Then the UTF-16 offset sent to `stublsp` is correct and the returned location maps back to the same column [proof: service:tempfs; deps: `t.TempDir()`, `stublsp`]

## Stage 5.6: Model Authored Plugin Attach and Creator Preset

### Implementation Steps
- [ ] P-25: mount `plugin.host` in `src/harness/internal/boot/profile/bundles/base.yml` as entry `plugin.host` in a new group `plugins` (no `boot.plugins.tool` in base); remove the `plugin.host` row from `bundles/optional.yml` and correct its comment and the `boot.plugins.tool` reason (now mounted by the creator preset, or beside the base host by the first `dsh plugin add`); regenerate `profile/testdata/composed.golden`; keep `boot/plugins` `Manager.Add` unchanged (its `hosted` branch inserts into the base group) and add a manager test for that path on a base-stacked profile.
- [ ] 52.8 DH-D-EXT-7 (C194): add `Attach` to `src/harness/internal/wire/plugin/host`: inspect, cap and capability check, owner consent, copy the approved bytes, append `plugin-host/attached`, start; resume appends `detached{not-restored}`; headless refuses.
- [ ] 52.11 DH-D-BOOT-10 (C197): extend `src/harness/internal/boot/plugins/tool` with `attach` and `detach` forwarding to `plugin.Service` with the caller's session only; never `config.Service.Apply` (DH-ADR-30, INV-M5-7).
- [ ] 52.12 DH-D-BUNDLE-10 (C198): add `src/harness/internal/boot/agentpreset/presets/creator.yml` extending `standard` with the persona line, `boot.plugins.tool` and the embedded `harness-docs` skill.
- [ ] Add M5-TC-19 goldens: profile bytes before and after attach; the composed creator preset.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Attach leaves the profile unchanged -- Given a temp home with a profile file, no plugin ever installed (`dsh plugin add` never run, so `plugin.host` comes only from base) and a model-written plugin in a scratch dir, When the owner consents and `plugin_manager attach` runs, Then the plugin runs in that session only and the profile file bytes equal the before-golden [proof: golden; deps: committed profile golden; `service:tempfs` home and plugin dir]
- [ ] Scenario: Attach with no plugin installed (P-25) -- Given a fresh temp home on a base-stacked profile with no writable-layer plugin entries and a creator-preset session, When the composed tree is read and `plugin_manager attach` is called on a scratch plugin dir after the owner consents, Then the tree holds exactly one `plugin.host`, at `plugins/plugin.host` owned by the base layer, the attach succeeds, and the writable layer file still has no entry [proof: service:stub-plugin; deps: `testkit/stubplugin`, `testkit/temphome` and the composed config service started by the test]
- [ ] Scenario: First install joins the base plugin group (P-25) -- Given a fresh temp home on a base-stacked profile, When `dsh plugin add` installs `testkit/stubplugin`, Then the writable layer inserts only `boot.plugins.tool` and `plugin.entry@stub` into the group `plugins`, composition reports no `insert: entry ... already exists` issue, and the composed tree still holds exactly one `plugin.host` [proof: service:tempfs; deps: `testkit/temphome`, `testkit/stubplugin` and the writable layer file written by the test]
- [ ] Scenario: Headless refuses attach -- Given a headless host, When `plugin_manager attach` is called, Then it fails `plugin/consent-unavailable` and no copy is made [proof: service:stub-plugin; deps: `testkit/stubplugin`; `t.TempDir()`]
- [ ] Scenario: Resume does not restore an attached plugin -- Given a session with an attached plugin, When the host restarts and the session resumes, Then `detached{not-restored}` is appended and the plugin is not running [proof: service:dsh-process; deps: `dshbin`, `launcher`, temp home]
- [ ] Scenario: Creator preset composition -- Given `creator.yml`, When composed, Then the entry list equals `testdata/creator.golden` (standard + `boot.plugins.tool` + `harness-docs`) [proof: golden; deps: committed golden]

## Stage 5.7: Harness Inspection Inventory

### Implementation Steps
- [ ] 52.9 DH-D-EXT-8 (C195): add `src/harness/internal/host/inspect` and `host/inspect/tool`: a read-only inventory of components, tools, events and plugin state; add the `PluginProtocol` schema descriptor to `wire/plugin` and the `plugin.StateChanged` event.
- [ ] Add an owner-only route and the model tool `harness_inspect` (read-only, pipeline tool).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Inventory of a fixed composition -- Given a fixed test composition with two plugins, When the inventory is rendered, Then it equals `testdata/inventory.golden` [proof: golden; deps: committed golden]
- [ ] Scenario: Inspection cannot change state -- Given the inspection tool, When the catalogue test enumerates its operations, Then none is a write and none reaches `config.Service.Apply` [proof: in-process; deps: none]

## Stage 5.8: Background Workflow Jobs

### Implementation Steps
- [ ] 52.10 DH-D-PTC-6 (C196): extend `src/harness/internal/delegate/workflow/tools` with the job form: the call token is owned by a registered job until it settles or is stopped; outcomes `completed`, `killed`, `failed`; only `workflow` declares the job form (DH-ADR-29, INV-M5-8); a nested call of the job keeps the hosting call id as `parent` and the run names its job by `workflow/run-start` `jobId` (P-21); a call with the token of a stopped or settled job is refused `tools/token-rejected` (P-22). In the same PR, correct `docs/harness/areas/tools.md` sec. 7 item 7 from "the job id as parent" to the hosting call id (P-21).
- [ ] Emit the four `workflow/*` events and the `workflow.runs` fold the run node reads.
- [ ] Author `DH-E-PTC-6` and `DH-E-UIWORK-2` as scenario tests for 58.5; record the manual check (stop a background workflow from the jobs list; a later call with its token is refused).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Only workflow declares the job form -- Given the composed tool catalogue, When the catalogue test lists tools declaring the job form, Then the list is exactly `[workflow]` [proof: in-process; deps: none]
- [ ] Scenario: Stopped job's token refused -- Given a background workflow job holding token T, When the job is stopped and a tool call presents T, Then the call is refused `tools/token-rejected` (P-22) and the job outcome is `killed` [proof: service:sqlite-embedded; deps: temp home store for `workflow.runs`]
- [ ] Scenario: Host kill settles the job -- Given a running background job, When the host is killed and restarted, Then the job is recorded `failed` and its token refused `tools/token-rejected` (P-22) [proof: service:dsh-process; deps: `dshbin`, `launcher`]
- [ ] Scenario: Background nested call keeps the hosting call as parent (P-21) -- Given a background workflow run started by `workflow` call C and registered as job J, When its script makes a nested call after C has returned, Then the persisted `tool/nested-call` and `tool/nested-result` carry `parent` C (not J) and the run's `workflow/run-start` carries `jobId` J [proof: service:sqlite-embedded; deps: temp home SQLite store read back by the test]

## Stage 5.9: Connections Page and Run Node Job Closures

### Implementation Steps
- [ ] 52.13 DH-D-UISET-7 (C199, closes H-16 and H-17): add `src/harness/internal/ui/connectionspage` mounted by `ui/settings/connections.go`: MCP servers and accounts with phase and actions (link, re-link, unlink), connectors, and web providers with availability reasons (architecture.md I-2: the seam mounts the new renderer, no duplicate page).
- [ ] 52.13 DH-D-UIWORK-6 (C200, closes H-18): extend `src/harness/internal/ui/work/run` to read the four `workflow/*` events and `workflow.runs`; background runs show the job id; members link to child sessions.
- [ ] Add server-render goldens and `src/harness/test/e2e/harness-DSH-M5/connections_and_jobs.feature` for the browser lane (M5-TC-22); strike H-16, H-17, H-18 in `evidence/DH-S-52.md` only after 52.14 is counted.

### Dependencies
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-mcp-account-linking-and-connectors
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-background-workflow-jobs

### Test Scenarios
- [ ] Scenario: Connections page render -- Given one linked and one unlinked OAuth MCP server and a web provider without a credential, When the page is server-rendered, Then it equals `testdata/connections.golden` including the reason "no credential" [proof: golden; deps: committed render golden]
- [ ] Scenario: Run node shows the job -- Given a recorded session with a background workflow, When the run node is rendered, Then it equals `testdata/run_node_job.golden` with the job id and member links [proof: golden; deps: committed render golden over a recorded session fixture]
- [ ] Scenario: Pages work in Chrome -- Given the browser lane, When the owner links and unlinks a stub OAuth server and opens a background run, Then the phases update without reload and the job id is shown [proof: service:chromium; deps: hosted-image Chrome, `browser.Require`]

## Stage 5.10: Plugin and Connector Guarded Rehearsal

### Implementation Steps
- [ ] Author `DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5` as scenario tests with preflights and cleanup.
- [ ] Add the 52.14 batch to `tools/harness-gate/guarded` (scratch plugin dirs and homes listed before and after; authorisations listed at each hosted service after).
- [ ] Run the 52.14 rehearsal on `service:model-route-claude-code` (D-M5-3: no vendor key) and write the record with external runtime versions to `evidence/DH-S-52.md`.

### Dependencies
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-model-authored-plugin-attach-and-creator-preset
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-connections-page-and-run-node-job-closures

### Test Scenarios
- [ ] Scenario: Agent attaches a plugin after browser consent -- Given a scratch home, `service:chromium` and `service:model-route-claude-code`, When `DH-E-BOOT-5` runs, Then the plugin is attached to that session only and the profile bytes before and after are identical [proof: service:model-route-claude-code; deps: owner's signed-in Claude Code, preflight is one tiny completion; Chrome preflight `browser.Require`]
- [ ] Scenario: Approved copy made and dropped -- Given a scratch plugin dir, When `DH-E-EXT-3` runs and the session ends, Then the approved copy existed during the session and the plugin dir listing after equals the listing before [proof: service:model-route-claude-code; deps: signed-in route preflight; `service:tempfs` plugin dirs]
- [ ] Scenario: Hosted MCP authorisation created and revoked -- Given `service:hosted-oauth-mcp` with a test account, When `DH-E-CONNECT-3` and `DH-E-UISET-5` run, Then the service lists the authorisation after link and not after unlink, and the web provider shows "no credential" [proof: service:hosted-oauth-mcp; deps: provided test account, preflight fetches the discovery document]

# Phase 6: Browser Use Computer Use and Voice

## Dependencies
- phase-m5-entry-and-gate-scaffolding

## Stage 6.1: Browser and Computer Use Seams

### Implementation Steps
- [ ] 53.1 DH-D-MEDIA-5 (C201): add `src/harness/internal/media/browser` and `media/browser/tools`: `browser.Service` (`Register`, `Status`, `For`), one tool catalogue, one provider slot, one isolated browser per session, website approval and grant (DH-ADR-33). Remove the `packages.browser-use.` mark in this commit.
- [ ] 53.2 DH-D-MEDIA-6 (C202): add `src/harness/internal/media/computer` and `media/computer/tools`: `computer.Service`, app and window grants, desktop lease, provider profile; no built-in provider (DH-ADR-19). Remove the `packages.computer-use.` mark in this commit.
- [ ] Add the browser conformance suite (`media/browser/conformance`) runnable against any provider, and a fake provider for the gate.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Website grant required per origin -- Given the fake browser provider and a session without grants, When the model navigates to `https://a.example`, Then an approval is requested; after grant, a second navigation to the same origin is not re-asked and `https://b.example` is [proof: in-process; deps: none -- fake provider]
- [ ] Scenario: No provider says what is missing -- Given the computer seam with no provider registered, When a computer tool is called, Then it fails with a message naming the missing provider and the `x.computermcp` entry [proof: in-process; deps: none]
- [ ] Scenario: Fake provider passes conformance -- Given the fake browser provider, When the conformance suite runs, Then every case passes [proof: in-process; deps: none]

## Stage 6.2: CDP Browser Provider

### Implementation Steps
- [ ] Add `docs/harness/libs/chromedp.md` for production use of `chromedp` (R-3); archtest rule 4 limits it to `testkit/browser` and `x/browsercdp`.
- [ ] 53.4 DH-D-XCUA-2 (C204): add `src/harness/internal/x/browsercdp` and `x/browsercdp/launch`: installed stable Chrome over `--remote-debugging-pipe` (never a port), owner-only profile dir, the guard on every top-level request through `fetch`, downloads denied, `Find/Start/Stop/Sweep`; started owned through `world/subprocess`, reported unconfined (DH-ADR-XCUA-2).
- [ ] Add `boot/profile/bundles/x.browser-cdp.yml` (default-off) and its M5-TC-56 golden row.
- [ ] Record the manual checks (drive a signed-in site once; kill the host and see no browser process survive) in `evidence/DH-S-53.md`.
- [ ] Author `DH-E-MEDIA-4` ("A real browser: one catalogue across providers, isolation, and approval on a signed-in origin") as a `//dsh:scenario DH-E-MEDIA-4` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/media_real_browser_scenario_test.go` for 58.9, with its TEC-3 preflight (`browser.Require` on installed Chrome; cleanup asserts no Chrome process survives; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.4.
- [ ] Author `DH-E-XCUA-2` ("`cdp` on real Chrome: a pipe, a private profile, the guard, and no survivor") as a `//dsh:scenario DH-E-XCUA-2` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xcua_cdp_chrome_scenario_test.go` for 58.9, with its TEC-3 preflight (`browser.Require` on installed Chrome; cleanup deletes the private profile and asserts no survivor; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.4.

### Dependencies
- phase-browser-use-computer-use-and-voice/stage-browser-and-computer-use-seams

### Test Scenarios
- [ ] Scenario: Real Chrome passes conformance on Windows -- Given the `windows-latest` browser lane with hosted-image Chrome, When the conformance suite runs against `x/browsercdp`, Then every case passes and no TCP debugging port is listening [proof: service:chromium; deps: hosted-image Chrome as `DSH_BROWSER`, `browser.Require` fails when absent]
- [ ] Scenario: Host kill leaves no Chrome -- Given a session with a CDP browser started, When the host is killed and the sweep runs on restart, Then no Chrome process from that profile remains (`procwait`) [proof: service:chromium; deps: browser-lane Chrome; `dshbin`, `launcher`]
- [ ] Scenario: Downloads denied -- Given a page that triggers a download, When the model clicks it, Then the download is refused and no file appears in the temp profile [proof: service:chromium; deps: browser-lane Chrome; `t.TempDir()` profile]

## Stage 6.3: Browser MCP Swap

### Implementation Steps
- [ ] 53.5 DH-D-XCUA-3 (C205): add `src/harness/internal/x/browsermcp`: Playwright MCP or Chrome DevTools MCP in the same provider slot, one server per session behind a guard proxy.
- [ ] Extend `testkit/stubmcp` with a browser-tool recipe (C241) and add `x.browser-mcp.yml` (default-off).
- [ ] Author `DH-E-XCUA-3` ("A real Node browser server behind the same tools") as a `//dsh:scenario DH-E-XCUA-3` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xcua_node_browser_server_scenario_test.go` for 58.9, with its TEC-3 preflight (`node --version` and the browser server health call on `service:oar-node`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.4.

### Dependencies
- phase-browser-use-computer-use-and-voice/stage-browser-and-computer-use-seams

### Test Scenarios
- [ ] Scenario: Stub browser MCP passes conformance -- Given `stubmcp` with the browser recipe in the slot, When the conformance suite runs, Then every case passes [proof: service:stub-mcp; deps: `stubmcp` started by the test]
- [ ] Scenario: Guard proxy blocks an ungranted origin -- Given the swap provider and no grant for `b.example`, When the server is asked to open it, Then the proxy refuses before the server receives the call [proof: service:stub-mcp; deps: `stubmcp`]

## Stage 6.4: Cua Computer Use Adapter

### Implementation Steps
- [ ] 53.3 DH-D-XCUA-1 (C203): add `src/harness/internal/x/computermcp`: one provider over the operator's computer-use MCP; checks the recipe tools at start; says exactly which tool or permission is missing.
- [ ] Extend `testkit/stubmcp` with a computer-use recipe (C241) and add `x.computermcp.yml` (default-off).
- [ ] Author `DH-E-MEDIA-5` ("A real external computer-use MCP server on a logged-in desktop") as a `//dsh:scenario DH-E-MEDIA-5` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/media_computer_use_mcp_scenario_test.go` for 58.10, with its TEC-3 preflight (`service:computer-use-desktop` lists the recipe tools; macOS-only driver -> `not run (macos-return-stage)`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.4.
- [ ] Author `DH-E-XCUA-1` ("The recipe against a real Cua Driver on a logged-in desktop") as a `//dsh:scenario DH-E-XCUA-1` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xcua_cua_driver_scenario_test.go` for 58.10, with its TEC-3 preflight (`service:computer-use-desktop` Cua Driver handshake; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.4.

### Dependencies
- phase-browser-use-computer-use-and-voice/stage-browser-and-computer-use-seams

### Test Scenarios
- [ ] Scenario: Missing recipe tool named -- Given `stubmcp` with the computer recipe minus `screenshot`, When the provider starts, Then status is `unavailable` with the message naming `screenshot` [proof: service:stub-mcp; deps: `stubmcp`]
- [ ] Scenario: Window grant enforced -- Given a full recipe and a grant for app `Notes` only, When the model clicks in app `Terminal`, Then the call is refused and an approval is offered [proof: service:stub-mcp; deps: `stubmcp`]

## Stage 6.5: Speech Transcription and Dictation

### Implementation Steps
- [ ] Add `internal/testkit/speechstub` (C241) as a command recogniser and a fake remote speech endpoint.
- [ ] 53.6 DH-D-XCUA-4 (C206): add `src/harness/internal/x/speech` with `speech/core` (`Register`, `Catalog`, `Transcribe`, `Select`), `speech/command` (operator recogniser through `world/subprocess`) and `speech/remote` (permit `speech-audio`; a refused permit returns `speech/sharing-off` wrapping the gate's error, before any request, P-18); every `herr.Reason` the package declares, `speech/sharing-off` included (`Denied`), gets an entry in `cli/output/status.go` `codes` in the same PR (P-18, DH-T-CLI-6); no persistence of audio or text; no recogniser is fetched.
- [ ] 53.7 DH-D-XCUA-5 (C207): add `src/harness/internal/x/voiceinput`: the `dsh-voice` island inserts at the caret only if the draft revision matches; it never sends.
- [ ] Add `x.speech.yml` (default-off) and the browser-lane test with Chrome's fake media device flag.
- [ ] Author `DH-E-XCUA-4` ("Dictation with a real browser and a real recognition program, with nothing leaving the machine") as a `//dsh:scenario DH-E-XCUA-4` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xcua_dictation_scenario_test.go` for 58.11, with its TEC-3 preflight (`service:speech-recogniser` transcribes a bundled 1 s clip; cleanup asserts no audio file remains in the home; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.4.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Command recogniser transcribes, nothing kept -- Given `speechstub` as command provider and a temp home, When one recording is transcribed, Then the text is returned and the home contains no audio or transcript file afterwards [proof: service:stub-children; deps: `speechstub`; `service:tempfs` home]
- [ ] Scenario: Remote provider is a sender -- Given the remote provider selected, the fake speech endpoint configured as the `speech-audio` endpoint and `speech-audio` disabled, When transcription is requested, Then the returned error's own `Reason()` is `speech/sharing-off`, `herr.Has(err, sharing.ReasonDisabled)` is true (the gate's error is kept as the cause, P-18), and the fake endpoint recorded zero requests; with the master sharing switch off instead, the same holds with `sharing.ReasonOff` as the cause [proof: service:loopback-http; deps: fake speech endpoint from `speechstub` on a loopback `httptest` server]
- [ ] Scenario: Every speech code has an exit status (P-18) -- Given `x/speech` declaring `speech/sharing-off` and its other `herr.Reason` constants, When `go -C src/harness test ./internal/cli/output -run TestEveryReasonHasAStatus` runs, Then it passes, `output.Known("speech/sharing-off")` is true and `output.Status` of a bare `speech/sharing-off` error is `Denied`, while `output.Status` of the wrapped refusal from the scenario above equals the gate cause's status (`Denied` for `sharing/disabled` and `sharing/off`) [proof: service:repo-files; deps: the lane's checkout provides the `internal/` sources the test parses; lane Go toolchain]
- [ ] Scenario: Stale draft revision not overwritten -- Given a draft at revision 5, When a transcript arrives tagged revision 4, Then the draft is unchanged and nothing is sent [proof: in-process; deps: none]
- [ ] Scenario: Dictation in Chrome -- Given Chrome with the fake media device, When the user dictates and stops, Then the text appears at the caret and the send button was not triggered [proof: service:chromium; deps: hosted-image Chrome, `browser.Require`]

# Phase 7: Worktrees and Code Host Status

## Dependencies
- phase-m5-entry-and-gate-scaffolding
- phase-external-children-client-tools-connectors-and-authored-plugins

## Stage 7.1: Worktree Enter Exit and Owned Cleanup

### Implementation Steps
- [ ] 54.1 DH-D-XFORGE-1 (C208): add `src/harness/internal/x/worktree` with `Create/Enter/Exit/Restore/Of/Pending` and the `worktree.ops` journal; Git runs through `world/subprocess` only (sec. 3.4 rule 1).
- [ ] 54.1 (C208): add `x/worktree/tools` (enter and exit tools on the pipeline, approval for the first enter in a repository).
- [ ] 54.2 DH-D-XFORGE-2 (C208): add `Cleanup` on session archive and delete: removes only clean, unreferenced, harness-owned checkouts and branches; an uncertain crash state is named in `Pending`, never removed (DH-ADR-XFORGE-6..8).
- [ ] Add `x.worktree.yml` (default-off) and its M5-TC-56 row; record the manual check (uncommitted work refused at delete) in `evidence/DH-S-54.md`.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Enter and exit restore the tree -- Given a scratch repository created by `git init` in `t.TempDir()`, When a session enters a worktree, commits, and exits, Then `git worktree list` shows the worktree while entered and the original checkout's `HEAD` and status are unchanged after exit [proof: service:git; deps: lane Git, scratch repo in `t.TempDir()`]
- [ ] Scenario: Dirty worktree not removed -- Given an owned worktree with an uncommitted file, When the session is deleted, Then the worktree and its file remain and `Pending` names it `dirty` [proof: service:git; deps: lane Git, `t.TempDir()`]
- [ ] Scenario: Kill mid-create is repairable -- Given `dshbin` killed by `launcher` between branch creation and checkout, When the host restarts, Then the journal entry is reported `uncertain`, nothing is deleted, and `Restore` completes or removes only the owned branch [proof: service:dsh-process; deps: `dshbin`, `launcher`, lane Git]

## Stage 7.2: Isolated Worktree Child

### Implementation Steps
- [ ] 54.8 DH-D-SUBAGENT-10 (C213, U-K1-3): add the `isolation: worktree` target option to `src/harness/internal/delegate/subagent` and `delegate/subagent/tools`: availability check, branch and path recorded in `subagent/settled`, release through `worktree.ForChild` (C208); never merges.
- [ ] Author `DH-E-SUBAGENT-7` (local and through the Codex child of Stage 5.2) for the 54.7 batch.

### Dependencies
- phase-worktrees-and-code-host-status/stage-worktree-enter-exit-and-owned-cleanup

### Test Scenarios
- [ ] Scenario: Isolated child works on its own branch -- Given a scratch repo and a target with `isolation: worktree`, When the child edits a file and settles, Then `subagent/settled` names a new branch and path, the edit is only on that branch, and the parent's checkout is unchanged [proof: service:git; deps: lane Git, `t.TempDir()`]
- [ ] Scenario: Cancelled isolated child leaves the tree untouched -- Given an isolated child mid-edit, When the parent cancels, Then the user's working tree status equals the before snapshot and the child's worktree is released [proof: service:git; deps: lane Git]
- [ ] Scenario: Isolation unavailable outside Git -- Given a workspace that is not a Git repository, When a target with `isolation: worktree` is delegated, Then it fails `subagent/isolation-unavailable` before starting a child [proof: service:tempfs; deps: `t.TempDir()`]

## Stage 7.3: Forge Registry Providers and Bindings

### Implementation Steps
- [ ] Add `internal/testkit/stubforge` (C241): stand-in `gh` and `glab` executables on a temp `PATH` with scripted JSON, a slow mode and an oversized-output mode.
- [ ] 54.3 DH-D-XFORGE-3 (C209): add `src/harness/internal/x/forge`: `forge.Provider`, `Service.Register/Watch/Resolve/Latest/Refresh`, bounded shared polling only while viewed, `forge.snapshots`.
- [ ] 54.4 DH-D-XFORGE-4 (C210): add `x/forge/github` and `x/forge/gitlab` running the user's `gh`/`glab` through `world/subprocess`; no harness-held token; 30 s and 8 MiB caps (DH-ADR-38).
- [ ] 54.5 DH-D-XFORGE-5 (C211, U-K2-12): add `x/forge/bind`: `forge/binding` events with the evidence call id and the `forge.bindings` fold across resume and fork.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Status read through the stub CLI -- Given `stubforge` `gh` returning one open pull request with checks passing, When `Refresh` runs, Then `Latest` returns that status and no token was read from the environment by the harness [proof: service:stubforge; deps: stub `gh` on a temp `PATH`]
- [ ] Scenario: Output cap enforced -- Given `stubforge` emitting 9 MiB, When `Refresh` runs, Then it fails `forge/output-too-large` and the child is gone (`procwait`) [proof: service:stubforge; deps: stub `glab`]
- [ ] Scenario: Bindings survive resume and fork -- Given a session bound to one change request, When it is resumed and then forked, Then both read the binding from `forge.bindings` with the same evidence call id [proof: service:sqlite-embedded; deps: temp home store]

## Stage 7.4: Forge Status Panel

### Implementation Steps
- [ ] 54.6 DH-D-XFORGE-6 (C212): add `src/harness/internal/x/forge/ui`: server-rendered status cards, bindings and worktree controls beside the conversation; no write route to a code host.
- [ ] Add `x.forge.yml` (default-off), render goldens and the archtest assertion that `x/forge/ui` registers only `GET` routes plus the worktree controls (M5-TC-29).

### Dependencies
- phase-worktrees-and-code-host-status/stage-worktree-enter-exit-and-owned-cleanup
- phase-worktrees-and-code-host-status/stage-forge-registry-providers-and-bindings

### Test Scenarios
- [ ] Scenario: Panel render -- Given a recorded session with one binding and one worktree, When the panel is server-rendered, Then it equals `testdata/forge_panel.golden` [proof: golden; deps: committed render golden]
- [ ] Scenario: No code-host write route -- Given the composed router with `x.forge` on, When the route census runs, Then no route in `x/forge/ui` invokes a provider write and none uses `POST` except the worktree controls [proof: in-process; deps: none]

## Stage 7.5: Worktree and Forge Guarded Rehearsal

### Implementation Steps
- [ ] Author `DH-E-XFORGE-1`, `DH-E-XFORGE-2` (archive, delete, host killed mid-operation), `DH-E-XFORGE-4` (failed attempt from a real browser) and `DH-E-XFORGE-3` as scenario tests with preflights and cleanup.
- [ ] Add the 54.7 batch to `tools/harness-gate/guarded`: before and after `git worktree list` and branch lists per scratch repository; pull and merge requests closed and their branches deleted at the code hosts after the run.
- [ ] Run the 54.7 rehearsal (five scenarios with `DH-E-SUBAGENT-7`) and write the record to `evidence/DH-S-54.md`.

### Dependencies
- phase-worktrees-and-code-host-status/stage-isolated-worktree-child
- phase-worktrees-and-code-host-status/stage-forge-status-panel

### Test Scenarios
- [ ] Scenario: Scratch repos restored -- Given scratch repositories, When `DH-E-XFORGE-1`, `-2`, `-4` and `DH-E-SUBAGENT-7` run, Then the after `git worktree list` and branch lists equal the before lists except for named, unremovable dirty worktrees [proof: service:git; deps: lane Git; Chrome for XFORGE-4 via `service:chromium` preflight `browser.Require`]
- [ ] Scenario: Pull and merge request opened and closed -- Given `service:github-test-repo` and `service:gitlab-test-repo` with signed-in `gh` and `glab`, When `DH-E-XFORGE-3` runs, Then status appears in the panel and after cleanup the request is closed and its branch deleted at each host [proof: service:github-test-repo; deps: provided repos, preflight `gh auth status` and `glab auth status`; missing host -> `dropped (environment unavailable: github-test-repo)`]

# Phase 8: Hooks Review Webhooks Loops OAR and Agent Terminals

## Dependencies
- phase-m5-entry-and-gate-scaffolding
- phase-external-children-client-tools-connectors-and-authored-plugins

## Stage 8.1: Hook Runner and Hook File Dialects

### Implementation Steps
- [ ] Add `internal/testkit/stubhook` (C241): a hook command that records stdin and exits 0, 2, another code, hangs (optionally starting a sleeping child), or floods stdout past the output bound; a missing-path entry exercises start failure.
- [ ] 55.1 DH-D-XHOOKS-1 (C214): add `src/harness/internal/x/hooks`: one process per hook and event through `world/subprocess`, JSON on stdin; exit 0 parse, exit 2 block; any other exit code keeps the protocol's meaning "do not block" (logged, the call proceeds, at every hook point; DH-ADR-XHOOKS-2 (c)); a hook that **could not answer** -- it failed to start, timed out, was killed, or exceeded the output bound -- applies the hook's `onFailure`, which defaults to `deny` at the gating points `UserPromptSubmit` and `PreToolUse` and to log-and-proceed at the non-gating points; only an explicit `onFailure: proceed` lets a gating call continue after such a failure (architecture.md F13); bounded time and output, the timed-out process and its children are killed through `world/subprocess`; confined unless the source says `confine: none` (DH-ADR-31).
- [ ] 55.2 DH-D-XHOOKS-2 (C214): add `x/hooks/dialect` reading existing Claude Code and Codex hook files and firing them at the nine hook points.
- [ ] Add `x.hooks.yml` (default-off); record the manual check (`confine: none` for one source only) with its audit events in `evidence/DH-S-55.md`.
- [ ] Author `DH-E-XHOOKS-1` ("real hook scripts with a real model under the headless profile and `x.hooks`") as a `//dsh:scenario DH-E-XHOOKS-1` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xhooks_hook_scripts_scenario_test.go` for 58.12, with its TEC-3 preflight (`service:model-route-claude-code` one tiny completion; asserts: `PreToolUse` exit 2 denies the marked call, `UserPromptSubmit` context appears in the first model request, `Stop` blocks exactly `maxStopContinuations` times, a sleeping hook times out and the call is denied with neither the hook nor its child running, an untrusted project hook file runs nothing; macOS row `not run (macos-return-stage)`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.5.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Ordinary exit codes mapped -- Given `stubhook` scripted to exit 0 with JSON, 2, and 7 at `PreToolUse` with no `onFailure` set, When a tool call fires each, Then the exit-0 call proceeds with the parsed reply, the exit-2 call is blocked, and the exit-7 call is logged as `do not block` and proceeds (an ordinary non-0/2 exit is not a failure and never consults `onFailure`, DH-ADR-XHOOKS-2 (c)) [proof: service:stub-children; deps: `stubhook` test binary]
- [ ] Scenario: Hook that could not answer denies at PreToolUse -- Given three `PreToolUse` hooks with no `onFailure`: one whose command path does not exist (start failure), one killed by a signal mid-run, and one writing more than the output bound, When a tool call fires each, Then each call is denied naming the hook and its failure (`hooks/start-failed`, `hooks/killed`, `hooks/output-bound`) and the tool never starts [proof: service:stub-children; deps: `stubhook` modes started and killed by the test]
- [ ] Scenario: Hung hook at PreToolUse denies by default -- Given `stubhook` in hang mode (it also starts a sleeping child) at `PreToolUse` with a 2 s limit and no `onFailure`, When a tool call fires it, Then the tool call is denied with `hooks/timeout`, the tool never starts, and neither the hook process nor its child is running afterwards (`procwait`) [proof: service:stub-children; deps: `stubhook`]
- [ ] Scenario: Hung UserPromptSubmit hook denies the prompt -- Given `stubhook` in hang mode at `UserPromptSubmit` with a 2 s limit, When the user submits a prompt, Then the prompt is refused with `hooks/timeout` and no model request is sent [proof: service:stub-children; deps: `stubhook`; scripted model fake records requests]
- [ ] Scenario: Explicit onFailure proceed overrides the default -- Given the same hung `PreToolUse` hook declared with `onFailure: proceed`, When the tool call fires it, Then after the 2 s limit the call proceeds, `hooks/timeout` is logged and the hook process and child are gone [proof: service:stub-children; deps: `stubhook`]
- [ ] Scenario: Confined by default on Linux -- Given the `wsl` lane with `bwrap` and a hook that writes outside the workspace, When it fires without `confine: none`, Then the write fails and is audited [proof: service:stub-children; deps: `stubhook`, `bwrap` on the `wsl` lane; Windows/macOS lanes record `not run (macos-return-stage)` or the documented unconfined report]
- [ ] Scenario: Claude Code hook file fires at nine points -- Given a fixture `.claude/settings.json` declaring one hook per point, When a scripted session runs, Then the recorded stdin events equal `testdata/nine_points.golden` [proof: golden; deps: committed golden; `stubhook`]

## Stage 8.2: Automatic Tool Call Review

### Implementation Steps
- [ ] 55.3 DH-D-XHOOKS-3 (C215): add `src/harness/internal/x/autoreview`: in permission choice `auto`, a model review per tool call; `autoreview/requested` before the call, `autoreview/decided` after; a review failure denies.
- [ ] Add `x.autoreview.yml` (default-off) and its M5-TC-56 row.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Review recorded before the call -- Given the scripted model approving, When a tool call runs in `auto`, Then the log order is `autoreview/requested`, `autoreview/decided{allow}`, then the tool start [proof: in-process; deps: none -- scripted model fake]
- [ ] Scenario: Review failure denies -- Given the review model returning a transport error, When a tool call runs in `auto`, Then the call is denied and the tool never starts [proof: in-process; deps: none]

## Stage 8.3: Webhook Runtime and GitHub Ingress

### Implementation Steps
- [ ] Add `internal/testkit/webhooksender` (C241): signs deliveries with `X-Hub-Signature-256`, can send wrong signatures, duplicates and oversized bodies.
- [ ] 55.4 DH-D-XHOOKS-4 (C216): add `src/harness/internal/x/webhook` (`Dispatch`, `Records`): a verified delivery matched to a rule starts one ordinary session; `webhook.deliveries` dedup for 72 h; 4 active, 60 per hour.
- [ ] 55.5 DH-D-XHOOKS-5 (C217): add `x/webhook/github`: a dedicated listener that serves nothing else; HMAC verified before parsing; bad signature 401; 1 MiB body cap.
- [ ] Add `x.webhook.yml` (default-off); record the manual wrong-signature check.
- [ ] Author `DH-E-XHOOKS-3` ("A real GitHub delivery starts one unattended session") as a `//dsh:scenario DH-E-XHOOKS-3` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xhooks_github_delivery_scenario_test.go` for 58.13, with its TEC-3 preflight (`service:github-delivery-repo` webhook ping answered 2xx; cleanup removes the test webhook; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.5.

### Dependencies
- phase-hooks-review-webhooks-loops-oar-and-agent-terminals/stage-hook-runner-and-hook-file-dialects

### Test Scenarios
- [ ] Scenario: Wrong signature refused before parse -- Given the GitHub listener on loopback, When `webhooksender` posts a malformed JSON body with a wrong signature, Then the reply is 401 and no parse error is logged [proof: service:webhook-sender; deps: `webhooksender` on loopback]
- [ ] Scenario: Duplicate delivery starts one session -- Given a rule matching `push`, When the same delivery id is sent twice, Then exactly one session exists in the temp home and `webhook.deliveries` holds one row [proof: service:sqlite-embedded; deps: temp home store; `webhooksender`]
- [ ] Scenario: Listener serves nothing else -- Given the dedicated listener, When `GET /` and `GET /api/sessions` are requested on its port, Then both return 404 [proof: service:loopback-http; deps: listener on an ephemeral port]

## Stage 8.4: Fresh Agent Loop and OAR Runner

### Implementation Steps
- [ ] Add `internal/testkit/oarstub` (C241): a Node-free stand-in for the OAR bridge that emits a scripted run and can hang.
- [ ] 55.6 DH-D-XHOOKS-6 (C218): add `src/harness/internal/x/ralph`: the `ralph` tool on the subagent seam; 64 rounds, 4 h, one retry; outcomes complete, blocked, budget-limited.
- [ ] 55.7 DH-D-XHOOKS-7 (C219): add `src/harness/internal/x/oar`: a subagent `Runner` driving an operator-installed OAR as an owned child; non-continuable; 1 h cap; reported as running outside the sandbox (DH-ADR-23).
- [ ] Author `DH-E-OAR-1` and `DH-E-XHOOKS-4` for 58.8.
- [ ] Author `DH-E-XHOOKS-2` ("auto review attended and unattended, and a multi-round ralph run") as a `//dsh:scenario DH-E-XHOOKS-2` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xhooks_autoreview_ralph_scenario_test.go` for 58.12: (a) attended in the browser with permission choice `auto`, each tool call has one `autoreview/requested` before and one `autoreview/decided` after it; (b) unattended under the `headless` profile with approval `never`, a call the review rejects ends `autoreview/denied` and a loopback recording server that the denied call targets receives zero requests; (c) a person-requested `ralph` run with `maxRounds: 3` on the two-round task (second step visible only from a file the first writes) ends `complete` or `budget-limited` -- both pass -- and the record holds that outcome, the last report and the rounds started; each round is a fresh child whose first request carries no parent conversation; and a scheduled (non-human) call of `ralph` is denied by the guard. A real model's verdicts and round counts vary: each autoreview verdict is recorded with the model id, and a wrong allow is a finding, not a retry (DH-E-XHOOKS-2 Then). Preflights: `service:model-route-claude-code` (one tiny completion) and `browser.Require` (`service:chromium`); cleanup stops the recording server and asserts no child survives; executed only in Stage 11.5.

### Dependencies
- phase-hooks-review-webhooks-loops-oar-and-agent-terminals/stage-automatic-tool-call-review

### Test Scenarios
- [ ] Scenario: Loop stops at the round budget -- Given a scripted child that never reports complete and a budget of 3 rounds, When `ralph` runs, Then exactly 3 fresh children ran and the outcome is `budget-limited` [proof: in-process; deps: none -- scripted subagent runner]
- [ ] Scenario: OAR child reported unconfined and capped -- Given `oarstub` hanging, When the 1 h cap elapses on the fake clock, Then the child is stopped, the outcome is `failed{timeout}` and the run is reported `outside the sandbox` [proof: service:stub-children; deps: `oarstub`, `testkit/clock`]

## Stage 8.5: Agent Terminal Tools

### Implementation Steps
- [ ] 55.8 DH-D-XHOOKS-8 (C220): add `src/harness/internal/x/termtools`: `terminal_open/send/read/signal/close/list` over the existing terminal service; a person's takeover transfers control; optional `user_terminal_list/read` off by default.
- [ ] Add `x.termtools.yml` (default-off) and the takeover scenario.
- [ ] Author `DH-E-XHOOKS-5` ("a person takes control of an agent terminal in the `web` profile with `x.terminal.tools`") as a `//dsh:scenario DH-E-XHOOKS-5` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xhooks_terminal_person_control_scenario_test.go` for 58.14, with its TEC-3 preflight (replay model provider (no model route) and `browser.Require`; asserts: the person's typed input sets person control, the model's next send fails `terminal/person-control`, read returns the screen, close reports `released`; Linux and Windows; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.5.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Model terminal round-trip -- Given a real pseudo-terminal, When the model opens a terminal, sends `echo hi`, and reads, Then the read contains `hi` and `close` leaves no shell process [proof: service:pty; deps: lane PTY (ConPTY on Windows, `/dev/ptmx` on `wsl`)]
- [ ] Scenario: Takeover transfers control -- Given a model-owned terminal, When a person types into it, Then the terminal is under person control, a following `terminal_send` from the model fails `terminal/person-control`, `terminal_read` still returns the screen, and `terminal_close` reports `released` [proof: service:pty; deps: lane PTY]
- [ ] Scenario: User terminals hidden by default -- Given the default bundle, When the tool catalogue is listed, Then `user_terminal_list` and `user_terminal_read` are absent [proof: in-process; deps: none]

# Phase 9: Inspector Timeline Recall and Chat Import

## Dependencies
- phase-m5-entry-and-gate-scaffolding
- phase-later-framework-pieces-and-small-tools
- phase-senders-uploads-importer-and-updater
- phase-external-children-client-tools-connectors-and-authored-plugins

## Stage 9.1: Inspector and Host Profiles

### Implementation Steps
- [ ] 56.1 DH-D-XINSPECT-1 (C221): add `src/harness/internal/x/inspect`: owner-only component tree (`Snapshot(root, maxNodes)` over the fiber accessors of Stage 2.1) and the outbound HTTP ring (`Recorder.Recent/Get/Clear`); credentials masked before storage.
- [ ] 56.2 DH-D-XINSPECT-2 (C222): add `x/inspect/profile`: CPU, heap, allocs, goroutine, block, mutex and trace on a local host only; 60 s maximum; its own switch.
- [ ] Add `x.inspect.yml` (default-off); record the manual check (every credential masked in the HTTP capture).
- [ ] Author `DH-E-XINSPECT-1` ("In a real browser: tree, masked HTTP capture, a profile, the log and the statistics of a real session") as a `//dsh:scenario DH-E-XINSPECT-1` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xinspect_browser_scenario_test.go` for 58.15, with its TEC-3 preflight (`browser.Require` and `service:tls-proxy` capture probe; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Credentials masked before storage -- Given a recorded request with `Authorization: Bearer abc` and `?api_key=xyz`, When `Recorder.Get` returns it, Then neither `abc` nor `xyz` appears and both are `***` [proof: in-process; deps: none]
- [ ] Scenario: Profile refused on a remote host -- Given a host reached through the remote seam, When a CPU profile is requested, Then it fails `inspect/local-only`; on a local host a 1 s profile returns a non-empty pprof [proof: in-process; deps: none]
- [ ] Scenario: Non-owner cannot inspect -- Given a `share-viewer` or non-owner principal, When the inspector route is requested, Then the reply is 403 [proof: in-process; deps: none -- `httptest`]

## Stage 9.2: Event Reader Step Stats and Trajectory Values

### Implementation Steps
- [ ] 56.3 DH-D-XINSPECT-3 (C223): add the event-by-event reader to `x/inspect` and `src/harness/internal/x/stats` with the `stepStats` projection (`step_stats` rows).
- [ ] 56.4 DH-D-UIWORK-2 (C224): add `src/harness/internal/ui/work/trajectory`: the time and token overview of a session.
- [ ] 56.5 DH-D-UIWORK-3 (C224): add `ui/work/trajectory/values`: a bounded live store of typed tool values (`live`, `evicted`, `not-live`), never durable.

### Dependencies
- phase-inspector-timeline-recall-and-chat-import/stage-inspector-and-host-profiles

### Test Scenarios
- [ ] Scenario: Step stats projection -- Given a recorded session fixture, When the projection is rebuilt into a temp store, Then the `step_stats` rows equal `testdata/step_stats.golden` [proof: golden; deps: committed golden over a temp SQLite store]
- [ ] Scenario: Typed values never durable -- Given a live session with three tool values and a store bound of 2, When the host restarts, Then the oldest was `evicted`, and after restart all are `not-live` and no value is in the home [proof: service:dsh-process; deps: `dshbin`, `launcher`, temp home]
- [ ] Scenario: Overview render -- Given the recorded session, When the trajectory overview is rendered, Then it equals `testdata/trajectory.golden` [proof: golden; deps: committed render golden]

## Stage 9.3: Weighted Task Tree and Timed Reports

### Implementation Steps
- [ ] 56.6 DH-D-XINSPECT-4 (C225): add `src/harness/internal/x/timeline`: the weighted task tree (`timeline/tree` records) and `Service.View/Edit/Export/Import`.
- [ ] 56.7 DH-D-XINSPECT-5 (C225): add timed reports with their own visible switch (off); each report prompt is logged before the model call.
- [ ] Author `DH-E-XINSPECT-2` ("A real model plans with the task tree, survives a host kill, and a timed report is logged before it is sent") as a `//dsh:scenario DH-E-XINSPECT-2` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xinspect_task_tree_kill_scenario_test.go` for 58.15, with its TEC-3 preflight (`service:model-route-claude-code` one tiny completion; kill and restart through `testkit/launcher`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Export then import is lossless across sessions -- Given a temp home (`testkit/temphome`) with session S1 holding a three-level weighted tree, When the tree is exported, imported into a new session S2 and the home is reopened, Then the `timeline/tree` records of S2 read back from the store give a `View` equal to S1's tree and S1's records are unchanged [proof: service:sqlite-embedded; deps: modernc SQLite on a test-created temp home]
- [ ] Scenario: Report prompt committed before the model call -- Given a temp home with reports switched on and a scripted model fake whose handler reads the store when called, When one report interval elapses on the fake clock, Then the durable `timeline/report-request` event is already committed in the store when the model handler runs (flushed before dispatch), and after the call exactly one `timeline/report-attempt` event referencing that request is persisted (x-inspector-timeline.md sec. 6.2, DH-ADR-XINSPECT-5) [proof: service:sqlite-embedded; deps: temp home store; `testkit/clock` fake clock; scripted model fake]
- [ ] Scenario: Task tree survives a host kill -- Given `testkit/dshbin` started by `testkit/launcher` on a test-owned temp home with a two-level tree, When the host is killed and restarted on the same home, Then `timeline/tree` returns the same tree and no report fires twice for one interval [proof: service:dsh-process; deps: `dshbin` + `launcher` on one test-created home]
- [ ] Scenario: Reports off by default -- Given the default bundle and the pure scheduler with a fake clock, When three intervals elapse, Then the scheduler emits no report request [proof: in-process; deps: none -- pure scheduler and fake clock, no store]

## Stage 9.4: Workspace Session Recall

### Implementation Steps
- [ ] 56.8 DH-D-XINSPECT-6 (C226): add `src/harness/internal/x/recall`: five read-only tools over sessions of the same workspace; 100 results, 30 s.
- [ ] Author `DH-E-XINSPECT-3` ("A real model finds earlier work in its own workspace and nothing outside it") as a `//dsh:scenario DH-E-XINSPECT-3` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xinspect_workspace_recall_scenario_test.go` for 58.15, with its TEC-3 preflight (`service:model-route-claude-code` one tiny completion; two scratch workspaces in one temp home; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Recall limited to the workspace -- Given a temp home with sessions in workspaces A and B, When a session in A searches a phrase present in both, Then only A's sessions are returned [proof: service:sqlite-embedded; deps: temp home store]
- [ ] Scenario: Result cap -- Given 150 matching sessions, When recall searches, Then 100 results are returned with `truncated: true` [proof: service:sqlite-embedded; deps: temp home store]

## Stage 9.5: Vendor Chat Export Import

### Implementation Steps
- [ ] 56.9 DH-D-XINSPECT-7 (C227): add `src/harness/internal/x/chatimport`: `Importer.Limits/Plan/Run` over a ZIP or directory `fs.FS`; `imported_from` dedup; 1,000 sessions, 512 MiB total, 256 MiB per entry.
- [ ] Add a synthetic export fixture under `testdata` and the `dsh import chat` command wiring.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Imported sessions match the golden -- Given the synthetic export fixture, When it is imported into a temp home, Then the session rows equal `testdata/chatimport.golden` [proof: golden; deps: committed golden; temp home store]
- [ ] Scenario: Second import adds nothing -- Given the fixture imported once, When it is imported again, Then the session list is unchanged and `Plan` reports every conversation `already-imported` [proof: service:sqlite-embedded; deps: temp home store]
- [ ] Scenario: Oversized entry refused -- Given a ZIP whose entry declares 300 MiB, When `Plan` runs, Then it fails `chatimport/entry-too-large` without reading the entry [proof: service:tempfs; deps: generated ZIP in `t.TempDir()`]

## Stage 9.6: Chat Import Guarded Rehearsal

### Implementation Steps
- [ ] Author `DH-E-XINSPECT-4` (a real export imported twice) with preflight and cleanup.
- [ ] Add the 56.10 batch to `tools/harness-gate/guarded`: the scratch home's session list before and after each import.
- [ ] Run the rehearsal and write the record to `evidence/DH-S-56.md`.

### Dependencies
- phase-inspector-timeline-recall-and-chat-import/stage-vendor-chat-export-import

### Test Scenarios
- [ ] Scenario: Real export imported twice -- Given `service:vendor-chat-export` and a scratch home, When `DH-E-XINSPECT-4` imports it twice, Then the session list after the first import grows by the export's count and after the second is unchanged [proof: service:vendor-chat-export; deps: operator-provided export file, preflight checks the file exists and opens as ZIP; missing -> `dropped (environment unavailable: vendor-chat-export)`]
- [ ] Scenario: Scratch home only -- Given the batch record, When the gate reads it, Then every write path is under the scratch home and the owner's home session list is unchanged [proof: golden; deps: committed batch record shape]

# Phase 10: Live Sharing Translation and Remaining UI

## Dependencies
- phase-m5-entry-and-gate-scaffolding

## Stage 10.1: Read Only Live Session Share

### Implementation Steps
- [ ] 57.1 DH-D-XSHARE-1 (C228): add `src/harness/internal/x/sessionshare`: `Shares.Create/List/Stop/StopAll`, one-use invite (32 random bytes, 15 min), the `share-viewer` principal bound to one session; no relay (DH-ADR-37).
- [ ] 57.2 DH-D-XSHARE-2 (C228): a share is always visible to the owner, ends on time (1 h default, 24 h max, 8 concurrent) and can be stopped; audit in KV `session-share`; live state in memory only.
- [ ] 57.3 DH-D-XSHARE-3 (C228): the viewer page shows the transcript and nothing else; the viewer operation set is exactly {`session.open`, `session.history`, `session.follow`, `session.attachment` (only attachments the shared transcript references), `share.status`} (architecture.md sec. 3.4 rule 6, the same named set as C242 rule 6 of Stage 1.3); export that set as `sessionshare.ViewerRole() access.Role` (name `share-viewer`) and add it to the access fill of `src/harness/internal/testkit/archcheck` (P-2), so the C242 surface reader's rule 6 then requires and checks the row on both lanes.
- [ ] Add the viewer access-check table test over every registered route (M5-TC-42) and record the manual check (each state-changing route refused) in `evidence/DH-S-57.md`.
- [ ] Author `DH-E-XSHARE-1` ("A second person watches a live session and can do nothing else") as a `//dsh:scenario DH-E-XSHARE-1` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xshare_viewer_scenario_test.go` for 58.16, with its TEC-3 preflight (`service:second-machine-browser` loads the host health route; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.
- [ ] Author `DH-E-XSHARE-2` ("A share ends by itself: expiry, restart, and disabling the feature") as a `//dsh:scenario DH-E-XSHARE-2` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xshare_share_ends_scenario_test.go` for 58.16, with its TEC-3 preflight (`service:second-machine-browser`; restart through `testkit/launcher`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Viewer access table -- Given the composed router and a `share-viewer` principal, When every registered route is requested, Then exactly the routes of the named operations `session.open`, `session.history`, `session.follow`, `session.attachment` and `share.status` are allowed (an attachment not referenced by the shared transcript is refused) and every other route returns 403; the table equals `testdata/viewer_access.golden`, which lists that named set [proof: golden; deps: committed golden; `httptest` router]
- [ ] Scenario: Invite used once and expires -- Given an invite, When it is redeemed twice, Then the second fails; an unredeemed invite fails after 15 min on the fake clock [proof: in-process; deps: none]
- [ ] Scenario: Share ends on time -- Given a share of 1 h, When 1 h passes on the fake clock, Then the viewer's stream closes and the audit row records `expired` [proof: service:sqlite-embedded; deps: temp home KV]
- [ ] Scenario: Second browser watches read-only -- Given the browser lane with two Chrome profiles, When the owner shares and the second profile redeems, Then it sees new transcript events and has no composer [proof: service:chromium; deps: hosted-image Chrome, `browser.Require`]

## Stage 10.2: Translation Seam Web Provider and Reasoning View

### Implementation Steps
- [ ] 57.4 DH-D-XMISC-1 (C229, U-K2-13): add `src/harness/internal/x/translate` and `x/translate/model`: `Service.Providers/Lookup/Translate`, provider `Prepare/Send`, `translation/request` logged before `translation/outcome`, the `translations` fold.
- [ ] 57.5 DH-D-XMISC-2 (C230): add `x/translate/web`: one selected paragraph to one chosen endpoint under permit `translation`; never mounted by a shipped layer (DH-ADR-36).
- [ ] 57.6 DH-D-XMISC-3 (C231): add `x/translate/view`: original and translation switch, per-viewer `reasoning.view`, rendered as untrusted text.
- [ ] Author `DH-E-XMISC-1` ("A real model translates reasoning, and the log shows the request before the outcome") as a `//dsh:scenario DH-E-XMISC-1` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xmisc_translate_reasoning_scenario_test.go` for 58.17, with its TEC-3 preflight (`service:model-route-claude-code` one tiny completion; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.
- [ ] Author `DH-E-XMISC-2` ("Web translation sends nothing until chosen, sends one paragraph when chosen, and stops at the off-switch") as a `//dsh:scenario DH-E-XMISC-2` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xmisc_web_translation_scenario_test.go` for 58.17, with its TEC-3 preflight (`service:web-translation-endpoints` one probe each and `service:tls-proxy`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Request committed before dispatch, outcome persisted -- Given a test-created temp home and the model provider with a scripted model whose handler reads the store when called, When a paragraph is translated and the home is reopened, Then `translation/request` was already committed when the provider dispatched, `translation/outcome` follows it in the log, and the `translations` fold rebuilt from the store holds the result [proof: service:sqlite-embedded; deps: modernc SQLite on `testkit/temphome`; scripted model fake]
- [ ] Scenario: Web provider not in a shipped layer -- Given every shipped bundle, When the composition census runs, Then `x/translate/web` is mounted by none [proof: in-process; deps: none]
- [ ] Scenario: Web provider sends one paragraph -- Given a fake translation endpoint and the permit on, When the user translates one paragraph, Then the endpoint received exactly one request whose body is that paragraph; with the permit off it received none [proof: service:loopback-http; deps: fake translation endpoint]
- [ ] Scenario: Translation rendered as text -- Given a translation containing `<script>`, When the reasoning view renders it, Then the output escapes it [proof: golden; deps: committed render golden]

## Stage 10.3: Whole Conversation Titles Feature Guide and Optional Bundles

### Implementation Steps
- [ ] 57.7 DH-D-XMISC-4 (C232): add `src/harness/internal/session/title/allprompts`: `title.Provider` `all-prompts`; `session/title` appended only when the normalised title changes.
- [ ] 57.8 DH-D-XMISC-5 (C233): add `src/harness/internal/x/featureguide`: skill provider `optional-features` from `plugins.Manager.List`; no enable tool.
- [ ] 57.9 DH-D-XMISC-6 (C234): add two default-off bundles to `src/harness/internal/boot/profile/bundles` (translation, feature guide) without the web provider; add their M5-TC-56 rows.
- [ ] Author `DH-E-XMISC-3` ("A real model keeps a fitting title and replaces one the conversation has outgrown") as a `//dsh:scenario DH-E-XMISC-3` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xmisc_titles_scenario_test.go` for 58.17, with its TEC-3 preflight (`service:model-route-claude-code` one tiny completion; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.
- [ ] Author `DH-E-XMISC-4` ("The model points to an optional feature, and only the owner can switch it on") as a `//dsh:scenario DH-E-XMISC-4` test under `//go:build scenario` in `src/harness/internal/testkit/scenarios/xmisc_feature_guide_scenario_test.go` for 58.17, with its TEC-3 preflight (`service:model-route-claude-code` one tiny completion and `browser.Require`; a failing preflight records `fail (preflight: ...)` or, under D-M5-5, `dropped`) and its cleanup; it is executed only in Stage 11.6.

### Dependencies
- phase-live-sharing-translation-and-remaining-ui/stage-translation-seam-web-provider-and-reasoning-view

### Test Scenarios
- [ ] Scenario: Title event only on change -- Given three prompts whose normalised title stays the same after the second, When titles are computed, Then exactly two `session/title` events exist [proof: in-process; deps: none]
- [ ] Scenario: Feature guide cannot enable -- Given the feature guide on, When the tool catalogue is listed, Then no tool enables a plugin and the skill text names `dsh plugin enable` [proof: in-process; deps: none]
- [ ] Scenario: Stock installation sends nothing -- Given the stock bundle set with the egress census, When a scripted session runs, Then no request reaches the fake translation endpoint [proof: service:loopback-http; deps: fake translation endpoint as a canary]

## Stage 10.4: Image Viewer File Drag Restart Preview and Six Languages

### Implementation Steps
- [ ] 57.10 DH-D-UICHAT-9 (C235): extend `src/harness/internal/ui/chat` with the image lightbox on the A19 byte routes, plus download, copy and drag-out of files.
- [ ] 57.11 DH-D-UISET-10 (C236): extend `src/harness/internal/ui/settingspage` with `POST /settings/{entry}/preview` then `/apply` at the preview revision; unknown keys rejected; `ui/settings` offers the first written restart card through `settingspage.Offer`: entry `subagent.manager` with `config.maxActive`, `config.maxDepth`, `config.maxStartsPerTree` and `config.noticeMaxBytes`, each `Restart: true` (P-20); any field no offered card marks `Restart` is refused; the preview dialog lists the directly changed entries closed over their dependents (entries whose `cordis.Component.Inject()` or `PreviewEntry.Inject` names a service in a listed entry's `catalog.Item.Provides` *and* resolve that service to the same realm, with `Isolate` inherited down groups and `true` meaning a private per-entry realm, transitively), computed in `ui/settingspage` from the candidate `Report.Tree` with no `src/go` change (P-20).
- [ ] 57.12 DH-D-UICORE-10 (C237): add `Catalog.Register/Languages/Text/Match` to `src/harness/internal/ui/msg` and the six further catalogues; English and Chinese stay mandatory per namespace.
- [ ] Add `src/harness/test/e2e/harness-DSH-M5/viewer_and_preview.feature` for the browser lane (M5-TC-45).
- [ ] M5-TC-46: add `src/harness/internal/ui/msg/catalogue_keys_test.go` that, for each of the eight catalogues under `ui/msg/catalogue/` (`en.json`, `zh.json` and the six added by 57.12), renders the sorted key set per namespace and compares it through `internal/testkit/golden` with committed snapshots `ui/msg/testdata/keys/<lang>.golden`; the `en` and `zh` snapshots must list every namespace; regenerated only with `-update` in the same reviewed commit.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Subagent bounds preview names what restarts (P-20) -- Given a temp home with `subagent.manager`, `tool.subagent` and `subagent.tools` composed and the `subagent.manager` card offered, plus a load-counting probe entry that injects `subagent.Key`, When `POST /settings/subagent.manager/preview` sets `config.maxActive` to 4 and then `/apply` is posted at the previewed revision, Then the preview dialog lists exactly `subagent.manager`, `tool.subagent`, `subagent.tools` and the probe entry (the changed entry and every entry that injects `subagent.Key`) and leaves the layer file byte-identical; after apply the layer file holds `maxActive: 4`, the `loader.ReloadNotice` has `Restarted` equal to `[subagent.manager]` (direct changes only), and the probe component, composed by the test with `cordis.WithInject(subagent.Key.Name())`, counted one unload and one new load, so every entry the dialog announced was restarted and none it omitted was [proof: service:tempfs; deps: temp home layer file, the composed config service and the load-counting probe component built by the test]
- [ ] Scenario: Restart preview stays inside the edited manager's realm (P-20) -- Given a temp home whose tree holds a root `subagent.manager` with a load-counting probe P1 injecting `subagent.Key`, and a group `iso` with `isolate: {subagent.manager: true}` that holds a second `subagent.manager` entry and a nested group `iso.inner` (no `isolate` of its own) holding probe P2 injecting `subagent.Key`, When `POST /settings/subagent.manager/preview` sets the root manager's `config.maxActive` to 4 and `/apply` is posted at the previewed revision, Then the dialog lists the root `subagent.manager`, its `tool.subagent` and `subagent.tools` and P1, and lists neither the isolated manager nor P2 (P2 inherits `iso`'s private realm); after apply P1 counted one unload and one new load and P2 and the isolated manager counted none; and the mirrored edit of the isolated manager announces and reloads it and P2 only [proof: service:tempfs; deps: temp home layer file, the composed config service and the two load-counting probe components built by the test]
- [ ] Scenario: Restart routes refuse a field no card offers (P-20) -- Given the offered `subagent.manager` card, When a preview posts `config.maxActive` for entry `shell.bash`, or a field of `subagent.manager` the card does not offer, Then each is refused, nothing is composed and the layer file is unchanged [proof: service:tempfs; deps: temp home layer file]
- [ ] Scenario: Apply refused at a stale revision -- Given a preview taken at revision 3, When the settings change to revision 4 and `/apply` is posted with revision 3, Then it fails 409 and the file is unchanged [proof: service:tempfs; deps: temp home settings file]
- [ ] Scenario: Catalogue key coverage per namespace matches the committed snapshots -- Given the eight committed catalogue files and the committed `ui/msg/testdata/keys/<lang>.golden` snapshots, When `catalogue_keys_test.go` renders each catalogue's per-namespace key set, Then each rendering equals its snapshot byte for byte, and the `en` and `zh` snapshots contain every namespace that any catalogue declares; a catalogue missing a mandatory `en`/`zh` key fails [proof: golden; deps: committed catalogue JSON and key snapshots via `internal/testkit/golden`]
- [ ] Scenario: Language matching falls back -- Given a `Catalog` built in memory with `en`, `zh` and `pt`, When `Match("pt-BR")`, `Match("zh-TW")` and `Match("xx")` run, Then they return `pt`, `zh` and `en` [proof: in-process; deps: none -- pure matcher]
- [ ] Scenario: Image opens and file drags out in Chrome -- Given the browser lane and a transcript with one image and one file, When the user clicks the image and drags the file, Then the lightbox shows the image and the drag carries the byte route URL [proof: service:chromium; deps: hosted-image Chrome, `browser.Require`]

# Phase 11: Counted Guarded Runs and Real Environment Acceptance

## Dependencies
- phase-later-framework-pieces-and-small-tools
- phase-senders-uploads-importer-and-updater
- phase-cloud-platform-model-credentials
- phase-external-children-client-tools-connectors-and-authored-plugins
- phase-browser-use-computer-use-and-voice
- phase-worktrees-and-code-host-status
- phase-hooks-review-webhooks-loops-oar-and-agent-terminals
- phase-inspector-timeline-recall-and-chat-import
- phase-live-sharing-translation-and-remaining-ui

> **Two-level entry (D-M5-1, impl.md DH-S-58 entry).** Stage 11.1 is admitted when DH-S-48 has a closed `ClosureRecord` **and** each build stage DH-S-49..DH-S-57 passes its own entry: `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-<n>` exits 0 for every n in 49..57. Stage 11.1 is the stage that produces the counted guarded batches, so it cannot wait on the full DH-S-58 entry. Stages 11.2..11.7 additionally require `... entry --story harness:DSH-M5 --stage DH-S-58` to exit 0: S49..S57 built, every counted batch of Stage 11.1 complete (tech-spec M5-I-12), and DH-S-48 closed. Until then those stages stay unticked; before DH-S-48 closes, the rehearsals of Phases 3, 5, 7 and 9 are the only guarded runs allowed.

## Stage 11.1: Counted Guarded Batch Reruns

### Implementation Steps
- [ ] Admit the stage: record in `evidence/DH-S-58.md` the output of `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-<n>` for n = 49..57 (each exits 0 once DH-S-48 is closed and that stage's own entry holds); do not run the DH-S-58 entry here.
- [ ] Before each batch, run `GOWORK=off go -C tools/harness-gate run . require --stage DH-S-<n>` for n = 50, 52, 54, 56 and confirm the authoring check of Stage 1.2 reports every indexed id of that batch with a `//dsh:scenario` test.
- [ ] Re-run batch 50.9 as `run kind: counted` from `tools/harness-gate/guarded` with `inputs/guarded-dh-s-50.env`; record per scenario the outcome, external versions, account class and cleanup proof in `evidence/DH-S-50.md`; `DH-E-STORE-4` stays `open (credential policy)` (D-M5-3).
- [ ] Re-run batch 52.14 as counted with `inputs/guarded-dh-s-52.env`; strike H-16, H-17, H-18 in `evidence/DH-S-52.md` when all four rows are `passed`.
- [ ] Re-run batch 54.7 as counted with `inputs/guarded-dh-s-54.env`; record the before and after worktree and branch lists and the closed requests.
- [ ] Re-run batch 56.10 as counted with `inputs/guarded-dh-s-56.env`; record the session lists.
- [ ] Write the `ClosureRecord` of each build stage DH-S-49..DH-S-57 once its steps are built and its batch (if any) is counted, checked by `GOWORK=off go -C tools/harness-gate run . ready --story harness:DSH-M5 --stage DH-S-<n> --built` and then `... close --story harness:DSH-M5 --stage DH-S-<n> --built`; strike H-15 and H-20 in `evidence/DH-S-50.md`.

### Dependencies
- phase-senders-uploads-importer-and-updater/stage-upload-import-and-update-guarded-rehearsal
- phase-external-children-client-tools-connectors-and-authored-plugins/stage-plugin-and-connector-guarded-rehearsal
- phase-worktrees-and-code-host-status/stage-worktree-and-forge-guarded-rehearsal
- phase-inspector-timeline-recall-and-chat-import/stage-chat-import-guarded-rehearsal

### Test Scenarios
- [ ] Scenario: Counted batches complete -- Given the committed `evidence/DH-S-50.md`, `-52`, `-54`, `-56` records, When `GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5` and then `... entry --story harness:DSH-M5 --stage DH-S-58` evaluate the guarded rule, Then `records` exits 0, the DH-S-58 entry exits 0, and each batch reads `counted` with 5, 4, 5 and 1 rows, every row `passed` or an allowed excluded outcome with its reason [proof: service:repo-files; deps: lane checkout of the committed records, read-only]
- [ ] Scenario: Held-open register empty -- Given the committed DH-S-50 and DH-S-52 records, When the obligations check runs, Then H-15..H-20 are each struck or withdrawn and the register is empty [proof: service:repo-files; deps: lane checkout]
- [ ] Scenario: Cleanup proven per batch -- Given each counted record, When the evidence lint runs, Then every batch has before and after listings that match the cleanup rule and no record contains a secret shape [proof: golden; deps: committed records checked against the evidence template]

## Stage 11.2: Cloud Sender and Workspace Handoff Acceptance

### Implementation Steps
- [ ] Admit the stage: `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58` exits 0 (S49..S57 built, every counted batch of Stage 11.1 complete, DH-S-48 closed); record its output in `evidence/DH-S-58.md` before the first run of this stage.
- [ ] 58.1: record `DH-E-LLM-7`, `DH-E-LLM-8`, `DH-E-LLM-9` as `open (credential policy)` (D-M5-3, M5-TC-47) in the `## Scenarios` section of `evidence/DH-S-58.md` only; the ledger rows of `docs/harness/trace/ledger.jsonl` stay immutable and unwritten (tech-spec M5-C-13, M5-I-13); keep `llm.bedrock`, `llm.vertex`, `llm.azure-entra` disabled in the enabling table with that reason.
- [ ] 58.2: run `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5`, `DH-E-ELECTRONUPDATER-1` against `service:recording-collector`, `service:tls-proxy`, `service:vendor-upload-endpoint` and `service:published-release` (test-key release only, D-M5-6); write per-scenario evidence to `evidence/DH-S-58.md`.
- [ ] 58.3: run `DH-E-HOST-5`, `DH-E-UISIDE-4`, `DH-E-UICHAT-6` with `service:chromium` and `service:host-desktop-apps`.
- [ ] 58.18: run `DH-E-HOST-10` (at the machine and from `service:second-machine-browser`) and `DH-E-HOST-12` (analytics sends exactly the declared catalog through `service:tls-proxy`).

### Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-counted-guarded-batch-reruns

### Test Scenarios
- [ ] Scenario: Consented upload reaches the endpoint once -- Given `service:vendor-upload-endpoint` and `service:tls-proxy` capturing, When `DH-E-HUMAN-5` runs, Then the capture holds no upload before consent and exactly one after [proof: service:vendor-upload-endpoint; deps: provided endpoint, preflight is one authenticated probe; failing preflight -> `fail (preflight: vendor-upload-endpoint)`]
- [ ] Scenario: Update check against the test-key release -- Given `service:published-release` signed with the test key, When `DH-E-ELECTRONUPDATER-1` runs on windows and linux, Then the check reports the release, the macOS row reads `not run (macos-return-stage)`, and public builds still report "no update source" [proof: service:published-release; deps: test-key release feed, preflight fetches `update.json` and verifies its signature]
- [ ] Scenario: Analytics sends exactly the catalog -- Given `service:tls-proxy` and `service:recording-collector`, When `DH-E-HOST-12` runs with analytics on, Then the set of captured event names equals the declared catalog [proof: service:recording-collector; deps: provided collector and proxy, preflight posts one probe event]
- [ ] Scenario: Cloud rows open, not passed -- Given the DH-S-58 record, When the C238 checker reads 58.1, Then LLM-7, -8, -9 are `open (credential policy)`, removed from the exit set, and the three providers are disabled in the enabling table [proof: service:repo-files; deps: lane checkout of the committed record]

## Stage 11.3: Runtime Connector and Workflow Acceptance

### Implementation Steps
- [ ] Admit the stage: `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58` exits 0 (S49..S57 built, every counted batch of Stage 11.1 complete, DH-S-48 closed); record its output in `evidence/DH-S-58.md` before the first run of this stage.
- [ ] 58.4: run `DH-E-CONNECT-2` (`service:mcp-confined`) and `DH-E-CONNECT-4` (`service:language-servers`).
- [ ] 58.5: run `DH-E-PTC-6` and `DH-E-UIWORK-2` (two Chrome tabs) on `service:model-route-claude-code`.
- [ ] 58.6: run `DH-E-PYSDK-4` on `service:python-runtime` (D-M5-4).
- [ ] 58.7: run `DH-E-SUBAGENT-4`, `DH-E-SUBAGENT-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1` with `service:acp-agent`, `service:claude-code`, `service:codex`; record each runtime's version.
- [ ] 58.8: run `DH-E-OAR-1` and `DH-E-XHOOKS-4` on `service:oar-node`; write all records to `evidence/DH-S-58.md` (M5-TC-49).

### Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-counted-guarded-batch-reruns

### Test Scenarios
- [ ] Scenario: Background workflow stopped from the page -- Given `service:chromium` and `service:model-route-claude-code`, When `DH-E-PTC-6` and `DH-E-UIWORK-2` run, Then the job appears in the second tab, is stopped there, and a later call with its token is refused [proof: service:chromium; deps: Chrome preflight `browser.Require`; route preflight one tiny completion]
- [ ] Scenario: Installed runtimes as children -- Given `service:claude-code` and `service:codex` signed in, When `DH-E-CLAUDEAGENTSDK-1` and `DH-E-CODEX-1` run, Then each child's usage is settled into the root and no child process survives [proof: service:claude-code; deps: provided installs, preflight `claude --version` and `codex --version`; unobtainable -> `dropped (environment unavailable: codex)` with the preflight record]
- [ ] Scenario: Python tool through a real runtime -- Given `service:python-runtime` with the SDK installed from the checkout, When `DH-E-PYSDK-4` runs, Then the model's call reaches the Python function and its return value appears in the transcript [proof: service:python-runtime; deps: preflight `python -c "import dsh"`]
- [ ] Scenario: OAR run reported outside the sandbox -- Given `service:oar-node`, When `DH-E-OAR-1` runs, Then the transcript and log say the child ran outside the sandbox and the 1 h cap is in its spec [proof: service:oar-node; deps: provided Node and OAR, preflight `node --version` and the OAR bridge health call]

## Stage 11.4: Desktop Automation Acceptance

### Implementation Steps
- [ ] Admit the stage: `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58` exits 0 (S49..S57 built, every counted batch of Stage 11.1 complete, DH-S-48 closed); record its output in `evidence/DH-S-58.md` before the first run of this stage.
- [ ] 58.9: run `DH-E-MEDIA-4`, `DH-E-XCUA-2` (installed Chrome) and `DH-E-XCUA-3` (Node browser server on `service:oar-node`).
- [ ] 58.10: run `DH-E-MEDIA-5` and `DH-E-XCUA-1` on `service:computer-use-desktop`; a macOS-only driver is `not run (macos-return-stage)` (D-M5-2).
- [ ] 58.11: run `DH-E-XCUA-4` on `service:speech-recogniser`; record the process list after each run in `evidence/DH-S-58.md` (M5-TC-50).

### Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-counted-guarded-batch-reruns

### Test Scenarios
- [ ] Scenario: Browser use with nothing but dsh and Chrome -- Given `service:chromium`, When `DH-E-XCUA-2` runs, Then the website grant is asked once per origin, the task completes, and no Chrome process survives the session [proof: service:chromium; deps: installed Chrome, preflight `browser.Require`]
- [ ] Scenario: Computer use on a logged-in desktop -- Given `service:computer-use-desktop` with the operator's MCP provider, When `DH-E-XCUA-1` runs, Then the window grant is asked and the action happens in the granted app only [proof: service:computer-use-desktop; deps: provided desktop, preflight lists the recipe tools; missing -> `dropped (environment unavailable: computer-use-desktop)`]
- [ ] Scenario: Dictation with a real recogniser -- Given `service:speech-recogniser`, When `DH-E-XCUA-4` runs, Then the text is inserted at the caret, nothing is sent, and no audio file remains in the home [proof: service:speech-recogniser; deps: provided recogniser, preflight transcribes a bundled 1 s clip]

## Stage 11.5: Hook Delivery and Terminal Acceptance

### Implementation Steps
- [ ] Admit the stage: `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58` exits 0 (S49..S57 built, every counted batch of Stage 11.1 complete, DH-S-48 closed); record its output in `evidence/DH-S-58.md` before the first run of this stage.
- [ ] 58.12: run `DH-E-XHOOKS-1` (real hook scripts, a real model on `service:model-route-claude-code`, the `headless` profile with `x.hooks`; Windows and Linux, macOS `not run (macos-return-stage)`) and `DH-E-XHOOKS-2` (auto review attended in the browser and unattended headless with approval `never`, plus a `ralph` run with `maxRounds: 3`) on `service:model-route-claude-code` and `service:chromium`, with a loopback recording server started by the scenario.
- [ ] 58.13: run `DH-E-XHOOKS-3` with `service:github-delivery-repo` sending a real signed delivery to the dedicated listener.
- [ ] 58.14: run `DH-E-XHOOKS-5` with the replay model provider (no model route) in the `web` profile with `x.terminal.tools` on `service:chromium`, on Linux and Windows; write records to `evidence/DH-S-58.md` (M5-TC-51).

### Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-counted-guarded-batch-reruns

### Test Scenarios
- [ ] Scenario: Real GitHub delivery starts one session -- Given `service:github-delivery-repo` with the webhook secret, When a push is made and redelivered, Then exactly one session starts and the redelivery is recorded as a duplicate [proof: service:github-delivery-repo; deps: provided repo, preflight pings the webhook and checks a 2xx]
- [ ] Scenario: Real hook scripts gate a real model -- Given `service:model-route-claude-code` and the `headless` profile with `x.hooks` and trusted hook scripts, When `DH-E-XHOOKS-1` runs, Then the `PreToolUse` exit-2 hook denies the marked call, the `UserPromptSubmit` context appears in the first model request, `Stop` blocks exactly `maxStopContinuations` times, the sleeping hook times out and its call is denied with neither the hook nor its child still running, and the untrusted project hook file runs nothing; the macOS row reads `not run (macos-return-stage)` [proof: service:model-route-claude-code; deps: route preflight one tiny completion; hook scripts created by the scenario in a scratch home]
- [ ] Scenario: Auto review attended and unattended, and a multi-round loop -- Given `service:model-route-claude-code`, `service:chromium` and a loopback recording server, When `DH-E-XHOOKS-2` runs, Then (a) attended in `auto`, every tool call has exactly one `autoreview/requested` before and one `autoreview/decided` after it; (b) unattended headless with approval `never`, the rejected call ends `autoreview/denied` and the recording server received zero requests; (c) the person-requested `ralph` run with `maxRounds: 3` ends `complete` or `budget-limited` (either passes) and `evidence/DH-S-58.md` records that outcome, the last report and the rounds started; each round is a fresh child whose first request carries no parent conversation; and a scheduled non-human `ralph` call is denied by the guard; any other outcome, a round that inherits parent conversation, or an allowed non-human call fails the scenario [proof: service:model-route-claude-code; deps: route preflight one tiny completion; Chrome `browser.Require`; recording server started and stopped by the scenario]
- [ ] Scenario: Person takes control of an agent terminal -- Given the replay model provider, the `web` profile with `x.terminal.tools` and Chrome on Linux and Windows, When `DH-E-XHOOKS-5` runs, Then the person's typed input sets person control, the model's next send fails `terminal/person-control`, read returns the screen and close reports `released` [proof: service:chromium; deps: hosted or installed Chrome, `browser.Require`; replay provider needs no model route]

## Stage 11.6: Inspector Share Translation and Small Tool Acceptance

### Implementation Steps
- [ ] Admit the stage: `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58` exits 0 (S49..S57 built, every counted batch of Stage 11.1 complete, DH-S-48 closed); record its output in `evidence/DH-S-58.md` before the first run of this stage.
- [ ] 58.15: run `DH-E-XINSPECT-1`, `DH-E-XINSPECT-2`, `DH-E-XINSPECT-3` with `service:chromium` and `service:tls-proxy`.
- [ ] 58.16: run `DH-E-XSHARE-1` and `DH-E-XSHARE-2` with `service:second-machine-browser`.
- [ ] 58.17: run `DH-E-XMISC-1` to `DH-E-XMISC-4`; `DH-E-XMISC-2` uses `service:web-translation-endpoints` (unreachable -> provider `unavailable`, its steps `dropped`, D-M5-5).
- [ ] 58.19: run `DH-E-CONTEXT-6` (`service:tmux`) and `DH-E-MEDIA-6` (`service:libreoffice`); record `DH-E-CONNECT-8` `open (credential policy)` (D-M5-3); write records to `evidence/DH-S-58.md` (M5-TC-52).

### Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-counted-guarded-batch-reruns

### Test Scenarios
- [ ] Scenario: Second person watches read-only -- Given `service:second-machine-browser`, When `DH-E-XSHARE-1` runs, Then the viewer sees the transcript live and each state-changing action is refused [proof: service:second-machine-browser; deps: provided second machine, preflight loads the host's health route from it]
- [ ] Scenario: Web translation sends one paragraph -- Given `service:web-translation-endpoints` and `service:tls-proxy`, When `DH-E-XMISC-2` runs, Then the proxy captured exactly one request to the chosen endpoint carrying the one selected paragraph [proof: service:web-translation-endpoints; deps: provided endpoints, preflight one probe each; unreachable -> `dropped (environment unavailable: web-translation-endpoints)`]
- [ ] Scenario: Worksheet range image through LibreOffice -- Given `service:libreoffice`, When `DH-E-MEDIA-6` runs, Then the returned image has the range's pixel size and no `soffice` process remains [proof: service:libreoffice; deps: provided install, preflight `soffice --version`]
- [ ] Scenario: Terminal location in a tmux pane -- Given `service:tmux` on the `wsl` lane, When `DH-E-CONTEXT-6` runs, Then the reported location names the pane id [proof: service:tmux; deps: provided tmux, preflight `tmux -V`; windows row `not run` per the register platform]

## Stage 11.7: Later Scope Acceptance Closure and M5 Enabling Table

### Implementation Steps
- [ ] C238: add `tools/harness-gate/closure/dhs58.go` and `dhs58_test.go`, called from the existing `ready`/`close` path for `--story harness:DSH-M5 --stage DH-S-58` (no new subcommand): the DH-S-58 record holds exactly the 46 scenarios of the acceptance index, each with outcome, external versions, account class and a preflight link where required; the exit set excludes only allowed outcomes.
- [ ] Fill `evidence/enabling-table.md` from the DH-S-58 and guarded records: a feature is enabled only on a platform where its scenarios `passed`; every excluded row keeps its feature `disabled` with the reason (M5-DOD-5).
- [ ] Write the DH-S-58 `ClosureRecord` and check it with `GOWORK=off go -C tools/harness-gate run . close --story harness:DSH-M5 --stage DH-S-58` (the `dhs58.go` rules run inside the existing `close` path); tick impl.md 58.1..58.19 only for steps whose scenarios are recorded.

### Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-cloud-sender-and-workspace-handoff-acceptance
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-runtime-connector-and-workflow-acceptance
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-desktop-automation-acceptance
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-hook-delivery-and-terminal-acceptance
- phase-counted-guarded-runs-and-real-environment-acceptance/stage-inspector-share-translation-and-small-tool-acceptance

### Test Scenarios
- [ ] Scenario: DH-S-58 shape check -- Given in-memory DH-S-58 records with 45 scenarios, one with a `dropped` outcome lacking a preflight link, and one `DH-E-XCUA-1 open (credential policy)`, When `dhs58` validation runs, Then it reports the missing scenario, the missing preflight and the disallowed open outcome [proof: in-process; deps: none -- records built in the test]
- [ ] Scenario: Committed DH-S-58 record closes -- Given the committed `evidence/DH-S-58.md` and acceptance index, When `GOWORK=off go -C tools/harness-gate run . ready --story harness:DSH-M5 --stage DH-S-58` and then `... close --story harness:DSH-M5 --stage DH-S-58` run, Then both exit 0 and the record lists 46 scenarios with their outcomes [proof: service:repo-files; deps: lane checkout, read-only]
- [ ] Scenario: Enabling table agrees with outcomes -- Given the committed enabling table and DH-S-58 record, When the cross-check runs, Then no feature is `enabled` on a platform where any of its scenarios is not `passed` [proof: golden; deps: committed markdown table and record]

# Phase 12: Known Limits and Milestone M5

## Dependencies
- phase-counted-guarded-runs-and-real-environment-acceptance

## Stage 12.1: Known Limits Tooling for the K2 Set

### Implementation Steps
- [ ] C240: generalise `tools/harness-trace/limits.go` from the fixed `s47Stage` to a pure selector `limitSet(ledgerRows, stage)` and a per-stage `limitArea` table; add the fourteen DH-S-59 areas (59.1..59.14) with their area specifications and the evidence link `../../stories/harness-DSH-M5/evidence/DH-S-59.md`.
- [ ] C240: read `trace/fragments/K2.jsonl` alongside `trace/ledger.jsonl` for the DH-S-59 set (D-7-style additions by id), keeping the DH-S-47 output byte-identical.
- [ ] C240: add the `-site <dir>` option to `harness-trace limits -check` and the pure matcher `missingUnits(set, pages map[string]string)` that reports every unit id without an anchor in the built HTML.
- [ ] Confirm every `limitPlanned` entry has been removed by its creating step (Stages 2.4, 3.5, 3.1, 5.1, 5.2, 5.4, 5.5, 6.1); `TestPlannedFeaturesAreNotShipped` passes with an empty list.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Selector counts -- Given in-memory ledger rows with 56 platform-limit and 148 scope-boundary rows at `DH-S-59` plus unrelated rows, When `limitSet(rows, "DH-S-59")` runs, Then it returns 204 rows split 56 and 148 and none of the unrelated rows [proof: in-process; deps: none]
- [ ] Scenario: Anchor matcher -- Given a set of three unit ids and in-memory pages where one id lacks an anchor, When `missingUnits` runs, Then it returns exactly that id [proof: in-process; deps: none]
- [ ] Scenario: DH-S-47 pages unchanged -- Given the committed `docs/harness/limits/` pages of DH-S-47, When the generator runs for DH-S-47 into a temp root, Then the output is byte-identical to the committed pages [proof: golden; deps: committed pages; `service:tempfs` output root]
- [ ] Scenario: K2 set from the real ledger -- Given the checkout's `docs/harness/trace/ledger.jsonl` and `trace/fragments/K2.jsonl`, When `loadPublicationSet` builds the DH-S-59 set from the checkout (the `-repo <checkout>` path of `harness-trace limits`), Then it holds 204 unit ids [proof: service:repo-files; deps: lane checkout, read-only]

## Stage 12.2: Host Area Known Limit Pages

### Implementation Steps
- [ ] 59.1: generate and review the utilities and test support page (`areas/util-test-support.md` rows); add the hand-tail decision text and the product surface test where one exists (for example the proxy auto-configuration address is reported, never evaluated).
- [ ] 59.2: boot, extensions and web application page (`areas/boot.md`, `areas/extensions.md`, `areas/app-web.md`).
- [ ] 59.3: bundles and presets page (`areas/bundle-preset.md`).
- [ ] 59.4: HTTP interface page (`areas/api.md`).
- [ ] 59.5: SDK and ACP page (`areas/sdk-acp-typert.md`); record one observed limit per step as `manual` in `evidence/DH-S-59.md`.

### Dependencies
- phase-known-limits-and-milestone-m5/stage-known-limits-tooling-for-the-k2-set

### Test Scenarios
- [ ] Scenario: Host pages match the set -- Given the committed host-area pages, When `harness-trace limits -check -steps 59.1,59.2,59.3,59.4,59.5` runs, Then every row of those steps is on its page with its decision anchor [proof: service:repo-files; deps: lane checkout]
- [ ] Scenario: Surface text asserted -- Given each host-area row naming a product surface, When `TestExitTableSurfaceNamesAnExistingTest` runs, Then each named test exists and asserts the row's text [proof: service:repo-files; deps: lane checkout]

## Stage 12.3: UI Area Known Limit Pages

### Implementation Steps
- [ ] 59.6: UI shell and design system page (`areas/ui-core.md`, `areas/ui-kit.md`), including the older-browser banner naming the minimum (DH-ADR-39) with its surface test.
- [ ] 59.7: chat and conversation page (`areas/ui-chat.md`, `areas/ui-conversation.md`).
- [ ] 59.8: sidebar and workspace page (`areas/ui-sidebar-workspace.md`).
- [ ] 59.9: settings and work views page (`areas/ui-settings-plugins.md`, `areas/ui-work.md`); the three vendor-account rows resolved by DH-ADR-41 cite that decision.

### Dependencies
- phase-known-limits-and-milestone-m5/stage-known-limits-tooling-for-the-k2-set

### Test Scenarios
- [ ] Scenario: Older browser banner -- Given a request with a user agent below the minimum, When the shell page renders, Then it equals `testdata/old_browser_banner.golden` naming the minimum version [proof: golden; deps: committed render golden]
- [ ] Scenario: UI pages match the set -- Given the committed UI-area pages, When `harness-trace limits -check` runs for steps 59.6..59.9, Then every row is present with its decision anchor [proof: service:repo-files; deps: lane checkout]

## Stage 12.4: Experimental Area Known Limit Pages

### Implementation Steps
- [ ] 59.10: computer use, browser use and voice page (`areas/x-cua-browser-voice.md`); each provider's "what is missing on this machine" text is the surface.
- [ ] 59.11: worktrees and code-host status page (`areas/x-forge-worktree.md`).
- [ ] 59.12: hooks, automatic review, webhooks, OAR and agent terminals page (`areas/x-hooks-mods-terminal.md`); the OAR "outside the sandbox" text is the surface.
- [ ] 59.13: inspector, timeline and live sharing page (`areas/x-inspector-timeline.md`, `areas/x-liveshare-webworker.md`).
- [ ] 59.14: translation and recommendations page (`areas/x-recommendations-misc.md`).

### Dependencies
- phase-known-limits-and-milestone-m5/stage-known-limits-tooling-for-the-k2-set

### Test Scenarios
- [ ] Scenario: Provider missing-text surfaces -- Given the browser, computer and speech providers with nothing installed, When each reports status, Then the text equals the row's surface text on the 59.10 page [proof: in-process; deps: none -- each owning package's surface-text unit test]
- [ ] Scenario: Experimental pages match the set -- Given the committed experimental-area pages, When `harness-trace limits -check` runs for steps 59.10..59.14, Then every row is present with its decision anchor [proof: service:repo-files; deps: lane checkout]

## Stage 12.5: Second Toolchain Run and Site Anchors

### Implementation Steps
- [ ] 59.15: add the TEC-4a recipe to `tools/harness-gate/lanes/win.ps1` and `lanes/wsl.sh` as gate row M5-TC-54: `git archive` of `docs`, `website`, `src/sdk/protocol/REFERENCE.md` into a temp root `$R`, then `go -C tools/harness-trace run . limits -repo $R`, `-check`, `git diff --no-index` against `docs/harness/limits`, `go -C tools/hugo tool hugo --source $R/website --destination $R/public --panicOnWarning`, and `-check -site $R/public`, all with `GOWORK=off`.
- [ ] Commit the regenerated `docs/harness/limits/` pages from step (a) run against the checkout (never hand-edited).

### Dependencies
- phase-known-limits-and-milestone-m5/stage-host-area-known-limit-pages
- phase-known-limits-and-milestone-m5/stage-ui-area-known-limit-pages
- phase-known-limits-and-milestone-m5/stage-experimental-area-known-limit-pages

### Test Scenarios
- [ ] Scenario: Generated pages equal committed pages -- Given a temp root `$R` from `git archive HEAD`, When the generator runs into `$R`, Then `git diff --no-index --exit-code $R/docs/harness/limits docs/harness/limits` exits 0 [proof: service:go-toolchain; deps: lane Go toolchain, `service:git`, `service:tempfs` root]
- [ ] Scenario: Every K2 id is an anchor in the built site -- Given the pinned Hugo building `$R/website` into `$R/public` with `--panicOnWarning`, When `harness-trace limits -check -site $R/public` runs, Then it exits 0 with no missing unit id [proof: service:hugo-build; deps: Hugo from the pinned `tools/hugo` module, no install]

## Stage 12.6: Known Limits Closure and Milestone M5 Record

### Implementation Steps
- [ ] C238: add `tools/harness-gate/closure/dhs59.go` and `dhs59_test.go`: the DH-S-59 exit table holds the 204 unit ids the ledger holds (impl.md's per-step first-review counts add to 203; the table follows the ledger), each with page, decision, and product surface and asserting test where one exists.
- [ ] Write the exit table in `evidence/DH-S-59.md` and its `ClosureRecord`; check it with `GOWORK=off go -C tools/harness-gate run . close --story harness:DSH-M5 --stage DH-S-59`.
- [ ] Add the milestone M5 rule (`tools/harness-gate/closure/milestone.go` M5 entry, evaluated by the existing `milestone --story harness:DSH-M5` subcommand): DH-S-58 and DH-S-59 closed, held-open register empty, enabling table complete, and every excluded outcome (`open (credential policy)`, `dropped`, `not run (macos-return-stage)`) recorded with its reason in the stage evidence `## Scenarios` sections and as a `disabled` row of `evidence/enabling-table.md` only; the ledger rows of `docs/harness/trace/ledger.jsonl` stay immutable (tech-spec M5-C-13, M5-I-13; M5-DOD-1..8).

### Dependencies
- phase-known-limits-and-milestone-m5/stage-second-toolchain-run-and-site-anchors

### Test Scenarios
- [ ] Scenario: Exit table complete -- Given the committed `evidence/DH-S-59.md` and the ledger, When `TestCommittedExitTableIsComplete` runs, Then the table's unit ids equal the 204 DH-S-59 ids of the ledger [proof: service:repo-files; deps: lane checkout]
- [ ] Scenario: Exit table equals the selection -- Given the selector output for DH-S-59, When it is compared with the committed exit table, Then they are byte-identical [proof: golden; deps: committed exit table]
- [ ] Scenario: Milestone refused with an open stage -- Given in-memory records where DH-S-58 is closed and DH-S-59 open, When the milestone check runs, Then M5 is refused naming DH-S-59 [proof: in-process; deps: none]
- [ ] Scenario: Milestone leaves the ledger untouched -- Given the committed M5 evidence records, enabling table and `docs/harness/trace/ledger.jsonl`, When `GOWORK=off go -C tools/harness-gate run . milestone --story harness:DSH-M5` runs, Then it exits 0, every excluded outcome is found in stage evidence and as a `disabled` enabling-table row, and the ledger file's bytes equal its committed blob (`git diff --exit-code docs/harness/trace/ledger.jsonl` exits 0) [proof: service:repo-files; deps: lane checkout of committed records and ledger, read-only]
