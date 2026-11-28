---
title: "dsh M3 -- the web UI, a first working harness"
storyId: "harness:DSH-M3"
---

# harness:DSH-M3 -- Technical specification (problem, scope, constraints, risks)

> **Story `harness:DSH-M3`**, operator prompt, verbatim: "clone deepseek harness, given
> context in docs\harness of this repo, and design and impl doc, i want you to follow
> impl. This story is milestone M3 of dsh (impl.md stages DH-S-19 to DH-S-22),
> following harness:DSH-M1. Its tech spec is docs/stories/harness-DSH-M3/tech-spec.md."
> Story points: 13.

This document states **what problem this story solves, what is in and out of its
scope, what it will never do, which constraints are hard, and which risks can sink
it**. It is the contract the sibling plan documents build against:

| Sibling | Owns | Relationship to this file |
|---|---|---|
| [architecture.md](architecture.md) | Components C58..C86, data model, HTTP routes (sec. 5.3), SSE events (sec. 5.4), flows F1..F10, invariants INV-1..INV-10, the **Test & Environment Contract** (rows TC-01a..TC-26m, `service:*` names), risks R-01..R-07, inconsistencies I-1..I-7 | This file adopts its component ids, TC ids and service names; it does not repeat component tables, signatures, routes or flows |
| [implementation-plan.md](implementation-plan.md) | Ordered plan stages, steps and commits | Must stay inside sec. 3, obey every constraint of sec. 7, and give every step a TC row |
| [e2e-scenarios.md](e2e-scenarios.md) | `DH-E-*` scenario scripts and their run schedule | Must run exactly the scenarios of sec. 4.2, author those of sec. 4.5, and honour M3-C-6, M3-C-7 |
| [M1 decision log](../harness-DSH-M1/decisions.md) | Every owner, operator and lead decision in force since M1 | Rows here that a decision changed cite it by name; this story adds no row there (DC-2) |

