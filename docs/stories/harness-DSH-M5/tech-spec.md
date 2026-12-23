---
title: "dsh M5 -- later scope: tech spec"
storyId: "harness:DSH-M5"
doc: tech-spec
milestone: M5
stages: DH-S-49 .. DH-S-59
points: 13
---

# dsh M5 -- later scope: tech spec

> Story prompt (verbatim): "clone deepseek harness, given context in docs\harness of
> this repo, and design and impl doc, i want you to follow impl. This story is milestone
> M5 of dsh (impl.md stages DH-S-49 to DH-S-59), following harness:DSH-M1. Its tech spec
> is docs/stories/harness-DSH-M5/tech-spec.md."
>
> Story points: **13**.

This document states **what** M5 must deliver and **under which limits**: the problem,
the scope line, the non-goals, the hard constraints and the risks. It does not restate
the component design, the commit order or the scenario text; those live in the sibling
documents below and are cited by their IDs.

| Sibling | Owns | IDs this spec uses from it |
|---|---|---|
| [architecture.md](architecture.md) | Components, seams, data model, flows, invariants, Test & Environment Contract | C161..C243, INV-M5-1..17, M5-TC-01..58, TEC-1..TEC-5, R-1..R-11, O-1..O-5, I-1..I-10, decisions D-M5-1..D-M5-5 and the outcome vocabulary of its sec. 0.1 |
| `docs/stories/harness-DSH-M5/implementation-plan.md` | Commit order, per-step work items, gate wiring | Cited by stage and step number only |
| `docs/stories/harness-DSH-M5/e2e-scenarios.md` | Given/When/Then text of every `DH-E-*` scenario run in M5, and its run schedule | Cited by `DH-E-*` ID only |

The two siblings in code spans did not exist on this branch when this file was written.
A markdown link to a page that does not exist fails the `--panicOnWarning` site build
(`website/layouts/_markup/render-link.html`; architecture.md I-10), so they are named,
not linked.

Source documents (the requirements baseline). The **baseline write rule** of sec. 3.1
governs what this story may write under `docs/harness/`: it changes no requirement,
decision or stage text (DC-2), and it does write the four deliverables listed there
(generated known-limits pages, impl.md step ticks, library justifications, pointer lines):

