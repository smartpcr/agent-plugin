---
title: "dsh M4 -- parity on the main paths, first public release: tech spec"
storyId: "harness:DSH-M4"
doc: tech-spec
milestone: M4
stages: DH-S-23 .. DH-S-48
---

# dsh M4 -- parity on the main paths, first public release: tech spec

> Story prompt (verbatim): "clone deepseek harness, given context in docs\harness of
> this repo, and design and impl doc, i want you to follow impl. This story is milestone
> M4 of dsh (impl.md stages DH-S-23 to DH-S-48), following harness:DSH-M1. Its tech spec
> is docs/stories/harness-DSH-M4/tech-spec.md."

This document states **what** M4 must deliver and **under which limits**: the problem,
the scope line, the non-goals, the hard constraints and the risks. It does not restate
the component design, the step-by-step work order or the scenario text; those live in
the sibling documents below and are referenced by their IDs.

| Sibling | Owns | IDs this spec uses from it |
|---|---|---|
| [architecture.md](architecture.md) | Components, seams, data flows, invariants, Test & Environment Contract | C87..C160, INV-1..INV-16, TC-01..TC-58, R-01..R-10, I-1..I-6, venue names (`gate`, `browser-lane`, `guarded`, `acceptance`), `service:*` provisions |
| [implementation-plan.md](implementation-plan.md) | Commit order, per-step work items, gate wiring | Referenced by stage and step number only |
| [e2e-scenarios.md](e2e-scenarios.md) | Gherkin text of every `DH-E-*` scenario run or authored in M4 | Referenced by `DH-E-*` ID only |

Source documents (the requirements baseline, never edited by this story except for
pointer lines, DC-2):

- [docs/harness/impl.md](../../harness/impl.md) -- sec. 1.4 (rules), sec. 3.3 (milestone
  M4 row), sec. 5 (stage index), stages DH-S-23 .. DH-S-48, sec. 7.1 (environments
  E1..E8), sec. 7.4 (guarded scenarios), sec. 9.1..9.3 (unconfirmed defaults, still-open
  items, facts only a run establishes), sec. 10.3..10.5 (held-open register, scope
  checks).
- [docs/harness/design.md](../../harness/design.md) -- the product design and DH-ADR-1..40.
- `docs/harness/areas/*.md` -- the `DH-D-*` deliverables, `DH-T-*` tests and `DH-E-*`
  scenarios of every area.
- `docs/harness/libs/*.md` -- third-party module justifications (RM-10).
- `docs/harness/debt/*.md` -- the carried-debt registers S47 turns into published rows.
- [harness-DSH-M1/decisions.md](../harness-DSH-M1/decisions.md) and
  [harness-DSH-M1/tech-spec.md](../harness-DSH-M1/tech-spec.md) -- owner decisions and
  the inherited constraint families (NG, RM, QG, EV, SP, EN, DC).
- [harness-DSH-M3/tech-spec.md](../harness-DSH-M3/tech-spec.md) -- M3-C-* constraints
  carried forward; [harness-DSH-M5/tech-spec.md](../harness-DSH-M5/tech-spec.md) -- the
  downstream consumer of M4's hand-over (its sec. 2.3).

ASCII only (DC-6). "sec." means section.

## 0. Owner decisions in force for M4

The owner answered this spec's questions on 2026-11-30. They bind every section
below and are recorded here once; other sections cite them as D-n.

| ID | Question | Decision | Applied in |
|---|---|---|---|
| D-1 | `m4-entry` | Acceptance stages DH-S-32, -39, -48 wait for M3 step 22.12; build stages proceed by their own entry lines | sec. 3.1, M4-C-1 |
| D-2 | `m4-macos-scope` | `macos-return-stage` stands: macOS and Safari rows are recorded `not run (macos-return-stage)` as excluded rows; every feature is disabled on macOS | M4-C-3, M4-DOD-3, sec. 4.2, M4-DIS-7, M4-I-10 |
| D-3 | `m4-provider-credentials` | The owner may supply a model API key at run time on an owner-approved machine for DH-S-32 and DH-S-39 runs only; nowhere else | M4-C-4, M4-R-5, M4-I-2 |
| D-4 | `m4-signing-hosting` | GitHub Releases for binaries, GitHub Pages for the website, Windows-only code signing; no macOS asset | M4-C-11, M4-DOD-4, sec. 3.2 S46 row, M4-R-3 |
| D-5 | `m4-python-package-names` | The Python SDK wheel is a GitHub Release asset only; nothing is published to a package index | M4-C-12, sec. 3.5 |
| D-6 | `m4-story-split` | Three implementation slices: S23-S32, S33-S39, S40-S48 | sec. 3.4, M4-R-1 |
| D-7 | `m4-vendor-debt-g4` | `llm-deepseek-account.4` and `protocol.ts:245` are carried as DH-S-47 known-limit rows | M4-C-24, M4-R-11 |

---

## 1. Problem statement

### 1.1 Reading the prompt phrase by phrase

| Phrase in the prompt | What it binds this story to |
|---|---|
| "clone deepseek harness" | dsh is the Go re-derivation of the DeepSeek-style agent harness described in `docs/harness/`. "Clone" means behavioural parity with the upstream product on the paths impl.md names, re-derived per area spec -- never a file-by-file translation and never format compatibility (NG-1, NG-2) |
| "given context in docs\harness of this repo, and design and impl doc" | design.md and impl.md are the authority. The 26 stages, their entry lines, steps, manual checks, scenarios and exit evidence are inputs, not proposals (NG-11, DC-2) |
| "i want you to follow impl" | Stage order, the built-versus-done distinction (EV-2), the guarded-scenario rule (impl.md sec. 7.4), the held-open register (sec. 10.3) and the enabling rule of sec. 3.3 are followed as written. A disagreement becomes an open question (sec. 10), not a silent change |
| "milestone M4 of dsh" | impl.md sec. 3.3: M4 is "parity on the main paths, first public release". It is **reached** when DH-S-48 closes; DH-S-48 needs DH-S-39, DH-S-46 and DH-S-47 |
| "impl.md stages DH-S-23 to DH-S-48" | Exactly 26 stages: 23 build stages, three acceptance stages (DH-S-32, DH-S-39, DH-S-48), with DH-S-46 (signed release) and DH-S-47 (published known limits) as release stages. Nothing from DH-S-49 onward |
| "following harness:DSH-M1" | The story inherits M1's owner decisions and constraint families. impl.md's order, however, places M4 after M3 (DH-S-12 .. DH-S-22); see sec. 3.1 and M4-I-1 |
| "Its tech spec is docs/stories/harness-DSH-M4/tech-spec.md" | This file |

### 1.2 The problem in one paragraph