**Source documents** (the requirements; this story never re-decides them):
[docs/harness/README.md](../../harness/README.md), [design.md](../../harness/design.md)
(outcome `DH-O-12` "live HTML UI", `DH-O-15` "verifiable quality", owner decision
`DH-ADR-39` "supported browsers"), [impl.md](../../harness/impl.md) (rules sec. 1.4,
milestone M3 row of sec. 3.3, stages [DH-S-19](../../harness/impl.md#dh-s-19) to
[DH-S-22](../../harness/impl.md#dh-s-22), environments E1 and E5 of sec. 7.1, guarded
list sec. 7.4, scenario index sec. 7.5, unconfirmed defaults sec. 9.1, held-open list
sec. 10.3, spanning scenarios sec. 10.4), the area specifications
[api.md](../../harness/areas/api.md), [ui-core.md](../../harness/areas/ui-core.md),
[ui-kit.md](../../harness/areas/ui-kit.md), [ui-chat.md](../../harness/areas/ui-chat.md),
[ui-conversation.md](../../harness/areas/ui-conversation.md),
[ui-sidebar-workspace.md](../../harness/areas/ui-sidebar-workspace.md),
[app-web.md](../../harness/areas/app-web.md),
[host-telemetry.md](../../harness/areas/host-telemetry.md), the library specifications
[go-ui-stack.md](../../harness/libs/go-ui-stack.md),
[playwright.md](../../harness/libs/playwright.md),
[micromark.md](../../harness/libs/micromark.md), and the ledger
[trace/ledger.jsonl](../../harness/trace/ledger.jsonl). The M1 constraint families
(NG-*, RM-*, QG-*, EV-*, SP-*, EN-*, DC-*; [M1 tech-spec](../harness-DSH-M1/tech-spec.md))
and the M2 ids (M2-C-*, M2-DEC-*; [M2 tech-spec](../harness-DSH-M2/tech-spec.md)) are
reused where they still hold; ids new to this story carry the prefix `M3-`.

---

## 1. Problem statement

### 1.1 What the operator asked for, read precisely

| Phrase in the prompt | Meaning adopted in this story | Source that fixes the meaning |
|---|---|---|
| "clone deepseek harness" | Continue building `dsh`, the **Go re-implementation** of the TypeScript deepseek-harness. Its web UI is re-derived as server-rendered HTML over htmx and SSE, not a port of upstream's React client | design.md sec. 3.1, DH-ADR-2, DH-ADR-3; non-goals NG-1, NG-2 |
| "given context in docs\harness of this repo, and design and impl doc" | The area and library specifications, design.md and impl.md are the **only** design input; this story adds no requirement they do not state | docs/harness/README.md; DC-2 |
| "i want you to follow impl" | Execute impl.md stages S19..S22 **in its order, with its step ids (19.1..22.12), its rules (sec. 1.4 rules 1-9), its evidence record (sec. 7.3) and its scenario placement (sec. 7.5)** | impl.md sec. 1.1, 1.4 |
| "milestone M3 of dsh" | Reached when [DH-S-22](../../harness/impl.md#dh-s-22) is **closed** and the guarded scenarios of [DH-S-19](../../harness/impl.md#dh-s-19) (step 19.7) and [DH-S-21](../../harness/impl.md#dh-s-21) (step 21.13) **have passed**. Not "the page renders" | impl.md sec. 3.3, M3 row |
| "the web UI, a first working harness" (story title) | `dsh web` serves a signed-in page: session list, chat composer, live transcript, tool cards with honest states, approvals and session grants answered inline, a directory chooser, in English or Chinese, light or dark, keyboard operable; proven in a real browser and, in CI, by a keyless browser lane | impl.md sec. 3.3 M3 "What is usable"; DH-S-21 "Result"; DH-O-12 |
| "impl.md stages DH-S-19 to DH-S-22" | Three **build** stages (S19 routes, access, stream, conversation API; S20 shell and design system; S21 chat, transcript, approvals, session list, assembled product) and one **acceptance** stage (S22 real browsers) | impl.md sec. 5 rows 19..22, sec. 6 |
| "following harness:DSH-M1" | Read literally, M1. In impl.md's order M3 follows **M2** (S19 enters on S15, S16; S22 enters on S17 closed). Both prior milestones are entry prerequisites; neither is reached on this branch (sec. 1.5). See M3-I-1 | impl.md sec. 3.3; DH-S-19 and DH-S-22 "Entry" |
| "Its tech spec is docs/stories/harness-DSH-M3/tech-spec.md" | This file. It is the contract; architecture.md is the design | This header |
| Story points 13 | The operator's size for 47 impl steps, 33 deliverables and 23 executed scenarios. Size facts are in sec. 3.2; kept as one story (M3-DEC-6) | sec. 10 |

### 1.2 The problem in one paragraph

M2 leaves a binary that answers a prompt from a terminal (`dsh headless`) and from an
SDK program (`dsh sdk`), and a `web` profile that boots the host plane -- listener,
sign-in link, runtime record, host reuse -- but **serves no page a person can use**:
the route table is the interim declared-effect table of step 15.4, access is a
constant owner-only stub, the stream hub has no connection, and the shell is a region
registry with no page (architecture.md sec. 0, sec. 2). The problem of this story is
therefore: *turn the host plane into the first product a person can use without a
terminal -- one request pipeline in which every route declares its access, an event
stream that shows every event once and in order across a cut, a park and a restart,
a conversation API (start, read, prompt, steer, cancel, continue, fork), one shell
and one design system, and on top of them the chat, transcript, tool cards, inline
approvals, session grants and session list -- with model and tool text made inert
before anything is drawn; and then prove it in real browsers*, without enabling
anything for users, without letting the two-process scenarios touch anything but
scratch homes, and without claiming the milestone while a required browser run is a
manual checklist.

### 1.3 Why this cut, and why it is hard

- **It opens the first attack surface a model can write into.** Model output and tool
  output become HTML in the user's browser. One escape is cross-site scripting in an
  owner-authority page (DH-S-21 "Hostile model output is inert"). S21's sequence puts
  safe rendering first for that reason.
- **It is the first owner-authority HTTP surface with state-changing routes**:
  prompts, approvals, grants, archive, directory creation. Forgery and access must be
  decided for every route before any handler registers (DH-S-19 exit evidence: "a
  handler which declares no resource cannot register").
- **Liveness is a claim about a browser.** "Every event once and in order across a
  network cut, a parked tab and a host restart" (DH-S-22 "Result") cannot be made by a
  rendered-HTML test; it needs a real engine, a real network cut and a real restart.
- **Three engines, one automated driver.** DH-ADR-39 requires current Firefox and
  Safari for the engine-sensitive set; the only automated driver in the design is
  Chromium through chromedp (DH-ADR-PLAYWRIGHT-1). Firefox and Safari stay a manual
  checklist that, by impl.md, **leaves step 22.12 open**. macOS -- and so Safari -- is
  out of scope for the whole `dsh` story (decision `macos-return-stage`).
- **Two processes on one home, again.** Steps 19.7 and 21.13 run a web host beside a
  command-line run, an SDK host and a second `dsh web`; a defect answers an approval
  from the wrong process or loses a configuration edit (impl.md sec. 7.4).
- **It replaces a contract M2 code already uses.** The interim `web.Route`
  (`Effect`, `Params`, `Serve`) and `access.Owner()` have M2 callers in
  `host/{listen,launch,auth,assets}` (architecture.md R-02, sec. 4.2).
- **It starts from unclosed predecessors** (sec. 1.5): the first obligation is entry.

### 1.4 Vocabulary used in this story

| Term | Plain meaning | Why it matters here |
|---|---|---|
| Route, `Rule`, `Kind` | One entry of the host's route table with a declared access rule (`Owner()`, `On(From...)`, `Admitted()`, `Public(class, reason)`) and a kind (Page, Fragment, Action, Stream ...) | DH-D-API-2, API-3; architecture.md sec. 4.1, 5.3 |
| Forgery check | A state-changing request must carry the page's form token (`_token`, from `Peer.FormToken()`) and come from the page's own origin | Refusal `web/forgery`; S19 manual check |
| Event stream, cursor | One Server-Sent Events connection per tab; event id `<sid>:<seq>`; a reconnect sends `Last-Event-ID` or `after=` and receives only what it missed, or `reset` | DH-D-API-4; architecture.md sec. 4.3, 5.4 |
| Live tail, `StreamFrame` | The reply being written, drawn from observe-only frames that are never journaled; the settled message comes from the journal | DH-D-UICONV-3; architecture.md C65 (Q `m3-streamframe-gap`) |
| Parking | A browser allows few plain-HTTP connections per host; past `StreamsPerPeer` (4) the oldest stream is told `park` and closed | DH-E-UICORE-2, GOUISTACK-2 |
| Shell, region, contribution | The one page layout with named regions (`#nav`, `#main`, `#notices` ...); a feature contributes to a region it does not own and its UI leaves when it unloads | DH-D-UICORE-1, UICORE-2 |
| Island | A small browser widget (custom element, ES module) that loads only when shown; its module hash enters the import map and the CSP | DH-D-UICORE-4; fact F-5 |
| Safe rendering, sanitizer | The one path from model or tool text to HTML: Markdown to HTML, then an allow-list sanitizer, then `ui.FromSanitizer` | DH-D-UICONV-2; architecture.md C76, INV-1 |
| Session grant | "Allow for this session" for one directory, app or origin; listed and revocable; never outlives the live session | DH-D-UICONV-6; DH-E-HUMAN-7 |
| Keyless browser lane | CI drives the real built `dsh web` in a real Chromium against a replay recording, with no model key | DH-D-WEBAPP-6; DH-E-WEBAPP-5 |
| Engine-sensitive | A scenario a UI area marks to run also in current Firefox and Safari (DH-ADR-39) | Step 22.12; sec. 4.4 |
| Replay vs real model | Replay: a recorded session played back without a key; acceptance evidence where the scenario's "Given" names the replay provider. Real model: the user's signed-in Claude Code or Copilot route (decision `models-signed-in-claude-copilot`) | M3-C-6 |
| Built / done | Built: code merged, local tests pass, manual check recorded. Done: built, held-open items closed, every proving scenario passed. Never merged | impl.md sec. 1.3 |

### 1.5 Starting point in the repository (verified on this branch)

| Fact | Value today | Consequence |
|---|---|---|
| M1 closure | **Not closed.** Every M1 evidence record reads `Closure status: open`; `harness-gate entry` exits 1 for that reason (`docs/stories/harness-DSH-M2/evidence/DH-S-17.md`, blockers table) | M3 code may be merged now; no M3 record, guarded or acceptance run before M1 and M2 close (M3-DEC-1) |
| M2 closure | **Not reached.** [M2 closure record](../harness-DSH-M2/evidence/closure.md) reads "M2 reached: no"; DH-S-12..DH-S-18 records all read `Closure status: open`; 28 M2 deliverables read `not built` there, among them HOST-1, HOST-2, API-1 (S15) and BUNDLE-3 (S16) | S19's entry ("S15, S16 built") and the story's entry (M2 closed) are not met: code may be merged under the operator's exception, but no stage record or guarded run; S22's entry ("S17 closed") is not met. Risk M3-R-01 |
| [acceptance-index.yaml](../../../test/harness/acceptance-index.yaml) | `built-through: DH-S-11`; entries under `DH-S-19`, `DH-S-21`, `DH-S-22` already exist for STORAGE-1, BOOT-2, BOOT-1, HUMAN-6, HOST-1, HOST-2, BUNDLE-3 | The remaining DH-S-21/-22 entries are work products (sec. 3.4); `built-through` rises only as entry records close |
| Host plane | `src/harness/internal/host/` has `access`, `assets`, `auth`, `diag`, `launch`, `listen`, `sharing`, `stream`, `web`; `internal/ui/` has only `shell` | All of architecture.md sec. 3.1's `(new)` packages are absent; `(ext)` packages carry the interim M2 contracts |
| `web` profile | `boot/profile/bundles/web.yml` mounts nine entries: `host.listen`, `storage.db`, `host.auth`, `host.assets`, `host.web`, `host.launch` (profile `web`), `host.access`, `host.stream`, `ui.shell`; its header comment lists the entries later deliverables add (`dirbrowse.local`, the route components, the page components of areas C1 to C7 ...) | Each M3 component adds its entry in the same change; `composed.golden` changes in those steps only (QG) |
| Modules | `src/harness/go.mod` states `go 1.27.4` and `modernc.org/sqlite v1.62.0`; it has no browser driver, no Markdown and no sanitizer module | Three additions (sec. 7.2 M3-C-11); `go-floor-1-27-4` holds |
| Scenario code | `internal/testkit/scenarios/` holds `host_signin`, `host_network`, `boot_first_page`, `boot_two_process`, `human_question`, `bundle_egress` scenario files that drive "the browser" through operator-step commands | Retargeted at a real driver (architecture.md C85, C86), not rewritten |
| Gate lanes | `tools/harness-gate/lanes/win.ps1`, `lanes/wsl.sh`; no browser on the gate host | They stay browser-free for `verify`; Chromium is a provided service (`service:chromium`) reached through `browser.Preflight` in the browser-lane, guarded and acceptance venues only (M3-C-15; Q `m3-chromium-provisioning`) |
| `agent.StreamFrame` | Absent from `internal/agent` | Pulled-forward part of AGENT-1 (architecture.md C65, R-03) |

---

## 2. Outcomes (part A)

Each story outcome is observable, linked to the design outcome it serves, the stages
that produce it and the scenarios that prove it. "Done at M3" says whether its
deliverables can reach *done* here (sec. 3.2 table) or stay *built*.

| ID | Outcome (observable) | Serves | Built in | Proven by | Done at M3 |
|---|---|---|---|---|---|
| M3-O-1 | Every route answers in one way (page, fragment, form, problem) and declares its access; a route with no rule cannot register; a forged or cross-origin change is refused | DH-O-12, DH-O-7 | S19 (19.1, 19.2) | DH-E-API-2 (22.2); TC-01a..TC-03s | Yes, when 22.2 passes |
| M3-O-2 | An open page shows every event once and in order across a network cut, a parked tab and a host restart | DH-O-12 | S19 (19.3), S20 (20.3) | DH-E-API-1, DH-E-GOUISTACK-1/-2 (22.4), DH-E-UICORE-2 (22.6) | Only when the engine-sensitive repeats of 22.12 pass (sec. 4.4) |
| M3-O-3 | A person starts, reads, prompts, steers, cancels, continues and forks a conversation from the browser | DH-O-12, DH-O-3 | S19 (19.4) | DH-E-API-1 | No: H-5, H-6 held open |
| M3-O-4 | A web host and a command-line run share machine state; archive and unarchive are seen by both | DH-O-12 | S19 (19.5, 19.6) | DH-E-STORAGE-1 (guarded, 19.7) | STORAGE-7 yes, at 19.7 |
| M3-O-5 | Every page is one complete document in one shell, in English or Chinese, light or dark, built from one partial library and one stylesheet, keyboard operable, and a feature's UI leaves with it | DH-O-12 | S20 | DH-E-UICORE-1/-3, DH-E-UIKIT-1/-2/-5; gallery goldens | Partly (sec. 3.2) |
| M3-O-6 | Model and tool text is inert HTML; a pasted script tag does nothing | DH-O-12, DH-O-7 | S21 (21.1) | Sanitizer corpus (TC-11g); S21 manual check; DH-E-UICONV-2 at S48 | No: DH-E-UICONV-2 runs at S48 |
| M3-O-7 | A reply is visible while it is written; each tool call is a card with an honest state; approvals and questions are answered inline from any tab; session grants are offered, listed and revoked | DH-O-12, DH-O-7 | S21 (21.2..21.7) | DH-E-UICONV-1, DH-E-UICHAT-5 (22.8), DH-E-HUMAN-1 (22.9), DH-E-HUMAN-6/-7 (22.10) | Partly; UICONV-1 held open (H-8) |
| M3-O-8 | Only the session's creator answers its approval; with nobody connected the answer is no; two `dsh web` and one headless process do not lose or half-apply a `dsh config` edit | DH-O-7, DH-O-12 | S21 (21.13) | DH-E-HUMAN-2, DH-E-BOOT-2 (guarded) | HUMAN-1, BOOT-7 when 21.13 passes (BOOT-7 also needs DH-E-LOADER-1 at S17) |
| M3-O-9 | `dsh web` starts one assembled product; a missing part is visible; the binary carries every file a page loads and nothing else | DH-O-12, DH-O-14 | S21 (21.10, 21.11) | Composition and asset tests (TC-14*); DH-E-WEBAPP-1 at S48 | No: DH-E-WEBAPP-1 runs at S48 |
| M3-O-10 | A real browser drives the real product in CI without a key, and the lane fails when it should | DH-O-15 | S21 (21.12) | DH-E-WEBAPP-5 (22.1) | Yes, when 22.1 passes |
| M3-O-11 | Sign-in works only by the stated path, a second `dsh web` reuses the host, another machine is admitted only as stated, and a launch that cannot serve fails loudly | DH-O-12, DH-O-7 | M2 (S15, S16), exercised here | DH-E-HOST-1, DH-E-HOST-2, DH-E-API-2 (22.2), DH-E-BOOT-1 (22.3) | HOST-1 yes; HOST-2 no (sec. 11 M3-I-5) |
| M3-O-12 | The `web`, `headless` and `sdk` profiles send nothing but model requests | DH-O-14 | M2 (S16), exercised here | DH-E-BUNDLE-3 (22.11) | No: BUNDLE-3 also needs S48 scenarios (M3-I-5) |

---

## 3. In scope (part B)

### 3.1 Entry decision

**M3-DEC-1 (operator decision `m3-entry-records`, binding).** impl.md sec. 1.4
rule 1 ("A build stage may start when every stage it depends on is *built*") and
architecture.md sec. 0 (entry prerequisite: **M2 closed**) are not met on this branch
(sec. 1.5). The operator has granted one exception: **S19..S21 code may be written
and merged now; no stage record, no guarded run and no S22 run until the entry
records close.** This story therefore keeps two orders apart.

**(a) Implementation sequencing -- when code may be written and merged (now).**

| Stage | Code may be merged when | Basis |
|---|---|---|
| DH-S-19 | Now, against the M2 contracts in the tree (`host/*`, `session/query`, `human`, `agent`) | `m3-entry-records` exception |
| DH-S-20 | Once S19's request, response, access and stream contracts (19.1..19.3) are merged | Code dependency only; DH-S-20 "Entry" still governs its record |
| DH-S-21 | Once the S19 and S20 code it uses is merged; 21.1 before any step that draws model or tool text | Code dependency; M3-C-1 |
| DH-S-22 | No code; nothing to merge | -- |

**(b) Evidence prerequisites -- when records and runs may happen (unchanged by the exception).**

| Evidence | Allowed only when | Source |
|---|---|---|
| Any S19..S22 stage record or step tick (`built`, `closed`) | M2 closed: DH-S-17, DH-S-18 `closed`; 16.8 guarded batch passed (needs M1 closed) | architecture.md sec. 0; `m3-entry-records` |
| DH-S-19 record `built` | also DH-S-15, DH-S-16, DH-S-11, DH-S-8, DH-S-9 `built` | impl.md DH-S-19 "Entry" |
| DH-S-20 record `built` | also DH-S-19, DH-S-14, DH-S-6 `built` | impl.md DH-S-20 "Entry" |
| DH-S-21 record `built` | also DH-S-19, DH-S-20, DH-S-16, DH-S-10 `built` | impl.md DH-S-21 "Entry" |
| Guarded runs 19.7, 21.13 | the stage's entry records hold and `harness-gate entry` passes | impl.md sec. 7.4 |
| S19 / S20 manual checks (TC-26m) | that stage's code merged and its own row above satisfied (M2 closed; its entry records `built`); never S21 or S22 prerequisites | architecture.md "Closure"; avoids a cycle with the DH-S-21 row |
| Any S22 run | DH-S-21 `built` with 21.13 passed; DH-S-17 `closed` | impl.md DH-S-22 "Entry" |

Consequences, used everywhere in this file:

1. Merged M3 code is **not** "built" in impl.md's sense. "Built" is checked by
   `harness-gate ready --stage DH-S-n --built`, never by code in the tree.
2. Local tests, coverage and goldens run on every merge (gate venue), and the
   browser-lane job runs once 21.12 merges. Their results are logged with the merge
   commit, so the stage record can cite them when it may be written. They are not a
   stage record.
3. A change M3 needs in an M2 contract (the `web.Route` migration,
   `OwnerPrincipal()`) migrates every M2 caller in the same commit (architecture.md
   R-02), so M2's own records are not invalidated.
4. If M2's closure changes an M2 contract that merged M3 code uses, the M3 code is
   reworked before its stage record is written (M3-R-01).

### 3.2 Stages and size

| Stage | Kind | Steps | Deliverables built | P1 pulled forward | Held open | Guarded | Scenarios authored for S22 |
|---|---|---|---|---|---|---|---|
| [DH-S-19](../../harness/impl.md#dh-s-19) | build | 7 (19.1..19.7) | 6: API-2, API-3, API-4, API-5, HOST-8, API-6 | API-6 | API-5 (H-5, H-6) | DH-E-STORAGE-1 (19.7) | API-1, API-2 (with S21) |
| [DH-S-20](../../harness/impl.md#dh-s-20) | build | 15 (20.1..20.15) | 15: UICORE-7, -1, -3, -4, HOST-10, UICORE-2, -5, -6, UIKIT-1, -2, -3, -4, -5, -9, -10 | HOST-10, UICORE-5, UICORE-6, UIKIT-3 | HOST-10 (H-9), UIKIT-3 (H-22) | none | UICORE-1, -2, -3; UIKIT-1, -2, -5; GOUISTACK-1, -2 |
| [DH-S-21](../../harness/impl.md#dh-s-21) | build | 13 (21.1..21.13) | 12: UICONV-2, UICHAT-1, UICHAT-6, UICONV-1, -3, -4, -6, UISIDE-1, UISIDE-8, WEBAPP-2, WEBAPP-1, WEBAPP-6 | none | UICONV-1 (H-8) | DH-E-HUMAN-2, DH-E-BOOT-2 (21.13) | UICONV-1, UICHAT-5, HUMAN-1, -6, -7, WEBAPP-5 and the browser forms of HOST-1, HOST-2, BOOT-1, BUNDLE-3 |
| [DH-S-22](../../harness/impl.md#dh-s-22) | acceptance | 12 (22.1..22.12) | none | -- | -- | -- | runs 20 |
| **Total** | | **47** | **33** (28 P0, 5 P1) | 5 | 4 deliverables (API-5, HOST-10, UIKIT-3, UICONV-1) via 5 items (H-5, H-6, H-8, H-9, H-22) | 3 | 20 |

**Which of the 33 can be *done* at M3** (computed from the ledger's `proof` and
`proves` fields and the stage of each scenario in impl.md sec. 7.5):

| Class | Count | Deliverables | Why |
|---|---|---|---|
| Done when built (local tests only; no `DH-E` in the ledger) | 3 | API-6, UIKIT-9, UIKIT-10 | impl.md sec. 1.3 "Done" |
| Done when S22 steps 22.1..22.11 pass | 7 | API-2, API-3 (DH-E-API-2), UICORE-1, UICORE-2 (DH-E-UICORE-1), UIKIT-1 (DH-E-UIKIT-1), UICHAT-6 (DH-E-UICHAT-5), WEBAPP-6 (DH-E-WEBAPP-5) | Proving scenario is Chromium-only |
| Done only when step 22.12 also passes | 7 | UIKIT-2, UIKIT-4 (DH-E-UIKIT-5); API-4 (DH-E-API-1), UICORE-3, UICORE-5 (DH-E-UICORE-2), UICORE-4, UICORE-6 (DH-E-UICORE-3) | DH-E-UIKIT-5 is 22.12 itself; the others are in 22.4 / 22.6, whose engine-sensitive repeats are 22.12 (all five, M3-DEC-3) |
| Built, done at a later stage (impl.md sec. 10.4 S-1) | 12 | UICORE-7, UIKIT-5, UICHAT-1, UICONV-2, UICONV-3, UICONV-6, WEBAPP-1, WEBAPP-2 (S48); UICONV-4 (S32); UISIDE-1 (S42); HOST-8, UISIDE-8 (S58) | Last proving scenario runs later |
| Built, held open (impl.md sec. 10.3) | 4 | API-5 (H-5, H-6), UICONV-1 (H-8), HOST-10 (H-9; also DH-E-HOST-6 at S48), UIKIT-3 (H-22) | Closing steps 23.13, 25.8, 41.10, 34.8, 43.2 |

Deliverables of **earlier stages** that this story's scenarios finish: STORAGE-7 (P1,
via DH-E-STORAGE-1 at 19.7), HUMAN-1 (via DH-E-HUMAN-2 at 21.13), BOOT-7 (via
DH-E-BOOT-2 at 21.13, and DH-E-LOADER-1 at S17), HUMAN-5 (via DH-E-HUMAN-6 at 22.10),
HOST-1 (via DH-E-HOST-1, -2 at 22.2). The M3 closure record (sec. 3.4 item 8) carries
one row for each.

**Size.** 47 steps, 33 deliverables, 3 guarded and 20 acceptance scenarios executed,
4 more authored for later stages, 3 new third-party modules, a new test driver and a
`browser-lane` CI venue, in 13 story points. M2, the previous milestone, is not yet closed.
See M3-R-09 and `m3-story-split`.

### 3.3 Order and parallelism

impl.md's stage numbering is the order (sec. 3.1). Inside the story:

1. **S19 first**, in its stated sequence: response helpers and the access check
   (19.1, 19.2) before any handler; the event stream (19.3); the conversation routes
   (19.4); then the directory chooser and project routes (19.5, 19.6); guarded 19.7
   last, because the HTTP routes are the first way it can add a workspace and archive.
2. **S20 code once S19's contracts (19.1..19.3) are merged** (sec. 3.1 table (a)); its
   stage record waits for the DH-S-19 record `built` (table (b)). Its sequence is
   fixed: language and shell; connection state; inventory and contribution points;
   preferences and keyboard; partials and stylesheet; widgets and layout; the gallery
   last.
3. **S21 code once the S19 and S20 code it uses is merged** (its record waits for
   DH-S-19 and DH-S-20 `built`); safe rendering (21.1) before anything that
   draws model or tool text; then composer, reading view, transcript, streaming, tool
   cards, approvals; then session list and directory chooser; then embedded assets
   and the assembled product; the keyless lane (21.12) last. The guarded batch 21.13
   runs only when table (b) allows it.
4. **S22 after S21 is built with 21.13 passed and DH-S-17 closed**: the keyless lane
   (22.1) first; sign-in and admission (22.2, 22.3) next because every other scenario
   signs in; stream, transcript, approvals; the cross-engine set (22.12) last.

### 3.4 Work products

1. Code for the 33 deliverables, in the packages architecture.md sec. 3.1 names, with
   the archtest rules of its sec. 3.4.
2. Local tests named in each deliverable's "Done when" line (`DH-T-API-*`,
   `DH-T-UICORE-*`, `DH-T-UIKIT-*`, `DH-T-UICHAT-*`, `DH-T-UICONV-*`, `DH-T-UISIDE-*`,
   `DH-T-WEBAPP-*`), at 85% statement coverage per touched package.
3. Golden files: every kit partial (gallery), the CSP text, the sanitizer corpus,
   page-vs-stream equivalence, `composed.golden`.
4. The keyless browser lane (`internal/testkit/web`, `internal/testkit/browser`) and
   its `browser-lane` venue: separate required hosted CI jobs on `ubuntu-latest` and
   `windows-latest` that provide Chromium (TC-16s). They are not gate rows; the
   ordinary gate (`win.ps1`, `wsl.sh`) never needs a browser (M3-C-15).
5. Scenario files for the 20 S22 scenarios and the 3 guarded ones under
   `internal/testkit/scenarios` (`//go:build scenario`), driven by the real browser
   driver; the existing operator-step forms kept only for the Firefox and Safari
   checklist.
6. `acceptance-index.yaml` entries for every S22 scenario; `browser.Preflight`
   (binary found, version at or above the pinned major, headless start within 10s;
   fails the run, never skips) wired into **every Chromium venue**: the
   `browser-lane` jobs, the guarded 21.13 batch, every S22 acceptance run and the
   browser manual checks of S19 and S20 (TC-26m). On the WSL and Windows lane
   machines it reads the pinned Chrome for Testing path from `DSH_BROWSER`. It is
   never part of the ordinary gate (`win.ps1`, `wsl.sh` `verify`), which stays
   browser-free.
7. Evidence records `docs/stories/harness-DSH-M3/evidence/DH-S-19.md` .. `DH-S-22.md`
   in the M2 record form (impl.md sec. 7.3), with manual checks, cleanup evidence of
   19.7 and 21.13, and per browser the name, version, console and policy-violation log
   and session export.
8. A closure record `docs/stories/harness-DSH-M3/evidence/closure.md`: one row per
   deliverable of sec. 3.2 and per earlier deliverable it finishes, and one row per
   held-open item H-5, H-6, H-8, H-9, H-22; the "M3 reached" line.
9. The M3 open list (DH-S-21 exit evidence): H-1 to H-6 and H-8 to H-12 still open at
   that point.
10. Godog suites under `src/harness/test/e2e/harness-DSH-M3` mirroring e2e-scenarios.md.

### 3.5 Definition of done for the story

| ID | Condition |
|---|---|
| M3-DOD-1 | Every step 19.1..21.12 ticked as built (impl.md sec. 1.4 rule 2) with its merge commit, local tests, coverage and manual check recorded |
| M3-DOD-2 | Guarded scenarios 19.7 (DH-E-STORAGE-1) and 21.13 (DH-E-HUMAN-2, DH-E-BOOT-2) passed on scratch homes on Linux, with cleanup evidence |
| M3-DOD-3 | The keyless browser lane passes on a clean runner (DH-S-21 exit evidence) and fails each of its control builds |
| M3-DOD-4 | Each of the 20 S22 scenarios has an evidence row per browser it requires: `passed`, or `not run` / `manual` with its reason. An `open` or `manual` row never reads `passed` (M3-C-7) |
| M3-DOD-5 | The S19 and S20 stage records cite the confirmed sec. 9.1 defaults (M3-DEC-7, M3-C-10) |
| M3-DOD-6 | The closure record states each deliverable as `built` or `done` by sec. 3.2's rule; *built* and *done* never merged (M2-C-3 carried) |
| M3-DOD-7 | "M3 reached: yes" only if DH-S-22 is closed **and** 19.7, 21.13 passed. Otherwise "M3 reached: no", naming every open step. By operator decision M3-DEC-2 this story ends with "M3 reached: no": step 22.12 stays open (Firefox `manual`, Safari `not run`) |

---

## 4. Acceptance scope

### 4.1 Venues

| Venue (architecture.md Test & Environment Contract) | What runs there | Gate |
|---|---|---|
| `gate` (every lane, every commit: `win.ps1`, `wsl.sh`, hosted CI) | Unit, golden, archtest, coverage; `in-process`, `golden` and ephemeral `service:*` rows only. **No browser**: Chromium is never a gate dependency | `go test ./...`, `harness-gate verify` on both lanes |
| `browser-lane` (separate hosted CI jobs on `ubuntu-latest` and `windows-latest` that provide Chromium) | The keyless browser lane once 21.12 lands (TC-16s); a Chromium preflight in these jobs fails the run, never skips | Required check for closing S21; not a gate row |
| `guarded` (step 19.7, 21.13) | Two-process scenarios on scratch homes, Linux (WSL lane); 21.13 drives Chromium after `browser.Preflight` passes | `harness-gate entry` (needs M1 closed), impl.md sec. 7.4 |
| `acceptance` -- S22 runs | 20 scenarios in a real browser against the real built binary; each Chromium run starts with `browser.Preflight` on the lane machine (`DSH_BROWSER`) | DH-S-17 closed; DH-S-21 built with 21.13 passed (impl.md DH-S-22 "Entry") |
| `acceptance` -- S19 and S20 manual checks (TC-26m) | The SSE-reconnect and forgery walks (S19) and the gallery walk (S20) in Chromium on a lane machine, recorded `manual`; each starts with `browser.Preflight` (`DSH_BROWSER`) | Only that stage's own prerequisites (sec. 3.1 table (b)): its code merged and its entry records `built` with M2 closed. No dependency on S21, 21.13 or DH-S-17; the result is evidence **for closing that stage** (architecture.md "Closure": S19 and S20 close on their gate rows and manual checks) |

### 4.2 Scenarios executed in this story (23)

| Step | Scenario(s) | Browser / environment | Evidence kind (TC row) | Proves (this story's rows) |
|---|---|---|---|---|
| 19.7 (guarded) | DH-E-STORAGE-1 | none; Linux scratch home | **real model** (TC-07b) | STORAGE-1, STORAGE-7 |
| 21.13 (guarded) | DH-E-HUMAN-2; DH-E-BOOT-2 | Chromium; scratch home, Linux | HUMAN-2: **real model** (TC-17b); BOOT-2: no model, scenario build (TC-18b) | HUMAN-1; BOOT-7 |
| 22.1 | DH-E-WEBAPP-5 | headless Chromium, fresh hosted `ubuntu-latest` runner | **replay acceptance**, no key (TC-19s) | WEBAPP-6 |
| 22.2 | DH-E-HOST-1; DH-E-HOST-2, DH-E-API-2 | HOST-1: Chromium on Windows and Linux desktops; HOST-2, API-2: E5 (second machine, trusted TLS proxy) | no model (TC-21s; TC-22s) | HOST-1, HOST-2 (partial), API-2, API-3 |
| 22.3 | DH-E-BOOT-1 | Chromium, Windows 11 and Linux | no model (TC-23s) | BOOT-1 |
| 22.4 | DH-E-API-1, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2 | Chromium | **replay acceptance** (TC-20s) | API-4; stack rows |
| 22.5 | DH-E-UICORE-1 | Chromium | **replay acceptance** (TC-20s) | UICORE-1, UICORE-2 |
| 22.6 | DH-E-UICORE-2, DH-E-UICORE-3 | Chromium | **replay acceptance** (TC-20s) | UICORE-3, -5; UICORE-4, -6 |
| 22.7 | DH-E-UIKIT-1, DH-E-UIKIT-2 | Chromium | **replay acceptance** (TC-20s) | UIKIT-1, UIKIT-4 (partial), UIKIT-2 (partial) |
| 22.8 | DH-E-UICONV-1, DH-E-UICHAT-5 | Chromium | **replay acceptance** (TC-20s) | UICONV-1 (held open), UICHAT-6 |
| 22.9 | DH-E-HUMAN-1 | Chromium, E1 | **real model** (TC-24s) | HUMAN rows |
| 22.10 | DH-E-HUMAN-6, DH-E-HUMAN-7 | Chromium, E1 | **real model** (TC-24s) | HUMAN-5; UICONV-6 (partial) |
| 22.11 | DH-E-BUNDLE-3 | Chromium, E1, egress capture | **real model** (TC-24s) | BUNDLE-3 (partial) |
| 22.12 | DH-E-UIKIT-5 and the engine-sensitive repeats of 22.4 and 22.6 | current Firefox and Safari | `manual`, leaves 22.12 open (TC-25m) | UIKIT-2, UIKIT-4; API-4, UICORE-3..6 (sec. 3.2) |

Three kinds of evidence, never interchangeable: **replay acceptance** rows (TC-19s,
TC-20s) pass on a replay recording because the scenario's "Given" names the replay
provider or no model; **real-model** rows (TC-07b, TC-17b, TC-24s) pass only on a
signed-in E1 run, and a replay run of the same scenario is recorded as a separate row
that never counts; **no-model** rows need neither. The "Proves" column summarises the
ledger; the authoritative scenario-to-row table is architecture.md's Test &
Environment Contract.

### 4.3 Environments

| Env | impl.md sec. 7.1 | As applied here |
|---|---|---|
| E1 | "a real model" | The user's signed-in Claude Code or Copilot CLI route; **no API key** (decision `models-signed-in-claude-copilot`; M3-I-4) |
| E5 | a second machine and a TLS proxy | Needed by DH-E-HOST-2's remote-admission and SSE-through-proxy parts (M3-R-04) |
| Replay | recorded sessions, no key | Acceptance evidence for the replay rows (22.1, TC-19s; 22.4..22.8, TC-20s) and the keyless browser lane (TC-16s); never for a real-model row (M3-C-6) |
| Browsers | DH-ADR-39 | Chromium family through chromedp (automated); Firefox and Safari as a manual checklist that leaves 22.12 open |
| OS lanes | decision `platforms-windows-wsl` | Windows native and Linux under WSL; macOS out (`macos-return-stage`) |

### 4.4 Decisions on acceptance (operator-decided, binding)

- **M3-DEC-2 (`m3-step-22-12-closure`).** Step 22.12 **stays open**. A Firefox
  manual run is recorded as `manual` (TC-25m); Safari is `not run` (no macOS
  machine). DH-S-22 is not closed and the closure record reads "M3 reached: no".
- **M3-DEC-3 (`m3-engine-sensitive-set`).** The engine-sensitive repeats of 22.4 and
  22.6 at 22.12 are **all five**: DH-E-API-1, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2,
  DH-E-UICORE-2, DH-E-UICORE-3. No area spec marks them (M3-I-6); the operator's
  answer fills that gap.
- **M3-DEC-4 (`m3-uiconv1-engines`).** 22.8's DH-E-UICONV-1 row **stays open until
  it has run in Chromium, Firefox and Safari**, as its Given states. A Chromium pass
  is recorded but does not close the row. UICONV-1 is held open by H-8 in any case.
- **M3-DEC-6 (`m3-story-split`).** M3 stays **one 13-point story**; S22 is not
  split out.
- **M3-DEC-7 (`m3-unconfirmed-defaults`).** The impl.md sec. 9.1 defaults that gate
  S19 and S20 are **confirmed as written**: the six continuation failure codes; the
  on-screen name `dsh` with a neutral mark (I5 Q2); phones best effort (U-K2-10);
  F-5, import-map hash sources. Each stage record cites this decision.

None of these decisions claims that any browser evidence has passed.
- **M3-DEC-5.** A real-model row (E1) is passed only by a signed-in run; a replay run
  of the same scenario is recorded as a separate row and never counts for it.

### 4.5 Scenarios authored here, run later

| Scenario | Runs at | Why it is written now |
|---|---|---|
| DH-E-UICONV-2 (hostile output) | S48 | Authored with its deliverable in S21; its fixtures are the sanitizer corpus of 21.1 |
| DH-E-UICONV-4 | S39 | Authored with its S21 deliverable (impl.md DH-S-21); needs later-stage parts to run |
| DH-E-UICONV-5 | S32 | Authored with its S21 deliverable (impl.md DH-S-21); needs later-stage parts to run |
| DH-E-API-5 | S48 | Authored with API-5 in S19; its catalogue parts are held open (H-5, H-6) |

They are written, compiled under `//go:build scenario`, and listed in
`acceptance-index.yaml` under their own stage; they are **not** run and not claimed.

### 4.6 Enabling rule

Nothing in this story is enabled for users (impl.md sec. 1.4). `dsh web` exists on
the M2 command surface; M3 adds no flag, command or default. Parts held open (H-5,
H-6, H-8, H-9, H-22) are visibly disabled ("not available yet"), never silently
absent (DH-S-21 "a missing part is visible").

---

## 5. Out of scope

| Item | Where it belongs | Note |
|---|---|---|
| Model catalogue and skill catalogue routes behind API-5 | S23 (23.13), S25 (25.8) | H-5, H-6 |
| Closing UICONV-1's held-open part | S41 (41.10) | H-8 |
| Telemetry side of HOST-10 | S34 (34.8) | H-9 |
| UIKIT-3 remainder | S43 (43.2) | H-22 |
| Agent views, team UI, settings pages, workspace editors other than the directory chooser (UISIDE-2..7) | later UI stages | Only UISIDE-1 and UISIDE-8 here |
| Sharing beyond the owner; multi-user access policies | later host stages | Access is owner-only in M3 (architecture.md INV) |
| DH-E-UICONV-2, -4, -5, DH-E-API-5 execution | S48, S39, S32, S48 | Authored only (sec. 4.5) |
| WebDriver provider for Firefox/Safari (DH-ADR-PLAYWRIGHT-2) | not scheduled by impl.md | Not built here (M3-DEC-2) |
| macOS lane, Safari machine | none (`macos-return-stage`) | |
| Closing M1 or M2 records | M1, M2 stories | This story records their state; it does not fix them |
| Phones beyond best effort | U-K2-10 | Best effort confirmed (M3-DEC-7) |

## 6. Non-goals

- **NG-M3-1.** No port of upstream's React client, no Node, no bundler, no npm
  install in the build or the test (NG-2 carried; architecture.md INV).
- **NG-M3-2.** No JSON API for the UI. The browser is the only client of the page
  routes (DH-E-GOUISTACK-9); the SDK protocol is not extended (M2-C-7).
- **NG-M3-3.** No client-side rendering of model output. Markdown is rendered and
  sanitized on the server only.
- **NG-M3-4.** No new design input. Visual choices come from ui-kit.md and the gallery;
  this story does not choose a brand (the neutral `dsh` mark is confirmed, M3-DEC-7).
- **NG-M3-5.** No claim of Firefox or Safari support from a manual run.
- **NG-M3-6.** No performance or load target beyond what a scenario states.

---

## 7. Hard constraints

### 7.1 Inherited

| Family | Holds here as |
|---|---|
| NG-* (M1) | Go only; no Node; pure-Go modules; one binary |
| RM-* (M1) | Release and merge rules; one step per commit series, merge commit recorded |
| QG-* (M1) | 85% statement coverage per touched package (DH-ADR-14); goldens regenerated only in the step that changes them; archtest rules |
| EV-* (M1) | Evidence record form of impl.md sec. 7.3; every scenario row names env, browser, version, result |
| SP-*, EN-* (M1) | Scratch homes for scenarios; no real user home touched; Windows and WSL lanes |
| DC-* (M1) | DC-2 `impl-md-pointer-lines-only`: this story edits impl.md only to tick pointer lines |
| M2-C-* | M2-C-3 built vs done never merged; M2-C-7 SDK protocol schema unchanged; M2 interim contracts migrated with all callers |
| `go-floor-1-27-4` | `go 1.27.4` stays the floor |

### 7.2 New in this story

| ID | Constraint | Checked by |
|---|---|---|
| M3-C-1 | **Safe rendering first.** No handler or partial draws model or tool text until step 21.1 (Markdown, then the one sanitizer, then `ui.FromSanitizer`) is merged. There is exactly one sanitizer | archtest (architecture.md sec. 3.4); sanitizer corpus golden |
| M3-C-2 | **Every route declares access and kind.** A route with no rule does not register; state-changing kinds require the forgery check | DH-T-API-* registration test; DH-E-API-2 |
| M3-C-3 | **One CSP writer**, no `unsafe-inline`, no nonce; island module hashes enter the CSP and the import map from the same source | CSP golden; F-5 confirmation (M3-C-10) |
| M3-C-4 | **Every page works without script** as one complete document; htmx and islands only enhance | Page-vs-stream equivalence goldens; DH-E-UICORE-1 |
| M3-C-5 | **chromedp is a test-only dependency.** No production package imports a browser driver | archtest; `go list -deps ./cmd/dsh` |
| M3-C-6 | **Replay never passes a real-model row.** Replay recordings are valid acceptance evidence for the replay rows (TC-16s, TC-19s, TC-20s); a real-model row (TC-07b, TC-17b, TC-24s) passes only on a signed-in E1 run, and a replay run of it is a separate row that never counts | Evidence review; acceptance-index rows tagged with env |
| M3-C-7 | **No closure claim on a manual run.** A Firefox or Safari checklist leaves its step open; S22 and M3 are not claimed while 22.12 is open | `harness-gate ready --stage DH-S-22 --closed` |
| M3-C-8 | **Guarded scenarios only on scratch homes, Linux, after M1 closes**, with cleanup evidence | `harness-gate entry`; evidence record |
| M3-C-9 | **Nothing enabled for users**; held-open parts visibly disabled | Composition test; DH-S-21 manual check |
| M3-C-10 | **Confirmed defaults are applied as written** (M3-DEC-7, impl.md sec. 9.1): the six continuation failure codes (S19); the on-screen name `dsh` with a neutral mark, I5 Q2 (S20); phones best effort, U-K2-10 (S20); F-5, import-map hash sources (S20). A change to any of them needs a new owner decision before the affected stage record | Stage records cite `m3-unconfirmed-defaults` |
| M3-C-11 | **New modules are pure Go and justified** (NG-4): `github.com/chromedp/chromedp` (test only), a Markdown renderer (goldmark) and an HTML sanitizer (bluemonday) per architecture.md; each `go.mod` line carries a comment naming its deliverable | `go mod why`; CGO_ENABLED=0 build |
| M3-C-12 | **en and zh** for every user-visible string; light and dark; keyboard operable | Language catalogue test; DH-E-UIKIT-1, -2 |
| M3-C-13 | **M2 contracts migrate atomically.** The `web.Route` and `access.Owner()` change moves every M2 caller in one commit, with M2's tests green | M2 test packages in the same CI run |
| M3-C-14 | **The browser is the only client** of page, fragment and stream routes; no other process scrapes them (DH-E-GOUISTACK-9) | Route kind table; archtest |
| M3-C-15 | **Chromium is never a gate dependency.** Gate rows are `in-process`, `golden` or ephemeral `service:*` only; every Chromium row runs in the `browser-lane`, `guarded` or `acceptance` venue, and each of those venues runs `browser.Preflight` first (fail, never skip) | Venue column of architecture.md's Test & Environment Contract; gate lanes run with no browser installed; preflight call present in every Chromium venue |

### 7.3 Error and refusal codes

The codes the routes return are owned by architecture.md sec. 5.3: `web/bad-request`,
`web/forgery`, `web/internal`, `access/denied`, `access/no-policy`,
`session/writer-held`, `agent/duplicate-message`, `question/unknown`,
`question/reply-queued`, `question/invalid`, and HTTP 413, 422, 429, 503 with
`Retry-After`. This story's constraint is that every refusal is a problem document
(or its HTML form for a page), in en and zh, and that no route returns a code outside
that list without the architecture adding it first.

---

## 8. Risks

| ID | Risk | Likelihood | Impact | Trigger | Mitigation | Response |
|---|---|---|---|---|---|---|
| M3-R-01 | Entry records (S15, S16 built; S17 closed; M1 closed) stay unmet, so nothing in M3 can close | High | High | `harness-gate ready` fails for DH-S-15/16/17 | M3-DEC-1: merge code now, write no record and run no guarded or S22 scenario until entry holds; track the M2 blockers in the M3 closure record | Rework merged code if M2 closure changes a contract it uses (sec. 3.1 consequence 4) |
| M3-R-02 | Step 22.12 cannot close: no macOS machine for Safari, no automated Firefox driver | High | High | Any attempt to close DH-S-22 | M3-DEC-2: run the Firefox checklist and record it as `manual`; Safari `not run` | Accepted by the operator: 22.12 open, M3 not reached |
| M3-R-03 | DH-E-UICONV-1 needs three engines, so step 22.8 cannot fully pass | High | Medium | 22.8 evidence | M3-DEC-4: record the Chromium run; keep the row open | Accepted by the operator: row open until three engines run |
| M3-R-04 | E5 (second machine and TLS proxy) is not available for DH-E-HOST-2 | Medium | Medium | 22.2 schedule | Run the single-machine parts; record E5 parts `not run` | Leave 22.2's E5 rows open |
| M3-R-05 | Chromium is not provisioned on the hosted `browser-lane` runners or on the lane machines used for guarded 21.13, S22 and the S19/S20 manual checks | Medium | High | `browser.Preflight` fails on a missing or too-old binary | Preflight in every Chromium venue that fails with a named error; pinned Chrome for Testing in `DSH_BROWSER`; never moved into the gate (M3-C-15) | Architecture Q `m3-chromium-provisioning` |
| M3-R-06 | `agent.StreamFrame` does not exist; the live tail has no source | High | Medium | Step 21.4 | Pull forward the observe-only frame part of AGENT-1 (architecture.md C65, R-03) | Architecture Q `m3-streamframe-gap` |
| M3-R-07 | The route-contract migration breaks M2 host groups | Medium | High | M2 tests red after 19.1 | M3-C-13 | Revert the step's commit series |
| M3-R-08 | Real-model runs are nondeterministic and cost quota | Medium | Medium | E1 scenarios flake | Assert on structure, not text; one retry recorded as such; replay runs of real-model rows are separate rows that never count | Rerun with the run noted in evidence |
| M3-R-09 | Size: 47 steps, 33 deliverables, 23 scenarios in 13 points | High | Medium | Iteration velocity | Strict stage order; code merged early under M3-DEC-1 so build work is not idle while M2 closes | One story kept by operator decision (M3-DEC-6); slip is reported in the closure record, not by splitting |
| M3-R-10 | Cross-site scripting through model or tool output | Medium | High | Sanitizer bypass found | M3-C-1; corpus golden; CSP without inline script | Block the stage; fix before any further UI step |
| M3-R-11 | Forgery of state-changing requests (approvals, grants, archive) | Low | High | DH-E-API-2 failure | M3-C-2; origin and token check in one place | Same |
| M3-R-12 | SSE buffered or cut by proxies; events lost or doubled | Medium | Medium | DH-E-HOST-2 through the proxy, DH-E-API-1 | Cursor replay and `reset`; heartbeat; no-buffer headers | Record proxy behaviour in evidence |
| M3-R-13 | F-5: a supported browser refuses a hash source for an import map | Low | High | S20 implementation or 22.12 | F-5 confirmed as written (M3-DEC-7); CSP golden checks hash sources | New owner decision; fall back to per-module script tags with hashes |
| M3-R-14 | The M2 closure record lists DH-S-22 as the finishing stage of HOST-2 and BUNDLE-3, but their last proving scenarios run at S39 and S48 | High | Low | M3 closure record | Follow impl.md sec. 10.4 S-1 (M3-I-5) | Correct the M2 record in the M2 story |

## 9. Assumptions

- **A-1.** The M2 host plane code in `src/harness/internal/host/*` behaves as its M2
  tests say even though the M2 records are open; M3 builds on it as code.
- **A-2.** The signed-in Claude Code or Copilot CLI route works on both lanes for E1.
- **A-3.** A Chromium-family browser can run headless on the hosted `ubuntu-latest`
  and `windows-latest` browser-lane runners, and a pinned Chrome for Testing can be
  installed on the WSL and Windows lane machines for the guarded and acceptance runs;
  the gate is not assumed to have one.
- **A-4.** goldmark and bluemonday satisfy the sanitizer allow-list of ui-conversation.md
  with no fork.
- **A-5.** The area specifications are complete for S19..S21; where they are silent
  (the engine-sensitive set, UICONV-1's engines), the operator has decided
  (M3-DEC-3, M3-DEC-4).

## 10. Operator decisions (all story questions answered)

| ID | Question | Operator answer (binding) | Applied in |
|---|---|---|---|
| `m3-entry-records` | Exception to impl.md rule 1 while M1/M2 records are open? | Write and merge S19..S21 code now; no stage record, guarded run or S22 run until the entry records close | M3-DEC-1, sec. 3.1, 3.3 |
| `m3-step-22-12-closure` | How is 22.12 handled with no Safari machine and no Firefox driver? | Keep 22.12 open; record a Firefox manual run; M3 reported not reached | M3-DEC-2, M3-DOD-7, M3-R-02 |
| `m3-uiconv1-engines` | What does 22.8 need for DH-E-UICONV-1? | Its row stays open until all three engines run | M3-DEC-4, M3-R-03 |
| `m3-engine-sensitive-set` | Which 22.4 / 22.6 scenarios repeat at 22.12? | All five (API-1, GOUISTACK-1, GOUISTACK-2, UICORE-2, UICORE-3) | M3-DEC-3, sec. 3.2 |
| `m3-story-split` | One 13-point story? | One story | M3-DEC-6, M3-R-09 |
| `m3-unconfirmed-defaults` | Confirm the sec. 9.1 defaults gating S19 and S20? | Confirm all as written | M3-DEC-7, M3-C-10, M3-DOD-5 |

No question of this file remains open. Architecture owns `m3-firefox-safari`,
`m3-chromium-provisioning` and `m3-streamframe-gap`; its answer to
`m3-firefox-safari` must match M3-DEC-2.

## 11. Inconsistencies found in the sources

| ID | Inconsistency | Adopted reading |
|---|---|---|
| M3-I-1 | The prompt says M3 follows harness:DSH-M1; impl.md's order puts M3 after M2 (S19 enters on S15, S16) | Both M1 and M2 are prerequisites (sec. 1.1) |
| M3-I-2 | DH-S-20's Sequence says "Five P1 deliverables are pulled forward"; its stage index and steps show four (HOST-10, UICORE-5, UICORE-6, UIKIT-3). The story total is five, counting API-6 in S19 | Four in S20, five in the story |
| M3-I-3 | DH-E-UICONV-1 runs in three engines by its Given, but its step 22.8 is not in 22.12's repeat set | M3-DEC-4 |
| M3-I-4 | impl.md's E1 names "a real model API key"; the owner decision removed keys | Signed-in route (sec. 4.3) |
| M3-I-5 | The M2 closure record names DH-S-22 as the finishing stage of HOST-2 and BUNDLE-3; impl.md sec. 10.4 S-1 puts them at S39 and S48 | impl.md wins; HOST-2 and BUNDLE-3 stay built at M3 |
| M3-I-6 | No area spec says which scenarios of 22.4 and 22.6 are engine-sensitive, yet 22.12 repeats "the engine-sensitive" ones | M3-DEC-3 |

## 12. Coverage of the story description

| Story phrase | Covered in |
|---|---|
| "clone deepseek harness" | sec. 1.1, 1.2; NG-M3-1 |
| "given context in docs\harness ... design and impl doc" | Source documents; sec. 1.1; NG-M3-4 |
| "i want you to follow impl" | sec. 3.2, 3.3 (impl order and step ids), 3.5, 7.1 |
| "milestone M3 of dsh" | sec. 1.1, 3.5 M3-DOD-7, 4.4 |
| "the web UI, a first working harness" | sec. 1.2, 2 (M3-O-1..12) |
| "impl.md stages DH-S-19 to DH-S-22" | sec. 3.2 (all 47 steps, 33 deliverables), 4.2 (all 23 scenarios) |
| "following harness:DSH-M1" | sec. 1.5, 3.1, M3-I-1, M3-R-01 |
| "Its tech spec is docs/stories/harness-DSH-M3/tech-spec.md" | This file |
| 13 story points | sec. 3.2 size, M3-R-09, `m3-story-split` |