- [docs/harness/impl.md](../../harness/impl.md) -- sec. 1.3 and 1.4 (vocabulary, rules),
  sec. 3.3 (milestone M5 row), sec. 3.4 (runtime prerequisites), sec. 4 (P2, 85
  deliverables), sec. 5 (stage index), stages
  [DH-S-49](../../harness/impl.md#dh-s-49) .. [DH-S-59](../../harness/impl.md#dh-s-59),
  sec. 7.1 (environments E1..E8), 7.2 (run procedure), 7.4 (guarded scenarios), sec. 9.1
  (unconfirmed defaults), 9.2 (open matters), 9.3 (facts only a run establishes),
  sec. 10.3 (held-open register H-15..H-20) and 10.4 (scope checks).
- [docs/harness/design.md](../../harness/design.md) -- outcomes DH-O-1..16, the security
  model (sec. 6), package families (sec. 4.2) and the decision records DH-ADR-1..41.
- `docs/harness/areas/*.md`, `docs/harness/libs/*.md` -- every `DH-D-*` deliverable,
  `DH-T-*` test and `DH-E-*` scenario named below.
- [docs/harness/debt/carried-host-ui-experimental.md](../../harness/debt/carried-host-ui-experimental.md)
  and `docs/harness/trace/ledger.jsonl` -- the 204 carried rows DH-S-59 publishes.
- [harness-DSH-M1/tech-spec.md](../harness-DSH-M1/tech-spec.md) -- the inherited constraint
  families NG, RM, QG, EV, SP, EN, DC.
- [harness-DSH-M4/tech-spec.md](../harness-DSH-M4/tech-spec.md) and
  [harness-DSH-M4/evidence/enabling-table.md](../harness-DSH-M4/evidence/enabling-table.md)
  -- the M4 hand-over: M4-DIS-1..8, whose "Lifted by" column cites **sec. 2.3 of this
  document** (M5-L-1..6). Section 2.3 therefore keeps its number and its IDs.

ASCII only (DC-6). "sec." means section. IDs new to this story carry the prefix `M5-`.

---

## 0. Decisions and vocabulary

### 0.1 Operator decisions in force for M5

The operator answered six questions. Five are recorded in full, with their architectural
effect, in [architecture.md sec. 0.1](architecture.md); the sixth (D-M5-6) was answered
after architecture.md was merged and is recorded here first. This table states only the
**requirement** each one places on M5. Every later section cites them as D-M5-n.

| ID | Question id | Decision | Requirement it places on M5 | Applied in |
|---|---|---|---|---|
| D-M5-1 | `m5-entry` | Build and gate-test M5 stages now; stage closures and DH-S-58 / DH-S-59 wait for DH-S-48 | Steps 49.1..57.12 may be built and merged on their `gate` rows before M4 is reached. No M5 stage closure, no counted guarded batch (50.9, 52.14, 54.7, 56.10) and no DH-S-58 or DH-S-59 run is recorded while DH-S-48 is open. A guarded run made earlier is a **rehearsal** and is re-run after DH-S-48 closes | sec. 2.6, M5-EV-1, M5-C-1, M5-R-1 |
| D-M5-2 | `m5-macos-scope` | Keep `macos-return-stage` | Every macOS part of an M5 scenario is recorded `not run (macos-return-stage)`; every M5 feature is disabled on macOS | sec. 4.2, M5-EV-4, M5-I-5 |
| D-M5-3 | `m5-cloud-and-vendor-credentials` | Only the signed-in Claude Code / Copilot routes; cloud scenarios stay open | No cloud account and no vendor API key is supplied. `DH-E-LLM-7`, `-8`, `-9` (58.1), `DH-E-STORE-4` (50.9) and `DH-E-CONNECT-8` (58.19) are recorded `open (credential policy)` in their stage evidence records and the M5 enabling table (the ledger is not changed, M5-W-8, M5-I-13); their features stay disabled. A scenario that needs only "a model" runs on the signed-in route | sec. 2.1, 4.2, M5-EV-4, M5-R-9 |
| D-M5-4 | `m5-pysdk-5-scope` | Accept the scope as written in the Python SDK area spec | DH-D-PYSDK-5 (a Python function offered to the model as a tool) is built in step 52.4 and done when `DH-T-PYSDK-14` and `DH-E-PYSDK-4` pass | sec. 2.1 M5-CAP-7 |
| D-M5-5 | `m5-external-environments` | Drop scenarios whose environment is unavailable | A scenario whose environment cannot be obtained is recorded `dropped (environment unavailable: <service>)` with its preflight record, leaves the DH-S-58 exit set and keeps its feature disabled. It is never `passed` and never `skip` | sec. 4.2, M5-EV-4, M5-R-2 |
| D-M5-6 | `m5-update-key` (M5-Q-14) | Defer: no production key in M5 | No production Ed25519 update key is created, stored or used during M5. No public M5 release carries `update.json`, `SHA256SUMS` or their `.sig`; on a public build `dsh update` reports "no update source". `dsh update`, the page's update notice and the automatic update check stay **disabled for public builds throughout M5**, even when the test-key scenarios pass. C243 is built and proven with the tag-gated test key only | sec. 2.1 M5-CAP-4, 2.3 M5-L-2/-5, 4.4 rule 5, M5-OPT-12, M5-C-5, M5-R-6, M5-A-4, M5-I-14 |

**Outcome vocabulary.** A guarded or DH-S-58 scenario ends in exactly one of five
outcomes, defined in architecture.md sec. 0.1: `passed`, `fail` / `fail (preflight:
<service>)`, `dropped (environment unavailable: <service>)` (D-M5-5), `open (credential
policy)` (D-M5-3), `not run (macos-return-stage)` (D-M5-2). Only `passed` enables a
feature, and only on the platform where it passed. `skip` is not an outcome.

**Owner decisions inherited unchanged.** `platforms-windows-wsl` (gate lanes Windows
native and Linux under WSL), `macos-return-stage`, `models-signed-in-claude-copilot`
(DH-ADR-41: providers arrive authenticated), `go-floor-1-27-4`, M4 D-3 (an owner API key
only for S32 and S39 runs; **not** extended to M5 by D-M5-3), M4 D-4 (GitHub Releases for
binaries, GitHub Pages for the website, Windows-only signing in the `release-signing`
environment, no macOS asset), M4 D-5 (Python wheel is a GitHub Release asset only).

**Still open.** No owner question is open. The last one, who holds the production
update-signing key (M5-Q-14), is answered by D-M5-6: deferred beyond M5.

### 0.2 Vocabulary

Terms of design.md sec. 2 and impl.md sec. 1.3 that every later section depends on.

| Term | Meaning in this spec |
|---|---|
| Experimental capability | A feature under `src/harness/internal/x/...`, one sub-package per feature, mounted as a **default-off entry** (design.md sec. 4.2). A stock installation composes none; an operator turns one on per installation in a configuration layer |
| Sender | A component that sends something off the machine **on the harness's own initiative**: telemetry, operational events, analytics, session-log contribution, the automatic update check, the client version, a cloud speech endpoint, an operator-added web translation provider (DH-ADR-9, -27, -32, -36). Off until the **user** turns it on; one off-switch stops them all |
| Explicit request | Something the user asked for directly: `dsh update`, a confirmed upload, a live share the owner created, a configured code-host status read. Not a sender; it still works with the off-switch set and says where it connects first (DH-ADR-27) |
| Build tag | A Go compile-time switch; code behind it is absent from the default binary. The three cloud credential components (S51) and the test update key (`dsh_testupdatekey`) are tag-gated |
| Built | As impl.md sec. 1.3 and sec. 1.4 rule 2: the deliverable's code is merged, its local tests pass under the gate runner on both lanes and its manual check is recorded; the step is then ticked in impl.md. Built never waits for a guarded or DH-S-58 scenario |
| Done | A **per-deliverable, per-platform** status, unchanged from inherited EV-2 and impl.md sec. 1.3 / sec. 1.4 rule 5: built, every held-open dependency closed, and **every** scenario that proves the deliverable `passed` on the platform claimed (or it is proven by local tests only). If **any** of its proving scenarios on that platform is `fail`, `dropped`, `open (credential policy)` or `not run`, the deliverable is **built, not done** there and stays disabled, however many of its other proving scenarios passed. Example: DH-D-CLI-8 is proven by `DH-E-ELECTRONUPDATER-1` and `-2` (impl.md sec. 10.4 S-3); if `-2` passes and `-1` is `dropped`, CLI-8 is built, not done. Excluded outcomes are never a route to done |
| Guarded batch complete | The completion rule for the guarded **batches** 50.9, 52.14, 54.7, 56.10 as units of a **stage closure** (used by sec. 2.2 DH-S-58 entry, M5-EV-1 and M5-DOD-4). It says nothing about whether any deliverable is done: that is decided only by "Done" above. A batch is complete when its **counted** run (after DH-S-48 closes, D-M5-1) gives every row exactly one outcome of sec. 0.1, every **applicable** row -- environment obtained and not excluded -- is `passed`, and every other row carries an **excluded outcome**: `not run (macos-return-stage)` (D-M5-2), `dropped (environment unavailable: <service>)` with its preflight record (D-M5-5), or `open (credential policy)` for `DH-E-STORE-4` only (D-M5-3). A `fail` makes the batch incomplete. An excluded row lets the batch, the stage and the milestone close; it leaves every deliverable it proves built, not done, and disabled (architecture.md M5-TC-13, sec. 0.1) |
| Closed | A stage whose evidence record is complete with no open step. Under D-M5-1 no M5 stage is closed before DH-S-48 is |
| Guarded scenario | A real-environment scenario whose defect could delete, restore over or take ownership of something; it runs inside its build stage on scratch data and test accounts, and that stage cannot close until its batch is complete in the sense above (impl.md sec. 7.4) |
| Rehearsal | A guarded run made before DH-S-48 closes (D-M5-1). Recorded, useful, and never counted toward a closure |
| Held open (H-n) | A deliverable built earlier against a later contract and done only at a named closing step. H-15..H-18 and H-20 close here; at M5 none remain (impl.md sec. 10.3) |
| Known limit | A carried ledger row (platform limit or scope boundary) published for operators. DH-S-59 publishes 204: 56 platform limits and 148 scope boundaries |
| Ownership vs access | Ownership decides who may remove a thing; access decides who may use it (x-forge-worktree.md sec. 6.3). M5 cleanup undoes only what the harness owns |
| Venue | Where a proof runs: `gate`, `browser-lane`, `guarded`, `acceptance` (architecture.md TEC-1) |

---

## 1. Problem statement

### 1.1 Reading the prompt phrase by phrase

| Phrase in the prompt | What it binds this story to |
|---|---|
| "clone deepseek harness" | dsh is the Go re-derivation of the DeepSeek-style agent harness specified in `docs/harness/`. "Clone" means behavioural parity on the paths impl.md names, re-derived per area spec; never a file-by-file translation and never format compatibility except where a deliverable says so (the one-way importers of STORE-10 and XINSPECT-7) |
| "given context in docs\harness of this repo, and design and impl doc" | design.md and impl.md are the authority. Stage entry lines, steps, manual checks, scenarios and exit evidence are inputs, not proposals (DC-2). A disagreement found while planning is recorded (sec. 8.4), not silently resolved |
| "i want you to follow impl" | Stage order and entry lines, the built-versus-done split, the guarded-scenario rule (sec. 7.4), the held-open register (sec. 10.3) and the M5 enabling rule (sec. 3.3) are followed as written, as modified only by D-M5-1..D-M5-6 |
| "milestone M5 of dsh" | impl.md sec. 3.3, row M5 "Later scope": **reached when DH-S-58 and DH-S-59 are closed**. Usable then: "cloud sign-ins, external agent runtimes, browser and computer use, worktrees, hooks, the inspector, live sharing, translation", the importer and `dsh update`. Enabling rule: every experimental capability stays a default-off entry, an operator turns one on per installation, and no scenario is placed after M5 |
| "impl.md stages DH-S-49 to DH-S-59" | Exactly eleven P2 stages: nine build stages (S49..S57), one acceptance stage (S58), one known-limits stage (S59). 123 numbered steps, three withdrawn by DH-ADR-41 (51.4..51.6). Nothing from DH-S-48 or earlier |
| "following harness:DSH-M1" | The story inherits M1's constraint families and decision log. impl.md's dependency order places M5 after **M4** (DH-S-48); M4 is not reached today (sec. 1.4), which D-M5-1 resolves |
| "Its tech spec is docs/stories/harness-DSH-M5/tech-spec.md" | This file. It also restores the target of the link in `harness-DSH-M4/tech-spec.md` line 44 and the "sec. 2.3" citation of the M4 enabling table |
| 13 story points | A budget for the whole later scope (81 deliverables, 61 scenario executions, 204 known-limit rows). Sec. 2.5 states how that budget is sliced; M5-R-3 states what happens if it runs out |

### 1.2 The problem in one paragraph

After M4, dsh is meant to be a signed public release with parity on the main paths.
What remains is the long tail upstream offers "under evaluation", plus features held
back by owner decision. Most of it is dangerous in a specific way: it **sends data off
the machine** (uploads, analytics, telemetry, cloud speech, web translation, the update
check), **acts on things the user owns** (branches and checkouts in the user's
repository, the `dsh` program file, sessions imported into a home, authorisations at
hosted services and code hosts), or **hands work to software this project does not
control** (Claude Code, Codex, ACP agents, OAR runtimes, Cua Driver, Chrome, language
servers). M5 must build these 81 deliverables so that each is **off until an operator or
user deliberately turns it on**, prove each against the real external thing it depends
on, undo only what the harness itself created, close the five held-open M4 parts,
publish every remaining limit of the host, UI and experimental areas, and do all of it
without weakening an M1..M4 guarantee -- while M4 itself is not yet reached (D-M5-1)
and several real environments and every cloud credential are unavailable by decision
(D-M5-3, D-M5-5).

### 1.3 Why it is hard

1. **It is the last milestone.** impl.md places no scenario after M5. A deliverable
   not `passed` here stays disabled with a reason; there is no later stage to absorb it.
2. **The proof is mostly external.** 46 of the 61 scenario executions run in DH-S-58
   against accounts, installed programs, a logged-in desktop, a second person's browser
   or a code host. impl.md sec. 7: "This product has no lab." The gate host has no
   docker and no services (architecture.md TEC intro), so the gate can prove behaviour
   only against bundled fakes (TEC-2).
3. **Several operations are irreversible.** An upload accepted by the vendor cannot be
   recalled; an authorisation left at a hosted service is a live credential; a binary
   swap killed between two renames can leave no binary at the original path; a wrong
   worktree cleanup deletes user work. These are exactly the 15 guarded scenarios.
4. **The entry is not met.** DH-S-48 is open and `built-through` is DH-S-11. D-M5-1
   lets M5 build now, so M5 code lands on seams that M4's unbuilt stages (S40..S47) may
   still change.
5. **It touches the framework again.** DH-S-49 changes `src/go` (cordis, loader) once
   more, after M1..M4 were built on it.
6. **New release responsibility.** `dsh update` needs signed update metadata, but the
   M4 publish step writes only a textual manifest and signs only `dsh.exe`; no signed
   `update.json` exists. The owner deferred the production key beyond M5 (D-M5-6), so
   C243 is built and proven with the test key only and `dsh update` is never enabled for
   public builds in this story.
7. **Size.** 13 points for 123 steps across 11 stages, 81 deliverables plus 4 closures,
   61 scenario executions over about eight environment groups and 204 known-limit rows.

### 1.4 Starting point in the repository (verified on this branch, commit `439f2520`)

| Fact | Value today | Consequence for M5 |
|---|---|---|
| Families under `src/harness/internal` | `agent archtest boot cli connect context delegate host human llm media program release schema session storage testkit tools ui util wire world` | M5 extends existing families (architecture.md sec. 2.1) and adds `internal/x/` and `internal/update`, neither of which exists |
| Shipped bundles `boot/profile/bundles` | `acp admin base core headless minimal offline optional sdk web` (`.yml`) | No `x.*.yml` exists; every experimental entry adds one, default-off (M5-OPT-1) |
| Gate tooling `tools/harness-gate` | `acceptance analyzers candidate closure guarded inputs lanes modcheck publish sandboxstatus ...` | The closure checker (C238) and the update-manifest publisher (C243) extend `closure` and `publish` |
| Acceptance index `test/harness/acceptance-index.yaml` | `built-through: DH-S-11` | No M5 scenario can be required by a credentialed run until it is raised; D-M5-1 |
| `docs/stories/harness-DSH-M4/evidence/DH-S-48.md` | "Closure status: open"; `harness-gate entry ... --stage DH-S-48 --scored` exits 1 with 10 blockers | M4 is not reached; M5 closures wait (D-M5-1) |
| `.github/workflows/release.yml` | Job `environment: release-signing` holds `DSH_SIGN_PFX` for Authenticode | No update-signing secret exists, and M5 adds none (D-M5-6) |
| `tools/harness-trace/limits.go` | 6 `plannedFeature` marks; `TestPlannedFeaturesAreNotShipped` fails once a marked package exists | Each M5 change that creates such a package removes its mark in the same commit (M5-C-9) |
| `docs/harness/trace/ledger.jsonl` | 204 rows with `"stage":"DH-S-59"`: 56 `platform-limit`, 148 `scope-boundary` | The S59 exit table is exactly these 204 unit IDs (sec. 8.4 M5-I-1 on the step counts) |

---

## 2. In scope

### 2.1 Capabilities: goal, deliverables, proof (A-B-C)

One row per thing a person can use at M5 (A), the impl.md steps that build it (B) and
what proves it (C), with its switch. "G" marks a guarded scenario run in its build
stage; the others run in DH-S-58. The "Gate proof" column cites architecture.md M5-TC
rows; each is satisfied in its own venue (gate, browser-lane or guarded; sec. 2.5).
**(open)**
marks a scenario fixed at `open (credential policy)` by D-M5-3.

| ID | Capability (what becomes usable) | Built by (steps) | Outcomes | Gate proof | Scenario proof | How it is switched on |
|---|---|---|---|---|---|---|
| M5-CAP-1 | Framework pieces and small tools: fiber-owned subscriptions and read-only accessors (CORDIS-6, -11), per-field three-way merge and mounted group files (LOADER-9, -14), `str_replace_editor` (FS-8), compaction read-back (CONTEXT-10), damaged-image set-aside (STORAGE-10), remote watching (SANDBOX-10), terminal location (CONTEXT-11), body-word mentions (CONTEXT-12), MCP prompt commands (CONNECT-10), model-backed vendor search (CONNECT-11), worksheet range image (MEDIA-7), generated TypeScript client (SDK-11), plugin-owned events (EXT-9) | 49.1..49.15 | DH-O-1, -2, -4, -5, -10 | M5-TC-01..06 | `DH-E-CONTEXT-6`, `DH-E-CONNECT-8` **(open)**, `DH-E-MEDIA-6` (58.19); the rest by local tests | Terminal location stays P2 and off (impl.md sec. 9.1); vendor search needs a vendor key and stays off (D-M5-3); the others follow their area's entry |
| M5-CAP-2 | Senders with consent: two typed report channels (HOST-6), shell usage counting (UICORE-9), session upload only after the user confirmed exactly what is sent (VIEW-9), session-log contribution (STORE-9, U-K1-11), feedback with a confirmed upload (HUMAN-10, H-15) | 50.1..50.4, 50.8 | DH-O-5, -7, -14 | M5-TC-07, -09, -10 | G: `DH-E-STORE-4` **(open)**, `DH-E-VIEW-4` (50.9); `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5` (58.2); `DH-E-HOST-12` (58.18) | Each data kind off until the **user** opts in; the off-switch stops all (M5-OPT-2). STORE-9 contribution stays off (D-M5-3) |
| M5-CAP-3 | Upstream session importer: a separate, one-way command for upstream format 4 | 50.5 | DH-O-5 | M5-TC-11 (golden) | G: `DH-E-STORE-3` (50.9) | An explicit command; a file it cannot map is refused whole (DH-ADR-11) |
| M5-CAP-4 | `dsh update` and the update notice on the page (CLI-8, WEBAPP-10), with signed update metadata produced at release time (C243) | 50.7 | DH-O-12, -14 | M5-TC-12 | G: `DH-E-ELECTRONUPDATER-2`, `DH-E-WEBAPP-3` (50.9); `DH-E-ELECTRONUPDATER-1` (58.2) | `dsh update` runs only when the user runs it; the automatic check is a sender, off (DH-ADR-32). **Disabled for public builds throughout M5** (D-M5-6): public builds report "no update source"; the test-key scenarios decide done per sec. 0.2 (every proving row passed on the platform) but never enable the feature |
| M5-CAP-5 | Workspace hand-off: "open in" an editor, terminal or file manager (HOST-9, UISIDE-9 / H-20); choosing a host directory; taking a file out of the page (UICHAT-9) | 50.6, 50.8, 57.10 | DH-O-12 | M5-TC-08, -45 | `DH-E-HOST-5`, `DH-E-UISIDE-4`, `DH-E-UICHAT-6` (58.3); `DH-E-HOST-10` (58.18) | Local owner only; absent away from the machine. The launched application is detached by design (INV-M5-17) |
| M5-CAP-6 | Cloud credentials: Bedrock with the AWS chain, Vertex with application-default credentials, Azure with Entra ID tokens; each reads credentials already on the machine and starts no sign-in | 51.1..51.3 (51.4..51.6 withdrawn, DH-ADR-41) | DH-O-8 | M5-TC-14 | `DH-E-LLM-7`, `-8`, `-9` (58.1) **(open)** | Behind a build tag, absent from the default binary and from every release (M5-OPT-4, D-M5-3) |
| M5-CAP-7 | External runtimes and extension points: `dsh` and ACP children (SUBAGENT-7, U-K1-4), Claude Code and Codex children (SUBAGENT-8), client-declared tools in Go and Python (SDK-7, PYSDK-5 per D-M5-4), protected MCP accounts and connectors (CONNECT-4, -9), language servers (CONNECT-5, U-K1-6), a model-written plugin attached to its own session (EXT-7, BOOT-10), harness inspection (EXT-8), background workflow jobs (PTC-6), the creator preset (BUNDLE-10), connection and job UI (UISET-7 / H-16, H-17; UIWORK-6 / H-18), OAR (XHOOKS-7) | 52.1..52.13, 55.7 | DH-O-2, -6, -7, -9, -10, -11, -13 | M5-TC-15..22, -34 | G: `DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5` (52.14); `DH-E-CONNECT-2`, `-4` (58.4); `DH-E-PTC-6`, `DH-E-UIWORK-2` (58.5); `DH-E-PYSDK-4` (58.6); `DH-E-SUBAGENT-4`, `-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1` (58.7); `DH-E-OAR-1`, `DH-E-XHOOKS-4` (58.8) | Client tools off until accepted (M5-OPT-5); attach only to the own session (DH-ADR-30); only `workflow` hands its token to a job (DH-ADR-29); OAR runs outside the sandbox and says so |
| M5-CAP-8 | Browser use (MEDIA-5, XCUA-2, -3), computer use through an operator-installed MCP provider (MEDIA-6, XCUA-1), dictation (XCUA-4, -5) | 53.1..53.7 | DH-O-1, -4, -7, -10, -12 | M5-TC-24..26 | `DH-E-MEDIA-4`, `DH-E-XCUA-2`, `-3` (58.9); `DH-E-MEDIA-5`, `DH-E-XCUA-1` (58.10); `DH-E-XCUA-4` (58.11) | Default-off entries; computer use only through an installed provider (DH-ADR-19); a cloud speech endpoint is a sender; no recogniser is fetched |
| M5-CAP-9 | Worktrees in and out (XFORGE-1), cleanup of owned checkouts only (XFORGE-2), `isolation: worktree` for a delegated child (SUBAGENT-10, U-K1-3), read-only change-request status through GitHub and GitLab CLIs (XFORGE-3..6, U-K2-12) | 54.1..54.6, 54.8 | DH-O-1, -3, -5, -7, -9, -10 | M5-TC-27..29 | G: `DH-E-XFORGE-1`, `-2`, `-3`, `-4`, `DH-E-SUBAGENT-7` (54.7) | `x.worktree` and `x.forge` entries off; `isolation: worktree` off by default; the UI shows status only (DH-ADR-38) |
| M5-CAP-10 | Hook runner and Claude Code / Codex hook files at nine points (XHOOKS-1, -2), automatic review (XHOOKS-3), verified webhooks and a GitHub-only listener (XHOOKS-4, -5), bounded agent loops (XHOOKS-6), agent terminals (XHOOKS-8) | 55.1..55.6, 55.8 | DH-O-3, -4, -6, -7, -9, -12, -13 | M5-TC-31..35 | `DH-E-XHOOKS-1`, `-2` (58.12); `DH-E-XHOOKS-3` (58.13); `DH-E-XHOOKS-5` (58.14) | Hooks confined unless `confine: none` per source (DH-ADR-31); the webhook listener serves nothing else |
| M5-CAP-11 | Inspector and HTTP capture (XINSPECT-1), profiles (XINSPECT-2), event reader (XINSPECT-3) and its two work views (UIWORK-2, -3), task tree and timed reports (XINSPECT-4, -5), recall (XINSPECT-6), vendor chat import (XINSPECT-7) | 56.1..56.9 | DH-O-2, -4, -5, -6, -12 | M5-TC-36..40 | G: `DH-E-XINSPECT-4` (56.10); `DH-E-XINSPECT-1`, `-2`, `-3` (58.15) | Default-off entries; timeline reports have a second visible switch (impl.md sec. 9.1) |
| M5-CAP-12 | Live sharing: one invited browser watches one session, read-only, with no relay (XSHARE-1..3) | 57.1..57.3 | DH-O-7, -12 | M5-TC-41, -42 | `DH-E-XSHARE-1`, `-2` (58.16) | `x.session-share` entry off; the owner creates each share (DH-ADR-37) |
| M5-CAP-13 | Translation seam, web provider and reasoning view (XMISC-1..3, U-K2-13), whole-conversation titles (XMISC-4), feature recommendations and two optional bundles (XMISC-5, -6), restart-needing settings in the browser (UISET-10), six more UI languages (UICORE-10) | 57.4..57.9, 57.11, 57.12 | DH-O-2, -4, -6, -8, -10, -16 | M5-TC-43, -44, -46 | `DH-E-XMISC-1` to `-4` (58.17) | Two optional bundles; web translation is specified and built but never mounted by a shipped layer (DH-ADR-36) |
| M5-CAP-14 | Known limits of the host, UI and experimental areas: 204 carried rows on the known-limits pages, regenerated by the second run of DH-D-TOOLCHAIN-10 | 59.1..59.15 | DH-O-14, -16 | M5-TC-53..55 | None (impl.md: no scenarios) | Documentation and in-product text only; nothing changes behaviour |

Cross-cutting gate rows: M5-TC-56 (no shipped profile composes an `x/` entry, a cloud
provider or the web translation provider), M5-TC-57 (architecture rules, C242), M5-TC-58
(entry and closure checker, C238).

**Count check.** 15 guarded (50.9: 5, 52.14: 4, 54.7: 5, 56.10: 1) + 46 in DH-S-58 =
**61 scenario executions**. Five are fixed at `open (credential policy)` by D-M5-3, so at
most **56 can pass**. Every step of S49..S59 appears in exactly one row above.

### 2.2 Stages

Entry lines are impl.md's, as modified by D-M5-1 (build now; close later). Exit evidence
is impl.md's, recorded in the format of impl.md sec. 7.3.

| Stage | Result (condensed) | Entry (impl.md) | Steps | Scenarios | Exit evidence |
|---|---|---|---|---|---|
| [DH-S-49](../../harness/impl.md#dh-s-49) | Four `src/go` changes as one tagged change, then eleven small P2 pieces | S48 closed (builds on S23, S25, S28, S34..S37) | 15 | 3 authored for S58 | Evidence record; existing `src/go` tests still pass |
| [DH-S-50](../../harness/impl.md#dh-s-50) | Opt-in senders, confirmed uploads, importer, `dsh update` and its notice, "open in"; closes H-15, H-20 | S48 closed. External: vendor upload endpoint and opted-in test account; real upstream sessions; a published release to update from | 9 | 5 guarded (50.9), one of them open (D-M5-3) | Proxy capture before and after consent; home before and after import; binary checksums before and after update; H-15, H-20 struck |
| [DH-S-51](../../harness/impl.md#dh-s-51) | Three cloud provider components behind a build tag | S35, S43. External: real cloud accounts (not supplied, D-M5-3) | 6 (3 withdrawn) | None guarded; 3 authored for S58 | Proof the default binary does not contain the three components |
| [DH-S-52](../../harness/impl.md#dh-s-52) | Process children, installed runtimes, client tools, MCP accounts, connectors, language servers, authored plugins, background workflows; closes H-16..H-18 | S25, S29, S31, S33, S34, S37, S43. External: Claude Code, Codex, an ACP agent, language servers, a hosted MCP service | 14 | 4 guarded (52.14); 10 authored for S58 | Version of each runtime; plugin directories before and after 52.14; authorisations listed by each hosted service; H-16..H-18 struck |
| [DH-S-53](../../harness/impl.md#dh-s-53) | Browser-use and computer-use seams and providers; dictation | S33, S41. External: Chrome; a computer-use MCP on a logged-in desktop; a speech recogniser | 7 | 6 authored for S58 | Process list after each run |
| [DH-S-54](../../harness/impl.md#dh-s-54) | Worktrees, owned-only cleanup, status registry and GitHub/GitLab providers, `isolation: worktree` | S13, S26, S41, S42, S52. External: Git; `gh`, `glab` signed in; scratch repositories | 8 | 5 guarded (54.7) | `git worktree list` and branch lists before and after; PRs and MRs closed and branches deleted at the hosts |
| [DH-S-55](../../harness/impl.md#dh-s-55) | Hooks, auto review, webhooks, loops, OAR, agent terminals | S27, S29, S30, S42, S43, S52. External: OAR with Node and one runtime; a GitHub repository that sends deliveries | 8 | 6 authored for S58 | Hook audit events of the manual check |
| [DH-S-56](../../harness/impl.md#dh-s-56) | Inspector, profiles, event reader, two work views, task tree, reports, recall, chat import | S38, S44, S49, S50, S52. External: a real vendor chat export | 10 | 1 guarded (56.10); 3 authored for S58 | Session list of the scratch home before and after each import |
| [DH-S-57](../../harness/impl.md#dh-s-57) | Live sharing, translation, titles, recommendations, remaining UI | S21, S23, S41, S42, S43. External: a second person's browser on another machine | 12 | 6 authored for S58 | Access-check table for the viewer principal |
| [DH-S-58](../../harness/impl.md#dh-s-58) | Every later capability against the real thing it depends on | S49..S57 built; guarded batches 50.9, 52.14, 54.7, 56.10 **complete** in the sense of sec. 0.2 (impl.md writes "passed"; M5-I-12) -- so the mandatory `open (credential policy)` row `DH-E-STORE-4`, macOS `not run` rows and `dropped` rows do not hold the entry; 51.6 withdrawn; S48 closed | 19 | 46 executed | One record per scenario; version of every external program; account class used, never the credential |
| [DH-S-59](../../harness/impl.md#dh-s-59) | 204 carried rows published as known limits; second run of DH-D-TOOLCHAIN-10 | S58 closed | 15 | None | Table of the 204 unit IDs against page, product surface and the test that asserts its text |

**Size facts.** 123 steps (3 withdrawn); **81 P2 deliverables built** (80 step-leading
`DH-D-*` IDs plus WEBAPP-10 in step 50.7; TOOLS-6 and UISIDE-9 were pulled into P1 stages
and LLM-10, UISET-5 were withdrawn by DH-ADR-41, which accounts for the rest of impl.md's
85); **4 held-open closures** (HUMAN-10, UISIDE-9, UISET-7, UIWORK-6); **61 scenario
executions**; **204 carried rows**. No stage exceeds 20 steps.

**Order and parallelism.** S49 first in its own module change (`src/go`). S50 and S51 run
beside it. S52, S53 and S57 need only M4 stages and run beside them. S54 and S55 need S52;
S56 needs S49, S50 and S52. Runtime prerequisites of impl.md sec. 3.4 (Git, Node for
OAR, Chrome, `gh`/`glab`, installed runtimes) never block a build stage; they block only
the scenario that needs them, which then ends `dropped` if the environment cannot be
obtained (D-M5-5).

### 2.3 What M5 lifts from M4's enabling restrictions

The M4 enabling table (`M4-DIS-1..8`) cites this section. A row becomes **eligible**
only when its proving scenarios `passed`, and only on the platforms where they passed
(impl.md sec. 1.4 rule 7). Eligible is not "on": experimental entries stay default-off
and senders stay off until the user opts in (M5-OPT-1, M5-OPT-2). macOS stays disabled
for every row (D-M5-2).

| ID | Restriction at M4 | Lifted by | Deliverables that become done | Caveat under the M5 decisions |
|---|---|---|---|---|
| M5-L-1 | Withdrawn by DH-ADR-41: vendor-account sign-in (`M4-DIS-1`); there is no sign-in to enable | None | None | -- |
| M5-L-2 | The host-status page's update path (`M4-DIS-2`) | `DH-E-WEBAPP-3`, step 50.9 | DH-D-WEBAPP-5 (and DH-D-WEBAPP-1, see M5-I-3) | Needs `service:published-release` built with C243 and the test key. Proves the code path; the public update path stays disabled through M5 (D-M5-6) |
| M5-L-3 | Held-open P1 parts (`M4-DIS-3`) | Closing steps 50.8 (H-15, H-20) and 52.13 (H-16, H-17, H-18) | DH-D-HUMAN-10, DH-D-UISIDE-9, DH-D-UISET-7, DH-D-UIWORK-6 | Closure records wait for DH-S-48 (D-M5-1) |
| M5-L-4 | P1 parts proven only together with P2 work (`M4-DIS-4`) | `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5` (58.2); `DH-E-UIWORK-2` (58.5) | DH-D-HOST-4, -5, -6 (impl.md sec. 10.4 S-4), DH-D-UISET-3, DH-D-HUMAN-10, DH-D-UIWORK-4, -6, -7 | A `dropped` proving row (D-M5-5) keeps the deliverable disabled |
| M5-L-5 | P2 features "not part of M4" (`M4-DIS-5`): a model-attached plugin, `isolation: worktree`, `dsh update` | `DH-E-BOOT-5` (52.14); `DH-E-SUBAGENT-7` (54.7); `DH-E-ELECTRONUPDATER-2` (50.9) and `-1` (58.2) | DH-D-BOOT-10; DH-D-SUBAGENT-10; DH-D-CLI-8, DH-D-WEBAPP-10. **Not** DH-D-SUBAGENT-6: ordinary delegation is proven by `DH-E-SUBAGENT-1` in DH-S-32 and was never disabled at M4 (M4-I-6, `M4-DIS-6` retired) | `dsh update` is **not** lifted for public builds in M5 (D-M5-6): public builds carry no `update.json` throughout M5. DH-D-CLI-8 is done only on a platform where **both** `DH-E-ELECTRONUPDATER-1` and `-2` (indexed with CLI-8, impl.md sec. 10.4 S-3) passed on test-key builds, and DH-D-WEBAPP-10 only where every scenario indexed to it passed; macOS, where `-2` is `not run`, stays built, not done. Done or not, they stay disabled for public builds (D-M5-6). The other two features of this row are lifted as normal |
| M5-L-6 | P0 deliverables whose last scenario runs in S58 (impl.md sec. 10.4 S-1) | The S58 batch | DH-D-HOST-4, DH-D-HOST-8, DH-D-UISIDE-8 | As M5-L-4 |

The M5 enabling table that records these per feature and platform is produced when
DH-S-58 closes (architecture.md O-5, C238); it lists every `dropped`, `open` and
`not run` feature as disabled, with its reason. A deliverable in the "become done"
column becomes done only under sec. 0.2 "Done": on a platform where every one of its
proving rows passed. A closed stage or a complete guarded batch does not make it done.

### 2.4 Work products in scope

1. **M5-W-1 Code** for the 81 deliverables of steps 49.1..57.12 and the four held-open
   closures, in the package each area spec names: `internal/x/...` for the experimental
   areas, `internal/llm/provider/...` behind the build tag, `internal/update`, the
   area's own package otherwise (architecture.md sec. 3.1). Plus the M5 tooling of
   architecture.md: the update-manifest publisher (C243), the entry and closure checker
   (C238), the `-site` option of `harness-trace limits` (C240), the test services of
   C241 and the architecture rules of C242.
2. **M5-W-2 Local tests** named in each deliverable's "Done when" line, on both gate
   lanes, with the coverage floor (QG-3) and no exemption list (QG-2), bound to the
   M5-TC rows (architecture.md TEC-4).
3. **M5-W-3 Manual-check records**, labelled `manual` (EV-3), verbatim from each stage
   (for example: with the sender off, attempt each upload; run `dsh update` beside a
   running host; delete a session whose worktree holds uncommitted work; request every
   state-changing route as a viewer). A manual check never ticks a scenario.
4. **M5-W-4 Guarded runs**: the 15 guarded scenarios of 50.9, 52.14, 54.7, 56.10 on
   scratch homes, scratch repositories and test accounts, each with its cleanup
   evidence. Before DH-S-48 closes they are rehearsals (D-M5-1).
5. **M5-W-5 Authored scenarios**: the 46 scenarios of DH-S-58 as `go test -tags
   scenario` tests under `test/scenario/...`, with their preflights, listed in the
   credentialed workflow's required list once `built-through` allows it.
6. **M5-W-6 The DH-S-58 batch**: one report, one record per scenario, by environment
   group (sec. 4), each ending in one outcome of sec. 0.1.
7. **M5-W-7 Known-limits pages** for the 204 rows of S59, regenerated by the second run
   of DH-D-TOOLCHAIN-10 and built into the documentation website (M5-TC-54).
8. **M5-W-8 Status bookkeeping**, using the conventions M1..M4 already use (the
   ledger carries no execution status, M5-C-13):
   - **Built** -> the step's checkbox in impl.md is ticked (`- [ ]` to `- [x]`, impl.md
     sec. 1.4 rule 2) and its row is added to the `## Steps` table (Step, Deliverable,
     Commit, Notes) of the stage evidence record
     `docs/stories/harness-DSH-M5/evidence/DH-S-NN.md`, the shape of
     `docs/stories/harness-DSH-M4/evidence/DH-S-48.md`. `harness-gate`'s
     `CheckBuiltThrough` (`tools/harness-gate/acceptance/impl.go`) keeps the
     `built-through:` marker of `test/harness/acceptance-index.yaml` equal to the last
     contiguous fully-ticked stage; M5 ticks do not move it while S12..S48 are unticked,
     and M5 never raises it by hand.
   - **Done** and every scenario outcome -> the `## Scenarios` section of the same
     evidence record, one line per scenario with its sec. 0.1 outcome, run identifier and
     evidence link; H-15..H-18 and H-20 are struck there; `Closure status:` and the
     `## ClosureRecord` change only under D-M5-1 (C238).
   - **`open (credential policy)`** rows (D-M5-3) are recorded in that `## Scenarios`
     section and in the M5 enabling table; the ledger row of the scenario is left as it
     is. This is how this spec reads architecture.md's "carried as an open ledger row"
     (M5-I-13).
9. **M5-W-9 The M5 enabling table**, counterpart of M4's, produced at S58 close.

### 2.5 Slicing the 13 points

The 13 points cover the whole later scope only if no slice waits on another longer than
its entry line demands. The story is cut into four slices along the stage families of
architecture.md R-2; each slice closes on its own rows, each in its own proof venue, and
can be reviewed alone.

| Slice | Stages | Lands | Can start | Done for the slice when (by venue; see below) |
|---|---|---|---|---|
| M5-SL-1 | S49, S50, S51 | `src/go` change; senders, uploads, importer, updater and C243; cloud providers | Now (D-M5-1) | **gate**: M5-TC-01..12, -14 on both lanes. **browser-lane**: render parts of M5-TC-08, -12. **guarded**: M5-TC-13 (50.9) rehearsed with cleanup evidence |
| M5-SL-2 | S52, S53, S54 | External children, client tools, connectors, LSP, authored plugins, background workflows; browser, computer, voice; worktrees and forge status | Now; S54 after S52 | **gate**: M5-TC-15..21, -24..29 on both lanes (M5-TC-16's Python half on the CPython lane). **browser-lane**: M5-TC-22 (browser-lane only), real-Chrome parts of M5-TC-24, -26, -29. **guarded**: M5-TC-23 (52.14) and M5-TC-30 (54.7) rehearsed |
| M5-SL-3 | S55, S56, S57 | Hooks, review, webhooks, loops, OAR, terminals; inspector, timeline, recall, chat import; sharing, translation, remaining UI | S55, S56 after S52 (S56 also S49, S50); S57 now | **gate**: M5-TC-31..46 on both lanes. **browser-lane**: M5-TC-41, -45. **guarded**: 56.10 (`DH-E-XINSPECT-4`, the guarded half of M5-TC-40) rehearsed |
| M5-SL-4 | S58, S59 | The real-environment batch, the enabling table, 204 known-limit rows | Only after DH-S-48 closes (D-M5-1) | **acceptance**: M5-TC-47..52, each scenario ending in one sec. 0.1 outcome (M5-TC-47 is `open (credential policy)`). **gate**: M5-TC-53..55 (M5-TC-55 also records its manual observed limit). **guarded**: counted re-runs of 50.9, 52.14, 54.7, 56.10. DH-S-58 and DH-S-59 closed |

Proof venues are those of architecture.md TEC-1, and a row is satisfied only in its own
venue (architecture.md TEC-4 "Venue" column):

- **gate** -- `go test ./...` and goldens on both lanes (`lanes/win.ps1`, `lanes/wsl.sh`);
  the only venue that closes a build step. A row passes only if it passes on both.
- **browser-lane** -- `.github/workflows/harness-browser-lane.yml` with hosted-image
  Chrome; a required check for UI steps, never a gate row; `browser.Require` fails,
  never skips. "Green on both lanes" never applies to it.
- **guarded** -- the operator-triggered batches 50.9, 52.14, 54.7, 56.10 on scratch
  homes and test accounts (impl.md sec. 7.4). Before DH-S-48 closes a run is a
  **rehearsal** (D-M5-1) and counts toward M5-DOD-2 only; the **counted** run is the
  re-run of M5-DOD-4.
- **acceptance** -- the DH-S-58 run (`DSH_BIN`, `DSH_REQUIRE_SCENARIOS`,
  `go test -tags scenario ./test/scenario/...`), only after DH-S-48 closes.

Cross-cutting rows M5-TC-56..58 are gate rows wired in M5-SL-1 and stay green through
every later slice. The commit order inside each slice is the implementation plan's.

### 2.6 Definition of done

Two levels are kept apart, because D-M5-1 separates building from closing.

**Build-complete (reportable now).**

- M5-DOD-1. Every step 49.1..57.12 (except the withdrawn 51.4..51.6) is built, and its
  proof is recorded in its own venue (sec. 2.5):
  - **gate, both lanes**: M5-TC-01..12, -14..21, -24..29, -31..46, and the cross-cutting
    M5-TC-56..58 (M5-TC-16's Python half on the CPython lane);
  - **browser-lane, required check**: M5-TC-22, and the browser parts of M5-TC-08, -12,
    -24, -26, -29, -41, -45;
  - **manual**: the step's manual check, recorded.

  The guarded rows M5-TC-13, -23, -30 and 56.10 are not gate rows and are covered by
  M5-DOD-2 (rehearsal) and M5-DOD-4 (counted run), never by this item.
- M5-DOD-2. Every guarded batch (50.9 = M5-TC-13, 52.14 = M5-TC-23, 54.7 = M5-TC-30,
  56.10 = `DH-E-XINSPECT-4`) has at least one **rehearsal** record with its cleanup
  evidence; a rehearsal never counts as a closure (D-M5-1).
- M5-DOD-3. A default build from that commit composes no `x/` entry, links no cloud
  vendor module, mounts no web translation provider and sends nothing from a fresh home
  (M5-TC-07, -14, -56).

**Milestone reached (the story's done).** All of the above, and:

- M5-DOD-4. DH-S-48 is closed, and every guarded batch is re-run after that as a
  **counted** run and is **complete** as defined once in sec. 0.2 ("Guarded batch
  complete"), the same rule as DH-S-58 (M5-DOD-5) and architecture.md M5-TC-13:
  - every **applicable** row -- one whose environment was obtained and which is not
    excluded below -- is `passed`; a `fail` blocks the stage closure until re-run;
  - the excluded outcomes are allowed and kept: `not run (macos-return-stage)` for macOS
    parts (the macOS third of `DH-E-ELECTRONUPDATER-2`, D-M5-2), `dropped (environment
    unavailable: <service>)` with its preflight record (D-M5-5, sec. 4.2), and
    `open (credential policy)` for `DH-E-STORE-4` only (D-M5-3);
  - every excluded row has its feature listed disabled in the M5 enabling table (sec.
    4.4); a stage whose applicable rows all pass closes even if some rows are excluded.
  - batch completeness is a **closure** fact, not a deliverable status: every deliverable
    with any proving row excluded, failed or unrun on a platform is recorded **built, not
    done** there (sec. 0.2 "Done"), even if its other proving rows passed and its batch is
    complete (M5-EV-9).
- M5-DOD-5. Every scenario of DH-S-58 has one outcome; every scenario left in the exit
  set has `passed`. `dropped`, `open (credential policy)` and `not run
  (macos-return-stage)` rows are recorded with their reason and their features listed
  disabled in the M5 enabling table; the deliverables they prove stay built, not done,
  on that platform while DH-S-58 and M5 still close. A `fail` blocks closure until re-run.
- M5-DOD-6. No held-open item remains (impl.md sec. 10.3: "At M5: none").
- M5-DOD-7. The S59 exit table maps all 204 ledger unit IDs to a page and, where there is
  one, a product surface and its asserting test; every row of
  `trace/fragments/K2.jsonl` is an anchor in the built site (M5-TC-53..55).
- M5-DOD-8. DH-S-58 and DH-S-59 evidence records read "closed"; M5 is reached.

If DH-S-48 never closes inside this story's budget, the story reports build-complete
with M5 **not reached**, and the remaining work is DH-S-58, DH-S-59 and the counted
guarded re-runs. It never reports M5 reached on rehearsal evidence.

---

## 3. Out of scope

| Excluded | Why | Where it lives |
|---|---|---|
| Everything of M1..M4 (DH-S-1..DH-S-48), including closing DH-S-48 | Entry prerequisite, not work of this story (D-M5-1) | Sibling stories |
| Turning any capability on for users | The milestone makes a capability eligible; the operator (entries) or the user (senders) decides | M5-OPT-1, -2, M5-NG-1 |
| Vendor OAuth sign-in (DH-D-LLM-10), the vendor-account panel (DH-D-UISET-5), `DH-E-HUMAN-4`, `DH-E-LLM-10` | Withdrawn by DH-ADR-41 (steps 51.4..51.6) | Not built; INV-M5-11 |
| Cloud accounts and a vendor API key for scenarios | D-M5-3 | `DH-E-LLM-7..9`, `DH-E-STORE-4`, `DH-E-CONNECT-8` recorded `open (credential policy)` in the stage evidence records and the M5 enabling table (M5-W-8) |
| macOS runs and macOS assets | `macos-return-stage`, D-M5-2, M4 D-4 | A later owner decision |
| A plugin registry, plugin download or auto-update | No deliverable (DH-ADR-13) | Not built |
| A native computer-use helper, a mandatory-update service, the Stagehand AI browser layer, a desktop application | Dropped by decision (impl.md sec. 4 "Not built"; DH-ADR-18, -19, -24) | Not built |
| Claude Code mods; action cards, personalised pages, the badge skill | Unconfirmed defaults to drop (impl.md sec. 9.1, I5 Q8, I5 Q10) | Not built unless the owner reverses them |
| A relay for live sharing; a viewer that acts | DH-ADR-37 | Not built |
| Code-host writes from the host or the UI | DH-ADR-38; the agent's own `gh`/`glab` under the tool pipeline is the only write path | Not built; INV-M5-9 |
| Shipping the web translation provider | DH-ADR-36: specified, built and tested, never mounted by a shipped layer | An operator configuration layer |
| New release hosting | M4 D-4: update artifacts are GitHub Release assets | -- |
| Fixing carried limits | DH-S-59 publishes them and changes no behaviour | Known-limits pages |
| Changing baseline requirements, decisions or stage text under `docs/harness/` (sec. 3.1, "never written") | DC-2; inconsistencies are recorded (sec. 8.4) | Owner |

### 3.1 Baseline write rule for `docs/harness/`

The requirements baseline is protected, not frozen. M5 writes exactly the paths below
under `docs/harness/`, each through the named mechanism and check; the ledger row is
listed because it is easy to mistake for a status store and is **not** written.
Everything else there is read-only to this story.

| Written by M5 | Path | How it is written | Checked by |
|---|---|---|---|
| Known-limits pages for the 204 S59 rows (M5-W-7, C240) | `docs/harness/limits/` (new pages beside the S47 set) | Generated by `tools/harness-trace limits`; never hand-edited | M5-C-10; M5-TC-53, M5-TC-54 |
| Step ticks (M5-W-8) | `docs/harness/impl.md`, the checkbox of steps 49.1..59.15 only | `- [ ]` to `- [x]` when the step is built (impl.md sec. 1.4 rule 2); the step text is not touched. A guarded or acceptance step (50.9, 52.14, 54.7, 56.10, 58.x) is ticked only when its batch is complete (sec. 0.2) after DH-S-48 closes | `CheckBuiltThrough` against `test/harness/acceptance-index.yaml`; the stage evidence record's `## Steps` table |
| Ledger (read-only to M5) | `docs/harness/trace/ledger.jsonl` and `docs/harness/trace/fragments/` | **Not written.** The ledger holds dispositions, not execution status: `Row` in `tools/harness-trace/ledger.go` has no status field and the merge re-serialises that typed `Row`, so a status key would be dropped. M5 reads it (S59 selects the `"stage":"DH-S-59"` rows; `ReadLedgerScenarios` reads `proves`) | `tools/harness-trace verify` on every commit (QG-9) shows the ledger unchanged by M5 |
| Library justifications for new third-party modules | `docs/harness/libs/<module>.md` (new files) | One file per module (cloud SDKs, production `chromedp`, `acp-go-sdk`, LSP framing), merged before the module is imported | M5-C-3; `modcheck`; RM-10 |
| Pointer lines | Any `docs/harness/*.md` | A single line pointing to an M5 evidence record or plan section; no requirement text changes | Review (DC-2) |

**Never written** by this story: the text of any `DH-D-*`, `DH-T-*` or `DH-E-*` item,
any `DH-ADR-*` decision, any stage's entry, step text (only the checkbox state changes) or exit evidence in impl.md, the ledger, the
outcomes of design.md, the decisions of the debt register, and the unconfirmed defaults
of impl.md sec. 9.1 (an owner change to a default is recorded in the stage's evidence
record, M5-EV-8). Held-open items (H-15..H-18, H-20) are struck in the stage evidence
records under `docs/stories/harness-DSH-M5/evidence/`, the way M4 recorded its strikes
(`docs/stories/harness-DSH-M4/evidence/`), not in impl.md. A conflict found in the
baseline is recorded in sec. 8.4 and raised to the owner, never fixed in place.

---

## 4. Real-environment acceptance

### 4.1 How a run proceeds (impl.md sec. 7.2, applied)

1. **Entry check.** C238 (`tools/harness-gate/closure`) refuses a counted guarded batch,
   a DH-S-58 run or a DH-S-59 run while DH-S-48 is open (D-M5-1, M5-TC-58). A run made
   anyway is recorded as a rehearsal.
2. **Identify the build.** Record source commit, binary checksum and embedded version. A
   scenario never builds its own binary. A run that needs a tagged build (the test
   update key, the cloud providers) records that build's checksum separately.
3. **Preflight.** Every provided service of architecture.md TEC-3 has a named preflight.
   A preflight that fails on an environment that **was** obtained records `fail
   (preflight: <service>)`; an environment that **could not be obtained** records
   `dropped (environment unavailable: <service>)` with the preflight record (D-M5-5).
   Never `skip`.
4. **Run.** On the environment's machine:
   `DSH_BIN=<built dsh> DSH_REQUIRE_SCENARIOS=<ids> DSH_SCENARIO_REPORT=<file> go test -tags scenario -run '<pattern>' -count=1 ./test/scenario/...`.
   A listed scenario that skips or does not run fails the job. Each scenario creates its
   own scratch home and never touches the tester's.
5. **Deadlines.** A scenario that reaches its deadline has failed. Starting values
   (impl.md: "Inference: not measured"): accounts and model routes 15 min per scenario /
   2 h per job; external programs 15 min / 2 h; browsers 10 min per browser / 2 h; OS
   machines 20 min / 3 h per variant; other parties' software 30 min / 4 h.
6. **Report.** One record per scenario (impl.md sec. 7.3) with one outcome of sec. 0.1;
   one report per acceptance stage; guarded runs attach to their build stage's record.
7. **Cleanup.** Each scenario runs its own Cleanup. If cleanup fails the run keeps the
   scratch home, the fatal report, the process list and the session exports, marks the
   scenario `fail`, and restores the baseline by the environment's own means (sec. 4.2).

Credentialed runs happen on schedule, on pushes to `main` and on manual dispatch, never
on a pull request from a fork (QG-10).

### 4.2 Environment groups and their expected disposition

DH-S-58 runs **by environment group** so each account or program is set up once
(impl.md DH-S-58 "Sequence"). impl.md environment IDs are in brackets; the `service:*`
names are those of architecture.md TEC-3, where each preflight is defined. The
"Expected disposition" column states what the M5 decisions already fix; every other row
can only be `passed` or `fail` once its environment is obtained.

| ID | Environment | Needed by | TEC-3 services | Expected disposition | Cleanup and recovery |
|---|---|---|---|---|---|
| M5-ENV-1 | Cloud accounts [E1, E6]: AWS, Google Cloud, Azure Entra | 58.1 | `service:aws-account`, `service:gcp-project`, `service:azure-deployment` | **`open (credential policy)`** for all three (D-M5-3); LLM-7..9 stay build-tagged and unreleased | Nothing is created in any cloud account |
| M5-ENV-2 | Senders and collectors [E6]: recording collector, TLS-intercepting proxy with a per-run CA, vendor upload endpoint with an opted-in test account | 50.9, 58.2, 58.17, 58.18, 58.19 | `service:recording-collector`, `service:tls-proxy`, `service:vendor-upload-endpoint`, `service:web-translation-endpoints` | `DH-E-STORE-4`, `DH-E-CONNECT-8` **`open (credential policy)`** (no `service:vendor-key`); a web translation provider that refuses or is unreachable makes its steps `dropped` (architecture.md TEC-3) | Delete proxy CA, capture (it holds session text) and home. An upload accepted by the vendor cannot be recalled: test sessions hold synthetic text only (M5-Q-5) |
| M5-ENV-3 | Update channel [E2]: candidates N and N+1 built with C243 and `dsh_testupdatekey`, a private feed with request logging, tampered and foreign-key copies; Windows and Linux machines | 50.9, 58.2 | `service:published-release`, `service:windows-host`, `service:linux-wsl` | macOS third of `DH-E-ELECTRONUPDATER-2` **`not run (macos-return-stage)`** (D-M5-2, M5-I-5); the rest `passed` or `fail` | Stop the host; remove feed, directories and test key. A swap killed between renames leaves the previous binary beside it under its known name; it is renamed back and the listing kept |
| M5-ENV-4 | Installed runtimes and servers [E4, E8]: Claude Code, Codex, an ACP agent, OAR with Node 24+ and one runtime, `gopls` and a TypeScript language server, a hosted OAuth MCP service, CPython 3 with `pip`, LibreOffice, tmux | 52.14, 54.7, 58.4..58.8, 58.19 | `service:claude-code`, `service:codex`, `service:acp-agent`, `service:oar-node`, `service:language-servers`, `service:hosted-oauth-mcp`, `service:python-runtime`, `service:libreoffice`, `service:tmux`, `service:mcp-confined` | Any not obtained: `dropped` (D-M5-5). Untested OAR runtimes are listed as untested (impl.md F-10) | Delete scratch homes and plugin directories; revoke the hosted authorisation and list authorisations; process list shows no child left |
| M5-ENV-5 | Desktop automation [E5, E8]: an installed stable Chrome; a computer-use MCP (Cua Driver) on a logged-in, unlocked desktop with OS permissions; a speech recogniser | 58.9..58.11 | `service:chromium`, `service:computer-use-desktop`, `service:speech-recogniser` | macOS-only drivers **`not run`** (D-M5-2); a desktop not obtained: `dropped` | Fresh browser profile deleted; no browser process after host stop; desktop session logged out |
| M5-ENV-6 | Code hosts and repositories [E2, E6, E8]: Git; `gh` and `glab` signed in by the tester; scratch repositories locally and at github.com and gitlab.com; a GitHub repository whose deliveries reach the listener | 54.7, 58.13 | `service:git`, `service:github-test-repo`, `service:gitlab-test-repo`, `service:github-delivery-repo` | Any not obtained: `dropped` | `git worktree list` and branch lists compared with before; PRs and MRs closed and branches deleted; webhook and tunnel removed; any `uncertain` worktree row reported with its Git commands, never acted on |
| M5-ENV-7 | Browsers and a second person [E5]: Chromium for owner and viewer on two machines; the host's own machine with desktop applications | 50.9 (`DH-E-WEBAPP-3`), 58.3, 58.5, 58.16, 58.18 | `service:second-machine-browser`, `service:chromium`, `service:host-desktop-apps` | macOS rows of `DH-E-HOST-10` **`not run`**; a second machine not obtained: `dropped` | Stop or let expire every share; delete fresh profiles; viewer browser-session rows shown gone |
| M5-ENV-8 | Foreign data [E8]: real upstream format-4 and older sessions; a real vendor chat export | 50.9 (`DH-E-STORE-3`), 56.10 | `service:upstream-sessions`, `service:vendor-chat-export` | Not obtained: `dropped`, and the importer stays proven by golden only (M5-TC-11, -40) | Scratch home and its session list before and after each import are kept; the home is deleted |

### 4.3 Ownership, failure, rollback and cleanup

**Created** means the harness made it in this run; **entered** or **shared** means a
user or another session owns it; **uncertain** means a crash left an operation half
done, and nobody acts on it until a person decides.

| Resource | Harness owns | Harness does not own | On failure | Never |
|---|---|---|---|---|
| Worktree and branch (XFORGE-1, -2, SUBAGENT-10) | A checkout whose session's own log holds its creation | A worktree another session created and this one entered; anything that existed before; any branch except an isolated child's branch still at its base commit | A journal row is written before the first Git command; rollback undoes only what its row created; a dead host's running rows become `uncertain` and are reported (INV-M5-16) | A forced remove; deleting a dirty checkout; deleting a user branch |
| Program file (`dsh update`, CLI-8) | The downloaded archive (deleted at command end) and the kept previous copy (removed after the new version first starts) | A binary a package manager installed or one in a read-only location: refused | A failed swap renames the previous file back; a running host keeps its image and the page says a restart is pending (INV-M5-3) | Swapping on a host's request (no HTTP route starts a download); accepting metadata not signed by the configured key |
| Upload (VIEW-9, HUMAN-10) | The authorised preview and its digest | What the vendor already accepted | A changed redactor set or digest ends `needs-reconfirmation` with nothing more sent; the off-switch cancels (INV-M5-2) | Sending a record outside `0..through` of the authorised preview |
| Live share (XSHARE-1..3) | The share binding, viewer browser-session rows, audit rows | What the viewer already saw | Stop or expiry ends the viewer's streams and deletes its row; a host restart ends every share | A share without a visible owner badge; a viewer that prompts, answers or uploads (INV-M5-10) |
| Cloud tokens (LLM-7..9) | Nothing stored: each component reads a token from the chain already on the machine | The cloud account, its resources and the chain's credentials | A missing credential fails with `llm/missing-credential` before any I/O; no other route is tried | Starting a sign-in; a credential in a log, page or record (INV-M5-14) |
| Hosted authorisations (CONNECT-4, -9, UISET-7) | The authorisation this run created | The hosted service's data | Revoked in Cleanup; the service's own list is the evidence | Leaving an authorisation behind silently |
| Imported sessions (STORE-10, XINSPECT-7) | Sessions written into the scratch home | The source files | A file that cannot be mapped is refused whole; nothing partial is written (INV-M5-4) | Importing into a tester's real home |
| Model-written plugin (EXT-7, BOOT-10) | The approved copy and the session attachment | The profile and other sessions | Detach drops the attachment; the approved copy is dropped in Cleanup | A durable profile change by the model (INV-M5-7) |
| Child processes (S52, S53, S55) | Every owned child in a `Registry` | Detached "open in" applications (INV-M5-17) | Stop, cancel or host exit leaves no owned child (INV-M5-5) | Treating a detached application as a leak, or leaving an owned child |

### 4.4 The M5 enabling rule

Quoted from impl.md sec. 3.3, row M5: every experimental capability stays a default-off
entry (design.md sec. 4.2); an operator turns one on per installation. No scenario is
placed after M5. Applied here, with the decisions:

1. A feature is **eligible** on a platform only when every proving row there `passed`.
2. A `fail`, `dropped`, `open` or `not run` proving row keeps it **disabled** on that
   platform, with the row named as the reason in the M5 enabling table.
3. macOS is disabled for every M5 feature (D-M5-2).
4. LLM-7..9, STORE-9 contribution and vendor search (CONNECT-11) are disabled at M5
   whatever their gate rows say (D-M5-3).
5. `dsh update` (CLI-8), the page's update notice and update path (WEBAPP-10,
   WEBAPP-5) and the automatic update check are **disabled for public builds through
   all of M5** (D-M5-6), whatever `DH-E-ELECTRONUPDATER-1`, `-2` and `DH-E-WEBAPP-3`
   show. Those scenarios run on test-key builds. Where every proving row of a deliverable
   passed on a platform they make it done there (sec. 0.2), and where any is excluded
   it stays built, not done; in neither case is it enabled. The M5
   enabling table lists the features as "disabled: no production update key (D-M5-6)".
6. Eligible is not on: no M5 change alters a shipped default (M5-NG-1).

---

## 5. Non-goals

The M1 non-goals [NG-1 to NG-12](../harness-DSH-M1/tech-spec.md) hold unchanged. The
ones M5 is most likely to drift into:

| ID | Non-goal | Decision | What it rules out in S49..S59 |
|---|---|---|---|
| NG-4 | cgo in the shipped binary | DH-ADR-15 | Cloud credential chains, the speech provider and the update verifier must be pure Go or external processes |
| NG-6 | An embedded interpreter | DH-ADR-8 | OAR's Node and Playwright or Chrome DevTools MCP run as operator-installed programs, never inside `dsh` |
| NG-7 | Data leaving the machine by default | DH-ADR-9, -27, -32 | Every M5 sender ships off; no milestone, bundle or recommendation turns one on |
| NG-9 | Durable configuration changed by the model | DH-ADR-30 | `plugin_manager` attaches to the own session only; the recommendations tool names a feature and an owner switches it on |
| NG-10 | A stronger security claim than design.md sec. 6 | design.md sec. 3.3 | OAR and Chrome run unconfined and say so; `confine: none` hooks are stated as unconfined |
| NG-12 | A desktop shell | DH-ADR-18 | Computer use and "open in" never add a native window toolkit |
| M5-NG-1 | A milestone that switches a feature on | impl.md sec. 3.3 | No M5 step changes a shipped default; S59 changes no behaviour |
| M5-NG-2 | A relay, a viewer that acts, or a UI that writes to a code host | DH-ADR-37, -38 | No relay protocol; no merge, comment or create control |
| M5-NG-3 | An update applied without the user running `dsh update` | DH-ADR-32, CLI-8 | No background install, no mandatory-update service, no swap of a package-manager binary |
| M5-NG-4 | A model-vendor sign-in of any kind | DH-ADR-41 | No sign-in flow, callback route or account credential kind (INV-M5-11) |
| M5-NG-5 | Reporting a scenario as passed on anything but a real run | EV-4; D-M5-3, D-M5-5 | A golden, a fake, a rehearsal, a manual check, a `dropped` or an `open` row never ticks a scenario |

---

## 6. Hard constraints

### 6.1 Inherited from M1..M4

RM-1..RM-10, QG-1..QG-10, EV-1..EV-5 and EV-7, SP-1..SP-14, EN-1..EN-6 and DC-1..DC-6 of
the [M1 tech-spec](../harness-DSH-M1/tech-spec.md) hold, as do the M4 constraints that
survive the release ([M4 tech-spec sec. 7](../harness-DSH-M4/tech-spec.md)). Three apply
with M5 specifics:

- **RM-1** -- the four S49 changes to `src/go` (CORDIS-6, -11, LOADER-9, -14) are one
  tagged change of that module, made first (impl.md S49 "Sequence").
- **SP-12** -- every external runtime, hook, `gh`/`glab`, language server and speech
  program starts through the one spawn path, is owned in a `Registry` and is stopped as
  a tree. The only exception is the detached "open in" launch of `host/openpath`
  (INV-M5-17).
- **EN-3** -- every credential (not only a model key) is supplied at run time and never
  written to a record, a log, a page or a capture (INV-M5-14).

EV-6 (real APIs only in manual checks) was an M1 rule and does not apply: M5 reaches real
services through scenarios, under D-M5-3.

### 6.2 Default-off and opt-in rules

| ID | Rule | Source | Checked by |
|---|---|---|---|
| M5-OPT-1 | Every experimental capability is a default-off entry with its own `x.*.yml` bundle; an operator turns it on per installation. No shipped profile composes one | impl.md sec. 3.3; design.md sec. 4.2 | M5-TC-56 golden; `DH-E-HOST-3` |
| M5-OPT-2 | A sender is never enabled by a milestone. Each data kind is a visible setting off until the user turns it on; one off-switch stops every automatic sender. M5 wires its senders into the existing `host/sharing` registry and adds, removes or reorders no row of `sharing.Senders()` | DH-ADR-9, -27, -32, -36; architecture.md sec. 4.1 | M5-TC-07 (13-row golden); `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HOST-12` |
| M5-OPT-3 | Explicit requests are not senders: `dsh update` and its `--check` run with the off-switch set and print the address first; a share the owner created stays up; a configured status read still runs. The settings page says the switch is not a network kill switch | DH-ADR-27 | M5-TC-07, -12, -42 |
| M5-OPT-4 | Cloud credential components are behind a build tag, absent from the default binary and from every M5 release (D-M5-3). No component asks a person to sign in to a model vendor | DH-ADR-25, -41 | M5-TC-14 (`go list -deps` golden, catalogue golden) |
| M5-OPT-5 | Client-declared tools are off until accepted; a connector's skill set comes from a local directory only | impl.md sec. 9.1 (I3 Q5, I2 Q11) | M5-TC-16, -17 |
| M5-OPT-6 | A hook is confined under the resolved sandbox policy unless the operator writes `confine: none` for that hook source; the OAR bridge needs Node, runs outside the sandbox and says so | DH-ADR-31; impl.md sec. 9.1 (I5 Q14) | M5-TC-31; S55 manual check; `DH-E-XHOOKS-1` |
| M5-OPT-7 | A webhook delivery is parsed only after its signature verifies, on a listener that serves nothing else; one delivery starts at most one session, with the configured preset | DH-D-XHOOKS-4, -5 | M5-TC-33; `DH-E-XHOOKS-3` |
| M5-OPT-8 | A live share is created by the owner for one session, ends on time, is always visible to the owner, and gives the viewer exactly the five viewer operations of that session | DH-ADR-37 | M5-TC-41, -42; S57 access table |
| M5-OPT-9 | `isolation: worktree` is off by default; nothing is merged, fetched or pushed automatically | DH-ADR-40 (U-K1-3) | M5-TC-27; `DH-E-SUBAGENT-7` |
| M5-OPT-10 | Only `workflow` may hand its call token to a job, and only while that job lives; a stopped job's token is refused | DH-ADR-29 | M5-TC-20 (catalogue test); `DH-E-PTC-6` |
| M5-OPT-11 | Every request M5 makes to a model or a sender on its own initiative (automatic review, timeline reports, translation, vendor search) is in the session log before it is sent | INV-M5-15 | M5-TC-05, -32, -39, -43 |
| M5-OPT-12 | `dsh update`, the page's update notice and update path, and the automatic update check stay disabled for public builds through all of M5; a passing test-key scenario never enables them | D-M5-6 | sec. 4.4 rule 5; M5 enabling table; M5-C-5 release evidence |

### 6.3 Evidence rules specific to M5

| ID | Rule | Source |
|---|---|---|
| M5-EV-1 | A guarded scenario runs in its build stage on scratch homes, scratch repositories and test accounts only; the stage cannot close until the batch is complete (sec. 0.2 "Guarded batch complete"; M5-DOD-4); before DH-S-48 closes it is a rehearsal and is re-run afterwards | impl.md sec. 7.4; D-M5-1 |
| M5-EV-2 | In DH-S-58 no manual check counts | impl.md DH-S-58 |
| M5-EV-3 | Each record names the version of every external program and the account class used, never the credential; the evidence lint of C238 greps for secret shapes | impl.md DH-S-58 exit evidence; TEC-5 rule 6 |
| M5-EV-4 | Every guarded and DH-S-58 scenario ends in exactly one outcome of sec. 0.1. `dropped` needs the preflight record of the unobtainable service; `open (credential policy)` is allowed only for the five D-M5-3 scenarios; `not run (macos-return-stage)` only for macOS parts. `skip` is never recorded | D-M5-2, -3, -5; TEC-5 rules 2, 5, 7 |
| M5-EV-5 | A `service:*` contract row is never satisfied by an inline literal, a mocked string or a hard-coded response; ephemeral services are only those of architecture.md TEC-2 | TEC-5 rule 3 |
| M5-EV-6 | Equality and "unchanged" claims (profile after attach, default build dependencies, viewer access table, importer output, shipped bundles, the 13-row sender table, the S59 exit table) are proven by committed goldens | TEC-5 rule 4 |
| M5-EV-7 | A pass proves the tested build, inputs, OS, browser, runtime version and account class only. Untested OAR runtimes and untested versions are listed as such on the known-limits pages | impl.md sec. 1.4 rule 7, sec. 9.3 F-10 |
| M5-EV-8 | Before each stage starts, the unconfirmed defaults impl.md sec. 9.1 names for it are adopted as written (architecture.md O-4) unless the owner changes them: U-K1-11 at S50; cloud behind a tag at S51; I3 Q5, I2 Q11, U-K1-4 at S52; I5 Q13 at S53; U-K2-12 at S54; I5 Q8, I5 Q14 at S55; I5 Q12 at S56; I5 Q10 at S57. A change is recorded in the stage's evidence record | impl.md sec. 9.1; DC-4 |
| M5-EV-9 | Closure and done are recorded separately. A stage's `## ClosureRecord` may read "closed" with excluded rows (sec. 0.2 "Guarded batch complete", M5-DOD-5), but its `## Scenarios` section marks a deliverable done on a platform only when **every** scenario proving it passed there; any other outcome on any of them leaves it "built, not done" with that row named. No count of passes elsewhere overrides one outstanding row (example: CLI-8 with `DH-E-ELECTRONUPDATER-2` passed and `-1` dropped is built, not done) | inherited EV-2; impl.md sec. 1.3, 1.4 rule 5 |

### 6.4 Engineering constraints of M5

| ID | Constraint | Source | Checked by |
|---|---|---|---|
| M5-C-1 | No M5 stage closure, counted guarded batch, DH-S-58 run or DH-S-59 run is recorded while DH-S-48 is open | D-M5-1 | M5-TC-58 (C238) |
| M5-C-2 | Gate lanes are Windows native (`lanes/win.ps1`) and Linux under WSL (`lanes/wsl.sh`); a gate row passes on both or it fails | `platforms-windows-wsl` | Lane runs |
| M5-C-3 | Go floor 1.27.5 (1.27.4 until 2026-12-11, raised for the `govulncheck` findings named in the plan's P-8); pure Go in the shipped binary (no cgo, NG-4); each new third-party module (cloud SDKs, `chromedp` in production, `acp-go-sdk`, LSP framing) has a `docs/harness/libs` justification before it is imported | `go-floor-1-27-4`; RM-10 | `modcheck`; M5-TC-57 |
| M5-C-4 | The default binary links no cloud vendor module and mounts no `x/` entry | INV-M5-6 | M5-TC-14, -56 |
| M5-C-5 | Update metadata (`update.json`, `SHA256SUMS`, their `.sig`) is produced by C243 (`tools/harness-gate/publish`, release workflow) and signed with an Ed25519 key. Under D-M5-6 **no public M5 release runs the update-metadata step**: the release is published without those four files, and that absence is recorded in the release evidence. Whenever the step does run and the key is absent, it **fails closed**; it never falls back to the test key. The test key is tag-gated (`dsh_testupdatekey`), used only for the gate and guarded feeds, and refused for a public release. `dsh update` refuses unsigned, foreign-key, tampered or digest-mismatched metadata | DH-ADR-32; DH-ADR-ELECTRONUPDATER-1; M4 D-4; D-M5-6; INV-M5-3 | M5-TC-12; release evidence lists no update metadata on public M5 releases |
| M5-C-6 | No host route and no `gh`/`glab` verb outside the read list writes to a code host | DH-ADR-38; INV-M5-9 | M5-TC-28 (route-table golden; stub CLIs fail every write verb) |
| M5-C-7 | The importers (STORE-10, XINSPECT-7) are one-way, write whole sessions or nothing, and never touch the store's read path | DH-ADR-11; INV-M5-4 | M5-TC-11, -40 |
| M5-C-8 | The architecture rules of C242 (sender census, importer limits, detached-process allow-list, `x/` isolation) are enforced as archtests on both lanes | architecture.md sec. 3.4 | M5-TC-57 |
| M5-C-9 | A change that creates a package marked `plannedFeature` in `tools/harness-trace/limits.go` removes that mark in the same commit, so `TestPlannedFeaturesAreNotShipped` stays green | architecture.md R-11 | `go -C tools/harness-trace test ./...` on both lanes |
| M5-C-10 | The known-limits pages are generated, never hand-edited; the generated set equals the committed set, builds under the pinned Hugo with warnings as errors, and holds every K2 unit ID as an anchor | DH-D-TOOLCHAIN-10; architecture.md TEC-4a | M5-TC-54 |
| M5-C-11 | Plan documents and pages link only to pages that exist; a plan document not yet merged is named in a code span | `render-link.html`; architecture.md I-10 | M5-TC-54 step (c); `tools/hugo` tests |
| M5-C-12 | ASCII only in every M5 document and generated page | DC-6 | Review; the doc lint |
| M5-C-13 | Execution status (built, done, scenario outcomes, strikes, closure) lives only in impl.md step ticks and the stage evidence records of M5-W-8. No M5 change adds a status field to the ledger schema or writes a status key into a fragment; a future need for one is a `tools/harness-trace` schema change with its own story | `tools/harness-trace/ledger.go` `Row`; M5-W-8 | `tools/harness-trace verify`; `CheckBuiltThrough`; review of `git diff -- docs/harness/trace` (empty for every M5 commit) |

---

## 7. Identified risks

L = likelihood, I = impact (High / Medium / Low). No response relaxes a gate. Risk IDs of
architecture.md sec. 8.1 are cited where the same risk is seen from the design side.

| ID | Risk | L | I | Trigger | Mitigation (before) | Response (after) |
|---|---|---|---|---|---|---|
| M5-R-1 | **M4 never closes inside this story.** DH-S-48 is open with 10 blockers and `built-through` is DH-S-11; M5 code built now lands on seams M4's unbuilt S40..S47 may change (architecture R-1) | H | H | An M4 change breaks an M5 gate row; DH-S-48 still open when M5-SL-3 is done | D-M5-1: build and gate-test now; C238 refuses closures; M5 gate rows run on every M4 merge so breakage is seen at once | Report build-complete with M5 not reached (sec. 2.6); rework the broken seam in the M5 slice that owns it |
| M5-R-2 | **Environments not obtained.** About eight environment groups (logged-in desktops, installed runtimes, a second person, code-host accounts, a GitHub delivery path, foreign data) | H | H | A preflight cannot be met because the thing does not exist for the team | Inventory and request every environment at story start (sec. 4.2 is the list); run S58 by group | D-M5-5: `dropped` with the preflight record; the feature is listed disabled. M5 may be reached with much of the later scope disabled (architecture R-5) |
| M5-R-3 | **Size versus 13 points.** 123 steps, 81 deliverables, 61 scenario executions, 204 rows (architecture R-2) | H | H | M5-SL-1 consumes more than a third of the budget | Four slices (sec. 2.5) that close on their own venue rows; S59 is generated, not hand-written | Re-plan the remainder as a follow-up story at a slice boundary; never mark a partial stage built |
| M5-R-4 | **Data leaves before consent** through a new sender, the client version, cloud speech, web translation or vendor search (architecture R-7) | M | H | The recording endpoint or proxy capture shows a request before opt-in | Senders register through `host/sharing`; census archtest fails on a dialer without a permit; M5-TC-07 in every shipped profile | Fail the stage; remove the sender's default; extend the census |
| M5-R-5 | **`dsh update` leaves a machine without a working binary** or replaces a file another tool owns | M | H | `DH-E-ELECTRONUPDATER-2` fails on Windows or Linux; a package-manager path is not recognised | Swap within one directory; restore on every failure; refuse unowned or unwritable locations; M5-TC-12 kills mid-swap | Fail the stage; the previous binary stays under its known name; correct the location rules |
| M5-R-6 | **No self-update for anyone on a public M5 build.** D-M5-6 defers the production key, so `dsh update` stays disabled; an M5 public binary trusts no production key, so when one is provisioned later those binaries still cannot update themselves (architecture R-10, O-1) | H | M | Any public M5 release | Public builds say "no update source"; C243 never signs a public release with the test key; the known-limits pages and release notes say updates are by manual download from GitHub Releases | When the owner provisions a key after M5 (a new decision), the first update-capable release is installed by hand; key custody and rotation are decided then |
| M5-R-7 | **Worktree cleanup removes user work** or acts on a worktree the harness did not create | L | H | `git worktree list` before and after differ beyond an owned checkout | Ownership from the session's own log; non-forced remove; journal before the first Git command; `uncertain` only reported | Stop; restore from the scratch repository; fix and re-run 54.7 |
| M5-R-8 | **Live credentials left at third parties**: a hosted MCP authorisation, a webhook secret, a code-host branch or request | M | H | The post-run authorisation or branch list is not empty | Guarded steps on test accounts only; cleanup lists are exit evidence; INV-M5-14 tests | Revoke by hand before any further run; rotate the test account; add a regression test |
| M5-R-9 | **Credential policy blocks proof.** D-M5-3 fixes five scenarios at `open`; a scenario that seems to need only "a model" may turn out to need a vendor key (architecture R-9) | M | M | A scenario run on the signed-in route fails for want of a key-only API | Each scenario names its model route in e2e-scenarios; only scenarios needing a model use `service:model-route-*` | Record `open (credential policy)` only if the scenario is one of the five; otherwise raise to the owner, never pass it |
| M5-R-10 | **Other parties' software moves** (Claude Code, Codex, OAR runtimes, Cua Driver, Chrome, `gh`/`glab`, the chat-export format) between authoring and S58 | H | M | A scenario fails on an unseen version | Record versions on every run; pin the tested versions on the known-limits pages | Record the version as a limit or fix the adapter; untested runtimes stay listed as untested |
| M5-R-11 | **Live share exposes more than intended**: a viewer reaching a state-changing route | M | H | A non-refusal in the viewer access table | One access decision draws and enforces; a golden access table for `share-viewer` | Fail the stage; the share stays default-off |
| M5-R-12 | **Framework regression** from the S49 `src/go` change | M | H | Existing `src/go` tests or an M1..M4 golden change | One tagged change, made first; existing tests under race; golden diff reviewed | Revert the tag; follow the M4 release process for a patch |
| M5-R-13 | **Synthetic importer goldens drift from real upstream files** (architecture R-8) | M | M | `DH-E-STORE-3` refuses a real file the golden accepts | Fixture built from the format description; guarded run on real files | Regenerate the fixture from the first real file accepted (content removed) |
| M5-R-14 | **Inbound exposure for webhooks**: the delivery path makes a listener reachable from the internet | M | M | A request other than a delivery reaches the listener | The listener serves nothing else; verify before parse; the tunnel lives only for the run | Close the tunnel; fail the scenario; review the listener's routes |
| M5-R-15 | **Gate goes red as packages appear** (`plannedFeature` marks; architecture R-11) | H | L | `TestPlannedFeaturesAreNotShipped` fails on an M5 merge | M5-C-9: remove the mark in the creating commit | Fix forward in the same slice |

---

## 8. Assumptions, questions and inconsistencies

### 8.1 Assumptions

| ID | Assumption | If false |
|---|---|---|
| M5-A-1 | DH-S-48 closes at some point; until then M5 builds under D-M5-1 | M5-R-1 response: build-complete, M5 not reached |
| M5-A-2 | The team can obtain most environments of sec. 4.2 | D-M5-5: `dropped`; features disabled |
| M5-A-3 | The vendor upload endpoint and an opted-in test account are available for `DH-E-VIEW-4` and `DH-E-HUMAN-5` (they need no vendor API key, only the test account) | Those scenarios are `dropped`; VIEW-9 and HUMAN-10 stay disabled |
| M5-A-4 | Users of public M5 builds can update by downloading a GitHub Release by hand (M4 D-4), so deferring the production update key (D-M5-6) blocks no M5 user | The owner reverses D-M5-6 in a later decision; key provisioning, an embedded public key and a first hand-installed update-capable release become new work outside M5 |

### 8.2 Questions answered

The prior iteration of this document raised M5-Q-1..M5-Q-5. They are closed:

| ID | Question | Answer | Where applied |
|---|---|---|---|
| M5-Q-1 | Story size | 13 points (story description); sliced per sec. 2.5 | sec. 2.5, M5-R-3 |
| M5-Q-2 | Entry strictness | D-M5-1 (`m5-entry`) | sec. 0.1, 2.6, M5-C-1 |
| M5-Q-3 | Who builds and signs the tagged cloud binary | Nobody at M5: D-M5-3 keeps LLM-7..9 behind their tags and out of every release | M5-OPT-4, sec. 4.4 |
| M5-Q-4 | Scope of the enabling rule for non-experimental P2 work | Each has its own switch (command, sender setting, build tag) and is governed by sec. 4.4 rules 1..5 | sec. 4.4 |
| M5-Q-5 | Is a test upload accepted by the vendor deletable? | Not assumed: test sessions carry synthetic text only. `DH-E-STORE-4` is `open` under D-M5-3; `DH-E-VIEW-4` runs with the test account | M5-ENV-2 |
| D-M5-4 | PYSDK-5 scope | Accepted as written | M5-CAP-7 |
| D-M5-2, D-M5-5 | macOS; unavailable environments | `not run (macos-return-stage)`; `dropped` | sec. 0.1, 4.2 |
| M5-Q-14 (`m5-update-key`) | Who holds the production Ed25519 update-signing key, and where is it stored? | **D-M5-6: deferred beyond M5.** No production key in M5; public builds carry no `update.json`; `dsh update` reports "no update source" and stays disabled for public builds throughout M5 | sec. 0.1, 2.1, 2.3, 4.4, M5-OPT-12, M5-C-5, M5-R-6, M5-A-4 |

### 8.3 Open questions

None. Every question this spec raised is answered (sec. 8.2). Re-enabling self-update
after M5 needs a new owner decision on key custody; it is not a question for this story.

### 8.4 Inconsistencies found (recorded, not fixed; DC-2, DC-3)

| ID | Inconsistency | Citations | Reading adopted here |
|---|---|---|---|
| M5-I-1 | **S59 step counts.** Steps 59.1..59.14 add to 203 rows; the stage says 204. Step 59.6 says 11 rows for ui-core and ui-kit; the ledger holds 12 (3 + 9). impl.md says the step counts are "those of the first review" | impl.md DH-S-59; `docs/harness/trace/ledger.jsonl` | The ledger wins: 204 rows (56 + 148); the exit table lists the ledger's unit IDs |
| M5-I-2 | **Oversized upload event (U-K1-11).** carried-core.md: if the vendor rejects an elision record, "the upload component is not shipped". impl.md F-9: the upload stops at the oversized event, as upstream, and says so | carried-core.md U-K1-11; impl.md sec. 9.3 | Moot at M5 for STORE-9 (disabled by D-M5-3); M5-TC-10 proves elision and the breaker against the fake |
| M5-I-3 | **When DH-D-WEBAPP-1 is done.** impl.md sec. 10.4 S-1 says DH-S-48; step 50.9 says `DH-E-WEBAPP-3` also proves it | impl.md sec. 10.4; step 50.9 | Done at whichever passes later; listed under M5-L-2 |
| M5-I-4 | **SUBAGENT-6 at M4.** The prior M5 tech-spec listed DH-D-SUBAGENT-6 under M5-L-5; M4 corrected this (M4-I-6, `M4-DIS-6` retired): `DH-E-SUBAGENT-1` proves it in DH-S-32 | M4 tech-spec M4-I-6; areas/subagent-team.md | Adopted: M5-L-5 lifts DH-D-SUBAGENT-10 only |
| M5-I-5 | **Three operating systems.** DH-S-50 runs `DH-E-ELECTRONUPDATER-2` "on three operating systems" while `macos-return-stage` is in force | impl.md step 50.9; D-M5-2 | Windows and Linux run; macOS `not run` (architecture I-5) |
| M5-I-6 | **Environment table.** impl.md sec. 7.1 row E2 lists stages 16, 18, 19, 27, 32, 35, 38, 39, 48, 54, but not 50, though 50.9 needs real OS machines for the binary swap | impl.md sec. 7.1 | M5-ENV-3 uses E2 for 50.9 |
| M5-I-7 | **Signed update metadata has no producer.** DH-S-50's entry names only "where update metadata is hosting"; DH-S-46's publish step writes a textual manifest and signs only `dsh.exe` | impl.md DH-S-50 entry; `tools/harness-gate/publish` | C243 is new M5 work (architecture.md sec. 1.3); M5-C-5; D-M5-6 |
| M5-I-8 | **Step order in S54.** 54.8 is listed before 54.7; 54.7 is the guarded batch that proves 54.8 | impl.md DH-S-54 | Build 54.8 after 54.2, run 54.7 last |
| M5-I-9 | **Upload restart proof.** session-views.md sec. 6.2 `session-upload/authorised` carries no payload digest, yet a restart must prove the bytes did not change | architecture.md I-9 | Adopt the architecture's added `preview digest` field (INV-M5-2) |
| M5-I-10 | **Webhook signature header unnamed** in x-hooks-mods-terminal.md | architecture.md I-4 | GitHub's documented `X-Hub-Signature-256` |
| M5-I-11 | **Scenario numbering of X5** does not follow deliverable numbering (`DH-E-XHOOKS-4` is OAR in 58.8; `-3` is the GitHub delivery in 58.13) | impl.md DH-S-58; architecture.md I-3 | Scenario IDs are taken from impl.md DH-S-58 as written |
| M5-I-12 | **DH-S-58 entry says "guarded steps ... passed".** impl.md's DH-S-58 entry and sec. 1.4 rule 6 read as every guarded row `passed`, but D-M5-3 fixes `DH-E-STORE-4` (50.9) at `open (credential policy)`, D-M5-2 fixes the macOS third of `DH-E-ELECTRONUPDATER-2` at `not run`, and D-M5-5 allows `dropped`; read literally, DH-S-58 could never start | impl.md DH-S-58 entry; D-M5-2, -3, -5; architecture.md sec. 0.1, M5-TC-13 | "Passed" is read as **guarded batch complete** (sec. 0.2): applicable rows passed, excluded rows carry their allowed outcome |
| M5-I-13 | **"Open ledger row" has no ledger field.** architecture.md sec. 0.1 and M5-TC-47 carry D-M5-3 scenarios "as an open ledger row", but the ledger `Row` (`tools/harness-trace/ledger.go`) has no status field and its merge drops unknown keys | architecture.md lines on D-M5-3; `tools/harness-trace/ledger.go` | The ledger is left unchanged; "open" is recorded in the stage evidence record and the enabling table (M5-W-8, M5-C-13). architecture.md should adopt this wording |
| M5-I-14 | **C243 "fails closed" versus a deferred key.** architecture.md C243 and R-10 say the release fails closed when the update key is absent; under D-M5-6 the key is absent for all of M5, so read literally no public M5 release could ship | architecture.md C243, R-10, O-1; D-M5-6 | Public M5 releases do not run the update-metadata step; fail-closed applies only when the step runs (M5-C-5). architecture.md O-1 should record D-M5-6 as the answer |

U-K2-13 (translation into a session another process holds), recorded as a conflict by
the prior iteration, is now **Resolved** in the register (`DH-D-SESSION-9`
`AppendLogOnly`, DH-ADR-XMISC-4) and is not listed.

---

## 9. Coverage of the story description

| Element of the story description | Where handled |
|---|---|
| "clone deepseek harness" -- behavioural parity, re-derived | sec. 1.1, 1.2 |
| "given context in docs\harness ... design and impl doc" -- authority and change control | Header sources; sec. 1.1; sec. 3.1 (baseline write rule); sec. 8.4 (DC-2) |
| "follow impl" -- entry lines, steps, guarded rule, held-open register, enabling rule | sec. 2.2, 2.3, 4.4, 6.3; D-M5-1 as the one recorded deviation |
| "milestone M5" -- reached when DH-S-58 and DH-S-59 close | sec. 1.1, 2.6 (M5-DOD-8) |
| "stages DH-S-49 to DH-S-59" -- results, entry, steps, scenarios, exit evidence | sec. 2.1 (M5-CAP-1..14), sec. 2.2 |
| "following harness:DSH-M1" -- inherited constraints; M4 hand-over | sec. 1.1, 1.4, 2.3, 6.1 |
| "Its tech spec is docs/stories/harness-DSH-M5/tech-spec.md" | This file; sec. 2.3 keeps the number the M4 enabling table cites |
| 13 story points | sec. 2.5, M5-R-3 |
| Problem statement | sec. 1 |
| In-scope and out-of-scope items | sec. 2, sec. 3 |
| Non-goals | sec. 5 |
| Hard constraints | sec. 6 |
| Identified risks | sec. 7 |