After M3, dsh is a single binary that runs one agent loop over two key-less provider
routes (the user's signed-in Claude Code or Copilot client), confines commands on
Linux, serves a minimal web product and has never been released. Upstream users
expect far more on the main paths: several key-authenticated providers on four wire
protocols, long sessions that survive context pressure, background jobs and
terminals, sandboxes on macOS and Windows, a remote world over SSH, subagents and
teams, schedules, goals, plan mode, workflows, MCP servers, plugins, a keychain, the
vendor's search and fetch services, Office documents, ACP and a Python SDK, admin operations,
and a browser UI at parity (composer, sidebar, settings, work views, first run). M4
must build all of that (170 P1 deliverables plus three pulled forward), prove each
claim in the environment where the claim is true (Linux with a real model at DH-S-32;
real Linux, Windows and -- per impl.md -- macOS machines with external programs at
DH-S-39; real browsers on a signed candidate at DH-S-48), publish every known limit
as a page (DH-S-47), and ship the **first signed public release** (DH-S-46) in which
a feature is switched on **only on the platforms where its scenarios passed**.

### 1.3 Why it is hard

1. **Breadth.** 227 numbered steps across 26 stages, 170 P1 deliverables, 101
   scenario runs in three acceptance stages (17 + 44 + 40) plus 23 guarded runs
   inside ten build stages, and 177 published known-limit rows. M1 (about 106 steps, no scenario runs)
   was itself a 13-point story whose top risk was size (M4-R-1).
2. **Evidence lives outside the gate.** The gate host has no services and no keys
   (EN-1, EN-3). Every claim that depends on a real OS, a real model, an SSH host, a
   vendor key, a browser or a signed artefact can only be ticked by a scenario
   run in that environment (EV-4). A missing environment keeps a stage open; it is
   never waved through.
3. **Platform asymmetry against owner decisions.** impl.md requires macOS runs (27.8,
   DH-S-39, 46.5, Safari in DH-S-48) but the owner decision `macos-return-stage` puts
   macOS outside the whole dsh story. The enabling rule turns this into a product
   fact: what is not proven on macOS is not enabled on macOS (M4-C-3, decision D-2).
4. **Real models without API keys.** DH-S-23 adds key-authenticated providers and E1
   says "API key", but `models-signed-in-claude-copilot` forbids keys in this repo's
   runs; decision D-3 allows only a run-time owner key for DH-S-32 and DH-S-39 (M4-C-4).
5. **A release is irreversible.** Once a signed build is public, a defect is fixed by
   a later release, not by an edit. impl.md sec. 9.2 left signing and hosting open;
   decision D-4 settles them (GitHub Releases and Pages, Windows-only signing), but the
   Windows certificate must still be provisioned before step 46.6 (Windows signing
   of `dsh.exe`) can be ticked; step 46.5 (macOS signing and notarisation) is an
   excluded row under D-2.
6. **Held-open parts.** Five P1 deliverables are opened in M4 and cannot close until
   M5. The release must ship with no reachable control for them (INV-14).

### 1.4 Vocabulary

| Term | Meaning in this spec |
|---|---|
| Built | A build stage whose steps, manual checks and local tests are done and whose guarded scenarios passed (impl.md sec. 1.3) |
| Done | A deliverable every proving scenario of which passed, or that is proven by local tests only (EV-2) |
| Closed | An acceptance or release stage whose exit evidence is recorded with no open step |
| Reached | M4 is reached when DH-S-48 is closed |
| Guarded scenario | A `DH-E-*` run inside its build stage on scratch homes, scratch repositories and test accounts; the build stage cannot close without it (impl.md sec. 7.4) |
| Held open (H-n) | A P1 deliverable that impl.md sec. 10.3 cannot finish before P2 work; its controls are absent from the release (INV-14) |
| Pulled forward | A P2 item impl.md builds in M4 because a P1 path needs it: DH-D-TOOLS-6 (33.3), DH-D-UISIDE-9 (42.7, held open H-20) and DH-D-CORDIS-10 in `src/go` (38.1) |
| Known limit | A published row of DH-S-47: a platform limit (45 rows) or a deliberate scope boundary (133 rows) |
| E1..E8 | The environment groups of impl.md sec. 7.1 |
| Venue | Where a test runs: `gate`, `browser-lane`, `guarded`, `acceptance` (architecture.md TEC) |

### 1.5 Starting point in the repository

Verified on branch `story/harness-DSH-M4/plan-tech-spec`, HEAD `6e260c3e`:

- Three Go modules exist (`src/go`, `src/sdk`, `src/harness`), floor `go 1.27.4` in
  `src/harness/go.mod` (RM-1, RM-2). `src/harness/go.mod` already pins
  `modernc.org/sqlite`, `landlock-lsm/go-landlock`, `chromedp`, `godog`, `cobra`,
  `goldmark`, `bluemonday`, `fsnotify`, `doublestar`, `expr-lang/expr`. No SSH,
  yamux, pty, keychain, MCP, ACP or LibreOffice-related module is present yet; each
  enters only with its `docs/harness/libs/` justification (RM-10).
- `src/harness/internal/` has `agent archtest boot cli context delegate host human
  llm schema session storage testkit tools ui util wire world`. Relevant to M4:
  `llm/provider` holds only `claudecode clientroute copilot deepseek`;
  `delegate/` holds only `subagent`; `world/` holds `fs sandbox shellexec
  subprocess`, and `world/sandbox/local` has Linux backends (`bwrap.go`,
  `landlock.go`) with only stub `platform_windows.go` / `platform_other.go`;
  `context/` holds `instructions request`; `boot/profile/bundles` has `acp admin
  base core headless minimal offline optional sdk web` bundle files.
- `tools/` has `harness-gate`, `harness-trace` and `goreleaser`;
  `.github/workflows/` has `release.yml`, `harness-scenarios.yml`,
  `harness-browser-lane.yml`, `harness-manual-checks.yml` and per-stage `e2e-dh-s-*`
  workflows up to DH-S-21.
- The last commit before this planning wave is `[impl] DH-S-22 Record and M3
  Closure (#383)`; its closure fixture keeps step 22.12 open, so **M3 is not
  reached** (M3-DEC-1..7). `test/harness/acceptance-index.yaml` still reads
  `built-through: DH-S-11` and already reserves entries for DH-S-23, -27, -32,
  -35, -39 and -48.
- No `docs/stories/harness-DSH-M3/evidence/` exists.

---

## 2. Outcomes

M4 is successful when each outcome below is true and evidenced. Each maps to the
stages that produce it.

| ID | Outcome | Produced by | Proven by |
|---|---|---|---|
| M4-O-1 | A user can pick any configured provider on the four wire protocols; sessions fork, export and resume at parity; views are rebuilt from the log | DH-S-23 | `DH-E-LLM-2`, `-4`, `DH-E-VIEW-3` (S32); `DH-E-STORAGE-2` (23.14) |
| M4-O-2 | File features (read-before-edit, image tool, changed-files record), the task list and loop reminders work as upstream | DH-S-24 | Local tests; S32/S39 scenarios that use them |
| M4-O-3 | Long sessions stay usable: compaction, spill, mentions, skills | DH-S-25 | `DH-E-CONTEXT-1/3/4/5`, `DH-E-UTIL-4` (S32) |
| M4-O-4 | Long-running work is registered, bounded and observable; scripts call tools through `dsh tool call` (DH-ADR-8) | DH-S-26 | `DH-E-JOBS-2` (30.8), `DH-E-JOBS-3/4` (S32), `DH-E-PTC-*` |
| M4-O-5 | Pseudo-terminals and persistent shells work from one `CGO_ENABLED=0` binary; commands are confined on Windows (and macOS per impl.md) | DH-S-27 | 27.8, 27.9 guarded; `DH-E-SANDBOX-2/3/5`, `DH-E-EXEC-*` (S39) |
| M4-O-6 | A session's world can live on an SSH host | DH-S-28 | 28.3 guarded |
| M4-O-7 | Subagents and teams run with lineage, limits and a task board | DH-S-29 | `DH-E-SUBAGENT-1/3/6` (S32) |
| M4-O-8 | Schedules deliver once; goals and plan mode are enforced (DH-ADR-34) | DH-S-30 | 30.8 guarded |
| M4-O-9 | A workflow runs as one supervised, sandboxed script | DH-S-31 | `DH-E-PTC-1/5` (S32) |
| M4-O-10 | MCP servers, web access, plugin processes, keychain and vendor services work under supervision and egress control | DH-S-33..35 | 34.9, 35.7 guarded; `DH-E-CONNECT-*`, `DH-E-EXT-*` (S39) |
| M4-O-11 | Office documents through operator-installed LibreOffice (DH-ADR-20) | DH-S-36 | `DH-E-MEDIA-1..3` (S39) |
| M4-O-12 | ACP in both directions, a Python SDK and a protocol reference | DH-S-37 | `DH-E-ACPSDK-1`, `DH-E-PYSDK-1..3`, `DH-E-SDK-2/3` (S39) |
| M4-O-13 | Admin commands and a cleanup watchdog | DH-S-38 | 38.4 guarded; `DH-E-CLI-3` (S39) |
| M4-O-14 | The browser product at parity: chat, composer island with chips (DH-ADR-21), sidebar, side panel, settings pages, work views, first run, installable window | DH-S-40..45 | 42.8, 43.9 guarded; 40 browser scenarios in S48 |
| M4-O-15 | A signed release candidate, a documentation website and the operator lifecycle (install, upgrade by reinstall, uninstall) | DH-S-46 | 46.7 guarded; `DH-E-ELECTRONBUILDER-1` (S48) |
| M4-O-16 | Every platform limit and scope boundary of the core areas is a published page row | DH-S-47 | 179 rows (177 ledger rows and 2 D-7 rows) checked against the built product |
| M4-O-17 | The first public release, with features enabled only where proven | DH-S-48 close | sec. 4.4 enabling table |

---

## 3. In scope

### 3.1 Entry decision

impl.md's stage entry lines decide when each stage may start; the milestone label
does not. The first M4 stages need only stages built in M2/M3:

- DH-S-23 needs DH-S-16 built (DH-S-7..9, -11, -14). DH-S-26 needs DH-S-16, -10, -8.
  DH-S-40 needs DH-S-26, -27, -19, -20. These may start now: the M2/M3 build stages
  have code in the repository (sec. 1.5).
- DH-S-32 needs DH-S-17, -18 and **-22 closed**. DH-S-39 needs DH-S-22 and -32
  closed. DH-S-22 is not closed (step 22.12 open, M3-DEC-1..7). Therefore **no M4
  acceptance stage can close, and M4 cannot be reached, until M3's 22.12 closes.**

Rule M4-ENTRY: build stages start as their impl.md entry lines allow; acceptance
stages DH-S-32, -39 and -48 do not start a scored run before DH-S-22 is closed. The
prompt's "following harness:DSH-M1" is read as "inherits M1's decisions", not as
permission to skip M3 (M4-I-1; decision D-1).

### 3.2 Stages in scope

Steps are counted from impl.md's `- [ ] **n.m**` lines (227 in total). "Guarded"
lists the guarded batch step and its scenarios. "H" lists held-open items closed
(close) or opened (open) by the stage (impl.md sec. 10.3).

| Stage | Title (impl.md) | Steps | Kind | Entry (impl.md) | Guarded batch | H |
|---|---|---|---|---|---|---|
| DH-S-23 | Providers, sessions and views at parity | 17 | build | S16 built (S7..9, S11, S14); keys for a second provider | 23.14 `STORAGE-2` | close H-2, H-3, H-5 (23.13) |
| DH-S-24 | File features, task list and loop reminders | 6 | build | S23, S12, S13; Git | -- | -- |
| DH-S-25 | Context under pressure, and skills | 8 | build | S23, S24, S13, S14 | -- | close H-6 (25.8) |
| DH-S-26 | Jobs registry and the tool command line | 6 | build | S16, S10, S8 | -- | -- |
| DH-S-27 | Terminals, persistent shells, macOS and Windows sandboxes | 9 | build | S26, S13; S21 and S24 for 27.8; macOS and Windows machines | 27.8 `FS-4`, `CLI-1`, `CLI-2`, `VIEW-2`; 27.9 `SANDBOX-4` | -- |
| DH-S-28 | The remote world over SSH | 3 | build | S27; an SSH host with a scratch account | 28.3 `SANDBOX-6`, `FS-5`, `STORAGE-4` | -- |
| DH-S-29 | Subagents and teams | 7 | build | S23, S11, S14; Git | -- | close H-10 (29.7); lands M1-deferred `DH-T-SUBAGENT-3/-4/-14` |
| DH-S-30 | Schedules, goals and plan mode | 8 | build | S29, S26, S8 | 30.8 `JOBS-2` | close H-1, H-4 (30.7) |
| DH-S-31 | Workflows | 4 | build | S26, S29, S13 | -- | -- |
| DH-S-32 | Acceptance of the core at parity | 11 | acceptance | Paired builds built and guarded passed; S17, S18, **S22 closed**; E1, E2 (Linux), E5 | -- | -- |
| DH-S-33 | MCP servers and web access | 6 | build | S23, S13, S10; real MCP servers; a proxy | -- | -- (pulls forward `TOOLS-6`, 33.3) |
| DH-S-34 | Plugin processes | 9 | build | S33, S25, S23; a conforming local test plugin (DH-ADR-13) | 34.9 `BOOT-3` | close H-9, H-12 (34.8) |
| DH-S-35 | Keychain and vendor services | 9 | build | S34, S33, S23; S21 for 35.7; a vendor API key supplied at run time; a recording collector | 35.7 `STORE-5`, `HUMAN-3`, `LLM-6`, `STORE-1` (feedback form, M4-I-7) | open H-15 (`HUMAN-10`) |
| DH-S-36 | Office documents | 5 | build | S25, S23, S13; LibreOffice per platform | -- | close H-11 (36.5) |
| DH-S-37 | ACP, the Python SDK and the protocol reference | 8 | build | S33, S15, S16, S26; an ACP client; Python | -- | -- |
| DH-S-38 | Admin commands and the cleanup watchdog | 4 | build | S34, S28; S21 for 38.4 | 38.4 `CLI-4` | -- (pulls forward `CORDIS-10` in `src/go`, 38.1) |
| DH-S-39 | Acceptance on real platforms and with external programs | 20 | acceptance | Guarded 27.8, 27.9, 28.3, 34.9, 35.7, 38.4 passed; **S22 and S32 closed**; E1..E7 | -- | -- |
| DH-S-40 | UI services: jobs, settings, terminals, files, widgets | 9 | build | S26, S27, S19, S20 | -- | -- |
| DH-S-41 | Chat and conversation at parity | 10 | build | S40, S25, S30, S33, S35, S24, S21; current browsers | -- | close H-8 (41.10) |
| DH-S-42 | Sidebar, side panel, files, previews and terminals | 8 | build | S40, S41, S36, S23 | 42.8 `UISIDE-1`, `UIKIT-4` | open H-20 (`UISIDE-9`, pulled forward 42.7) |
| DH-S-43 | Settings, providers, plugins, permissions and skills pages | 9 | build | S40..S42, S34, S33, S25 | 43.9 `UISET-1`, `STORAGE-5`, `UISET-4`, `UISET-3` | close H-22 (43.2); open H-16, H-17 (`UISET-7`) |
| DH-S-44 | Work views | 8 | build | S41, S42, S29..S31, S24 | -- | open H-18 (`UIWORK-6`) |
| DH-S-45 | The web product at parity | 5 | build | S21, S23, S43; the reference runner | -- | -- |
| DH-S-46 | Documentation website, signed release, operator lifecycle | 7 | release | S45 built; **S39 closed**; GitHub Releases and GitHub Pages (D-4); Windows code-signing certificate provisioned in the release workflow's protected environment before 46.6 (46.5 excluded, D-2) | 46.7 `ELECTRONBUILDER-2` | -- |
| DH-S-47 | Known limits and scope boundaries of the core areas | 16 | release | S46 built; **S32 and S39 closed** | -- | -- |
| DH-S-48 | Acceptance of the UI at parity, and of the release candidate | 15 | acceptance | S46, S47 built; S47 known-limit pages live on GitHub Pages (M4-DOD-4); guarded of S42, S43, S46 passed; S39 closed; E1, E2, E5, E7; clean Windows machine (macOS excluded, D-2); reference runner | -- | -- |

Totals: 26 stages, 227 steps, 23 guarded scenario runs in ten build stages, 101
acceptance scenario runs (17 in DH-S-32, 44 in DH-S-39, 40 in DH-S-48), twelve
held-open items closed (H-1..H-6, H-8..H-12, H-22) and five opened (H-15, H-16,
H-17, H-18, H-20).

### 3.3 Deliverable count

Per architecture.md sec. 1.1: 170 P1 deliverables are built in DH-S-23..DH-S-47,
plus the pulled-forward items DH-D-TOOLS-6 (P2, 33.3), DH-D-UISIDE-9 (P2, 42.7, held
open as H-20) and DH-D-CORDIS-10 (38.1, the only `src/go` change of M4; RM-1 makes it
one tagged change of that module). The P1 count is architecture.md's; whether
CORDIS-10 is already P1 (and so inside the 170) is recorded as M4-I-5.

### 3.4 Order and parallelism

impl.md entry lines give four lanes that can proceed in parallel once their entries
hold; this spec fixes only the joins, not the commit order (implementation-plan.md):

| Lane | Stages | Joins at |
|---|---|---|
| Core | S23 -> S24 -> S25; S23 -> S29 -> S30; S26 -> S31 | DH-S-32 |
| Platform | S26 -> S27 -> S28; S34 + S28 -> S38 | DH-S-39 |
| Connectors | S23 -> S33 -> S34 -> S35; S33 -> S37; S25 -> S36 | DH-S-39, DH-S-41 |
| UI | S40 -> S41 -> S42 -> S43 -> S44; S43 -> S45 | DH-S-46, DH-S-48 |
| Release | S45 + S39 -> S46 -> S47 -> S48 | M4 reached |

Hard joins: DH-S-32 before DH-S-39 (entry); DH-S-39 before DH-S-46 and DH-S-47;
DH-S-46 and DH-S-47 before DH-S-48.

**Implementation slices (decision D-6).** The work is delivered as three slices,
each a separately tracked work item ending at an acceptance or release stage. The
slices group work; they do not change impl.md entry lines, so a stage of a later
slice may start as soon as its own entry holds (for example DH-S-40 needs only S19,
S20, S26, S27).

| Slice | Stages | Steps | Ends when | Needs from earlier slices |
|---|---|---|---|---|
| M4-SL-1 | DH-S-23 .. DH-S-32 | 79 | DH-S-32 closed (needs DH-S-22 closed, D-1) | -- |
| M4-SL-2 | DH-S-33 .. DH-S-39 | 59 | DH-S-39 closed | S23, S25, S26, S28 built (entries of S33, S34, S36, S37, S38); DH-S-32 closed (entry of S39) |
| M4-SL-3 | DH-S-40 .. DH-S-48 | 87 | DH-S-48 closed -- M4 reached | S19..S21 (M3); S23..S31 built; S33..S36 built (entries of S41..S43); DH-S-39 closed (entries of S46, S47, S48) |

Milestone-wide obligations stay with the milestone, not with a slice: M4-DOD-1..10,
the enabling table (sec. 4.4), the held-open register, the decisions of sec. 0 and
every M4-C constraint apply to all three slices; M4 is reached only when DH-S-48
closes.

### 3.5 Work products in scope

- Go code under `src/harness/internal/...` and `src/harness/cmd/dsh` for every M4
  deliverable, in the packages the area specs name (RM-9); new packages for the
  remote world, MCP, plugins, keychain, Office, ACP and the further provider drivers
  sit under the existing families (`world`, `tools`, `boot`, `human`, `llm/provider`,
  `wire`, `delegate`) per architecture.md C87..C160.
- One tagged `src/go` change (DH-D-CORDIS-10, 38.1).
- The Python SDK wheel (DH-S-37): an acceptance wheel on a draft, never-published
  GitHub Release for DH-S-39, then the release wheel attached to the public GitHub
  Release at 46.4 -- no package index publication (D-5, M4-C-12) -- and the protocol
  reference.
- Browser UI assets under `src/harness/internal/ui/...` (no Node build step, no
  desktop shell; DH-ADR-18).
- Unit, composition, golden and keyless-replay tests in the gate; browser-lane tests;
  the `DH-E-*` scenario text (e2e-scenarios.md) and their runners under
  `test/harness/`; updated `test/harness/acceptance-index.yaml`.
- Release tooling: `tools/goreleaser` configuration, `.github/workflows/release.yml`
  publishing to GitHub Releases, the Windows signing step (D-4), the GitHub Pages
  deployment, the documentation website, the operator lifecycle pages (DH-S-46).
- 179 known-limit page rows (DH-S-47: 177 ledger rows and 2 D-7 rows) generated from `docs/harness/debt/`.
- Per-stage evidence records (impl.md sec. 7.3) under
  `docs/stories/harness-DSH-M4/evidence/`.

### 3.6 Definition of done

| ID | Criterion |
|---|---|
| M4-DOD-1 | Every step of DH-S-23..DH-S-48 is ticked with its commit, its `manual` check recorded (EV-3) |
| M4-DOD-2 | Every build stage is **built**: its TC rows are green on both gate lanes; its guarded batch passed in the build stage (sec. 3.2); and, for every UI step of DH-S-40..DH-S-45 (and any step whose TC row has a browser half), the `browser-lane` half is green as well -- a UI step closes only when its gate half and its browser-lane half are both green, and the browser-lane half is never satisfied on the gate or by the stub browser (architecture.md TEC-1, TEC-5 rule 7; F17) |
| M4-DOD-3 | DH-S-32, DH-S-39 and DH-S-48 are **closed** only when every **required** scenario row in their impl.md sec. 7.5 lists has a `ClosureRecord` with `result=pass` (architecture.md F17). A required row that failed, failed preflight or has no run keeps its stage **open**; disabling the feature it proves does not close the stage, and no scenario is removed from a list without an explicit, recorded owner decision (EV-4, DC-2). Rows **excluded by owner decision D-2** (every macOS row and every Safari row, recorded `not run (macos-return-stage)`) are not required rows: they neither pass nor block closure (M4-C-3) |
| M4-DOD-4 | DH-S-46 (decision D-4): the release candidate is a **GitHub Release** of `smartpcr/agent-plugin` carrying the Windows binaries signed with the owner's Windows code-signing certificate, the Linux binaries with published SHA-256 checksums, and the Python SDK wheel (D-5); no macOS asset is attached. The documentation website is published on **GitHub Pages** in two deployments that follow the stage order: the first, at DH-S-46 (46.2 website with catalogs, protocol reference and operator guide), and a second at DH-S-47 that adds the known-limit pages (M4-DOD-5). DH-S-46 does not wait for the known-limit pages, and DH-S-48 does not close until the DH-S-47 deployment is live and checked (impl.md DH-S-47: its documents are checked in DH-S-48). The Windows signature verifies on a clean Windows machine; install, reinstall-upgrade and uninstall are proven by `DH-E-ELECTRONBUILDER-2` |
| M4-DOD-5 | DH-S-47: 177 rows (44 platform limits, 133 scope boundaries; 178 before DH-ADR-41 resolved `UP-DEBT-limit.packages.account.deepseek-account.1`), plus the 2 D-7 rows added under M4-C-24 (179 ids), published through DH-D-TOOLCHAIN-10 by a GitHub Pages redeployment made at DH-S-47, each checked against the built product before DH-S-48 closes |
| M4-DOD-6 | The held-open register shows H-1..H-6, H-8..H-12 and H-22 closed and H-15..H-18, H-20 open with no reachable control (INV-14) |
| M4-DOD-7 | The release's enabling table (sec. 4.4) lists, per feature and platform, the scenario that enabled it or the reason it is disabled |
| M4-DOD-8 | `test/harness/acceptance-index.yaml` records each stage's status and `built-through` advances past DH-S-48 only when it is true |
| M4-DOD-9 | Every evidence record names source commit, build identity, environment, commands, run IDs, results and cleanup proof (EV-7) |
| M4-DOD-10 | The gate (`tools/harness-gate`) and `tools/harness-trace verify` pass on the final commit with no baseline or exemption (QG-1, QG-2, QG-9) |


---

## 4. Acceptance scope

### 4.1 Venues

Venue names are architecture.md's Test & Environment Contract (TEC). This spec fixes
only what each venue may prove.

| Venue | Runs | May prove | May never prove |
|---|---|---|---|
| `gate` | Every commit, both gate lanes (Windows native, Linux under WSL; `platforms-windows-wsl`), `-race -shuffle=on -count=1`, 85% per package | Local tests: unit, composition through the real loader, golden, keyless replay (EV-1) | A real model, a real OS variant other than the two lanes, a browser other than the lane's, an external program |
| `browser-lane` | `harness-browser-lane.yml` against the built host | The browser half of a UI step's TC row, in one Chromium-family browser. It is a **required check** for closing each UI step of DH-S-40..DH-S-45 (TEC-5 rule 7), never a gate row | A DH-S-48 scenario (those run in E5 on the signed candidate); Chromium is never a gate dependency (M3-C-15) |
| `guarded` | Inside the build stage, on scratch homes, repositories and test accounts (impl.md sec. 7.4) | The 23 guarded scenarios of sec. 3.2 | Anything outside the batch's list |
| `acceptance` | DH-S-32, DH-S-39, DH-S-48 runs started from `harness-scenarios.yml` or a tester's shell with `DSH_REQUIRE_SCENARIOS` set | The 101 listed scenarios | A scenario not listed for that stage |

### 4.2 Scenario runs and environments

| Stage | Scenarios | Environments (impl.md sec. 7.1) | OS coverage required by impl.md | OS coverage the owner decisions allow |
|---|---|---|---|---|
| DH-S-32 | 17: `DH-E-LLM-2`, `-4`; `DH-E-VIEW-3`; `DH-E-CONTEXT-1`, `-3`, `-4`, `-5`; `DH-E-UTIL-4`; `DH-E-PTC-1`, `-5`; `DH-E-UICONV-5`; `DH-E-JOBS-3`, `-4`; `DH-E-SUBAGENT-1`, `-2`, `-3`, `-6` | E1, E2 (Linux), E5 for two steps | Linux | Linux under WSL plus hosted Linux |
| DH-S-39 | 44 (impl.md sec. 7.5 row DH-S-39): ACPSDK, BOOT-4, BUNDLE-5, CLI-3, CONNECT-1/5/6/7, EXEC-2..8, EXT-1/2/4, HOST-7/8/9/11, JOBS-1, MEDIA-1..3, PTC-2..4, PYSDK-1..3, SANDBOX-2/3/5, SDK-2/3, STORAGE-3, TOOLS-2..4, UICONV-4, UTIL-1/2 | E1..E7 | Linux variants, macOS, Windows | Required: Linux variants and Windows. macOS rows excluded, recorded `not run (macos-return-stage)` (D-2, M4-C-3) |
| DH-S-48 | 40 (impl.md sec. 7.5 row DH-S-48): API-3..5, BUNDLE-1/2/4, ELECTRONBUILDER-1, EXEC-9, FS-6, GOUISTACK-3/4, HOST-6, JOBS-5/6, LEXICAL-1, LLM-5, UICHAT-1..4, UICONV-2/3/6/7, UICORE-4, UIKIT-3, UISET-6, UISIDE-2/3/5, UIWORK-1/3/4/5, UTIL-3, VIEW-6, WEBAPP-1/2/4/6 | E1, E2, E5, E7; clean Windows machine; reference runner | Chromium-family, Firefox, Safari; clean macOS and Windows | Required: Chromium-family and Firefox on Windows and Linux, clean Windows machine. macOS and Safari rows excluded, recorded `not run (macos-return-stage)` (D-2, M4-C-3) |

E3 (SSH) is needed by guarded 28.3 and the remote steps of DH-S-39 although impl.md
sec. 7.1 lists only stage 38 for it (M4-I-3). E6 (vendor API key, keychain,
recording collector, TLS proxy) is needed by 35.7 and DH-S-39.

### 4.3 Scenarios authored in M4 but run later

These are written and reviewed in M4 (EV-4). All but the last row run after M4 and
stay open; their features stay disabled at the M4 release. The last row runs inside
M4 (guarded 35.7) but outside its authoring stage, and is required for DH-S-35 to be
built.

| Scenario | Authored in | Runs in |
|---|---|---|
| `DH-E-SUBAGENT-7` | DH-S-29 | step 54.7 |
| `DH-E-CONNECT-2`, `DH-E-UISET-2`, `DH-E-UIWORK-2`, `DH-E-UISIDE-4` | DH-S-33, -43, -44, -42 | DH-S-58 |
| `DH-E-CONNECT-3`, `DH-E-EXT-3`, `DH-E-UISET-5` | DH-S-33, -34, -43 | step 52.14 |
| `DH-E-HUMAN-4` | Withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41): the vendor-account sign-in scenario; it is not authored or run | -- |
| `DH-E-WEBAPP-3` | DH-S-45 | step 50.9 |
| `DH-E-STORE-1` (feedback-component form) | DH-S-23 | Guarded step 35.7, inside M4 (impl.md S23 text; M4-I-7). Counted in the S35 guarded batch of sec. 3.2 |

### 4.4 The M4 enabling rule

impl.md sec. 3.3 M4 row and sec. 1.4 rule 7: the first signed public release enables
a feature **only on the platforms where its scenarios passed**. The release ships an
enabling table (M4-DOD-7). At M4 the following stay **disabled** regardless of
platform:

| ID | Disabled at M4 | Because | Lifted by (M5 tech-spec sec. 2.3) |
|---|---|---|---|
| M4-DIS-1 | Withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41): there is no vendor-account sign-in to enable | -- | none |
| M4-DIS-2 | The host-status page's update path (DH-D-WEBAPP-5) | `DH-E-WEBAPP-3` runs at 50.9 | M5-L-2 |
| M4-DIS-3 | Held-open P1 parts: DH-D-HUMAN-10 (H-15), DH-D-UISET-7 (H-16, H-17), DH-D-UIWORK-6 (H-18), DH-D-UISIDE-9 (H-20) | Their P2 halves are M5 | M5-L-3 |
| M4-DIS-4 | P1 parts proven only together with P2 work: DH-D-HOST-4..6, DH-D-UISET-3, DH-D-HUMAN-10, DH-D-UIWORK-4, -6, -7 | `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5`, `DH-E-UIWORK-2` run in DH-S-58 | M5-L-4 |
| M4-DIS-5 | P2 features: model-attached plugin, `isolation: worktree` (DH-D-SUBAGENT-10, proven by `DH-E-SUBAGENT-7` at 54.7; ordinary delegation, DH-D-SUBAGENT-6, is not affected -- M4-I-6), `dsh update` | Not part of M4 | M5-L-5 |
| M4-DIS-6 | Retired (iteration 2): DH-D-SUBAGENT-6 is **not** disabled at M4; see M4-I-6 | -- | -- |
| M4-DIS-7 | Every feature on macOS, and Safari-specific behaviour | Owner decision D-2: macOS and Safari rows are `not run (macos-return-stage)` (M4-C-3); no macOS asset is published (D-4) | A later owner decision returning macOS |
| M4-DIS-8 | Not a disabling entry: failed or unrun M4 scenarios | A failed or unrun M4 scenario is **not** handled by disabling: it keeps its stage open (M4-DOD-3), and M4 is not reached | -- |

"Disabled" means no reachable control in the CLI, the API or the UI, and the
configuration key, if any, refuses to enable it with a message that names the
reason (INV-14). Senders stay off until the user opts in, whatever is enabled
(NG-7, DH-ADR-9, DH-ADR-27).

---

## 5. Out of scope

| ID | Out of scope | Where it lives |
|---|---|---|
| OOS-1 | Every stage from DH-S-49 onward: cloud-platform model credentials, external runtimes, browser and computer use, worktree isolation, hooks, inspector, live sharing, translation, importer, `dsh update`, S58 batch, S59 limits | M5 story (harness:DSH-M5) |
| OOS-2 | Closing M3 step 22.12 and the M3 milestone | harness:DSH-M3; M4 waits for it (sec. 3.1) |
| OOS-3 | Running the scenarios of sec. 4.3 whose "Runs in" stage is DH-S-49 or later. `DH-E-STORE-1` (feedback form) is the exception: it runs in M4 at 35.7 | Their M5 stages |
| OOS-4 | Closing H-15, H-16, H-17, H-18, H-20 | Steps 50.8 and 52.13 |
| OOS-5 | P2 deliverables of M4 areas other than the three pulled forward (for example on-demand MCP tool disclosure in S33, the background form of workflows in S31, the session panel's P2 parts in S42) | M5 or later |
| OOS-6 | macOS runs of any kind, while `macos-return-stage` stands (cross-compiling for macOS remains a gate, QG-8) | A future owner decision |
| OOS-7 | API-key model runs from this repository's CI (decision `models-signed-in-claude-copilot`) | Owner decision |
| OOS-8 | Downloading plugins or skill sets from any registry (DH-ADR-13) | Not planned |
| OOS-9 | A desktop app, embedded webview or native window shell (DH-ADR-18) | Not planned |
| OOS-10 | Bundling LibreOffice, a PDF rasteriser or a Python runtime (DH-ADR-20; sec. 9.1 default "no PDF rasteriser") | Operator-installed only |
| OOS-11 | Editing design.md or impl.md beyond pointer lines (DC-2) | Owner |
| OOS-12 | The 207 M5 known-limit rows (DH-S-59) | M5 |

---

## 6. Non-goals

Non-goals are things M4 deliberately does not attempt, even where it would be easy.
M1's NG-1..NG-12 hold unchanged; the M4-specific readings are:

| ID | Non-goal | Source | What it rules out in M4 |
|---|---|---|---|
| NG-M4-1 | Format or protocol compatibility with upstream | NG-1; DH-ADR-2 | No upstream session import (that is M5's importer), no upstream MCP/plugin manifest quirks beyond the area specs, no upstream config file reading |
| NG-M4-2 | Parity on every path | impl.md sec. 3.3 "main paths" | P2 behaviour of M4 areas (OOS-5); parity is judged against the listed scenarios only |
| NG-M4-3 | Release on a platform where nothing was proven | impl.md sec. 1.4 rule 7 | A "works on macOS" claim, a Safari claim, or an enabled feature whose scenario has no pass record |
| NG-M4-4 | A sandbox stronger than design.md sec. 6 claims | NG-10 | No claim of isolation beyond each backend's typed report; the harness stays stated unaudited |
| NG-M4-5 | Embedding a script interpreter | NG-6; DH-ADR-8 | Workflows and programmatic tool calls run as separate supervised processes calling `dsh tool call` |
| NG-M4-6 | Plugin or skill download | DH-ADR-13 | Plugins come from local directories the operator placed |
| NG-M4-7 | Desktop packaging | NG-12; DH-ADR-18 | The release is one CLI binary plus a browser UI it serves |
| NG-M4-8 | Default-on data egress | NG-7; DH-ADR-9, -27 | The exporter (S35) has no default destination; senders stay off |
| NG-M4-9 | Remote children or cross-host subagents | sec. 9.1 default "no remote child" (S29) | Children run in the root's host only |
| NG-M4-10 | Re-deciding design or impl | NG-11 | Every disagreement is an open question (sec. 10) or an inconsistency record (sec. 11) |

---

## 7. Hard constraints

### 7.1 Inherited families

RM-1..RM-10, QG-1..QG-10, EV-1..EV-7, SP-1..SP-14, EN-1..EN-6 and DC-1..DC-6 of the
[M1 tech-spec](../harness-DSH-M1/tech-spec.md) hold, together with the M2-C-* and
M3-C-* constraints that the M3 tech-spec carries (in particular M3-C-6 "replay never
passes a real-model row" and M3-C-15 "Chromium is never a gate dependency"). M4
applies them with these specifics:

- **RM-1**: the only `src/go` change is DH-D-CORDIS-10 (38.1), one tagged change.
- **RM-10**: every new third-party module (SSH, yamux, pty, keychain, MCP, ACP, any
  Office or image helper) needs its `docs/harness/libs/` justification and a pinned
  version before it enters `src/harness/go.mod`.
- **EV-6** (real model only in DH-S-9 / DH-S-11 manual checks) was an M1 rule; in M4
  real models are reached by DH-S-32, -39 and -48 scenarios, under M4-C-4.
- **DC-1**: commit names use steps `23.1` .. `48.15`; one stage per commit.
- **DC-4**: the unconfirmed defaults of sec. 9.1 that gate M4 stages stay in
  configuration until confirmed (M4-C-10).

### 7.2 M4-specific constraints

| ID | Constraint | Source | Checked by |
|---|---|---|---|
| M4-C-1 | Acceptance stages DH-S-32, -39, -48 are not scored before DH-S-22 is closed; build stages start by their own entry lines | impl.md entry lines; M3-DEC-1..7 | Stage evidence record cites the S22 closure commit |
| M4-C-2 | `cmd/dsh` builds with `CGO_ENABLED=0` for Linux, macOS and Windows on amd64 and arm64, **including** pty and keychain (fact F-3); a module that needs cgo is rejected, not worked around | NG-4; INV-13; impl.md sec. 9.3 F-3 | QG-8 cross-compile gate; 27.x and 35.x build checks |
| M4-C-3 | Owner decision D-2 (`m4-macos-scope`, 2026-11-30): every macOS step of 27.8, DH-S-39, 46.5 and every Safari row of DH-S-48 is recorded `not run (macos-return-stage)` -- never pass, never skip (INV-15). Such a row is **excluded**, not required: it does not hold its stage open. It is distinct from a **required** row with no run, which records `fail (preflight: <service>)` or stays unrun and keeps the stage open (M4-DOD-3). Every feature is disabled on macOS in the enabling table. This label, chosen by the owner, supersedes the `out of scope (...)` label of architecture.md TEC-5 rule 4 for this story (M4-I-10) | `macos-return-stage`; D-2; INV-15 | Evidence records; enabling table |
| M4-C-4 | Owner decision D-3 (`m4-provider-credentials`, 2026-11-30) makes one exception to `models-signed-in-claude-copilot`: the owner may supply a model API key **at run time on an owner-approved machine**, for scenario runs of **DH-S-32 and DH-S-39 only**. Everywhere else -- the gate, every guarded batch (23.14 .. 46.7), DH-S-48, manual checks and any CI workflow of this repository -- no API key is used; real-model runs there use the signed-in Claude Code or Copilot route (credential `claude-session` or `copilot-session`). Under the exception the key is an environment variable of the tester's shell only: never a CI secret of this repository, never written to a file, configuration layer, record, log or child environment (SP-11, EN-3); the evidence record names the account class and credential kind `owner-runtime-key`, never the value. Keyless replay remains the gate stand-in and never counts as an acceptance pass (M4-C-20) | D-3; `models-signed-in-claude-copilot`; architecture.md TEC-5 rule 2; SP-11; EN-3 | Preflight; secret scan of records and logs; e2e-scenarios.md credential column |
| M4-C-5 | A guarded scenario runs on scratch homes, scratch repositories and test accounts only, with a before-and-after listing as exit evidence; its build stage cannot be built without it | impl.md sec. 7.4 | Evidence record of each guarded batch |
| M4-C-6 | A feature is enabled at the M4 release only on platforms where every one of its scenarios passed; otherwise it has no reachable control (sec. 4.4) | impl.md sec. 1.4 rule 7, sec. 3.3; INV-14 | Enabling table; DH-S-48 checks on the candidate |
| M4-C-7 | Held-open items H-15, H-16, H-17, H-18, H-20 ship with no reachable control and are listed open in the release notes | impl.md sec. 10.3; INV-14 | UI/CLI/API route scan in DH-S-48 |
| M4-C-8 | At M4 a call token lives only as long as its foreground hosting call; there is no `run_in_background` for scripts | INV-11; DH-ADR-29 | Jobs/PTC tests; `DH-E-PTC-*` |
| M4-C-9 | Plan mode is enforced in the executor, not by hiding tools | DH-ADR-34; SP-7 | S30 local tests; 30.8 |
| M4-C-10 | Each unconfirmed default of impl.md sec. 9.1 is confirmed or changed by the owner before its stage starts and is not baked into a persisted format first: S23 (fork header fields, provider display names, export of committed events only), S25/S36 (terminal-location context off; Office skill text rewritten), S26/S27 (jobs and terminals end with the host), S28 (yamux, MPL-2.0), S29 (subagent slots, no remote child), S30 (schedule, job and goal caps), S33 (MCP prompt templates as commands; fetched PDF saved), S35 (no vendor gate version; exporter without default destination; account request headers), S36 (no PDF rasteriser), S37 (ACP without `session/load`), S41 (half-typed answer stays in the browser), S42 (session panel docks; arrow keys), S44 (read-only team timeline), S45 (no per-user service; manifest without service worker), S47 (catch-all scope rows) | DC-4; impl.md sec. 9.1 | Stage evidence record names the owner's answer |
| M4-C-11 | Owner decision D-4 (`m4-signing-hosting`, 2026-11-30): binaries are distributed only as **GitHub Release** assets and the website only on **GitHub Pages**; **Windows binaries only** are code-signed; Linux assets carry SHA-256 checksums; no macOS asset is signed or published. The policy is settled; step **46.6** (Windows signing of `dsh.exe`, DH-ADR-ELECTRONBUILDER-3) is ticked only once the Windows code-signing certificate is actually provisioned and a signed `dsh.exe` verifies on a clean Windows machine. Step **46.5** (macOS signing and notarisation, DH-ADR-ELECTRONBUILDER-2) keeps its impl.md number but is an excluded row under D-2: recorded `not run (macos-return-stage)` (M4-C-3), never ticked, never blocking. The certificate's private key is held outside the repository in a protected GitHub environment of the release workflow (`.github/workflows/release.yml`) with required reviewers, and never appears in a log, artefact or record | D-4; impl.md sec. 9.2; SP-11 | DH-S-46 evidence; signature check; secret scan |
| M4-C-12 | Owner decision D-5 (`m4-python-package-names`, 2026-11-30): the DH-S-37 Python SDK is **not published to PyPI or any package index**. The only public channel for the wheel is the M4 GitHub Release. Because DH-S-39 (step 39.20 runs `DH-E-PYSDK-1..3`) must close **before** DH-S-46 may start, the wheel is proven before the public release exists, in three steps: (a) at DH-S-37 the step-37.5 Go tool builds the platform wheels in a release rehearsal of `.github/workflows/release.yml` (the DH-S-1 rehearsal path) and uploads them to a **draft, never-published GitHub Release** -- the *acceptance wheel*; (b) step 39.20 downloads that acceptance wheel onto the E7 clean machine as a user would, installs it, and records each wheel's file name and SHA-256 in the S39 evidence record; (c) at DH-S-46 step 46.4 attaches to the public release the wheels built by the same 37.5 tool from the release commit, and the S46 evidence record lists their SHA-256 beside the S39 ones. A change after S39 closes to the Python client (37.3, 37.4), the wheel tool (37.5) or the binary lookup (37.6) reopens step 39.20, which reruns against a fresh acceptance wheel before 46.4 is ticked; a change confined to the embedded Go binary (for example the 46.6 Windows signature) does not. S39 therefore never depends on S46. The draft release is deleted once 46.4 is ticked. The distribution name inside the wheel is an internal choice, not a public registration | D-5; impl.md sec. 9.2; impl.md DH-S-37 sequence (DH-S-1 release rehearsal) | DH-S-37, DH-S-39 and DH-S-46 evidence (wheel SHA-256 on both); release asset listing |
| M4-C-13 | Every outbound connection of M4 (providers, MCP, web fetch, vendor services, exporter, SSH) goes through `egress`; the off-switch stops every sender | SP-13; NG-7 | `DH-E-HOST-11`; TLS-proxy runs in DH-S-39 |
| M4-C-14 | Every external program (SSH helper, MCP server, plugin process, LibreOffice, ACP agent, Python) starts through `internal/world/subprocess` and is stopped as a tree | SP-12 | Composition tests; cleanup watchdog (S38) |
| M4-C-15 | Approvals stay one-shot; no approval rule is stored across sessions, including for MCP, plugins and subagents | NG-8; DH-ADR-16 | S29, S33, S34 local tests |
| M4-C-16 | Plugin and skill content comes only from local directories; an approved copy is digested before anything runs from it | DH-ADR-13 | S34 local tests; `DH-E-EXT-*` |
| M4-C-17 | Office features require an operator-installed LibreOffice at or above the minimum version; missing LibreOffice is a typed refusal, not a crash | DH-ADR-20 | `DH-E-MEDIA-*` |
| M4-C-18 | The composer is a rich-text island; attachments are chips inside the text like mentions | DH-ADR-21 (owner decision 2026-11-19) | DH-S-41 tests; `DH-E-UICHAT-*` |
| M4-C-19 | Each sandbox backend returns a typed denial report; the open debt `bash-sandbox.2` and `sandbox.3` is closed in S27, not carried | impl.md S27 debt list | S27 local tests; `DH-E-SANDBOX-2/3` |
| M4-C-20 | Replay never passes a row that needs a real model; a failed or unrun scenario is never rewritten as replay | M3-C-6; EV-1 | Acceptance index review |
| M4-C-21 | DH-S-47 rows describe the built product: each row is checked against a run, not copied from the debt register | impl.md DH-S-47 | DH-S-47 evidence |
| M4-C-22 | The gate stays 85% per package, no baseline, both lanes, on every M4 commit | QG-1..QG-4; DH-ADR-14 | `tools/harness-gate` |
| M4-C-23 | Several processes may share one home; the lease rule (SP-9) covers schedules, jobs and the watchdog | DH-ADR-12; SP-9 | S30, S38 tests; 30.8 |
| M4-C-24 | Decision D-7 (`m4-vendor-debt-g4`, 2026-11-30): `UP-DEBT-limit.packages.llm.llm-deepseek-account.4` (reasoning-effort levels not read from the vendor listing) and `protocol.ts:245` (vendor business codes) are published as DH-S-47 known-limit rows. No effort selector is exposed and vendor business codes surface as the generic provider error; neither mapping is claimed by any test, scenario or enabling-table entry. If either is not already among the 178 register rows, DH-S-47 adds it and records the new total | D-7; impl.md DH-S-35 debt list, DH-S-47 | DH-S-47 evidence; enabling table |

---

## 8. Identified risks

L = likelihood, I = impact (High, Medium, Low). No response relaxes a gate or turns a
failed or unrun scenario into a pass. architecture.md R-01..R-10 cover design-level risks; these are
delivery and scope risks.

| ID | Risk | L | I | Trigger | Mitigation (before) | Response (after) |
|---|---|---|---|---|---|---|
| M4-R-1 | **Size.** 227 steps, 170+3 deliverables, 124 scenario runs and 178+ published rows | H | H | Half of a slice's budget spent before its acceptance stage is built | Decision D-6: three implementation slices (sec. 3.4), each ending at an acceptance stage; four parallel lanes inside them | A slice that overruns is re-planned on its own; never mark a partial stage built; M4 is reached only when DH-S-48 closes |
| M4-R-2 | **M3 never closes.** Step 22.12 stays open, so DH-S-32, -39, -48 cannot be scored | M | H | 22.12 still open when the core lane is built | Build stages proceed (M4-C-1); track 22.12 as a blocking dependency | Escalate to the owner; M4 is reported "built, not reached" |
| M4-R-3 | **Windows certificate not provisioned in time** (policy settled by D-4) | M | H | DH-S-45 built with no certificate in the protected environment | Request the certificate at story start; build and dry-run the GitHub Release and Pages pipeline unsigned in a draft release | 46.6 stays open; M4 not reached; no unsigned public release |
| M4-R-4 | **macOS absent from the first public release** (D-2) | H | M | Users on macOS expect a build | Release notes and a DH-S-47 platform row state that macOS is not supported at M4; rows recorded `not run (macos-return-stage)` | If the owner returns macOS, add E2 macOS and Safari runs and macOS signing; nothing else changes |
| M4-R-5 | **Real-model access for key-only protocols** is limited to the D-3 exception (DH-S-32, DH-S-39 on an owner-approved machine) | M | M | The owner's key or machine is unavailable when `DH-E-LLM-2/-4` run | Schedule the D-3 runs with the owner; signed-in routes for every other E1 run | The required row has no pass, DH-S-32 stays open; the exception is never widened to guarded batches, CI or DH-S-48 without a new owner decision |
| M4-R-6 | **cgo creeps in** through pty or keychain modules (F-3) | M | H | A pinned module imports `C` | Choose pure-Go modules up front; cross-compile gate | Replace the module; never ship with cgo |
| M4-R-7 | **Tool endpoint unreachable inside a backend** (F-4), breaking `dsh tool call` from confined scripts | M | H | `DH-E-SANDBOX-5` fails on a backend | Prove early in S26/S27 local tests per backend | Disable script tool calls on that backend; record a platform limit row |
| M4-R-8 | **Sandbox weaker than claimed** on Windows (ACL) or a Linux variant | M | H | 27.9 or `DH-E-SANDBOX-2/3` shows an escape | Typed denial reports (M4-C-19); guarded 27.9 | Fail the stage; disable confinement claims on that platform; publish the limit |
| M4-R-9 | **Third-party credential leak** (vendor key, SSH key, signing key) into a log, record or child env | M | H | Secret scan or redaction test hits | SP-11; secrets supplied at run time; per-run proxy certificate | Rotate; scrub the record; add a regression test |
| M4-R-10 | **Environment availability** for E1..E7 (SSH host, vendor key, LibreOffice machines, ACP client, clean VMs, reference runner) | H | H | Preflight fails repeatedly | Inventory and request environments at story start using sec. 4.2 | Record `fail (preflight: <service>)` (TEC-5 rule 3); the stage stays open; escalate to the owner, who may only change a list by a recorded decision |
| M4-R-11 | **Vendor contract unknowns** (F-8): effort field and business codes; debt `llm-deepseek-account.4`, `protocol.ts:245` have no deliverable (gap G-4) | M | M | Users expect effort selection or specific vendor error texts | Decision D-7: both are carried as DH-S-47 known-limit rows (M4-C-24) | The rows say the mapping is not implemented; no test or scenario claims it works |
| M4-R-12 | **Browser engine differences** (import-map hash source, F-5; Safari model picker, Q3.3) | M | M | A DH-S-48 run fails in Firefox | Chromium lane as regression only; Firefox checklist early | Disable the affected control on that engine; publish the limit |
| M4-R-13 | **Unconfirmed defaults surface late** (M4-C-10) and force a persisted-format change after release | M | H | A default is changed after S23's export or fork headers are written | Owner confirmation before each stage | Version the format; a later release migrates; never silently rewrite |
| M4-R-14 | **Release irreversibility.** A defect found after DH-S-46 publishes | M | M | A DH-S-48 failure on the signed candidate | DH-S-48 runs on the candidate before announcing | Fix, re-sign a new candidate, re-run the failed scenarios; never patch a published asset |
| M4-R-15 | **Process leaks** from MCP servers, plugins, LibreOffice, SSH helpers, terminals | M | M | Cleanup watchdog finds orphans | SP-12; S38 watchdog; `t.Cleanup` (QG-5) | Fail the run; fix the stop path |
| M4-R-16 | **Spec inconsistencies** (sec. 11) block a stage mid-build | M | M | Two citations disagree | Record per DC-3; ask before the stage starts | Record both citations and the choice in the evidence record |

---

## 9. Assumptions

| ID | Assumption | If false |
|---|---|---|
| M4-A-1 | DH-S-22 will close within the life of this story (M3 reached) | M4-R-2 response |
| M4-A-2 | The build stages DH-S-12..DH-S-21 are built as their code and per-stage workflows suggest | Earlier stages are re-opened before the dependent M4 stage starts |
| M4-A-3 | The team can obtain E1..E7 except macOS (M4-C-3) | M4-R-10 response |
| M4-A-4 | Pure-Go modules exist for pty, keychain, SSH and yamux that pass RM-10 review | M4-R-6 response |
| M4-A-5 | The owner answers the remaining sec. 9.1 defaults before their stages and provisions the Windows certificate (D-4) | The stage waits (M4-C-10, M4-C-11) |
| M4-A-6 | 170 P1 deliverables is the right count (architecture.md sec. 1.1) | Recount from area specs; the DOD is per stage, not per count |

---

## 10. Questions answered by the owner

All seven questions raised in iterations 1 and 2 were answered by the owner on
2026-11-30. Each answer is recorded as decision D-n in sec. 0 and applied in the
sections named. No question of this spec is open.

| ID | Question | Answer (decision) | Applied in |
|---|---|---|---|
| `m4-entry` | Do acceptance stages wait for M3's 22.12? | **Wait for 22.12; build stages proceed meanwhile** (D-1) | M4-C-1; sec. 3.1 |
| `m4-macos-scope` | Does `macos-return-stage` stand for the first public release? | **Stands: macOS rows 'not run', macOS features disabled** (D-2) | M4-C-3; M4-DIS-7 |
| `m4-provider-credentials` | How are key-authenticated providers proven without API keys? | **Owner supplies a run-time key on an approved machine for DH-S-32/39 only** (D-3) | M4-C-4; M4-R-5 |
| `m4-signing-hosting` | Who supplies signing and hosting? | **Use GitHub Releases/Pages with Windows signing only** (D-4) | M4-C-11; M4-DOD-4 |
| `m4-python-package-names` | What naming should the Python SDK use? | **Do not publish; ship the wheel as a release asset only** (D-5) | M4-C-12 |
| `m4-story-split` | Keep M4 as one 13-point story or split it? | **Split into three: S23-S32, S33-S39, S40-S48** (D-6) | sec. 3.4; M4-R-1 |
| `m4-vendor-debt-g4` | How are the S35 G-4 debt items handled? | **Carry them as DH-S-47 known-limit rows** (D-7) | M4-C-24; M4-R-11 |

---

## 11. Inconsistencies found (recorded, not fixed; DC-2, DC-3)

| ID | Inconsistency | Citations | Choice taken here |
|---|---|---|---|
| M4-I-1 | The prompt says "following harness:DSH-M1"; impl.md entry lines need DH-S-22 closed (M3), which is not closed | Prompt; impl.md DH-S-32 and DH-S-39 entry; `[impl] DH-S-22 Record and M3 Closure (#383)` | Follow impl.md (M4-C-1); confirmed by decision D-1 |
| M4-I-2 | impl.md E1 says "The API key, as an environment variable of the job"; decision `models-signed-in-claude-copilot` forbids keys | impl.md sec. 7.1 E1; M1 decisions.md | Resolved by D-3: a run-time key only on an owner-approved machine, only for DH-S-32 and DH-S-39, never a CI job variable; every other run is keyless (M4-C-4) |
| M4-I-3 | impl.md sec. 7.1 E3 (SSH) lists stage 38 only, but guarded 28.3 and DH-S-39 remote steps need it | impl.md sec. 7.1; DH-S-28 entry | Treat E3 as needed by 28, 38, 39 |
| M4-I-4 | impl.md's DH-S-29 "Scenarios" prose says `DH-E-SUBAGENT-2` uses an SDK-child provider of DH-S-52 and runs in DH-S-58. Three sources disagree with it: step 32.9 and sec. 7.5's DH-S-32 row list it among the 17, and the scenario itself (subagent-team.md `DH-E-SUBAGENT-2`, "Given") uses "the in-process `subagent` tool (spawn provider only, so nothing beyond DH-D-SUBAGENT-4 is needed)" | impl.md DH-S-29 "Scenarios", step 32.9, sec. 7.5; areas/subagent-team.md sec. 9.2 | The area spec governs the scenario's needs: it has no S52 dependency, so it **runs and must pass in DH-S-32** (step 32.9; architecture.md TC-40..43). The S29 prose is treated as stale and reported to the owner as a pointer-line fix (DC-2) |
| M4-I-5 | architecture.md counts "170 P1 + 3 pulled forward" including DH-D-CORDIS-10, whose priority is not verified as P2 | architecture.md sec. 1.1; impl.md 38.1 | Count it as pulled forward until the area spec says otherwise |
| M4-I-6 | M5 tech-spec M5-Q-10 and M5-L-5 say DH-D-SUBAGENT-6 (the P1 delegation tools) is proven by `DH-E-SUBAGENT-7` at 54.7 and so should be disabled at M4. The area spec says otherwise: `DH-E-SUBAGENT-1` proves DH-D-SUBAGENT-4, -5 and -6 and runs in DH-S-32; `DH-E-SUBAGENT-7` proves DH-D-SUBAGENT-10, the P2 `isolation: worktree` option | M5 tech-spec sec. 2.3, sec. 8.3; areas/subagent-team.md `DH-E-SUBAGENT-1`, `DH-E-SUBAGENT-7`; architecture.md I-4 | Ordinary delegation (DH-D-SUBAGENT-6) is enabled once `DH-E-SUBAGENT-1` passes in DH-S-32. Only worktree isolation (DH-D-SUBAGENT-10) is disabled at M4 (M4-DIS-5). M5's documents should align |
| M4-I-7 | DH-S-23 says `DH-E-STORE-1` (feedback form) runs in DH-S-35, but sec. 7.5 lists `STORE-1` only under DH-S-16 and not under DH-S-35's guarded row | impl.md DH-S-23 "Scenarios"; sec. 7.5 | Run it in 35.7 alongside the listed three; the S35 batch is four scenarios and the guarded total 23 (sec. 3.2); OOS-3 excludes it |
| M4-I-8 | impl.md requires macOS runs (27.8 three OSes, DH-S-39, 46.5, Safari in DH-S-48); owner decision excludes macOS | impl.md; `macos-return-stage`; D-2 | M4-C-3: excluded rows recorded `not run (macos-return-stage)` |
| M4-I-9 | `test/harness/acceptance-index.yaml` says `built-through: DH-S-11` while stages through DH-S-21 have code and per-stage workflows | acceptance-index.yaml line 49; `.github/workflows/e2e-dh-s-*` | Not changed by planning; DH-S-23 starts by checking its entry stages |
| M4-I-10 | architecture.md TEC-5 rule 4 labels a macOS row `out of scope (macos-return-stage)`; the owner's answer to `m4-macos-scope` (D-2) says macOS rows are `not run` | architecture.md TEC-5 rule 4; D-2 | This spec uses `not run (macos-return-stage)` as an excluded (non-required) row; architecture.md should adopt the same label |

---

## 12. Coverage of the story description

| Element of the story description | Where handled |
|---|---|
| "clone deepseek harness" -- parity, not translation | sec. 1.1, sec. 1.2, NG-M4-1, NG-M4-2 |
| "given context in docs\harness ... design and impl doc" | Header source list; sec. 7.1 inherited families; sec. 11 |
| "i want you to follow impl" | sec. 3.1 entry rule, sec. 3.2 stages as written, M4-C-10, NG-M4-10 |
| "milestone M4 of dsh" -- parity on the main paths, first public release | sec. 1.2, sec. 2 outcomes, sec. 4.4 enabling rule, M4-DOD-1..10 |
| "impl.md stages DH-S-23 to DH-S-48" | sec. 3.2 (all 26 stages, 227 steps), sec. 4.2 (101 acceptance runs), sec. 5 (nothing past S48) |
| "following harness:DSH-M1" | sec. 1.1, sec. 3.1, sec. 7.1, M4-I-1, `m4-entry` |
| "Its tech spec is docs/stories/harness-DSH-M4/tech-spec.md" | This file |
| 13 story points | M4-R-1, sec. 3.4 slices (D-6) |
| Owner answers of 2026-11-30 | sec. 0 (D-1..D-7), sec. 10 |
